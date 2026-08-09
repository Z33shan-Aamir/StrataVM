package network

import (
	"fmt"
	"os"
	"time"

	"github.com/charmbracelet/log"
	"github.com/vishvananda/netlink"
)

type Network struct {
	Tenant   string
	Bridge   netlink.Bridge
	Logger   *log.Logger
	BridgeIP string
}

// will setup the namespac for the tenant along with the bridge, veth pair
// recomended netmask is 16
func New(tenant, brIPAddr string) (Network, error) {
	logger := log.NewWithOptions(os.Stderr, log.Options{
		Prefix:       "Networking",
		TimeFormat:   time.Kitchen,
		ReportCaller: true,
	})
	bridge := &netlink.Bridge{
		LinkAttrs: netlink.LinkAttrs{
			Name: fmt.Sprintf("br-%s", tenant),
		},
	}

	if err := netlink.LinkAdd(bridge); err != nil {
		return Network{}, fmt.Errorf("Could not add bridge: '%s'", err)
	}

	addr, err := netlink.ParseAddr(brIPAddr)
	if err != nil {
		return Network{}, fmt.Errorf("Could not Parse ID: '%s'", err)
	}

	// assigning ip to bridge
	netlink.AddrAdd(bridge, addr)
	// starting or making the bridge active
	netlink.LinkSetUp(bridge)
	return Network{
		Tenant:   tenant,
		Bridge:   *bridge,
		Logger:   logger,
		BridgeIP: addr.IP.String(),
	}, nil
}

func (n Network) CreateTapDevice(tapDevice, bridge string) error {

	tap := &netlink.Tuntap{
		LinkAttrs: netlink.LinkAttrs{
			Name: tapDevice,
		},
		Mode: netlink.TUNTAP_MODE_TAP,
	}
	// creating tap
	n.Logger.Info("Creating TAP device: %s...\n", "tapDevice", tapDevice)
	if err := netlink.LinkAdd(tap); err != nil {
		n.Logger.Fatalf("Failed to create TAP device: %v", err)
	}

	// setting tap's master
	n.Logger.Info("Successfully created %s\n", tapDevice)
	if err := netlink.LinkSetMaster(tap, &n.Bridge); err != nil {
		return err
	}

	// starts the tap
	netlink.LinkSetUp(tap)
	return nil
}

func CreateNatRules() {

}
