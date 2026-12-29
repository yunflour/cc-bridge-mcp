package tools

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/x500x/local-mcp-go/internal/core"
)

func strArg(args map[string]any, key string) string {
	v, _ := args[key].(string)
	return v
}

func boolArg(args map[string]any, key string, def bool) bool {
	if v, ok := args[key].(bool); ok {
		return v
	}
	return def
}

func intArg(args map[string]any, key string, def int) int {
	switch v := args[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case int64:
		return int(v)
	case string:
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func strSliceArg(args map[string]any, key string) []string {
	arr, ok := args[key].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if s, ok := item.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

func sha256Hex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func isProtectedRootPath(st core.ConfigState, p string) bool {
	clean := filepath.Clean(p)
	if filepath.Dir(clean) == clean {
		return true
	}
	cleanReal, err := core.ResolveExistingPath(clean)
	if err != nil {
		cleanReal = clean
	}
	checkRoot := func(root string) bool {
		if root == "" {
			return false
		}
		if core.IsPathInside(clean, root) || core.IsPathInside(cleanReal, root) {
			return true
		}
		if realRoot, err := core.ResolveExistingPath(root); err == nil {
			if core.IsPathInside(clean, realRoot) || core.IsPathInside(cleanReal, realRoot) {
				return true
			}
		}
		return false
	}
	if checkRoot(st.Cwd) {
		return true
	}
	for _, root := range st.AllowedRoots {
		if checkRoot(root) {
			return true
		}
	}
	return false
}

func validateTransferURL(rawURL string, selfPort int) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return fmt.Errorf("invalid URL")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("unsupported URL scheme %q (only http/https allowed)", u.Scheme)
	}
	host := strings.ToLower(u.Hostname())
	isLoopback := host == "localhost"
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		isLoopback = true
	}
	if isLoopback && selfPort > 0 {
		portStr := u.Port()
		if portStr == "" {
			if scheme == "https" {
				portStr = "443"
			} else {
				portStr = "80"
			}
		}
		if portStr == strconv.Itoa(selfPort) {
			return fmt.Errorf("cannot target LocalMCP's own server port (%d)", selfPort)
		}
	}
	return nil
}

func buildFilesystemTools(cfg *core.RuntimeConfig, auth *core.AuthService) []ToolDef {
	return []ToolDef{
		{
			Name:        "list_directory",
			Description: "List directory (depth 1-3).",
			ReadOnly:    true,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":          map[string]any{"type": "string"},
					"depth":         map[string]any{"type": "integer", "minimum": 1, "maximum": 3},
					"includeHidden": map[string]any{"type": "boolean"},
					"limit":         map[string]any{"type": "integer", "minimum": 1, "maximum": 2000},
					"offset":        map[string]any{"type": "integer", "minimum": 0},
				},
			},
			Handler: func(args map[string]any, _ core.AuthContext) core.ToolResult {
				root, err := cfg.ResolveAllowedPath(strArg(args, "path"), true, "read")
				if err != nil {
					return core.ErrorResult(err)
				}
				depth := intArg(args, "depth", 1)
				if depth < 1 {
					depth = 1
				}
				if depth > 3 {
					depth = 3
				}
				includeHidden := boolArg(args, "includeHidden", false)
				limit := intArg(args, "limit", cfg.State().MaxDirectoryEntries)
				if limit <= 0 || limit > 2000 {
					limit = 500
				}
				offset := intArg(args, "offset", 0)
				if offset < 0 {
					offset = 0
				}

				type dirEntry struct {
					Name string `json:"name"`
					Path string `json:"path"`
					Type string `json:"type"`
				}
				var all []dirEntry
				var walk func(dir string, curDepth int)
				walk = func(dir string, curDepth int) {
					entries, err := os.ReadDir(dir)
					if err != nil {
						return
					}
					sort.Slice(entries, func(i, j int) bool {
						return strings.ToLower(entries[i].Name()) < strings.ToLower(entries[j].Name())
					})
					for _, e := range entries {
						name := e.Name()
						if core.IsPrivateRuntimeSegment(name) {
							continue
						}
						if !includeHidden && strings.HasPrefix(name, ".") {
							continue
						}
						full := filepath.Join(dir, name)
						if cfg.IsSensitivePathGuarded(full) {
							continue
						}
						rel, _ := filepath.Rel(root, full)
						typ := "file"
						if e.IsDir() {
							typ = "directory"
						}
						all = append(all, dirEntry{Name: name, Path: rel, Type: typ})
						if e.IsDir() && curDepth < depth {
							walk(full, curDepth+1)
						}
					}
				}
				walk(root, 1)
				total := len(all)
				start := offset
				if start > total {
					start = total
				}
				end := start + limit
				if end > total {
					end = total
				}
				hasMore := end < total
				var nextOffset any
				if hasMore {
					nextOffset = end
				}
				return core.JSONResult(map[string]any{
					"root":       root,
					"offset":     start,
					"limit":      limit,
					"count":      end - start,
					"truncated":  hasMore,
					"hasMore":    hasMore,
					"nextOffset": nextOffset,
					"entries":    all[start:end],
				})
			},
		},
		{
			Name:        "read_file",
			Description: "Read file by 1-based startLine/endLine (or offset/limit) or raw byteOffset/maxBytes.",
			ReadOnly:    true,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"path"},
				"properties": map[string]any{
					"path":            map[string]any{"type": "string", "minLength": 1},
					"startLine":       map[string]any{"type": "integer", "minimum": 1},
					"endLine":         map[string]any{"type": "integer", "minimum": 1},
					"offset":          map[string]any{"type": "integer", "minimum": 0},
					"limit":           map[string]any{"type": "integer", "minimum": 1, "maximum": 2000},
					"maxLines":        map[string]any{"type": "integer", "minimum": 1, "maximum": 2000},
					"byteOffset":      map[string]any{"type": "integer", "minimum": 0},
					"maxBytes":        map[string]any{"type": "integer", "minimum": 1, "maximum": 1048576},
					"encoding":        map[string]any{"type": "string", "enum": []string{"utf8", "base64"}},
					"withLineNumbers": map[string]any{"type": "boolean"},
				},
			},
			Handler: func(args map[string]any, _ core.AuthContext) core.ToolResult {
				rawPath := strings.TrimSpace(strArg(args, "path"))
				if rawPath == "" {
					return core.ErrorResult(fmt.Errorf("path is required"))
				}
				p, err := cfg.ResolveAllowedPath(rawPath, true, "read")
				if err != nil {
					return core.ErrorResult(err)
				}
				enc := strArg(args, "encoding")
				if enc == "" {
					enc = "utf8"
				}
				byteOffset := intArg(args, "byteOffset", -1)
				maxBytes := intArg(args, "maxBytes", 0)
				if enc == "base64" || byteOffset >= 0 || maxBytes > 0 {
					if byteOffset < 0 {
						byteOffset = 0
					}
					if maxBytes <= 0 {
						maxBytes = cfg.State().MaxReadBytes
					}
					f, err := os.Open(p)
					if err != nil {
						return core.ErrorResult(err)
					}
					defer f.Close()
					st, err := f.Stat()
					if err != nil {
						return core.ErrorResult(err)
					}
					if st.IsDir() {
						return core.ErrorResult(fmt.Errorf("cannot read directory as file: %s", p))
					}
					if byteOffset > 0 {
						_, _ = f.Seek(int64(byteOffset), io.SeekStart)
					}
					buf := make([]byte, maxBytes)
					n, err := f.Read(buf)
					if err != nil && err != io.EOF {
						return core.ErrorResult(err)
					}
					chunk := buf[:n]
					content := string(chunk)
					if enc == "base64" {
						content = base64.StdEncoding.EncodeToString(chunk)
					}
					return core.JSONResult(map[string]any{
						"path":       p,
						"encoding":   enc,
						"byteOffset": byteOffset,
						"bytesRead":  n,
						"totalBytes": st.Size(),
						"eof":        int64(byteOffset+n) >= st.Size(),
						"content":    content,
					})
				}

				f, err := os.Open(p)
				if err != nil {
					return core.ErrorResult(err)
				}
				defer f.Close()
				st, err := f.Stat()
				if err != nil {
					return core.ErrorResult(err)
				}
				if st.IsDir() {
					return core.ErrorResult(fmt.Errorf("cannot read directory as file: %s", p))
				}
				startLine := intArg(args, "startLine", 0)
				endLine := intArg(args, "endLine", 0)
				if startLine == 0 {
					off := intArg(args, "offset", 0)
					startLine = off + 1
				}
				if startLine < 1 {
					startLine = 1
				}
				maxLines := intArg(args, "limit", intArg(args, "maxLines", 500))
				if endLine <= 0 {
					endLine = startLine + maxLines - 1
				}
				withNums := boolArg(args, "withLineNumbers", false)
				if st.Size() == 0 {
					if startLine > 1 {
						return core.TextResult("")
					}
					if withNums {
						return core.TextResult("1: ")
					}
					return core.TextResult("")
				}
				if endLine < startLine {
					return core.TextResult("")
				}

				br := bufio.NewReaderSize(f, 8*1024)
				outLines := make([]string, 0, min(endLine-startLine+1, 512))
				endedWithNewline := false
				for lineNo := 1; lineNo <= endLine; lineNo++ {
					part, rerr := br.ReadString('\n')
					if len(part) == 0 && rerr == io.EOF {
						if endedWithNewline {
							if lineNo >= startLine {
								if withNums {
									outLines = append(outLines, fmt.Sprintf("%d: ", lineNo))
								} else {
									outLines = append(outLines, "")
								}
							}
						}
						break
					}
					if strings.HasSuffix(part, "\n") {
						endedWithNewline = true
						part = strings.TrimSuffix(strings.TrimSuffix(part, "\n"), "\r")
					} else {
						endedWithNewline = false
					}
					if lineNo >= startLine {
						if withNums {
							outLines = append(outLines, fmt.Sprintf("%d: %s", lineNo, part))
						} else {
							outLines = append(outLines, part)
						}
					}
					if rerr != nil {
						break
					}
				}
				return core.TextResult(strings.Join(outLines, "\n"))
			},
		},
		{
			Name:        "write_file",
			Description: "Create, overwrite (default mode), or append UTF-8/base64 file.",
			Destructive: true,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"path", "content"},
				"properties": map[string]any{
					"path":        map[string]any{"type": "string", "minLength": 1},
					"content":     map[string]any{"type": "string"},
					"mode":        map[string]any{"type": "string", "enum": []string{"create", "overwrite", "append"}},
					"encoding":    map[string]any{"type": "string", "enum": []string{"utf8", "base64"}},
					"control_pin": map[string]any{"type": "string"},
				},
			},
			Handler: func(args map[string]any, authCtx core.AuthContext) core.ToolResult {
				if !cfg.State().AllowWrites {
					return core.ErrorResult(fmt.Errorf("writes are disabled (ALLOW_WRITES=0)"))
				}
				if err := auth.VerifyControlPin(authCtx, strArg(args, "control_pin")); err != nil {
					return core.ErrorResult(err)
				}
				rawPath := strings.TrimSpace(strArg(args, "path"))
				if rawPath == "" {
					return core.ErrorResult(fmt.Errorf("path is required"))
				}
				p, err := cfg.ResolveAllowedPath(rawPath, false, "write")
				if err != nil {
					return core.ErrorResult(err)
				}
				mode := strArg(args, "mode")
				if mode == "" {
					mode = "overwrite"
				}
				enc := strArg(args, "encoding")
				if enc == "" {
					enc = "utf8"
				}
				var data []byte
				if enc == "base64" {
					data, err = base64.StdEncoding.DecodeString(strArg(args, "content"))
					if err != nil {
						return core.ErrorResult(err)
					}
				} else {
					data = []byte(strArg(args, "content"))
				}
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					return core.ErrorResult(err)
				}
				switch mode {
				case "create":
					if _, err := os.Stat(p); err == nil {
						return core.ErrorResult(fmt.Errorf("file already exists: %s", p))
					}
					err = os.WriteFile(p, data, 0o644)
				case "append":
					f, ferr := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
					if ferr != nil {
						return core.ErrorResult(ferr)
					}
					_, err = f.Write(data)
					_ = f.Close()
				default:
					err = os.WriteFile(p, data, 0o644)
				}
				if err != nil {
					return core.ErrorResult(err)
				}
				totalSize := len(data)
				hashHex := ""
				if mode == "append" {
					if af, ferr := os.Open(p); ferr == nil {
						h := sha256.New()
						if n, cerr := io.Copy(h, af); cerr == nil {
							totalSize = int(n)
							hashHex = hex.EncodeToString(h.Sum(nil))
						}
						_ = af.Close()
					}
				} else {
					hashHex = sha256Hex(data)
				}
				return core.JSONResult(map[string]any{
					"path":         p,
					"mode":         mode,
					"encoding":     enc,
					"bytesWritten": len(data),
					"totalSize":    totalSize,
					"sha256":       hashHex,
				})
			},
		},
		{
			Name:        "edit_file",
			Description: "Edit UTF-8 file via mutually-exclusive old_string/new_string, edits[], or 1-based startLine/endLine + content.",
			Destructive: true,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"path"},
				"properties": map[string]any{
					"path":                  map[string]any{"type": "string", "minLength": 1},
					"old_string":            map[string]any{"type": "string"},
					"new_string":            map[string]any{"type": "string"},
					"replace_all":           map[string]any{"type": "boolean"},
					"expected_replacements": map[string]any{"type": "integer", "minimum": 1},
					"edits":                 map[string]any{"type": "array"},
					"startLine":             map[string]any{"type": "integer", "minimum": 1},
					"endLine":               map[string]any{"type": "integer", "minimum": 0},
					"content":               map[string]any{"type": "string"},
					"dryRun":                map[string]any{"type": "boolean"},
					"control_pin":           map[string]any{"type": "string"},
				},
			},
			Handler: func(args map[string]any, authCtx core.AuthContext) core.ToolResult {
				if !cfg.State().AllowWrites {
					return core.ErrorResult(fmt.Errorf("writes are disabled (ALLOW_WRITES=0)"))
				}
				if err := auth.VerifyControlPin(authCtx, strArg(args, "control_pin")); err != nil {
					return core.ErrorResult(err)
				}
				rawPath := strings.TrimSpace(strArg(args, "path"))
				if rawPath == "" {
					return core.ErrorResult(fmt.Errorf("path is required"))
				}
				p, err := cfg.ResolveAllowedPath(rawPath, true, "write")
				if err != nil {
					return core.ErrorResult(err)
				}
				raw, err := os.ReadFile(p)
				if err != nil {
					return core.ErrorResult(err)
				}
				text := string(raw)
				totalReplacements := 0

				if editsRaw, ok := args["edits"].([]any); ok && len(editsRaw) > 0 {
					for i, item := range editsRaw {
						m, ok := item.(map[string]any)
						if !ok {
							return core.ErrorResult(fmt.Errorf("edits[%d] must be an object", i))
						}
						oldStr := strArg(m, "old_string")
						newStr := strArg(m, "new_string")
						if oldStr == "" {
							return core.ErrorResult(fmt.Errorf("edits[%d].old_string is empty", i))
						}
						count := strings.Count(text, oldStr)
						if count == 0 {
							return core.ErrorResult(fmt.Errorf("edits[%d].old_string not found", i))
						}
						exp := intArg(m, "expected_replacements", 0)
						repAll := boolArg(m, "replace_all", false)
						if exp > 0 && count != exp {
							return core.ErrorResult(fmt.Errorf("edits[%d] expected %d matches, found %d", i, exp, count))
						}
						if !repAll && count > 1 && exp == 0 {
							return core.ErrorResult(fmt.Errorf("edits[%d] matched %d times; set replace_all=true or narrow old_string", i, count))
						}
						if repAll {
							text = strings.ReplaceAll(text, oldStr, newStr)
							totalReplacements += count
						} else {
							text = strings.Replace(text, oldStr, newStr, 1)
							totalReplacements++
						}
					}
				} else if oldStr := strArg(args, "old_string"); oldStr != "" {
					newStr := strArg(args, "new_string")
					count := strings.Count(text, oldStr)
					if count == 0 {
						return core.ErrorResult(fmt.Errorf("old_string not found in %s", p))
					}
					exp := intArg(args, "expected_replacements", 0)
					repAll := boolArg(args, "replace_all", false)
					if exp > 0 && count != exp {
						return core.ErrorResult(fmt.Errorf("expected %d replacements, found %d", exp, count))
					}
					if !repAll && count > 1 && exp == 0 {
						return core.ErrorResult(fmt.Errorf("old_string matched %d times; set replace_all=true or narrow old_string", count))
					}
					if repAll {
						text = strings.ReplaceAll(text, oldStr, newStr)
						totalReplacements = count
					} else {
						text = strings.Replace(text, oldStr, newStr, 1)
						totalReplacements = 1
					}
				} else if startLine := intArg(args, "startLine", 0); startLine > 0 {
					eol := "\n"
					if strings.Contains(text, "\r\n") {
						eol = "\r\n"
					}
					norm := strings.ReplaceAll(text, "\r\n", "\n")
					hasTrailingNL := strings.HasSuffix(norm, "\n")
					var lines []string
					if norm != "" {
						body := norm
						if hasTrailingNL {
							body = strings.TrimSuffix(norm, "\n")
						}
						lines = strings.Split(body, "\n")
					}
					endLine := intArg(args, "endLine", startLine)
					if startLine > len(lines)+1 {
						return core.ErrorResult(fmt.Errorf("startLine %d out of range (%d lines)", startLine, len(lines)))
					}
					if endLine > len(lines) {
						endLine = len(lines)
					}
					replacement := strings.Split(strings.ReplaceAll(strArg(args, "content"), "\r\n", "\n"), "\n")
					var next []string
					next = append(next, lines[:startLine-1]...)
					next = append(next, replacement...)
					if endLine >= startLine && endLine < len(lines) {
						next = append(next, lines[endLine:]...)
					} else if endLine < startLine && startLine-1 < len(lines) {
						next = append(next, lines[startLine-1:]...)
					}
					text = strings.Join(next, eol)
					if hasTrailingNL {
						text += eol
					}
					totalReplacements = 1
				} else {
					return core.ErrorResult(fmt.Errorf("provide old_string/new_string, edits[], or startLine/endLine + content"))
				}

				dryRun := boolArg(args, "dryRun", false)
				if !dryRun {
					if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
						return core.ErrorResult(err)
					}
				}
				return core.JSONResult(map[string]any{
					"ok":           true,
					"path":         p,
					"dryRun":       dryRun,
					"replacements": totalReplacements,
					"totalBytes":   len(text),
				})
			},
		},
		{
			Name:        "apply_patch",
			Description: "Apply '*** Begin Patch' or unified diff.",
			Destructive: true,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"patch"},
				"properties": map[string]any{
					"patch":       map[string]any{"type": "string", "minLength": 1},
					"cwd":         map[string]any{"type": "string"},
					"dryRun":      map[string]any{"type": "boolean"},
					"control_pin": map[string]any{"type": "string"},
				},
			},
			Handler: func(args map[string]any, authCtx core.AuthContext) core.ToolResult {
				if !cfg.State().AllowWrites {
					return core.ErrorResult(fmt.Errorf("writes are disabled (ALLOW_WRITES=0)"))
				}
				if err := auth.VerifyControlPin(authCtx, strArg(args, "control_pin")); err != nil {
					return core.ErrorResult(err)
				}
				cwd, err := cfg.ResolveAllowedPath(strArg(args, "cwd"), true, "write")
				if err != nil {
					return core.ErrorResult(err)
				}
				res, err := applyPatchText(cfg, cwd, strArg(args, "patch"), boolArg(args, "dryRun", false))
				if err != nil {
					return core.ErrorResult(err)
				}
				return core.JSONResult(res)
			},
		},
		{
			Name:        "transfer_file",
			Description: "Direct file transfer over MCP (stat, native MCP read as image/audio/resource blob, base64 byte-chunk read_chunk/write_chunk, copy, move, delete, or direct HTTP URL download_url/upload_url) without generating download links.",
			Destructive: true,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"action", "path"},
				"properties": map[string]any{
					"action":              map[string]any{"type": "string", "enum": []string{"stat", "read", "read_chunk", "write_chunk", "copy", "move", "delete", "download_url", "upload_url"}},
					"path":                map[string]any{"type": "string", "minLength": 1},
					"destination":         map[string]any{"type": "string"},
					"offset":              map[string]any{"type": "integer", "minimum": 0},
					"length":              map[string]any{"type": "integer", "minimum": 1, "maximum": 1048576},
					"dataBase64":          map[string]any{"type": "string"},
					"truncate":            map[string]any{"type": "boolean"},
					"overwrite":           map[string]any{"type": "boolean"},
					"recursive":           map[string]any{"type": "boolean"},
					"url":                 map[string]any{"type": "string"},
					"method":              map[string]any{"type": "string", "enum": []string{"PUT", "POST"}},
					"contentType":         map[string]any{"type": "string"},
					"expectedChunkSha256": map[string]any{"type": "string"},
					"expectedFileSha256":  map[string]any{"type": "string"},
					"timeoutMs":           map[string]any{"type": "integer", "minimum": 1000, "maximum": 120000},
					"control_pin":         map[string]any{"type": "string"},
				},
			},
			Handler: func(args map[string]any, authCtx core.AuthContext) core.ToolResult {
				return handleTransferFile(cfg, auth, args, authCtx)
			},
		},
		{
			Name:        "search_files",
			Description: "Indexed search (skips worktrees/build/caches by default; filterDirs:false disables).",
			ReadOnly:    true,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":           map[string]any{"type": "string"},
					"query":          map[string]any{"type": "string", "description": "Filename/path search keywords (space=AND, |=OR)."},
					"content":        map[string]any{"type": "string", "description": "Explicit file body text search (defaults to common text/code extensions with 10s budget; pass extensions:['*'] to scan all)."},
					"pattern":        map[string]any{"type": "string", "description": "Filename/path pattern (supports space-separated AND words, | OR branches, or regex when isRegex:true)."},
					"keywords":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional list of required filename/path keywords (AND)."},
					"isRegex":        map[string]any{"type": "boolean"},
					"caseSensitive":  map[string]any{"type": "boolean"},
					"fileType":       map[string]any{"type": "string", "enum": []string{"file", "dir", "any"}},
					"extensions":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"includeHidden":  map[string]any{"type": "boolean"},
					"filterDirs":     map[string]any{"type": "boolean"},
					"excludeDirs":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"maxDepth":       map[string]any{"type": "integer", "minimum": 1},
					"maxResults":     map[string]any{"type": "integer", "minimum": 1, "maximum": 500},
					"offset":         map[string]any{"type": "integer", "minimum": 0},
					"sortBy":         map[string]any{"type": "string", "enum": []string{"relevance", "mtime", "ctime", "size", "name"}},
					"sortOrder":      map[string]any{"type": "string", "enum": []string{"asc", "desc"}},
					"modifiedAfter":  map[string]any{"type": "string"},
					"modifiedBefore": map[string]any{"type": "string"},
				},
			},
			Handler: func(args map[string]any, _ core.AuthContext) core.ToolResult {
				rawPath := strings.TrimSpace(strArg(args, "path"))
				rawContent := strings.TrimSpace(strArg(args, "content"))
				rawQuery := strings.TrimSpace(strArg(args, "query"))
				if rawContent != "" && rawQuery != "" && rawContent != rawQuery {
					return core.ErrorResult(fmt.Errorf("content and query cannot specify different values; use pattern/keywords for filename search and content for file body search"))
				}

				s := cfg.State()
				var root string
				var extraRoots []string
				if rawPath != "" {
					var err error
					root, err = cfg.ResolveAllowedPath(rawPath, true, "read")
					if err != nil {
						return core.ErrorResult(err)
					}
				} else {
					defRoot := s.Cwd
					if len(s.AllowedRoots) > 0 {
						defRoot = s.AllowedRoots[0]
					}
					if cfg.IsSensitivePathGuarded(defRoot) {
						if home, err := os.UserHomeDir(); err == nil && home != "" && !cfg.IsSensitivePathGuarded(home) {
							extraRoots = append(extraRoots, home)
						}
						for _, r := range s.AllowedRoots {
							if !cfg.IsSensitivePathGuarded(r) {
								extraRoots = append(extraRoots, r)
							}
						}
						if len(extraRoots) > 0 {
							root = extraRoots[0]
							extraRoots = extraRoots[1:]
						} else {
							return core.ErrorResult(fmt.Errorf("default search root is protected by SENSITIVE_PATH_GUARD; pass an explicit path"))
						}
					} else {
						var err error
						root, err = cfg.ResolveAllowedPath("", true, "read")
						if err != nil {
							return core.ErrorResult(err)
						}
						if len(s.AllowedRoots) > 1 {
							for _, r := range s.AllowedRoots[1:] {
								if !cfg.IsSensitivePathGuarded(r) {
									extraRoots = append(extraRoots, r)
								}
							}
						}
					}
				}

				_, explicitHidden := args["includeHidden"]
				opts := core.SearchOptions{
					RootDir:               root,
					ExtraRoots:            extraRoots,
					Query:                 rawQuery,
					Content:               rawContent,
					Pattern:               strArg(args, "pattern"),
					Keywords:              strSliceArg(args, "keywords"),
					IsRegex:               boolArg(args, "isRegex", false),
					CaseSensitive:         boolArg(args, "caseSensitive", false),
					FileType:              strArg(args, "fileType"),
					Extensions:            strSliceArg(args, "extensions"),
					IncludeHidden:         boolArg(args, "includeHidden", false),
					ExplicitIncludeHidden: explicitHidden,
					SensitiveGuard:        s.EffectiveSensitivePathGuard(),
					FilterDirs:            boolArg(args, "filterDirs", true),
					ExcludeDirs:           strSliceArg(args, "excludeDirs"),
					MaxDepth:              intArg(args, "maxDepth", 0),
					MaxResults:            intArg(args, "maxResults", 100),
					Offset:                intArg(args, "offset", 0),
					SortBy:                strArg(args, "sortBy"),
					SortOrder:             strArg(args, "sortOrder"),
				}
				if v := strArg(args, "modifiedAfter"); v != "" {
					if t, err := time.Parse(time.RFC3339, v); err == nil {
						opts.ModifiedAfter = t
					}
				}
				if v := strArg(args, "modifiedBefore"); v != "" {
					if t, err := time.Parse(time.RFC3339, v); err == nil {
						opts.ModifiedBefore = t
					}
				}
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				res := core.SearchFiles(ctx, opts)
				if rawPath != "" && rawContent != "" && len(res.Entries) < opts.MaxResults {
					sideOpts := opts
					sideOpts.Content = ""
					sideOpts.Pattern = rawContent
					sideOpts.MaxResults = 10
					sideOpts.Offset = 0
					if side := core.SearchFiles(ctx, sideOpts); len(side.Entries) > 0 {
						res.FileMatches = side.Entries
					}
				}
				return core.JSONResult(res)
			},
		},
	}
}

func handleTransferFile(cfg *core.RuntimeConfig, auth *core.AuthService, args map[string]any, authCtx core.AuthContext) core.ToolResult {
	action := strArg(args, "action")
	isRead := action == "stat" || action == "read" || action == "read_chunk" || action == "upload_url"
	if !isRead {
		if !cfg.State().AllowWrites {
			return core.ErrorResult(fmt.Errorf("writes are disabled (ALLOW_WRITES=0)"))
		}
		if err := auth.VerifyControlPin(authCtx, strArg(args, "control_pin")); err != nil {
			return core.ErrorResult(err)
		}
	} else if action == "upload_url" {
		if err := auth.VerifyControlPin(authCtx, strArg(args, "control_pin")); err != nil {
			return core.ErrorResult(err)
		}
	}
	mustExist := action != "write_chunk" && action != "download_url"
	mode := "write"
	if isRead {
		mode = "read"
	}
	rawPath := strings.TrimSpace(strArg(args, "path"))
	if rawPath == "" {
		return core.ErrorResult(fmt.Errorf("path is required"))
	}
	p, err := cfg.ResolveAllowedPath(rawPath, mustExist, mode)
	if err != nil {
		return core.ErrorResult(err)
	}

	switch action {
	case "stat":
		st, err := os.Stat(p)
		if err != nil {
			return core.ErrorResult(err)
		}
		res := map[string]any{
			"path":  p,
			"isDir": st.IsDir(),
			"size":  st.Size(),
			"mtime": st.ModTime().UTC().Format(time.RFC3339),
		}
		if !st.IsDir() && st.Size() <= 32*1024*1024 {
			if b, err := os.ReadFile(p); err == nil {
				res["sha256"] = sha256Hex(b)
			}
		}
		return core.JSONResult(res)

	case "read":
		const maxInlineFileBytes = 10 * 1024 * 1024
		st, err := os.Stat(p)
		if err != nil {
			return core.ErrorResult(err)
		}
		if st.IsDir() {
			return core.ErrorResult(fmt.Errorf("cannot read directory as file: %s", p))
		}
		if st.Size() > maxInlineFileBytes {
			return core.ErrorResult(fmt.Errorf("file size (%d bytes) exceeds inline MCP limit (%d bytes); use read_chunk instead", st.Size(), maxInlineFileBytes))
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return core.ErrorResult(err)
		}
		mimeType := strings.TrimSpace(strings.Split(mime.TypeByExtension(strings.ToLower(filepath.Ext(p))), ";")[0])
		if mimeType == "" || mimeType == "application/octet-stream" {
			if detected := strings.TrimSpace(strings.Split(http.DetectContentType(data), ";")[0]); detected != "" {
				mimeType = detected
			}
		}
		if mimeType == "" {
			mimeType = "application/octet-stream"
		}
		slashed := filepath.ToSlash(p)
		parts := strings.Split(slashed, "/")
		for i, seg := range parts {
			if i == 0 && len(seg) == 2 && seg[1] == ':' {
				continue
			}
			parts[i] = url.PathEscape(seg)
		}
		fileURI := "file:///" + strings.TrimPrefix(strings.Join(parts, "/"), "/")
		return core.FileResult(fileURI, mimeType, base64.StdEncoding.EncodeToString(data), map[string]any{
			"path":     p,
			"fileName": filepath.Base(p),
			"mimeType": mimeType,
			"size":     len(data),
			"sha256":   sha256Hex(data),
			"uri":      fileURI,
		})

	case "read_chunk":
		f, err := os.Open(p)
		if err != nil {
			return core.ErrorResult(err)
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			return core.ErrorResult(err)
		}
		if st.IsDir() {
			return core.ErrorResult(fmt.Errorf("cannot read directory as file: %s", p))
		}
		off := int64(intArg(args, "offset", 0))
		if off < 0 {
			off = 0
		}
		length := intArg(args, "length", 262144)
		if length > 1048576 {
			length = 1048576
		}
		_, _ = f.Seek(off, io.SeekStart)
		buf := make([]byte, length)
		n, err := f.Read(buf)
		if err != nil && err != io.EOF {
			return core.ErrorResult(err)
		}
		chunk := buf[:n]
		return core.JSONResult(map[string]any{
			"path":       p,
			"offset":     off,
			"bytesRead":  n,
			"totalSize":  st.Size(),
			"eof":        off+int64(n) >= st.Size(),
			"sha256":     sha256Hex(chunk),
			"dataBase64": base64.StdEncoding.EncodeToString(chunk),
		})

	case "write_chunk":
		data, err := base64.StdEncoding.DecodeString(strArg(args, "dataBase64"))
		if err != nil {
			return core.ErrorResult(err)
		}
		if exp := strArg(args, "expectedChunkSha256"); exp != "" && !strings.EqualFold(exp, sha256Hex(data)) {
			return core.ErrorResult(fmt.Errorf("chunk sha256 mismatch"))
		}
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		flags := os.O_CREATE | os.O_WRONLY
		if boolArg(args, "truncate", false) {
			flags |= os.O_TRUNC
		}
		f, err := os.OpenFile(p, flags, 0o644)
		if err != nil {
			return core.ErrorResult(err)
		}
		off := int64(intArg(args, "offset", 0))
		n, werr := f.WriteAt(data, off)
		_ = f.Close()
		if werr != nil {
			return core.ErrorResult(werr)
		}
		if expFile := strArg(args, "expectedFileSha256"); expFile != "" {
			fullBytes, rerr := os.ReadFile(p)
			if rerr != nil {
				return core.ErrorResult(rerr)
			}
			if !strings.EqualFold(expFile, sha256Hex(fullBytes)) {
				return core.ErrorResult(fmt.Errorf("file sha256 mismatch"))
			}
		}
		return core.JSONResult(map[string]any{"ok": true, "path": p, "offset": off, "bytesWritten": n})

	case "copy", "move":
		rawDst := strings.TrimSpace(strArg(args, "destination"))
		if rawDst == "" {
			return core.ErrorResult(fmt.Errorf("destination is required"))
		}
		if action == "move" && isProtectedRootPath(cfg.State(), p) {
			return core.ErrorResult(fmt.Errorf("refusing to move protected root directory: %s", p))
		}
		if action == "copy" {
			st, err := os.Stat(p)
			if err != nil {
				return core.ErrorResult(err)
			}
			if st.IsDir() {
				return core.ErrorResult(fmt.Errorf("cannot copy directory as single file: %s", p))
			}
		}
		dst, err := cfg.ResolveAllowedPath(rawDst, false, "write")
		if err != nil {
			return core.ErrorResult(err)
		}
		if !boolArg(args, "overwrite", false) {
			if _, err := os.Stat(dst); err == nil {
				return core.ErrorResult(fmt.Errorf("destination already exists: %s", dst))
			}
		}
		_ = os.MkdirAll(filepath.Dir(dst), 0o755)
		if action == "move" {
			if err := os.Rename(p, dst); err != nil {
				return core.ErrorResult(err)
			}
		} else {
			srcBytes, err := os.ReadFile(p)
			if err != nil {
				return core.ErrorResult(err)
			}
			if err := os.WriteFile(dst, srcBytes, 0o644); err != nil {
				return core.ErrorResult(err)
			}
		}
		return core.JSONResult(map[string]any{"ok": true, "action": action, "source": p, "destination": dst})

	case "delete":
		if isProtectedRootPath(cfg.State(), p) {
			return core.ErrorResult(fmt.Errorf("refusing to delete protected root directory: %s", p))
		}
		var derr error
		if boolArg(args, "recursive", false) {
			derr = os.RemoveAll(p)
		} else {
			derr = os.Remove(p)
		}
		if derr != nil {
			return core.ErrorResult(derr)
		}
		return core.JSONResult(map[string]any{"ok": true, "deleted": p})

	case "download_url":
		u := strArg(args, "url")
		if u == "" {
			return core.ErrorResult(fmt.Errorf("url is required"))
		}
		if err := validateTransferURL(u, cfg.State().Port); err != nil {
			return core.ErrorResult(err)
		}
		timeout := time.Duration(intArg(args, "timeoutMs", 30000)) * time.Millisecond
		client := &http.Client{Timeout: timeout}
		resp, err := client.Get(u)
		if err != nil {
			return core.ErrorResult(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(io.LimitReader(resp.Body, 128*1024*1024))
		if err != nil {
			return core.ErrorResult(err)
		}
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, body, 0o644); err != nil {
			return core.ErrorResult(err)
		}
		return core.JSONResult(map[string]any{"ok": true, "path": p, "status": resp.StatusCode, "bytes": len(body), "sha256": sha256Hex(body)})

	case "upload_url":
		u := strArg(args, "url")
		if u == "" {
			return core.ErrorResult(fmt.Errorf("url is required"))
		}
		if err := validateTransferURL(u, cfg.State().Port); err != nil {
			return core.ErrorResult(err)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return core.ErrorResult(err)
		}
		method := strArg(args, "method")
		if method == "" {
			method = http.MethodPut
		}
		req, err := http.NewRequest(method, u, bytes.NewReader(data))
		if err != nil {
			return core.ErrorResult(err)
		}
		ct := strArg(args, "contentType")
		if ct == "" {
			ct = "application/octet-stream"
		}
		req.Header.Set("Content-Type", ct)
		timeout := time.Duration(intArg(args, "timeoutMs", 30000)) * time.Millisecond
		resp, err := (&http.Client{Timeout: timeout}).Do(req)
		if err != nil {
			return core.ErrorResult(err)
		}
		defer resp.Body.Close()
		return core.JSONResult(map[string]any{"ok": resp.StatusCode < 400, "status": resp.StatusCode, "bytesSent": len(data)})
	}
	return core.ErrorResult(fmt.Errorf("unsupported action: %s", action))
}

func parseDiffHeaderPath(line, marker, stripPrefix string) string {
	s := strings.TrimPrefix(line, marker)
	if idx := strings.IndexByte(s, '\t'); idx >= 0 {
		s = s[:idx]
	}
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		s = s[1 : len(s)-1]
	}
	if s == "/dev/null" || s == "dev/null" {
		return "/dev/null"
	}
	return strings.TrimPrefix(s, stripPrefix)
}

func parseHunkHeaderCounts(line string) (oldCount, newCount int, ok bool) {
	if !strings.HasPrefix(line, "@@") {
		return 0, 0, false
	}
	rest := strings.TrimSpace(strings.TrimPrefix(line, "@@"))
	end := strings.Index(rest, "@@")
	if end <= 0 {
		return 0, 0, false
	}
	fields := strings.Fields(rest[:end])
	if len(fields) < 2 || !strings.HasPrefix(fields[0], "-") || !strings.HasPrefix(fields[1], "+") {
		return 0, 0, false
	}
	parseSpan := func(tok string) (int, bool) {
		tok = tok[1:]
		if idx := strings.IndexByte(tok, ','); idx >= 0 {
			n, err := strconv.Atoi(tok[idx+1:])
			return n, err == nil && n >= 0
		}
		_, err := strconv.Atoi(tok)
		return 1, err == nil
	}
	oc, ok1 := parseSpan(fields[0])
	nc, ok2 := parseSpan(fields[1])
	if !ok1 || !ok2 {
		return 0, 0, false
	}
	return oc, nc, true
}

func applyPatchText(cfg *core.RuntimeConfig, cwd, patch string, dryRun bool) (map[string]any, error) {
	normPatch := strings.TrimSuffix(strings.ReplaceAll(patch, "\r\n", "\n"), "\n")
	if strings.TrimSpace(normPatch) == "" {
		return nil, fmt.Errorf("patch is empty")
	}
	lines := strings.Split(normPatch, "\n")

	type patchMutation struct {
		op      string // "write" or "delete"
		path    string
		content []byte
	}
	var mutations []patchMutation
	staged := make(map[string]*string)
	applied := []string{}

	stageOp := func(op, rawPath string, hunkLines []string) error {
		if op == "" || rawPath == "" {
			return nil
		}
		full := rawPath
		if !filepath.IsAbs(full) {
			full = filepath.Join(cwd, full)
		}
		resolved, err := cfg.ResolveAllowedPath(full, false, "write")
		if err != nil {
			return err
		}
		prevStaged, hasStaged := staged[resolved]
		if op != "add" && (!hasStaged || prevStaged == nil) {
			if hasStaged && prevStaged == nil {
				return fmt.Errorf("%s was deleted earlier in patch", rawPath)
			}
			if _, serr := os.Stat(resolved); serr != nil {
				return serr
			}
		}

		switch op {
		case "add":
			var content []string
			noEOFNL := false
			for _, l := range hunkLines {
				if strings.HasPrefix(l, "+") {
					content = append(content, l[1:])
				} else if strings.HasPrefix(l, `\`) {
					noEOFNL = true
				}
			}
			out := strings.Join(content, "\n")
			if len(content) > 0 && !noEOFNL {
				out += "\n"
			}
			staged[resolved] = &out
			mutations = append(mutations, patchMutation{op: "write", path: resolved, content: []byte(out)})
		case "delete":
			if isProtectedRootPath(cfg.State(), resolved) {
				return fmt.Errorf("refusing to delete protected root directory: %s", resolved)
			}
			staged[resolved] = nil
			mutations = append(mutations, patchMutation{op: "delete", path: resolved})
		case "update":
			var orig string
			if hasStaged && prevStaged != nil {
				orig = *prevStaged
			} else {
				raw, rerr := os.ReadFile(resolved)
				if rerr != nil {
					return rerr
				}
				orig = string(raw)
			}
			updated, uerr := applyUnifiedHunks(orig, hunkLines)
			if uerr != nil {
				return fmt.Errorf("%s: %w", rawPath, uerr)
			}
			staged[resolved] = &updated
			mutations = append(mutations, patchMutation{op: "write", path: resolved, content: []byte(updated)})
		}
		applied = append(applied, resolved)
		return nil
	}

	if strings.Contains(patch, "*** Begin Patch") {
		var curOp, curPath string
		var hunkLines []string
		flush := func() error {
			if err := stageOp(curOp, curPath, hunkLines); err != nil {
				return err
			}
			curOp, curPath, hunkLines = "", "", nil
			return nil
		}
		for _, line := range lines {
			switch {
			case strings.HasPrefix(line, "*** Begin Patch"):
				continue
			case strings.HasPrefix(line, "*** End Patch"):
				if err := flush(); err != nil {
					return nil, err
				}
			case strings.HasPrefix(line, "*** Add File: "):
				if err := flush(); err != nil {
					return nil, err
				}
				curOp = "add"
				curPath = strings.TrimSpace(strings.TrimPrefix(line, "*** Add File: "))
			case strings.HasPrefix(line, "*** Update File: "):
				if err := flush(); err != nil {
					return nil, err
				}
				curOp = "update"
				curPath = strings.TrimSpace(strings.TrimPrefix(line, "*** Update File: "))
			case strings.HasPrefix(line, "*** Delete File: "):
				if err := flush(); err != nil {
					return nil, err
				}
				curOp = "delete"
				curPath = strings.TrimSpace(strings.TrimPrefix(line, "*** Delete File: "))
			default:
				if curOp != "" {
					hunkLines = append(hunkLines, line)
				}
			}
		}
		if err := flush(); err != nil {
			return nil, err
		}
	} else {
		var curOp, curFile string
		var hunkLines []string
		inHunk := false
		remOld, remNew, counted := 0, 0, false
		flushDiff := func() error {
			if curOp == "" || curFile == "" {
				return nil
			}
			if curOp == "update" && len(hunkLines) == 0 {
				return fmt.Errorf("no hunks found for %s", curFile)
			}
			if err := stageOp(curOp, curFile, hunkLines); err != nil {
				return err
			}
			curOp, curFile, hunkLines = "", "", nil
			inHunk, remOld, remNew, counted = false, 0, 0, false
			return nil
		}

		for i := 0; i < len(lines); i++ {
			l := lines[i]
			inActiveCountedHunk := counted && (remOld > 0 || remNew > 0)
			if !inActiveCountedHunk {
				if strings.HasPrefix(l, "diff --git ") {
					if err := flushDiff(); err != nil {
						return nil, err
					}
					continue
				}
				if strings.HasPrefix(l, "--- ") && i+1 < len(lines) && strings.HasPrefix(lines[i+1], "+++ ") {
					if err := flushDiff(); err != nil {
						return nil, err
					}
					oldPath := parseDiffHeaderPath(l, "--- ", "a/")
					newPath := parseDiffHeaderPath(lines[i+1], "+++ ", "b/")
					i++
					if oldPath == "/dev/null" && newPath != "/dev/null" {
						curOp, curFile = "add", newPath
					} else if newPath == "/dev/null" && oldPath != "/dev/null" {
						curOp, curFile = "delete", oldPath
					} else {
						curOp, curFile = "update", newPath
					}
					continue
				}
				if !inHunk && strings.HasPrefix(l, "+++ ") {
					if err := flushDiff(); err != nil {
						return nil, err
					}
					curOp = "update"
					curFile = parseDiffHeaderPath(l, "+++ ", "b/")
					continue
				}
			}
			if curOp != "" {
				if !inActiveCountedHunk && strings.HasPrefix(l, "@@") {
					inHunk = true
					remOld, remNew, counted = parseHunkHeaderCounts(l)
					hunkLines = append(hunkLines, l)
					continue
				}
				if inHunk {
					hunkLines = append(hunkLines, l)
					if counted {
						switch {
						case strings.HasPrefix(l, `\`) && strings.Contains(l, "No newline"):
						case strings.HasPrefix(l, "-"):
							remOld--
						case strings.HasPrefix(l, "+"):
							remNew--
						default:
							remOld--
							remNew--
						}
					}
				}
			}
		}
		if err := flushDiff(); err != nil {
			return nil, err
		}
	}

	if len(mutations) == 0 {
		return nil, fmt.Errorf("no valid patch operations found")
	}
	if !dryRun {
		for _, m := range mutations {
			switch m.op {
			case "write":
				if err := os.MkdirAll(filepath.Dir(m.path), 0o755); err != nil {
					return nil, err
				}
				if err := os.WriteFile(m.path, m.content, 0o644); err != nil {
					return nil, err
				}
			case "delete":
				if err := os.Remove(m.path); err != nil {
					return nil, err
				}
			}
		}
	}
	return map[string]any{"ok": true, "dryRun": dryRun, "files": applied}, nil
}

func applyUnifiedHunks(orig string, hunkLines []string) (string, error) {
	eol := "\n"
	if strings.Contains(orig, "\r\n") {
		eol = "\r\n"
	}
	norm := strings.ReplaceAll(orig, "\r\n", "\n")
	hasTrailingNL := strings.HasSuffix(norm, "\n")
	var fileLines []string
	if norm != "" {
		body := norm
		if hasTrailingNL {
			body = strings.TrimSuffix(norm, "\n")
		}
		fileLines = strings.Split(body, "\n")
	}

	type hunkLine struct {
		kind byte
		text string
		bare bool
	}
	var cur []hunkLine
	started := true
	for _, l := range hunkLines {
		if strings.HasPrefix(l, "@@") {
			started = false
			break
		}
	}

	searchFrom := 0
	noNewlineEOF := false
	var lastKind byte

	matchAt := func(hay, needle []string, from int) int {
		for pass := 0; pass < 2; pass++ {
			start, end := from, len(hay)-len(needle)
			if pass == 1 {
				start, end = 0, min(from-1, len(hay)-len(needle))
			}
			for i := start; i <= end; i++ {
				ok := true
				for j := range needle {
					if hay[i+j] != needle[j] {
						ok = false
						break
					}
				}
				if ok {
					return i
				}
			}
		}
		return -1
	}

	buildBlocks := func(items []hunkLine) (oldBlock, newBlock []string) {
		for _, it := range items {
			switch it.kind {
			case ' ':
				oldBlock = append(oldBlock, it.text)
				newBlock = append(newBlock, it.text)
			case '-':
				oldBlock = append(oldBlock, it.text)
			case '+':
				newBlock = append(newBlock, it.text)
			}
		}
		return oldBlock, newBlock
	}

	applyOne := func() error {
		if len(cur) == 0 {
			return nil
		}
		oldBlock, newBlock := buildBlocks(cur)
		if len(oldBlock) == 0 && len(newBlock) == 0 {
			cur = nil
			return nil
		}
		if len(oldBlock) == 0 {
			if len(fileLines) == 0 && !noNewlineEOF {
				hasTrailingNL = true
			}
			fileLines = append(fileLines, newBlock...)
			searchFrom = len(fileLines)
			cur = nil
			noNewlineEOF = false
			return nil
		}
		pos := matchAt(fileLines, oldBlock, searchFrom)
		if pos < 0 {
			trimmed := cur
			for len(trimmed) > 0 && trimmed[len(trimmed)-1].bare {
				trimmed = trimmed[:len(trimmed)-1]
			}
			if len(trimmed) != len(cur) && len(trimmed) > 0 {
				oldBlock, newBlock = buildBlocks(trimmed)
				if len(oldBlock) > 0 {
					pos = matchAt(fileLines, oldBlock, searchFrom)
				}
			}
		}
		if pos < 0 {
			return fmt.Errorf("patch hunk context not found")
		}
		atEOF := pos+len(oldBlock) == len(fileLines)
		next := make([]string, 0, len(fileLines)-len(oldBlock)+len(newBlock))
		next = append(next, fileLines[:pos]...)
		next = append(next, newBlock...)
		next = append(next, fileLines[pos+len(oldBlock):]...)
		fileLines = next
		searchFrom = pos + len(newBlock)
		if atEOF && noNewlineEOF {
			hasTrailingNL = false
		}
		cur = nil
		noNewlineEOF = false
		return nil
	}

	for _, l := range hunkLines {
		if strings.HasPrefix(l, "@@") {
			if err := applyOne(); err != nil {
				return "", err
			}
			started = true
			lastKind = 0
			continue
		}
		if !started {
			continue
		}
		if strings.HasPrefix(l, `\`) && strings.Contains(l, "No newline") {
			if lastKind == '+' || lastKind == ' ' {
				noNewlineEOF = true
			}
			continue
		}
		if strings.HasPrefix(l, " ") {
			cur = append(cur, hunkLine{kind: ' ', text: l[1:]})
			lastKind = ' '
		} else if strings.HasPrefix(l, "-") {
			cur = append(cur, hunkLine{kind: '-', text: l[1:]})
			lastKind = '-'
		} else if strings.HasPrefix(l, "+") {
			cur = append(cur, hunkLine{kind: '+', text: l[1:]})
			lastKind = '+'
		} else if l == "" {
			cur = append(cur, hunkLine{kind: ' ', text: "", bare: true})
			lastKind = ' '
		}
	}
	if err := applyOne(); err != nil {
		return "", err
	}
	if len(fileLines) == 0 {
		return "", nil
	}
	out := strings.Join(fileLines, eol)
	if hasTrailingNL {
		out += eol
	}
	return out, nil
}
