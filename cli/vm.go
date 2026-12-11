package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/Z33shan-Aamir/StrataVM/sandbox"
	"github.com/spf13/cobra"
)

func doAPIRequest(method, path string, reqBody any, out any) error {
	base := strings.TrimRight(apiURL, "/")
	var bodyReader io.Reader
	if reqBody != nil {
		raw, err := json.Marshal(reqBody)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(raw)
	}

	req, err := http.NewRequest(method, base+path, bodyReader)
	if err != nil {
		return err
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	client := &http.Client{Timeout: 70 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("cannot reach StrataVM daemon at %s (is 'sudo ./strata serve' running?): %w", base, err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}

	if resp.StatusCode >= 400 {
		var apiErr struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(respBytes, &apiErr) == nil && apiErr.Error != "" {
			return fmt.Errorf("API error (%d): %s", resp.StatusCode, apiErr.Error)
		}
		return fmt.Errorf("API error (%d): %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}

	if out != nil && len(respBytes) > 0 {
		if err := json.Unmarshal(respBytes, out); err != nil {
			return fmt.Errorf("decode API response: %w", err)
		}
	}
	return nil
}

func runSandboxCreate(_ *cobra.Command, _ []string) error {
	allowInternet := !noInternet
	req := sandbox.CreateRequest{
		TenantID:      tenant,
		CPU:           cpus,
		MemoryMB:      mem,
		TTLSec:        ttlSec,
		AllowInternet: &allowInternet,
	}
	var info sandbox.SandboxInfo
	if err := doAPIRequest(http.MethodPost, "/api/sandboxes", req, &info); err != nil {
		return err
	}
	fmt.Printf("Sandbox ready: %s (boot=%dms ip=%s cpu=%d mem=%dMiB internet=%t tenant=%s)\n",
		info.ID, info.BootTimeMs, info.IPAddress, info.CPU, info.MemoryMB, info.AllowInternet, info.TenantID)
	return nil
}

func runSandboxList(_ *cobra.Command, _ []string) error {
	path := "/api/sandboxes"
	if tenant != "" {
		path += "?tenant_id=" + url.QueryEscape(tenant)
	}
	var resp struct {
		Sandboxes []sandbox.SandboxInfo `json:"sandboxes"`
	}
	if err := doAPIRequest(http.MethodGet, path, nil, &resp); err != nil {
		return err
	}
	if len(resp.Sandboxes) == 0 {
		fmt.Println("No active sandboxes.")
		return nil
	}

	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tTENANT\tIP\tBOOT\tCPU/MEM\tINTERNET\tTTL_LEFT")
	now := time.Now()
	for _, sb := range resp.Sandboxes {
		ttlLeft := time.Until(sb.ExpiresAt).Round(time.Second)
		if sb.ExpiresAt.Before(now) {
			ttlLeft = 0
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%dms\t%d / %dMiB\t%t\t%s\n",
			sb.ID, sb.TenantID, sb.IPAddress, sb.BootTimeMs, sb.CPU, sb.MemoryMB, sb.AllowInternet, ttlLeft)
	}
	return w.Flush()
}

func runSandboxExec(_ *cobra.Command, args []string) error {
	id := args[0]
	req := sandbox.ExecRequest{
		Language:  lang,
		Code:      code,
		TimeoutMs: timeoutMs,
	}
	var res sandbox.ExecResult
	if err := doAPIRequest(http.MethodPost, "/api/sandboxes/"+url.PathEscape(id)+"/exec", req, &res); err != nil {
		return err
	}
	if res.Stdout != "" {
		fmt.Print(res.Stdout)
		if !strings.HasSuffix(res.Stdout, "\n") {
			fmt.Println()
		}
	}
	if res.Stderr != "" {
		fmt.Fprint(os.Stderr, res.Stderr)
		if !strings.HasSuffix(res.Stderr, "\n") {
			fmt.Fprintln(os.Stderr)
		}
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("command exited with code %d (duration=%dms timed_out=%t)", res.ExitCode, res.DurationMs, res.TimedOut)
	}
	return nil
}

func runSandboxRunOnce(_ *cobra.Command, _ []string) error {
	allowInternet := !noInternet
	req := sandbox.RunOnceRequest{
		TenantID:      tenant,
		Language:      lang,
		Code:          code,
		CPU:           cpus,
		MemoryMB:      mem,
		TimeoutMs:     timeoutMs,
		AllowInternet: &allowInternet,
	}
	var res sandbox.RunOnceResult
	if err := doAPIRequest(http.MethodPost, "/api/run", req, &res); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "[StrataVM] MicroVM %s booted in %dms, executed in %dms (exit=%d)\n",
		res.SandboxID, res.BootTimeMs, res.DurationMs, res.ExitCode)
	if res.Stdout != "" {
		fmt.Print(res.Stdout)
		if !strings.HasSuffix(res.Stdout, "\n") {
			fmt.Println()
		}
	}
	if res.Stderr != "" {
		fmt.Fprint(os.Stderr, res.Stderr)
		if !strings.HasSuffix(res.Stderr, "\n") {
			fmt.Fprintln(os.Stderr)
		}
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("command exited with code %d", res.ExitCode)
	}
	return nil
}

func runSandboxKill(_ *cobra.Command, args []string) error {
	if killAll {
		var out struct {
			Destroyed int `json:"destroyed"`
		}
		if err := doAPIRequest(http.MethodDelete, "/api/sandboxes", nil, &out); err != nil {
			return err
		}
		fmt.Printf("Destroyed %d sandbox(es).\n", out.Destroyed)
		return nil
	}
	if len(args) == 0 {
		return errors.New("provide a <sandbox-id> or pass --all")
	}
	id := args[0]
	if err := doAPIRequest(http.MethodDelete, "/api/sandboxes/"+url.PathEscape(id), nil, nil); err != nil {
		return err
	}
	fmt.Printf("Destroyed sandbox %s.\n", id)
	return nil
}
