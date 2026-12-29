package core

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/x500x/local-mcp-go/internal/i18n"
)

// Version is the cc-bridge-mcp release version.
const Version = "0.4.3"

var (
	privatePathSegmentRe = regexp.MustCompile(`(?i)^(?:\.env(?:\..*)?|\.mcp-(?:audit|artifacts|logs))$`)
	stripEnvKeyRe        = regexp.MustCompile(`(?i)^(SECRET_KEY|LOCAL_CONTROL_PIN|MCP_GUIDE_FILE|DOTENV_CONFIG_PATH|ELECTRON_RUN_AS_NODE|NODE_CHANNEL_FD|NODE_CHANNEL_SERIALIZATION_MODE)$`)
	defaultModelEnvRe    = regexp.MustCompile(`^(?:(?:LOCALMCP_)?DEFAULT_AGENT_(?:MODELS|EFFORTS)|(?:LOCALMCP_)?[A-Z0-9_]+_DEFAULT_(?:MODEL|EFFORT))$`)
)

var defaultSafeExecutables = []string{
	"pwd", "ls", "find", "cat", "head", "tail", "wc", "du", "df", "ps",
	"whoami", "hostname", "git", "git.exe", "node", "node.exe",
	"npm", "npm.cmd", "npx", "npx.cmd", "python", "python.exe",
	"python3", "python3.exe", "go", "go.exe", "rg", "rg.exe",
	"sed", "where", "where.exe", "ipconfig", "tasklist",
}

var defaultPlanModeWhitelist = []string{
	"claude_env",
	"computer_status",
	"gemini_bootstrap",
	"localmcp_info",
	"list_directory",
	"read_file",
	"search_files",
	"code_diagnostics",
	"local_skills",
	"skill_hub:read",
	"transfer_file:read",
	"batch_run",
	"take_screenshot",
	"exa__*",
	"parallel__*",
	"duckduckgo__*",
	"context7__*",
}

// DefaultPlanModeWhitelist returns a copy of the default research tool whitelist used while Plan Mode Gate is locked/planning.
func DefaultPlanModeWhitelist() []string {
	return append([]string(nil), defaultPlanModeWhitelist...)
}

// NormalizePlanModeWhitelist trims, lowercases, and deduplicates Plan Mode whitelist rules.
func NormalizePlanModeWhitelist(items []string) []string {
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, raw := range items {
		for _, part := range strings.FieldsFunc(raw, func(r rune) bool {
			return r == ',' || r == '，' || r == '、' || r == ';' || r == '；' || r == '\n' || r == '\r'
		}) {
			s := strings.ToLower(strings.TrimSpace(part))
			if s == "" {
				continue
			}
			if _, dup := seen[s]; dup {
				continue
			}
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	return out
}

func parsePlanModeWhitelist(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return DefaultPlanModeWhitelist()
	}
	list := NormalizePlanModeWhitelist([]string{raw})
	if len(list) == 0 {
		return DefaultPlanModeWhitelist()
	}
	return list
}

const (
	PlanModePromptFileName       = "plan_mode_prompt.md"
	DefaultPlanModeTurnIdleSecs  = 45
)

const defaultPlanModePromptTemplate = `Tool call blocked: {{reason}}

Workspace: {{workspace}}
Plan status: {{plan_state}}
Allowed tools: {{whitelist}}

{{next_action}}

Read-only tasks may proceed using the allowed tools.`

// PlanPromptContext holds dynamic state-machine fields injected into the unified Plan Mode template
// when a tool call is blocked or plan validation fails.
type PlanPromptContext struct {
	Reason           string
	PlanState        string
	NextAction       string
	ValidationErrors string
}

// DefaultPlanModePrompt returns the built-in default Plan Mode prompt template
// (supporting {{reason}}, {{plan_state}}, {{next_action}}, {{validation_errors}}, {{whitelist}}, {{workspace}}, {{turn_idle_seconds}}).
func DefaultPlanModePrompt() string {
	return defaultPlanModePromptTemplate
}

func loadPlanModePrompt(artifactDir string) string {
	if strings.TrimSpace(artifactDir) == "" {
		return DefaultPlanModePrompt()
	}
	raw, err := os.ReadFile(filepath.Join(artifactDir, PlanModePromptFileName))
	if err != nil {
		return DefaultPlanModePrompt()
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return DefaultPlanModePrompt()
	}
	return trimmed
}

// RenderPlanModePrompt renders the effective Plan Mode prompt with default LOCKED context.
func RenderPlanModePrompt(s ConfigState) string {
	return RenderPlanModePromptWithContext(s, PlanPromptContext{
		Reason:     "Plan Mode required.",
		PlanState:  "LOCKED",
		NextAction: "Call enter_plan_mode(task=...) to begin planning.",
	})
}

// RenderPlanModePromptWithContext renders the effective Plan Mode prompt (custom or default)
// with both static workspace metadata and live backend state-machine placeholders expanded.
func RenderPlanModePromptWithContext(s ConfigState, ctx PlanPromptContext) string {
	tpl := strings.TrimSpace(s.PlanModePrompt)
	if tpl == "" {
		tpl = DefaultPlanModePrompt()
	}
	wl := s.PlanModeWhitelist
	if len(wl) == 0 {
		wl = DefaultPlanModeWhitelist()
	}
	secs := s.PlanModeTurnIdleSeconds
	if secs <= 0 {
		secs = DefaultPlanModeTurnIdleSecs
	}
	ws := PrimaryWorkspaceRoot(s)
	if ws == "" {
		ws = s.Cwd
	}
	reason := strings.TrimSpace(ctx.Reason)
	if reason == "" {
		reason = "Plan Mode required."
	}
	planState := strings.TrimSpace(ctx.PlanState)
	if planState == "" {
		planState = "LOCKED"
	}
	nextAction := strings.TrimSpace(ctx.NextAction)
	if nextAction == "" {
		nextAction = "Call enter_plan_mode(task=...) to begin planning."
	}
	rep := strings.NewReplacer(
		"{{reason}}", reason,
		"{{plan_state}}", planState,
		"{{next_action}}", nextAction,
		"{{validation_errors}}", strings.TrimSpace(ctx.ValidationErrors),
		"{{whitelist}}", strings.Join(wl, ", "),
		"{{workspace}}", ws,
		"{{turn_idle_seconds}}", strconv.Itoa(secs),
	)
	return rep.Replace(tpl)
}

// BuildPlanModeBriefRule returns a single-line factual workflow summary for MCP initialize and claude_env,
// keeping the custom PlanModePrompt completely silent unless AI violates the gate or skips steps.
func BuildPlanModeBriefRule(s ConfigState) string {
	secs := s.PlanModeTurnIdleSeconds
	if secs <= 0 {
		secs = DefaultPlanModeTurnIdleSecs
	}
	return fmt.Sprintf(
		"Write/edit/shell tools are locked per reply turn (auto-relock after %ds idle). Read-only research tools remain open; before mutating files or running commands, complete: enter_plan_mode(task) -> whitelisted research (>=1 call) -> exit_plan_mode(goal, findings, steps, verification).",
		secs,
	)
}

func clampPlanModeTurnIdleSeconds(v int) int {
	if v < 1 {
		return DefaultPlanModeTurnIdleSecs
	}
	if v > 7200 {
		return 7200
	}
	return v
}

func parsePlanModeTurnIdleSeconds(merged map[string]string) int {
	if v := strings.TrimSpace(merged["PLAN_MODE_TURN_IDLE_SECONDS"]); v != "" {
		return clampPlanModeTurnIdleSeconds(parseIntEnv(v, DefaultPlanModeTurnIdleSecs))
	}
	if v := strings.TrimSpace(merged["PLAN_MODE_IDLE_MINUTES"]); v != "" {
		mins := parseIntEnv(v, 0)
		if mins > 0 {
			return clampPlanModeTurnIdleSeconds(mins * 60)
		}
	}
	return DefaultPlanModeTurnIdleSecs
}

// Capabilities exposes enabled permission flags.
type Capabilities struct {
	Writes               bool `json:"writes"`
	Shell                bool `json:"shell"`
	UnsafeShell          bool `json:"unsafeShell"`
	Screenshot           bool `json:"screenshot"`
	Open                 bool `json:"open"`
	AppleScript          bool `json:"appleScript"`
	Gui                  bool `json:"gui"`
	Agents               bool `json:"agents"`
	PowerShell            bool `json:"powerShell"`
	ReadToolsRequireAuth  bool `json:"readToolsRequireAuth"`
	OAuth                 bool `json:"oauth"`
	PinFallbackForControl bool `json:"pinFallbackForControl"`
	GeminiNativeApproval  bool `json:"geminiNativeApproval"`
	AutoSyncClaudeMCP     bool `json:"autoSyncClaudeMcp"`
	ClaudeHooks           bool `json:"claudeHooks"`
	PlanModeGate          bool `json:"planModeGate"`
}

// ConfigState holds the live runtime configuration.
type ConfigState struct {
	Cwd                     string
	Platform                string
	InstanceID              string
	DeviceID                string
	DeviceName              string
	Version                 string
	StartedAt               time.Time
	EnvFilePath             string
	ArtifactDir             string
	AuditDir                string
	GuideFilePath           string
	Port                    int
	ConnectionMode          string
	LocalHTTPS              bool
	LocalTLSCert            string
	LocalTLSKey             string
	LocalTLSHosts           []string
	PrimarySkillDir         string
	EnabledSkills           []string
	DisabledSkills          []string
	PinnedSkills            []string
	PluginSkillsMode        string
	SkillModes              map[string]string
	DisabledSessionEngines  []string
	Host                    string
	McpPath                 string
	SecretKey               string
	PublicMcpURL            string
	CustomIconPath          string
	TunnelMode              string
	FrpProxyType            string
	QuickTunnel             bool
	AutoOpenBrowser         bool
	HideWindow              bool
	HideTaskWindows         bool
	DebugMode               bool
	CFTunnelToken           string
	CFTunnelHostname        string
	FRPServerAddr           string
	FRPServerPort           int
	FRPAuthToken            string
	FRPCustomDomain         string
	TSAuthKey               string
	TSHostname              string
	P2PPort                 int
	P2PSignalURL            string
	P2PSTUNServers          string
	P2PUPnP                 bool
	P2PExternalHost         string
	P2PExternalPort         int
	ServerName              string
	UILanguage              string
	DefaultShell            string
	GuideSourceMode         string
	GuideSourceFile         string
	AllowedRoots            []string
	autoRootCount           int // 只在 State() 返回的快照中记录运行时附加项。
	AllowWrites             bool
	AllowShell              bool
	AllowUnsafeShell        bool
	AllowScreenshot         bool
	AllowOpen               bool
	AllowAppleScript        bool
	AllowGui                bool
	AllowAgents             bool
	SensitivePathGuard      bool
	GeminiNativeApproval    bool
	AutoSyncClaudeMCP       bool
	AutoEnableSkills        bool
	EnableClaudeHooks       bool
	PlanModeGate            bool
	PlanModeWhitelist       []string
	PlanModeTurnIdleSeconds int
	PlanModePrompt          string
	ControlPin              string
	RequireOAuthApprovalPin bool
	OAuthTokenTTLSeconds    int
	MaxCommandOutputChars   int
	MaxReadBytes            int
	MaxDirectoryEntries     int
	CommandTimeoutMs        int
	SafeExecutables         map[string]struct{}
	DefaultModelEnv         map[string]string
	ConfigGeneration        int
	LastReloadError         string
}

// SecretRotationEvent is fired when SECRET_KEY or LOCAL_CONTROL_PIN changes on reload.
type SecretRotationEvent struct {
	PrevSecret string
	NextSecret string
	PrevPin    string
	NextPin    string
}

// RuntimeConfig manages live configuration and path authorization.
type RuntimeConfig struct {
	autoMu            sync.Mutex // 串行化自动目录扫描，不占用配置写锁做磁盘发现。
	autoRoots         []string
	stdioRoots        []string
	mu                sync.RWMutex
	baseEnv           map[string]string
	overrides         map[string]string
	state             ConfigState
	lastEnvMtime      time.Time
	lastEnvSize       int64
	lastReloadCheckAt time.Time
	secretListeners   []func(SecretRotationEvent)
}

// IsPrivateRuntimeSegment reports whether a single file or directory name is a private LocalMCP runtime path.
func IsPrivateRuntimeSegment(name string) bool {
	seg := name
	if runtime.GOOS == "windows" {
		if idx := strings.IndexByte(seg, ':'); idx >= 0 {
			seg = seg[:idx]
		}
		seg = strings.TrimRight(seg, ". ")
	}
	return privatePathSegmentRe.MatchString(seg)
}

// TruncateUTF8Bytes truncates s to at most maxBytes without splitting a multi-byte UTF-8 rune.
func TruncateUTF8Bytes(s string, maxBytes int) (string, bool) {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s, false
	}
	cut := maxBytes
	for cut > 0 && cut > maxBytes-4 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	if cut == 0 && !utf8.RuneStart(s[0]) {
		cut = maxBytes
	}
	return s[:cut], true
}

// TrimUTF8TailBytes keeps at most the trailing maxBytes of s, advancing past any partial leading UTF-8 rune.
func TrimUTF8TailBytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	start := len(s) - maxBytes
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:]
}

// PlatformLabel returns a human-readable OS label.
func PlatformLabel(goos string) string {
	switch goos {
	case "darwin":
		return "macOS"
	case "windows", "win32":
		return "Windows"
	case "android":
		return "Android"
	case "linux":
		return "Linux"
	default:
		return goos
	}
}

// NodePlatform maps Go GOOS to Node.js process.platform naming for UI/API compatibility.
func NodePlatform(goos string) string {
	if goos == "windows" {
		return "win32"
	}
	return goos
}

// StripWindowsVerbatimPrefix strips Windows verbatim path prefixes (`\\?\`, `\\?\UNC\`,
// `//?/`, `//?/UNC/`) so legitimate paths are not misclassified as outside LOCAL_CONTROL_ROOTS.
func StripWindowsVerbatimPrefix(inputPath string) string {
	s := inputPath
	if s == "" {
		return s
	}
	lower := strings.ToLower(s)
	switch {
	case strings.HasPrefix(lower, `\\?\unc\`):
		return `\\` + s[8:]
	case strings.HasPrefix(lower, `//?/unc/`):
		return `//` + s[8:]
	case strings.HasPrefix(s, `\\?\`):
		return s[4:]
	case strings.HasPrefix(s, `//?/`):
		return s[4:]
	default:
		return s
	}
}

var sensitivePathDirNames = map[string]struct{}{
	".ssh": {}, ".gnupg": {}, ".aws": {}, ".kube": {}, ".azure": {},
	".password-store": {}, ".1password": {},
}

var sensitivePathFileNames = map[string]struct{}{
	".npmrc": {}, ".pypirc": {}, ".netrc": {}, "_netrc": {},
	".git-credentials": {}, "id_rsa": {}, "id_ed25519": {}, "id_ecdsa": {}, "id_dsa": {},
	"credentials.json": {}, "master.key": {},
}

var sensitiveSubpathFragments = []string{
	"/.docker/config.json",
	"/appdata/roaming/microsoft/credentials",
	"/appdata/local/microsoft/credentials",
	"/appdata/roaming/microsoft/vault",
	"/appdata/roaming/microsoft/protect",
	"/appdata/local/google/chrome/user data",
	"/appdata/local/microsoft/edge/user data",
	"/appdata/local/bravesoftware/brave-browser/user data",
	"/library/keychains",
	"/library/application support/google/chrome",
	"/library/application support/microsoft edge",
	"/etc/shadow",
	"/etc/gshadow",
	"/etc/sudoers",
}

// IsSensitivePath reports whether p points to a well-known credential, key, or
// browser secret directory/file guarded by SENSITIVE_PATH_GUARD.
func IsSensitivePath(p string) bool {
	cleaned := StripWindowsVerbatimPrefix(strings.TrimSpace(p))
	if cleaned == "" {
		return false
	}
	norm := strings.ToLower(strings.ReplaceAll(filepath.Clean(cleaned), `\`, "/"))
	for _, frag := range sensitiveSubpathFragments {
		if strings.Contains(norm, frag) && (strings.HasSuffix(norm, frag) || strings.Contains(norm, frag+"/")) {
			return true
		}
	}
	parts := strings.Split(norm, "/")
	for i, seg := range parts {
		if seg == "" {
			continue
		}
		if _, ok := sensitivePathDirNames[seg]; ok {
			return true
		}
		if i == len(parts)-1 {
			if _, ok := sensitivePathFileNames[seg]; ok {
				return true
			}
			if strings.HasPrefix(seg, ".env") && (seg == ".env" || strings.HasPrefix(seg, ".env.")) {
				return true
			}
		}
	}
	return false
}

// ExpandHome expands leading ~ or ~/ / ~\ to the user's home directory and strips Windows verbatim prefixes.
func ExpandHome(inputPath string) string {
	inputPath = StripWindowsVerbatimPrefix(inputPath)
	if inputPath == "" {
		return inputPath
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return inputPath
	}
	if inputPath == "~" {
		return home
	}
	if strings.HasPrefix(inputPath, "~/") || strings.HasPrefix(inputPath, `~\`) {
		return filepath.Join(home, inputPath[2:])
	}
	return inputPath
}

var silentCLIEnvDefaults = [][2]string{
	{"AGY_CLI_DISABLE_AUTO_UPDATE", "true"},
	{"NO_UPDATE_NOTIFIER", "1"},
	{"DOUBAO_CLI_NO_UPDATE_CHECK", "1"},
}

// ChildEnvironment returns a sanitized environment slice for child processes.
func ChildEnvironment() []string {
	return sanitizeEnvSlice(os.Environ())
}

// BuildSilentCLIEnv returns a sanitized environment slice for background CLI
// probes and agent invocations with auto-updater / update-notifier flags
// defaulted off unless explicitly set by the caller.
func BuildSilentCLIEnv(baseEnv []string) []string {
	if baseEnv == nil {
		baseEnv = os.Environ()
	}
	out := sanitizeEnvSlice(baseEnv)
	present := make(map[string]bool, len(silentCLIEnvDefaults))
	for _, entry := range out {
		idx := strings.IndexByte(entry, '=')
		if idx <= 0 {
			continue
		}
		k := strings.ToUpper(entry[:idx])
		v := entry[idx+1:]
		if v != "" {
			present[k] = true
		}
	}
	for _, kv := range silentCLIEnvDefaults {
		if !present[strings.ToUpper(kv[0])] {
			out = append(out, kv[0]+"="+kv[1])
		}
	}
	return out
}

func sanitizeEnvSlice(raw []string) []string {
	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		idx := strings.IndexByte(entry, '=')
		if idx <= 0 {
			continue
		}
		key := entry[:idx]
		if stripEnvKeyRe.MatchString(key) {
			continue
		}
		out = append(out, entry)
	}
	return out
}

// IsQuickTunnelMode checks if tunnelMode is an ephemeral quick-tunnel provider.
func IsQuickTunnelMode(rawMode string) bool {
	switch strings.ToLower(strings.TrimSpace(rawMode)) {
	case "cloudflare", "cloudflare_quick", "tunnl_gg", "localhost_run":
		return true
	default:
		return false
	}
}

// ParseDotEnv parses a .env file into a key-value map.
func ParseDotEnv(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	res := make(map[string]string)
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 4*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:eq])
		val := strings.TrimSpace(line[eq+1:])
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			quote := val[0]
			val = val[1 : len(val)-1]
			if quote == '"' && strings.IndexByte(val, '\\') >= 0 {
				var ub strings.Builder
				ub.Grow(len(val))
				for i := 0; i < len(val); i++ {
					if val[i] == '\\' && i+1 < len(val) {
						i++
						switch val[i] {
						case 'n':
							ub.WriteByte('\n')
						case 'r':
							ub.WriteByte('\r')
						case 't':
							ub.WriteByte('\t')
						case '"':
							ub.WriteByte('"')
						case '\\':
							ub.WriteByte('\\')
						default:
							ub.WriteByte('\\')
							ub.WriteByte(val[i])
						}
					} else {
						ub.WriteByte(val[i])
					}
				}
				val = ub.String()
			}
		}
		res[key] = val
	}
	return res, scanner.Err()
}

// WriteDotEnv atomically writes key-value pairs to a .env file.
func WriteDotEnv(path string, values map[string]string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var sb strings.Builder
	for _, k := range keys {
		v := values[k]
		if strings.ContainsAny(v, " \t\r\n#\"'") {
			escaped := strings.ReplaceAll(v, `\`, `\\`)
			escaped = strings.ReplaceAll(escaped, `"`, `\"`)
			escaped = strings.ReplaceAll(escaped, "\r", `\r`)
			escaped = strings.ReplaceAll(escaped, "\n", `\n`)
			escaped = strings.ReplaceAll(escaped, "\t", `\t`)
			sb.WriteString(fmt.Sprintf("%s=\"%s\"\n", k, escaped))
		} else {
			sb.WriteString(fmt.Sprintf("%s=%s\n", k, v))
		}
	}
	// 临时文件必须和目标同目录；替换失败时不能退回直接截断旧配置。
	tmp, err := os.CreateTemp(filepath.Dir(path), ".env.*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, writeErr := tmp.WriteString(sb.String())
	closeErr := tmp.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(tmp.Name(), path)
}

func resolveServerName(rawValue, goos, deviceName string) string {
	custom := strings.TrimSpace(rawValue)
	if custom != "" {
		custom, _ = TruncateUTF8Bytes(custom, 80)
		return custom
	}
	if name := strings.TrimSpace(deviceName); name != "" {
		return fmt.Sprintf("LocalMCP (%s)", name)
	}
	return fmt.Sprintf("LocalMCP (%s)", PlatformLabel(goos))
}

// DetectLocalDrives returns all existing local drive roots on Windows (e.g. C:\, D:\)
// or ["/"] on Unix-like systems.
func DetectLocalDrives() []string {
	if runtime.GOOS == "windows" {
		drives := make([]string, 0, 8)
		for ch := 'A'; ch <= 'Z'; ch++ {
			root := fmt.Sprintf("%c:\\", ch)
			if _, err := os.Stat(root); err == nil {
				drives = append(drives, root)
			}
		}
		return drives
	}
	return []string{"/"}
}

// NormalizeRoots cleans, resolves to absolute paths, and deduplicates a list of root paths.
func NormalizeRoots(cwd string, raw []string) []string {
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, p := range raw {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		// On Windows, normalize bare drive letter like "E:" to "E:\"
		if runtime.GOOS == "windows" && len(p) == 2 && p[1] == ':' &&
			((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')) {
			p = strings.ToUpper(p[:1]) + `:\`
		}
		expanded := ExpandHome(p)
		if !filepath.IsAbs(expanded) {
			expanded = filepath.Join(cwd, expanded)
		}
		abs, err := filepath.Abs(expanded)
		if err != nil {
			continue
		}
		key := abs
		if runtime.GOOS == "windows" {
			key = strings.ToLower(abs)
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, abs)
	}
	return out
}

func parseRoots(cwd, rawValue string, configured bool) []string {
	if !configured {
		drives := DetectLocalDrives()
		if len(drives) > 0 {
			return drives
		}
		return []string{cwd}
	}
	if strings.TrimSpace(rawValue) == "" {
		return []string{}
	}
	return NormalizeRoots(cwd, strings.Split(rawValue, string(os.PathListSeparator)))
}

func parseCSV(raw string, lower bool, maxItems int) []string {
	if strings.TrimSpace(raw) == "" {
		return []string{}
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if lower {
			p = strings.ToLower(p)
		}
		out = append(out, p)
		if maxItems > 0 && len(out) >= maxItems {
			break
		}
	}
	return out
}

func parseSafeExecutables(raw string) map[string]struct{} {
	list := defaultSafeExecutables
	if strings.TrimSpace(raw) != "" {
		list = parseCSV(raw, false, 0)
	}
	m := make(map[string]struct{}, len(list))
	for _, item := range list {
		m[item] = struct{}{}
		if runtime.GOOS == "windows" {
			m[strings.ToLower(item)] = struct{}{}
		}
	}
	return m
}

func parseIntEnv(raw string, fallback int) int {
	if v, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && v > 0 {
		return v
	}
	return fallback
}

// NewRuntimeConfig initializes RuntimeConfig from cwd and environment/.env.
func NewRuntimeConfig(cwd string) *RuntimeConfig {
	return NewRuntimeConfigWithOverrides(cwd, nil)
}

// NewRuntimeConfigWithOverrides initializes RuntimeConfig with explicit CLI flag overrides
// that take precedence over .env and OS environment variables until modified via PersistToEnv.
func NewRuntimeConfigWithOverrides(cwd string, overrides map[string]string) *RuntimeConfig {
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	baseEnv := make(map[string]string)
	for _, kv := range os.Environ() {
		if idx := strings.IndexByte(kv, '='); idx > 0 {
			baseEnv[kv[:idx]] = kv[idx+1:]
		}
	}
	var ovCopy map[string]string
	if len(overrides) > 0 {
		ovCopy = make(map[string]string, len(overrides))
		for k, v := range overrides {
			ovCopy[k] = v
		}
	}

	envFilePath := filepath.Join(cwd, ".env")
	if custom := strings.TrimSpace(baseEnv["DOTENV_CONFIG_PATH"]); custom != "" {
		if filepath.IsAbs(custom) {
			envFilePath = custom
		} else {
			envFilePath = filepath.Join(cwd, custom)
		}
	}

	merged := make(map[string]string, len(baseEnv)+32)
	if parsed, err := ParseDotEnv(envFilePath); err == nil {
		for k, v := range parsed {
			merged[k] = v
		}
	}
	for k, v := range baseEnv {
		merged[k] = v
	}
	for k, v := range ovCopy {
		merged[k] = v
	}

	runtimeDir := merged["LOCALMCP_RUNTIME_DIR"]
	if runtimeDir == "" {
		runtimeDir = cwd
	}
	artifactDir := filepath.Join(runtimeDir, ".mcp-artifacts")
	auditDir := filepath.Join(runtimeDir, ".mcp-audit")
	guideFilePath := strings.TrimSpace(merged["MCP_GUIDE_FILE"])
	if guideFilePath == "" {
		guideFilePath = filepath.Join(cwd, "GUIDE.md")
	}

	secretKey := strings.TrimSpace(merged["SECRET_KEY"])
	if secretKey == "" {
		keyFile := filepath.Join(artifactDir, "secret-key.txt")
		if b, err := os.ReadFile(keyFile); err == nil && strings.TrimSpace(string(b)) != "" {
			secretKey = strings.TrimSpace(string(b))
		} else {
			buf := make([]byte, 24)
			_, _ = rand.Read(buf)
			secretKey = hex.EncodeToString(buf)
			_ = os.MkdirAll(artifactDir, 0o700)
			_ = os.WriteFile(keyFile, []byte(secretKey), 0o600)
		}
	}

	runtimeOS := DetectRuntimeOS(merged)
	deviceName := ResolveDeviceName(merged, runtimeOS)
	instanceID := SanitizeProfileSlug(merged["LOCALMCP_INSTANCE_ID"])
	ident := ResolveOrCreateDeviceID(artifactDir, runtimeOS, instanceID)
	connMode := "tunnel"
	if merged["CONNECTION_MODE"] == "local" {
		connMode = "local"
	}
	host := strings.TrimSpace(merged["HOST"])
	if host == "" || connMode == "local" {
		host = "127.0.0.1"
	}
	mcpPath := strings.TrimSpace(merged["MCP_PATH"])
	if mcpPath == "" {
		mcpPath = "/mcp"
	}
	allowAppleDefault := "0"
	if runtime.GOOS == "darwin" {
		allowAppleDefault = "1"
	}
	allowApple := merged["ALLOW_APPLESCRIPT"]
	if allowApple == "" {
		allowApple = allowAppleDefault
	}
	allowAgents := merged["ALLOW_AGENTS"]
	if allowAgents == "" {
		allowAgents = "1"
	}
	sensitiveGuard := true
	if v, ok := merged["SENSITIVE_PATH_GUARD"]; ok && strings.TrimSpace(v) != "" {
		sensitiveGuard = strings.TrimSpace(v) != "0" && !strings.EqualFold(strings.TrimSpace(v), "false")
	}
	tunnelMode := strings.ToLower(strings.TrimSpace(merged["TUNNEL_MODE"]))
	frpProxyType := strings.ToLower(strings.TrimSpace(merged["FRP_PROXY_TYPE"]))
	if frpProxyType == "" {
		frpProxyType = "http"
	}
	uiLang := i18n.NormalizeSetting(merged["UI_LANGUAGE"])
	if uiLang == "" {
		uiLang = "auto"
	}
	i18n.SetDefault(uiLang)

	defaultModelEnv := make(map[string]string)
	for k, v := range merged {
		if defaultModelEnvRe.MatchString(k) && strings.TrimSpace(v) != "" {
			defaultModelEnv[k] = strings.TrimSpace(v)
		}
	}

	rootsRaw, rootsConfigured := merged["LOCAL_CONTROL_ROOTS"]
	autoOpenBrowser := true
	if v, ok := merged["AUTO_OPEN_BROWSER"]; ok && strings.TrimSpace(v) != "" {
		autoOpenBrowser = strings.TrimSpace(v) != "0" && !strings.EqualFold(strings.TrimSpace(v), "false")
	}
	if strings.TrimSpace(merged["LOCALMCP_NO_OPEN"]) == "1" {
		autoOpenBrowser = false
	}
	hideWindow := runtime.GOOS == "windows"
	if v, ok := merged["HIDE_WINDOW"]; ok && strings.TrimSpace(v) != "" {
		hideWindow = strings.TrimSpace(v) != "0" && !strings.EqualFold(strings.TrimSpace(v), "false")
	}
	hideTaskWindows := true
	if v, ok := merged["HIDE_TASK_WINDOWS"]; ok && strings.TrimSpace(v) != "" {
		hideTaskWindows = strings.TrimSpace(v) != "0" && !strings.EqualFold(strings.TrimSpace(v), "false")
	}
	debugMode := false
	if v, ok := merged["LOCAL_MCP_DEBUG"]; ok && strings.TrimSpace(v) != "" {
		debugMode = strings.TrimSpace(v) == "1" || strings.EqualFold(strings.TrimSpace(v), "true")
	} else if v, ok := merged["DEBUG_MODE"]; ok && strings.TrimSpace(v) != "" {
		debugMode = strings.TrimSpace(v) == "1" || strings.EqualFold(strings.TrimSpace(v), "true")
	}
	SetDebugMode(debugMode)

	rc := &RuntimeConfig{
		baseEnv:   baseEnv,
		overrides: ovCopy,
		state: ConfigState{
			Cwd:                     cwd,
			Platform:                NodePlatform(runtimeOS),
			InstanceID:              instanceID,
			DeviceID:                ident.DeviceID,
			DeviceName:              deviceName,
			Version:                 Version,
			StartedAt:               time.Now().UTC(),
			EnvFilePath:             envFilePath,
			ArtifactDir:             artifactDir,
			AuditDir:                auditDir,
			GuideFilePath:           guideFilePath,
			Port:                    parseIntEnv(merged["PORT"], 8787),
			ConnectionMode:          connMode,
			LocalHTTPS:              merged["LOCAL_HTTPS"] == "1" || strings.EqualFold(strings.TrimSpace(merged["LOCAL_HTTPS"]), "true"),
			LocalTLSCert:            ExpandHome(strings.TrimSpace(merged["LOCAL_TLS_CERT"])),
			LocalTLSKey:             ExpandHome(strings.TrimSpace(merged["LOCAL_TLS_KEY"])),
			LocalTLSHosts:           parseCSV(merged["LOCAL_TLS_HOSTS"], false, 32),
			PrimarySkillDir:         ExpandHome(merged["PRIMARY_SKILL_DIR"]),
			EnabledSkills:           parseCSV(merged["ENABLED_SKILLS"], false, 0),
			DisabledSkills:          parseCSV(merged["DISABLED_SKILLS"], false, 0),
			PinnedSkills:            parseCSV(merged["PINNED_SKILLS"], false, 0),
			PluginSkillsMode:        NormalizePluginSkillsMode(merged["PLUGIN_SKILLS_MODE"]),
			SkillModes:              parseSkillModesCSV(merged["SKILL_MODES"]),
			DisabledSessionEngines:  parseCSV(merged["DISABLED_SESSION_ENGINES"], true, 0),
			Host:                    host,
			McpPath:                 mcpPath,
			SecretKey:               secretKey,
			PublicMcpURL:            strings.TrimSpace(merged["PUBLIC_MCP_URL"]),
			CustomIconPath:          ExpandHome(strings.TrimSpace(merged["LOCAL_MCP_CUSTOM_ICON"])),
			TunnelMode:              tunnelMode,
			FrpProxyType:            frpProxyType,
			QuickTunnel:             connMode != "local" && IsQuickTunnelMode(tunnelMode),
			AutoOpenBrowser:         autoOpenBrowser,
			HideWindow:              hideWindow,
			HideTaskWindows:         hideTaskWindows,
			DebugMode:               debugMode,
			CFTunnelToken:           strings.TrimSpace(merged["CF_TUNNEL_TOKEN"]),
			CFTunnelHostname:        strings.TrimSpace(merged["CF_TUNNEL_HOSTNAME"]),
			FRPServerAddr:           strings.TrimSpace(merged["FRP_SERVER_ADDR"]),
			FRPServerPort:           parseIntEnv(merged["FRP_SERVER_PORT"], 7000),
			FRPAuthToken:            strings.TrimSpace(merged["FRP_AUTH_TOKEN"]),
			FRPCustomDomain:         strings.TrimSpace(merged["FRP_CUSTOM_DOMAIN"]),
			TSAuthKey:               strings.TrimSpace(merged["TS_AUTHKEY"]),
			TSHostname:              strings.TrimSpace(merged["TS_HOSTNAME"]),
			P2PPort:                 parseIntEnv(merged["P2P_PORT"], 0),
			P2PSignalURL:            strings.TrimSpace(merged["P2P_SIGNAL_URL"]),
			P2PSTUNServers:          strings.TrimSpace(merged["P2P_STUN_SERVERS"]),
			P2PUPnP:                 merged["P2P_UPNP"] == "1" || strings.EqualFold(strings.TrimSpace(merged["P2P_UPNP"]), "true"),
			P2PExternalHost:         strings.TrimSpace(merged["P2P_EXTERNAL_HOST"]),
			P2PExternalPort:         parseIntEnv(merged["P2P_EXTERNAL_PORT"], 0),
			ServerName:              resolveServerName(merged["MCP_SERVER_NAME"], runtimeOS, deviceName),
			UILanguage:              uiLang,
			DefaultShell:            NormalizeDefaultShell(merged["DEFAULT_SHELL"]),
			GuideSourceMode:         strings.ToLower(strings.TrimSpace(merged["GUIDE_SOURCE_MODE"])),
			GuideSourceFile:         ExpandHome(strings.TrimSpace(merged["GUIDE_SOURCE_FILE"])),
			AllowedRoots:            parseRoots(cwd, rootsRaw, rootsConfigured),
			AllowWrites:             merged["ALLOW_WRITES"] == "1",
			AllowShell:              merged["ALLOW_SHELL"] == "1",
			AllowUnsafeShell:        merged["ALLOW_UNSAFE_SHELL"] == "1",
			AllowScreenshot:         merged["ALLOW_SCREENSHOT"] == "1",
			AllowOpen:               merged["ALLOW_OPEN"] == "1",
			AllowAppleScript:        allowApple == "1",
			AllowGui:                merged["ALLOW_GUI"] == "1",
			AllowAgents:             allowAgents == "1",
			SensitivePathGuard:      sensitiveGuard,
			GeminiNativeApproval:    merged["GEMINI_NATIVE_APPROVAL"] == "1" || strings.EqualFold(strings.TrimSpace(merged["GEMINI_NATIVE_APPROVAL"]), "true"),
			AutoSyncClaudeMCP:       merged["AUTO_SYNC_CLAUDE_MCP"] == "1" || strings.EqualFold(strings.TrimSpace(merged["AUTO_SYNC_CLAUDE_MCP"]), "true"),
			AutoEnableSkills:        merged["AUTO_ENABLE_SKILLS"] == "1" || strings.EqualFold(strings.TrimSpace(merged["AUTO_ENABLE_SKILLS"]), "true"),
			EnableClaudeHooks:       strings.TrimSpace(merged["ENABLE_CLAUDE_HOOKS"]) != "0" && !strings.EqualFold(strings.TrimSpace(merged["ENABLE_CLAUDE_HOOKS"]), "false"),
			PlanModeGate:            merged["PLAN_MODE_GATE"] == "1" || strings.EqualFold(strings.TrimSpace(merged["PLAN_MODE_GATE"]), "true"),
			PlanModeWhitelist:       parsePlanModeWhitelist(merged["PLAN_MODE_WHITELIST"]),
			PlanModeTurnIdleSeconds: parsePlanModeTurnIdleSeconds(merged),
			PlanModePrompt:          loadPlanModePrompt(artifactDir),
			ControlPin:              merged["LOCAL_CONTROL_PIN"],
			RequireOAuthApprovalPin: merged["OAUTH_REQUIRE_APPROVAL_PIN"] == "1",
			OAuthTokenTTLSeconds:    parseIntEnv(merged["OAUTH_TOKEN_TTL_SECONDS"], 2592000),
			MaxCommandOutputChars:   parseIntEnv(merged["MAX_COMMAND_OUTPUT_CHARS"], 20000),
			MaxReadBytes:            parseIntEnv(merged["MAX_READ_BYTES"], 262144),
			MaxDirectoryEntries:     parseIntEnv(merged["MAX_DIRECTORY_ENTRIES"], 500),
			CommandTimeoutMs:        parseIntEnv(merged["COMMAND_TIMEOUT_MS"], 15000),
			SafeExecutables:         parseSafeExecutables(merged["SAFE_EXECUTABLES"]),
			DefaultModelEnv:         defaultModelEnv,
			ConfigGeneration:        1,
		},
	}
	if st, err := os.Stat(envFilePath); err == nil {
		rc.lastEnvMtime = st.ModTime()
		rc.lastEnvSize = st.Size()
	}
	rc.SyncAutoAllowedDirs()
	return rc
}

// NormalizePluginSkillsMode normalizes PLUGIN_SKILLS_MODE ("deferred" default, "summary", or "full").
func NormalizePluginSkillsMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "summary":
		return "summary"
	case "full":
		return "full"
	default:
		return "deferred"
	}
}

// NormalizeSkillContextModeOverride 将单技能显式上下文模式覆盖规范化为 "expanded"、"folded" 或 "manual-only"；无效或空值返回 ""。
func NormalizeSkillContextModeOverride(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "expanded", "full", "always":
		return "expanded"
	case "folded", "deferred", "name-only":
		return "folded"
	case "manual-only", "manual", "user-invocable-only":
		return "manual-only"
	default:
		return ""
	}
}

// NormalizeSkillModesMap 规范化并复制单技能上下文模式覆盖映射，返回非 nil 的 map。
func NormalizeSkillModesMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for rawKey, rawMode := range in {
		key := strings.ToLower(strings.TrimSpace(rawKey))
		if key == "" || strings.ContainsAny(key, ",\r\n") {
			continue
		}
		if mode := NormalizeSkillContextModeOverride(rawMode); mode != "" {
			out[key] = mode
		}
	}
	return out
}

func parseSkillModesCSV(raw string) map[string]string {
	out := make(map[string]string)
	if strings.TrimSpace(raw) == "" {
		return out
	}
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		eq := strings.LastIndexByte(entry, '=')
		if eq <= 0 || eq >= len(entry)-1 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(entry[:eq]))
		if key == "" || strings.ContainsAny(key, ",\r\n") {
			continue
		}
		if mode := NormalizeSkillContextModeOverride(entry[eq+1:]); mode != "" {
			out[key] = mode
		}
	}
	return out
}

func formatSkillModesCSV(m map[string]string) string {
	norm := NormalizeSkillModesMap(m)
	if len(norm) == 0 {
		return ""
	}
	keys := make([]string, 0, len(norm))
	for k := range norm {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+norm[k])
	}
	return strings.Join(parts, ",")
}

// State returns a snapshot copy of the current ConfigState.
func (rc *RuntimeConfig) State() ConfigState {
	rc.mu.RLock()
	defer rc.mu.RUnlock()
	s := rc.snapshotLocked()
	if len(s.AllowedRoots) > 0 {
		s.AllowedRoots = append(s.AllowedRoots, rc.autoRoots...)
		s.autoRootCount = len(rc.autoRoots)
	}
	return s
}

func (rc *RuntimeConfig) snapshotLocked() ConfigState {
	cp := rc.state
	cp.LocalTLSHosts = append([]string(nil), rc.state.LocalTLSHosts...)
	cp.AllowedRoots = append([]string(nil), rc.state.AllowedRoots...)
	cp.EnabledSkills = append([]string(nil), rc.state.EnabledSkills...)
	cp.DisabledSkills = append([]string(nil), rc.state.DisabledSkills...)
	cp.PinnedSkills = append([]string(nil), rc.state.PinnedSkills...)
	cp.SkillModes = maps.Clone(rc.state.SkillModes)
	cp.DisabledSessionEngines = append([]string(nil), rc.state.DisabledSessionEngines...)
	cp.PlanModeWhitelist = append([]string(nil), rc.state.PlanModeWhitelist...)
	return cp
}

// UpdateState mutates runtime config fields safely (used by admin API / CLI).
func (rc *RuntimeConfig) UpdateState(fn func(s *ConfigState)) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	roots := slices.Clone(rc.state.AllowedRoots)
	fn(&rc.state)
	if !slices.Equal(roots, rc.state.AllowedRoots) {
		rc.autoRoots, rc.stdioRoots = nil, nil
	}
	SetDebugMode(rc.state.DebugMode)
	rc.state.ConfigGeneration++
}

// SetSecretKey updates SECRET_KEY in memory, syncs secret-key.txt if present,
// and notifies registered rotation listeners.
func (rc *RuntimeConfig) SetSecretKey(nextKey string) {
	rc.mu.Lock()
	prevSecret := rc.state.SecretKey
	prevPin := rc.state.ControlPin
	rc.state.SecretKey = nextKey
	rc.state.ConfigGeneration++
	artifactDir := rc.state.ArtifactDir
	listeners := append([]func(SecretRotationEvent){}, rc.secretListeners...)
	rc.mu.Unlock()

	if artifactDir != "" {
		_ = os.MkdirAll(artifactDir, 0o700)
		_ = os.WriteFile(filepath.Join(artifactDir, "secret-key.txt"), []byte(nextKey), 0o600)
	}
	if prevSecret != nextKey {
		ev := SecretRotationEvent{
			PrevSecret: prevSecret,
			NextSecret: nextKey,
			PrevPin:    prevPin,
			NextPin:    prevPin,
		}
		for _, fn := range listeners {
			fn(ev)
		}
	}
}

// OnSecretRotated registers a listener called whenever SECRET_KEY or LOCAL_CONTROL_PIN changes.
func (rc *RuntimeConfig) OnSecretRotated(fn func(SecretRotationEvent)) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	rc.secretListeners = append(rc.secretListeners, fn)
}

// Reload checks the .env file and hot-reloads mutable settings if modified.
func (rc *RuntimeConfig) Reload(force bool) bool {
	rc.mu.Lock()
	now := time.Now()
	if !force && now.Sub(rc.lastReloadCheckAt) < 50*time.Millisecond {
		rc.mu.Unlock()
		return false
	}
	rc.lastReloadCheckAt = now
	envPath := rc.state.EnvFilePath
	st, err := os.Stat(envPath)
	if err != nil {
		rc.mu.Unlock()
		return false
	}
	if !force && st.ModTime().Equal(rc.lastEnvMtime) && st.Size() == rc.lastEnvSize {
		rc.mu.Unlock()
		return false
	}
	parsed, err := ParseDotEnv(envPath)
	if err != nil {
		rc.state.LastReloadError = err.Error()
		rc.mu.Unlock()
		return false
	}
	rc.lastEnvMtime = st.ModTime()
	rc.lastEnvSize = st.Size()

	pick := func(key string) (string, bool) {
		if v, ok := rc.overrides[key]; ok {
			return v, true
		}
		if v, ok := parsed[key]; ok {
			return v, true
		}
		v, ok := rc.baseEnv[key]
		return v, ok
	}
	pickVal := func(key string) string {
		v, _ := pick(key)
		return v
	}

	prevSecret := rc.state.SecretKey
	prevPin := rc.state.ControlPin

	rc.state.AllowWrites = pickVal("ALLOW_WRITES") == "1"
	rc.state.AllowShell = pickVal("ALLOW_SHELL") == "1"
	rc.state.AllowUnsafeShell = pickVal("ALLOW_UNSAFE_SHELL") == "1"
	rc.state.AllowScreenshot = pickVal("ALLOW_SCREENSHOT") == "1"
	rc.state.AllowOpen = pickVal("ALLOW_OPEN") == "1"
	if v, ok := pick("ALLOW_APPLESCRIPT"); ok {
		rc.state.AllowAppleScript = v == "1"
	} else {
		rc.state.AllowAppleScript = runtime.GOOS == "darwin"
	}
	rc.state.AllowGui = pickVal("ALLOW_GUI") == "1"
	if v, ok := pick("ALLOW_AGENTS"); ok {
		rc.state.AllowAgents = v == "1"
	} else {
		rc.state.AllowAgents = true
	}
	if v, ok := pick("SENSITIVE_PATH_GUARD"); ok && strings.TrimSpace(v) != "" {
		rc.state.SensitivePathGuard = strings.TrimSpace(v) != "0" && !strings.EqualFold(strings.TrimSpace(v), "false")
	} else {
		rc.state.SensitivePathGuard = true
	}
	if v, ok := pick("GEMINI_NATIVE_APPROVAL"); ok {
		rc.state.GeminiNativeApproval = strings.TrimSpace(v) == "1" || strings.EqualFold(strings.TrimSpace(v), "true")
	}
	if v, ok := pick("AUTO_SYNC_CLAUDE_MCP"); ok {
		rc.state.AutoSyncClaudeMCP = strings.TrimSpace(v) == "1" || strings.EqualFold(strings.TrimSpace(v), "true")
	}
	if v, ok := pick("AUTO_ENABLE_SKILLS"); ok {
		rc.state.AutoEnableSkills = strings.TrimSpace(v) == "1" || strings.EqualFold(strings.TrimSpace(v), "true")
	}
	if v, ok := pick("ENABLE_CLAUDE_HOOKS"); ok && strings.TrimSpace(v) != "" {
		rc.state.EnableClaudeHooks = strings.TrimSpace(v) != "0" && !strings.EqualFold(strings.TrimSpace(v), "false")
	} else {
		rc.state.EnableClaudeHooks = true
	}
	if v, ok := pick("PLAN_MODE_GATE"); ok {
		rc.state.PlanModeGate = strings.TrimSpace(v) == "1" || strings.EqualFold(strings.TrimSpace(v), "true")
	}
	if v, ok := pick("PLAN_MODE_WHITELIST"); ok {
		rc.state.PlanModeWhitelist = parsePlanModeWhitelist(v)
	} else if len(rc.state.PlanModeWhitelist) == 0 {
		rc.state.PlanModeWhitelist = DefaultPlanModeWhitelist()
	}
	if v, ok := pick("PLAN_MODE_TURN_IDLE_SECONDS"); ok && strings.TrimSpace(v) != "" {
		rc.state.PlanModeTurnIdleSeconds = clampPlanModeTurnIdleSeconds(parseIntEnv(v, DefaultPlanModeTurnIdleSecs))
	} else if v, ok := pick("PLAN_MODE_IDLE_MINUTES"); ok && strings.TrimSpace(v) != "" {
		mins := parseIntEnv(v, 0)
		if mins > 0 {
			rc.state.PlanModeTurnIdleSeconds = clampPlanModeTurnIdleSeconds(mins * 60)
		}
	} else if rc.state.PlanModeTurnIdleSeconds <= 0 {
		rc.state.PlanModeTurnIdleSeconds = DefaultPlanModeTurnIdleSecs
	}
	rc.state.PlanModePrompt = loadPlanModePrompt(rc.state.ArtifactDir)
	rc.state.ControlPin = pickVal("LOCAL_CONTROL_PIN")
	rc.state.RequireOAuthApprovalPin = pickVal("OAUTH_REQUIRE_APPROVAL_PIN") == "1"
	rc.state.PublicMcpURL = strings.TrimSpace(pickVal("PUBLIC_MCP_URL"))
	rc.state.CustomIconPath = ExpandHome(strings.TrimSpace(pickVal("LOCAL_MCP_CUSTOM_ICON")))
	rc.state.PrimarySkillDir = ExpandHome(pickVal("PRIMARY_SKILL_DIR"))
	rc.state.EnabledSkills = parseCSV(pickVal("ENABLED_SKILLS"), false, 0)
	rc.state.DisabledSkills = parseCSV(pickVal("DISABLED_SKILLS"), false, 0)
	rc.state.PinnedSkills = parseCSV(pickVal("PINNED_SKILLS"), false, 0)
	rc.state.PluginSkillsMode = NormalizePluginSkillsMode(pickVal("PLUGIN_SKILLS_MODE"))
	rc.state.SkillModes = parseSkillModesCSV(pickVal("SKILL_MODES"))
	rc.state.DisabledSessionEngines = parseCSV(pickVal("DISABLED_SESSION_ENGINES"), true, 0)
	if sk := strings.TrimSpace(pickVal("SECRET_KEY")); sk != "" {
		rc.state.SecretKey = sk
	}
	if cm := strings.TrimSpace(pickVal("CONNECTION_MODE")); cm == "local" || cm == "tunnel" {
		rc.state.ConnectionMode = cm
	}
	if v, ok := pick("LOCAL_HTTPS"); ok {
		rc.state.LocalHTTPS = strings.TrimSpace(v) == "1" || strings.EqualFold(strings.TrimSpace(v), "true")
	}
	if v, ok := pick("LOCAL_TLS_CERT"); ok {
		rc.state.LocalTLSCert = ExpandHome(strings.TrimSpace(v))
	}
	if v, ok := pick("LOCAL_TLS_KEY"); ok {
		rc.state.LocalTLSKey = ExpandHome(strings.TrimSpace(v))
	}
	if v, ok := pick("LOCAL_TLS_HOSTS"); ok {
		rc.state.LocalTLSHosts = parseCSV(v, false, 32)
	}
	rc.state.TunnelMode = strings.ToLower(strings.TrimSpace(pickVal("TUNNEL_MODE")))
	if fp := strings.ToLower(strings.TrimSpace(pickVal("FRP_PROXY_TYPE"))); fp != "" {
		rc.state.FrpProxyType = fp
	}
	rc.state.QuickTunnel = rc.state.ConnectionMode != "local" && IsQuickTunnelMode(rc.state.TunnelMode)
	if v, ok := pick("AUTO_OPEN_BROWSER"); ok && strings.TrimSpace(v) != "" {
		rc.state.AutoOpenBrowser = strings.TrimSpace(v) != "0" && !strings.EqualFold(strings.TrimSpace(v), "false")
	}
	if v, ok := pick("HIDE_WINDOW"); ok && strings.TrimSpace(v) != "" {
		rc.state.HideWindow = strings.TrimSpace(v) == "1" || strings.EqualFold(strings.TrimSpace(v), "true")
	}
	if v, ok := pick("HIDE_TASK_WINDOWS"); ok && strings.TrimSpace(v) != "" {
		rc.state.HideTaskWindows = strings.TrimSpace(v) != "0" && !strings.EqualFold(strings.TrimSpace(v), "false")
	}
	if v, ok := pick("LOCAL_MCP_DEBUG"); ok && strings.TrimSpace(v) != "" {
		rc.state.DebugMode = strings.TrimSpace(v) == "1" || strings.EqualFold(strings.TrimSpace(v), "true")
		SetDebugMode(rc.state.DebugMode)
	}
	if v, ok := pick("CF_TUNNEL_TOKEN"); ok {
		rc.state.CFTunnelToken = strings.TrimSpace(v)
	}
	if v, ok := pick("CF_TUNNEL_HOSTNAME"); ok {
		rc.state.CFTunnelHostname = strings.TrimSpace(v)
	}
	if v, ok := pick("FRP_SERVER_ADDR"); ok {
		rc.state.FRPServerAddr = strings.TrimSpace(v)
	}
	if v, ok := pick("FRP_SERVER_PORT"); ok {
		rc.state.FRPServerPort = parseIntEnv(v, 7000)
	}
	if v, ok := pick("FRP_AUTH_TOKEN"); ok {
		rc.state.FRPAuthToken = strings.TrimSpace(v)
	}
	if v, ok := pick("FRP_CUSTOM_DOMAIN"); ok {
		rc.state.FRPCustomDomain = strings.TrimSpace(v)
	}
	if v, ok := pick("TS_AUTHKEY"); ok {
		rc.state.TSAuthKey = strings.TrimSpace(v)
	}
	if v, ok := pick("TS_HOSTNAME"); ok {
		rc.state.TSHostname = strings.TrimSpace(v)
	}
	if v, ok := pick("P2P_PORT"); ok {
		rc.state.P2PPort = parseIntEnv(v, 0)
	}
	if v, ok := pick("P2P_SIGNAL_URL"); ok {
		rc.state.P2PSignalURL = strings.TrimSpace(v)
	}
	if v, ok := pick("P2P_STUN_SERVERS"); ok {
		rc.state.P2PSTUNServers = strings.TrimSpace(v)
	}
	if v, ok := pick("P2P_UPNP"); ok {
		rc.state.P2PUPnP = strings.TrimSpace(v) == "1" || strings.EqualFold(strings.TrimSpace(v), "true")
	}
	if v, ok := pick("P2P_EXTERNAL_HOST"); ok {
		rc.state.P2PExternalHost = strings.TrimSpace(v)
	}
	if v, ok := pick("P2P_EXTERNAL_PORT"); ok {
		rc.state.P2PExternalPort = parseIntEnv(v, 0)
	}
	rc.state.ServerName = resolveServerName(pickVal("MCP_SERVER_NAME"), DetectRuntimeOS(nil), rc.state.DeviceName)
	if lang := i18n.NormalizeSetting(pickVal("UI_LANGUAGE")); lang != "" {
		rc.state.UILanguage = lang
		i18n.SetDefault(lang)
	}
	rc.state.DefaultShell = NormalizeDefaultShell(pickVal("DEFAULT_SHELL"))
	rc.state.GuideSourceMode = strings.ToLower(strings.TrimSpace(pickVal("GUIDE_SOURCE_MODE")))
	rc.state.GuideSourceFile = ExpandHome(strings.TrimSpace(pickVal("GUIDE_SOURCE_FILE")))
	if roots, ok := pick("LOCAL_CONTROL_ROOTS"); ok {
		nextRoots := parseRoots(rc.state.Cwd, roots, true)
		if !slices.Equal(nextRoots, rc.state.AllowedRoots) {
			rc.autoRoots, rc.stdioRoots = nil, nil
		}
		rc.state.AllowedRoots = nextRoots
	}
	if safe := pickVal("SAFE_EXECUTABLES"); safe != "" {
		rc.state.SafeExecutables = parseSafeExecutables(safe)
	}
	rc.state.ConfigGeneration++
	rc.state.LastReloadError = ""

	rotated := prevSecret != rc.state.SecretKey || prevPin != rc.state.ControlPin
	ev := SecretRotationEvent{
		PrevSecret: prevSecret,
		NextSecret: rc.state.SecretKey,
		PrevPin:    prevPin,
		NextPin:    rc.state.ControlPin,
	}
	listeners := append([]func(SecretRotationEvent){}, rc.secretListeners...)
	rc.mu.Unlock()

	rc.SyncAutoAllowedDirs()

	if rotated {
		for _, fn := range listeners {
			fn(ev)
		}
	}
	return true
}

// HasConfiguredControlPin returns true if a non-default control PIN is set.
func (rc *RuntimeConfig) HasConfiguredControlPin() bool {
	s := rc.State()
	return s.ControlPin != "" && s.ControlPin != "change-me-to-a-long-random-secret"
}

// Capabilities returns the current server capability flags.
func (rc *RuntimeConfig) Capabilities() Capabilities {
	s := rc.State()
	return Capabilities{
		Writes:                s.AllowWrites,
		Shell:                 s.AllowShell,
		UnsafeShell:           s.AllowUnsafeShell,
		Screenshot:            s.AllowScreenshot,
		Open:                  s.AllowOpen,
		AppleScript:           s.AllowAppleScript,
		Gui:                   s.AllowGui,
		Agents:                s.AllowAgents,
		PowerShell:            runtime.GOOS == "windows",
		ReadToolsRequireAuth:  s.ConnectionMode != "local",
		OAuth:                 s.ConnectionMode != "local",
		PinFallbackForControl: rc.HasConfiguredControlPin(),
		GeminiNativeApproval:  s.GeminiNativeApproval,
		AutoSyncClaudeMCP:     s.AutoSyncClaudeMCP,
		ClaudeHooks:           s.EnableClaudeHooks,
		PlanModeGate:          s.PlanModeGate,
	}
}

// IsReadOnlyMode reports whether the server is currently running in read-only mode.
func (s ConfigState) IsReadOnlyMode() bool {
	return !s.AllowWrites && !s.AllowShell
}

// EffectiveSensitivePathGuard reports whether sensitive path blocking is active.
// Always enforced in read-only mode; enabled by default in full-control mode unless SENSITIVE_PATH_GUARD=0.
func (s ConfigState) EffectiveSensitivePathGuard() bool {
	return s.IsReadOnlyMode() || s.SensitivePathGuard
}

// IsSensitivePathGuarded reports whether p should be blocked/skipped under the current SensitivePathGuard policy.
func (rc *RuntimeConfig) IsSensitivePathGuarded(p string) bool {
	if rc == nil {
		return IsSensitivePath(p)
	}
	s := rc.State()
	if !s.EffectiveSensitivePathGuard() {
		return false
	}
	return IsSensitivePath(p)
}

// IsPathInside reports whether target is equal to or inside root.
func IsPathInside(root, target string) bool {
	rClean := filepath.Clean(StripWindowsVerbatimPrefix(root))
	tClean := filepath.Clean(StripWindowsVerbatimPrefix(target))
	if runtime.GOOS == "windows" {
		rClean = strings.ToLower(rClean)
		tClean = strings.ToLower(tClean)
	}
	rel, err := filepath.Rel(rClean, tClean)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel))
}

func (rc *RuntimeConfig) assertPublicPath(candidate string) error {
	s := rc.State()
	clean := filepath.Clean(candidate)
	vol := filepath.VolumeName(clean)
	rest := strings.TrimPrefix(clean, vol)
	for _, part := range strings.Split(rest, string(filepath.Separator)) {
		if part == "" {
			continue
		}
		if runtime.GOOS == "windows" && strings.ContainsRune(part, ':') {
			return errors.New("private runtime path")
		}
		if IsPrivateRuntimeSegment(part) {
			return errors.New("private runtime path")
		}
	}
	for _, priv := range []string{s.EnvFilePath, s.ArtifactDir, s.AuditDir} {
		if priv == "" {
			continue
		}
		privClean := filepath.Clean(priv)
		if IsPathInside(privClean, clean) {
			return errors.New("private runtime path")
		}
		if privReal, err := ResolveExistingPath(privClean); err == nil && IsPathInside(privReal, clean) {
			return errors.New("private runtime path")
		}
	}
	return nil
}

// resolveNonExistentPath resolves symlinks (including dangling symlinks) for a target path that may not exist yet.
func resolveNonExistentPath(candidate string) (string, error) {
	cur := candidate
	for depth := 0; depth < 40; depth++ {
		probe := cur
		for {
			fi, err := os.Lstat(probe)
			if err == nil {
				if fi.Mode()&os.ModeSymlink != 0 {
					if realBase, err := ResolveExistingPath(probe); err == nil {
						rel, _ := filepath.Rel(probe, cur)
						return filepath.Join(realBase, rel), nil
					}
					linkTarget, rerr := os.Readlink(probe)
					if rerr != nil {
						return "", rerr
					}
					if !filepath.IsAbs(linkTarget) {
						linkTarget = filepath.Join(filepath.Dir(probe), linkTarget)
					}
					rel, _ := filepath.Rel(probe, cur)
					cur = filepath.Clean(filepath.Join(linkTarget, rel))
					break
				}
				realBase, err := ResolveExistingPath(probe)
				if err != nil {
					return "", err
				}
				rel, _ := filepath.Rel(probe, cur)
				return filepath.Join(realBase, rel), nil
			}
			if !os.IsNotExist(err) {
				return "", err
			}
			parent := filepath.Dir(probe)
			if parent == probe {
				return cur, nil
			}
			probe = parent
		}
	}
	return "", errors.New("too many levels of symbolic links")
}

// ResolveAllowedPath validates and resolves a path against LOCAL_CONTROL_ROOTS (and skill/guide read roots).
func (rc *RuntimeConfig) ResolveAllowedPath(inputPath string, mustExist bool, accessMode string) (string, error) {
	s := rc.State()
	if inputPath == "" {
		if len(s.AllowedRoots) > 0 {
			inputPath = s.AllowedRoots[0]
		} else {
			inputPath = s.Cwd
		}
	}
	expanded := ExpandHome(inputPath)
	if !filepath.IsAbs(expanded) {
		expanded = filepath.Join(s.Cwd, expanded)
	}
	candidate, err := filepath.Abs(expanded)
	if err != nil {
		return "", err
	}
	if err := rc.assertPublicPath(candidate); err != nil {
		return "", err
	}

	var finalPath string
	if mustExist {
		if _, err := os.Stat(candidate); err != nil {
			return "", err
		}
		real, err := ResolveExistingPath(candidate)
		if err != nil {
			return "", err
		}
		finalPath = real
	} else {
		resolved, rerr := resolveNonExistentPath(candidate)
		if rerr != nil {
			return "", rerr
		}
		finalPath = resolved
	}

	if err := rc.assertPublicPath(finalPath); err != nil {
		return "", err
	}
	if rc.IsSensitivePathGuarded(candidate) || rc.IsSensitivePathGuarded(finalPath) {
		return "", errors.New("access denied: sensitive path protected by SENSITIVE_PATH_GUARD")
	}

	// Allow reading/editing the configured guide file directly.
	if s.GuideFilePath != "" {
		guideReal, err := ResolveExistingPath(s.GuideFilePath)
		if err != nil {
			guideReal = filepath.Clean(s.GuideFilePath)
		}
		if IsPathInside(guideReal, finalPath) && IsPathInside(finalPath, guideReal) {
			return finalPath, nil
		}
	}

	roots := append([]string(nil), s.AllowedRoots...)
	if accessMode == "read" {
		home, _ := os.UserHomeDir()
		for _, entry := range ToolCatalog {
			dir := ResolveCatalogSkillDir(entry, home)
			if _, err := os.Stat(dir); err == nil {
				roots = append(roots, dir)
			}
		}
		if s.PrimarySkillDir != "" {
			if _, err := os.Stat(s.PrimarySkillDir); err == nil {
				roots = append(roots, s.PrimarySkillDir)
			}
		}
	}

	for _, root := range roots {
		realRoot, err := ResolveExistingPath(root)
		if err != nil {
			if !os.IsNotExist(err) {
				continue
			}
			realRoot = root
		}
		if IsPathInside(realRoot, finalPath) {
			return finalPath, nil
		}
	}
	return "", rc.WrapWorkspacePathError(fmt.Errorf("path %q is outside LOCAL_CONTROL_ROOTS", finalPath))
}

func boolEnvStr(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// SavePlanModePrompt persists a custom Plan Mode prompt template into <ArtifactDir>/plan_mode_prompt.md.
// Passing an empty string or the default template deletes the custom override file and restores the default prompt.
func (rc *RuntimeConfig) SavePlanModePrompt(custom string) error {
	trimmed := strings.TrimSpace(custom)
	isDefault := trimmed == "" || trimmed == strings.TrimSpace(DefaultPlanModePrompt())

	rc.mu.RLock()
	artDir := rc.state.ArtifactDir
	rc.mu.RUnlock()

	if strings.TrimSpace(artDir) != "" {
		promptPath := filepath.Join(artDir, PlanModePromptFileName)
		if isDefault {
			if err := os.Remove(promptPath); err != nil && !os.IsNotExist(err) {
				return err
			}
		} else {
			if err := os.MkdirAll(artDir, 0o700); err != nil {
				return err
			}
			if err := os.WriteFile(promptPath, []byte(trimmed+"\n"), 0o600); err != nil {
				return err
			}
		}
	}

	rc.mu.Lock()
	if isDefault {
		rc.state.PlanModePrompt = DefaultPlanModePrompt()
	} else {
		rc.state.PlanModePrompt = trimmed
	}
	rc.mu.Unlock()
	return nil
}

// PersistToEnv writes current mutable runtime configuration back to EnvFilePath
// while preserving any custom user-defined keys already present in the .env file.
func (rc *RuntimeConfig) PersistToEnv() error {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return rc.persistLocked(rc.state)
}

// UpdateStateAndPersistToEnv 在同一写锁下保存并发布配置；失败时保留原状态。
// 回调只修改传入的副本，不能重新调用 RuntimeConfig 的方法。
func (rc *RuntimeConfig) UpdateStateAndPersistToEnv(fn func(*ConfigState)) error {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	next := rc.snapshotLocked()
	next.SafeExecutables = maps.Clone(next.SafeExecutables)
	next.DefaultModelEnv = maps.Clone(next.DefaultModelEnv)
	fn(&next)
	if next.EnvFilePath == "" {
		return errors.New("missing .env configuration path")
	}
	if err := rc.persistLocked(next); err != nil {
		return err
	}
	if !slices.Equal(next.AllowedRoots, rc.state.AllowedRoots) {
		rc.autoRoots, rc.stdioRoots = nil, nil
	}
	next.ConfigGeneration++
	rc.state = next
	SetDebugMode(next.DebugMode)
	return nil
}

func (rc *RuntimeConfig) persistLocked(s ConfigState) error {
	envPath := s.EnvFilePath
	if envPath == "" {
		return nil
	}
	existing, err := ParseDotEnv(envPath)
	if os.IsNotExist(err) {
		existing = make(map[string]string)
	} else if err != nil {
		return err
	}
	existing["PORT"] = strconv.Itoa(s.Port)
	existing["AUTO_OPEN_BROWSER"] = boolEnvStr(s.AutoOpenBrowser)
	existing["HIDE_WINDOW"] = boolEnvStr(s.HideWindow)
	existing["HIDE_TASK_WINDOWS"] = boolEnvStr(s.HideTaskWindows)
	if s.DebugMode {
		existing["LOCAL_MCP_DEBUG"] = "1"
	} else {
		delete(existing, "LOCAL_MCP_DEBUG")
	}
	existing["MCP_SERVER_NAME"] = s.ServerName
	if s.UILanguage != "" {
		existing["UI_LANGUAGE"] = s.UILanguage
	}
	existing["LOCAL_CONTROL_ROOTS"] = strings.Join(s.AllowedRoots, string(os.PathListSeparator))
	existing["ALLOW_WRITES"] = boolEnvStr(s.AllowWrites)
	existing["ALLOW_SHELL"] = boolEnvStr(s.AllowShell)
	existing["ALLOW_UNSAFE_SHELL"] = boolEnvStr(s.AllowUnsafeShell)
	existing["ALLOW_SCREENSHOT"] = boolEnvStr(s.AllowScreenshot)
	existing["ALLOW_OPEN"] = boolEnvStr(s.AllowOpen)
	existing["ALLOW_GUI"] = boolEnvStr(s.AllowGui)
	existing["ALLOW_AGENTS"] = boolEnvStr(s.AllowAgents)
	if s.GeminiNativeApproval {
		existing["GEMINI_NATIVE_APPROVAL"] = "1"
	} else if _, has := existing["GEMINI_NATIVE_APPROVAL"]; has {
		existing["GEMINI_NATIVE_APPROVAL"] = "0"
	}
	if s.AutoSyncClaudeMCP {
		existing["AUTO_SYNC_CLAUDE_MCP"] = "1"
	} else if _, has := existing["AUTO_SYNC_CLAUDE_MCP"]; has {
		existing["AUTO_SYNC_CLAUDE_MCP"] = "0"
	}
	if s.AutoEnableSkills {
		existing["AUTO_ENABLE_SKILLS"] = "1"
	} else if _, has := existing["AUTO_ENABLE_SKILLS"]; has {
		existing["AUTO_ENABLE_SKILLS"] = "0"
	}
	if s.PlanModeGate {
		existing["PLAN_MODE_GATE"] = "1"
	} else if _, has := existing["PLAN_MODE_GATE"]; has {
		existing["PLAN_MODE_GATE"] = "0"
	}
	if len(s.PlanModeWhitelist) > 0 {
		existing["PLAN_MODE_WHITELIST"] = strings.Join(NormalizePlanModeWhitelist(s.PlanModeWhitelist), ",")
	} else {
		delete(existing, "PLAN_MODE_WHITELIST")
	}
	if s.PlanModeTurnIdleSeconds > 0 && s.PlanModeTurnIdleSeconds != DefaultPlanModeTurnIdleSecs {
		existing["PLAN_MODE_TURN_IDLE_SECONDS"] = strconv.Itoa(clampPlanModeTurnIdleSeconds(s.PlanModeTurnIdleSeconds))
	} else if _, has := existing["PLAN_MODE_TURN_IDLE_SECONDS"]; has {
		existing["PLAN_MODE_TURN_IDLE_SECONDS"] = strconv.Itoa(clampPlanModeTurnIdleSeconds(s.PlanModeTurnIdleSeconds))
	}
	delete(existing, "PLAN_MODE_IDLE_MINUTES")
	existing["CONNECTION_MODE"] = s.ConnectionMode
	if s.LocalHTTPS {
		existing["LOCAL_HTTPS"] = "1"
	} else {
		delete(existing, "LOCAL_HTTPS")
	}
	if s.LocalTLSCert != "" {
		existing["LOCAL_TLS_CERT"] = s.LocalTLSCert
	} else {
		delete(existing, "LOCAL_TLS_CERT")
	}
	if s.LocalTLSKey != "" {
		existing["LOCAL_TLS_KEY"] = s.LocalTLSKey
	} else {
		delete(existing, "LOCAL_TLS_KEY")
	}
	if len(s.LocalTLSHosts) > 0 {
		existing["LOCAL_TLS_HOSTS"] = strings.Join(s.LocalTLSHosts, ",")
	} else {
		delete(existing, "LOCAL_TLS_HOSTS")
	}
	if s.TunnelMode != "" {
		existing["TUNNEL_MODE"] = s.TunnelMode
	}
	if s.CFTunnelToken != "" {
		existing["CF_TUNNEL_TOKEN"] = s.CFTunnelToken
	}
	if s.CFTunnelHostname != "" {
		existing["CF_TUNNEL_HOSTNAME"] = s.CFTunnelHostname
	}
	if s.FRPServerAddr != "" {
		existing["FRP_SERVER_ADDR"] = s.FRPServerAddr
	}
	if s.FRPServerPort > 0 {
		existing["FRP_SERVER_PORT"] = strconv.Itoa(s.FRPServerPort)
	}
	if s.FRPAuthToken != "" {
		existing["FRP_AUTH_TOKEN"] = s.FRPAuthToken
	}
	if s.FRPCustomDomain != "" {
		existing["FRP_CUSTOM_DOMAIN"] = s.FRPCustomDomain
	}
	if s.TSAuthKey != "" {
		existing["TS_AUTHKEY"] = s.TSAuthKey
	}
	if s.TSHostname != "" {
		existing["TS_HOSTNAME"] = s.TSHostname
	}
	if s.P2PPort > 0 {
		existing["P2P_PORT"] = strconv.Itoa(s.P2PPort)
	} else {
		delete(existing, "P2P_PORT")
	}
	if s.P2PSignalURL != "" {
		existing["P2P_SIGNAL_URL"] = s.P2PSignalURL
	} else {
		delete(existing, "P2P_SIGNAL_URL")
	}
	if s.P2PSTUNServers != "" {
		existing["P2P_STUN_SERVERS"] = s.P2PSTUNServers
	} else {
		delete(existing, "P2P_STUN_SERVERS")
	}
	if s.P2PUPnP {
		existing["P2P_UPNP"] = "1"
	} else {
		delete(existing, "P2P_UPNP")
	}
	if s.P2PExternalHost != "" {
		existing["P2P_EXTERNAL_HOST"] = s.P2PExternalHost
	} else {
		delete(existing, "P2P_EXTERNAL_HOST")
	}
	if s.P2PExternalPort > 0 {
		existing["P2P_EXTERNAL_PORT"] = strconv.Itoa(s.P2PExternalPort)
	} else {
		delete(existing, "P2P_EXTERNAL_PORT")
	}
	if s.SecretKey != "" {
		existing["SECRET_KEY"] = s.SecretKey
	}
	if s.ControlPin != "" {
		existing["LOCAL_CONTROL_PIN"] = s.ControlPin
	} else {
		delete(existing, "LOCAL_CONTROL_PIN")
	}
	if len(s.EnabledSkills) > 0 {
		existing["ENABLED_SKILLS"] = strings.Join(s.EnabledSkills, ",")
	} else {
		delete(existing, "ENABLED_SKILLS")
	}
	if len(s.DisabledSkills) > 0 {
		existing["DISABLED_SKILLS"] = strings.Join(s.DisabledSkills, ",")
	} else {
		delete(existing, "DISABLED_SKILLS")
	}
	if len(s.PinnedSkills) > 0 {
		existing["PINNED_SKILLS"] = strings.Join(s.PinnedSkills, ",")
	} else {
		delete(existing, "PINNED_SKILLS")
	}
	pluginMode := NormalizePluginSkillsMode(s.PluginSkillsMode)
	if pluginMode != "deferred" {
		existing["PLUGIN_SKILLS_MODE"] = pluginMode
	} else if _, has := existing["PLUGIN_SKILLS_MODE"]; has {
		existing["PLUGIN_SKILLS_MODE"] = "deferred"
	}
	if formatted := formatSkillModesCSV(s.SkillModes); formatted != "" {
		existing["SKILL_MODES"] = formatted
	} else {
		delete(existing, "SKILL_MODES")
	}
	if s.CustomIconPath != "" {
		existing["LOCAL_MCP_CUSTOM_ICON"] = s.CustomIconPath
	} else {
		delete(existing, "LOCAL_MCP_CUSTOM_ICON")
	}
	if err := WriteDotEnv(envPath, existing); err != nil {
		return err
	}
	rc.overrides = nil
	if st, err := os.Stat(envPath); err == nil {
		rc.lastEnvMtime = st.ModTime()
		rc.lastEnvSize = st.Size()
	}
	return nil
}
