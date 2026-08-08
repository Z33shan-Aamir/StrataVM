TENANT="$1"
IP_ADDRESS="$2"

sudo ip netns exec "$TENANT" ip link add "br-$TENANT" type bridge
sudo ip netns exec "$TENANT" ip addr add "$IP_ADDRESS" dev "br-$TENANT"
sudo ip netns exec "$TENANT" ip link set "br-$TENANT" up