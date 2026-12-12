#!/bin/bash
set -euo pipefail

# Builds the polyglot base ext4 rootfs image for StrataVM AI Sandboxes
# (Python 3.12 + Node.js + C/C++20 + Go + Bash/curl) and injects the
# static guest-agent binary as PID 1's execution & service daemon.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/../.." && pwd)"
OUTPUT_FILE="${1:-${ROOT_DIR}/data/base-rootfs.ext4}"
SIZE_MB="${2:-1100}"
DOCKER_IMAGE="${DOCKER_IMAGE:-strata-polyglot:latest}"
AGENT_BIN="${ROOT_DIR}/bin/guest-agent"

if ! [[ "$SIZE_MB" =~ ^[1-9][0-9]*$ ]]; then
    echo "Error: <size-in-mb> must be a positive integer (got '$SIZE_MB')."
    exit 1
fi

if [ "$EUID" -ne 0 ]; then
    echo "Error: This script must be run as root (e.g.: sudo $0)"
    exit 1
fi

MOUNT_DIR=""
CONTAINER_ID=""

cleanup() {
    if [ -n "$CONTAINER_ID" ]; then
        docker rm -f "$CONTAINER_ID" >/dev/null 2>&1 || true
    fi
    if [ -n "$MOUNT_DIR" ]; then
        if mountpoint -q "$MOUNT_DIR"; then
            umount "$MOUNT_DIR" || true
        fi
        rm -rf "$MOUNT_DIR" || true
    fi
}
trap cleanup EXIT

mkdir -p "$(dirname "$OUTPUT_FILE")" "${ROOT_DIR}/bin"

# Build guest-agent if Go is available; otherwise reuse pre-built ./bin/guest-agent.
GO_BIN="$(command -v go || true)"
if [ -z "$GO_BIN" ] && [ -n "${SUDO_USER:-}" ]; then
    GO_BIN="$(sudo -u "$SUDO_USER" sh -lc 'command -v go' 2>/dev/null || true)"
fi

if [ -n "$GO_BIN" ]; then
    echo ">> Step 1: Compiling static guest-agent binary..."
    if [ -n "${SUDO_USER:-}" ]; then
        sudo -u "$SUDO_USER" env CGO_ENABLED=0 GOOS=linux GOARCH=amd64 "$GO_BIN" build -ldflags="-s -w" -o "$AGENT_BIN" "${ROOT_DIR}/cmd/guest-agent"
    else
        CGO_ENABLED=0 GOOS=linux GOARCH=amd64 "$GO_BIN" build -ldflags="-s -w" -o "$AGENT_BIN" "${ROOT_DIR}/cmd/guest-agent"
    fi
elif [ ! -x "$AGENT_BIN" ]; then
    echo "Error: 'go' not found under sudo and ${AGENT_BIN} is not pre-built."
    echo "Run: CGO_ENABLED=0 go build -o ./bin/guest-agent ./cmd/guest-agent"
    exit 1
fi

echo ">> Step 2: Building/verifying polyglot Docker image '${DOCKER_IMAGE}'..."
if [ "$DOCKER_IMAGE" = "strata-polyglot:latest" ]; then
    docker build -t "$DOCKER_IMAGE" -f "${SCRIPT_DIR}/Dockerfile.sandbox" "$SCRIPT_DIR"
elif ! docker image inspect "$DOCKER_IMAGE" >/dev/null 2>&1; then
    docker pull "$DOCKER_IMAGE"
fi

echo ">> Step 3: Allocating ${SIZE_MB} MB ext4 filesystem at ${OUTPUT_FILE}..."
dd if=/dev/zero of="$OUTPUT_FILE" bs=1M count="$SIZE_MB" status=none
mkfs.ext4 -F "$OUTPUT_FILE" >/dev/null

echo ">> Step 4: Mounting rootfs and exporting '${DOCKER_IMAGE}'..."
MOUNT_DIR="$(mktemp -d /tmp/strata_ai_rootfs.XXXXXX)"
mount -o loop "$OUTPUT_FILE" "$MOUNT_DIR"

CONTAINER_ID="$(docker create "$DOCKER_IMAGE")"
docker export "$CONTAINER_ID" | tar -x -C "$MOUNT_DIR"
docker rm "$CONTAINER_ID" >/dev/null
CONTAINER_ID=""

echo ">> Step 5: Configuring DNS, /workspace, guest-agent, and /sbin/init..."
mkdir -p \
    "$MOUNT_DIR/sbin" \
    "$MOUNT_DIR/usr/local/bin" \
    "$MOUNT_DIR/etc" \
    "$MOUNT_DIR/proc" \
    "$MOUNT_DIR/sys" \
    "$MOUNT_DIR/dev" \
    "$MOUNT_DIR/tmp" \
    "$MOUNT_DIR/workspace" \
    "$MOUNT_DIR/root/go"

# Configure public DNS resolvers (replacing host systemd-resolved 127.0.0.53 stub)
rm -f "$MOUNT_DIR/etc/resolv.conf"
printf "nameserver 8.8.8.8\nnameserver 1.1.1.1\n" > "$MOUNT_DIR/etc/resolv.conf"

# Install static guest-agent binary
cp "$AGENT_BIN" "$MOUNT_DIR/usr/local/bin/guest-agent"
chmod 755 "$MOUNT_DIR/usr/local/bin/guest-agent"

# Inject /sbin/init bootstrap
rm -f "$MOUNT_DIR/sbin/init"
cat << 'EOF' > "$MOUNT_DIR/sbin/init"
#!/bin/sh
mount -t proc proc /proc
mount -t sysfs sysfs /sys
mount -t devtmpfs devtmpfs /dev 2>/dev/null || true
mkdir -p /dev/pts /dev/shm /tmp /workspace /tmp/go-build
mount -t devpts devpts /dev/pts 2>/dev/null || true
mount -t tmpfs tmpfs /tmp 2>/dev/null || true
mkdir -p /tmp/go-build
chmod 1777 /tmp

hostname strata-sandbox 2>/dev/null || true

if command -v ip >/dev/null 2>&1; then
    ip link set lo up 2>/dev/null || true
    ip link set eth0 up 2>/dev/null || true
elif command -v ifconfig >/dev/null 2>&1; then
    ifconfig lo 127.0.0.1 up 2>/dev/null || true
    ifconfig eth0 up 2>/dev/null || true
fi

export PATH="/usr/local/bin:/usr/local/sbin:/usr/bin:/usr/sbin:/bin:/sbin:/root/go/bin"
export HOME="/root"
export GOPATH="/root/go"
export GOCACHE="/tmp/go-build"
export GOMODCACHE="/root/go/pkg/mod"
export NODE_NO_WARNINGS=1
export PYTHONDONTWRITEBYTECODE=1
export PYTHONUNBUFFERED=1

# Guardrail against fork bombs inside the guest (high enough for gcc/go/node threads)
ulimit -u 512 2>/dev/null || true

cd /workspace
exec /usr/local/bin/guest-agent -addr 0.0.0.0:8080 -workspace /workspace
EOF

chmod 755 "$MOUNT_DIR/sbin/init"

echo ">> Step 6: Unmounting and finalizing permissions..."
umount "$MOUNT_DIR"
rm -rf "$MOUNT_DIR"
MOUNT_DIR=""

if [ -n "${SUDO_USER:-}" ]; then
    chown -R "${SUDO_USER}:${SUDO_USER}" "$(dirname "$OUTPUT_FILE")" || true
fi
chmod 644 "$OUTPUT_FILE"

echo ">> Success! Polyglot AI Sandbox base rootfs created at: ${OUTPUT_FILE}"
