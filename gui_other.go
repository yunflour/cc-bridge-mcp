//go:build !windows

package main

import (
	"fmt"
	"os/exec"
	"runtime"
)

func configureHiddenProcess(cmd *exec.Cmd) {}

func isConsoleVisible() bool {
	return true
}

func setConsoleVisible(visible bool) bool {
	return true
}

func openGUIWindow(targetURL string) {
	openExternalBrowser(targetURL)
}

func openExternalBrowser(targetURL string) {
	var cmd *exec.Cmd
	if runtime.GOOS == "darwin" {
		cmd = exec.Command("open", targetURL)
	} else {
		cmd = exec.Command("xdg-open", targetURL)
	}
	_ = cmd.Start()
}

func pickFolderNative(description, initialDir string) (string, error) {
	return "", fmt.Errorf("当前操作系统不支持原生文件夹选择器，请直接在输入框填写路径")
}
