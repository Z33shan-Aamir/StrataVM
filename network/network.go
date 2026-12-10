package network

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/charmbracelet/log"
	"github.com/vishvananda/netlink"
)

const maxIfNameLen = 15 // Linux IFNAMSIZ (16) minus NUL terminator

type Network struct {
	Tenant   string
	Bridge   netlink.Bridge
	Logger   *log.Logger
	BridgeIP string
}

func validateIfName(name string) error {
	if name == "" {
		return errors.New("interface name must not be empty")
	}
	if len(name) > maxIfNameLen {
		return fmt.Errorf("interface name %q exceeds maximum length of %d bytes", name, maxIfNameLen)
	}
	if strings.ContainsAny(name, " \t\n\r/") {
		return fmt.Errorf("interface name %q contains invalid characters", name)
	}
	return nil
}

// New sets up a Linux bridge for the tenant and assigns brIPAddr to it.
// Recommended netmask is /16.
func New(tenant, brIPAddr string) (Network, error) {
	logger := log.NewWithOptions(os.Stderr, log.Options{
		Prefix:       "Networking",
		TimeFormat:   time.Kitchen,
		ReportCaller: true,
	})

	if tenant == "" {
		return Network{}, errors.New("tenant name must not be empty")
	}
	bridgeName := fmt.Sprintf("br-%s", tenant)
	if err := validateIfName(bridgeName); err != nil {
		return Network{}, fmt.Errorf("invalid bridge name: %w", err)
	}

	addr, err := netlink.ParseAddr(brIPAddr)
	if err != nil {
		return Network{}, fmt.Errorf("could not parse bridge IP %q: %w", brIPAddr, err)
	}

	bridge := &netlink.Bridge{
		LinkAttrs: netlink.LinkAttrs{
			Name: bridgeName,
		},
	}

	if err := netlink.LinkAdd(bridge); err != nil {
		return Network{}, fmt.Errorf("could not add bridge %q: %w", bridgeName, err)
	}

	if err := netlink.AddrAdd(bridge, addr); err != nil {
		_ = netlink.LinkDel(bridge)
		return Network{}, fmt.Errorf("could not assign IP %q to bridge %q: %w", brIPAddr, bridgeName, err)
	}

	if err := netlink.LinkSetUp(bridge); err != nil {
		_ = netlink.LinkDel(bridge)
		return Network{}, fmt.Errorf("could not bring up bridge %q: %w", bridgeName, err)
	}

	return Network{
		Tenant:   tenant,
		Bridge:   *bridge,
		Logger:   logger,
		BridgeIP: addr.IP.String(),
	}, nil
}

func (n *Network) CreateTapDevice(tapDevice string) error {
	if err := validateIfName(tapDevice); err != nil {
		return fmt.Errorf("invalid TAP device name: %w", err)
	}

	tap := &netlink.Tuntap{
		LinkAttrs: netlink.LinkAttrs{
			Name: tapDevice,
		},
		Mode: netlink.TUNTAP_MODE_TAP,
	}

	n.Logger.Info("Creating TAP device", "tapDevice", tapDevice)
	if err := netlink.LinkAdd(tap); err != nil {
		return fmt.Errorf("failed to create TAP device %q: %w", tapDevice, err)
	}

	if err := netlink.LinkSetMaster(tap, &n.Bridge); err != nil {
		_ = netlink.LinkDel(tap)
		return fmt.Errorf("failed to attach TAP device %q to bridge %q: %w", tapDevice, n.Bridge.Name, err)
	}

	if err := netlink.LinkSetUp(tap); err != nil {
		_ = netlink.LinkDel(tap)
		return fmt.Errorf("failed to bring up TAP device %q: %w", tapDevice, err)
	}

	n.Logger.Info("Successfully created TAP device", "tapDevice", tapDevice, "bridge", n.Bridge.Name)
	return nil
}
