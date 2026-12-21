#!/usr/bin/env bash
set -euo pipefail

if [ "$(uname -s)" != "Linux" ]; then
  echo "scripts/build-appimage.sh must be run on Linux." >&2
  exit 1
fi

ICON_PNG="internal/ui/public/favicon.png"
CACHE_DIR="${RUNNER_TEMP:-/tmp}/appimage-tools"
mkdir -p "${CACHE_DIR}"

TOOL="${CACHE_DIR}/appimagetool-x86_64.AppImage"
if [ ! -x "${TOOL}" ]; then
  curl -fsSL "https://github.com/AppImage/appimagetool/releases/download/continuous/appimagetool-x86_64.AppImage" -o "${TOOL}"
  chmod +x "${TOOL}"
fi

build_arch() {
  local go_arch="$1" app_arch="$2"
  local bin="dist/localmcp-linux-${go_arch}"
  if [ ! -f "${bin}" ]; then
    echo "Skipping ${go_arch}: ${bin} not found."
    return 0
  fi

  local runtime="${CACHE_DIR}/runtime-${app_arch}"
  if [ ! -f "${runtime}" ]; then
    curl -fsSL "https://github.com/AppImage/type2-runtime/releases/download/continuous/runtime-${app_arch}" -o "${runtime}"
  fi

  local stage
  stage="$(mktemp -d)"
  local appdir="${stage}/LocalMCP.AppDir"
  mkdir -p "${appdir}/usr/bin"

  install -m 0755 "${bin}" "${appdir}/usr/bin/localmcp"

  cat > "${appdir}/AppRun" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
HERE="$(dirname "$(readlink -f "$0")")"
exec "${HERE}/usr/bin/localmcp" start "$@"
EOF
  chmod 0755 "${appdir}/AppRun"

  cat > "${appdir}/localmcp.desktop" <<'EOF'
[Desktop Entry]
Type=Application
Name=LocalMCP
Comment=Local MCP Server & Multi-Engine Orchestrator
Exec=localmcp start
Icon=localmcp
Terminal=false
Categories=Development;Utility;
EOF

  if [ -f "${ICON_PNG}" ]; then
    install -m 0644 "${ICON_PNG}" "${appdir}/localmcp.png"
    ln -sf localmcp.png "${appdir}/.DirIcon"
  fi

  local out="dist/localmcp-linux-${go_arch}.AppImage"
  rm -f "${out}"
  ARCH="${app_arch}" APPIMAGE_EXTRACT_AND_RUN=1 "${TOOL}" --no-appstream --runtime-file "${runtime}" "${appdir}" "${out}"
  chmod 0755 "${out}"
  rm -rf "${stage}"
  echo "Created ${out}"
}

build_arch amd64 x86_64
build_arch arm64 aarch64
