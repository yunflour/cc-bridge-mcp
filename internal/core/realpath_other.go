//go:build !windows

package core

import "path/filepath"

// ResolveExistingPath 返回已存在的文件或目录解析符号链接后的绝对路径。
func ResolveExistingPath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}
