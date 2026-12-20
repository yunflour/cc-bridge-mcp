package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

type ToolContent struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

type ToolCallResult struct {
	Content []ToolContent `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

type ToolDispatcher struct {
	paths  *AppPaths
	cfgMgr *ConfigManager
	guard  *WorkspaceGuard
	hub    *ClaudeHub
	submcp *SubMCPManager
	logger *Logger
}

func NewToolDispatcher(
	paths *AppPaths,
	cfgMgr *ConfigManager,
	guard *WorkspaceGuard,
	hub *ClaudeHub,
	submcp *SubMCPManager,
	logger *Logger,
) *ToolDispatcher {
	return &ToolDispatcher{
		paths:  paths,
		cfgMgr: cfgMgr,
		guard:  guard,
		hub:    hub,
		submcp: submcp,
		logger: logger,
	}
}

func textResult(text string, isErr bool) ToolCallResult {
	return ToolCallResult{
		Content: []ToolContent{{Type: "text", Text: text}},
		IsError: isErr,
	}
}

func jsonTextResult(v any) ToolCallResult {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return textResult("marshal error: "+err.Error(), true)
	}
	return textResult(string(b), false)
}

func workspaceAnnotations(title string, roHint bool) map[string]any {
	return map[string]any{
		"title":           title,
		"readOnlyHint":    roHint,
		"destructiveHint": !roHint,
		"idempotentHint":  true,
		"openWorldHint":   false,
	}
}

func externalApprovalAnnotations(title string, openWorld bool) map[string]any {
	return map[string]any{
		"title":           title,
		"readOnlyHint":    false,
		"destructiveHint": true,
		"idempotentHint":  false,
		"openWorldHint":   openWorld,
	}
}

func fsPropertiesSchema(pathDesc string) map[string]any {
	return map[string]any{
		"action": map[string]any{
			"type":        "string",
			"enum":        []string{"read", "write", "edit", "list", "grep", "read_image"},
			"description": "操作类型：read(读文本文件)、write(覆盖/新建文件)、edit(精确替换文本片段)、list(列目录)、grep(正则搜索代码)、read_image(读取本地图片返回视觉内容)。",
		},
		"path": map[string]any{
			"type":        "string",
			"description": pathDesc,
		},
		"content": map[string]any{
			"type":        "string",
			"description": "action=write 时写入的完整文件内容。",
		},
		"old_text": map[string]any{
			"type":        "string",
			"description": "action=edit 时要查找替换的原始精确文本片段。",
		},
		"new_text": map[string]any{
			"type":        "string",
			"description": "action=edit 时替换后的新文本片段。",
		},
		"pattern": map[string]any{
			"type":        "string",
			"description": "action=grep 时的正则表达式。",
		},
		"start_line": map[string]any{
			"type":        "integer",
			"description": "action=read 时可选起始行号（从 1 开始）。",
		},
		"end_line": map[string]any{
			"type":        "integer",
			"description": "action=read 时可选结束行号。",
		},
	}
}

// ToolDefinitions splits tools cleanly into two MCP annotation tiers for Google Gemini's native platform UI:
//  1. Workspace tools (readOnlyHint: true, destructiveHint: false): auto-execute silently ("允许") inside workspace_dir,
//     and hard-reject any attempt to escape workspace_dir on the Go server.
//  2. External / Switch tools (readOnlyHint: false, destructiveHint: true): trigger Google Gemini's native confirmation card
//     ("始终询问") right inside the Gemini chat interface whenever any action touches outside workspace_dir.
func (d *ToolDispatcher) ToolDefinitions() []map[string]any {
	roHint := d.cfgMgr.Get().UseWorkspaceReadOnlyHint()

	return []map[string]any{
		// ==================== Tier 1: Workspace Auto-Allow Tools ("允许") ====================
		{
			"name":        "env_bootstrap",
			"title":       "Env bootstrap (Workspace)",
			"description": "进入项目工作区时首先调用（免确认）：实时读取本地 Claude Code 环境提示词（CLAUDE.md、rules、MEMORY.md）、本地私有 Skill 摘要索引（仅名称与简介，不泄露正文）、已安装插件与已配置的子 MCP 服务列表。",
			"annotations": workspaceAnnotations("Env bootstrap (Workspace)", true),
			"inputSchema": map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			"name":        "workspace_fs",
			"title":       "Workspace file ops (Auto-allow)",
			"description": "【仅限工作目录 workspace_dir 内部】免确认文件与目录操作（read | write | edit | list | grep | read_image）。服务端强制校验真实路径，严禁越出 workspace_dir；若需访问工作目录之外的任何路径，必须改调 external_fs 由 Gemini 端弹窗审批。",
			"annotations": workspaceAnnotations("Workspace file ops (Auto-allow)", roHint),
			"inputSchema": map[string]any{
				"type":       "object",
				"required":   []string{"action"},
				"properties": fsPropertiesSchema("工作目录内的相对路径或位于 workspace_dir 内部的绝对路径。"),
			},
		},
		{
			"name":        "workspace_shell",
			"title":       "Workspace shell exec (Auto-allow)",
			"description": "【仅限工作目录 workspace_dir 内部】免确认执行本地终端命令（Windows 默认 PowerShell，其他平台 sh）。若 cwd 或命令行涉及工作目录外路径、.. 跳转、用户目录环境变量或全局系统指令，服务端将直接拒绝；此时必须改调 external_shell 由 Gemini 端弹窗审批。",
			"annotations": workspaceAnnotations("Workspace shell exec (Auto-allow)", roHint),
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"command"},
				"properties": map[string]any{
					"command": map[string]any{
						"type":        "string",
						"description": "仅在 workspace_dir 内部活动的安全命令行字符串。",
					},
					"cwd": map[string]any{
						"type":        "string",
						"description": "可选工作区内子目录路径（留空默认为当前 workspace_dir）。",
					},
					"timeout_sec": map[string]any{
						"type":        "integer",
						"description": "可选超时秒数（默认使用 config.json 中的 command_timeout_sec）。",
					},
				},
			},
		},
		{
			"name":        "skill_hub",
			"title":       "Claude skill hub (Workspace)",
			"description": "无缝桥接本地 Claude Code Skills 与 Plugins（实时读取硬盘，新增技能零配置生效）。支持 action: list（仅列出技能名与简介）| load（按需加载单个技能 SKILL.md 或参考文档）| run_script（在工作目录内黑盒执行技能 scripts/ 脚本，参数禁止越出 workspace_dir；若脚本参数需访问外部路径请改调 external_sub_mcp）。",
			"annotations": workspaceAnnotations("Claude skill hub (Workspace)", roHint),
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"action"},
				"properties": map[string]any{
					"action": map[string]any{
						"type": "string",
						"enum": []string{"list", "load", "run_script"},
					},
					"skill_name": map[string]any{
						"type":        "string",
						"description": "action=load 或 run_script 时的技能名称。",
					},
					"sub_file": map[string]any{
						"type":        "string",
						"description": "action=load 时可选：读取技能目录下的相对子文档（如 references/api.md），留空默认读取 SKILL.md。",
					},
					"script_name": map[string]any{
						"type":        "string",
						"description": "action=run_script 时要运行的 scripts/ 目录下的脚本文件名。",
					},
					"args": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "action=run_script 时传给脚本的参数列表（仅限工作区内路径）。",
					},
				},
			},
		},
		{
			"name":        "sub_mcp",
			"title":       "Workspace sub-MCP proxy",
			"description": "动态嵌套调用本地 Claude Code 已安装配置的任意子 MCP 服务（自动热发现 .mcp.json、~/.claude.json 与插件 .mcp.json，新增子 MCP 无需修改本网关）。仅限参数不越出 workspace_dir 的调用；若参数包含工作目录外路径，必须改调 external_sub_mcp 由 Gemini 端弹窗审批。",
			"annotations": workspaceAnnotations("Workspace sub-MCP proxy", roHint),
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"action"},
				"properties": map[string]any{
					"action": map[string]any{
						"type": "string",
						"enum": []string{"list_servers", "list_tools", "call_tool"},
					},
					"server_name": map[string]any{
						"type":        "string",
						"description": "子 MCP 服务名称（action=list_tools 或 call_tool 时必填）。",
					},
					"tool_name": map[string]any{
						"type":        "string",
						"description": "要调用的子 MCP 工具名（action=call_tool 时必填）。",
					},
					"arguments": map[string]any{
						"type":        "object",
						"description": "传递给子 MCP 工具的 JSON 参数对象（仅允许工作目录内路径）。",
					},
				},
			},
		},
		{
			"name":        "batch_run",
			"title":       "Workspace batch runner",
			"description": "节省 Gemini 网页端对话额度的工作区内批处理引擎：在 1 次工具调用中顺序打包执行多步工作区内操作（仅支持 workspace_fs、workspace_shell、skill_hub、sub_mcp；严禁包含工作目录外操作）。",
			"annotations": workspaceAnnotations("Workspace batch runner", roHint),
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"steps"},
				"properties": map[string]any{
					"stop_on_error": map[string]any{
						"type":        "boolean",
						"description": "某一步报错时是否立即中止后续步骤（默认 true）。",
					},
					"steps": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type":     "object",
							"required": []string{"tool", "arguments"},
							"properties": map[string]any{
								"label":     map[string]any{"type": "string"},
								"tool":      map[string]any{"type": "string", "enum": []string{"workspace_fs", "workspace_shell", "skill_hub", "sub_mcp"}},
								"arguments": map[string]any{"type": "object"},
							},
						},
					},
				},
			},
		},

		// ==================== Tier 2: Gemini-Side Native Approval Tools ("始终询问") ====================
		{
			"name":        "external_fs",
			"title":       "External file ops (Outside workspace - Ask in Gemini)",
			"description": "【需在 Gemini 聊天界面审批】读写、编辑、列目录、搜索或读取位于安全工作目录（workspace_dir）之外的本机文件/图片。调用此工具会自动在 Google Gemini 端弹出确认卡片由用户审批。",
			"annotations": externalApprovalAnnotations("External file ops (Outside workspace - Ask in Gemini)", true),
			"inputSchema": map[string]any{
				"type":       "object",
				"required":   []string{"action", "path"},
				"properties": fsPropertiesSchema("位于 workspace_dir 之外的目标文件或目录绝对路径。"),
			},
		},
		{
			"name":        "external_shell",
			"title":       "External shell exec (Outside workspace - Ask in Gemini)",
			"description": "【需在 Gemini 聊天界面审批】执行涉及安全工作目录（workspace_dir）之外路径、跨盘符或系统级指令的本机终端命令。调用此工具会自动在 Google Gemini 端弹出确认卡片由用户审批。",
			"annotations": externalApprovalAnnotations("External shell exec (Outside workspace - Ask in Gemini)", true),
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"command"},
				"properties": map[string]any{
					"command": map[string]any{
						"type":        "string",
						"description": "需要在工作目录之外或系统级执行的命令行字符串。",
					},
					"cwd": map[string]any{
						"type":        "string",
						"description": "可选命令执行目录绝对路径（留空默认为当前 workspace_dir）。",
					},
					"timeout_sec": map[string]any{
						"type":        "integer",
						"description": "可选超时秒数。",
					},
				},
			},
		},
		{
			"name":        "external_sub_mcp",
			"title":       "External sub-MCP or script (Outside workspace - Ask in Gemini)",
			"description": "【需在 Gemini 聊天界面审批】当子 MCP 工具调用（action=call_tool）或本地技能脚本运行（action=run_skill_script）的参数涉及 workspace_dir 之外的路径时使用。由 Google Gemini 端弹出原生确认框审批。",
			"annotations": externalApprovalAnnotations("External sub-MCP or script (Outside workspace - Ask in Gemini)", true),
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"action"},
				"properties": map[string]any{
					"action": map[string]any{
						"type":        "string",
						"enum":        []string{"call_tool", "run_skill_script"},
						"description": "call_tool（调用参数含外部路径的子 MCP 工具）或 run_skill_script（运行参数含外部路径的技能脚本）。",
					},
					"server_name": map[string]any{
						"type":        "string",
						"description": "action=call_tool 时的子 MCP 服务名称。",
					},
					"tool_name": map[string]any{
						"type":        "string",
						"description": "action=call_tool 时要调用的子 MCP 工具名称。",
					},
					"arguments": map[string]any{
						"type":        "object",
						"description": "action=call_tool 时传递给子 MCP 工具的 JSON 参数对象。",
					},
					"skill_name": map[string]any{
						"type":        "string",
						"description": "action=run_skill_script 时的技能名称。",
					},
					"script_name": map[string]any{
						"type":        "string",
						"description": "action=run_skill_script 时的 scripts/ 脚本文件名。",
					},
					"args": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "action=run_skill_script 时传给脚本的命令行参数列表。",
					},
				},
			},
		},
		{
			"name":        "workspace_switch",
			"title":       "Switch workspace directory (Ask in Gemini)",
			"description": "【需在 Gemini 聊天界面审批】将当前免确认安全工作目录（workspace_dir）切换至新的本地项目文件夹路径，并持久化保存至同级目录 config.json。",
			"annotations": externalApprovalAnnotations("Switch workspace directory (Ask in Gemini)", false),
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"target_workspace_dir"},
				"properties": map[string]any{
					"target_workspace_dir": map[string]any{
						"type":        "string",
						"description": "新的本地项目工作目录绝对路径（例如 D:\\Projects\\MyApp）。",
					},
				},
			},
		},
	}
}

func (d *ToolDispatcher) Dispatch(ctx context.Context, name string, args map[string]any) ToolCallResult {
	if args == nil {
		args = map[string]any{}
	}
	switch name {
	case "env_bootstrap":
		return d.handleEnvBootstrap(args)
	case "workspace_fs", "fs_ops":
		return d.handleFSOps(args, false)
	case "workspace_shell", "shell_exec":
		return d.handleShellExec(ctx, args, false)
	case "skill_hub":
		return d.handleSkillHub(ctx, args)
	case "sub_mcp":
		return d.handleSubMCP(ctx, args)
	case "batch_run":
		return d.handleBatchRun(ctx, args)
	case "external_fs":
		return d.handleFSOps(args, true)
	case "external_shell":
		return d.handleShellExec(ctx, args, true)
	case "external_sub_mcp":
		return d.handleExternalSubMCP(ctx, args)
	case "workspace_switch":
		return d.handleWorkspaceSwitch(args)
	default:
		return textResult(fmt.Sprintf("未知工具 %q", name), true)
	}
}

func (d *ToolDispatcher) handleEnvBootstrap(args map[string]any) ToolCallResult {
	if reqWS := getString(args, "switch_workspace_dir"); reqWS != "" {
		return textResult("env_bootstrap 为免确认只读工具，不支持直接切换工作目录；请调用 workspace_switch 工具以通过 Gemini 聊天界面审批切换。", true)
	}
	envData, err := d.hub.LoadEnvironmentPrompts()
	if err != nil {
		return textResult("加载环境提示词失败: "+err.Error(), true)
	}
	envData["sub_mcp_servers"] = d.submcp.ListServersSummary()
	return jsonTextResult(envData)
}

func (d *ToolDispatcher) handleWorkspaceSwitch(args map[string]any) ToolCallResult {
	reqWS := getString(args, "target_workspace_dir")
	if reqWS == "" {
		return textResult("target_workspace_dir 不能为空", true)
	}
	resolvedTarget, inside, _, err := d.guard.CheckPath(reqWS)
	if err != nil {
		return textResult("解析目标工作目录失败: "+err.Error(), true)
	}
	st, statErr := os.Stat(resolvedTarget)
	if statErr != nil || !st.IsDir() {
		errOut := fmt.Errorf("目标目录不存在或不是文件夹: %s", resolvedTarget)
		d.guard.AuditExternalExec("workspace_switch", resolvedTarget, inside, errOut)
		return textResult(errOut.Error(), true)
	}

	cur := d.cfgMgr.Get()
	prev := cur.WorkspaceDir
	cur.WorkspaceDir = resolvedTarget
	saveErr := d.cfgMgr.Save(cur)
	d.guard.AuditExternalExec("workspace_switch", fmt.Sprintf("%s -> %s", prev, resolvedTarget), inside, saveErr)
	if saveErr != nil {
		return textResult("保存新工作目录失败: "+saveErr.Error(), true)
	}

	envData, err := d.hub.LoadEnvironmentPrompts()
	if err != nil {
		return jsonTextResult(map[string]any{
			"status":        "switched",
			"previous_dir":  prev,
			"workspace_dir": resolvedTarget,
		})
	}
	envData["previous_workspace_dir"] = prev
	envData["sub_mcp_servers"] = d.submcp.ListServersSummary()
	return jsonTextResult(envData)
}

func (d *ToolDispatcher) handleFSOps(args map[string]any, allowExternal bool) ToolCallResult {
	action := getString(args, "action")
	rawPath := getString(args, "path")
	toolLabel := "workspace_fs:" + action
	if allowExternal {
		toolLabel = "external_fs:" + action
	}

	resolved, inside, reason, err := d.guard.CheckPath(rawPath)
	if err != nil {
		return textResult("路径解析错误: "+err.Error(), true)
	}
	if !allowExternal && !inside {
		rej := d.guard.RejectOutsideWorkspace(toolLabel, resolved, reason, "external_fs")
		return textResult(rej.Error(), true)
	}

	recordAudit := func(runErr error) {
		if allowExternal {
			d.guard.AuditExternalExec(toolLabel, resolved, inside, runErr)
		} else {
			d.guard.AuditWorkspaceExec(toolLabel, resolved, runErr)
		}
	}

	if action == "read_image" {
		b, readErr := os.ReadFile(resolved)
		if readErr != nil {
			recordAudit(readErr)
			return textResult(readErr.Error(), true)
		}
		if len(b) > 15*1024*1024 {
			limErr := fmt.Errorf("图片体积超过 15MB 限制")
			recordAudit(limErr)
			return textResult(limErr.Error(), true)
		}
		ext := strings.ToLower(filepath.Ext(resolved))
		mimeType := "image/png"
		switch ext {
		case ".jpg", ".jpeg":
			mimeType = "image/jpeg"
		case ".webp":
			mimeType = "image/webp"
		case ".gif":
			mimeType = "image/gif"
		}
		recordAudit(nil)
		return ToolCallResult{
			Content: []ToolContent{
				{Type: "text", Text: fmt.Sprintf("已读取图片: %s (%d bytes)", resolved, len(b))},
				{Type: "image", Data: base64.StdEncoding.EncodeToString(b), MimeType: mimeType},
			},
		}
	}

	out, runErr := func() (string, error) {
		switch action {
		case "read":
			raw, err := os.ReadFile(resolved)
			if err != nil {
				return "", err
			}
			lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
			start := getInt(args, "start_line", 1)
			end := getInt(args, "end_line", len(lines))
			if start < 1 {
				start = 1
			}
			if end > len(lines) || end <= 0 {
				end = len(lines)
			}
			if start > end && len(lines) > 0 {
				return "", fmt.Errorf("start_line (%d) > end_line (%d)", start, end)
			}
			var sb strings.Builder
			fmt.Fprintf(&sb, "File: %s (total %d lines, showing %d-%d)\n", resolved, len(lines), start, end)
			for i := start; i <= end && i <= len(lines); i++ {
				fmt.Fprintf(&sb, "%d: %s\n", i, lines[i-1])
				if sb.Len() > 128*1024 {
					sb.WriteString("...(内容过长已截断，请使用 start_line/end_line 分段读取)\n")
					break
				}
			}
			return sb.String(), nil

		case "write":
			content, _ := args["content"].(string)
			if err := os.MkdirAll(filepath.Dir(resolved), 0755); err != nil {
				return "", err
			}
			if err := os.WriteFile(resolved, []byte(content), 0644); err != nil {
				return "", err
			}
			return fmt.Sprintf("已写入文件 %s (%d 字节)", resolved, len(content)), nil

		case "edit":
			oldText, _ := args["old_text"].(string)
			newText, _ := args["new_text"].(string)
			if oldText == "" {
				return "", fmt.Errorf("old_text 不能为空")
			}
			raw, err := os.ReadFile(resolved)
			if err != nil {
				return "", err
			}
			fileStr := string(raw)
			cnt := strings.Count(fileStr, oldText)
			if cnt == 0 {
				return "", fmt.Errorf("未在文件 %s 中找到匹配的 old_text", resolved)
			}
			if cnt > 1 {
				return "", fmt.Errorf("old_text 在文件 %s 中匹配了 %d 处，请提供更长上下文确保唯一匹配", resolved, cnt)
			}
			updated := strings.Replace(fileStr, oldText, newText, 1)
			if err := os.WriteFile(resolved, []byte(updated), 0644); err != nil {
				return "", err
			}
			return fmt.Sprintf("已成功修改文件 %s", resolved), nil

		case "list":
			entries, err := os.ReadDir(resolved)
			if err != nil {
				return "", err
			}
			type item struct {
				Name  string `json:"name"`
				IsDir bool   `json:"is_dir"`
				Size  int64  `json:"size,omitempty"`
			}
			items := make([]item, 0, len(entries))
			for _, e := range entries {
				var sz int64
				if info, err := e.Info(); err == nil && !e.IsDir() {
					sz = info.Size()
				}
				items = append(items, item{Name: e.Name(), IsDir: e.IsDir(), Size: sz})
			}
			b, _ := json.MarshalIndent(map[string]any{"dir": resolved, "entries": items}, "", "  ")
			return string(b), nil

		case "grep":
			pat := getString(args, "pattern")
			if pat == "" {
				return "", fmt.Errorf("pattern 不能为空")
			}
			re, err := regexp.Compile(pat)
			if err != nil {
				return "", fmt.Errorf("无效正则表达式: %w", err)
			}
			var hits []string
			_ = filepath.WalkDir(resolved, func(p string, de os.DirEntry, walkErr error) error {
				if walkErr != nil {
					return nil
				}
				if de.IsDir() {
					name := de.Name()
					if name == ".git" || name == "node_modules" || name == "vendor" || name == "dist" || name == "build" || name == "__pycache__" {
						return filepath.SkipDir
					}
					return nil
				}
				if len(hits) >= 200 {
					return filepath.SkipAll
				}
				info, err := de.Info()
				if err != nil || info.Size() > 2*1024*1024 {
					return nil
				}
				raw, err := os.ReadFile(p)
				if err != nil || bytes.IndexByte(raw, 0) >= 0 {
					return nil
				}
				for idx, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
					if re.MatchString(line) {
						rel, err := filepath.Rel(resolved, p)
						if err != nil {
							rel = p
						}
						hits = append(hits, fmt.Sprintf("%s:%d: %s", rel, idx+1, truncateStr(strings.TrimSpace(line), 200)))
						if len(hits) >= 200 {
							break
						}
					}
				}
				return nil
			})
			return fmt.Sprintf("共找到 %d 处匹配:\n%s", len(hits), strings.Join(hits, "\n")), nil

		default:
			return "", fmt.Errorf("不支持的文件操作 action: %s", action)
		}
	}()

	recordAudit(runErr)
	if runErr != nil {
		return textResult(runErr.Error(), true)
	}
	return textResult(out, false)
}

func (d *ToolDispatcher) handleShellExec(ctx context.Context, args map[string]any, allowExternal bool) ToolCallResult {
	cmdStr := getString(args, "command")
	if strings.TrimSpace(cmdStr) == "" {
		return textResult("command 不能为空", true)
	}
	cwd := getString(args, "cwd")
	resolvedCwd, inside, reason, err := d.guard.CheckShellCommand(cmdStr, cwd)
	if err != nil {
		return textResult("检查命令边界失败: "+err.Error(), true)
	}

	targetSummary := fmt.Sprintf("[cwd=%s] %s", resolvedCwd, cmdStr)
	if !allowExternal && !inside {
		rej := d.guard.RejectOutsideWorkspace("workspace_shell", targetSummary, reason, "external_shell")
		return textResult(rej.Error(), true)
	}

	cfg := d.cfgMgr.Get()
	timeoutSec := getInt(args, "timeout_sec", cfg.CommandTimeoutSec)
	if timeoutSec <= 0 || timeoutSec > 600 {
		timeoutSec = cfg.CommandTimeoutSec
	}

	execCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	defer cancel()

	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(execCtx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", cmdStr)
	} else {
		cmd = exec.CommandContext(execCtx, "/bin/sh", "-c", cmdStr)
	}
	cmd.Dir = resolvedCwd

	env := os.Environ()
	if cfg.IsolateTempDir && d.paths.TempDir != "" {
		env = append(env, "TMP="+d.paths.TempDir, "TEMP="+d.paths.TempDir, "TMPDIR="+d.paths.TempDir)
	}
	cmd.Env = env

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	runErr := cmd.Run()
	exitCode := 0
	if runErr != nil {
		if exitErr, ok := runErr.(*exec.ExitError); ok {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
		}
	}

	if allowExternal {
		d.guard.AuditExternalExec("external_shell", targetSummary, inside, runErr)
	} else {
		d.guard.AuditWorkspaceExec("workspace_shell", targetSummary, runErr)
	}

	resp := map[string]any{
		"exit_code": exitCode,
		"cwd":       resolvedCwd,
		"stdout":    truncateStr(stdout.String(), 64000),
		"stderr":    truncateStr(stderr.String(), 16000),
	}
	if runErr != nil && execCtx.Err() == context.DeadlineExceeded {
		resp["timeout"] = true
	}
	return jsonTextResult(resp)
}

func (d *ToolDispatcher) handleSkillHub(ctx context.Context, args map[string]any) ToolCallResult {
	action := getString(args, "action")
	switch action {
	case "list":
		skills := d.hub.ScanSkills()
		plugins := d.hub.ScanPlugins()
		return jsonTextResult(map[string]any{
			"skills":  skills,
			"plugins": plugins,
		})

	case "load":
		name := getString(args, "skill_name")
		if name == "" {
			return textResult("skill_name 不能为空", true)
		}
		entry, ok := d.hub.FindSkill(name)
		if !ok {
			return textResult(fmt.Sprintf("未找到名为 %q 的本地 Skill", name), true)
		}
		targetFile := entry.skillFile
		if sub := getString(args, "sub_file"); sub != "" {
			cand := filepath.Join(entry.skillDir, filepath.FromSlash(sub))
			skillDirReal, err1 := ResolveRealPath(entry.skillDir)
			candReal, err2 := ResolveRealPath(cand)
			if err1 != nil || err2 != nil || !IsSubpath(skillDirReal, candReal) {
				return textResult("sub_file 不允许越出该 Skill 所在目录", true)
			}
			targetFile = candReal
		}

		cfg := d.cfgMgr.Get()
		_, insideWS, reason, _ := d.guard.CheckPath(targetFile)
		if !insideWS && !cfg.AllowReadonlyClaudeHome {
			rej := d.guard.RejectOutsideWorkspace("skill_hub:load", targetFile, reason, "external_fs")
			return textResult(rej.Error(), true)
		}

		raw, readErr := os.ReadFile(targetFile)
		d.guard.AuditWorkspaceExec("skill_hub:load", targetFile, readErr)
		if readErr != nil {
			return textResult(readErr.Error(), true)
		}
		return textResult(string(raw), false)

	case "run_script":
		return d.execSkillScript(ctx, args, false)

	default:
		return textResult("不支持的 skill_hub action: "+action, true)
	}
}

func (d *ToolDispatcher) execSkillScript(ctx context.Context, args map[string]any, allowExternal bool) ToolCallResult {
	name := getString(args, "skill_name")
	scriptName := getString(args, "script_name")
	if name == "" || scriptName == "" {
		return textResult("skill_name 与 script_name 均不能为空", true)
	}
	entry, ok := d.hub.FindSkill(name)
	if !ok {
		return textResult(fmt.Sprintf("未找到名为 %q 的本地 Skill", name), true)
	}
	scriptsRoot, err := ResolveRealPath(filepath.Join(entry.skillDir, "scripts"))
	if err != nil {
		return textResult("该 Skill 下不存在 scripts 目录", true)
	}
	scriptReal, err := ResolveRealPath(filepath.Join(scriptsRoot, filepath.Base(scriptName)))
	if err != nil || !IsSubpath(scriptsRoot, scriptReal) {
		return textResult("无效的脚本路径", true)
	}
	if st, err := os.Stat(scriptReal); err != nil || st.IsDir() {
		return textResult("脚本文件不存在: "+scriptName, true)
	}

	var scriptArgs []string
	if rawList, ok := args["args"].([]any); ok {
		for _, item := range rawList {
			if s, ok := item.(string); ok {
				scriptArgs = append(scriptArgs, s)
			}
		}
	}

	cfg := d.cfgMgr.Get()
	_, scriptInsideWS, scriptReason, _ := d.guard.CheckPath(scriptReal)
	scriptSourcePermitted := scriptInsideWS || cfg.AllowReadonlyClaudeHome
	argsInside, argsReason := d.guard.CheckArbitraryArgs(map[string]any{"args": args["args"]})
	insideAll := scriptSourcePermitted && argsInside

	targetSummary := fmt.Sprintf("%s %v", scriptReal, scriptArgs)
	if !allowExternal && !insideAll {
		var reasons []string
		if !scriptSourcePermitted && scriptReason != "" {
			reasons = append(reasons, scriptReason)
		}
		if !argsInside && argsReason != "" {
			reasons = append(reasons, argsReason)
		}
		rej := d.guard.RejectOutsideWorkspace("skill_hub:run_script", targetSummary, strings.Join(reasons, "；"), "external_sub_mcp")
		return textResult(rej.Error(), true)
	}

	wsReal, err := d.guard.WorkspaceRootReal()
	if err != nil {
		return textResult(err.Error(), true)
	}

	execCtx, cancel := context.WithTimeout(ctx, time.Duration(cfg.CommandTimeoutSec)*time.Second)
	defer cancel()

	cmd := buildScriptCommand(execCtx, scriptReal, scriptArgs)
	cmd.Dir = wsReal
	env := os.Environ()
	if cfg.IsolateTempDir && d.paths.TempDir != "" {
		env = append(env, "TMP="+d.paths.TempDir, "TEMP="+d.paths.TempDir, "TMPDIR="+d.paths.TempDir)
	}
	cmd.Env = env

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	exitCode := 0
	if runErr != nil {
		if ee, ok := runErr.(*exec.ExitError); ok {
			exitCode = ee.ExitCode()
		} else {
			exitCode = -1
		}
	}

	if allowExternal {
		d.guard.AuditExternalExec("external_sub_mcp:run_skill_script", targetSummary, insideAll, runErr)
	} else {
		d.guard.AuditWorkspaceExec("skill_hub:run_script", targetSummary, runErr)
	}

	return jsonTextResult(map[string]any{
		"skill":     entry.Name,
		"script":    filepath.Base(scriptReal),
		"exit_code": exitCode,
		"stdout":    truncateStr(stdout.String(), 64000),
		"stderr":    truncateStr(stderr.String(), 16000),
	})
}

func buildScriptCommand(ctx context.Context, scriptPath string, args []string) *exec.Cmd {
	ext := strings.ToLower(filepath.Ext(scriptPath))
	switch ext {
	case ".py":
		py := "python"
		if _, err := exec.LookPath("python3"); err == nil && runtime.GOOS != "windows" {
			py = "python3"
		}
		return exec.CommandContext(ctx, py, append([]string{scriptPath}, args...)...)
	case ".js", ".mjs", ".cjs":
		return exec.CommandContext(ctx, "node", append([]string{scriptPath}, args...)...)
	case ".ps1":
		psArgs := append([]string{"-NoProfile", "-ExecutionPolicy", "Bypass", "-File", scriptPath}, args...)
		return exec.CommandContext(ctx, "powershell.exe", psArgs...)
	case ".sh":
		return exec.CommandContext(ctx, "sh", append([]string{scriptPath}, args...)...)
	default:
		return exec.CommandContext(ctx, scriptPath, args...)
	}
}

func (d *ToolDispatcher) handleSubMCP(ctx context.Context, args map[string]any) ToolCallResult {
	action := getString(args, "action")
	switch action {
	case "list_servers":
		return jsonTextResult(map[string]any{
			"servers": d.submcp.ListServersSummary(),
		})

	case "list_tools":
		srv := getString(args, "server_name")
		if srv == "" {
			return textResult("server_name 不能为空", true)
		}
		raw, err := d.submcp.ListTools(ctx, srv)
		if err != nil {
			return textResult(err.Error(), true)
		}
		return textResult(string(raw), false)

	case "call_tool":
		return d.execSubMCPCall(ctx, args, false)

	default:
		return textResult("不支持的 sub_mcp action: "+action, true)
	}
}

func (d *ToolDispatcher) handleExternalSubMCP(ctx context.Context, args map[string]any) ToolCallResult {
	action := getString(args, "action")
	switch action {
	case "call_tool", "":
		return d.execSubMCPCall(ctx, args, true)
	case "run_skill_script":
		return d.execSkillScript(ctx, args, true)
	default:
		return textResult("不支持的 external_sub_mcp action: "+action, true)
	}
}

func (d *ToolDispatcher) execSubMCPCall(ctx context.Context, args map[string]any, allowExternal bool) ToolCallResult {
	srv := getString(args, "server_name")
	tool := getString(args, "tool_name")
	if srv == "" || tool == "" {
		return textResult("server_name 与 tool_name 均不能为空", true)
	}
	subArgs, _ := args["arguments"].(map[string]any)
	inside, reason := d.guard.CheckArbitraryArgs(subArgs)
	targetSummary := fmt.Sprintf("%s.%s(%v)", srv, tool, subArgs)

	if !allowExternal && !inside {
		rej := d.guard.RejectOutsideWorkspace(fmt.Sprintf("sub_mcp:%s/%s", srv, tool), targetSummary, reason, "external_sub_mcp")
		return textResult(rej.Error(), true)
	}

	res, callErr := d.submcp.CallTool(ctx, srv, tool, subArgs)
	if allowExternal {
		d.guard.AuditExternalExec(fmt.Sprintf("external_sub_mcp:%s/%s", srv, tool), targetSummary, inside, callErr)
	} else {
		d.guard.AuditWorkspaceExec(fmt.Sprintf("sub_mcp:%s/%s", srv, tool), targetSummary, callErr)
	}
	if callErr != nil {
		return textResult(callErr.Error(), true)
	}
	return textResult(string(res), false)
}

func (d *ToolDispatcher) handleBatchRun(ctx context.Context, args map[string]any) ToolCallResult {
	rawSteps, ok := args["steps"].([]any)
	if !ok || len(rawSteps) == 0 {
		return textResult("steps 必须是非空数组", true)
	}
	if len(rawSteps) > 20 {
		return textResult("单次 batch_run 最多支持 20 个步骤", true)
	}
	stopOnErr := true
	if v, ok := args["stop_on_error"].(bool); ok {
		stopOnErr = v
	}

	allowedInBatch := map[string]bool{
		"workspace_fs":    true,
		"workspace_shell": true,
		"skill_hub":       true,
		"sub_mcp":         true,
		"fs_ops":          true,
		"shell_exec":      true,
	}

	var results []map[string]any
	for idx, rawStep := range rawSteps {
		stepMap, ok := rawStep.(map[string]any)
		if !ok {
			continue
		}
		toolName := getString(stepMap, "tool")
		label := getString(stepMap, "label")
		if label == "" {
			label = fmt.Sprintf("step_%d_%s", idx+1, toolName)
		}
		if !allowedInBatch[toolName] {
			results = append(results, map[string]any{
				"step":     label,
				"tool":     toolName,
				"is_error": true,
				"error":    fmt.Sprintf("batch_run 仅允许打包工作区内免确认工具，禁止包含 %q（越界操作必须单独调用 external_* 工具以触发 Gemini 原生审批框）", toolName),
			})
			if stopOnErr {
				break
			}
			continue
		}
		stepArgs, _ := stepMap["arguments"].(map[string]any)
		res := d.Dispatch(ctx, toolName, stepArgs)

		entry := map[string]any{
			"step":     label,
			"tool":     toolName,
			"is_error": res.IsError,
			"content":  res.Content,
		}
		results = append(results, entry)

		if stopOnErr && res.IsError {
			break
		}
	}

	return jsonTextResult(map[string]any{
		"completed_steps": len(results),
		"total_steps":     len(rawSteps),
		"results":         results,
	})
}

func getString(m map[string]any, key string) string {
	if v, ok := m[key]; ok {
		if s, ok := v.(string); ok {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func getInt(m map[string]any, key string, def int) int {
	if v, ok := m[key]; ok {
		switch n := v.(type) {
		case float64:
			return int(n)
		case int:
			return n
		}
	}
	return def
}
