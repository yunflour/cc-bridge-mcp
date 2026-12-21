# Upstream Sync Log

- **Upstream Repository**: `ssesweb/local-mcp`
- **Synced Upstream Version**: `0.3.1-beta.7` (cherry-picked core security, `agent_notify` `session_read`, Codex/DSH/Doubao session & discovery improvements)
- **Synced Upstream Commit**: `5ce805a` (`2026-12-20T11:59:36Z`)
- **Synced At**: `2026-12-20`

## Synced Commits (`2026-12-19` `e3aed5d` .. `2026-12-20` `5ce805a`)

| Upstream Ref | Summary |
| --- | --- |
| `9cae09f` | Rate-limit `/oauth/register` (20 req/60s -> HTTP 429 + `Retry-After`), cap registered OAuth clients (256 -> HTTP 503), and expire pending unauthorized clients after 30 minutes while protecting authorized clients (`internal/core/auth.go`) |
| `19d49e5` | Tighten `PublicOrigin` resolution: ignore forged `Host` and `X-Forwarded-*` headers when `PUBLIC_MCP_URL` is unset, and validate direct request `Host`/port against the active listener (`internal/core/auth.go`) |
| `336bbdd` | Add read-only `agent_notify` `action="session_read"` supporting `<engine>:<sessionId>`, short engine prefixes (`ag:`, `cc:`, `cx:`, `oc:`, `db:`, etc.), bare UUIDs, and `localmcp://` / `/remote/chat/...` deep links with tool/thinking noise filtering, ~14,000-char compact budget, and `before`/`nextBefore` pagination (`internal/sessions/session_read.go`, `internal/agents/hub.go`, `internal/tools/agents.go`) |
| `ffd57d6`, `6a172ac`, `c29d3df` | Filter empty Codex drafts (only `session_meta`) and archived Codex sessions (`state_5.sqlite` `threads.archived != 0`), support newer DSH `session_projcache` title structures (`rows.title.val` string & `rows.titleSnapshot.val.title`), add Windows non-default drive & PATH DSH CLI discovery, and include Doubao CLI sessions in `sessions.Index.Refresh()` (`internal/sessions/readers.go`, `internal/sessions/index.go`, `internal/agents/availability.go`) |

## Synced Commits (`2026-12-17` `ea1dedb` .. `2026-12-19` `e3aed5d`)

| Upstream Ref | Summary |
| --- | --- |
| `48ec637` | `take_screenshot` single-window background capture (`window_id`/`app` via Windows `PrintWindow` + minimized TopMost-shield restore, macOS `screencapture -l`, Linux X11 `import`/`maim`) & `open_target(background: true)` focus-shielded `HWND_BOTTOM` launch |
| `0b51a6f` | `search_files` multi-word AND / `\|` OR / `keywords` pushdown to Everything & Spotlight, multi-root search, explicit `content` search with default text-extension guard & 10s budget, safe hidden fallback, and `authoritativeZero` preservation |
| `4cf743b` | Chromium/Electron transient popup menu (`Menu`/`MenuItem`) CUA detection & `_localmcpCompat.popupMenuActive` foreground fallback hint + `localmcp-mesh` CUA practical guardrails |
| `722bd93`, `2af2433` | MCP `2026-07-28` protocol compatibility (`tools/list` `ttlMs: 0` & `cacheScope: "private"`, modern `resultType: "complete"`) and repeatable/delimited `--root` multi-root CLI support |
| `c25f69e`, `d0f1398` | Default `SENSITIVE_PATH_GUARD` (always enforced in read-only mode, opt-out via `SENSITIVE_PATH_GUARD=0` in full-control mode) and Windows `\\?\` / `\\?\UNC\` verbatim path prefix stripping |
| `a2c1538` | Cloudflare TUN/FakeIP `context canceled` storm detection & auto-rebuild (45s window, 7-event threshold, 120s cooldown, 3/hr cap), isolated cancel log noise suppression, and `originRequest` keepalive config |
| `9054e1f`, `d26af93`, `29f31e8`, `5f6eff5`, `6240eac`, `df9d042` | Doubao CLI engine & ACP v1 (`DOUBAO_CLI_NO_UPDATE_CHECK=1`), dynamic multi-engine model catalog enrichment + Antigravity `tagTitle`/`description`/`MODEL_PLACEHOLDER_M556..M559` metadata, Antigravity dual-dir (`conversations` + `antigravity-cli/brain`) counting, DSH nested `{event:{type,data}}` envelope & string content unwrapping, and `mesh` `ANTIGRAVITY_CONVERSATION_ID` + cross-device `@<deviceId>/` `reply_to` prefixing |

## Synced Commits (since `2026-12-16` `37e4262`)

| Upstream Ref | Summary |
| --- | --- |
| `2511783` | Added `core.BuildSilentCLIEnv` defaulting `AGY_CLI_DISABLE_AUTO_UPDATE=true` & `NO_UPDATE_NOTIFIER=1` (preserving explicit values) and wired it + `core.HideWindow` into `antigravity_catalog.go` and `hub.go` CLI spawns to prevent Windows console flashes |
| `ea99f54` | Relaxed `agy models --json` CLI cold-start timeout from 4s to 12s (`agyCLIColdStartTimeout`) |
| `112a5c2` | Desktop CUA enhancements: Gemini desktop detection & `_localmcpCompat` hints in `desktop_inspect` (`windows` & `tree`), Chromium/Electron cold-start empty-shell UIA tree 320ms retry (`chromiumAxAwakened`), `set_value` automatic foreground focus restoration (`restoreFocus` / `LOCAL_MCP_CUA_RESTORE_FOCUS`), and Stable connector reply guidance in `mesh.go` |
| `f4aeb75` | Upgraded GitHub Actions in `.github/workflows/release.yml` to Node 24 major versions (`checkout@v7`, `setup-go@v7`, `upload-artifact@v7`, `download-artifact@v8`, `setup-java@v6`, `setup-gradle@v6`) |

## Synced Commits (`2026-12-14` `f2224e7` .. `2026-12-16` `37e4262`)

| Local Commit | Upstream Ref | Summary |
| --- | --- | --- |
| `012b9bb` | `c6ac1a2` | Echo `Mcp-Session-Id` on non-initialize POST `/mcp` responses (including 202 notifications) and set explicit 120s `IdleTimeout` |
| `c571f84` | `2a7c2fb`, `56f25f0`, `233a6de` | System proxy fallback (env / Windows registry / macOS `scutil`), `cloudflared` `--protocol http2` under proxy, proxy URL credential redaction, and `cloudflared tunnel list` `null` handling |
| `f9542c3` | `c2c31f7`, `d191395` | Tailscale Funnel FakeIP (`198.18.0.0/15`) filtering with DoH public IPv4 + SNI probe, `cert_ready` event wakeup, and low-frequency 3-minute fallback retry + wake recovery |
| `9388648` | `c422585` | Desktop CUA enhancements: `window_state`/`desktop_state` aliases, Qt/custom-rendered & large-window `_localmcpCompat` hints, `focusFirst`, and `delay_ms`/`wait_ms` step pacing |
| `4eba39f` | `65ac685` | Cross-desktop Linux adapter (`LOCALMCP_LINUX_DESKTOP` / `LOCALMCP_HYPRLAND_TOOLS`, `systemctl --user` env fill, Hyprland/KDE/GNOME/X11 screenshot & window control with `--` flag-injection guards) |
| `876ced8` | `c7dbda7` | Cursor / Grok Build session discovery (`state.vscdb` + `agent-transcripts`), `grokbuild`/`grok-build` alias, and `cursor://` background-agent deeplink parser/builder |
| `fdc0b27` | `6974661` | Antigravity online Hub model catalog discovery (`GetCascadeModelConfigData` / `GetUserStatus`, `clientModelSorts`, `disabled` filter) with 30s CLI failure cooldown |

## Intentionally Skipped / Already Covered

- `4ec1966` (embedded Everything `LocalMCPIndex` retirement & `tsk_*.log` cleanup): `local-mcp-go` calls Windows Everything IPC natively via Win32 syscalls (no embedded Everything server/DB or C# helper exe) and keeps dispatched tasks in-memory with a 32-item cap (no disk `tsk_*.log` files).
- `c608f7c` (`.gitattributes` LF for `*.sh`): repository already has `.gitattributes`.
- `b791427`, `92093a0` (plain HTTP `Secure` cookie drop): `internal/core/auth.go` already sets `Secure` strictly from `r.TLS != nil || X-Forwarded-Proto == "https"`.
- `0bd56a2` (P2P `tools/call` bearer auth): `local-mcp-go` does not include the WebRTC P2P gateway.
- `37f2a3e` (Linux Electron installer / `.desktop` / `localmcp://` handler), Remote Workbench Group Chat & Bot UI (`v0.3.1-beta.1`..`beta.7`), Electron desktop shell, WebRTC P2P, mobile workbench UI, Node/MSI hot-updater, and 9-language workbench i18n: intentionally excluded by `local-mcp-go` architecture (`cbd0f5b`).
