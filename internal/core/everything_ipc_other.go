//go:build !windows

package core

import (
	"context"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// QueryEverythingMultiRoot queries Spotlight across multiple roots on macOS.
func QueryEverythingMultiRoot(ctx context.Context, roots []string, query string, maxResults int) ([]string, bool) {
	if runtime.GOOS != "darwin" || query == "" {
		return nil, false
	}
	if len(roots) == 0 {
		return QueryEverything(ctx, "", query, maxResults)
	}
	seen := make(map[string]struct{}, 64)
	out := make([]string, 0, 64)
	anyOK := false
	for _, r := range roots {
		res, ok := QueryEverything(ctx, r, query, maxResults)
		if !ok {
			continue
		}
		anyOK = true
		for _, p := range res {
			if _, dup := seen[p]; dup {
				continue
			}
			seen[p] = struct{}{}
			out = append(out, p)
			if maxResults > 0 && len(out) >= maxResults {
				return out, true
			}
		}
	}
	return out, anyOK
}

// QueryEverything uses Spotlight mdfind on macOS; returns false on Linux.
func QueryEverything(ctx context.Context, rootDir, query string, maxResults int) ([]string, bool) {
	if runtime.GOOS != "darwin" || query == "" {
		return nil, false
	}
	tctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	args := []string{}
	if rootDir != "" {
		args = append(args, "-onlyin", rootDir)
	}
	args = append(args, "-name", query)
	out, err := exec.CommandContext(tctx, "mdfind", args...).Output()
	if err != nil {
		return nil, false
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	res := make([]string, 0, len(lines))
	for _, l := range lines {
		p := strings.TrimSpace(l)
		if p != "" {
			res = append(res, p)
			if maxResults > 0 && len(res) >= maxResults {
				break
			}
		}
	}
	return res, true
}
