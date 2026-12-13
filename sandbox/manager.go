package sandbox

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Z33shan-Aamir/StrataVM/helpers"
	"github.com/Z33shan-Aamir/StrataVM/network"
	"github.com/Z33shan-Aamir/StrataVM/vm"
	"github.com/Z33shan-Aamir/StrataVM/vmtracking"
	"github.com/charmbracelet/log"
)

var (
	ErrSandboxNotFound = errors.New("sandbox not found")
	ErrCapacityReached = errors.New("maximum concurrent sandboxes reached")
)

const (
	defaultBridgeName = "br-strata"
	defaultBridgeCIDR = "172.16.0.1/16"
	guestAgentPort    = 8080
)

type Config struct {
	BridgeName     string
	BridgeCIDR     string
	DataDir        string
	BaseRootFSPath string
	KernelPath     string
	MaxSandboxes   int
	DefaultTTL     time.Duration
}

type CreateRequest struct {
	Name          string `json:"name,omitempty"`
	TenantID      string `json:"tenant_id,omitempty"`
	CPU           int64  `json:"cpu,omitempty"`
	MemoryMB      int64  `json:"memory_mb,omitempty"`
	TTLSec        int    `json:"ttl_sec,omitempty"`
	AllowInternet *bool  `json:"allow_internet,omitempty"`
}

type SandboxInfo struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	TenantID      string    `json:"tenant_id"`
	Status        string    `json:"status"`
	IPAddress     string    `json:"ip_address"`
	TapDevice     string    `json:"tap_device"`
	Bridge        string    `json:"bridge"`
	CPU           int64     `json:"cpu"`
	MemoryMB      int64     `json:"memory_mib"`
	AllowInternet bool      `json:"allow_internet"`
	BootTimeMs    int64     `json:"boot_time_ms"`
	PID           int       `json:"pid"`
	CreatedAt     time.Time `json:"created_at"`
	LastUsedAt    time.Time `json:"last_used_at"`
	ExpiresAt     time.Time `json:"expires_at"`
	TTLSec        int       `json:"ttl_sec"`
}

type ExecRequest struct {
	Language  string            `json:"language"`
	Code      string            `json:"code"`
	Command   []string          `json:"command,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	WorkDir   string            `json:"workdir,omitempty"`
	TimeoutMs int               `json:"timeout_ms,omitempty"`
}

type ExecResult struct {
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	ExitCode   int    `json:"exit_code"`
	DurationMs int64  `json:"duration_ms"`
	TimedOut   bool   `json:"timed_out"`
}

type RunOnceRequest struct {
	TenantID      string            `json:"tenant_id,omitempty"`
	Language      string            `json:"language"`
	Code          string            `json:"code"`
	Command       []string          `json:"command,omitempty"`
	Env           map[string]string `json:"env,omitempty"`
	TimeoutMs     int               `json:"timeout_ms,omitempty"`
	CPU           int64             `json:"cpu,omitempty"`
	MemoryMB      int64             `json:"memory_mb,omitempty"`
	AllowInternet *bool             `json:"allow_internet,omitempty"`
}

type RunOnceResult struct {
	SandboxID  string `json:"sandbox_id"`
	BootTimeMs int64  `json:"boot_time_ms"`
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	ExitCode   int    `json:"exit_code"`
	DurationMs int64  `json:"duration_ms"`
	TimedOut   bool   `json:"timed_out"`
}

type FileEntry struct {
	Path    string    `json:"path"`
	Size    int64     `json:"size"`
	IsDir   bool      `json:"is_dir"`
	ModTime time.Time `json:"mod_time"`
}

type FileContent struct {
	Path     string `json:"path"`
	Content  string `json:"content,omitempty"`
	Base64   string `json:"base64,omitempty"`
	IsBinary bool   `json:"is_binary"`
	Size     int64  `json:"size"`
}

type WriteFileRequest struct {
	Path    string `json:"path"`
	Content string `json:"content,omitempty"`
	Base64  string `json:"base64,omitempty"`
}

type EngineEvent struct {
	Timestamp time.Time      `json:"timestamp"`
	Type      string         `json:"type"`
	SandboxID string         `json:"sandbox_id,omitempty"`
	Message   string         `json:"message"`
	Meta      map[string]any `json:"meta,omitempty"`
}

type StartServiceRequest struct {
	Name     string            `json:"name"`
	Port     int               `json:"port"`
	Language string            `json:"language"`
	Code     string            `json:"code"`
	Command  []string          `json:"command,omitempty"`
	Env      map[string]string `json:"env,omitempty"`
	WorkDir  string            `json:"workdir,omitempty"`
}

type ServiceInfo struct {
	Name       string    `json:"name"`
	Port       int       `json:"port"`
	PID        int       `json:"pid"`
	Status     string    `json:"status"`
	ExitCode   int       `json:"exit_code,omitempty"`
	StartedAt  time.Time `json:"started_at"`
	Logs       string    `json:"logs"`
	PreviewURL string    `json:"preview_url,omitempty"`
}

type HealthStatus struct {
	Status          string `json:"status"`
	ActiveSandboxes int    `json:"active_sandboxes"`
	MaxSandboxes    int    `json:"max_sandboxes"`
	Bridge          string `json:"bridge"`
	Subnet          string `json:"subnet"`
	KVMAvailable    bool   `json:"kvm_available"`
	RootFSReady     bool   `json:"rootfs_ready"`
	KernelReady     bool   `json:"kernel_ready"`
}

type ImportResult struct {
	ImportedFiles int   `json:"imported_files"`
	Bytes         int64 `json:"bytes"`
}

type Service interface {
	Health() HealthStatus
	Create(ctx context.Context, req CreateRequest) (*SandboxInfo, error)
	Get(id string) (*SandboxInfo, error)
	SandboxIP(id string) (string, error)
	List(tenantID string) []SandboxInfo
	Exec(ctx context.Context, id string, req ExecRequest) (*ExecResult, error)
	RunOnce(ctx context.Context, req RunOnceRequest) (*RunOnceResult, error)
	SetInternet(id string, allow bool) (*SandboxInfo, error)
	ListFiles(ctx context.Context, id string) ([]FileEntry, error)
	ReadFile(ctx context.Context, id, relPath string) (*FileContent, error)
	WriteFile(ctx context.Context, id string, req WriteFileRequest) error
	DeleteFile(ctx context.Context, id, relPath string) error
	ExportWorkspace(ctx context.Context, id string) ([]byte, error)
	ImportWorkspace(ctx context.Context, id string, archive io.Reader) (*ImportResult, error)
	StartService(ctx context.Context, id string, req StartServiceRequest) (*ServiceInfo, error)
	ListServices(ctx context.Context, id string) ([]ServiceInfo, error)
	StopService(ctx context.Context, id, name string) error
	SubscribeEvents() (<-chan EngineEvent, func())
	Destroy(id string) error
	DestroyAll() int
	Shutdown() error
}

type managedSandbox struct {
	mu         sync.Mutex
	info       SandboxInfo
	vmInstance vm.VM
	rootfsPath string
	socketPath string
	activeOps  int
}

type Manager struct {
	cfg        Config
	gatewayIP  string
	subnetMask string
	net        network.Network
	ipPool     *helpers.IPPool
	tracker    *vmtracking.Tracker
	logger     *log.Logger
	httpClient *http.Client
	healthCli  *http.Client

	mu        sync.RWMutex
	sandboxes map[string]*managedSandbox

	evMu        sync.RWMutex
	subscribers map[chan EngineEvent]struct{}

	stopCh   chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup
}

func ConfigFromEnv() Config {
	dataDir := os.Getenv("DATA_DIR")
	if dataDir == "" {
		dataDir = "./data"
	}
	baseRootFS := os.Getenv("BASE_ROOTFS_PATH")
	if baseRootFS == "" {
		baseRootFS = filepath.Join(dataDir, "base-rootfs.ext4")
	}
	kernelPath := os.Getenv("KERNEL_PATH")
	if kernelPath == "" {
		kernelPath = "./assets/kernel/vmlinux"
	}
	maxSB := 10
	if raw := os.Getenv("MAX_SANDBOXES"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			maxSB = n
		}
	}
	return Config{
		BridgeName:     defaultBridgeName,
		BridgeCIDR:     defaultBridgeCIDR,
		DataDir:        dataDir,
		BaseRootFSPath: baseRootFS,
		KernelPath:     kernelPath,
		MaxSandboxes:   maxSB,
		DefaultTTL:     10 * time.Minute,
	}
}

func NewManager(cfg Config) (*Manager, error) {
	logger := log.NewWithOptions(os.Stderr, log.Options{
		TimeFormat:   time.Kitchen,
		Prefix:       "SandboxMgr",
		ReportCaller: true,
	})

	if cfg.BridgeName == "" {
		cfg.BridgeName = defaultBridgeName
	}
	if cfg.BridgeCIDR == "" {
		cfg.BridgeCIDR = defaultBridgeCIDR
	}
	if cfg.DataDir == "" {
		cfg.DataDir = "./data"
	}
	if cfg.MaxSandboxes <= 0 {
		cfg.MaxSandboxes = 10
	}
	if cfg.DefaultTTL <= 0 {
		cfg.DefaultTTL = 10 * time.Minute
	}

	var err error
	if cfg.DataDir, err = filepath.Abs(cfg.DataDir); err != nil {
		return nil, fmt.Errorf("resolve data dir: %w", err)
	}
	if cfg.BaseRootFSPath == "" {
		cfg.BaseRootFSPath = filepath.Join(cfg.DataDir, "base-rootfs.ext4")
	}
	if cfg.BaseRootFSPath, err = filepath.Abs(cfg.BaseRootFSPath); err != nil {
		return nil, fmt.Errorf("resolve base rootfs path: %w", err)
	}
	if cfg.KernelPath == "" {
		cfg.KernelPath = "./assets/kernel/vmlinux"
	}
	if cfg.KernelPath, err = filepath.Abs(cfg.KernelPath); err != nil {
		return nil, fmt.Errorf("resolve kernel path: %w", err)
	}
	_ = os.Setenv("KERNEL_PATH", cfg.KernelPath)
	if os.Getenv("JSON_FILE_PATH") == "" {
		_ = os.Setenv("JSON_FILE_PATH", filepath.Join(cfg.DataDir, "vms.json"))
	}

	for _, sub := range []string{"sandboxes", "sockets"} {
		if mkErr := os.MkdirAll(filepath.Join(cfg.DataDir, sub), 0755); mkErr != nil {
			return nil, fmt.Errorf("create %s directory: %w", sub, mkErr)
		}
	}

	gwIP, ipNet, err := net.ParseCIDR(cfg.BridgeCIDR)
	if err != nil {
		return nil, fmt.Errorf("invalid bridge CIDR %q: %w", cfg.BridgeCIDR, err)
	}
	mask := net.IP(ipNet.Mask).String()

	netObj, err := network.EnsureBridge(cfg.BridgeName, cfg.BridgeCIDR)
	if err != nil {
		return nil, fmt.Errorf("ensure bridge %q: %w", cfg.BridgeName, err)
	}

	if err := network.ConfigureNATAndFirewall(cfg.BridgeName, ipNet.String()); err != nil {
		return nil, fmt.Errorf("configure NAT/firewall: %w", err)
	}

	tracker, err := vmtracking.New()
	if err != nil {
		return nil, fmt.Errorf("initialize VM tracker: %w", err)
	}

	m := &Manager{
		cfg:        cfg,
		gatewayIP:  gwIP.To4().String(),
		subnetMask: mask,
		net:        netObj,
		ipPool: &helpers.IPPool{
			Subnet:  ipNet.String(),
			Gateway: gwIP.To4().String(),
		},
		tracker:     &tracker,
		logger:      logger,
		sandboxes:   make(map[string]*managedSandbox),
		subscribers: make(map[chan EngineEvent]struct{}),
		httpClient: &http.Client{
			Timeout: 65 * time.Second,
		},
		healthCli: &http.Client{
			Timeout: 350 * time.Millisecond,
		},
		stopCh: make(chan struct{}),
	}

	m.reconcileStaleState()

	m.wg.Add(1)
	go m.reapLoop()

	return m, nil
}

func (m *Manager) reconcileStaleState() {
	stale := m.tracker.GetData()
	for _, entry := range stale {
		if entry.PID > 0 {
			commBytes, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", entry.PID))
			if err == nil && strings.TrimSpace(string(commBytes)) == "firecracker" {
				_ = syscall.Kill(entry.PID, syscall.SIGTERM)
			}
		}
		if entry.TapDevice != "" {
			_ = m.net.DeleteTapDevice(entry.TapDevice)
		}
		if entry.IPAddress != "" {
			_ = network.SetVMInternetAccess(entry.IPAddress, true)
		}
		if entry.SocketPath != "" {
			_ = os.Remove(entry.SocketPath)
		}
		sandboxesDir := filepath.Join(m.cfg.DataDir, "sandboxes") + string(os.PathSeparator)
		if strings.HasPrefix(entry.RootFS, sandboxesDir) {
			_ = os.Remove(entry.RootFS)
		}
	}
	if len(stale) > 0 {
		m.logger.Info("Cleaned up stale VM state from previous session", "count", len(stale))
	}
	_ = m.tracker.UpdateData([]vmtracking.VMDetails{})
}

func (m *Manager) reapLoop() {
	defer m.wg.Done()
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-m.stopCh:
			return
		case <-ticker.C:
			now := time.Now()
			var expired []string
			m.mu.RLock()
			for id, sb := range m.sandboxes {
				sb.mu.Lock()
				isExpired := sb.activeOps == 0 && now.After(sb.info.ExpiresAt)
				sb.mu.Unlock()
				if isExpired {
					expired = append(expired, id)
				}
			}
			m.mu.RUnlock()

			for _, id := range expired {
				m.logger.Info("Destroying expired sandbox (TTL reached)", "id", id)
				_ = m.Destroy(id)
			}
		}
	}
}

func generateShortHex() (string, error) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func macFromIP(ipStr string) (string, error) {
	ip := net.ParseIP(ipStr)
	if ip == nil {
		return "", fmt.Errorf("invalid IP %q", ipStr)
	}
	v4 := ip.To4()
	if v4 == nil {
		return "", fmt.Errorf("not an IPv4 address: %q", ipStr)
	}
	return fmt.Sprintf("06:00:%02x:%02x:%02x:%02x", v4[0], v4[1], v4[2], v4[3]), nil
}

func cloneRootFS(src, dst string) error {
	if _, err := os.Stat(src); err != nil {
		return fmt.Errorf("base rootfs not found at %q (run: sudo ./scripts/image_management/build_ai_rootfs.sh): %w", src, err)
	}
	cmd := exec.Command("cp", "--reflink=auto", src, dst)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("clone rootfs failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (m *Manager) SubscribeEvents() (<-chan EngineEvent, func()) {
	ch := make(chan EngineEvent, 64)
	m.evMu.Lock()
	m.subscribers[ch] = struct{}{}
	m.evMu.Unlock()

	var once sync.Once
	unsub := func() {
		once.Do(func() {
			m.evMu.Lock()
			delete(m.subscribers, ch)
			m.evMu.Unlock()
		})
	}
	return ch, unsub
}

func (m *Manager) emit(eventType, sandboxID, message string, meta map[string]any) {
	ev := EngineEvent{
		Timestamp: time.Now().UTC(),
		Type:      eventType,
		SandboxID: sandboxID,
		Message:   message,
		Meta:      meta,
	}
	m.evMu.RLock()
	for ch := range m.subscribers {
		select {
		case ch <- ev:
		default:
			// Drop if subscriber buffer is full so engine ops never block.
		}
	}
	m.evMu.RUnlock()
}

func (m *Manager) Health() HealthStatus {
	m.mu.RLock()
	active := len(m.sandboxes)
	m.mu.RUnlock()

	_, kvmErr := os.Stat("/dev/kvm")
	_, rootErr := os.Stat(m.cfg.BaseRootFSPath)
	_, kernErr := os.Stat(m.cfg.KernelPath)

	return HealthStatus{
		Status:          "ok",
		ActiveSandboxes: active,
		MaxSandboxes:    m.cfg.MaxSandboxes,
		Bridge:          m.cfg.BridgeName,
		Subnet:          m.cfg.BridgeCIDR,
		KVMAvailable:    kvmErr == nil,
		RootFSReady:     rootErr == nil,
		KernelReady:     kernErr == nil,
	}
}

func (m *Manager) Create(ctx context.Context, req CreateRequest) (*SandboxInfo, error) {
	m.mu.Lock()
	if len(m.sandboxes) >= m.cfg.MaxSandboxes {
		m.mu.Unlock()
		return nil, fmt.Errorf("%w (%d)", ErrCapacityReached, m.cfg.MaxSandboxes)
	}
	m.mu.Unlock()

	cpu := req.CPU
	if cpu <= 0 {
		cpu = 1
	}
	if cpu > 4 {
		cpu = 4
	}
	if cpu > 1 && cpu%2 != 0 {
		cpu = 2
	}

	memMB := req.MemoryMB
	if memMB <= 0 {
		memMB = 512
	}
	if memMB < 128 {
		memMB = 128
	}
	if memMB > 2048 {
		memMB = 2048
	}

	ttlSec := req.TTLSec
	if ttlSec <= 0 {
		ttlSec = int(m.cfg.DefaultTTL.Seconds())
	}
	if ttlSec < 30 {
		ttlSec = 30
	}
	if ttlSec > 3600 {
		ttlSec = 3600
	}

	allowInternet := true
	if req.AllowInternet != nil {
		allowInternet = *req.AllowInternet
	}

	tenantID := strings.TrimSpace(req.TenantID)
	if tenantID == "" {
		tenantID = "default"
	}

	shortID, err := generateShortHex()
	if err != nil {
		return nil, fmt.Errorf("generate sandbox ID: %w", err)
	}
	sandboxID := "sb-" + shortID
	tapName := "tap-" + shortID // 12 chars <= 15-char IFNAMSIZ limit

	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = sandboxID
	}

	ipAddr, err := m.ipPool.Allocate()
	if err != nil {
		return nil, fmt.Errorf("allocate sandbox IP: %w", err)
	}

	cleanupOnErr := true
	var rootfsCopy, socketPath string
	var tapCreated, internetRuleApplied bool
	var vmStarted bool
	var vmInstance vm.VM

	defer func() {
		if !cleanupOnErr {
			return
		}
		if vmStarted {
			_ = vmInstance.Stop()
		}
		if internetRuleApplied {
			_ = network.SetVMInternetAccess(ipAddr, true)
		}
		if tapCreated {
			_ = m.net.DeleteTapDevice(tapName)
		}
		if socketPath != "" {
			_ = os.Remove(socketPath)
		}
		if rootfsCopy != "" {
			_ = os.Remove(rootfsCopy)
		}
		m.ipPool.Release(ipAddr)
	}()

	macAddr, err := macFromIP(ipAddr)
	if err != nil {
		return nil, err
	}

	rootfsCopy = filepath.Join(m.cfg.DataDir, "sandboxes", sandboxID+".ext4")
	socketPath = filepath.Join(m.cfg.DataDir, "sockets", sandboxID+".sock")

	m.emit("rootfs_cloning", sandboxID, fmt.Sprintf("Cloning base rootfs via btrfs CoW for %s...", sandboxID), nil)
	if err := cloneRootFS(m.cfg.BaseRootFSPath, rootfsCopy); err != nil {
		return nil, err
	}

	if err := m.net.CreateTapDevice(tapName); err != nil {
		return nil, err
	}
	tapCreated = true
	m.emit("tap_created", sandboxID, fmt.Sprintf("Attached isolated TAP %s (%s) to %s", tapName, ipAddr, m.cfg.BridgeName), map[string]any{
		"tap": tapName,
		"ip":  ipAddr,
	})

	if !allowInternet {
		if err := network.SetVMInternetAccess(ipAddr, false); err != nil {
			return nil, fmt.Errorf("apply air-gap rule for %s: %w", ipAddr, err)
		}
		internetRuleApplied = true
	}

	vmCfg := vm.MachineConfig{
		Memory:     memMB,
		CPU:        cpu,
		TapDevice:  tapName,
		Tenant:     tenantID,
		VMName:     sandboxID,
		TapIP:      ipAddr,
		GatewayIP:  m.gatewayIP,
		SubnetMask: m.subnetMask,
		MacAddress: macAddr,
		SocketPath: socketPath,
		RootFSPath: rootfsCopy,
	}

	vmInstance, err = vm.New(vmCfg, m.net, false)
	if err != nil {
		return nil, fmt.Errorf("configure Firecracker VM: %w", err)
	}

	m.emit("vm_booting", sandboxID, fmt.Sprintf("Booting Firecracker microVM %s (%d vCPU, %d MiB)...", sandboxID, cpu, memMB), nil)
	bootStart := time.Now()
	if err := vmInstance.Start(); err != nil {
		_ = vmInstance.Stop()
		return nil, fmt.Errorf("start Firecracker VM: %w", err)
	}
	vmStarted = true

	if err := m.waitForGuestAgent(ctx, ipAddr, 8*time.Second); err != nil {
		return nil, fmt.Errorf("guest-agent health timeout (%s): %w", ipAddr, err)
	}
	bootTimeMs := time.Since(bootStart).Milliseconds()

	now := time.Now().UTC()
	expiresAt := now.Add(time.Duration(ttlSec) * time.Second)
	pid := vmInstance.PID()

	info := SandboxInfo{
		ID:            sandboxID,
		Name:          name,
		TenantID:      tenantID,
		Status:        "running",
		IPAddress:     ipAddr,
		TapDevice:     tapName,
		Bridge:        m.cfg.BridgeName,
		CPU:           cpu,
		MemoryMB:      memMB,
		AllowInternet: allowInternet,
		BootTimeMs:    bootTimeMs,
		PID:           pid,
		CreatedAt:     now,
		LastUsedAt:    now,
		ExpiresAt:     expiresAt,
		TTLSec:        ttlSec,
	}

	sb := &managedSandbox{
		info:       info,
		vmInstance: vmInstance,
		rootfsPath: rootfsCopy,
		socketPath: socketPath,
	}

	m.mu.Lock()
	if len(m.sandboxes) >= m.cfg.MaxSandboxes {
		m.mu.Unlock()
		return nil, fmt.Errorf("%w (%d)", ErrCapacityReached, m.cfg.MaxSandboxes)
	}
	m.sandboxes[sandboxID] = sb
	m.mu.Unlock()

	_ = m.tracker.AddVM(vmtracking.VMDetails{
		VMID:          sandboxID,
		Name:          name,
		TenantID:      tenantID,
		Status:        "running",
		CreatedAt:     now,
		StartedAt:     now,
		ExpiresAt:     expiresAt,
		BootTimeMs:    bootTimeMs,
		VCPUCount:     int(cpu),
		MemoryMiB:     memMB,
		RootFS:        rootfsCopy,
		MACAddress:    macAddr,
		IPAddress:     ipAddr,
		TapDevice:     tapName,
		Bridge:        m.cfg.BridgeName,
		AllowInternet: allowInternet,
		SocketPath:    socketPath,
		PID:           pid,
	})

	cleanupOnErr = false
	m.logger.Info("Sandbox ready", "id", sandboxID, "ip", ipAddr, "boot_ms", bootTimeMs, "internet", allowInternet)
	m.emit("vm_ready", sandboxID, fmt.Sprintf("MicroVM %s ready in %d ms (%s)", sandboxID, bootTimeMs, ipAddr), map[string]any{
		"boot_time_ms":   bootTimeMs,
		"ip":             ipAddr,
		"allow_internet": allowInternet,
	})
	return &info, nil
}

func (m *Manager) waitForGuestAgent(ctx context.Context, ipAddr string, maxWait time.Duration) error {
	healthURL := fmt.Sprintf("http://%s:%d/health", ipAddr, guestAgentPort)
	waitCtx, cancel := context.WithTimeout(ctx, maxWait)
	defer cancel()

	ticker := time.NewTicker(15 * time.Millisecond)
	defer ticker.Stop()

	for {
		req, err := http.NewRequestWithContext(waitCtx, http.MethodGet, healthURL, nil)
		if err != nil {
			return err
		}
		resp, err := m.healthCli.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}

		select {
		case <-waitCtx.Done():
			return waitCtx.Err()
		case <-ticker.C:
		}
	}
}

func (m *Manager) getSandbox(id string) (*managedSandbox, error) {
	m.mu.RLock()
	sb, ok := m.sandboxes[id]
	m.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrSandboxNotFound, id)
	}
	return sb, nil
}

func (m *Manager) touchSandbox(sb *managedSandbox, deltaOps int) string {
	sb.mu.Lock()
	defer sb.mu.Unlock()
	sb.activeOps += deltaOps
	if sb.activeOps < 0 {
		sb.activeOps = 0
	}
	now := time.Now().UTC()
	sb.info.LastUsedAt = now
	sb.info.ExpiresAt = now.Add(time.Duration(sb.info.TTLSec) * time.Second)
	return sb.info.IPAddress
}

func (m *Manager) Get(id string) (*SandboxInfo, error) {
	sb, err := m.getSandbox(id)
	if err != nil {
		return nil, err
	}
	sb.mu.Lock()
	cp := sb.info
	sb.mu.Unlock()
	return &cp, nil
}

func (m *Manager) SandboxIP(id string) (string, error) {
	sb, err := m.getSandbox(id)
	if err != nil {
		return "", err
	}
	sb.mu.Lock()
	ip := sb.info.IPAddress
	sb.mu.Unlock()
	return ip, nil
}

func (m *Manager) List(tenantID string) []SandboxInfo {
	m.mu.RLock()
	out := make([]SandboxInfo, 0, len(m.sandboxes))
	for _, sb := range m.sandboxes {
		sb.mu.Lock()
		info := sb.info
		sb.mu.Unlock()
		if tenantID != "" && info.TenantID != tenantID {
			continue
		}
		out = append(out, info)
	}
	m.mu.RUnlock()

	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out
}

func (m *Manager) Exec(ctx context.Context, id string, req ExecRequest) (*ExecResult, error) {
	sb, err := m.getSandbox(id)
	if err != nil {
		return nil, err
	}
	ipAddr := m.touchSandbox(sb, 1)
	defer m.touchSandbox(sb, -1)

	langLabel := req.Language
	if langLabel == "" {
		langLabel = "python"
	}
	m.emit("exec_started", id, fmt.Sprintf("Running %s code inside %s...", langLabel, id), map[string]any{
		"language": langLabel,
	})

	payload, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}

	targetURL := fmt.Sprintf("http://%s:%d/exec", ipAddr, guestAgentPort)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := m.httpClient.Do(httpReq)
	if err != nil {
		m.emit("exec_failed", id, fmt.Sprintf("Exec failed in %s: %v", id, err), nil)
		return nil, fmt.Errorf("guest-agent exec request failed (sandbox may have crashed or been wiped): %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("guest-agent returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	var res ExecResult
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		return nil, fmt.Errorf("decode guest-agent response: %w", err)
	}
	m.emit("exec_finished", id, fmt.Sprintf("Finished %s in %d ms (exit %d)", langLabel, res.DurationMs, res.ExitCode), map[string]any{
		"exit_code":   res.ExitCode,
		"duration_ms": res.DurationMs,
		"timed_out":   res.TimedOut,
	})
	return &res, nil
}

func (m *Manager) RunOnce(ctx context.Context, req RunOnceRequest) (*RunOnceResult, error) {
	info, err := m.Create(ctx, CreateRequest{
		TenantID:      req.TenantID,
		CPU:           req.CPU,
		MemoryMB:      req.MemoryMB,
		TTLSec:        120,
		AllowInternet: req.AllowInternet,
	})
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = m.Destroy(info.ID)
	}()

	execRes, err := m.Exec(ctx, info.ID, ExecRequest{
		Language:  req.Language,
		Code:      req.Code,
		Command:   req.Command,
		Env:       req.Env,
		TimeoutMs: req.TimeoutMs,
	})
	if err != nil {
		return nil, err
	}

	return &RunOnceResult{
		SandboxID:  info.ID,
		BootTimeMs: info.BootTimeMs,
		Stdout:     execRes.Stdout,
		Stderr:     execRes.Stderr,
		ExitCode:   execRes.ExitCode,
		DurationMs: execRes.DurationMs,
		TimedOut:   execRes.TimedOut,
	}, nil
}

func (m *Manager) SetInternet(id string, allow bool) (*SandboxInfo, error) {
	sb, err := m.getSandbox(id)
	if err != nil {
		return nil, err
	}
	sb.mu.Lock()
	ipAddr := sb.info.IPAddress
	sb.mu.Unlock()

	if err := network.SetVMInternetAccess(ipAddr, allow); err != nil {
		return nil, err
	}

	sb.mu.Lock()
	sb.info.AllowInternet = allow
	cp := sb.info
	sb.mu.Unlock()

	mode := "Air-Gapped"
	if allow {
		mode = "Internet ON"
	}
	m.emit("internet_toggled", id, fmt.Sprintf("Firewall updated for %s: %s", id, mode), map[string]any{
		"allow_internet": allow,
	})
	return &cp, nil
}

func (m *Manager) ListFiles(ctx context.Context, id string) ([]FileEntry, error) {
	sb, err := m.getSandbox(id)
	if err != nil {
		return nil, err
	}
	ipAddr := m.touchSandbox(sb, 1)
	defer m.touchSandbox(sb, -1)

	targetURL := fmt.Sprintf("http://%s:%d/files", ipAddr, guestAgentPort)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := m.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("guest-agent list files failed: %w", err)
	}
	defer resp.Body.Close()

	var wrapper struct {
		Files []FileEntry `json:"files"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&wrapper); err != nil {
		return nil, err
	}
	return wrapper.Files, nil
}

func (m *Manager) ReadFile(ctx context.Context, id, relPath string) (*FileContent, error) {
	sb, err := m.getSandbox(id)
	if err != nil {
		return nil, err
	}
	ipAddr := m.touchSandbox(sb, 1)
	defer m.touchSandbox(sb, -1)

	targetURL := fmt.Sprintf("http://%s:%d/files/content?path=%s", ipAddr, guestAgentPort, url.QueryEscape(relPath))
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := m.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("guest-agent read file failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("read file failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	var fc FileContent
	if err := json.NewDecoder(resp.Body).Decode(&fc); err != nil {
		return nil, err
	}
	return &fc, nil
}

func (m *Manager) WriteFile(ctx context.Context, id string, req WriteFileRequest) error {
	sb, err := m.getSandbox(id)
	if err != nil {
		return err
	}
	ipAddr := m.touchSandbox(sb, 1)
	defer m.touchSandbox(sb, -1)

	payload, err := json.Marshal(req)
	if err != nil {
		return err
	}
	targetURL := fmt.Sprintf("http://%s:%d/files", ipAddr, guestAgentPort)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := m.httpClient.Do(httpReq)
	if err != nil {
		return fmt.Errorf("guest-agent write file failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("write file failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return nil
}

func (m *Manager) DeleteFile(ctx context.Context, id, relPath string) error {
	sb, err := m.getSandbox(id)
	if err != nil {
		return err
	}
	ipAddr := m.touchSandbox(sb, 1)
	defer m.touchSandbox(sb, -1)

	targetURL := fmt.Sprintf("http://%s:%d/files?path=%s", ipAddr, guestAgentPort, url.QueryEscape(relPath))
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodDelete, targetURL, nil)
	if err != nil {
		return err
	}
	resp, err := m.httpClient.Do(httpReq)
	if err != nil {
		return fmt.Errorf("guest-agent delete file failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("delete file failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return nil
}

func (m *Manager) ExportWorkspace(ctx context.Context, id string) ([]byte, error) {
	sb, err := m.getSandbox(id)
	if err != nil {
		return nil, err
	}
	ipAddr := m.touchSandbox(sb, 1)
	defer m.touchSandbox(sb, -1)

	targetURL := fmt.Sprintf("http://%s:%d/workspace/export", ipAddr, guestAgentPort)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := m.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("guest-agent export workspace failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("export workspace failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	const maxArchiveResp = 55 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxArchiveResp))
	if err != nil {
		return nil, fmt.Errorf("read workspace archive: %w", err)
	}
	m.emit("workspace_exported", id, fmt.Sprintf("Exported /workspace archive from %s (%d bytes)", id, len(data)), map[string]any{
		"bytes": len(data),
	})
	return data, nil
}

func (m *Manager) ImportWorkspace(ctx context.Context, id string, archive io.Reader) (*ImportResult, error) {
	sb, err := m.getSandbox(id)
	if err != nil {
		return nil, err
	}
	ipAddr := m.touchSandbox(sb, 1)
	defer m.touchSandbox(sb, -1)

	targetURL := fmt.Sprintf("http://%s:%d/workspace/import", ipAddr, guestAgentPort)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, archive)
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/gzip")

	resp, err := m.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("guest-agent import workspace failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("import workspace failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	var res ImportResult
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		return nil, fmt.Errorf("decode import result: %w", err)
	}
	m.emit("workspace_imported", id, fmt.Sprintf("Imported %d file(s) (%d bytes) into %s:/workspace", res.ImportedFiles, res.Bytes, id), map[string]any{
		"imported_files": res.ImportedFiles,
		"bytes":          res.Bytes,
	})
	return &res, nil
}

func (m *Manager) StartService(ctx context.Context, id string, req StartServiceRequest) (*ServiceInfo, error) {
	sb, err := m.getSandbox(id)
	if err != nil {
		return nil, err
	}
	ipAddr := m.touchSandbox(sb, 1)
	defer m.touchSandbox(sb, -1)

	if req.Name == "" {
		req.Name = "webapp"
	}
	m.emit("service_starting", id, fmt.Sprintf("Starting background service %q on port %d...", req.Name, req.Port), map[string]any{
		"name": req.Name,
		"port": req.Port,
	})

	payload, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	targetURL := fmt.Sprintf("http://%s:%d/services", ipAddr, guestAgentPort)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := m.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("guest-agent start service failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("start service failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	var info ServiceInfo
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		return nil, err
	}
	if info.Port > 0 {
		info.PreviewURL = fmt.Sprintf("/preview/%s/%d/", id, info.Port)
	}

	m.emit("service_started", id, fmt.Sprintf("Service %q live on %s:%d", info.Name, id, info.Port), map[string]any{
		"name":        info.Name,
		"port":        info.Port,
		"preview_url": info.PreviewURL,
	})
	return &info, nil
}

func (m *Manager) ListServices(ctx context.Context, id string) ([]ServiceInfo, error) {
	sb, err := m.getSandbox(id)
	if err != nil {
		return nil, err
	}
	ipAddr := m.touchSandbox(sb, 1)
	defer m.touchSandbox(sb, -1)

	targetURL := fmt.Sprintf("http://%s:%d/services", ipAddr, guestAgentPort)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := m.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("guest-agent list services failed: %w", err)
	}
	defer resp.Body.Close()

	var wrapper struct {
		Services []ServiceInfo `json:"services"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&wrapper); err != nil {
		return nil, err
	}
	for i := range wrapper.Services {
		if wrapper.Services[i].Port > 0 {
			wrapper.Services[i].PreviewURL = fmt.Sprintf("/preview/%s/%d/", id, wrapper.Services[i].Port)
		}
	}
	return wrapper.Services, nil
}

func (m *Manager) StopService(ctx context.Context, id, name string) error {
	sb, err := m.getSandbox(id)
	if err != nil {
		return err
	}
	ipAddr := m.touchSandbox(sb, 1)
	defer m.touchSandbox(sb, -1)

	targetURL := fmt.Sprintf("http://%s:%d/services?name=%s", ipAddr, guestAgentPort, url.QueryEscape(name))
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodDelete, targetURL, nil)
	if err != nil {
		return err
	}
	resp, err := m.httpClient.Do(httpReq)
	if err != nil {
		return fmt.Errorf("guest-agent stop service failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("stop service failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	m.emit("service_stopped", id, fmt.Sprintf("Stopped service %q in %s", name, id), map[string]any{"name": name})
	return nil
}

func (m *Manager) Destroy(id string) error {
	m.mu.Lock()
	sb, ok := m.sandboxes[id]
	if ok {
		delete(m.sandboxes, id)
	}
	m.mu.Unlock()

	if !ok {
		return fmt.Errorf("%w: %s", ErrSandboxNotFound, id)
	}

	var errs []error
	if err := sb.vmInstance.Stop(); err != nil {
		errs = append(errs, err)
	}
	if err := network.SetVMInternetAccess(sb.info.IPAddress, true); err != nil {
		m.logger.Warn("Could not remove per-VM firewall rule", "ip", sb.info.IPAddress, "err", err)
	}
	if err := m.net.DeleteTapDevice(sb.info.TapDevice); err != nil {
		errs = append(errs, err)
	}
	if sb.rootfsPath != "" {
		if err := os.Remove(sb.rootfsPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	if sb.socketPath != "" {
		_ = os.Remove(sb.socketPath)
	}
	m.ipPool.Release(sb.info.IPAddress)
	_ = m.tracker.RemoveVM(m.cfg.BridgeName, id)

	m.logger.Info("Sandbox destroyed", "id", id, "ip", sb.info.IPAddress)
	m.emit("vm_destroyed", id, fmt.Sprintf("Sandbox %s destroyed (%s released)", id, sb.info.IPAddress), nil)
	return errors.Join(errs...)
}

func (m *Manager) DestroyAll() int {
	m.mu.RLock()
	ids := make([]string, 0, len(m.sandboxes))
	for id := range m.sandboxes {
		ids = append(ids, id)
	}
	m.mu.RUnlock()

	destroyed := 0
	for _, id := range ids {
		if err := m.Destroy(id); err == nil {
			destroyed++
		}
	}
	return destroyed
}

func (m *Manager) Shutdown() error {
	m.stopOnce.Do(func() {
		close(m.stopCh)
	})
	m.wg.Wait()
	m.DestroyAll()
	if m.tracker != nil {
		return m.tracker.Close()
	}
	return nil
}
