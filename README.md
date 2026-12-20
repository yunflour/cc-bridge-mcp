# Claude-Bridge MCP v1.2（单文件便携版 `.exe` · 内置图形界面与 Tailscale 自动穿透）

将本地 **Claude Code 完整生态**（`CLAUDE.md` 环境提示词、私有 `Skills`、已安装的 `Plugins`、嵌套子 `MCP` 服务，以及本地文件/命令行/图片读取）通过 Google 官方合规的 **Streamable HTTP + OAuth 2.1** 协议无缝桥接进 **Gemini 网页版与手机端 App**。

---

## 核心亮点

1. **双击即出独立图形控制台（告别手敲命令行与记事本改配置）**
   * 启动 `claude-bridge-mcp.exe` 自动弹出独立应用模式的 **图形化控制台窗口**（若已在后台运行，再次双击 `.exe` 会自动唤出图形窗口而不会报端口冲突）。
   * 支持在图形界面里直接调用 **Windows 原生资源管理器文件夹选择框** 设置 `workspace_dir`，支持一键隐藏/显示后台黑框终端、实时查看运行日志与安全审计记录、一键安全退出。
2. **内置 Tailscale Funnel 全流程托管（免费固定 HTTPS 域名）**
   * 自动检测本机 Tailscale 状态、登录状态与 MagicDNS 域名。
   * 在图形界面点击 **「⚡ 一键开启 Tailscale Funnel 穿透」** 即可自动完成公网 HTTPS 映射并生成完整的 `https://<你的设备>.<tailnet>.ts.net/mcp` 地址，一键复制即可填入 Gemini。
   * 若你的 Tailscale 账号是首次使用 Funnel，界面会自动提取出官方一键开启权限按钮，点一下即可完成授权；还支持勾选「启动 `.exe` 时自动开启 Funnel」。
3. **纯正原生单 `.exe`、零 C 盘污染**
   * 100% Go 标准库编写（`CGO_ENABLED=0`，零第三方依赖），配置文件 `config.json`、授权状态 `auth.json`、日志 `logs\` 与子进程临时目录 `temp\` **全部严格生成在 `.exe` 同级目录**。
4. **Google Gemini 平台端原生审批（无需任何 Windows 桌面弹窗）**
   * **工作目录内免确认组（在 Gemini 设为「允许」，0 弹窗秒跑）**：`env_bootstrap`、`workspace_fs`、`workspace_shell`、`skill_hub`、`sub_mcp`、`batch_run`（服务端硬性防越界，禁止触碰工作区外资源）。
   * **工作目录外越界审批组（在 Gemini 保持「始终询问」，直接在 Gemini 聊天窗口弹原生确认卡）**：`external_fs`、`external_shell`、`external_sub_mcp`、`workspace_switch`。

---

## 一、获取单个 `claude-bridge-mcp.exe`

* **GitHub Actions 自动打包（免装环境）**：推送到 GitHub 仓库后，在仓库 **Actions → Build Portable Windows EXE → Artifacts** 下载 `claude-bridge-mcp-windows-x64` 解压即得单个 `.exe`。
* **本机一键编译**：双击 `build_exe.bat`（或执行 `$env:CGO_ENABLED="0"; go build -trimpath -ldflags="-s -w" -o claude-bridge-mcp.exe .`）。

---

## 二、图形化三步使用流程

1. **双击启动 `claude-bridge-mcp.exe`**：自动弹出图形控制台窗口。在「工作目录与系统设置」页点击 **「📁 浏览选择文件夹...」** 选定你的项目工作目录并保存。
2. **一键开启穿透**：回到首页点击 **「⚡ 一键开启 Tailscale Funnel 穿透」**，点击 **「📋 复制地址」** 复制自动生成的 `https://xxx.ts.net/mcp`。
3. **在 Gemini 完成配对与权限确认**：
   * 打开 Gemini 网页端 **自定义 → 关联应用 → + 自定义**，粘贴地址（Client ID/Secret 留空），输入图形界面上显示的 **6 位配对码**。
   * 在 **可执行的操作** 页面，确认 6 个工作区内工具为 **「允许」**，4 个 `external_*` / `workspace_switch` 越界工具为 **「始终询问」**，即可开始在网页或手机 App 上远程丝滑调用本地 Claude Code 全套生态！
