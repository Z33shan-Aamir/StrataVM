package vmtracking

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func newTestTracker(t *testing.T) *Tracker {
	t.Helper()
	path := filepath.Join(t.TempDir(), "vms.json")
	t.Setenv("JSON_FILE_PATH", path)
	tracker, err := New()
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}
	t.Cleanup(func() {
		_ = tracker.Close()
	})
	return &tracker
}

func TestNewMissingEnvVar(t *testing.T) {
	t.Setenv("JSON_FILE_PATH", "")
	if _, err := New(); err == nil {
		t.Fatal("expected error when JSON_FILE_PATH is empty")
	}
}

func TestCheckDBForIDAndCRUD(t *testing.T) {
	tr := newTestTracker(t)

	// Empty DB must return false
	exists, err := tr.CheckDBForID("vm-1")
	if err != nil || exists {
		t.Fatalf("expected (false, nil) on empty DB, got (%v, %v)", exists, err)
	}

	vm1 := VMDetails{VMID: "vm-1", Name: "first", Bridge: "br-alice", CreatedAt: time.Now().UTC()}
	vm2 := VMDetails{VMID: "vm-2", Name: "second", Bridge: "br-alice", CreatedAt: time.Now().UTC()}

	if err := tr.AddVM(vm1); err != nil {
		t.Fatalf("AddVM(vm1) failed: %v", err)
	}
	if err := tr.AddVM(vm2); err != nil {
		t.Fatalf("AddVM(vm2) failed: %v", err)
	}

	// Verify omitzero omits zero StartedAt/StoppedAt
	raw, err := os.ReadFile(tr.FilePath)
	if err != nil {
		t.Fatalf("ReadFile failed: %v", err)
	}
	if strings.Contains(string(raw), "started_at") || strings.Contains(string(raw), "stopped_at") {
		t.Fatalf("expected zero timestamps to be omitted, got: %s", string(raw))
	}

	// Both IDs must be found; unknown ID must return false
	for _, id := range []string{"vm-1", "vm-2"} {
		ok, err := tr.CheckDBForID(id)
		if err != nil || !ok {
			t.Fatalf("expected %s to exist, got (%v, %v)", id, ok, err)
		}
	}
	ok, err := tr.CheckDBForID("vm-999")
	if err != nil || ok {
		t.Fatalf("expected vm-999 not to exist, got (%v, %v)", ok, err)
	}

	// GetData must return a defensive copy
	snap := tr.GetData()
	snap[0].VMID = "mutated"
	if tr.GetData()[0].VMID != "vm-1" {
		t.Fatal("GetData returned aliased internal slice")
	}

	// RemoveVM not found must return ErrVMNotFound
	if err := tr.RemoveVM("br-alice", "does-not-exist"); !errors.Is(err, ErrVMNotFound) {
		t.Fatalf("expected ErrVMNotFound, got %v", err)
	}

	// RemoveVM existing
	if err := tr.RemoveVM("br-alice", "vm-1"); err != nil {
		t.Fatalf("RemoveVM(vm-1) failed: %v", err)
	}
	ok, err = tr.CheckDBForID("vm-1")
	if err != nil || ok {
		t.Fatalf("expected vm-1 to be removed, got (%v, %v)", ok, err)
	}
}

func TestTrackerConcurrentCheckDBForID(t *testing.T) {
	tr := newTestTracker(t)
	if err := tr.AddVM(VMDetails{VMID: "vm-1", Bridge: "br-test"}); err != nil {
		t.Fatalf("AddVM failed: %v", err)
	}

	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := tr.CheckDBForID("vm-1")
			if err != nil || !ok {
				t.Errorf("concurrent CheckDBForID failed: ok=%v err=%v", ok, err)
			}
		}()
	}
	wg.Wait()
}
