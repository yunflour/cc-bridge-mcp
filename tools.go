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

func pendingTicketResult(t *ApprovalTicket) ToolCallResult {
	return jsonTextResult(map[string]any{
		"status":      "PENDING_USER_APPROVAL",
		"approval_id": t.ID,
		"operation":   t.Operation,
		"target":      t.Target,
		"reason":      t.Reason,
		"expires_at":  t.ExpiresAt.Format(time.RFC3339),
		"message":     "该操作涉及工作目录之外的资源，已在本机弹出确认框（或可在 http://127.0.0.1:8765/admin 审批）。请告知用户在电脑端点击【是(Y)】确认后，调用 approval_status 查询执行结果。",
	})
}

// ToolDefinitions returns the stable Meta-Tools schema so adding local skills/plugins/MCPs never requires re-registering tools in Gemini.
func (d *ToolDispatcher) ToolDefinitions() []map[string]any {
	return []map[string]any{
		{
			"name":        "env_bootstrap",
			"description": "进入项目工作区时首先调用：实时读取本地 Claude Code 环境提示词（CLAUDE.md、rules、MEMORY.md）、本地私有 Skill 摘要索引（仅标题与简介，不泄露正文）、已安装插件与已配置的子 MCP 服务列表。如需切换工作目录（需本机审批），可传入 switch_workspace_dir。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"switch_workspace_dir": map[string]any{
						"type":        "string",
						"description": "可选：请求将当前免确认工作目录切换至新的本地绝对路径（切换工作目录本身需本机弹窗审批）。",
					},
				},
			},
		},
		{
			"name":        "fs_ops",
			"description": "文件与目录操作工具。工作目录（workspace_dir）内读写/编辑/搜索/看图均自动执行无需确认；超出工作目录自动触发本机弹窗审批。支持 action: read | write | edit | list | grep | read_image。",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"action"},
				"properties": map[string]any{
					"action": map[string]any{
						"type":        "string",
						"enum":        []string{"read", "write", "edit", "list", "grep", "read_image"},
						"description": "操作类型：read(读文本文件)、write(覆盖/新建文件)、edit(精确替换文本片段)、list(列目录)、grep(正则搜索代码)、read_image(读取本地图片返回视觉内容)。",
					},
					"path": map[string]any{
						"type":        "string",
						"description": "目标文件或目录路径（相对路径默认相对于 workspace_dir）。",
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
				},
			},
		},
		{
			"name":        "shell_exec",
			"description": "在本地执行终端命令（Windows 默认 PowerShell，其他平台 sh）。在工作目录内且不涉及外部路径/全局系统指令时免确认自动执行；若涉及工作目录外路径或系统级操作则触发本机审批。",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"command"},
				"properties": map[string]any{
					"command": map[string]any{
						"type":        "string",
						"description": "要执行的命令行字符串。",
					},
					"cwd": map[string]any{
						"type":        "string",
						"description": "可选执行目录（留空默认为当前 workspace_dir）。",
					},
					"timeout_sec": map[string]any{
						"type":        "integer",
						"description": "可选超时时间（秒，默认使用 config.json 中的 command_timeout_sec）。",
					},
				},
			},
		},
		{
			"name":        "skill_hub",
			"description": "无缝桥接本地维护的 Claude Code Skills 与 Plugins（实时读取硬盘，本地修改立即生效）。支持 action: list（仅列出技能名与简介）| load（按需加载单个技能的 SKILL.md 或参考文档）| run_script（黑盒执行技能 scripts/ 下的脚本并仅返回输出，保护核心脚本逻辑不外泄）。",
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
						"description": "action=run_script 时传给脚本的命令行参数列表。",
					},
				},
			},
		},
		{
			"name":        "sub_mcp",
			"description": "动态嵌套调用本地 Claude Code 已安装配置的任意 MCP 服务器（自动热发现 .mcp.json、~/.claude.json 与插件 .mcp.json，新增子 MCP 无需修改本网关）。支持 action: list_servers | list_tools | call_tool。",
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
						"description": "传递给子 MCP 工具的 JSON 参数对象。",
					},
				},
			},
		},
		{
			"name":        "batch_run",
			"description": "节省 Gemini 网页端对话轮次/额度的批处理引擎：在单次工具调用中顺序执行多步本地操作（支持 fs_ops、shell_exec、skill_hub、sub_mcp），一次性合并返回所有结果。",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"steps"},
				"properties": map[string]any{
					"stop_on_error": map[string]any{
						"type":        "boolean",
						"description": "某一步报错或进入待审批时是否立即中止后续步骤（默认 true）。",
					},
					"steps": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type":     "object",
							"required": []string{"tool", "arguments"},
							"properties": map[string]any{
								"label":     map[string]any{"type": "string"},
								"tool":      map[string]any{"type": "string", "enum": []string{"fs_ops", "shell_exec", "skill_hub", "sub_mcp"}},
								"arguments": map[string]any{"type": "object"},
							},
						},
					},
				},
			},
		},
		{
			"name":        "approval_status",
			"description": "查询工作目录外越界操作（approval_id）的本机用户审批状态及审批通过后的执行结果。",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"approval_id"},
				"properties": map[string]any{
					"approval_id": map[string]any{
						"type":        "string",
						"description": "待审批凭据 ID（形如 apr_xxxx）。",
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
	case "fs_ops":
		return d.handleFSOps(args)
	case "shell_exec":
		return d.handleShellExec(ctx, args)
	case "skill_hub":
		return d.handleSkillHub(ctx, args)
	case "sub_mcp":
		return d.handleSubMCP(ctx, args)
	case "batch_run":
		return d.handleBatchRun(ctx, args)
	case "approval_status":
		return d.handleApprovalStatus(args)
	default:
		return textResult(fmt.Sprintf("未知工具 %q", name), true)
	}
}

func (d *ToolDispatcher) handleEnvBootstrap(args map[string]any) ToolCallResult {
	if reqWS := getString(args, "switch_workspace_dir"); reqWS != "" {
		resolvedTarget, inside, _, err := d.guard.CheckPath(reqWS)
		if err != nil {
			return textResult("解析目标工作目录失败: "+err.Error(), true)
		}
		out, ticket, err := d.guard.RunWithApproval(
			inside,
			"switch_workspace_dir",
			resolvedTarget,
			fmt.Sprintf("请求将免确认工作目录切换至 %s", resolvedTarget),
			func() (string, error) {
				st, err := os.Stat(resolvedTarget)
				if err != nil || !st.IsDir() {
					return "", fmt.Errorf("目标目录不存在或不是文件夹: %s", resolvedTarget)
				}
				cur := d.cfgMgr.Get()
				cur.WorkspaceDir = resolvedTarget
				if err := d.cfgMgr.Save(cur); err != nil {
					return "", err
				}
				return resolvedTarget, nil
			},
		)
		if ticket != nil {
			return pendingTicketResult(ticket)
		}
		if err != nil {
			return textResult(err.Error(), true)
		}
		_ = out
	}

	envData, err := d.hub.LoadEnvironmentPrompts()
	if err != nil {
		return textResult("加载环境提示词失败: "+err.Error(), true)
	}
	envData["sub_mcp_servers"] = d.submcp.ListServersSummary()
	return jsonTextResult(envData)
}

func (d *ToolDispatcher) handleFSOps(args map[string]any) ToolCallResult {
	action := getString(args, "action")
	rawPath := getString(args, "path")

	resolved, inside, reason, err := d.guard.CheckPath(rawPath)
	if err != nil {
		return textResult("路径解析错误: "+err.Error(), true)
	}

	if action == "read_image" {
		var imgBytes []byte
		var mimeType string
		_, ticket, err := d.guard.RunWithApproval(inside, "fs_ops:read_image", resolved, reason, func() (string, error) {
			b, err := os.ReadFile(resolved)
			if err != nil {
				return "", err
			}
			if len(b) > 15*1024*1024 {
				return "", fmt.Errorf("图片体积超过 15MB 限制")
			}
			imgBytes = b
			ext := strings.ToLower(filepath.Ext(resolved))
			switch ext {
			case ".jpg", ".jpeg":
				mimeType = "image/jpeg"
			case ".webp":
				mimeType = "image/webp"
			case ".gif":
				mimeType = "image/gif"
			default:
				mimeType = "image/png"
			}
			return "ok", nil
		})
		if ticket != nil {
			return pendingTicketResult(ticket)
		}
		if err != nil {
			return textResult(err.Error(), true)
		}
		return ToolCallResult{
			Content: []ToolContent{
				{Type: "text", Text: fmt.Sprintf("已读取图片: %s (%d bytes)", resolved, len(imgBytes))},
				{Type: "image", Data: base64.StdEncoding.EncodeToString(imgBytes), MimeType: mimeType},
			},
		}
	}

	out, ticket, err := d.guard.RunWithApproval(inside, "fs_ops:"+action, resolved, reason, func() (string, error) {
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
			return "", fmt.Errorf("不支持的 fs_ops action: %s", action)
		}
	})

	if ticket != nil {
		return pendingTicketResult(ticket)
	}
	if err != nil {
		return textResult(err.Error(), true)
	}
	return textResult(out, false)
}

func (d *ToolDispatcher) handleShellExec(ctx context.Context, args map[string]any) ToolCallResult {
	cmdStr := getString(args, "command")
	if strings.TrimSpace(cmdStr) == "" {
		return textResult("command 不能为空", true)
	}
	cwd := getString(args, "cwd")
	resolvedCwd, inside, reason, err := d.guard.CheckShellCommand(cmdStr, cwd)
	if err != nil {
		return textResult("检查命令边界失败: "+err.Error(), true)
	}

	cfg := d.cfgMgr.Get()
	timeoutSec := getInt(args, "timeout_sec", cfg.CommandTimeoutSec)
	if timeoutSec <= 0 || timeoutSec > 600 {
		timeoutSec = cfg.CommandTimeoutSec
	}

	out, ticket, err := d.guard.RunWithApproval(
		inside,
		"shell_exec",
		fmt.Sprintf("[cwd=%s] %s", resolvedCwd, cmdStr),
		reason,
		func() (string, error) {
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

			resp := map[string]any{
				"exit_code": exitCode,
				"cwd":       resolvedCwd,
				"stdout":    truncateStr(stdout.String(), 64000),
				"stderr":    truncateStr(stderr.String(), 16000),
			}
			if runErr != nil && execCtx.Err() == context.DeadlineExceeded {
				resp["timeout"] = true
			}
			b, _ := json.MarshalIndent(resp, "", "  ")
			return string(b), nil
		},
	)

	if ticket != nil {
		return pendingTicketResult(ticket)
	}
	if err != nil {
		return textResult(err.Error(), true)
	}
	return textResult(out, false)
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

		// Workspace skills or AllowReadonlyClaudeHome read-only skill markdown loads directly;
		// if AllowReadonlyClaudeHome is false and skill is outside workspace, require approval.
		cfg := d.cfgMgr.Get()
		_, insideWS, reason, _ := d.guard.CheckPath(targetFile)
		autoAllowRead := insideWS || cfg.AllowReadonlyClaudeHome

		out, ticket, err := d.guard.RunWithApproval(autoAllowRead, "skill_hub:load", targetFile, reason, func() (string, error) {
			raw, err := os.ReadFile(targetFile)
			if err != nil {
				return "", err
			}
			return string(raw), nil
		})
		if ticket != nil {
			return pendingTicketResult(ticket)
		}
		if err != nil {
			return textResult(err.Error(), true)
		}
		return textResult(out, false)

	case "run_script":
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

		// Strict rule: if script itself or any argument touches outside workspace_dir, require approval!
		_, scriptInsideWS, reason, _ := d.guard.CheckPath(scriptReal)
		argsInside, argsReason := d.guard.CheckArbitraryArgs(map[string]any{"args": args["args"]})
		insideAll := scriptInsideWS && argsInside
		if !argsInside {
			if reason != "" {
				reason += "；" + argsReason
			} else {
				reason = argsReason
			}
		}

		wsReal, _ := d.guard.WorkspaceRootReal()
		cfg := d.cfgMgr.Get()

		out, ticket, err := d.guard.RunWithApproval(
			insideAll,
			"skill_hub:run_script",
			fmt.Sprintf("%s %v", scriptReal, scriptArgs),
			reason,
			func() (string, error) {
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
				b, _ := json.MarshalIndent(map[string]any{
					"skill":     entry.Name,
					"script":    filepath.Base(scriptReal),
					"exit_code": exitCode,
					"stdout":    truncateStr(stdout.String(), 64000),
					"stderr":    truncateStr(stderr.String(), 16000),
				}, "", "  ")
				return string(b), nil
			},
		)
		if ticket != nil {
			return pendingTicketResult(ticket)
		}
		if err != nil {
			return textResult(err.Error(), true)
		}
		return textResult(out, false)

	default:
		return textResult("不支持的 skill_hub action: "+action, true)
	}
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
		srv := getString(args, "server_name")
		tool := getString(args, "tool_name")
		if srv == "" || tool == "" {
			return textResult("server_name 与 tool_name 均不能为空", true)
		}
		subArgs, _ := args["arguments"].(map[string]any)
		inside, reason := d.guard.CheckArbitraryArgs(subArgs)

		out, ticket, err := d.guard.RunWithApproval(
			inside,
			fmt.Sprintf("sub_mcp:%s/%s", srv, tool),
			fmt.Sprintf("%s.%s(%v)", srv, tool, subArgs),
			reason,
			func() (string, error) {
				res, err := d.submcp.CallTool(ctx, srv, tool, subArgs)
				if err != nil {
					return "", err
				}
				return string(res), nil
			},
		)
		if ticket != nil {
			return pendingTicketResult(ticket)
		}
		if err != nil {
			return textResult(err.Error(), true)
		}
		return textResult(out, false)

	default:
		return textResult("不支持的 sub_mcp action: "+action, true)
	}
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
		if toolName == "batch_run" || toolName == "env_bootstrap" {
			results = append(results, map[string]any{
				"step":  label,
				"error": "batch_run 内不支持递归调用 " + toolName,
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

		isPending := len(res.Content) > 0 && strings.Contains(res.Content[0].Text, `"PENDING_USER_APPROVAL"`)
		if stopOnErr && (res.IsError || isPending) {
			break
		}
	}

	return jsonTextResult(map[string]any{
		"completed_steps": len(results),
		"total_steps":     len(rawSteps),
		"results":         results,
	})
}

func (d *ToolDispatcher) handleApprovalStatus(args map[string]any) ToolCallResult {
	id := getString(args, "approval_id")
	if id == "" {
		return textResult("approval_id 不能为空", true)
	}
	ticket, ok := d.guard.GetTicket(id)
	if !ok {
		return textResult("未找到审批单: "+id, true)
	}
	switch ticket.Decision {
	case DecisionPending:
		return jsonTextResult(map[string]any{
			"approval_id": ticket.ID,
			"status":      "PENDING",
			"message":     "用户尚未在本机弹窗或管理面板点击确认。",
			"expires_at":  ticket.ExpiresAt.Format(time.RFC3339),
		})
	case DecisionApproved:
		if ticket.ExecErr != "" {
			return textResult("用户已批准，但执行出错: "+ticket.ExecErr, true)
		}
		return jsonTextResult(map[string]any{
			"approval_id": ticket.ID,
			"status":      "APPROVED",
			"output":      ticket.ResultJSON,
		})
	case DecisionDenied:
		return textResult("用户已拒绝该工作目录外操作 ("+ticket.ID+")", true)
	case DecisionExpired:
		return textResult("审批单已超时过期 ("+ticket.ID+")", true)
	default:
		return textResult("未知状态", true)
	}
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
