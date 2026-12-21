#!/usr/bin/env bash
set -euo pipefail

if [ "$(uname -s)" != "Darwin" ]; then
  echo "scripts/build-dmg.sh must be run on macOS (requires codesign, sips, iconutil, hdiutil)." >&2
  exit 1
fi

_REF_NAME="${GITHUB_REF_NAME:-}"
VERSION="${VERSION:-${_REF_NAME#v}}"
VERSION="${VERSION:-0.2.45-go}"
ICON_PNG="internal/ui/public/favicon.png"

# Optional Developer ID or fixed self-signed signing & notarization (gracefully falls back to ad-hoc signing).
SIGN_IDENTITY="-"
SIGN_IS_DEVELOPER_ID=false
KEYCHAIN_PATH=""
NOTARIZE=false

cleanup() {
  if [ -n "${KEYCHAIN_PATH}" ]; then
    security delete-keychain "${KEYCHAIN_PATH}" 2>/dev/null || true
  fi
}
trap cleanup EXIT

if [ -n "${MAC_CERTIFICATE_P12:-}" ] && [ -n "${MAC_CERTIFICATE_PASSWORD:-}" ]; then
  KEYCHAIN_PATH="${RUNNER_TEMP:-/tmp}/localmcp-signing.keychain-db"
  KEYCHAIN_PASS="$(openssl rand -hex 16)"
  P12_PATH="${RUNNER_TEMP:-/tmp}/localmcp-cert.p12"

  echo "${MAC_CERTIFICATE_P12}" | base64 --decode > "${P12_PATH}"
  security create-keychain -p "${KEYCHAIN_PASS}" "${KEYCHAIN_PATH}"
  security set-keychain-settings -lut 21600 "${KEYCHAIN_PATH}"
  security unlock-keychain -p "${KEYCHAIN_PASS}" "${KEYCHAIN_PATH}"
  if ! security import "${P12_PATH}" -P "${MAC_CERTIFICATE_PASSWORD}" -A -t cert -f pkcs12 -k "${KEYCHAIN_PATH}" 2>/dev/null; then
    # Re-wrap PKCS12 with legacy PBE for macOS Keychain compatibility when exported from Windows/OpenSSL 3.
    PEM_TMP="${RUNNER_TEMP:-/tmp}/localmcp-cert.pem"
    P12_LEGACY="${RUNNER_TEMP:-/tmp}/localmcp-cert-legacy.p12"
    openssl pkcs12 -in "${P12_PATH}" -passin "pass:${MAC_CERTIFICATE_PASSWORD}" -nodes -out "${PEM_TMP}"
    openssl pkcs12 -export -in "${PEM_TMP}" -out "${P12_LEGACY}" -passout "pass:${MAC_CERTIFICATE_PASSWORD}" -certpbe PBE-SHA1-3DES -keypbe PBE-SHA1-3DES -macalg sha1
    security import "${P12_LEGACY}" -P "${MAC_CERTIFICATE_PASSWORD}" -A -t cert -f pkcs12 -k "${KEYCHAIN_PATH}"
    rm -f "${PEM_TMP}" "${P12_LEGACY}"
  fi
  security list-keychain -d user -s "${KEYCHAIN_PATH}" login.keychain-db
  security set-key-partition-list -S apple-tool:,apple:,codesign: -s -k "${KEYCHAIN_PASS}" "${KEYCHAIN_PATH}"
  rm -f "${P12_PATH}"

  FOUND_ID="$(security find-identity -v -p codesigning "${KEYCHAIN_PATH}" | awk -F'"' '/Developer ID Application/ {print $2; exit}')"
  if [ -n "${FOUND_ID}" ]; then
    SIGN_IDENTITY="${FOUND_ID}"
    SIGN_IS_DEVELOPER_ID=true
    echo "Using Developer ID signing identity: ${SIGN_IDENTITY}"
    if [ -n "${APPLE_ID:-}" ] && [ -n "${APPLE_APP_PASSWORD:-}" ] && [ -n "${APPLE_TEAM_ID:-}" ]; then
      NOTARIZE=true
    fi
  else
    # Fall back to fixed self-signed code-signing identity (keeps TCC designated requirement stable across upgrades).
    FOUND_HASH="$(security find-identity -p codesigning "${KEYCHAIN_PATH}" | awk '/1\)/ {print $2; exit}')"
    if [ -n "${FOUND_HASH}" ]; then
      SIGN_IDENTITY="${FOUND_HASH}"
      echo "Using fixed self-signed code-signing identity: ${SIGN_IDENTITY}"
    else
      echo "::warning::MAC_CERTIFICATE_P12 imported but no codesigning identity found; falling back to ad-hoc signing."
    fi
  fi
else
  echo "MAC_CERTIFICATE_P12 not set — using ad-hoc signing (codesign --sign -)."
fi

sign_target() {
  local target="$1"
  if [ "${SIGN_IDENTITY}" = "-" ]; then
    codesign --force --deep --sign - "${target}"
    return
  fi
  if [ "${SIGN_IS_DEVELOPER_ID}" != "true" ]; then
    codesign --force --deep --sign "${SIGN_IDENTITY}" --keychain "${KEYCHAIN_PATH}" "${target}"
    return
  fi
  local try
  for try in 1 2 3; do
    if codesign --force --options runtime --timestamp --sign "${SIGN_IDENTITY}" --keychain "${KEYCHAIN_PATH}" "${target}"; then
      return
    fi
    echo "codesign attempt ${try} failed, retrying in $((try * 15))s..."
    sleep $((try * 15))
  done
  echo "codesign failed after 3 attempts for ${target}" >&2
  exit 1
}

build_icns() {
  local out_icns="$1"
  if [ ! -f "${ICON_PNG}" ]; then
    return 0
  fi
  local iconset_dir
  iconset_dir="$(mktemp -d)/AppIcon.iconset"
  mkdir -p "${iconset_dir}"
  sips -z 16 16     "${ICON_PNG}" --out "${iconset_dir}/icon_16x16.png" >/dev/null
  sips -z 32 32     "${ICON_PNG}" --out "${iconset_dir}/icon_16x16@2x.png" >/dev/null
  sips -z 32 32     "${ICON_PNG}" --out "${iconset_dir}/icon_32x32.png" >/dev/null
  sips -z 64 64     "${ICON_PNG}" --out "${iconset_dir}/icon_32x32@2x.png" >/dev/null
  sips -z 128 128   "${ICON_PNG}" --out "${iconset_dir}/icon_128x128.png" >/dev/null
  sips -z 256 256   "${ICON_PNG}" --out "${iconset_dir}/icon_128x128@2x.png" >/dev/null
  sips -z 256 256   "${ICON_PNG}" --out "${iconset_dir}/icon_256x256.png" >/dev/null
  sips -z 512 512   "${ICON_PNG}" --out "${iconset_dir}/icon_256x256@2x.png" >/dev/null
  sips -z 512 512   "${ICON_PNG}" --out "${iconset_dir}/icon_512x512.png" >/dev/null
  sips -z 1024 1024 "${ICON_PNG}" --out "${iconset_dir}/icon_512x512@2x.png" >/dev/null
  iconutil -c icns "${iconset_dir}" -o "${out_icns}"
  rm -rf "$(dirname "${iconset_dir}")"
}

ICNS_TMP="$(mktemp -d)/AppIcon.icns"
build_icns "${ICNS_TMP}"

mkdir -p dist

for arch in arm64 amd64; do
  BIN="dist/localmcp-darwin-${arch}"
  if [ "${SKIP_GO_BUILD:-0}" != "1" ] && command -v go >/dev/null 2>&1; then
    echo "Building darwin/${arch} (CGO_ENABLED=1) -> ${BIN}"
    CGO_ENABLED=1 GOOS=darwin GOARCH="${arch}" MACOSX_DEPLOYMENT_TARGET=12.0 \
      go build -trimpath -ldflags="-s -w" -o "${BIN}" ./cmd/localmcp
  elif [ ! -f "${BIN}" ]; then
    echo "Skipping ${arch}: ${BIN} not found and 'go' is unavailable."
    continue
  fi

  STAGE="$(mktemp -d)"
  APP="${STAGE}/LocalMCP.app"
  mkdir -p "${APP}/Contents/MacOS" "${APP}/Contents/Resources"

  install -m 0755 "${BIN}" "${APP}/Contents/MacOS/localmcp"
  if [ -f "${ICNS_TMP}" ]; then
    install -m 0644 "${ICNS_TMP}" "${APP}/Contents/Resources/AppIcon.icns"
  fi

  cat > "${APP}/Contents/Info.plist" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleName</key>
  <string>LocalMCP</string>
  <key>CFBundleDisplayName</key>
  <string>LocalMCP</string>
  <key>CFBundleIdentifier</key>
  <string>com.x500x.localmcp</string>
  <key>CFBundleVersion</key>
  <string>${VERSION}</string>
  <key>CFBundleShortVersionString</key>
  <string>${VERSION}</string>
  <key>CFBundleExecutable</key>
  <string>localmcp</string>
  <key>CFBundlePackageType</key>
  <string>APPL</string>
  <key>CFBundleIconFile</key>
  <string>AppIcon</string>
  <key>LSMinimumSystemVersion</key>
  <string>12.0</string>
  <key>NSHighResolutionCapable</key>
  <true/>
</dict>
</plist>
EOF

  sign_target "${APP}"
  codesign --verify --deep --strict --verbose=2 "${APP}"

  # Build DMG with /Applications symlink for drag-and-drop install.
  DMG_DIR="${STAGE}/dmg"
  mkdir -p "${DMG_DIR}"
  cp -R "${APP}" "${DMG_DIR}/LocalMCP.app"
  ln -s /Applications "${DMG_DIR}/Applications"

  DMG_OUT="dist/localmcp-darwin-${arch}.dmg"
  rm -f "${DMG_OUT}"
  SIZE_MB=$(( $(du -sm "${DMG_DIR}" | awk '{print $1}') * 5 / 4 + 24 ))
  hdiutil create -volname "LocalMCP" -srcfolder "${DMG_DIR}" -size "${SIZE_MB}m" -ov -format UDZO "${DMG_OUT}"

  if [ "${SIGN_IDENTITY}" != "-" ]; then
    sign_target "${DMG_OUT}"
    if [ "${NOTARIZE}" = true ]; then
      xcrun notarytool submit "${DMG_OUT}" \
        --apple-id "${APPLE_ID}" \
        --password "${APPLE_APP_PASSWORD}" \
        --team-id "${APPLE_TEAM_ID}" \
        --wait --timeout 30m
      xcrun stapler staple "${DMG_OUT}"
      xcrun stapler staple "${APP}"
    fi
  fi

  # Also emit a signature-preserving .zip of LocalMCP.app (for install.sh and direct download).
  ZIP_OUT="dist/localmcp-darwin-${arch}.zip"
  rm -f "${ZIP_OUT}"
  ditto -c -k --sequesterRsrc --keepParent "${APP}" "${ZIP_OUT}"

  rm -rf "${STAGE}"
  echo "Created ${DMG_OUT} and ${ZIP_OUT}"
done

rm -rf "$(dirname "${ICNS_TMP}")"
