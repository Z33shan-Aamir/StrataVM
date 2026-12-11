package vmtracking

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/charmbracelet/log"
)

var ErrVMNotFound = errors.New("vm not found")

type Tracker struct {
	Logger   *log.Logger
	FilePath string
	lockFile *os.File
	Data     []VMDetails
	RWMu     *sync.RWMutex
}

type VMDetails struct {
	VMID     string `json:"id"`
	Name     string `json:"name"`
	TenantID string `json:"tenant_id,omitempty"`
	Status   string `json:"status"`

	CreatedAt time.Time `json:"created_at"`
	StartedAt time.Time `json:"started_at,omitzero"`
	StoppedAt time.Time `json:"stopped_at,omitzero"`
	ExpiresAt time.Time `json:"expires_at,omitzero"`

	BootTimeMs int64 `json:"boot_time_ms,omitempty"`

	// Compute
	VCPUCount int   `json:"vcpu_count"`
	MemoryMiB int64 `json:"memory_mib"`

	// Storage
	RootFS string `json:"rootfs"`

	// Networking
	MACAddress    string `json:"mac_address"`
	IPAddress     string `json:"ip_address,omitempty"`
	TapDevice     string `json:"tap_device"`
	Bridge        string `json:"bridge"`
	AllowInternet bool   `json:"allow_internet"`

	// Firecracker
	SocketPath string `json:"socket_path"`
	PID        int    `json:"pid,omitempty"`
}

func New() (Tracker, error) {
	logger := log.NewWithOptions(os.Stderr, log.Options{
		TimeFormat:   time.Kitchen,
		ReportCaller: true,
		Prefix:       "VMTracker",
	})

	filePath := os.Getenv("JSON_FILE_PATH")
	if filePath == "" {
		return Tracker{}, errors.New("JSON_FILE_PATH environment variable is not set")
	}

	dir := filepath.Dir(filePath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		logger.Error("Could not create tracking directory", "dir", dir, "err", err)
		return Tracker{}, fmt.Errorf("could not create tracking directory: %w", err)
	}

	// Ensure the backing JSON file exists.
	f, err := os.OpenFile(filePath, os.O_CREATE|os.O_RDWR, 0644)
	if err != nil {
		logger.Error("Could not create or open file", "path", filePath, "err", err)
		return Tracker{}, err
	}
	if err := f.Close(); err != nil {
		return Tracker{}, err
	}

	lockFile, err := os.OpenFile(filePath+".lock", os.O_CREATE|os.O_RDWR, 0644)
	if err != nil {
		logger.Error("Could not open lock file", "err", err)
		return Tracker{}, err
	}

	t := Tracker{
		FilePath: filePath,
		lockFile: lockFile,
		Logger:   logger,
		Data:     make([]VMDetails, 0),
		RWMu:     &sync.RWMutex{},
	}

	if err := t.LoadData(); err != nil {
		_ = lockFile.Close()
		return Tracker{}, err
	}

	return t, nil
}

func (t *Tracker) Close() error {
	if t.lockFile == nil {
		return nil
	}
	return t.lockFile.Close()
}

func (t *Tracker) lockFileAccess(exclusive bool) (func(), error) {
	if t.lockFile == nil {
		return func() {}, nil
	}
	how := syscall.LOCK_SH
	if exclusive {
		how = syscall.LOCK_EX
	}
	if err := syscall.Flock(int(t.lockFile.Fd()), how); err != nil {
		return nil, fmt.Errorf("could not acquire file lock: %w", err)
	}
	return func() {
		_ = syscall.Flock(int(t.lockFile.Fd()), syscall.LOCK_UN)
	}, nil
}

func (t *Tracker) writeAll(datas []VMDetails) error {
	if datas == nil {
		datas = make([]VMDetails, 0)
	}

	dir := filepath.Dir(t.FilePath)
	tmpFile, err := os.CreateTemp(dir, ".vms-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := json.NewEncoder(tmpFile).Encode(datas); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpPath, 0644); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, t.FilePath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func (t *Tracker) readAll() ([]VMDetails, error) {
	raw, err := os.ReadFile(t.FilePath)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return make([]VMDetails, 0), nil
	}
	var data []VMDetails
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	if data == nil {
		return make([]VMDetails, 0), nil
	}
	return data, nil
}

func (t *Tracker) AddVM(data VMDetails) error {
	t.RWMu.Lock()
	defer t.RWMu.Unlock()

	unlock, err := t.lockFileAccess(true)
	if err != nil {
		return err
	}
	defer unlock()

	datas, err := t.readAll()
	if err != nil {
		return fmt.Errorf("could not read data from file: %w", err)
	}

	datas = append(datas, data)

	if err := t.writeAll(datas); err != nil {
		return fmt.Errorf("could not write data to file: %w", err)
	}

	t.Data = datas
	return nil
}

// GetData returns a copy of the cached VM list.
func (t *Tracker) GetData() []VMDetails {
	t.RWMu.RLock()
	defer t.RWMu.RUnlock()
	return slices.Clone(t.Data)
}

// LoadData loads VM data from the backing JSON file into memory.
func (t *Tracker) LoadData() error {
	t.RWMu.Lock()
	defer t.RWMu.Unlock()

	unlock, err := t.lockFileAccess(false)
	if err != nil {
		return err
	}
	defer unlock()

	datas, err := t.readAll()
	if err != nil {
		return fmt.Errorf("could not load data from file: %w", err)
	}

	t.Data = datas
	return nil
}

func (t *Tracker) RemoveVM(bridge, vmID string) error {
	t.RWMu.Lock()
	defer t.RWMu.Unlock()

	unlock, err := t.lockFileAccess(true)
	if err != nil {
		return err
	}
	defer unlock()

	datas, err := t.readAll()
	if err != nil {
		return fmt.Errorf("could not read data from file: %w", err)
	}

	found := false
	for index, data := range datas {
		if data.Bridge == bridge && data.VMID == vmID {
			datas = slices.Delete(datas, index, index+1)
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("%w: bridge=%s id=%s", ErrVMNotFound, bridge, vmID)
	}

	if err := t.writeAll(datas); err != nil {
		return fmt.Errorf("could not write updated data to file: %w", err)
	}

	t.Data = datas
	return nil
}

func (t *Tracker) UpdateData(datas []VMDetails) error {
	t.RWMu.Lock()
	defer t.RWMu.Unlock()

	unlock, err := t.lockFileAccess(true)
	if err != nil {
		return err
	}
	defer unlock()

	if datas == nil {
		datas = make([]VMDetails, 0)
	}

	if err := t.writeAll(datas); err != nil {
		return fmt.Errorf("could not write updated data to file: %w", err)
	}

	t.Data = slices.Clone(datas)
	return nil
}

// CheckDBForID reports whether a VM with the given VMID exists in the JSON file.
func (t *Tracker) CheckDBForID(vmID string) (bool, error) {
	t.RWMu.RLock()
	defer t.RWMu.RUnlock()

	unlock, err := t.lockFileAccess(false)
	if err != nil {
		return false, err
	}
	defer unlock()

	datas, err := t.readAll()
	if err != nil {
		return false, err
	}
	for _, data := range datas {
		if data.VMID == vmID {
			return true, nil
		}
	}
	return false, nil
}
