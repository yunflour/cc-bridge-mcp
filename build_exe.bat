@echo off
chcp 65001 >nul
setlocal
echo [1/2] 正在运行单元测试...
go test -count=1 ./internal/...
if errorlevel 1 (
    echo [错误] 单元测试未通过！
    exit /b 1
)

echo [2/2] 正在编译无黑框便携版 claude-bridge-mcp.exe (Windows x64 GUI 子系统)...
set CGO_ENABLED=0
set GOOS=windows
set GOARCH=amd64
go build -trimpath -ldflags="-s -w -H=windowsgui" -o claude-bridge-mcp.exe ./cmd/localmcp
if errorlevel 1 (
    echo [错误] 编译失败！
    exit /b 1
)

echo.
echo [完成] 已生成单文件无终端黑框便携版：claude-bridge-mcp.exe
echo 双击即可静默驻留系统托盘并打开图形化控制台（实时日志直接在后台查看，零 C 盘污染）。
endlocal
