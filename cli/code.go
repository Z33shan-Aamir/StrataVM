package cli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Z33shan-Aamir/StrataVM/sandbox"
	"github.com/spf13/cobra"
)

const (
	openRouterEndpoint  = "https://openrouter.ai/api/v1/chat/completions"
	defaultHarnessModel = "google/gemini-3.5-flash-lite"
)

var (
	codeDir       string
	codeOutDir    string
	codeSandbox   string
	codeModel     string
	codeAPIKey    string
	codeMaxTurns  int
	codeKeepVM    bool
	codeAutoYes   bool
	codeNoNet     bool
	codeNoTUI     bool
	codeNoAutoExp bool
)

var codeCmd = &cobra.Command{
	Use:   "code [prompt]",
	Short: "Interactive TUI agent that codes inside a disposable Firecracker microVM and auto-exports verified changes",
	Long: `Run an autonomous coding agent inside a hardware-isolated Firecracker microVM.

The agent can read, write, and execute anything inside /workspace, but it has no
path to your host filesystem. When it finishes, StrataVM diffs the workspace
against your project, shows exactly what changed, and exports only the
added/modified files once the code verifies clean.

Every run is logged to <project>/.strata/sessions/ on the host, outside the VM.

With no prompt, the TUI opens and asks for one.`,
	Args: cobra.ArbitraryArgs,
	RunE: runCodeHarness,
}

func init() {
	codeCmd.Flags().StringVar(&codeDir, "dir", "", "Optional local project directory to copy into /workspace (skips .git, node_modules, .env secrets)")
	codeCmd.Flags().StringVar(&codeOutDir, "out", "", "Host directory to export approved files into (defaults to --dir or ./strata-export-<id>)")
	codeCmd.Flags().StringVar(&codeSandbox, "sandbox", "", "Attach to an existing sandbox ID instead of booting a fresh microVM")
	codeCmd.Flags().StringVar(&codeModel, "model", "", "OpenRouter model slug (defaults to GEMINI_MODEL or google/gemini-3.5-flash-lite)")
	codeCmd.Flags().StringVar(&codeAPIKey, "api-key", "", "OpenRouter API key (defaults to GEMINI_API_KEY from env or web/.env)")
	codeCmd.Flags().IntVar(&codeMaxTurns, "max-turns", 15, "Maximum agent tool-calling turns")
	codeCmd.Flags().BoolVar(&codeKeepVM, "keep", false, "Keep the microVM alive after exit instead of destroying it")
	codeCmd.Flags().BoolVarP(&codeAutoYes, "yes", "y", false, "Skip the export confirmation prompt (still requires a verified run)")
	codeCmd.Flags().BoolVar(&codeNoNet, "no-internet", false, "Run the microVM completely air-gapped (no outbound internet)")
	codeCmd.Flags().BoolVar(&codeNoTUI, "no-tui", false, "Disable the interactive TUI and stream plain log lines instead")
	codeCmd.Flags().BoolVar(&codeNoAutoExp, "no-auto-export", false, "Always ask before exporting, even when the run verified clean")
	rootCmd.AddCommand(codeCmd)
}

func loadEnvFallback(key string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	for _, path := range []string{".env", filepath.Join("web", ".env")} {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			k, v, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			if strings.TrimSpace(k) == key {
				v = strings.TrimSpace(v)
				v = strings.Trim(v, `"'`)
				if v != "" {
					return v
				}
			}
		}
	}
	return ""
}

func resolveHarnessModel(raw string) string {
	m := strings.TrimSpace(raw)
	if m == "" {
		m = loadEnvFallback("GEMINI_MODEL")
	}
	if m == "" {
		return defaultHarnessModel
	}
	if strings.Contains(m, "/") {
		return m
	}
	if strings.HasPrefix(strings.ToLower(m), "gemini-") {
		return "google/" + m
	}
	return m
}

// shouldSkipHostEntry excludes VCS metadata, dependency caches, and sensitive
// credential/secret files so host secrets never enter an untrusted AI microVM.
func shouldSkipHostEntry(name string, isDir bool) bool {
	lower := strings.ToLower(name)
	if isDir {
		switch lower {
		case ".git", ".strata", ".svelte-kit", ".next", ".nuxt", ".cache",
			".pytest_cache", ".mypy_cache", ".ruff_cache", ".tox", ".gradle",
			".idea", ".vscode", "__pycache__", "node_modules", "venv", ".venv",
			"dist", "build", "target", "coverage", ".terraform":
			return true
		}
		return false
	}
	switch lower {
	case ".ds_store", "thumbs.db", ".coverage", ".python_version":
		return true
	}
	if lower == ".env" || strings.HasPrefix(lower, ".env.") {
		return true
	}
	if lower == "strata-export" || strings.HasPrefix(lower, "strata-export-") {
		return true
	}
	if strings.HasSuffix(lower, ".pem") ||
		strings.HasSuffix(lower, ".key") ||
		strings.HasPrefix(lower, "id_rsa") ||
		strings.HasPrefix(lower, "id_ed25519") ||
		lower == ".npmrc" ||
		lower == ".netrc" {
		return true
	}
	return false
}

// packHostDir archives dir into a .tar.gz buffer and returns a map of relative
// POSIX paths to their SHA-256 digests so we can compute an exact diff later.
func packHostDir(dir string) ([]byte, map[string][32]byte, int, error) {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, nil, 0, err
	}
	info, err := os.Stat(absDir)
	if err != nil {
		return nil, nil, 0, err
	}
	if !info.IsDir() {
		return nil, nil, 0, fmt.Errorf("%s is not a directory", dir)
	}

	var buf bytes.Buffer
	gzw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gzw)
	hashes := make(map[string][32]byte)
	skippedSecrets := 0
	var totalBytes int64

	const maxPackBytes = 20 << 20
	err = filepath.WalkDir(absDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || path == absDir {
			return nil
		}
		if shouldSkipHostEntry(d.Name(), d.IsDir()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			skippedSecrets++
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}

		rel, relErr := filepath.Rel(absDir, path)
		if relErr != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)

		fi, fiErr := d.Info()
		if fiErr != nil {
			return nil
		}
		if d.IsDir() {
			return tw.WriteHeader(&tar.Header{
				Name:     relSlash + "/",
				Mode:     0755,
				Typeflag: tar.TypeDir,
				ModTime:  fi.ModTime().UTC(),
			})
		}
		if !fi.Mode().IsRegular() {
			return nil
		}
		totalBytes += fi.Size()
		if totalBytes > maxPackBytes {
			return fmt.Errorf("project exceeds 20 MiB import cap")
		}
		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		hashes[relSlash] = sha256.Sum256(raw)

		mode := int64(0644)
		if fi.Mode().Perm()&0111 != 0 {
			mode = 0755
		}
		if err := tw.WriteHeader(&tar.Header{
			Name:     relSlash,
			Size:     int64(len(raw)),
			Mode:     mode,
			Typeflag: tar.TypeReg,
			ModTime:  fi.ModTime().UTC(),
		}); err != nil {
			return err
		}
		_, err = tw.Write(raw)
		return err
	})
	if err != nil {
		_ = tw.Close()
		_ = gzw.Close()
		return nil, nil, skippedSecrets, err
	}
	if err := tw.Close(); err != nil {
		_ = gzw.Close()
		return nil, nil, skippedSecrets, err
	}
	if err := gzw.Close(); err != nil {
		return nil, nil, skippedSecrets, err
	}
	return buf.Bytes(), hashes, skippedSecrets, nil
}

type exportedFile struct {
	Path string
	Data []byte
	Mode os.FileMode
	Hash [32]byte
}

func unpackArchiveInMemory(tarGz []byte) ([]exportedFile, error) {
	gzr, err := gzip.NewReader(bytes.NewReader(tarGz))
	if err != nil {
		return nil, fmt.Errorf("read gzip export: %w", err)
	}
	defer gzr.Close()

	tr := tar.NewReader(gzr)
	var files []exportedFile
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read tar export: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		clean := filepath.ToSlash(filepath.Clean(hdr.Name))
		if clean == "." || strings.HasPrefix(clean, "/") || strings.HasPrefix(clean, "../") || strings.Contains(clean, "/../") {
			return nil, fmt.Errorf("unsafe archive path rejected: %s", hdr.Name)
		}
		raw, err := io.ReadAll(tr)
		if err != nil {
			return nil, err
		}
		perm := os.FileMode(0644)
		if hdr.Mode&0111 != 0 {
			perm = 0755
		}
		files = append(files, exportedFile{
			Path: clean,
			Data: raw,
			Mode: perm,
			Hash: sha256.Sum256(raw),
		})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files, nil
}

type workspaceDiff struct {
	Added     []exportedFile
	Modified  []exportedFile
	Deleted   []string
	Unchanged int
}

func computeWorkspaceDiff(baseline map[string][32]byte, exported []exportedFile) workspaceDiff {
	var diff workspaceDiff
	seen := make(map[string]struct{}, len(exported))
	for _, f := range exported {
		seen[f.Path] = struct{}{}
		origHash, existed := baseline[f.Path]
		if !existed {
			diff.Added = append(diff.Added, f)
		} else if origHash != f.Hash {
			diff.Modified = append(diff.Modified, f)
		} else {
			diff.Unchanged++
		}
	}
	for origPath := range baseline {
		if _, ok := seen[origPath]; !ok {
			diff.Deleted = append(diff.Deleted, origPath)
		}
	}
	sort.Strings(diff.Deleted)
	return diff
}

func writeExportedFiles(outDir string, files []exportedFile) error {
	absOut, err := filepath.Abs(outDir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(absOut, 0755); err != nil {
		return err
	}
	for _, f := range files {
		target := filepath.Join(absOut, filepath.FromSlash(f.Path))
		if !strings.HasPrefix(target, absOut+string(os.PathSeparator)) {
			return fmt.Errorf("refusing to write outside target dir: %s", f.Path)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
			return err
		}
		if err := os.WriteFile(target, f.Data, f.Mode); err != nil {
			return err
		}
	}
	return nil
}

// OpenRouter tool-calling request/response types
type orToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

func harnessToolDefs() []map[string]any {
	return []map[string]any{
		{
			"type": "function",
			"function": map[string]any{
				"name":        "execute_code",
				"description": "Compile and/or execute code inside the isolated Firecracker microVM (/workspace). Supports python, node, cpp, c, go, bash, sh.",
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"language": map[string]any{"type": "string", "description": "python, node, cpp, c, go, bash, or sh"},
						"code":     map[string]any{"type": "string", "description": "Source code to run"},
					},
					"required": []string{"language", "code"},
				},
			},
		},
		{
			"type": "function",
			"function": map[string]any{
				"name":        "execute_shell",
				"description": "Run a short-lived bash command inside /workspace (e.g. run tests, inspect files, install packages).",
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"command": map[string]any{"type": "string", "description": "Bash command to run"},
					},
					"required": []string{"command"},
				},
			},
		},
		{
			"type": "function",
			"function": map[string]any{
				"name":        "list_files",
				"description": "List all files currently inside /workspace in the microVM.",
				"parameters":  map[string]any{"type": "object", "properties": map[string]any{}},
			},
		},
		{
			"type": "function",
			"function": map[string]any{
				"name":        "read_file",
				"description": "Read a file inside /workspace.",
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path": map[string]any{"type": "string", "description": "Relative path inside /workspace"},
					},
					"required": []string{"path"},
				},
			},
		},
		{
			"type": "function",
			"function": map[string]any{
				"name":        "write_file",
				"description": "Create or overwrite a file inside /workspace.",
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path":    map[string]any{"type": "string", "description": "Relative path inside /workspace"},
						"content": map[string]any{"type": "string", "description": "Full UTF-8 file contents"},
					},
					"required": []string{"path", "content"},
				},
			},
		},
	}
}

func callOpenRouterChat(ctx context.Context, apiKey, model string, messages []map[string]any, withTools bool) (map[string]any, error) {
	reqBody := map[string]any{
		"model":       model,
		"messages":    messages,
		"temperature": 0.2,
	}
	if withTools {
		reqBody["tools"] = harnessToolDefs()
		reqBody["tool_choice"] = "auto"
	}
	raw, err := json.Marshal(reqBody)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, openRouterEndpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("HTTP-Referer", "http://localhost:5173")
	req.Header.Set("X-Title", "StrataVM Safe Harness CLI")

	client := &http.Client{Timeout: 90 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	var parsed map[string]any
	_ = json.Unmarshal(respBytes, &parsed)

	if resp.StatusCode >= 400 {
		if errObj, ok := parsed["error"].(map[string]any); ok {
			if msg, ok := errObj["message"].(string); ok {
				return nil, fmt.Errorf("OpenRouter error (%d): %s", resp.StatusCode, msg)
			}
		}
		return nil, fmt.Errorf("OpenRouter error (%d): %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}

	choices, ok := parsed["choices"].([]any)
	if !ok || len(choices) == 0 {
		return nil, errors.New("OpenRouter returned no choices")
	}
	first, ok := choices[0].(map[string]any)
	if !ok {
		return nil, errors.New("malformed OpenRouter choice")
	}
	msg, ok := first["message"].(map[string]any)
	if !ok {
		return nil, errors.New("malformed OpenRouter assistant message")
	}
	return msg, nil
}

func extractORText(msg map[string]any) string {
	if s, ok := msg["content"].(string); ok {
		return strings.TrimSpace(s)
	}
	if parts, ok := msg["content"].([]any); ok {
		var sb strings.Builder
		for _, p := range parts {
			if pm, ok := p.(map[string]any); ok {
				if txt, ok := pm["text"].(string); ok {
					sb.WriteString(txt)
				}
			}
		}
		return strings.TrimSpace(sb.String())
	}
	return ""
}

func extractORToolCalls(msg map[string]any) []orToolCall {
	rawCalls, ok := msg["tool_calls"]
	if !ok || rawCalls == nil {
		return nil
	}
	b, err := json.Marshal(rawCalls)
	if err != nil {
		return nil
	}
	var calls []orToolCall
	if err := json.Unmarshal(b, &calls); err != nil {
		return nil
	}
	return calls
}

func uploadWorkspaceArchive(sandboxID string, archive []byte) (*sandbox.ImportResult, error) {
	base := strings.TrimRight(apiURL, "/")
	req, err := http.NewRequest(http.MethodPost, base+"/api/sandboxes/"+url.PathEscape(sandboxID)+"/workspace/import", bytes.NewReader(archive))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/gzip")

	client := &http.Client{Timeout: 60 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("import workspace (%d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out sandbox.ImportResult
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func downloadWorkspaceArchive(sandboxID string) ([]byte, error) {
	base := strings.TrimRight(apiURL, "/")
	client := &http.Client{Timeout: 60 * time.Second}
	resp, err := client.Get(base + "/api/sandboxes/" + url.PathEscape(sandboxID) + "/workspace/export")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 55<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("export workspace (%d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return body, nil
}

func truncateOneLine(s string, maxLen int) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "\n", " ")
	if len(s) > maxLen {
		return s[:maxLen] + "..."
	}
	return s
}
