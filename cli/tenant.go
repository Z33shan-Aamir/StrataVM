package cli

import (
	"fmt"
	"net/http"
	"os"
	"sort"
	"text/tabwriter"

	"github.com/Z33shan-Aamir/StrataVM/sandbox"
	"github.com/spf13/cobra"
)

func runTenantList(_ *cobra.Command, _ []string) error {
	var resp struct {
		Sandboxes []sandbox.SandboxInfo `json:"sandboxes"`
	}
	if err := doAPIRequest(http.MethodGet, "/api/sandboxes", nil, &resp); err != nil {
		return err
	}
	if len(resp.Sandboxes) == 0 {
		fmt.Println("No active tenants.")
		return nil
	}

	type summary struct {
		count int
		cpus  int64
		memMB int64
	}
	byTenant := make(map[string]*summary)
	for _, sb := range resp.Sandboxes {
		s, ok := byTenant[sb.TenantID]
		if !ok {
			s = &summary{}
			byTenant[sb.TenantID] = s
		}
		s.count++
		s.cpus += sb.CPU
		s.memMB += sb.MemoryMB
	}

	keys := make([]string, 0, len(byTenant))
	for k := range byTenant {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "TENANT_ID\tACTIVE_VMS\tTOTAL_VCPUS\tTOTAL_MEMORY")
	for _, k := range keys {
		s := byTenant[k]
		fmt.Fprintf(w, "%s\t%d\t%d\t%d MiB\n", k, s.count, s.cpus, s.memMB)
	}
	return w.Flush()
}
