#!/usr/bin/env bash
set -euo pipefail
export CGO_ENABLED=0
mkdir -p dist

build() {
  local os="$1" arch="$2" out="$3"
  if [ "${os}" = "darwin" ] && [ "$(uname -s)" = "Darwin" ]; then
    echo "Building ${os}/${arch} (CGO_ENABLED=1) -> ${out}"
    CGO_ENABLED=1 GOOS="${os}" GOARCH="${arch}" MACOSX_DEPLOYMENT_TARGET=12.0 \
      go build -trimpath -ldflags="-s -w" -o "${out}" ./cmd/localmcp
  else
    echo "Building ${os}/${arch} -> ${out}"
    CGO_ENABLED=0 GOOS="${os}" GOARCH="${arch}" go build -trimpath -ldflags="-s -w" -o "${out}" ./cmd/localmcp
  fi
}

build windows amd64 dist/localmcp-windows-amd64.exe
build windows arm64 dist/localmcp-windows-arm64.exe
build linux   amd64 dist/localmcp-linux-amd64
build linux   arm64 dist/localmcp-linux-arm64
build darwin  amd64 dist/localmcp-darwin-amd64
build darwin  arm64 dist/localmcp-darwin-arm64
build android arm64 dist/localmcp-android-arm64

echo "Packaging macOS (.command .zip), Linux (.tar.gz), and checksums.txt..."
go run ./scripts/package-dist.go

ls -lh dist/
