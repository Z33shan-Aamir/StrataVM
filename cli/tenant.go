package cli

import (
	"github.com/spf13/cobra"
)

// ------

// Contains all the tenant related logic

// -------

func runTenantCreate(cmd *cobra.Command, args []string) error {
	name := args[0]

	// bridge IP is already handled in the cmd params
	logger.Infof("creating tenant %s with bridge %s\n", name, bridgeIP)
	return nil
}
