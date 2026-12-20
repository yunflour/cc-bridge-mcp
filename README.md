# Claude-Bridge MCP（单文件便携版 Windows `.exe`）

将本地 **Claude Code 完整生态**（`CLAUDE.md` 环境提示词、私有 `Skills`、已安装的 `Plugins`、嵌套子 `MCP` 服务，以及本地文件/命令行/图片读取）通过 Google 官方合规的 **Streamable HTTP + OAuth 2.1** 协议无缝桥接进 **Gemini 网页版与手机端 App**。

---

## 核心特性对照

1. **纯正原生单 `.exe`、零 C 盘污染**
   * 采用 **100% Go 标准库（零第三方依赖）** 编写，编译后仅 **1 个原生 `.exe` 文件**（不像 Python `PyInstaller --onefile` 每次启动都会往 `C:\Users\<用户>\AppData\Local\Temp\_MEIxxx` 解压运行库）。
   * 配置文件 `config.json`、授权状态 `auth.json`、运行与审计日志 `logs\`、甚至子进程临时目录 `temp\` **全部严格生成在 `.exe` 同级目录下**。你可以把它放在 `D:\Tools\ClaudeBridge\claude-bridge-mcp.exe`，删掉文件夹即彻底卸载。
2. **极简配对流程（OAuth 2.1 动态注册 + 6 位配对码）**
   * 双击或命令行启动 `claude-bridge-mcp.exe`，窗口直接显示 **6 位数字配对码**。
   * 在 Gemini 网页版打开 **自定义 → 关联应用 (Connected Apps) → + 自定义**，填入 `https://<你的隧道域名>/mcp`（Client ID 与 Secret 留空）。
   * 点击下一步，在浏览器弹出的配对页输入控制台里的 **6 位配对码**，一键完成配对且长期不断连（持久化非轮换刷新令牌）。
3. **Google Gemini 平台端原生审批（告别 Windows 桌面弹窗）**
   * 彻底移除了本机 Windows 弹窗阻塞，直接对接 Google Gemini **关联应用 → 可执行的操作** 原生权限机制（通过 MCP 标准 `readOnlyHint` 与 `destructiveHint` 注解自动分流）：
   * **工作目录内免确认组（在 Gemini 设为「允许」，0 弹窗秒级执行）**：
     * `env_bootstrap`：加载本地 `CLAUDE.md`、规则、Skill 索引与子 MCP 列表
     * `workspace_fs`：工作目录内文件读、写、精确修改、列目录、正则搜索、读取图片
     * `workspace_shell`：工作目录内执行终端命令
     * `skill_hub`：浏览/按需加载本地 Skill，或在工作目录内黑盒运行技能脚本
     * `sub_mcp`：在工作目录边界内调用嵌套子 MCP 工具
     * `batch_run`：将最多 20 步工作区内操作合并为 1 次调用，节省 Gemini 网页端对话额度
     * *安全兜底*：上述工具在 Go 服务端均经过真实路径解析（防 `..`、符号链接/目录联接逃逸、环境变量逃逸、跨盘符与全局系统指令），一旦试图越出 `workspace_dir` 会被服务端**硬性拒绝**，强制模型改调下方的越界审批工具。
   * **工作目录外越界审批组（在 Gemini 保持「始终询问」，直接在 Gemini 聊天框点确认）**：
     * `external_fs`：访问工作目录之外的文件、目录或图片
     * `external_shell`：执行涉及工作目录外路径或系统级的终端命令
     * `external_sub_mcp`：调用参数涉及工作目录外路径的子 MCP 工具或技能脚本
     * `workspace_switch`：切换当前免确认安全工作目录 `workspace_dir`
4. **与 Claude Code 无缝热衔接（加减 Skill / Plugin / MCP 框架零改动）**
   * **防私有 Skill 泄露**：平时仅扫描返回 `SKILL.md` 顶部的名称与一句话简介；仅在命中任务时按需加载单个技能，或通过 `skill_hub(action="run_script")` 在本地黑盒运行脚本只回传结果。
   * **嵌套子 MCP 自动发现**：每次实时读取项目 `.mcp.json`、插件 `.mcp.json` 与 `~/.claude.json`，在 Claude Code 里新加任何 MCP 服务无需重启或修改本网关。

---

## 一、如何获取单个 `claude-bridge-mcp.exe`（两种任选）

### 方式 A：GitHub Actions 云端自动编译（推荐，免装环境）
每次推送代码后，仓库内置的 `.github/workflows/build-exe.yml` 会自动在云端编译 Windows 单文件可执行程序，直接进入仓库 **Actions → 最新一次运行 → Artifacts** 下载 `claude-bridge-mcp-windows-x64` 解压即可。

### 方式 B：本机一键编译（2 秒完成，零外部依赖）
双击运行源码目录里的 **`build_exe.bat`**（或在终端执行）：
```powershell
$env:CGO_ENABLED="0"; go build -trimpath -ldflags="-s -w" -o claude-bridge-mcp.exe .
```

---

## 二、启动、配对与 Gemini 权限设置

### 第 1 步：启动 `.exe` 并设置工作目录
首次运行 `claude-bridge-mcp.exe`（或带参数 `claude-bridge-mcp.exe -workspace "D:\MyProject"`）：
* 同级目录自动生成 `config.json`、`logs\`、`temp\`。
* 也可在本机浏览器打开 `http://127.0.0.1:8765/admin`（仅限本机访问，隧道流量强制 403）可视化修改 `workspace_dir`。

`config.json` 示例：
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
  "workspace_readonly_hint": true
}
```

### 第 2 步：开启 HTTPS 隧道转发本机 `127.0.0.1:8765`
* **Tailscale Funnel**：`tailscale funnel 8765`
* **Cloudflare Tunnel**：`cloudflared tunnel --url http://127.0.0.1:8765`
* **ngrok**：`ngrok http 8765`

### 第 3 步：在 Gemini 关联应用中确认操作权限
1. 打开 Gemini 网页版：**自定义 → 关联应用 → 选择你的连接器**（若已绑定过旧版，重新移除再添加一次连接器或刷新工具 Schema，以拉取最新的 10 个分层工具）。
2. 在 **可执行的操作** 列表中：
   * 将 **只读 / 工作区内工具**（`Env bootstrap`、`Workspace fs`、`Workspace shell`、`Skill hub`、`Sub mcp`、`Batch run`）设为 **「允许」**（你也可以按个人喜好把其中某一项单独改为「始终询问」）。
   * 将 **工作区外越界工具**（`External fs`、`External shell`、`External sub mcp`、`Workspace switch`）保持为 **「始终询问」**。
3. 之后无论是用电脑浏览器还是手机 Gemini App，工作区内操作全程无感自动跑，一旦涉及工作区外操作，审批卡片会直接弹在你的 **Gemini 对话窗口** 里！
