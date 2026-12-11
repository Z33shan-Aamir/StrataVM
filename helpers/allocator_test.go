package helpers

import (
	"sync"
	"testing"
)

func TestIPPoolAllocateSkipsNetworkGatewayBroadcast(t *testing.T) {
	// 10.0.0.0/30 has addresses: .0 (network), .1 (gateway), .2 (usable), .3 (broadcast)
	pool := &IPPool{
		Subnet:  "10.0.0.0/30",
		Gateway: "10.0.0.1",
	}

	ip, err := pool.Allocate()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ip != "10.0.0.2" {
		t.Fatalf("expected 10.0.0.2, got %s", ip)
	}

	// Next allocation must NOT return broadcast 10.0.0.3
	if got, err := pool.Allocate(); err == nil {
		t.Fatalf("expected pool exhaustion, got %s", got)
	}

	// Releasing allows reallocation
	pool.Release("10.0.0.2")
	ip, err = pool.Allocate()
	if err != nil || ip != "10.0.0.2" {
		t.Fatalf("expected 10.0.0.2 after release, got %q, err=%v", ip, err)
	}
}

func TestIPPoolInvalidSubnet(t *testing.T) {
	pool := &IPPool{Subnet: "not-a-cidr"}
	if _, err := pool.Allocate(); err == nil {
		t.Fatal("expected error for invalid subnet, got nil")
	}
}

func TestIPPoolGatewayWithCIDRSuffix(t *testing.T) {
	pool := &IPPool{
		Subnet:  "172.16.0.1/16",
		Gateway: "172.16.0.1/16",
	}
	ip, err := pool.Allocate()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ip != "172.16.0.2" {
		t.Fatalf("expected 172.16.0.2 (skipping 172.16.0.1 gateway), got %s", ip)
	}
}

func TestIPPoolConcurrentAllocate(t *testing.T) {
	pool := &IPPool{
		Subnet:  "192.168.10.0/26", // 62 usable IPs minus 1 gateway = 61
		Gateway: "192.168.10.1",
	}

	var wg sync.WaitGroup
	results := make(chan string, 61)
	for range 61 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ip, err := pool.Allocate()
			if err != nil {
				t.Errorf("unexpected allocation error: %v", err)
				return
			}
			results <- ip
		}()
	}
	wg.Wait()
	close(results)

	seen := make(map[string]bool)
	for ip := range results {
		if seen[ip] {
			t.Fatalf("duplicate IP allocated: %s", ip)
		}
		if ip == "192.168.10.0" || ip == "192.168.10.1" || ip == "192.168.10.63" {
			t.Fatalf("reserved IP allocated: %s", ip)
		}
		seen[ip] = true
	}
	if len(seen) != 61 {
		t.Fatalf("expected 61 unique IPs, got %d", len(seen))
	}
}
