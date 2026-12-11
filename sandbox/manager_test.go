package sandbox

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGenerateShortHexAndTapLength(t *testing.T) {
	seen := make(map[string]bool)
	for range 50 {
		h, err := generateShortHex()
		if err != nil {
			t.Fatalf("generateShortHex failed: %v", err)
		}
		if len(h) != 8 {
			t.Fatalf("expected 8 hex chars, got %q", h)
		}
		tap := "tap-" + h
		if len(tap) > 15 {
			t.Fatalf("TAP name %q exceeds 15-byte IFNAMSIZ limit", tap)
		}
		if seen[h] {
			t.Fatalf("duplicate short hex generated: %s", h)
		}
		seen[h] = true
	}
}

func TestMacFromIPDeterministic(t *testing.T) {
	mac, err := macFromIP("172.16.0.2")
	if err != nil {
		t.Fatalf("macFromIP failed: %v", err)
	}
	if mac != "06:00:ac:10:00:02" {
		t.Fatalf("expected 06:00:ac:10:00:02, got %s", mac)
	}

	if _, err := macFromIP("not-an-ip"); err == nil {
		t.Fatal("expected error for invalid IP")
	}
}

func TestCloneRootFS(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "base.ext4")
	dst := filepath.Join(dir, "clone.ext4")

	if err := os.WriteFile(src, []byte("ext4-dummy-content"), 0644); err != nil {
		t.Fatalf("write base failed: %v", err)
	}
	if err := cloneRootFS(src, dst); err != nil {
		t.Fatalf("cloneRootFS failed: %v", err)
	}

	// Mutating clone must not mutate base
	if err := os.WriteFile(dst, []byte("wiped-by-rm-rf"), 0644); err != nil {
		t.Fatalf("mutate clone failed: %v", err)
	}
	baseData, err := os.ReadFile(src)
	if err != nil || string(baseData) != "ext4-dummy-content" {
		t.Fatalf("base image was corrupted: %q, err=%v", string(baseData), err)
	}
}
