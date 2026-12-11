package cli

import (
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/Z33shan-Aamir/StrataVM/api"
	"github.com/Z33shan-Aamir/StrataVM/sandbox"
	"github.com/spf13/cobra"
)

func runServe(cmd *cobra.Command, _ []string) error {
	if os.Geteuid() != 0 {
		return fmt.Errorf("strata serve requires root privileges for KVM/netlink/iptables (run: sudo ./strata serve)")
	}

	addr := os.Getenv("STRATA_ADDR")
	if cmd.Flags().Changed("port") || addr == "" {
		addr = fmt.Sprintf(":%d", servePort)
	}

	cfg := sandbox.ConfigFromEnv()
	mgr, err := sandbox.NewManager(cfg)
	if err != nil {
		return fmt.Errorf("failed to initialize sandbox manager: %w", err)
	}

	srv := api.NewServer(mgr, false)

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)

	errCh := make(chan error, 1)
	go func() {
		logger.Infof("StrataVM Go Fiber API listening on %s (bridge=%s subnet=%s)", addr, cfg.BridgeName, cfg.BridgeCIDR)
		errCh <- srv.Listen(addr)
	}()

	select {
	case sig := <-sigCh:
		logger.Infof("Received %s — shutting down Fiber server and tearing down active microVMs...", sig)
		_ = srv.Shutdown()
		_ = mgr.Shutdown()
		return nil
	case listenErr := <-errCh:
		_ = mgr.Shutdown()
		return listenErr
	}
}
