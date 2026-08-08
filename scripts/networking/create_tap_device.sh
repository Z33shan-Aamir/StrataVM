TENANT="$1"
VM_NAME="$2"

sudo ip netns exec "$TENANT" ip tuntap add dev "tap-$VM_NAME" mode tap
sudo ip netns exec "$TENANT" ip link set "tap-$VM_NAME" master "br-$TENANT"
sudo ip netns exec "$TENANT" ip link set "tap-$VM_NAME" up