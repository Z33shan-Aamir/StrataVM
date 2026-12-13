package vm

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Z33shan-Aamir/StrataVM/network"
	"github.com/charmbracelet/log"
	"github.com/firecracker-microvm/firecracker-go-sdk"
	"github.com/firecracker-microvm/firecracker-go-sdk/client/models"
)

// TODO: github.com/moby/moby/pkg/namesgenerator use this to assign names if name already exists or conflict

type VM struct {
	Network    network.Network
	Machine    *firecracker.Machine
	Logger     *log.Logger
	Ctx        context.Context
	Cancel     context.CancelFunc
	logFile    *os.File
	socketPath string
}

type MachineConfig struct {
	Memory int64 // in megabytes
	CPU    int64

	// named stuff
	TapDevice string
	Tenant    string
	VMName    string
	// addresses
	TapIP      string
	GatewayIP  string
	SubnetMask string
	MacAddress string
	// paths
	SocketPath string
	RootFSPath string
}

func validateVMConfig(cfg MachineConfig) error {
	if cfg.VMName == "" || strings.ContainsAny(cfg.VMName, `/\`) || strings.Contains(cfg.VMName, "..") {
		return fmt.Errorf("invalid VM name %q", cfg.VMName)
	}
	if cfg.SocketPath == "" {
		return errors.New("socket path must not be empty")
	}
	if cfg.RootFSPath == "" {
		return errors.New("rootfs path must not be empty")
	}
	if cfg.CPU < 1 || cfg.CPU > 32 || (cfg.CPU > 1 && cfg.CPU%2 != 0) {
		return fmt.Errorf("invalid vCPU count %d: Firecracker requires 1 or an even number up to 32", cfg.CPU)
	}
	if cfg.Memory <= 0 {
		return fmt.Errorf("invalid memory size %d MiB: must be positive", cfg.Memory)
	}
	return nil
}

func resolveFirecrackerBin() (string, error) {
	candidates := []string{
		os.Getenv("FIRECRACKER_BIN"),
		"./bin/firecracker",
	}
	for _, c := range candidates {
		if c == "" {
			continue
		}
		if fi, err := os.Stat(c); err == nil && !fi.IsDir() {
			if abs, absErr := filepath.Abs(c); absErr == nil {
				return abs, nil
			}
			return c, nil
		}
	}
	if p, err := exec.LookPath("firecracker"); err == nil {
		return p, nil
	}
	const fallback = "/usr/bin/firecracker"
	if _, err := os.Stat(fallback); err == nil {
		return fallback, nil
	}
	return "", errors.New("firecracker binary not found (run ./scripts/setup_firecracker.sh or set FIRECRACKER_BIN)")
}

func removeStaleSocket(socketPath string) error {
	fi, err := os.Stat(socketPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("could not stat socket path %q: %w", socketPath, err)
	}
	if fi.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("socket path %q already exists and is not a socket", socketPath)
	}
	if err := os.Remove(socketPath); err != nil {
		return fmt.Errorf("could not remove stale socket %q: %w", socketPath, err)
	}
	return nil
}

func New(vmConfig MachineConfig, net network.Network, isReadOnly bool) (VM, error) {
	logger := log.NewWithOptions(os.Stderr, log.Options{
		TimeFormat:   time.Kitchen,
		Prefix:       "VM",
		ReportCaller: true,
	})

	if err := validateVMConfig(vmConfig); err != nil {
		return VM{}, err
	}

	kernelPath := os.Getenv("KERNEL_PATH")
	if kernelPath == "" {
		return VM{}, errors.New("KERNEL_PATH environment variable is not set")
	}

	fcBin, err := resolveFirecrackerBin()
	if err != nil {
		return VM{}, err
	}

	if err := removeStaleSocket(vmConfig.SocketPath); err != nil {
		return VM{}, err
	}

	logDir := "./logs"
	if err := os.MkdirAll(logDir, 0755); err != nil {
		return VM{}, fmt.Errorf("could not create logs directory: %w", err)
	}

	logPath := filepath.Join(logDir, fmt.Sprintf("%s_logs.log", vmConfig.VMName))
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return VM{}, fmt.Errorf("could not create log file %q: %w", logPath, err)
	}

	rootMode := "rw"
	if isReadOnly {
		rootMode = "ro"
	}

	// Generate 64 bytes (512 bits) of host CSPRNG entropy so the guest-agent
	// can immediately credit the Linux 4.14 CRNG via RNDADDENTROPY at boot
	// (preventing Node.js/OpenSSL getrandom() from blocking for ~350s).
	var seedBuf [64]byte
	_, _ = rand.Read(seedBuf[:])
	seedHex := hex.EncodeToString(seedBuf[:])

	// boot arguments for the vm
	bootArgs := strings.Join([]string{
		"console=ttyS0",
		"reboot=k",
		"panic=1",
		"pci=off",
		"nomodules",
		// Firecracker emulates only a minimal i8042 (no real PS/2 devices). Without
		// these flags the guest kernel probes the AUX/KBD ports and burns ~750 ms in
		// timeouts (see Firecracker docs: "Boot time" / recommended kernel args).
		"i8042.noaux",
		"i8042.nomux",
		"i8042.nopnp",
		"i8042.dumbkbd",
		"random.trust_cpu=on",
		// Each serial byte is a VM exit; silence verbose kernel printk during boot.
		"quiet",
		"loglevel=3",
		rootMode,
		fmt.Sprintf("ip=%s::%s:%s::eth0:off", vmConfig.TapIP, vmConfig.GatewayIP, vmConfig.SubnetMask),
		"strata.seed=" + seedHex,
	}, " ")

	ctx, cancel := context.WithCancel(context.Background())
	cfg := firecracker.Config{
		VMID:            vmConfig.VMName,
		SocketPath:      vmConfig.SocketPath,
		KernelImagePath: kernelPath,
		ForwardSignals:  []os.Signal{}, // daemon manages host signals centrally
		Drives: []models.Drive{
			{
				DriveID:      firecracker.String("1"),
				PathOnHost:   firecracker.String(vmConfig.RootFSPath),
				IsRootDevice: firecracker.Bool(true),
				IsReadOnly:   firecracker.Bool(isReadOnly),
			},
		},
		MachineCfg: models.MachineConfiguration{
			MemSizeMib: firecracker.Int64(vmConfig.Memory),
			VcpuCount:  firecracker.Int64(vmConfig.CPU),
		},
		KernelArgs: bootArgs,
		NetworkInterfaces: []firecracker.NetworkInterface{
			{
				StaticConfiguration: &firecracker.StaticNetworkConfiguration{
					HostDevName: vmConfig.TapDevice,
					MacAddress:  vmConfig.MacAddress,
				},
			},
		},
	}

	cmd := firecracker.VMCommandBuilder{}.
		WithBin(fcBin).
		WithStdin(nil).
		WithStdout(logFile).
		WithStderr(logFile).
		WithSocketPath(vmConfig.SocketPath).
		AddArgs("--id", vmConfig.VMName, "--no-seccomp").
		Build(ctx)

	machine, err := firecracker.NewMachine(ctx, cfg, firecracker.WithProcessRunner(cmd))
	if err != nil {
		cancel()
		_ = logFile.Close()
		return VM{}, err
	}

	return VM{
		Cancel:     cancel,
		Ctx:        ctx,
		Machine:    machine,
		Network:    net,
		Logger:     logger,
		logFile:    logFile,
		socketPath: vmConfig.SocketPath,
	}, nil
}

func (vm *VM) Start() error {
	if err := vm.Machine.Start(vm.Ctx); err != nil {
		vm.Logger.Error("Could not start VM", "err", err)
		return err
	}
	vm.Logger.Info("Machine has been started")

	return nil
}

func (vm *VM) PID() int {
	if vm.Machine == nil {
		return 0
	}
	pid, err := vm.Machine.PID()
	if err != nil {
		return 0
	}
	return pid
}

func (vm *VM) Stop() error {
	var errs []error

	if vm.Machine != nil {
		if err := vm.Machine.StopVMM(); err != nil {
			vm.Logger.Error("Could not stop VM", "err", err)
			errs = append(errs, err)
		}
		waitCtx, waitCancel := context.WithTimeout(context.Background(), 750*time.Millisecond)
		if waitErr := vm.Machine.Wait(waitCtx); errors.Is(waitErr, context.DeadlineExceeded) && vm.Cancel != nil {
			vm.Cancel()
			killCtx, killCancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
			_ = vm.Machine.Wait(killCtx)
			killCancel()
		}
		waitCancel()
	}

	if vm.Cancel != nil {
		vm.Cancel()
	}

	if vm.logFile != nil {
		if err := vm.logFile.Close(); err != nil {
			errs = append(errs, fmt.Errorf("could not close VM log file: %w", err))
		}
		vm.logFile = nil
	}

	if vm.socketPath != "" {
		if err := removeStaleSocket(vm.socketPath); err != nil {
			errs = append(errs, err)
		}
	}

	if len(errs) > 0 {
		return errors.Join(errs...)
	}

	if vm.Logger != nil {
		vm.Logger.Info("Machine has been stopped")
	}
	return nil
}
