@echo off
chcp 65001 >nul
setlocal
echo [1/2] 正在运行单元测试...
go test -count=1 ./internal/...
if errorlevel 1 (
    echo [错误] 单元测试未通过！
    exit /b 1
)

echo [2/2] 正在编译单文件便携版 claude-bridge-mcp.exe (Windows x64)...
set CGO_ENABLED=0
set GOOS=windows
set GOARCH=amd64
go build -trimpath -ldflags="-s -w" -o claude-bridge-mcp.exe ./cmd/localmcp
if errorlevel 1 (
    echo [错误] 编译失败！
    exit /b 1
)

echo.
echo [完成] 已生成单文件便携版：claude-bridge-mcp.exe
echo 双击即可启动系统托盘与图形化控制台，所有配置与隧道组件均保存在当前文件夹内（零 C 盘污染）。
endlocal
