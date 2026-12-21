$ErrorActionPreference = "Stop"

$repoRoot = Split-Path -Parent $PSScriptRoot
Set-Location $repoRoot

function Download-WithMirrorFallback {
    param(
        [Parameter(Mandatory=$true)][string]$Url,
        [Parameter(Mandatory=$true)][string]$OutFile,
        [int]$MinBytes = 65536
    )
    $candidates = @()
    $customMirror = $env:LOCALMCP_GITHUB_MIRROR
    if ($customMirror -and $customMirror -notin @("0", "false", "off", "no", "none", "direct")) {
        foreach ($m in ($customMirror -split ",")) {
            $trimmed = $m.Trim().TrimEnd("/")
            if ($trimmed) { $candidates += "$trimmed/$Url" }
        }
    }
    $candidates += $Url
    $candidates += "https://gh-proxy.org/$Url"
    $candidates += "https://gh-proxy.com/$Url"
    $candidates += "https://hk.gh-proxy.com/$Url"
    $candidates += "https://cdn.gh-proxy.com/$Url"
    $candidates += "https://ghproxy.net/$Url"
    $candidates += "https://ghfast.top/$Url"

    $tmp = "$OutFile.tmp"
    foreach ($cand in $candidates) {
        Remove-Item -Force $tmp -ErrorAction SilentlyContinue
        Write-Host "  Downloading $cand ..."
        & curl.exe -fL --retry 2 --connect-timeout 15 --speed-time 15 --speed-limit 1024 -o $tmp $cand
        if ($LASTEXITCODE -eq 0 -and (Test-Path $tmp) -and ((Get-Item $tmp).Length -ge $MinBytes)) {
            Move-Item -Force $tmp $OutFile
            return
        }
    }
    Remove-Item -Force $tmp -ErrorAction SilentlyContinue
    throw "Failed to download $Url from all direct and mirror sources"
}

Write-Host "1/4 Building Go core for android/arm64 (zero CGo)..."
$env:CGO_ENABLED = "0"
$env:GOOS = "android"
$env:GOARCH = "arm64"
New-Item -ItemType Directory -Force -Path dist | Out-Null
go build -trimpath -ldflags="-s -w" -o dist\localmcp-android-arm64 ./cmd/localmcp
Remove-Item Env:GOOS, Env:GOARCH -ErrorAction SilentlyContinue

Write-Host "2/4 Preparing bundled cloudflared & frpc (linux-arm64) for Android W^X..."
$cfCache = Join-Path $repoRoot "dist\cloudflared-linux-arm64"
if (-not (Test-Path $cfCache) -or ((Get-Item $cfCache).Length -lt 1048576)) {
    Download-WithMirrorFallback `
        -Url "https://github.com/cloudflare/cloudflared/releases/latest/download/cloudflared-linux-arm64" `
        -OutFile $cfCache `
        -MinBytes 1048576
}

$frpVer = "0.61.1"
$frpcCache = Join-Path $repoRoot "dist\frpc-linux-arm64"
if (-not (Test-Path $frpcCache) -or ((Get-Item $frpcCache).Length -lt 1048576)) {
    $frpTgz = Join-Path $repoRoot "dist\frp_${frpVer}_linux_arm64.tar.gz"
    Download-WithMirrorFallback `
        -Url "https://github.com/fatedier/frp/releases/download/v${frpVer}/frp_${frpVer}_linux_arm64.tar.gz" `
        -OutFile $frpTgz `
        -MinBytes 1048576
    $frpTmpDir = Join-Path $repoRoot "dist\frp-extract-tmp"
    Remove-Item -Recurse -Force $frpTmpDir -ErrorAction SilentlyContinue
    New-Item -ItemType Directory -Force -Path $frpTmpDir | Out-Null
    & tar.exe -xzf $frpTgz -C $frpTmpDir "frp_${frpVer}_linux_arm64/frpc"
    if ($LASTEXITCODE -ne 0) { throw "Failed to extract frpc from $frpTgz" }
    Move-Item -Force (Join-Path $frpTmpDir "frp_${frpVer}_linux_arm64\frpc") $frpcCache
    Remove-Item -Recurse -Force $frpTmpDir, $frpTgz -ErrorAction SilentlyContinue
}

Write-Host "3/4 Copying Go core, cloudflared, frpc & launcher icon into Android project..."
$jniDir = Join-Path $repoRoot "android\app\src\main\jniLibs\arm64-v8a"
$iconDir = Join-Path $repoRoot "android\app\src\main\res\mipmap-xxhdpi"
New-Item -ItemType Directory -Force -Path $jniDir, $iconDir | Out-Null
Copy-Item -Force (Join-Path $repoRoot "dist\localmcp-android-arm64") (Join-Path $jniDir "liblocalmcp.so")
Copy-Item -Force $cfCache (Join-Path $jniDir "libcloudflared.so")
Copy-Item -Force $frpcCache (Join-Path $jniDir "libfrpc.so")
if (Test-Path (Join-Path $repoRoot "internal\ui\public\favicon.png")) {
    Copy-Item -Force (Join-Path $repoRoot "internal\ui\public\favicon.png") (Join-Path $iconDir "ic_launcher.png")
}

Write-Host "4/4 Building Android APK with Gradle..."
$gradleBat = Get-ChildItem "$env:USERPROFILE\.gradle\wrapper\dists\gradle-8.14.5-bin" -Recurse -Filter "gradle.bat" -ErrorAction SilentlyContinue | Select-Object -First 1 -ExpandProperty FullName
if (-not $gradleBat) {
    $gradleCmd = Get-Command gradle -ErrorAction SilentlyContinue
    if ($gradleCmd) { $gradleBat = $gradleCmd.Source }
}
if (-not $gradleBat) {
    throw "Gradle 8.14.5 not found. Please install Gradle or open android/ in Android Studio."
}

Push-Location (Join-Path $repoRoot "android")
try {
    & $gradleBat assembleDebug --no-daemon
    if ($LASTEXITCODE -ne 0) { throw "Gradle build failed with exit code $LASTEXITCODE" }
} finally {
    Pop-Location
}

$apkSrc = Join-Path $repoRoot "android\app\build\outputs\apk\debug\app-debug.apk"
$apkDst = Join-Path $repoRoot "dist\localmcp-android-arm64.apk"
Copy-Item -Force $apkSrc $apkDst
Get-Item $apkDst | Select-Object Name, Length, LastWriteTime
