package helpers

import (
	"errors"
	"net"
)

type IPPool struct {
	Subnet  string          `json:"subnet"`  // "10.0.0.0/24"
	Gateway string          `json:"gateway"` // "10.0.0.1"
	Used    map[string]bool `json:"used"`
}

func (p *IPPool) Allocate() (string, error) {
	_, network, _ := net.ParseCIDR(p.Subnet)
	ip := cloneIP(network.IP)
	for inc(ip); network.Contains(ip); inc(ip) {
		s := ip.String()
		if s == p.Gateway {
			continue
		}
		if !p.Used[s] {
			p.Used[s] = true
			return s, nil
		}
	}
	return "", errors.New("pool exhausted")
}

func inc(ip net.IP) {
	for i := len(ip) - 1; i >= 0; i-- {
		ip[i]++
		if ip[i] != 0 {
			break
		}
	}
}
func cloneIP(ip net.IP) net.IP {
	clone := make(net.IP, len(ip))
	copy(clone, ip)
	return clone
}
