package cli

import (
	"os"
	"time"

	"github.com/charmbracelet/log"
	"github.com/spf13/cobra"
)

var rootCmd = &cobra.Command{
	Use:   "strata",
	Short: "Firecracker Based VM orchestration engine",
}

// -----
// variables
// -----
var (
	bridgeIP string
	id       string
	tenant   string
	tap      string
	ip       string
	gateway  string
	image    string
	cpus     int
	mem      int
)

// logger
var logger = log.NewWithOptions(os.Stderr, log.Options{
	TimeFormat:   time.Kitchen,
	Prefix:       "StaratVM Cli",
	ReportCaller: true,
})

// -------
// tenant
// -------

var tenantCmd = &cobra.Command{
	Use:   "tenant",
	Short: "Start a VM",
}

var tenantCreateCmd = &cobra.Command{
	Use:   "create <name>",
	Short: "Create a tenant",
	Args:  cobra.ExactArgs(1),
	RunE:  runTenantCreate,
}

var tenantDeleteCmd = &cobra.Command{
	Use:   "delete <id>",
	Short: "delete a tenant",
	Args:  cobra.ExactArgs(1),
}

// -------

// vm

// -------

var vmCmd = &cobra.Command{
	Use:   "vm",
	Short: "Manage vm",
}

var vmRunCmd = &cobra.Command{
	Use:   "run <arguments>",
	Short: "start a vm",
	RunE:  runVMCreate,
}

var vmKillCmd = &cobra.Command{
	Use:   "kill <id>",
	Short: "Kill running VM",
}

func init() {
	// adding the tenant commands
	tenantCreateCmd.Flags().StringVarP(&bridgeIP, "bridge-ip", "b", "", "Entere Bridge IP with CIDR notation")
	tenantDeleteCmd.Flags().StringVar(&id, "id", "", "enter the vm id")

	// vm lifecycle
	vmRunCmd.Flags().StringVar(&tenant, "tenant", "", "Tenant name")
	vmRunCmd.Flags().StringVar(&tap, "tap", "", "TAP device name")
	vmRunCmd.Flags().StringVar(&ip, "ip", "", "VM IP address")
	vmRunCmd.Flags().StringVar(&gateway, "gateway", "", "Gateway IP")
	vmRunCmd.Flags().StringVar(&image, "image", "", "Root image path")
	vmRunCmd.Flags().IntVar(&cpus, "cpus", 1, "vCPU count")
	vmRunCmd.Flags().IntVar(&mem, "mem", 128, "Memory in MB")

	tenantCmd.AddCommand(tenantCreateCmd)
	tenantCmd.AddCommand(tenantDeleteCmd)
	vmCmd.AddCommand(vmRunCmd)
	vmCmd.AddCommand(vmKillCmd)

	// registering the subcommands
	rootCmd.AddCommand(tenantCmd)
	rootCmd.AddCommand(vmCmd)

}

func Execute() {
	if err := rootCmd.Execute(); err != nil {
		os.Exit(1)
	}
}
