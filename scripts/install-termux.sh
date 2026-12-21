#!/data/data/com.termux/files/usr/bin/bash
set -euo pipefail

# LocalMCP Go Termux installer (Android arm64 / amd64)
REPO="${LOCALMCP_REPO:-x500x/local-mcp-go}"
CUSTOM_MIRROR="${LOCALMCP_GITHUB_MIRROR:-}"
PREFIX_DIR="${PREFIX:-/data/data/com.termux/files/usr}"
BIN_DIR="${PREFIX_DIR}/bin"
TARGET="${BIN_DIR}/localmcp"

ARCH_RAW="$(uname -m)"
case "${ARCH_RAW}" in
  aarch64|arm64) ASSET="localmcp-android-arm64" ;;
  x86_64|amd64)  ASSET="localmcp-linux-amd64" ;;
  *)
    echo "Unsupported architecture: ${ARCH_RAW}" >&2
    exit 1
    ;;
esac

URL="https://github.com/${REPO}/releases/latest/download/${ASSET}"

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
    echo "Trying ${u}..."
    if curl -fL --connect-timeout 8 --max-time 180 --speed-time 15 --speed-limit 1024 -o "${dest}.tmp" "${u}"; then
      if [ -s "${dest}.tmp" ] && ! head -c 64 "${dest}.tmp" | grep -qiE '<!doctype html|<html'; then
        chmod 755 "${dest}.tmp"
        mv -f "${dest}.tmp" "${dest}"
        return 0
      fi
    fi
    echo "Source failed, trying next mirror..." >&2
  done
  rm -f "${dest}.tmp"
  echo "All download sources failed. Set LOCALMCP_GITHUB_MIRROR or download manually: ${raw_url}" >&2
  return 1
}

mkdir -p "${BIN_DIR}"
echo "Downloading ${ASSET} from ${REPO}..."
download_with_fallback "${URL}" "${TARGET}"

echo ""
echo "Installed LocalMCP Go to ${TARGET}"
"${TARGET}" --version
echo ""
echo "Quick start (Termux):"
echo "  localmcp start --full-control --root \"\${HOME}\""
echo "  # Or grant shared storage first: termux-setup-storage"
echo "  localmcp start --full-control --root /sdcard"
