<div align="center">

# LocalMCP Go

<p><strong>Single-binary, zero-CGo, ultra-low-memory cross-platform local MCP gateway & multi-agent orchestrator</strong></p>

<p>
  <a href="https://github.com/x500x/local-mcp-go/releases/latest"><img src="https://img.shields.io/github/v/release/x500x/local-mcp-go?label=Release&color=2ea44f" alt="Release" /></a>
  <a href="https://go.dev/"><img src="https://img.shields.io/badge/Go-1.26+-00ADD8?logo=go&logoColor=white" alt="Go 1.26+" /></a>
  <a href="#core-features"><img src="https://img.shields.io/badge/CGo-0%20%7C%20Pure%20Go-2ea44f" alt="Zero CGo" /></a>
  <a href="#download--installation"><img src="https://img.shields.io/badge/Platforms-Windows%20%7C%20macOS%20%7C%20Linux%20%7C%20Android-blue" alt="Platforms" /></a>
  <a href="./LICENSE"><img src="https://img.shields.io/badge/License-Apache%202.0-orange" alt="License" /></a>
  <a href="https://github.com/x500x/local-mcp-go/stargazers"><img src="https://img.shields.io/github/stars/x500x/local-mcp-go?style=flat" alt="GitHub Stars" /></a>
  <a href="./README.md"><img src="https://img.shields.io/badge/README-%E7%AE%80%E4%BD%93%E4%B8%AD%E6%96%87-2f81f7?logo=googletranslate&logoColor=white" alt="简体中文 README" /></a>
  <a href="https://linux.do/"><img src="https://img.shields.io/badge/Community-LINUX%20DO-1f2328?logo=discourse&logoColor=white" alt="LINUX DO" /></a>
</p>

<p>🌐 <a href="./README.md"><strong>简体中文</strong></a> · <strong>English</strong></p>

</div>

**LocalMCP Go** is a pure-Go, single-binary rewrite and evolution of the open-source project [ssesweb/local-mcp](https://github.com/ssesweb/local-mcp). It turns any Windows, macOS, Linux machine, or Android phone into a securely authorized **standard MCP gateway and multi-agent orchestrator**—packaged as a **~11.3–12.9 MB, zero-CGo** native binary with minimal dependencies (and a **~27.4 MB** rootless Android APK), replacing the heavy Electron desktop app with a lightweight native system tray and an embedded browser console (`/admin`).

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="https://raw.githubusercontent.com/ssesweb/local-mcp/assets/screenshots/mcp-switch-dark.webp" />
    <source media="(prefers-color-scheme: light)" srcset="https://raw.githubusercontent.com/ssesweb/local-mcp/assets/screenshots/mcp-switch-light.webp" />
    <img src="https://raw.githubusercontent.com/ssesweb/local-mcp/assets/screenshots/mcp-switch-dark.webp" width="880" alt="Expose local power as Standard MCP" />
  </picture>
</p>
<p align="center"><sub><code>↖ Cloud AI (Gemini / ChatGPT)</code> · <code>↙ Local Clients (stdio)</code> · <code>↗ Multi-Agent Mesh</code> · <code>↘ Cross-Device P2P / Tunnels</code> — <strong>Expose local power as Standard MCP</strong> with directory allowlists, granular permissions, and 1-click key revocation.</sub></p>

---

## Download & Installation

### Direct Downloads (Always Latest Release)

| Platform | Architecture / Format | Direct Download |
| :--- | :--- | :--- |
| **Windows** | `x64` Portable Single EXE (double-click for tray + `/admin`) | [localmcp-windows-amd64.exe](https://github.com/x500x/local-mcp-go/releases/latest/download/localmcp-windows-amd64.exe) |
| **Windows** | `ARM64` Portable Single EXE | [localmcp-windows-arm64.exe](https://github.com/x500x/local-mcp-go/releases/latest/download/localmcp-windows-arm64.exe) |
| **macOS** | Apple Silicon (`arm64`) `.dmg` (drag to Applications) | [localmcp-darwin-arm64.dmg](https://github.com/x500x/local-mcp-go/releases/latest/download/localmcp-darwin-arm64.dmg) |
| **macOS** | Intel (`amd64`) `.dmg` | [localmcp-darwin-amd64.dmg](https://github.com/x500x/local-mcp-go/releases/latest/download/localmcp-darwin-amd64.dmg) |
| **Linux** | `x86_64` Universal `.AppImage` | [localmcp-linux-amd64.AppImage](https://github.com/x500x/local-mcp-go/releases/latest/download/localmcp-linux-amd64.AppImage) |
| **Linux** | `ARM64` Universal `.AppImage` | [localmcp-linux-arm64.AppImage](https://github.com/x500x/local-mcp-go/releases/latest/download/localmcp-linux-arm64.AppImage) |
| **Android** | `arm64-v8a` Rootless Native APK (Android 8.0+) | [localmcp-android-arm64.apk](https://github.com/x500x/local-mcp-go/releases/latest/download/localmcp-android-arm64.apk) |

> Additional packages (Debian/Ubuntu `.deb`, `.tar.gz`, macOS `.zip`, standalone Termux binary, and `checksums.txt`) are available on [GitHub Releases](https://github.com/x500x/local-mcp-go/releases/latest).

### One-Line Install Scripts

- **macOS & Linux** (auto-detects OS/arch, strips macOS Gatekeeper quarantine, and installs the `localmcp` command):

```bash
curl -fsSL https://raw.githubusercontent.com/x500x/local-mcp-go/main/scripts/install.sh | bash
```

- **Android Termux**:

```bash
curl -fsSL https://raw.githubusercontent.com/x500x/local-mcp-go/main/scripts/install-termux.sh | bash
```

---

## Quick Start: Connect Cloud AI in 3 Steps

### Step 1: Start LocalMCP Go & Copy Your `/mcp` URL from `/admin`

1. **Launch the runtime**:
   - **Windows / macOS**: Double-click the downloaded binary/app (or run `localmcp start --full-control --root <your-dir>` in a terminal). It stays resident in the system tray and opens the browser console at `http://127.0.0.1:8787/admin`.
   - **Linux / Headless Server**: Run `localmcp start --no-tray --full-control --root <your-dir>` to print both local and public `/mcp` URLs in stdout.
   - **Android**: Install and open the APK, start the foreground service, grant Storage and "LocalMCP Accessibility Service" permissions as needed, and open the built-in `/admin` console.
2. **Enable a public tunnel & copy the connector URL**:
   - In `/admin`, open **Tunnel** and pick `auto` (or a specific provider such as Cloudflare Quick Tunnel, Cloudflare Named Tunnel, Tailscale Funnel, or Custom FRP; Custom FRP supports sharing one domain across multiple hosts via path prefixes like `mcp.example.com/a` and `mcp.example.com/b`).
   - Return to **Overview**, and copy the `/mcp` connector URL containing your `secret-key` (or copy a ready-made client config snippet).

### Step 2 & Step 3: Add to Gemini / ChatGPT & Invoke `@LocalMCP` Live

<table>
  <tr>
    <td width="50%" valign="top">
      <strong>02 · Connect Gemini Web</strong><br><br>
      <img src="https://raw.githubusercontent.com/ssesweb/local-mcp/assets/demos/step2-gemini-en.webp" width="100%" alt="02 · Connect Gemini Web" /><br>
      <sub>In Gemini Web, open <code>Settings → Extensions / Customize</code>, paste the <code>/mcp</code> URL copied from <code>/admin</code>, and confirm to link.</sub>
    </td>
    <td width="50%" valign="top">
      <strong>03 · Invoke <code>@LocalMCP</code> Live in Chat</strong><br><br>
      <img src="https://raw.githubusercontent.com/ssesweb/local-mcp/assets/demos/step3-live-en.webp" width="100%" alt="03 · Invoke @LocalMCP Live" /><br>
      <sub>Type <code>@LocalMCP</code> in chat to inspect hardware status, search files in milliseconds, edit code, run commands, or automate desktop/Android apps in the background.</sub>
    </td>
  </tr>
</table>

<details>
<summary><strong>ChatGPT Web Custom MCP Demo (click to expand)</strong></summary>

In ChatGPT Web, open **Apps / Connectors → Add Custom MCP**, enter a name and the `/mcp?secret-key=...` URL from `/admin`, and connect:

<p align="center">
  <img src="https://raw.githubusercontent.com/ssesweb/local-mcp/assets/demos/step2-chatgpt-en.webp" width="760" alt="ChatGPT Custom MCP Demo" />
</p>
</details>

> **Gemini Auto-Reconnect Tip**: On your first connection from Gemini Web or Mobile App, the server detects the Gemini client during MCP `initialize` and automatically guides it to call the dedicated `gemini_bootstrap` tool on demand (no setup phrase required, and zero overhead for Claude, ChatGPT, Cursor, or other clients), creating and self-verifying a personalized `localmcp-bootstrap` skill for your exact connector name (you can also trigger it manually anytime by sending `@LocalMCP configure Gemini auto-reconnect`).

> **Security Note**: Treat any `/mcp` URL containing a `secret-key` as a private key to your authorized directories and tools—use it only in your own trusted AI clients. You can rotate `SECRET_KEY` anytime in `/admin → Security` to revoke old links immediately.

---

## Detailed Usage Guide

### 1. `/admin` Web Console Tour

Open `http://127.0.0.1:8787/admin` (available in 7 languages: `zh`, `en`, `ja`, `ko`, `fr`, `de`, `es`) to manage everything visually without memorizing CLI flags:

| Group | Panel | What You Can Do |
| :--- | :--- | :--- |
| **Core** | **Overview** | View local & public `/mcp` endpoints, 1-click copy connector URLs & client config snippets, and toggle Windows console window visibility |
| **Core** | **Tunnel** | Switch across 9 tunnel providers with live status, latency checks, and restart controls |
| **Core** | **Files** | Upload/download local files from the browser and create temporary `/f/<token>` share links with configurable TTL and instant revocation |
| **Security & Scope** | **Roots** | Add or remove authorized root directories (multi-root supported; all file and command operations are strictly sandboxed to these roots) |
| **Security & Scope** | **Permissions** | Toggle file writes, shell execution, desktop/mobile automation, screenshots, and multi-agent tools—or switch to read-only mode in one click |
| **Security & Scope** | **Masking** | Enable automatic text and image redaction rules to prevent credentials, tokens, or sensitive content from leaking to cloud models |
| **Security & Scope** | **Security** | Rotate `SECRET_KEY`, set `CONTROL_PIN`, toggle hidden task windows, and configure `SENSITIVE_PATH_GUARD` |
| **Extensions & Audit** | **External MCP** | Auto-discover upstream MCP servers from local Claude / Cursor / VS Code / CC-Switch configs, toggle them in bulk, and aggregate them under `/mcp` |
| **Extensions & Audit** | **Skills** | Inspect and selectively enable local `SKILL.md` skills across AI tool ecosystems |
| **Extensions & Audit** | **Logs** | Monitor real-time MCP tool invocations and runtime audit logs |

### 2. Lock a Fixed Public Domain (No URL Changes Across Restarts)

Ephemeral tunnels (`cloudflare_quick`, `tunnl_gg`, `localhost_run`) assign a fresh random hostname on restart. To keep a permanent `/mcp` URL in Gemini or ChatGPT, configure one of the fixed-endpoint modes in `/admin → Tunnel` or via CLI:

| Scenario | Recommended Mode | CLI Example |
| :--- | :--- | :--- |
| **Own a domain** (on Cloudflare) | `cloudflare_auth` | `localmcp start --tunnel cloudflare_auth --cf-token <TOKEN> --cf-hostname mcp.example.com` |
| **No domain, free fixed HTTPS** | `tailscale_funnel` | `localmcp start --tunnel tailscale_funnel --ts-authkey <KEY> --ts-hostname my-pc` |
| **Own a public VPS** | `frp_custom` | `localmcp start --tunnel frp_custom --frp-server <IP> --frp-port 7000 --frp-token <TOKEN> --frp-domain mcp.example.com` |
| **LAN / zero third-party relay** | `p2p_direct` | `localmcp start --tunnel p2p_direct --p2p-port 18787 --p2p-upnp` |

> Settings supplied on startup are persisted to the instance `.env` file, so subsequent launches via `localmcp start --resume` or double-clicking the app reuse them automatically.

### 3. Local `stdio` Mode for Desktop AI Clients (No Tunnel Needed)

Connect Claude Desktop, Cursor, Codex, Windsurf, or Antigravity directly over `stdio` with zero listening ports and zero network overhead:

```json
{
  "mcpServers": {
    "localmcp": {
      "command": "localmcp",
      "args": ["stdio", "--full-control", "--root", "E:\\work"]
    }
  }
}
```

> Multiple authorized roots are supported by repeating `--root` or joining paths with the OS path list separator (`;` on Windows, `:` on macOS/Linux).

### 4. Common CLI Startup Examples

```powershell
# Windows default: start system tray icon and open /admin in the browser
localmcp start --full-control --root E:\work

# Authorize multiple roots and hide the Windows console window (toggle anytime via tray or /admin)
localmcp start --hide-window --full-control --root E:\work --root D:\docs

# Pure CLI mode (no tray), loopback only on 127.0.0.1:8787
localmcp start --no-tray --local-only --full-control --root E:\work

# Read-only safe mode (disables write, shell, and GUI tools; enforces sensitive path guard)
localmcp start --read-only --root E:\work

# Explicit tunnel mode (auto | local | p2p_direct | tunnl_gg | localhost_run | cloudflare_quick | cloudflare_auth | frp_custom | tailscale_funnel)
localmcp start --tunnel cloudflare_quick --full-control --root E:\work
```

On **Android Termux**:

```bash
localmcp start --full-control --root "${HOME}"
# To access shared storage, run termux-setup-storage first
localmcp start --full-control --root /sdcard
```

### 5. Pure-Go P2P Direct & UDP Hole Punching

Connect directly to a remote host over end-to-end encrypted UDP (X25519 + `SECRET_KEY` + ChaCha20-Poly1305) with no third-party relay:

```powershell
# 1) Host: LAN / direct WAN / UPnP mode (zero signaling)
localmcp start --tunnel p2p_direct --p2p-port 18787 --p2p-upnp --full-control --root E:\work

# 2) Optional: run built-in lightweight signaling + RFC 5389 UDP STUN server on a VPS
localmcp signal --listen :8790 --udp-port 3478

# 3) Host: NAT hole punching via your signaling server
localmcp start --tunnel p2p_direct --p2p-port 18787 --p2p-signal http://<VPS>:8790

# 4) Client: connect directly or punch through NAT and expose a local HTTP/MCP bridge
localmcp p2p connect --target 192.168.1.20:18787 --secret-key <KEY>
localmcp p2p connect --target <DEVICE_ID> --signal http://<VPS>:8790 --secret-key <KEY>

# 5) Client: bridge directly as a stdio MCP server (supports localmcp-p2p:// URIs copied from /admin)
localmcp p2p connect --target "localmcp-p2p://..." --secret-key <KEY> --stdio

# Diagnose local NAT type, port stride, STUN external address, and UPnP mapping
localmcp p2p probe --upnp
```

### 6. Management Commands

```bash
localmcp status               # Inspect running status
localmcp url                  # Print current MCP endpoint URL
localmcp stop                 # Stop background running instance
localmcp update               # Check and apply online self-update from GitHub Releases
localmcp mesh install         # Install localmcp-mesh skill across 28 AI coding tools
localmcp mesh uninstall       # Uninstall installed mesh skills
localmcp service install      # Register OS login autostart service
localmcp service uninstall    # Remove OS login autostart service
```

---

## Core Features

### 1. Ultra-Lightweight: Single Binary, Zero CGo, Minimal Footprint
- **Minimal dependencies**: 100% pure Go with zero CGo; `go.mod` depends only on `golang.org/x/sys` and `golang.org/x/crypto`, using a custom zero-dependency pure-Go read-only SQLite reader for local session and tool indexes.
- **Compact size**: Single binaries for 7 targets (`windows/darwin/linux` `amd64` & `arm64`, plus `android/arm64`) are **~11.3–12.9 MB** (`.deb` ~3.7–4.2 MB, `.tar.gz`/`.zip` ~4.6–5.2 MB, `.AppImage`/`.dmg` ~5.0–5.9 MB, rootless Android APK ~27.4 MB) with no Node.js, Python, or Electron runtime required.
- **Aggressive memory tuning**: Built-in low-memory profile (`GOGC=20`, `GOMEMLIMIT=4 MiB`, bounded buffers, active GC reclamation, and Windows FIPS DRBG page release) for near-zero idle overhead.

### 2. Dual Protocol + Upstream MCP Aggregation Gateway
- **Streamable HTTP + Local `stdio`**: `/mcp` implements full MCP Streamable HTTP (compatible with the `2026-07-28` spec, JSON-RPC 2.0 POST, GET SSE `notifications/tools/list_changed`, DELETE session cleanup) secured by OAuth 2.1 (PKCE S256), `secret-key`, and 30-day HttpOnly HMAC sliding cookies; `localmcp stdio` integrates directly with local MCP hosts.
- **Upstream MCP auto-discovery, aggregation & reconnect**: Scans local configs from Claude, Cursor, VS Code, CC-Switch / CC-Switch Plus, Magpie, and more across `stdio`, `http`, and `sse` transports—resolving non-`PATH` binaries via Everything / Spotlight, isolating tool prefixes, and marking stopped HTTP/SSE upstreams as `offline` with background probing and automatic reconnection once their host app starts.

### 3. Non-Intrusive Background Execution & Cross-Platform Accessibility Automation
- **Smart hidden desktop execution (Windows)**: Newly spawned shell commands and interactive agent engines default to a dedicated hidden Windows desktop (`LocalMCPHidden`) to prevent window flashes or focus stealing; if a target app is already visible on the default desktop, it stays there automatically. Toggle anytime in `/admin`, the tray menu, or via `--hide-task-windows` / `--show-task-windows`.
- **Background UI automation & window capture**: `desktop_inspect` and `desktop_act` operate directly via OS accessibility trees on desktop and Android without stealing focus; `take_screenshot` supports background single-window capture via `window_id`/`app` (Windows `PrintWindow`, macOS `screencapture -l`, Linux X11); `open_target(background: true)` launches without grabbing focus.

### 4. Native Android Support (Rootless APK + Termux)
- **Rootless Android APK**: Packages the zero-CGo `android/arm64` Go core as `liblocalmcp.so` (Android 10+ W^X compliant) paired with a persistent foreground service (`LocalMcpService`) and local HTTP bridge to run the full MCP gateway and `/admin` console on-device.
- **Android accessibility bridge & audio capture**: Enabling `LocalMcpAccessibilityService` routes `desktop_inspect`, `desktop_act` (single or `steps[]` batch), `take_screenshot`, and `open_target` through Android's accessibility service; `capture_audio` captures Android microphone or system playback audio (Android 10+) directly as WAV.
- **Mobile DNS racing & tunneling**: Probes and caches reachable system/gateway/public DNS resolvers on startup and bundles/reuses Linux `arm64` tunnel binaries (`cloudflared` / `frpc`) for reliable public access on Android and Termux.

### 5. Instant Search, Native File Transfer, Masking & Code Diagnostics
- **Instant local search**: `search_files` pushes multi-word AND / `|` OR queries directly to Windows Everything IPC or macOS Spotlight across multiple roots, with guarded `content` search and concurrent directory traversal that skips build artifacts, caches, and worktrees by default.
- **Native MCP file transfer**: `transfer_file` supports native MCP blob reads (images/audio/files), chunked reads/writes with SHA-256 verification, and temporary `/f/<token>` links from `/admin`.
- **Defense-in-depth security**: Directory allowlists, default-on `SENSITIVE_PATH_GUARD`, optional `CONTROL_PIN`, and built-in text/image content masking.
- **Built-in code diagnostics**: `code_diagnostics` aggregates `tsc`, ESLint, `ruff`, and `go vet` output in one call.

### 6. Multi-Engine Session Orchestration & 28-Tool Skill Mesh
- **Cross-engine session & project discovery**: Automatically indexes local sessions and projects from Claude Code, Codex (JSONL + SQLite), OpenCode, Gemini, Doubao CLI, Cursor / Grok Build, DSH, ZCode, WorkBuddy, Antigravity, Pi, Accio, Factory, Hermes, and OpenClaw via `agent_*` tools.
- **On-demand skills & 1-click Mesh**: Discover and enable cross-ecosystem `SKILL.md` files via `local_skills`, or run `localmcp mesh install` to distribute `localmcp-mesh` across 28 AI coding tools.

---

## Architecture Comparison

| Dimension | Traditional Electron Desktop | LocalMCP Go |
| :--- | :--- | :--- |
| Runtime & Dependencies | Electron + Node.js + native addons | Pure Go single binary, zero CGo, only `golang.org/x/{sys,crypto}` |
| SQLite Reading | CGo or heavy third-party drivers | Built-in zero-dependency pure-Go read-only SQLite reader |
| Package Size | Tens to hundreds of MB | ~11.3–12.9 MB (~3.7–5.9 MB archives, ~27.4 MB Android APK) |
| Platform Coverage | Primarily desktop | Windows / macOS / Linux / Android (APK + Termux) |
| User Interface | Standalone Electron window | Lightweight native system tray + embedded `/admin` web console |
| Memory Footprint | Standard resident Electron process | `GOGC=20` / `GOMEMLIMIT=4 MiB` + proactive GC release |
| Background Execution | Prone to popups or focus stealing | Windows smart hidden desktop + background accessibility automation |

---

## Built-in MCP Tools (32 Total)

Tools are automatically filtered by OS (Windows / macOS / Linux / Android) and active permission switches, and seamlessly combine with enabled upstream aggregated MCP tools:

<details open>
<summary><strong>View all 32 built-in MCP tools</strong></summary>

| Category | Tools |
| :--- | :--- |
| **Files & Search** | `list_directory`, `read_file`, `write_file`, `edit_file`, `apply_patch`, `transfer_file`, `search_files`, `local_skills` |
| **System & Commands** | `computer_status`, `localmcp_info`, `code_diagnostics`, `run_shell`, `run_command`, `run_powershell` *(Win)*, `run_applescript` *(macOS)*, `take_screenshot` *(Desktop/Android)*, `capture_audio` *(Android)*, `open_target` *(Desktop/Android)*, `expose_port` |
| **Desktop / Mobile Automation** | `desktop_inspect` *(Desktop/Android)*, `desktop_act` *(Desktop/Android)*, `get_cursor_position` *(Win)*, `move_mouse` *(Win)*, `mouse_click` *(Win)*, `press_keys` *(Win)*, `type_text` *(Win)* |
| **Multi-Agent Orchestration** | `agent_list`, `agent_project`, `agent_register`, `agent_dispatch`, `agent_result`, `agent_notify` |

</details>

---

## Building from Source & Testing

Requires **Go 1.26+**. Because the project is 100% zero-CGo, all 7 targets (including `android/arm64`) cross-compile cleanly from any host OS:

```powershell
# Build single binary
go build -o localmcp.exe ./cmd/localmcp

# Run unit tests
go test -v ./...
```

### Cross-Platform Packaging

```powershell
# Windows PowerShell (builds all 7 platform binaries and archives)
.\scripts\build-all.ps1

# Build native Android APK (requires JDK 17, Android SDK 36, Gradle 8.14.5)
.\scripts\build-android-apk.ps1
```

```bash
# macOS / Linux
./scripts/build-all.sh
```

Pushing a `v*` tag triggers `.github/workflows/release.yml` to build and publish all platform artifacts plus SHA-256 checksums (`checksums.txt`):
- **Windows**: `localmcp-windows-{amd64,arm64}.exe`
- **macOS**: `localmcp-darwin-{arm64,amd64}.dmg` & `.zip` (ad-hoc signed by default; automatically switches to Developer ID signing & Apple notarization when `MAC_CERTIFICATE_P12` secrets are configured)
- **Linux**: `localmcp-linux-{amd64,arm64}.AppImage`, `localmcp_*.deb` & `.tar.gz`
- **Android**: `localmcp-android-arm64.apk` & `localmcp-android-arm64`

---

## Disclaimer & Acceptable Use

1. **Authorized Use Only**: This project is intended solely for personal device management, software development/debugging, operations automation, and explicitly authorized remote assistance or technical research. Installing, connecting to, tunneling, or controlling any computer, mobile device, or network without explicit written authorization from the device owner and network administrator is strictly prohibited.
2. **No Illicit or Abusive Use**: Using any capability of this project—including remote control, P2P hole punching, tunneling, command execution, file transfer, accessibility UI automation, screenshots, or audio capture—for unauthorized remote access, data exfiltration, scraping, malicious device farms, or any unlawful activity is strictly prohibited.
3. **Security & User Responsibility**: Users must follow the principle of least privilege when configuring authorized roots and security controls (read-only mode, `CONTROL_PIN`, `SECRET_KEY`, etc.) and bear full responsibility for credential security and legal compliance.
4. **No Warranty**: Provided free and open-source on an **"AS IS"** basis under the Apache License 2.0 without warranties of any kind. Authors and contributors assume no liability for any modifications, redistributions, or misuse by third parties.

---

## License

This project is a Go rewrite and derivative work based on [ssesweb/local-mcp](https://github.com/ssesweb/local-mcp) (Copyright 2026 Tong Li / QuietPhoenix `@ssesweb`), released under the **Apache License, Version 2.0**, retaining the upstream [LICENSE](./LICENSE) and [NOTICE](./NOTICE) files. Cloud-client setup demo animations and conceptual gateway artwork in this README are reused from the upstream `assets` branch under Apache 2.0.

Pursuant to Section 4(b) of the Apache License 2.0, prominent modifications in this derivative include:
- Rewriting the backend server, CLI, MCP toolset, and multi-engine session indexer in pure Go (zero CGo, depending only on `golang.org/x/sys` and `golang.org/x/crypto`), replacing external SQLite drivers with a custom zero-dependency pure-Go read-only SQLite reader;
- Replacing the Electron desktop shell with a lightweight native system tray (including Windows console window show/hide toggling) and a minimal web admin console (`/admin`, 7 languages), removing the embedded remote workbench and WebRTC stack in favor of pure-Go encrypted UDP P2P hole punching (`p2p_direct`) and a built-in signaling/STUN server (`localmcp signal`);
- Adding local `stdio` mode, upstream local/remote MCP auto-discovery and aggregation (with offline HTTP/SSE probing and auto-reconnect), on-demand skill activation, text/image masking, and temporary file share links;
- Adding Windows smart hidden desktop execution, non-intrusive desktop/Android accessibility automation and background single-window capture, Android audio capture (`capture_audio`), rootless native Android APK + Termux support with smart DNS probing, aggressive low-memory runtime tuning, and 7-platform packaging (`.exe`, `.dmg`, `.AppImage`, `.deb`, `.apk`).

---

## Community Links

- [LINUX DO](https://linux.do/) — Where possible begins.
