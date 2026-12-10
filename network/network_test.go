package network

import "testing"

func TestValidateIfNameAndNewValidation(t *testing.T) {
	// Tenant name too long ("br-" + 13 chars = 16 > 15)
	if _, err := New("thirteenchars", "10.0.0.1/24"); err == nil {
		t.Fatal("expected error for bridge name exceeding 15 bytes")
	}

	// Empty tenant
	if _, err := New("", "10.0.0.1/24"); err == nil {
		t.Fatal("expected error for empty tenant name")
	}

	// Invalid IP CIDR must fail before attempting netlink.LinkAdd
	if _, err := New("alice", "not-an-ip"); err == nil {
		t.Fatal("expected error for invalid bridge IP")
	}

	// Invalid TAP device names
	n := &Network{Tenant: "alice"}
	if err := n.CreateTapDevice(""); err == nil {
		t.Fatal("expected error for empty TAP device name")
	}
	if err := n.CreateTapDevice("tap-device-name-too-long"); err == nil {
		t.Fatal("expected error for TAP device name exceeding 15 bytes")
	}
}
