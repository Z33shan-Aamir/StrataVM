package network

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/charmbracelet/log"
	"github.com/vishvananda/netlink"
)

const (
	maxIfNameLen     = 15 // Linux IFNAMSIZ (16) minus NUL terminator
	strataInputChain = "STRATA_INPUT"
)

type Network struct {
	Tenant   string
	Bridge   netlink.Bridge
	Logger   *log.Logger
	BridgeIP string
}

func newLogger() *log.Logger {
	return log.NewWithOptions(os.Stderr, log.Options{
		Prefix:       "Networking",
		TimeFormat:   time.Kitchen,
		ReportCaller: true,
	})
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

// New sets up a Linux bridge named br-<tenant> and assigns brIPAddr to it.
func New(tenant, brIPAddr string) (Network, error) {
	if tenant == "" {
		return Network{}, errors.New("tenant name must not be empty")
	}
	bridgeName := fmt.Sprintf("br-%s", tenant)
	if err := validateIfName(bridgeName); err != nil {
		return Network{}, fmt.Errorf("invalid bridge name: %w", err)
	}
	netObj, err := EnsureBridge(bridgeName, brIPAddr)
	if err != nil {
		return Network{}, err
	}
	netObj.Tenant = tenant
	return netObj, nil
}

// EnsureBridge idempotently creates or reuses a Linux bridge with the given name and CIDR IP.
func EnsureBridge(bridgeName, brIPAddr string) (Network, error) {
	logger := newLogger()

	if err := validateIfName(bridgeName); err != nil {
		return Network{}, fmt.Errorf("invalid bridge name: %w", err)
	}

	addr, err := netlink.ParseAddr(brIPAddr)
	if err != nil {
		return Network{}, fmt.Errorf("could not parse bridge IP %q: %w", brIPAddr, err)
	}

	link, err := netlink.LinkByName(bridgeName)
	created := false
	if err != nil {
		bridge := &netlink.Bridge{
			LinkAttrs: netlink.LinkAttrs{
				Name: bridgeName,
			},
		}
		if addErr := netlink.LinkAdd(bridge); addErr != nil {
			return Network{}, fmt.Errorf("could not add bridge %q: %w", bridgeName, addErr)
		}
		link = bridge
		created = true
	}

	hasAddr := false
	if existingAddrs, listErr := netlink.AddrList(link, netlink.FAMILY_V4); listErr == nil {
		for _, a := range existingAddrs {
			if a.IP.Equal(addr.IP) {
				hasAddr = true
				break
			}
		}
	}

	if !hasAddr {
		if err := netlink.AddrAdd(link, addr); err != nil && !errors.Is(err, syscall.EEXIST) {
			if created {
				_ = netlink.LinkDel(link)
			}
			return Network{}, fmt.Errorf("could not assign IP %q to bridge %q: %w", brIPAddr, bridgeName, err)
		}
	}

	if err := netlink.LinkSetUp(link); err != nil {
		if created {
			_ = netlink.LinkDel(link)
		}
		return Network{}, fmt.Errorf("could not bring up bridge %q: %w", bridgeName, err)
	}

	if refreshed, refreshErr := netlink.LinkByName(bridgeName); refreshErr == nil {
		link = refreshed
	}

	return Network{
		Tenant:   bridgeName,
		Bridge:   netlink.Bridge{LinkAttrs: *link.Attrs()},
		Logger:   logger,
		BridgeIP: addr.IP.String(),
	}, nil
}

func (n *Network) CreateTapDevice(tapDevice string) error {
	if err := validateIfName(tapDevice); err != nil {
		return fmt.Errorf("invalid TAP device name: %w", err)
	}
	if n.Logger == nil {
		n.Logger = newLogger()
	}

	// Clean up any orphaned TAP with the same name before creating.
	if existing, err := netlink.LinkByName(tapDevice); err == nil {
		_ = netlink.LinkDel(existing)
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

	// Isolate sibling VM TAP ports at Layer 2 on the shared bridge.
	if err := netlink.LinkSetIsolated(tap, true); err != nil {
		n.Logger.Warn("Could not set bridge port isolation on TAP", "tapDevice", tapDevice, "err", err)
	}

	if err := netlink.LinkSetUp(tap); err != nil {
		_ = netlink.LinkDel(tap)
		return fmt.Errorf("failed to bring up TAP device %q: %w", tapDevice, err)
	}

	n.Logger.Info("Successfully created TAP device", "tapDevice", tapDevice, "bridge", n.Bridge.Name)
	return nil
}

func (n *Network) DeleteTapDevice(tapDevice string) error {
	if err := validateIfName(tapDevice); err != nil {
		return err
	}
	link, err := netlink.LinkByName(tapDevice)
	if err != nil {
		var lnf netlink.LinkNotFoundError
		if errors.As(err, &lnf) || strings.Contains(strings.ToLower(err.Error()), "not found") {
			return nil
		}
		return err
	}
	return netlink.LinkDel(link)
}

func runIptables(args ...string) error {
	cmd := exec.Command("iptables", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("iptables %s failed: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func ensureIptablesRule(table, insertOp, chain string, rule ...string) error {
	base := make([]string, 0, len(rule)+4)
	if table != "" {
		base = append(base, "-t", table)
	}
	checkArgs := append(append([]string{}, base...), "-C", chain)
	checkArgs = append(checkArgs, rule...)
	if err := exec.Command("iptables", checkArgs...).Run(); err == nil {
		return nil
	}

	addArgs := append(append([]string{}, base...), insertOp, chain)
	addArgs = append(addArgs, rule...)
	return runIptables(addArgs...)
}

// ConfigureNATAndFirewall enables IPv4 forwarding, configures outbound NAT MASQUERADE
// for microVMs on bridgeName, blocks VM-to-VM forwarding, and blocks VM-initiated connections
// to host services (allowing only replies to host-initiated requests such as guest-agent :8080).
func ConfigureNATAndFirewall(bridgeName, subnetCIDR string) error {
	if err := validateIfName(bridgeName); err != nil {
		return err
	}
	_, ipNet, err := net.ParseCIDR(subnetCIDR)
	if err != nil {
		return fmt.Errorf("invalid subnet CIDR %q: %w", subnetCIDR, err)
	}
	subnet := ipNet.String()

	if err := os.WriteFile("/proc/sys/net/ipv4/ip_forward", []byte("1\n"), 0644); err != nil {
		return fmt.Errorf("could not enable net.ipv4.ip_forward: %w", err)
	}

	// Outbound NAT (interface-agnostic so Wi-Fi / hotspot switches work seamlessly)
	if err := ensureIptablesRule("nat", "-I", "POSTROUTING", "-s", subnet, "!", "-o", bridgeName, "-j", "MASQUERADE"); err != nil {
		return err
	}

	// Forwarding rules inserted at top of FORWARD chain (above Docker's FORWARD DROP policy)
	if err := ensureIptablesRule("filter", "-I", "FORWARD", "-o", bridgeName, "-m", "conntrack", "--ctstate", "RELATED,ESTABLISHED", "-j", "ACCEPT"); err != nil {
		return err
	}
	if err := ensureIptablesRule("filter", "-I", "FORWARD", "-i", bridgeName, "!", "-o", bridgeName, "-j", "ACCEPT"); err != nil {
		return err
	}
	if err := ensureIptablesRule("filter", "-I", "FORWARD", "-i", bridgeName, "-o", bridgeName, "-j", "DROP"); err != nil {
		return err
	}

	// Dedicated INPUT subchain so microVMs cannot access host ports (:8090, :5173, :22, DBs)
	_ = exec.Command("iptables", "-N", strataInputChain).Run()
	if err := runIptables("-F", strataInputChain); err != nil {
		return err
	}
	if err := runIptables("-A", strataInputChain, "-m", "conntrack", "--ctstate", "RELATED,ESTABLISHED", "-j", "ACCEPT"); err != nil {
		return err
	}
	if err := runIptables("-A", strataInputChain, "-p", "icmp", "-j", "ACCEPT"); err != nil {
		return err
	}
	if err := runIptables("-A", strataInputChain, "-j", "DROP"); err != nil {
		return err
	}
	if err := ensureIptablesRule("filter", "-I", "INPUT", "-i", bridgeName, "-j", strataInputChain); err != nil {
		return err
	}

	return nil
}

// SetVMInternetAccess dynamically permits or blocks outbound forwarding for a single microVM IP.
func SetVMInternetAccess(vmIP string, allow bool) error {
	parsed := net.ParseIP(vmIP)
	if parsed == nil || parsed.To4() == nil {
		return fmt.Errorf("invalid IPv4 address %q", vmIP)
	}
	cidr := parsed.To4().String() + "/32"

	if allow {
		for {
			if err := exec.Command("iptables", "-D", "FORWARD", "-s", cidr, "-j", "DROP").Run(); err != nil {
				break
			}
		}
		return nil
	}

	return ensureIptablesRule("filter", "-I", "FORWARD", "-s", cidr, "-j", "DROP")
}
