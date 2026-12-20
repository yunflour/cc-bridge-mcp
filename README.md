# Claude-Bridge MCP（单文件便携版 Windows `.exe`）

将本地 **Claude Code 完整生态**（`CLAUDE.md` 环境提示词、私有 `Skills`、已安装的 `Plugins`、嵌套子 `MCP` 服务，以及本地文件/命令行/图片读取）通过 Google 官方合规的 **Streamable HTTP + OAuth 2.1** 协议无缝桥接进 **Gemini 网页版与手机端 App**。

---

## 核心特性对照

1. **纯正原生单 `.exe`、零 C 盘污染**
   * 采用 **100% Go 标准库（零第三方依赖）** 编写，编译后仅 **1 个原生 `.exe` 文件**（不像 Python `PyInstaller --onefile` 每次启动都会偷偷往 `C:\Users\<用户>\AppData\Local\Temp\_MEIxxx` 解压上百 MB 运行库）。
   * 配置文件 `config.json`、授权状态 `auth.json`、运行与审计日志 `logs\`、甚至子进程临时目录 `temp\` **全部严格生成在 `.exe` 同级目录下**。你可以把它放在 `D:\Tools\ClaudeBridge\claude-bridge-mcp.exe`，删掉文件夹即彻底卸载。
2. **你期望的极简配对流程（OAuth 2.1 动态注册 + 6 位配对码）**
   * 双击或命令行启动 `claude-bridge-mcp.exe`，窗口直接显示 **6 位数字配对码**。
   * 在 Gemini 网页版打开 **设置 → 已连接的应用 (Connectors) → + 自定义 (+ Custom)**，填入 `https://<你的隧道域名>/mcp`（Client ID 与 Secret 留空）。
   * 点击下一步，在浏览器弹出的本机配对页输入控制台里的 **6 位配对码**，一键完成配对且长期不断连（持久化非轮换刷新令牌）。
3. **严格的工作目录权限边界**
   * **工作目录（`workspace_dir`）之内**：读、写、改、看图、正则搜索、终端命令、工作区内子 MCP 调用 **全程自动放行，0 确认打扰**。
   * **涉及工作目录之外的任何操作**（包括外部绝对路径、`..` 越界、符号链接/目录联接逃逸、引用 `%USERPROFILE%`/`%APPDATA%`、系统级命令、跨目录子 MCP 参数或切换工作区）：自动拦截并调用 Windows 原生 `user32.dll` 弹出置顶确认框（默认焦点在 **【否(N)】** 防误触回车），同时支持在本机 `http://127.0.0.1:8765/admin` 面板点击批准或拒绝。
4. **与 Claude Code 无缝热衔接（加减 Skill / Plugin / MCP 框架零改动）**
   * 对 Gemini 固定暴露 **7 个总机元工具（Meta-Tools）**：`env_bootstrap`、`fs_ops`、`shell_exec`、`skill_hub`、`sub_mcp`、`batch_run`、`approval_status`。
   * **防私有 Skill 泄露**：平时仅扫描返回 `SKILL.md` 顶部的名称与一句话简介；仅在命中任务时按需加载单个技能，或通过 `skill_hub(action="run_script")` 在本地黑盒运行脚本只回传结果。
   * **节省网页端额度**：内置 `batch_run` 批处理引擎，允许网页端把多步读写、搜索、命令和子 MCP 调用打包进 **1 轮对话** 完成。

---

## 一、如何生成单个 `claude-bridge-mcp.exe`（两种任选）

### 方式 A：本机一键编译（推荐，2 秒完成，无需联网下载任何依赖）
1. 确保电脑有 Go 1.22+（如果不想装进 C 盘，直接去 `https://go.dev/dl/` 下载 `go1.xx.windows-amd64.zip` 免安装版解压到 D 盘即可）。
2. 双击运行源码目录里的 **`build_exe.bat`**（或在终端执行）：
   ```powershell
   $env:CGO_ENABLED="0"; go build -trimpath -ldflags="-s -w" -o claude-bridge-mcp.exe .
   ```
3. 把生成的单个 **`claude-bridge-mcp.exe`** 拷到任意目录（例如 `D:\ClaudeBridge\`）即可独立运行，源码文件夹不再需要。

### 方式 B：不用本机装编译器（GitHub Actions 云端自动打包）
把本目录推到你的私有 GitHub 仓库，仓库内置的 `.github/workflows/build-exe.yml` 会自动编译并在 Actions Artifacts 里产出 `claude-bridge-mcp.exe` 供直接下载。

---

## 二、启动、配置与配对全流程

### 第 1 步：启动 `.exe` 并设置工作目录
首次运行 `claude-bridge-mcp.exe`（也可以带参数 `claude-bridge-mcp.exe -workspace "D:\MyProject"`）：
* 同级目录会自动生成 `config.json`、`logs\`、`temp\`。
* 你既可以直接用记事本改同目录的 `config.json`，也可以在浏览器打开本机专属控制台 **`http://127.0.0.1:8765/admin`**（该面板强制拦截一切公网隧道访问，仅本机可打开）可视化修改 `workspace_dir`。

`config.json` 字段说明：
```json
{
  "listen_addr": "127.0.0.1:8765",
  "public_url": "",
  "workspace_dir": "D:\\MyProject",
  "claude_config_dir": "",
  "allow_readonly_claude_home": true,
  "isolate_temp_dir": true,
  "static_pairing_pin": "",
  "command_timeout_sec": 120,
  "approval_sync_wait_sec": 24,
  "approval_ttl_sec": 300
}
```
* `workspace_dir`：你的免确认安全工作目录。
* `claude_config_dir`：留空则只读扫描默认 `~/.claude` 与 `~/.claude.json`（绝不向其写入任何内容）；如果你把 Claude Code 也迁到了 D 盘，填对应路径即可。
* `allow_readonly_claude_home`：`true` 表示允许只读加载全局 Claude Code 的 `CLAUDE.md`、技能目录和 `.mcp.json`；若设为 `false`，连读取全局 `~/.claude` 技能也会弹窗向你审批。

### 第 2 步：开启 HTTPS 隧道转发本机 `127.0.0.1:8765`
因为 Gemini 网页版运行在 Google 云端，必须通过 HTTPS 访问你的 MCP 端点，任选你习惯的隧道工具：
* **Tailscale Funnel**：`tailscale funnel 8765`
* **Cloudflare Tunnel**：`cloudflared tunnel --url http://127.0.0.1:8765`（或绑定固定域名）
* **ngrok**：`ngrok http 8765`

### 第 3 步：在 Gemini 网页端填入 MCP 地址并配对
1. 打开 Gemini 网页版：**设置 → 已连接的应用 (Connectors) → + 自定义 (+ Custom)**。
2. 在 MCP Server URL 填入：`https://<你的隧道域名>/mcp`（展开高级设置里的 Client ID / Secret **全部留空**，网关内置了动态客户端注册 DCR）。
3. 点击下一步，浏览器会跳转到你本机的安全配对界面，输入 `.exe` 黑色控制台窗口（或 `/admin` 页面）显示的 **6 位配对码**，点击 **确认配对并授权连接**。
4. 配对完成后，在任意对话里 `@` 你的自定义连接器，让它先调一次 `env_bootstrap`，即可无缝使用你本地的 Claude Code 环境、技能、插件和全部子 MCP！
