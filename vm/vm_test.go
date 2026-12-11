package vm

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Z33shan-Aamir/StrataVM/network"
)

func TestValidateVMConfigAndPathTraversal(t *testing.T) {
	t.Setenv("KERNEL_PATH", "/fake/vmlinux")

	badConfigs := []MachineConfig{
		{VMName: "", SocketPath: "/tmp/a.sock", RootFSPath: "/tmp/r.ext4", CPU: 1, Memory: 128},
		{VMName: "../escape", SocketPath: "/tmp/a.sock", RootFSPath: "/tmp/r.ext4", CPU: 1, Memory: 128},
		{VMName: "a/b", SocketPath: "/tmp/a.sock", RootFSPath: "/tmp/r.ext4", CPU: 1, Memory: 128},
		{VMName: "valid", SocketPath: "", RootFSPath: "/tmp/r.ext4", CPU: 1, Memory: 128},
		{VMName: "valid", SocketPath: "/tmp/a.sock", RootFSPath: "", CPU: 1, Memory: 128},
		{VMName: "valid", SocketPath: "/tmp/a.sock", RootFSPath: "/tmp/r.ext4", CPU: 0, Memory: 128},
		{VMName: "valid", SocketPath: "/tmp/a.sock", RootFSPath: "/tmp/r.ext4", CPU: 3, Memory: 128},
		{VMName: "valid", SocketPath: "/tmp/a.sock", RootFSPath: "/tmp/r.ext4", CPU: 64, Memory: 128},
		{VMName: "valid", SocketPath: "/tmp/a.sock", RootFSPath: "/tmp/r.ext4", CPU: 1, Memory: 0},
	}

	for _, cfg := range badConfigs {
		if _, err := New(cfg, network.Network{}, false); err == nil {
			t.Fatalf("expected validation error for config %+v", cfg)
		}
	}
}

func TestRemoveStaleSocketRefusesRegularFile(t *testing.T) {
	regularFile := filepath.Join(t.TempDir(), "not-a-socket")
	if err := os.WriteFile(regularFile, []byte("keep me"), 0644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	if err := removeStaleSocket(regularFile); err == nil {
		t.Fatal("expected error refusing to delete a regular file")
	}
	if _, err := os.Stat(regularFile); err != nil {
		t.Fatalf("regular file should still exist: %v", err)
	}
}
