package core

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// ResolveExistingPath 通过已打开的句柄取得实际目标，包括中间层的 NTFS 目录联接；
// 仅查询路径，不申请文件读写权限。调用者负责处理尚未创建的路径。
func ResolveExistingPath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(abs, `\\?\`) {
		if strings.HasPrefix(abs, `\\`) {
			abs = `\\?\UNC\` + abs[2:]
		} else {
			abs = `\\?\` + abs
		}
	}
	name, err := windows.UTF16PtrFromString(abs)
	if err != nil {
		return "", err
	}
	h, err := windows.CreateFile(name, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", &os.PathError{Op: "open", Path: path, Err: err}
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, 512)
	for {
		n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
		if err != nil {
			return "", &os.PathError{Op: "resolve", Path: path, Err: err}
		}
		if n < uint32(len(buf)) {
			final := StripWindowsVerbatimPrefix(windows.UTF16ToString(buf[:n]))
			if !filepath.IsAbs(final) {
				return "", &os.PathError{Op: "resolve", Path: path, Err: os.ErrInvalid}
			}
			return filepath.Clean(final), nil
		}
		buf = make([]uint16, n+1)
	}
}
