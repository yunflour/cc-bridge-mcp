@echo off
chcp 65001 >nul
setlocal

echo ====================================================================
echo   正在编译单文件便携版 claude-bridge-mcp.exe （零第三方依赖 / 零 C 盘释放）
echo ====================================================================

where go >nul 2>nul
if %ERRORLEVEL% neq 0 (
    echo [错误] 未检测到 Go 编译器 ^(go.exe^)。
    echo 请安装 Go 1.22+ ^(免安装 zip 版解压即可用：https://go.dev/dl/^)，或使用项目自带的 GitHub Actions 自动云端打包 .exe。
    pause
    exit /b 1
)

set CGO_ENABLED=0
set GOOS=windows
set GOARCH=amd64

go build -trimpath -ldflags="-s -w" -o claude-bridge-mcp.exe .
if %ERRORLEVEL% neq 0 (
    echo [失败] 编译出错，请检查上方错误信息。
    pause
    exit /b 1
)

echo.
echo [成功] 已在当前目录生成单文件可执行程序：claude-bridge-mcp.exe
echo 您可以将 claude-bridge-mcp.exe 单独复制到任意非 C 盘文件夹（如 D:\ClaudeBridge\）直接双击运行！
echo 运行后仅在同级目录生成 config.json、auth.json、logs\ 和 temp\，绝不污染 C 盘。
pause
