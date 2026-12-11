package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	defaultTimeoutMs = 15000
	maxTimeoutMs     = 60000
	maxOutputBytes   = 1 << 20 // 1 MiB per stream
	maxFileReadBytes = 5 << 20 // 5 MiB max file read over JSON
	maxListedFiles   = 300
)

type ExecRequest struct {
	Language  string            `json:"language"`   // "python" | "sh" | "bash"
	Code      string            `json:"code"`       // source snippet
	Command   []string          `json:"command"`    // optional raw argv override
	Env       map[string]string `json:"env"`        // optional extra env vars
	WorkDir   string            `json:"workdir"`    // optional relative dir inside workspace
	TimeoutMs int               `json:"timeout_ms"` // default 15000, max 60000
}

type ExecResponse struct {
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	ExitCode   int    `json:"exit_code"`
	DurationMs int64  `json:"duration_ms"`
	TimedOut   bool   `json:"timed_out"`
}

type FileEntry struct {
	Path    string    `json:"path"`
	Size    int64     `json:"size"`
	IsDir   bool      `json:"is_dir"`
	ModTime time.Time `json:"mod_time"`
}

type FileContentResponse struct {
	Path     string `json:"path"`
	Content  string `json:"content,omitempty"`
	Base64   string `json:"base64,omitempty"`
	IsBinary bool   `json:"is_binary"`
	Size     int64  `json:"size"`
}

type WriteFileRequest struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Base64  string `json:"base64"`
}

type cappedBuffer struct {
	mu        sync.Mutex
	buf       []byte
	limit     int
	truncated bool
}

func newCappedBuffer(limit int) *cappedBuffer {
	return &cappedBuffer{limit: limit}
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	origLen := len(p)
	remaining := c.limit - len(c.buf)
	if remaining <= 0 {
		c.truncated = true
		return origLen, nil
	}
	if len(p) > remaining {
		c.buf = append(c.buf, p[:remaining]...)
		c.truncated = true
		return origLen, nil
	}
	c.buf = append(c.buf, p...)
	return origLen, nil
}

func (c *cappedBuffer) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := string(c.buf)
	if c.truncated {
		s += "\n... [output truncated at 1 MiB]"
	}
	return s
}

type Agent struct {
	workspace   string
	activeExecs atomic.Int32
	reapMu      sync.Mutex
}

func NewAgent(workspace string) (*Agent, error) {
	abs, err := filepath.Abs(workspace)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(abs, 0755); err != nil {
		return nil, err
	}
	return &Agent{workspace: abs}, nil
}

func (a *Agent) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", a.handleHealth)
	mux.HandleFunc("POST /exec", a.handleExec)
	mux.HandleFunc("GET /files", a.handleListFiles)
	mux.HandleFunc("GET /files/content", a.handleReadFile)
	mux.HandleFunc("POST /files", a.handleWriteFile)
	mux.HandleFunc("DELETE /files", a.handleDeleteFile)
	return mux
}

func (a *Agent) reapOrphansIfIdle() {
	if os.Getpid() != 1 {
		return
	}
	a.reapMu.Lock()
	defer a.reapMu.Unlock()
	if a.activeExecs.Load() != 0 {
		return
	}
	for {
		var ws syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &ws, syscall.WNOHANG, nil)
		if pid <= 0 || err != nil {
			break
		}
	}
}

func (a *Agent) safePath(rel string) (string, error) {
	cleaned := filepath.Clean("/" + strings.TrimSpace(rel))
	target := filepath.Join(a.workspace, cleaned)
	if target != a.workspace && !strings.HasPrefix(target, a.workspace+string(os.PathSeparator)) {
		return "", errors.New("path escapes workspace")
	}
	return target, nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func (a *Agent) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{
		"status":    "ok",
		"workspace": a.workspace,
	})
}

func resolveCommand(req ExecRequest) ([]string, error) {
	if len(req.Command) > 0 {
		return req.Command, nil
	}
	lang := strings.ToLower(strings.TrimSpace(req.Language))
	if lang == "" {
		lang = "python"
	}
	switch lang {
	case "python", "python3", "py":
		pyBin := "python3"
		if _, err := exec.LookPath("python3"); err != nil {
			if _, err2 := exec.LookPath("python"); err2 == nil {
				pyBin = "python"
			}
		}
		return []string{pyBin, "-u", "-c", req.Code}, nil
	case "sh", "shell":
		return []string{"/bin/sh", "-c", req.Code}, nil
	case "bash":
		if _, err := exec.LookPath("bash"); err == nil {
			return []string{"bash", "-c", req.Code}, nil
		}
		return []string{"/bin/sh", "-c", req.Code}, nil
	default:
		return nil, fmt.Errorf("unsupported language %q (supported: python, sh, bash)", req.Language)
	}
}

func (a *Agent) handleExec(w http.ResponseWriter, r *http.Request) {
	var req ExecRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("invalid request JSON: %v", err))
		return
	}

	if len(req.Command) == 0 && strings.TrimSpace(req.Code) == "" {
		writeErr(w, http.StatusBadRequest, "either 'code' or 'command' must be provided")
		return
	}

	argv, err := resolveCommand(req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	workDir := a.workspace
	if req.WorkDir != "" {
		workDir, err = a.safePath(req.WorkDir)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := os.MkdirAll(workDir, 0755); err != nil {
			writeErr(w, http.StatusInternalServerError, fmt.Sprintf("could not create workdir: %v", err))
			return
		}
	}

	timeoutMs := req.TimeoutMs
	if timeoutMs <= 0 {
		timeoutMs = defaultTimeoutMs
	}
	if timeoutMs > maxTimeoutMs {
		timeoutMs = maxTimeoutMs
	}

	a.activeExecs.Add(1)
	defer func() {
		if a.activeExecs.Add(-1) == 0 {
			a.reapOrphansIfIdle()
		}
	}()

	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(timeoutMs)*time.Millisecond)
	defer cancel()

	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = workDir
	cmd.Env = append(os.Environ(), "PYTHONUNBUFFERED=1", "PYTHONDONTWRITEBYTECODE=1")
	for k, v := range req.Env {
		if k != "" && !strings.Contains(k, "=") {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}

	stdout := newCappedBuffer(maxOutputBytes)
	stderr := newCappedBuffer(maxOutputBytes)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	cmd.WaitDelay = 500 * time.Millisecond

	start := time.Now()
	runErr := cmd.Run()
	durationMs := time.Since(start).Milliseconds()

	// Ensure no lingering child processes remain in the process group.
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}

	timedOut := errors.Is(ctx.Err(), context.DeadlineExceeded)
	exitCode := 0
	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
			if stderr.String() == "" {
				_, _ = stderr.Write([]byte(runErr.Error()))
			}
		}
	}
	if timedOut && exitCode == 0 {
		exitCode = 124
	}

	writeJSON(w, http.StatusOK, ExecResponse{
		Stdout:     stdout.String(),
		Stderr:     stderr.String(),
		ExitCode:   exitCode,
		DurationMs: durationMs,
		TimedOut:   timedOut,
	})
}

func (a *Agent) handleListFiles(w http.ResponseWriter, _ *http.Request) {
	entries := make([]FileEntry, 0)
	_ = filepath.WalkDir(a.workspace, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == a.workspace {
			return nil
		}
		name := d.Name()
		if d.IsDir() && (name == ".git" || name == "__pycache__" || name == "node_modules" || name == ".venv") {
			return filepath.SkipDir
		}
		if len(entries) >= maxListedFiles {
			return fs.SkipAll
		}
		rel, relErr := filepath.Rel(a.workspace, path)
		if relErr != nil {
			return nil
		}
		info, infoErr := d.Info()
		if infoErr != nil {
			return nil
		}
		entries = append(entries, FileEntry{
			Path:    filepath.ToSlash(rel),
			Size:    info.Size(),
			IsDir:   d.IsDir(),
			ModTime: info.ModTime().UTC(),
		})
		return nil
	})

	writeJSON(w, http.StatusOK, map[string]any{"files": entries})
}

func (a *Agent) handleReadFile(w http.ResponseWriter, r *http.Request) {
	rel := r.URL.Query().Get("path")
	if strings.TrimSpace(rel) == "" {
		writeErr(w, http.StatusBadRequest, "missing 'path' query parameter")
		return
	}
	target, err := a.safePath(rel)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	info, err := os.Lstat(target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeErr(w, http.StatusNotFound, "file not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if info.Mode()&os.ModeSymlink != 0 {
		writeErr(w, http.StatusBadRequest, "symlinks are not permitted")
		return
	}
	if info.IsDir() {
		writeErr(w, http.StatusBadRequest, "path is a directory")
		return
	}
	if info.Size() > maxFileReadBytes {
		writeErr(w, http.StatusRequestEntityTooLarge, "file exceeds 5 MiB read limit")
		return
	}

	raw, err := os.ReadFile(target)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	cleanRel, _ := filepath.Rel(a.workspace, target)
	resp := FileContentResponse{
		Path: filepath.ToSlash(cleanRel),
		Size: int64(len(raw)),
	}
	if utf8.Valid(raw) {
		resp.Content = string(raw)
	} else {
		resp.IsBinary = true
		resp.Base64 = base64.StdEncoding.EncodeToString(raw)
	}
	writeJSON(w, http.StatusOK, resp)
}

func (a *Agent) handleWriteFile(w http.ResponseWriter, r *http.Request) {
	var req WriteFileRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("invalid request JSON: %v", err))
		return
	}
	if strings.TrimSpace(req.Path) == "" {
		writeErr(w, http.StatusBadRequest, "'path' is required")
		return
	}
	target, err := a.safePath(req.Path)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if target == a.workspace {
		writeErr(w, http.StatusBadRequest, "cannot overwrite workspace root")
		return
	}

	var data []byte
	if req.Base64 != "" {
		data, err = base64.StdEncoding.DecodeString(req.Base64)
		if err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("invalid base64 content: %v", err))
			return
		}
	} else {
		data = []byte(req.Content)
	}

	if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := os.WriteFile(target, data, 0644); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	cleanRel, _ := filepath.Rel(a.workspace, target)
	writeJSON(w, http.StatusOK, map[string]any{
		"path": filepath.ToSlash(cleanRel),
		"size": len(data),
	})
}

func (a *Agent) handleDeleteFile(w http.ResponseWriter, r *http.Request) {
	rel := r.URL.Query().Get("path")
	if strings.TrimSpace(rel) == "" {
		writeErr(w, http.StatusBadRequest, "missing 'path' query parameter")
		return
	}
	target, err := a.safePath(rel)
	if err != nil || target == a.workspace {
		writeErr(w, http.StatusBadRequest, "invalid file path")
		return
	}
	if err := os.RemoveAll(target); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"deleted": rel})
}

func main() {
	addr := flag.String("addr", "0.0.0.0:8080", "HTTP listen address")
	workspace := flag.String("workspace", "/workspace", "Workspace root directory")
	flag.Parse()

	if envAddr := os.Getenv("GUEST_AGENT_ADDR"); envAddr != "" {
		*addr = envAddr
	}
	if envWs := os.Getenv("GUEST_WORKSPACE"); envWs != "" {
		*workspace = envWs
	}

	agent, err := NewAgent(*workspace)
	if err != nil {
		log.Fatalf("guest-agent init failed: %v", err)
	}

	srv := &http.Server{
		Addr:              *addr,
		Handler:           agent.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}

	log.Printf("StrataVM guest-agent listening on %s (workspace=%s)", *addr, agent.workspace)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("guest-agent server failed: %v", err)
	}
}
