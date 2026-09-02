package vm

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/Z33shan-Aamir/StrataVM/network"
	"github.com/charmbracelet/log"
	"github.com/firecracker-microvm/firecracker-go-sdk"
	"github.com/firecracker-microvm/firecracker-go-sdk/client/models"
	"github.com/joho/godotenv"
)

// TODO: github.com/moby/moby/pkg/namesgenerator use this to assign names if name already exists or conflict

type VM struct {
	Network network.Network
	Machine *firecracker.Machine
	Logger  *log.Logger
	Ctx     context.Context
	Cancel  context.CancelFunc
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

func init() {
	godotenv.Load()
}

func New(vmConfig MachineConfig, Network network.Network, isReadOnly bool, vCPUCount int, memSize int64) (VM, error) {
	// creating the logger
	logger := log.NewWithOptions(os.Stderr, log.Options{
		TimeFormat:   time.Kitchen,
		Prefix:       "VM stuff",
		ReportCaller: true,
	})

	// creating log files for the
	logFile, err := os.OpenFile(fmt.Sprintf("./logs/%s_logs.log", vmConfig.VMName), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		logger.Fatal("Could not create log file", "file", logFile.Name)
	}

	// boot arguments for the vm
	bootArgs := strings.Join([]string{
		"console=ttyS0",
		"reboot=k",
		"panic=1",
		"pci=off",
		"nomodules",
		"rw",
		fmt.Sprintf("ip=%s::%s:%s::eth0:off", vmConfig.TapIP, vmConfig.GatewayIP, vmConfig.SubnetMask),
	}, " ")
	ctx := context.Background()
	ctx, cancel := context.WithCancel(ctx)
	cfg := firecracker.Config{

		VMID:            *firecracker.String(vmConfig.VMName),
		SocketPath:      vmConfig.SocketPath,
		KernelImagePath: os.Getenv("KERNEL_PATH"),
		Drives: []models.Drive{
			{
				DriveID:      firecracker.String("1"),
				PathOnHost:   &vmConfig.RootFSPath,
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
	cmd := firecracker.VMCommandBuilder{}.WithBin("/usr/bin/firecracker").WithStdin(nil).WithStdout(logFile).WithStderr(logFile).WithSocketPath(vmConfig.SocketPath).Build(ctx)

	machine, err := firecracker.NewMachine(ctx, cfg, firecracker.WithProcessRunner(cmd))
	if err != nil {
		cancel()
		return VM{}, err
	}
	return VM{
		Cancel:  cancel,
		Ctx:     ctx,
		Machine: machine,
		Network: Network,
		Logger:  logger,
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

func (vm *VM) Stop() error {
	if err := vm.Machine.StopVMM(); err != nil {
		vm.Logger.Error("Could Not Stop VM", "err", err)
		return err
	}

	vm.Logger.Info("Machine has been stopped")
	return nil
}
