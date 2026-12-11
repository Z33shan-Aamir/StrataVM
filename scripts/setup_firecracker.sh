#!/bin/bash
set -euo pipefail

# Downloads the official static Firecracker v1.4.1 release binary (schema-compatible
# with firecracker-go-sdk v1.0.0 and Linux 4.14+ kernels) into ./bin/firecracker.

FC_VERSION="${FC_VERSION:-v1.4.1}"
ARCH="$(uname -m)"
ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BIN_DIR="${ROOT_DIR}/bin"
TARGET_BIN="${BIN_DIR}/firecracker"

if [ -x "$TARGET_BIN" ]; then
    echo ">> Firecracker binary already present at: $TARGET_BIN"
    "$TARGET_BIN" --version
    exit 0
fi

mkdir -p "$BIN_DIR"
TMP_DIR="$(mktemp -d /tmp/fc_download.XXXXXX)"
trap 'rm -rf "$TMP_DIR"' EXIT

TARBALL_URL="https://github.com/firecracker-microvm/firecracker/releases/download/${FC_VERSION}/firecracker-${FC_VERSION}-${ARCH}.tgz"

echo ">> Downloading Firecracker ${FC_VERSION} (${ARCH}) from GitHub releases..."
curl -fsSL "$TARBALL_URL" -o "${TMP_DIR}/firecracker.tgz"

echo ">> Extracting binary to ${TARGET_BIN}..."
tar -xzf "${TMP_DIR}/firecracker.tgz" -C "$TMP_DIR"
cp "${TMP_DIR}/release-${FC_VERSION}-${ARCH}/firecracker-${FC_VERSION}-${ARCH}" "$TARGET_BIN"
chmod +x "$TARGET_BIN"

echo ">> Installed successfully:"
"$TARGET_BIN" --version
