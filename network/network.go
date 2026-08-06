package network

import (
	"fmt"
	"os"
	"time"

	"github.com/charmbracelet/log"
	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netns"
)

type Network struct {
	tenant string
	bridge netlink.Bridge
	logger *log.Logger
}

// will setup the namespac for the tenant along with the bridge, veth pair
// recomended netmask is 16
func New(tenant, brIPAddr string) (Network, error) {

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
		tenant: tenant,
		bridge: *bridge,
		logger: log.NewWithOptions(os.Stderr, log.Options{
			Prefix:       "Networking",
			TimeFormat:   time.Kitchen,
			ReportCaller: true,
		}),
	}, nil
}

func CreateTapDevice(tapDevice, bridge string) {

	tap, _ := netlink.LinkByName(tapDevice)

	target, _ := netns.GetFromName(namespace)

	netlink.LinkSetNsFd(tap, int(target))
}

func CreateNatRules() {

}
