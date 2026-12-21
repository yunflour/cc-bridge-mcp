#!/usr/bin/env bash
set -euo pipefail

REPO="${LOCALMCP_REPO:-x500x/local-mcp-go}"
VERSION="${LOCALMCP_VERSION:-latest}"
CUSTOM_MIRROR="${LOCALMCP_GITHUB_MIRROR:-}"

OS="$(uname -s | tr '[:upper:]' '[:lower:]')"
RAW_ARCH="$(uname -m)"
case "${RAW_ARCH}" in
  x86_64|amd64) ARCH="amd64" ;;
  arm64|aarch64) ARCH="arm64" ;;
  *)
    echo "Unsupported architecture: ${RAW_ARCH}" >&2
    exit 1
    ;;
esac

if [ "${VERSION}" = "latest" ]; then
  BASE_URL="https://github.com/${REPO}/releases/latest/download"
else
  BASE_URL="https://github.com/${REPO}/releases/download/${VERSION}"
fi

# Download a GitHub release asset with automatic mirror fallback when GitHub is unreachable.
download_with_fallback() {
  local raw_url="$1"
  local dest="$2"
  local -a urls=()

  if [ -n "${CUSTOM_MIRROR}" ] && [ "${CUSTOM_MIRROR}" != "off" ] && [ "${CUSTOM_MIRROR}" != "none" ] && [ "${CUSTOM_MIRROR}" != "0" ]; then
    local IFS=','
    for m in ${CUSTOM_MIRROR}; do
      m="${m%/}/"
      urls+=("${m}${raw_url}")
    done
  fi

  urls+=("${raw_url}")

  if [ "${CUSTOM_MIRROR}" != "off" ] && [ "${CUSTOM_MIRROR}" != "none" ] && [ "${CUSTOM_MIRROR}" != "0" ]; then
    urls+=(
      "https://gh-proxy.org/${raw_url}"
      "https://gh-proxy.com/${raw_url}"
      "https://hk.gh-proxy.com/${raw_url}"
      "https://cdn.gh-proxy.com/${raw_url}"
      "https://ghproxy.net/${raw_url}"
      "https://ghfast.top/${raw_url}"
      "https://mirror.ghproxy.com/${raw_url}"
    )
  fi

  local u
  for u in "${urls[@]}"; do
    rm -f "${dest}.tmp"
    if curl -fsSL --connect-timeout 8 --max-time 180 --speed-time 15 --speed-limit 1024 "${u}" -o "${dest}.tmp" 2>/dev/null; then
      # Reject HTML error pages returned with HTTP 200 by broken mirrors.
      if [ -s "${dest}.tmp" ] && ! head -c 64 "${dest}.tmp" | grep -qiE '<!doctype html|<html'; then
        mv -f "${dest}.tmp" "${dest}"
        return 0
      fi
    fi
    echo "  Source failed, trying next mirror: ${u}" >&2
  done
  rm -f "${dest}.tmp"
  return 1
}

TMP_DIR="$(mktemp -d)"
trap 'rm -rf "${TMP_DIR}"' EXIT

if [ "${OS}" = "darwin" ]; then
  if [ -w "/usr/local/bin" ]; then
    CLI_DIR="/usr/local/bin"
  else
    CLI_DIR="${HOME}/.local/bin"
    mkdir -p "${CLI_DIR}"
  fi
  CLI_PATH="${CLI_DIR}/localmcp"

  if [ -w "/Applications" ]; then
    APP_DIR="/Applications"
  else
    APP_DIR="${HOME}/Applications"
    mkdir -p "${APP_DIR}"
  fi
  APP_DST="${APP_DIR}/LocalMCP.app"

  APP_ZIP="localmcp-darwin-${ARCH}.zip"
  echo "Downloading ${APP_ZIP} from ${REPO} (${VERSION})..."
  if download_with_fallback "${BASE_URL}/${APP_ZIP}" "${TMP_DIR}/${APP_ZIP}"; then
    ditto -x -k "${TMP_DIR}/${APP_ZIP}" "${TMP_DIR}/pkg"
    rm -rf "${APP_DST}"
    mv "${TMP_DIR}/pkg/LocalMCP.app" "${APP_DST}"
    xattr -dr com.apple.quarantine "${APP_DST}" 2>/dev/null || true
    ln -sf "${APP_DST}/Contents/MacOS/localmcp" "${CLI_PATH}"
    echo "Installed App -> ${APP_DST}"
    echo "Installed CLI -> ${CLI_PATH}"
    echo "Double-click ${APP_DST} or run: localmcp start"
  else
    BIN_NAME="localmcp-darwin-${ARCH}"
    echo "App archive unavailable; falling back to binary ${BIN_NAME}..."
    download_with_fallback "${BASE_URL}/${BIN_NAME}" "${CLI_PATH}"
    chmod +x "${CLI_PATH}"
    xattr -d com.apple.quarantine "${CLI_PATH}" 2>/dev/null || true
    echo "Installed CLI -> ${CLI_PATH}"
  fi
elif [ "${OS}" = "linux" ]; then
  TAR_NAME="localmcp-linux-${ARCH}.tar.gz"
  echo "Downloading ${TAR_NAME} from ${REPO} (${VERSION})..."
  if download_with_fallback "${BASE_URL}/${TAR_NAME}" "${TMP_DIR}/${TAR_NAME}"; then
    tar -xzf "${TMP_DIR}/${TAR_NAME}" -C "${TMP_DIR}"
    bash "${TMP_DIR}/localmcp/install-linux.sh"
  else
    BIN_NAME="localmcp-linux-${ARCH}"
    echo "Archive unavailable; falling back to binary ${BIN_NAME}..."
    mkdir -p "${HOME}/.local/bin"
    download_with_fallback "${BASE_URL}/${BIN_NAME}" "${HOME}/.local/bin/localmcp"
    chmod +x "${HOME}/.local/bin/localmcp"
    echo "Installed -> ${HOME}/.local/bin/localmcp"
  fi
else
  echo "Unsupported OS: ${OS} (use Windows .exe or macOS/Linux)" >&2
  exit 1
fi
