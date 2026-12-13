#!/bin/sh
set -eu

REPO="${PIIN_REPO:-TNTcraftHIM/piin}"
INSTALL_DIR="${PIIN_INSTALL_DIR:-/usr/local/bin}"

OS="$(uname -s | tr '[:upper:]' '[:lower:]')"
ARCH="$(uname -m)"

case "$OS" in
  linux|darwin) ;;
  *) echo "Unsupported OS: $OS (use scripts/install.ps1 on Windows)" >&2; exit 1 ;;
esac

case "$ARCH" in
  x86_64|amd64) ARCH="amd64" ;;
  arm64|aarch64) ARCH="arm64" ;;
  *) echo "Unsupported architecture: $ARCH" >&2; exit 1 ;;
esac

ASSET="piin_${OS}_${ARCH}"
API_URL="https://api.github.com/repos/${REPO}/releases/latest"

echo "Installing Piin (${OS}/${ARCH}) from ${REPO}..."

TAG=""
if command -v curl >/dev/null 2>&1; then
  TAG="$(curl -fsSL "$API_URL" 2>/dev/null | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -n 1 || true)"
fi

if [ -n "$TAG" ]; then
  URL="https://github.com/${REPO}/releases/download/${TAG}/${ASSET}"
  TMP="$(mktemp)"
  trap 'rm -f "$TMP"' EXIT
  echo "Downloading ${URL}..."
  curl -fsSL "$URL" -o "$TMP"
  chmod +x "$TMP"
  if [ -w "$INSTALL_DIR" ]; then
    mv "$TMP" "${INSTALL_DIR}/piin"
  else
    echo "Installing to ${INSTALL_DIR}/piin (requires sudo)..."
    sudo mv "$TMP" "${INSTALL_DIR}/piin"
  fi
  echo "Installed piin ${TAG} to ${INSTALL_DIR}/piin"
elif command -v go >/dev/null 2>&1; then
  echo "No published GitHub Release found yet; falling back to 'go install'..."
  go install "github.com/${REPO}@latest"
  echo "Installed via go install (ensure \$(go env GOPATH)/bin is in your PATH)."
else
  echo "No published release found and Go is not installed." >&2
  echo "Install Go 1.24+ or download a binary from https://github.com/${REPO}/releases" >&2
  exit 1
fi

echo ""
echo "Next steps:"
echo "  piin init --data ./data"
echo "  piin serve --data ./data"
echo "  # Optional private HTTPS with no public IP:"
echo "  tailscale serve --bg 8765"
