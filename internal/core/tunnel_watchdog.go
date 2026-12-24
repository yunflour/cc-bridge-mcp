package core

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Subscribe registers a non-blocking latest-snapshot subscriber for SSE or live UI updates.
// Slow consumers drop older unread snapshots and never block TunnelManager operations.
func (m *TunnelManager) Subscribe() (<-chan TunnelSnapshot, func()) {
	ch := make(chan TunnelSnapshot, 1)
	m.subMu.Lock()
	if m.subscribers == nil {
		m.subscribers = make(map[uint64]chan TunnelSnapshot)
	}
	m.nextSubID++
	id := m.nextSubID
	m.subscribers[id] = ch
	m.subMu.Unlock()

	var once sync.Once
	unsub := func() {
		once.Do(func() {
			m.subMu.Lock()
			delete(m.subscribers, id)
			close(ch)
			m.subMu.Unlock()
		})
	}
	return ch, unsub
}

func (m *TunnelManager) broadcastSnapshot(snap TunnelSnapshot) {
	m.subMu.Lock()
	for _, ch := range m.subscribers {
		select {
		case ch <- snap:
		default:
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- snap:
			default:
			}
		}
	}
	m.subMu.Unlock()
}

// tunnelRetryDelayWithJitter returns the reconnect delay for retryAttempt
// (0 = immediate; 1->5s, 2->10s, 3->20s, 4->40s, 5->60s, >=6->180s),
// with ±20% random jitter on non-zero delays.
func tunnelRetryDelayWithJitter(attempt int) time.Duration {
	if attempt <= 0 {
		return 0
	}
	baseTable := []time.Duration{
		5 * time.Second,
		10 * time.Second,
		20 * time.Second,
		40 * time.Second,
		60 * time.Second,
		180 * time.Second,
	}
	idx := attempt - 1
	if idx >= len(baseTable) {
		idx = len(baseTable) - 1
	}
	base := baseTable[idx]
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return base
	}
	u := binary.LittleEndian.Uint64(b[:])
	frac := (float64(u%4001) - 2000.0) / 10000.0 // [-0.20, +0.20]
	jittered := time.Duration(float64(base) * (1.0 + frac))
	if jittered < time.Second {
		return time.Second
	}
	return jittered
}

func isPermanentFailureReason(reason string) bool {
	switch reason {
	case "config_invalid", "auth_invalid", "binary_missing":
		return true
	default:
		return false
	}
}

func classifyTunnelError(msg string) string {
	low := strings.ToLower(strings.TrimSpace(msg))
	if low == "" {
		return "tunnel_error"
	}
	switch {
	case strings.Contains(low, "missing_params"),
		strings.Contains(low, "unsupported_mode"),
		strings.Contains(low, "token 和自定义域名"),
		strings.Contains(low, "服务器地址和绑定域名"),
		strings.Contains(low, "missing cloudflare"),
		strings.Contains(low, "missing frp"),
		strings.Contains(low, "invalid token"),
		strings.Contains(low, "provided tunnel token is not valid"),
		strings.Contains(low, "unauthorized"),
		strings.Contains(low, "authentication failed"),
		strings.Contains(low, "auth token"):
		if strings.Contains(low, "token") || strings.Contains(low, "auth") || strings.Contains(low, "unauthorized") {
			return "auth_invalid"
		}
		return "config_invalid"
	case strings.Contains(low, "executable file not found"),
		strings.Contains(low, "no such file or directory"),
		strings.Contains(low, "cannot find the file"):
		return "binary_missing"
	case strings.Contains(low, "network is unreachable"),
		strings.Contains(low, "no route to host"),
		strings.Contains(low, "network is down"):
		return "network_unavailable"
	case strings.Contains(low, "timeout"),
		strings.Contains(low, "deadline exceeded"),
		strings.Contains(low, "超时"):
		return "startup_timeout"
	default:
		return "tunnel_error"
	}
}

// stopRetryTimerLocked cancels any pending retry timer and advances recoverySeq. Caller must hold m.mu.
func (m *TunnelManager) stopRetryTimerLocked() {
	m.recoverySeq++
	if m.retryTimer != nil {
		m.retryTimer.Stop()
		m.retryTimer = nil
	}
	m.nextRetryAt = time.Time{}
}

// detachProviderLocked advances gen, stops watchdog and stability timers, and detaches
// active provider handles so the returned cleanup closure can release them outside m.mu.
func (m *TunnelManager) detachProviderLocked() func() {
	m.gen++
	watchdogCancel := m.watchdogCancel
	m.watchdogCancel = nil
	if m.stableTimer != nil {
		m.stableTimer.Stop()
		m.stableTimer = nil
	}
	cancel := m.cancel
	m.cancel = nil
	cmd := m.cmd
	m.cmd = nil
	sshTun := m.builtinSSH
	m.builtinSSH = nil
	p2pHost := m.p2pHost
	m.p2pHost = nil
	rel := m.releaseChild
	m.releaseChild = nil

	return func() {
		if watchdogCancel != nil {
			watchdogCancel()
		}
		if cancel != nil {
			cancel()
		}
		if cmd != nil && cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		if sshTun != nil {
			sshTun.Close()
		}
		if p2pHost != nil {
			_ = p2pHost.Close()
		}
		if rel != nil {
			rel()
		}
	}
}

// requestRecovery is the unified single entry point for all recovery triggers.
// It guarantees at most one active recovery goroutine and at most one pending retry timer.
func (m *TunnelManager) requestRecovery(expectedGen uint64, reason string, forceImmediate bool, forceCleanup bool) bool {
	m.mu.Lock()
	if !m.desiredRunning || m.status == "local" || m.mode == "" || m.mode == "local" {
		m.mu.Unlock()
		return false
	}
	if m.parentCtx != nil && m.parentCtx.Err() != nil {
		m.mu.Unlock()
		return false
	}
	if expectedGen != 0 && m.gen != expectedGen {
		m.mu.Unlock()
		return false
	}
	if isPermanentFailureReason(reason) {
		m.autoRecoverable = false
		m.recoveryInFlight = false
		m.stopRetryTimerLocked()
		m.status = "error"
		m.phase = "error"
		m.failureReason = reason
		m.revision++
		m.mu.Unlock()
		m.notifyStateChange()
		return false
	}
	if m.recoveryInFlight {
		m.mu.Unlock()
		return false
	}

	var cleanup func()
	if forceCleanup {
		cleanup = m.detachProviderLocked()
		m.publicURL = ""
	}

	m.autoRecoverable = true
	if reason != "" {
		m.failureReason = reason
	}

	delay := time.Duration(0)
	if !forceImmediate && m.retryAttempt > 0 {
		delay = tunnelRetryDelayWithJitter(m.retryAttempt)
	}
	m.retryAttempt++
	attempt := m.retryAttempt
	m.stopRetryTimerLocked()
	seq := m.recoverySeq
	parent := m.parentCtx
	if parent == nil {
		parent = context.Background()
	}
	opts := m.opts

	if delay == 0 {
		m.recoveryInFlight = true
		m.status = "connecting"
		m.phase = "reconnecting"
		m.nextRetryAt = time.Time{}
		m.revision++
		LogWarn("tunnel", "starting immediate auto-reconnect for mode=%s reason=%s (attempt %d)", m.mode, reason, attempt)
		m.mu.Unlock()

		if cleanup != nil {
			cleanup()
		}
		if forceCleanup {
			m.config.UpdateState(func(cs *ConfigState) {
				cs.PublicMcpURL = ""
			})
		}
		m.notifyStateChange()
		go m.runRecovery(seq, parent, opts)
		return true
	}

	m.status = "error"
	m.phase = "retry_wait"
	m.nextRetryAt = time.Now().UTC().Add(delay)
	m.revision++
	LogWarn("tunnel", "scheduling auto-reconnect for mode=%s reason=%s in %s (attempt %d)", m.mode, reason, delay, attempt)
	m.retryTimer = time.AfterFunc(delay, func() {
		m.fireScheduledRecovery(seq)
	})
	m.mu.Unlock()

	if cleanup != nil {
		cleanup()
	}
	if forceCleanup {
		m.config.UpdateState(func(cs *ConfigState) {
			cs.PublicMcpURL = ""
		})
	}
	m.notifyStateChange()
	return true
}

func (m *TunnelManager) fireScheduledRecovery(seq uint64) {
	m.mu.Lock()
	if !m.desiredRunning || m.status == "local" || m.mode == "" || m.mode == "local" || m.recoverySeq != seq || m.recoveryInFlight {
		m.mu.Unlock()
		return
	}
	if m.parentCtx != nil && m.parentCtx.Err() != nil {
		m.mu.Unlock()
		return
	}
	m.retryTimer = nil
	m.nextRetryAt = time.Time{}
	m.recoveryInFlight = true
	m.status = "connecting"
	m.phase = "reconnecting"
	m.revision++
	parent := m.parentCtx
	if parent == nil {
		parent = context.Background()
	}
	opts := m.opts
	m.mu.Unlock()

	m.notifyStateChange()
	go m.runRecovery(seq, parent, opts)
}

func (m *TunnelManager) runRecovery(seq uint64, parent context.Context, opts TunnelOptions) {
	m.mu.Lock()
	startFn := m.startRecoveryFn
	m.mu.Unlock()

	var snap TunnelSnapshot
	var err error
	if startFn != nil {
		snap, err = startFn(parent, opts)
	} else {
		snap, err = m.startInternal(parent, opts, true)
	}

	m.mu.Lock()
	if m.recoverySeq != seq {
		m.mu.Unlock()
		return
	}
	m.recoveryInFlight = false
	stillDesired := m.desiredRunning && m.status != "local" && m.mode != "" && m.mode != "local"
	m.mu.Unlock()

	if err == nil && snap.Status == "connected" {
		return
	}
	if !stillDesired || parent.Err() != nil {
		return
	}
	reason := "tunnel_error"
	if err != nil {
		reason = classifyTunnelError(err.Error())
	}
	m.requestRecovery(0, reason, false, false)
}

// RetryNow handles an explicit manual retry request from the admin UI, routing it through
// the unified recovery scheduler so it never races with automatic retries.
func (m *TunnelManager) RetryNow() bool {
	m.mu.Lock()
	if m.mode == "" || m.mode == "local" {
		m.mu.Unlock()
		return false
	}
	m.desiredRunning = true
	needCleanup := m.cmd != nil || m.builtinSSH != nil || m.p2pHost != nil
	m.mu.Unlock()
	return m.requestRecovery(0, "manual_retry", true, needCleanup)
}

// startWatchdogLocked cancels any existing watchdog and launches a new one bound to gen.
// Caller must hold m.mu.
func (m *TunnelManager) startWatchdogLocked(gen uint64, publicURL string, localPort int) {
	if m.watchdogCancel != nil {
		m.watchdogCancel()
		m.watchdogCancel = nil
	}
	if !strings.HasPrefix(publicURL, "http://") && !strings.HasPrefix(publicURL, "https://") {
		return
	}
	parent := m.parentCtx
	if parent == nil {
		parent = context.Background()
	}
	wctx, wcancel := context.WithCancel(parent)
	m.watchdogCancel = wcancel
	go m.runWatchdog(wctx, gen, publicURL, localPort)
}

// armStabilityTimerLocked resets retryAttempt to 0 after the tunnel stays continuously healthy
// for m.stableWindow (default 60s). Caller must hold m.mu.
func (m *TunnelManager) armStabilityTimerLocked(gen uint64) {
	if m.stableTimer != nil {
		m.stableTimer.Stop()
		m.stableTimer = nil
	}
	win := m.stableWindow
	if win <= 0 {
		win = 60 * time.Second
	}
	m.stableTimer = time.AfterFunc(win, func() {
		m.mu.Lock()
		if m.gen == gen && m.status == "connected" && m.consecutiveProbeFailures == 0 {
			m.retryAttempt = 0
			m.stableTimer = nil
		}
		m.mu.Unlock()
	})
}

func (m *TunnelManager) nowWall() time.Time {
	m.mu.Lock()
	fn := m.nowWallFn
	m.mu.Unlock()
	if fn != nil {
		return fn().Round(0)
	}
	// Round(0) strips the monotonic reading so Sub() measures real wall-clock elapsed time across OS sleep.
	return time.Now().Round(0)
}

func (m *TunnelManager) probePublic(ctx context.Context, publicURL string) (*HealthProbeResult, error) {
	m.mu.Lock()
	fn := m.probePublicFn
	m.mu.Unlock()
	if fn != nil {
		return fn(ctx, publicURL)
	}
	return ProbePublicHealth(ctx, publicURL)
}

func (m *TunnelManager) probeLocal(ctx context.Context, port int) (*HealthProbeResult, error) {
	m.mu.Lock()
	fn := m.probeLocalFn
	m.mu.Unlock()
	if fn != nil {
		return fn(ctx, port)
	}
	return ProbeLocalHealth(ctx, port)
}

func (m *TunnelManager) probeNetwork(ctx context.Context) bool {
	m.mu.Lock()
	fn := m.probeNetworkFn
	m.mu.Unlock()
	if fn != nil {
		return fn(ctx)
	}
	return ProbeNetworkReachability(ctx)
}

func formatProbeWarning(publicURL string, res *HealthProbeResult, err error, fails int) string {
	if res != nil && !res.Healthy {
		return fmt.Sprintf("公网健康检查异常（连续 %d 次，%s 返回 HTTP %d）", fails, publicURL, res.StatusCode)
	}
	if err != nil {
		return fmt.Sprintf("公网健康检查失败（连续 %d 次，%s: %s）", fails, publicURL, RedactProxyURL(err.Error()))
	}
	return fmt.Sprintf("公网健康检查异常（连续 %d 次，%s）", fails, publicURL)
}

func (m *TunnelManager) runWatchdog(ctx context.Context, gen uint64, publicURL string, localPort int) {
	m.mu.Lock()
	normalInt := m.watchdogInterval
	if normalInt <= 0 {
		normalInt = 15 * time.Second
	}
	retryInt := m.watchdogRetryInterval
	if retryInt <= 0 {
		retryInt = 3 * time.Second
	}
	probeTimeout := m.watchdogProbeTimeout
	if probeTimeout <= 0 {
		probeTimeout = 5 * time.Second
	}
	failThreshold := m.watchdogFailThreshold
	if failThreshold <= 0 {
		failThreshold = 3
	}
	wakeJump := m.wakeJumpThreshold
	if wakeJump <= 0 {
		wakeJump = 15 * time.Second
	}
	m.mu.Unlock()

	waitDur := normalInt
	lastWall := m.nowWall()

	timer := time.NewTimer(waitDur)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}

		// Detect OS sleep/wake via wall-clock jump (monotonic clocks pause during sleep on several OSes).
		nowWall := m.nowWall()
		if elapsed := nowWall.Sub(lastWall); elapsed > waitDur+wakeJump {
			LogInfo("tunnel", "detected system wake jump (%s); running immediate health probe", elapsed.Round(time.Second))
		}
		lastWall = nowWall

		m.mu.Lock()
		if m.gen != gen || !m.desiredRunning || m.status == "local" {
			m.mu.Unlock()
			return
		}
		m.mu.Unlock()

		probeCtx, probeCancel := context.WithTimeout(ctx, probeTimeout)
		res, err := m.probePublic(probeCtx, publicURL)
		probeCancel()
		if ctx.Err() != nil {
			return
		}

		nowUTC := time.Now().UTC()
		if err == nil && res != nil && res.Healthy {
			m.mu.Lock()
			if m.gen != gen {
				m.mu.Unlock()
				return
			}
			m.lastHealthCheckAt = nowUTC
			m.lastHealthyAt = nowUTC
			wasDegraded := m.consecutiveProbeFailures > 0 || m.phase == "degraded" || m.failureReason != "" || m.warning != ""
			m.consecutiveProbeFailures = 0
			m.phase = "connected"
			m.failureReason = ""
			m.warning = ""
			if wasDegraded {
				m.revision++
			}
			storm := m.cfStorm
			m.mu.Unlock()
			if storm != nil {
				storm.ResetStorm()
			}
			if wasDegraded {
				m.notifyStateChange()
			}
			waitDur = normalInt
			lastWall = m.nowWall()
			timer.Reset(waitDur)
			continue
		}

		// Probe failed: immediately surface degraded state on first failure.
		reason := ClassifyProbeFailure(res, err)
		m.mu.Lock()
		if m.gen != gen {
			m.mu.Unlock()
			return
		}
		m.lastHealthCheckAt = nowUTC
		m.consecutiveProbeFailures++
		fails := m.consecutiveProbeFailures
		m.phase = "degraded"
		m.failureReason = reason
		m.warning = formatProbeWarning(publicURL, res, err, fails)
		m.revision++
		m.mu.Unlock()
		m.notifyStateChange()

		if fails < failThreshold {
			waitDur = retryInt
			lastWall = m.nowWall()
			timer.Reset(waitDur)
			continue
		}

		// Threshold reached (3 consecutive failures): run layered diagnosis before restarting tunnel.
		// Layer 1: Check local MCP HTTP server health.
		localCtx, localCancel := context.WithTimeout(ctx, 3*time.Second)
		localRes, localErr := m.probeLocal(localCtx, localPort)
		localCancel()
		if ctx.Err() != nil {
			return
		}
		if localErr != nil || localRes == nil || !localRes.Healthy {
			m.mu.Lock()
			if m.gen != gen {
				m.mu.Unlock()
				return
			}
			m.phase = "degraded"
			m.failureReason = "local_service_unhealthy"
			m.warning = fmt.Sprintf("本地 MCP 服务异常（127.0.0.1:%d/health 不可用），暂不重启隧道", localPort)
			m.revision++
			m.mu.Unlock()
			m.notifyStateChange()
			waitDur = normalInt
			lastWall = m.nowWall()
			timer.Reset(waitDur)
			continue
		}

		// Layer 2: Auth/policy rejection (401/403) should not trigger blind tunnel restarts.
		if reason == "public_auth_rejected" {
			m.mu.Lock()
			if m.gen != gen {
				m.mu.Unlock()
				return
			}
			m.phase = "error"
			m.failureReason = "public_auth_rejected"
			m.warning = fmt.Sprintf("公网访问返回鉴权拒绝（HTTP %d），请检查访问策略或鉴权配置", res.StatusCode)
			m.revision++
			m.mu.Unlock()
			m.notifyStateChange()
			waitDur = normalInt
			lastWall = m.nowWall()
			timer.Reset(waitDur)
			continue
		}

		// Layer 3: Check general outbound network reachability on network/DNS/timeout errors.
		if reason == "network_unavailable" || reason == "public_dns_error" || reason == "public_health_timeout" || reason == "public_health_error" {
			if !m.probeNetwork(ctx) {
				if ctx.Err() != nil {
					return
				}
				m.mu.Lock()
				if m.gen != gen {
					m.mu.Unlock()
					return
				}
				m.phase = "degraded"
				m.failureReason = "network_unavailable"
				m.warning = "本机网络不可用，已暂停重启隧道并等待网络恢复"
				m.revision++
				m.mu.Unlock()
				m.notifyStateChange()
				waitDur = normalInt
				lastWall = m.nowWall()
				timer.Reset(waitDur)
				continue
			}
		}

		// Layer 4: Local service & network are healthy, yet public tunnel failed 3 consecutive times -> recover!
		LogWarn("tunnel", "watchdog confirmed tunnel failure (gen=%d reason=%s fails=%d); triggering recovery", gen, reason, fails)
		m.requestRecovery(gen, reason, false, true)
		return
	}
}
