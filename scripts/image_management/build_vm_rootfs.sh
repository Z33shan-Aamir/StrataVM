#!/bin/bash

# Configuration and Parameter Checks
IMAGE=$1
OUTPUT_FILE=$2
SIZE_MB=$3

if [ -z "$IMAGE" ] || [ -z "$OUTPUT_FILE" ] || [ -z "$SIZE_MB" ]; then
    echo "Error: Missing arguments!"
    echo "Usage: sudo $0 <docker-image> <output-file-path> <size-in-mb>"
    echo "Example: sudo $0 crccheck/hello-world rootfs.ext4 50"
    exit 1
fi

# Ensure the script is run with sudo (mounting requires root privileges)
if [ "$EUID" -ne 0 ]; then
  echo "Error: This script must be run as root (use sudo)."
  exit 1
fi

echo ">> Step 1: Parsing docker inspect to safely escape startup commands..."
# map(@sh) ensures every distinct argument maintains its structural boundaries
RUN_CMD=$(docker inspect "$IMAGE" | jq -r '.[0].Config.Cmd | map(@sh) | join(" ")')

# Fallback to Entrypoint if the image doesn't define a default CMD
if [ -z "$RUN_CMD" ] || [ "$RUN_CMD" == "null" ]; then
    RUN_CMD=$(docker inspect "$IMAGE" | jq -r '.[0].Config.Entrypoint | map(@sh) | join(" ")')
fi

echo "Safely escaped command: $RUN_CMD"

echo ">> Step 2: Allocating empty $SIZE_MB MB block file and formatting as ext4..."
dd if=/dev/zero of="$OUTPUT_FILE" bs=1M count="$SIZE_MB" status=none
mkfs.ext4 -F "$OUTPUT_FILE" > /dev/null

echo ">> Step 3: Mounting empty filesystem and exporting Docker data..."
MOUNT_DIR=$(mktemp -d /tmp/rootfs_mount.XXXXXX)
mount "$OUTPUT_FILE" "$MOUNT_DIR"

# Create a temporary container instance to export its files
CONTAINER_ID=$(docker create "$IMAGE")
docker export "$CONTAINER_ID" | tar -x -C "$MOUNT_DIR"
docker rm "$CONTAINER_ID" > /dev/null

#echo ">> Step 4: Injecting custom /init bootstrap shell script..."
sudo mkdir -p "$MOUNT_DIR/etc/init.d"
cat << EOF > "$MOUNT_DIR/etc/init.d/rcS"
#!/bin/sh
# Mount essential Linux virtual file systems
mount -t proc proc /proc
mount -t sysfs sysfs /sys

# Bring up the loopback interface inside the VM
ip link set eth0 up

# Match the default internal port variable for crccheck/hello-world
export PORT=8000

echo "============================================="
echo "  Welcome to your Firecracker Engine MicroVM  "
echo "============================================="
echo "Launching container application safely..."

# Replace PID 1 with the isolated, cleanly escaped command structure
exec $RUN_CMD
EOF

# Make the init process script executable
chmod +x "$MOUNT_DIR/etc/init.d/rcS" # Make the init process script executable


echo ">> Step 5: Unmounting safely and cleaning up host hooks..."
umount "$MOUNT_DIR"
rm -rf "$MOUNT_DIR"

echo ">> Success! File generated at: $OUTPUT_FILE"
