package helpers

import (
	"errors"
	"fmt"
	"net"
	"sync"
)

type IPPool struct {
	Subnet  string          `json:"subnet"`  // "10.0.0.0/24"
	Gateway string          `json:"gateway"` // "10.0.0.1"
	Used    map[string]bool `json:"used"`
	mu      sync.Mutex
}

func (p *IPPool) Allocate() (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	_, network, err := net.ParseCIDR(p.Subnet)
	if err != nil {
		return "", fmt.Errorf("invalid subnet %q: %w", p.Subnet, err)
	}

	if p.Used == nil {
		p.Used = make(map[string]bool)
	}

	gateway := p.Gateway
	if gwIP, _, gwErr := net.ParseCIDR(gateway); gwErr == nil {
		gateway = gwIP.String()
	} else if parsed := net.ParseIP(gateway); parsed != nil {
		gateway = parsed.String()
	}

	baseIP := network.IP
	if v4 := baseIP.To4(); v4 != nil {
		baseIP = v4
	}
	bcast := broadcastIP(network)

	ip := cloneIP(baseIP)
	for inc(ip) && network.Contains(ip) {
		if bcast != nil && ip.Equal(bcast) {
			continue
		}
		s := ip.String()
		if s == gateway {
			continue
		}
		if !p.Used[s] {
			p.Used[s] = true
			return s, nil
		}
	}
	return "", errors.New("pool exhausted")
}

func (p *IPPool) MarkUsed(ip string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.Used == nil {
		p.Used = make(map[string]bool)
	}
	p.Used[ip] = true
}

func (p *IPPool) Release(ip string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.Used, ip)
}

func broadcastIP(n *net.IPNet) net.IP {
	ip := n.IP.To4()
	if ip == nil {
		return nil
	}
	ones, bits := n.Mask.Size()
	if bits-ones < 2 {
		return nil
	}
	mask := n.Mask
	if len(mask) == net.IPv6len {
		mask = mask[12:]
	}
	bcast := make(net.IP, net.IPv4len)
	for i := range ip {
		bcast[i] = ip[i] | ^mask[i]
	}
	return bcast
}

func inc(ip net.IP) bool {
	for i := len(ip) - 1; i >= 0; i-- {
		ip[i]++
		if ip[i] != 0 {
			return true
		}
	}
	return false
}

func cloneIP(ip net.IP) net.IP {
	clone := make(net.IP, len(ip))
	copy(clone, ip)
	return clone
}
