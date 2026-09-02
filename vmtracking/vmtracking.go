package vmtracking

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/charmbracelet/log"
)

type Tracker struct {
	Logger *log.Logger
	File   *os.File
	Data   []VMDetails
	RWMu   *sync.RWMutex
}

type VMDetails struct {
	VMID   string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`

	CreatedAt time.Time `json:"created_at"`
	StartedAt time.Time `json:"started_at,omitempty"`
	StoppedAt time.Time `json:"stopped_at,omitempty"`

	// Compute
	VCPUCount int   `json:"vcpu_count"`
	MemoryMiB int64 `json:"memory_mib"`

	// Storage
	RootFS string `json:"rootfs"`

	// Networking
	MACAddress string `json:"mac_address"`
	IPAddress  string `json:"ip_address,omitempty"`
	TapDevice  string `json:"tap_device"`
	Bridge     string `json:"bridge"`

	// Firecracker
	SocketPath string `json:"socket_path"`
	PID        int    `json:"pid,omitempty"`
}

func New() (Tracker, error) {
	logger := log.NewWithOptions(os.Stderr, log.Options{
		TimeFormat:   time.Kitchen,
		ReportCaller: true,
		Prefix:       "Init From",
	})

	jsonFile, err := os.OpenFile(os.Getenv("JSON_FILE_PATH"), os.O_CREATE|os.O_RDWR, 0644)
	if err != nil {
		logger.Error("Could not create or get file", "err", err)
		return Tracker{}, err
	}

	return Tracker{
		File:   jsonFile,
		Logger: logger,
		Data:   make([]VMDetails, 0),
		RWMu:   &sync.RWMutex{},
	}, nil
}

func (t *Tracker) writeAll(datas []VMDetails) error {
	if _, err := t.File.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if err := t.File.Truncate(0); err != nil {
		return err
	}
	return json.NewEncoder(t.File).Encode(datas)
}

func (t *Tracker) readAll() ([]VMDetails, error) {
	if _, err := t.File.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	var data []VMDetails
	err := json.NewDecoder(t.File).Decode(&data)
	if err == io.EOF {
		return make([]VMDetails, 0), nil
	}
	return data, err
}

func (t *Tracker) AddVM(data VMDetails) error {
	t.RWMu.Lock()
	defer t.RWMu.Unlock()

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

// get the cached data
func (t *Tracker) GetData() []VMDetails {
	t.RWMu.RLock()
	defer t.RWMu.RUnlock()
	return t.Data
}

// loads data from file into file manually
func (t *Tracker) LoadData() error {
	t.RWMu.Lock()
	defer t.RWMu.Unlock()

	datas, err := t.readAll()
	if err != nil {
		return fmt.Errorf("could not load data from file: %w", err)
	}

	t.Data = datas
	return nil
}

func (t *Tracker) RemoveVM(bridge, vmName string) error {
	t.RWMu.Lock()
	defer t.RWMu.Unlock()

	datas, err := t.readAll()
	if err != nil {
		return fmt.Errorf("could not read data from file: %w", err)
	}

	for index, data := range datas {
		if data.Bridge == bridge && data.VMID == vmName {
			datas = slices.Delete(datas, index, index+1)
			break
		}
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

	if err := t.writeAll(datas); err != nil {
		return fmt.Errorf("could not write updated data to file: %w", err)
	}

	t.Data = datas
	return nil
}

// checks if the vm id is present inside
func (t *Tracker) CheckDBForID(VMID string) (bool, error) {
	t.RWMu.RLock()
	defer t.RWMu.RUnlock()
	datas, err := t.readAll()
	if err != nil {
		return false, err
	}
	for _, data := range datas {
		if data.VMID != VMID {
			return false, nil
		}
	}
	return true, nil
}
