#!/bin/bash
set -euo pipefail

# Configuration and Parameter Checks
IMAGE=${1:-}
OUTPUT_FILE=${2:-}
SIZE_MB=${3:-}

if [ -z "$IMAGE" ] || [ -z "$OUTPUT_FILE" ] || [ -z "$SIZE_MB" ]; then
    echo "Error: Missing arguments!"
    echo "Usage: sudo $0 <docker-image> <output-file-path> <size-in-mb>"
    echo "Example: sudo $0 crccheck/hello-world rootfs.ext4 50"
    exit 1
fi

if ! [[ "$SIZE_MB" =~ ^[1-9][0-9]*$ ]]; then
    echo "Error: <size-in-mb> must be a positive integer (got '$SIZE_MB')."
    exit 1
fi

# Ensure the script is run with sudo (mounting requires root privileges)
if [ "$EUID" -ne 0 ]; then
    echo "Error: This script must be run as root (use sudo)."
    exit 1
fi

MOUNT_DIR=""
CONTAINER_ID=""

cleanup() {
    if [ -n "$CONTAINER_ID" ]; then
        docker rm -f "$CONTAINER_ID" > /dev/null 2>&1 || true
    fi
    if [ -n "$MOUNT_DIR" ]; then
        if mountpoint -q "$MOUNT_DIR"; then
            umount "$MOUNT_DIR" || true
        fi
        rm -rf "$MOUNT_DIR" || true
    fi
}
trap cleanup EXIT

echo ">> Step 1: Parsing docker inspect for startup command, env, and workdir..."
INSPECT_JSON=$(docker inspect "$IMAGE")
# Combine Entrypoint and Cmd using Docker's semantics, safely handling nulls.
RUN_CMD=$(echo "$INSPECT_JSON" | jq -r '((.[0].Config.Entrypoint // []) + (.[0].Config.Cmd // [])) | map(@sh) | join(" ")')
if [ -z "$RUN_CMD" ]; then
    echo "Error: Docker image '$IMAGE' has neither Entrypoint nor Cmd configured."
    exit 1
fi

ENV_EXPORTS=$(echo "$INSPECT_JSON" | jq -r '(.[0].Config.Env // [])[] | "export " + @sh')
WORKDIR_CMD=$(echo "$INSPECT_JSON" | jq -r 'if (.[0].Config.WorkingDir // "") != "" then "cd " + (.[0].Config.WorkingDir | @sh) else "" end')

echo "Safely escaped command: $RUN_CMD"

echo ">> Step 2: Allocating empty $SIZE_MB MB block file and formatting as ext4..."
dd if=/dev/zero of="$OUTPUT_FILE" bs=1M count="$SIZE_MB" status=none
mkfs.ext4 -F "$OUTPUT_FILE" > /dev/null

echo ">> Step 3: Mounting empty filesystem and exporting Docker data..."
MOUNT_DIR=$(mktemp -d /tmp/rootfs_mount.XXXXXX)
mount -o loop "$OUTPUT_FILE" "$MOUNT_DIR"

# Create a temporary container instance to export its files
CONTAINER_ID=$(docker create "$IMAGE")
docker export "$CONTAINER_ID" | tar -x -C "$MOUNT_DIR"
docker rm "$CONTAINER_ID" > /dev/null
CONTAINER_ID=""

echo ">> Step 4: Injecting DNS config and custom /sbin/init bootstrap shell script..."
mkdir -p "$MOUNT_DIR/sbin" "$MOUNT_DIR/etc" "$MOUNT_DIR/proc" "$MOUNT_DIR/sys"
rm -f "$MOUNT_DIR/etc/resolv.conf"
printf "nameserver 8.8.8.8\nnameserver 1.1.1.1\n" > "$MOUNT_DIR/etc/resolv.conf"
rm -f "$MOUNT_DIR/sbin/init"
cat << EOF > "$MOUNT_DIR/sbin/init"
#!/bin/sh
# Mount essential Linux virtual file systems
mount -t proc proc /proc
mount -t sysfs sysfs /sys

# Bring up loopback and eth0 interfaces inside the VM if ip is available
if command -v ip >/dev/null 2>&1; then
    ip link set lo up || true
    ip link set eth0 up || true
fi

# Export container environment variables
${ENV_EXPORTS}
${WORKDIR_CMD}

echo "============================================="
echo "  Welcome to your Firecracker Engine MicroVM  "
echo "============================================="
echo "Launching container application safely..."

# Replace PID 1 with the isolated, cleanly escaped command structure
exec $RUN_CMD
EOF

chmod +x "$MOUNT_DIR/sbin/init"

echo ">> Step 5: Unmounting safely and cleaning up host hooks..."
umount "$MOUNT_DIR"
rm -rf "$MOUNT_DIR"
MOUNT_DIR=""

echo ">> Success! File generated at: $OUTPUT_FILE"
