package cli

import (
	"os"
	"time"

	"github.com/charmbracelet/log"
	"github.com/spf13/cobra"
)

var rootCmd = &cobra.Command{
	Use:   "strata",
	Short: "Firecracker microVM AI Sandbox Engine",
}

var (
	apiURL     string
	servePort  int
	tenant     string
	cpus       int64
	mem        int64
	ttlSec     int
	noInternet bool
	lang       string
	code       string
	timeoutMs  int
	killAll    bool
)

var logger = log.NewWithOptions(os.Stderr, log.Options{
	TimeFormat:   time.Kitchen,
	Prefix:       "StrataVM CLI",
	ReportCaller: false,
})

var serveCmd = &cobra.Command{
	Use:   "serve",
	Short: "Start the StrataVM Go Fiber sandbox daemon (requires sudo)",
	RunE:  runServe,
}

var sandboxCmd = &cobra.Command{
	Use:     "sandbox",
	Aliases: []string{"vm"},
	Short:   "Create, run code in, and manage Firecracker AI sandboxes",
}

var sandboxCreateCmd = &cobra.Command{
	Use:   "create",
	Short: "Boot a stateful Firecracker AI sandbox",
	RunE:  runSandboxCreate,
}

var sandboxListCmd = &cobra.Command{
	Use:   "list",
	Short: "List active sandboxes",
	RunE:  runSandboxList,
}

var sandboxExecCmd = &cobra.Command{
	Use:   "exec <sandbox-id>",
	Short: "Execute Python or Shell code inside a running sandbox",
	Args:  cobra.ExactArgs(1),
	RunE:  runSandboxExec,
}

var sandboxRunCmd = &cobra.Command{
	Use:   "run",
	Short: "Boot an ephemeral microVM, execute code once, and destroy it",
	RunE:  runSandboxRunOnce,
}

var sandboxKillCmd = &cobra.Command{
	Use:   "kill [sandbox-id]",
	Short: "Destroy a running sandbox (or --all)",
	Args:  cobra.MaximumNArgs(1),
	RunE:  runSandboxKill,
}

var tenantCmd = &cobra.Command{
	Use:   "tenant",
	Short: "Inspect logical tenants and resource usage",
}

var tenantListCmd = &cobra.Command{
	Use:   "list",
	Short: "List active logical tenants and their sandbox counts",
	RunE:  runTenantList,
}

func init() {
	defaultAPI := os.Getenv("STRATA_API_URL")
	if defaultAPI == "" {
		defaultAPI = "http://localhost:8090"
	}
	rootCmd.PersistentFlags().StringVar(&apiURL, "api-url", defaultAPI, "StrataVM daemon base URL")

	serveCmd.Flags().IntVarP(&servePort, "port", "p", 8090, "HTTP listen port for Go Fiber API")

	sandboxCreateCmd.Flags().StringVar(&tenant, "tenant", "default", "Logical tenant ID (any length, e.g. Firebase UID)")
	sandboxCreateCmd.Flags().Int64Var(&cpus, "cpus", 1, "vCPU count (1, 2, or 4)")
	sandboxCreateCmd.Flags().Int64Var(&mem, "mem", 512, "Memory in MiB (128-2048)")
	sandboxCreateCmd.Flags().IntVar(&ttlSec, "ttl", 600, "Idle TTL in seconds")
	sandboxCreateCmd.Flags().BoolVar(&noInternet, "no-internet", false, "Air-gap this sandbox from outbound internet")

	sandboxListCmd.Flags().StringVar(&tenant, "tenant", "", "Filter by logical tenant ID")

	sandboxExecCmd.Flags().StringVarP(&lang, "lang", "l", "python", "Language (python, node, cpp, c, go, bash, sh)")
	sandboxExecCmd.Flags().StringVarP(&code, "code", "c", "", "Code snippet to execute")
	sandboxExecCmd.Flags().IntVar(&timeoutMs, "timeout", 15000, "Execution timeout in milliseconds")
	_ = sandboxExecCmd.MarkFlagRequired("code")

	sandboxRunCmd.Flags().StringVar(&tenant, "tenant", "default", "Logical tenant ID")
	sandboxRunCmd.Flags().StringVarP(&lang, "lang", "l", "python", "Language (python, node, cpp, c, go, bash, sh)")
	sandboxRunCmd.Flags().StringVarP(&code, "code", "c", "", "Code snippet to execute")
	sandboxRunCmd.Flags().Int64Var(&cpus, "cpus", 1, "vCPU count")
	sandboxRunCmd.Flags().Int64Var(&mem, "mem", 512, "Memory in MiB")
	sandboxRunCmd.Flags().IntVar(&timeoutMs, "timeout", 15000, "Execution timeout in milliseconds")
	sandboxRunCmd.Flags().BoolVar(&noInternet, "no-internet", false, "Air-gap this ephemeral sandbox")
	_ = sandboxRunCmd.MarkFlagRequired("code")

	sandboxKillCmd.Flags().BoolVar(&killAll, "all", false, "Destroy all running sandboxes")

	sandboxCmd.AddCommand(sandboxCreateCmd, sandboxListCmd, sandboxExecCmd, sandboxRunCmd, sandboxKillCmd)
	tenantCmd.AddCommand(tenantListCmd)

	rootCmd.AddCommand(serveCmd, sandboxCmd, tenantCmd)
}

func Execute() {
	if err := rootCmd.Execute(); err != nil {
		os.Exit(1)
	}
}
