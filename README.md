# Claude-Bridge MCP（基于 `local-mcp-go` 深度定制版）

将本地 **Claude Code 完整私有生态**（`CLAUDE.md`、`.claude/rules`、私有 `Skills`、已安装 `Plugins`、嵌套子 `MCP` 服务，以及本地文件/命令行/桌面视觉）通过 Google 官方合规的 **Streamable HTTP + Secret Key / OAuth 2.1** 协议无缝桥接进 **Google Gemini 网页版与手机端 App**。

> 本项目基于 [x500x/local-mcp-go](https://github.com/x500x/local-mcp-go)（上游架构源自 [ssesweb/local-mcp](https://github.com/ssesweb/local-mcp)，Apache-2.0 协议）克隆并深度改造，针对 **Google Gemini 原生平台端审批**、**Claude Code 生态零配置自动同步**与**单 `.exe` 零 C 盘污染便携运行**进行了专门重构。

---

## 核心特性

### 1. 免装重型客户端，8 种公网穿透一键直连
不再强制要求预装本地 Tailscale 客户端！启动后在图形控制台「公网隧道」支持一键切换：
- **自动选择 (`auto`，默认开启)**：优先使用 **Cloudflare Quick Tunnel**（首次缺组件时自动静默下载单文件到当前目录 `.mcp-artifacts/bin/`）或内置纯 Go SSH 隧道（**Tunnl.gg** / **localhost.run**，完全免安装任何外部客户端），秒级生成公网 `https://...` 地址。
- **固定域名进阶模式**：同时保留 **Cloudflare Zero Trust 固定域名**、**自定义 FRP**、**轻量独立版 Tailscale Funnel (`tsfunnel`)** 以及 **UDP P2P 打洞直连**。

### 2. Google Gemini 平台端原生审批（Windows 本机零弹窗）
把 Google Gemini 作为唯一控制中枢，彻底摒弃打断思路的 Windows 本地弹窗，并利用隐藏桌面技术在后台静默执行终端子进程：
- **手动工作区**：`LOCAL_CONTROL_ROOTS` 的第一项是主工作区。未设置该变量时，现有默认行为是自动检测本地磁盘；建议显式配置所需的项目目录。显式清空列表则不会再添加自动目录。
- **自动授予的目录**：管理页将运行时发现的技能目录、专用 MCP 目录、提供 MCP 的已启用插件目录、已启用本地 stdio 服务的工作目录和识别出的入口目录单独展示。它们在现有权限开关允许时可供普通工具读写及运行技能脚本，不会被提升为主工作区、用于递归发现项目配置或写回 `.env`。目录若另有手动授权或仍被其他来源覆盖，停用单个服务不会撤销这些独立授权。请只启用可信的本地服务和插件。
- **工作区外审批**：启用 `GEMINI_NATIVE_APPROVAL` 时，普通工具会拒绝检测到的越界请求，并提示使用 `external_fs`、`external_shell`、`external_sub_mcp` 或 `workspace_switch`。实际确认界面由客户端决定；工具注解不是服务端审批凭证。自动化测试直接检查拒绝路径和专用入口，不会发起真实 Gemini 会话或弹窗。

### 3. Claude Code 私有生态「零维护」自动热同步
保持所有私有 Skills、提示词与插件留在本地硬盘随时编辑，不上传云端、不占网页端技能配额：
- **全局与项目提示词自动融合**：实时读取全局 `~/.claude/CLAUDE.md`、`~/.claude/rules/*.md` 以及工作区 `CLAUDE.md`、`.claude/rules/*.md`、`AGENTS.md`、`.claude/agent-memory/MEMORY.md`。
- **Skills 与 Plugins 按需懒加载**：自动扫描工作区 `.claude/skills`、`.claude/commands`、已安装的 Claude Plugins（`.claude-plugin/plugin.json`）及全局 `~/.claude/skills`；列表阶段仅返回名称与简介，需要时才通过 `skill_hub` 加载 `SKILL.md`、参考子文档或黑盒运行 `scripts/` 脚本。
- **子 MCP 自动发现与代理**：自动解析项目 `.mcp.json`、`~/.claude.json`（全局与当前项目级 `projects[<工作区>].mcpServers`）以及**已安装且已启用**的 Claude Plugins 自带 `.mcp.json`（自动忽略未安装的 `marketplaces/` 插件商店示例模板，自动展开 `${VAR}` / `${VAR:-default}` 环境变量、继承 `settings.json` 中的 `env` 与 `.credentials.json` 中的 `mcpOAuth` 登录态，自动跳过未配置凭据的远端服务，并为 `npx` / `firebase-tools` 等进程内置防卡死与长超时支持）。

#### 提示词导入与兼容性

- `claude_env` 默认在 `activeUserDirectives` 返回一份清洗后的正文，`promptDocuments` 只列来源、范围和路径。依赖 `promptDocuments[].content` 的客户端可传 `promptFormat: "legacy"`，两种模式都会过滤成对的 `<!-- OMC:START -->` / `<!-- OMC:END -->` 区块。无需改写 `CLAUDE.md` 或为特定 MCP 另写规则。
- `GUIDE_SOURCE_MODE=off` 关闭独立 GUIDE 注入；`file` 只查配置文件与本地 GUIDE，默认还会尝试全局来源。已作为规则加载的同一路径不会再次作为 GUIDE 注入。
- `includePrompts:false` 和 `describeTool` 不确认规则已送达。删除最后一份已同步的规则后，下一次可同步的调用返回 `cleared`，而非修改聊天历史。
- 分页时保持相同会话和请求参数，将 `nextCursor` 原样作为下次 `cursor`，不要自行计算偏移量。按顺序拼接 `chunk`，直到 `hasMore:false`。快照在内存中最多有效 5 分钟；过期、被淘汰、工作区或脱敏设置变化时，丢弃旧片段并从第一页重读。

### 4. 纯净单文件便携 `.exe`（零 C 盘污染）+ 图形控制台与系统托盘
- **零 C 盘污染**：双击 `claude-bridge-mcp.exe` 启动后，生成的 `.env`、`.mcp-artifacts/`（含密钥、证书、`mcp_servers.json` 及自动下载的 `bin/cloudflared.exe`）与 `.mcp-audit/` 全部严格保存在 `.exe` 所在文件夹内，删除文件夹即彻底卸载。
- **图形化 Web 控制台 + Windows 系统托盘**：自动驻留右下角托盘并打开现代化 `/admin` 管理界面（支持中文/英文等多语言、深浅色主题、实时审计日志、目录浏览切换、子 MCP 管理与隐私脱敏开关）。

---

## 三步快速使用

1. **双击运行 `claude-bridge-mcp.exe`**（放到任意非系统盘目录，如 `D:\ClaudeBridge\` 或你的项目根目录）：
   - 程序会自动在右下角显示系统托盘图标，并在浏览器打开图形控制台，同时后台自动建立免安装公网 HTTPS 隧道。
2. **复制接入地址绑定到 Google Gemini**：
   - 在控制台首页「客户端配置片段 → **Google Gemini (推荐)**」标签页：
     - **方式 A（URL 密钥直连，最快）**：直接点击「复制地址」，将形如 `https://xxxx.trycloudflare.com/mcp?secret-key=...` 的完整地址粘贴到 Google Gemini 自定义 MCP 连接器。
     - **方式 B（OAuth 2.1 标准授权）**：填入不带参数的 `https://xxxx.trycloudflare.com/mcp`，在 Gemini 弹出的授权页输入控制台显示的 `Secret Key` 点击批准即可（支持 `refresh_token` 自动续期与跨重启免重连，重置密钥即刻吊销）。
3. **在「授权目录」设置你的日常开发工作区**：
   - 工作区内的代码开发与命令执行丝滑免确认；需要跨目录读取参考资料或切换项目时，直接在 Gemini 对话框里点一次「允许」即可！
4. **（可选）配置自动重连自举与计划任务 / Gmail 远程触发（内置双版本自适应 `gemini_bootstrap`）**：
   - **Gemini 个人版 (`gemini.google.com`)**：首次接入后发送 `@你的连接器名称 配置 Gemini 自动重连`，Gemini 会调用 `gemini_bootstrap` 自动生成 `localmcp-bootstrap` 技能；后续新对话、上下文压缩或切模型掉线时均可通过技能或单次计划任务免手动 `@` 自动恢复挂载。
   - **Google Workspace 商业版 / Gemini Enterprise**：企业智能体平台下的自定义 MCP 连接器默认常驻挂载（不掉线），同时可直接结合定时巡检例行任务或 Google Workspace Studio 的 Gmail 新邮件触发器，实现「发邮件远程唤醒本机 Claude Code 自动处理工作区内任务」。

---

## 本地编译方式

环境要求：Go `1.26+`

```powershell
# Windows 一键测试并编译单文件便携版 claude-bridge-mcp.exe
.\build_exe.bat

# 或手动交叉编译
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o claude-bridge-mcp.exe ./cmd/localmcp
```

---

## 开源许可与致谢

本项目遵循 **Apache License 2.0** 开源协议（详见 [LICENSE](./LICENSE) 与 [NOTICE](./NOTICE)）：
- 基础 Go 架构克隆自 [x500x/local-mcp-go](https://github.com/x500x/local-mcp-go)
- 原始架构设计与协议规范源自 Tong Li ([ssesweb/local-mcp](https://github.com/ssesweb/local-mcp))
