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
)

type VM struct {
	Network network.Network
	Machine *firecracker.Machine
	Logger  *log.Logger
	Ctx     context.Context
	Cancel  context.CancelFunc
}

func New(vmName, socketPath, kernelPath, imagePath, tapDevice, macAddressstring, tapIP, gatewayIP, subnetMask string, Network network.Network, isReadOnly bool, vCPUCount int, memSize int64) (VM, error) {

	bootArgs := strings.Join([]string{
		"console=ttyS0",
		"reboot=k",
		"panic=1",
		"pci=off",
		"nomodules",
		"rw",
		fmt.Sprintf("ip=%s::%s:%s::eth0:off", tapIP, gatewayIP, subnetMask),
	}, " ")
	ctx := context.Background()
	ctx, cancel := context.WithCancel(ctx)
	cfg := firecracker.Config{
		VMID:            *firecracker.String(vmName),
		SocketPath:      socketPath,
		KernelImagePath: kernelPath,
		Drives: []models.Drive{
			{
				DriveID:      firecracker.String("1"),
				PathOnHost:   &imagePath,
				IsRootDevice: firecracker.Bool(true),
				IsReadOnly:   firecracker.Bool(isReadOnly),
			},
		},
		MachineCfg: models.MachineConfiguration{
			MemSizeMib: firecracker.Int64(128),
			VcpuCount:  firecracker.Int64(1),
		},
		KernelArgs: bootArgs,
		NetworkInterfaces: []firecracker.NetworkInterface{
			{
				StaticConfiguration: &firecracker.StaticNetworkConfiguration{
					HostDevName: tapDevice,
					MacAddress:  macAddressstring,
				},
			},
		},
	}
	cmd := firecracker.VMCommandBuilder{}.WithBin("/usr/bin/firecracker").WithStdin(os.Stdin).WithStdout(os.Stdout).WithStderr(os.Stderr).WithSocketPath(socketPath).Build(ctx)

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
		Logger: log.NewWithOptions(os.Stderr, log.Options{
			TimeFormat:   time.Kitchen,
			Prefix:       "VM stuff",
			ReportCaller: true,
		}),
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
