package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"
	"unsafe"
)

const (
	defaultTimeoutMs      = 15000
	maxTimeoutMs          = 60000
	maxOutputBytes        = 1 << 20 // 1 MiB per stream
	maxServiceLogSize     = 64 << 10
	maxFileReadBytes      = 5 << 20 // 5 MiB max file read over JSON
	maxListedFiles        = 300
	maxImportArchiveBytes = 25 << 20 // 25 MiB compressed upload cap
	maxExtractBytes       = 50 << 20 // 50 MiB decompressed zip-bomb cap
	maxArchiveFiles       = 2000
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

type StartServiceRequest struct {
	Name     string            `json:"name"`
	Port     int               `json:"port"`
	Language string            `json:"language"`
	Code     string            `json:"code"`
	Command  []string          `json:"command"`
	Env      map[string]string `json:"env"`
	WorkDir  string            `json:"workdir"`
}

type ServiceInfo struct {
	Name      string    `json:"name"`
	Port      int       `json:"port"`
	PID       int       `json:"pid"`
	Status    string    `json:"status"`
	ExitCode  int       `json:"exit_code,omitempty"`
	StartedAt time.Time `json:"started_at"`
	Logs      string    `json:"logs"`
}

type managedService struct {
	mu        sync.Mutex
	name      string
	port      int
	pid       int
	startedAt time.Time
	status    string
	exitCode  int
	logs      *cappedBuffer
	doneCh    chan struct{}
}

func (s *managedService) snapshot() ServiceInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return ServiceInfo{
		Name:      s.name,
		Port:      s.port,
		PID:       s.pid,
		Status:    s.status,
		ExitCode:  s.exitCode,
		StartedAt: s.startedAt,
		Logs:      s.logs.String(),
	}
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
	svcMu       sync.Mutex
	services    map[string]*managedService
}

func NewAgent(workspace string) (*Agent, error) {
	abs, err := filepath.Abs(workspace)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(abs, 0755); err != nil {
		return nil, err
	}
	return &Agent{
		workspace: abs,
		services:  make(map[string]*managedService),
	}, nil
}

func (a *Agent) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", a.handleHealth)
	mux.HandleFunc("POST /exec", a.handleExec)
	mux.HandleFunc("GET /files", a.handleListFiles)
	mux.HandleFunc("GET /files/content", a.handleReadFile)
	mux.HandleFunc("POST /files", a.handleWriteFile)
	mux.HandleFunc("DELETE /files", a.handleDeleteFile)
	mux.HandleFunc("GET /workspace/export", a.handleExportWorkspace)
	mux.HandleFunc("POST /workspace/import", a.handleImportWorkspace)
	mux.HandleFunc("GET /services", a.handleListServices)
	mux.HandleFunc("POST /services", a.handleStartService)
	mux.HandleFunc("DELETE /services", a.handleStopService)
	mux.HandleFunc("/proxy/", a.handleProxy)
	return mux
}

func (a *Agent) hasRunningServices() bool {
	a.svcMu.Lock()
	defer a.svcMu.Unlock()
	for _, s := range a.services {
		s.mu.Lock()
		running := s.status == "running"
		s.mu.Unlock()
		if running {
			return true
		}
	}
	return false
}

func (a *Agent) reapOrphansIfIdle() {
	if os.Getpid() != 1 {
		return
	}
	a.reapMu.Lock()
	defer a.reapMu.Unlock()
	if a.activeExecs.Load() != 0 || a.hasRunningServices() {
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

func detectRuntimes() []string {
	var runtimes []string
	if _, err := exec.LookPath("python3"); err == nil {
		runtimes = append(runtimes, "python")
	} else if _, err := exec.LookPath("python"); err == nil {
		runtimes = append(runtimes, "python")
	}
	if _, err := exec.LookPath("node"); err == nil {
		runtimes = append(runtimes, "node")
	}
	if _, err := exec.LookPath("g++"); err == nil {
		runtimes = append(runtimes, "cpp")
	}
	if _, err := exec.LookPath("gcc"); err == nil {
		runtimes = append(runtimes, "c")
	}
	if _, err := exec.LookPath("go"); err == nil {
		runtimes = append(runtimes, "go")
	}
	if _, err := exec.LookPath("bash"); err == nil {
		runtimes = append(runtimes, "bash")
	}
	runtimes = append(runtimes, "sh")
	return runtimes
}

func (a *Agent) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "ok",
		"workspace": a.workspace,
		"runtimes":  detectRuntimes(),
	})
}

func resolveCommand(req ExecRequest) ([]string, func(), error) {
	noop := func() {}
	if len(req.Command) > 0 {
		return req.Command, noop, nil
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
		return []string{pyBin, "-u", "-c", req.Code}, noop, nil
	case "javascript", "js", "node", "nodejs":
		return []string{"node", "-e", req.Code}, noop, nil
	case "sh", "shell":
		return []string{"/bin/sh", "-c", req.Code}, noop, nil
	case "bash":
		if _, err := exec.LookPath("bash"); err == nil {
			return []string{"bash", "-c", req.Code}, noop, nil
		}
		return []string{"/bin/sh", "-c", req.Code}, noop, nil
	case "cpp", "c++":
		tmpDir, err := os.MkdirTemp("", "strata-cpp-*")
		if err != nil {
			return nil, noop, fmt.Errorf("create temp dir for C++: %w", err)
		}
		src := filepath.Join(tmpDir, "main.cpp")
		bin := filepath.Join(tmpDir, "app")
		if err := os.WriteFile(src, []byte(req.Code), 0644); err != nil {
			_ = os.RemoveAll(tmpDir)
			return nil, noop, fmt.Errorf("write C++ source: %w", err)
		}
		cleanup := func() { _ = os.RemoveAll(tmpDir) }
		cmdStr := fmt.Sprintf("g++ -O2 -std=c++20 -o %q %q && exec %q", bin, src, bin)
		return []string{"/bin/sh", "-c", cmdStr}, cleanup, nil
	case "c":
		tmpDir, err := os.MkdirTemp("", "strata-c-*")
		if err != nil {
			return nil, noop, fmt.Errorf("create temp dir for C: %w", err)
		}
		src := filepath.Join(tmpDir, "main.c")
		bin := filepath.Join(tmpDir, "app")
		if err := os.WriteFile(src, []byte(req.Code), 0644); err != nil {
			_ = os.RemoveAll(tmpDir)
			return nil, noop, fmt.Errorf("write C source: %w", err)
		}
		cleanup := func() { _ = os.RemoveAll(tmpDir) }
		cmdStr := fmt.Sprintf("gcc -O2 -o %q %q && exec %q", bin, src, bin)
		return []string{"/bin/sh", "-c", cmdStr}, cleanup, nil
	case "go", "golang":
		tmpDir, err := os.MkdirTemp("", "strata-go-*")
		if err != nil {
			return nil, noop, fmt.Errorf("create temp dir for Go: %w", err)
		}
		src := filepath.Join(tmpDir, "main.go")
		bin := filepath.Join(tmpDir, "app")
		if err := os.WriteFile(src, []byte(req.Code), 0644); err != nil {
			_ = os.RemoveAll(tmpDir)
			return nil, noop, fmt.Errorf("write Go source: %w", err)
		}
		cleanup := func() { _ = os.RemoveAll(tmpDir) }
		cmdStr := fmt.Sprintf("go build -o %q %q && exec %q", bin, src, bin)
		return []string{"/bin/sh", "-c", cmdStr}, cleanup, nil
	default:
		return nil, noop, fmt.Errorf("unsupported language %q (supported: python, node, cpp, c, go, bash, sh)", req.Language)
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

	argv, cleanupCmd, err := resolveCommand(req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	defer cleanupCmd()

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

func shouldSkipWorkspaceDir(name string) bool {
	return name == ".git" ||
		name == "node_modules" ||
		name == "__pycache__" ||
		name == ".venv" ||
		strings.HasPrefix(name, ".run-")
}

func (a *Agent) handleExportWorkspace(w http.ResponseWriter, _ *http.Request) {
	var buf bytes.Buffer
	gzw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gzw)

	var totalBytes int64
	fileCount := 0

	walkErr := filepath.WalkDir(a.workspace, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == a.workspace {
			return nil
		}
		if d.IsDir() && shouldSkipWorkspaceDir(d.Name()) {
			return filepath.SkipDir
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}

		rel, relErr := filepath.Rel(a.workspace, path)
		if relErr != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)

		info, infoErr := d.Info()
		if infoErr != nil {
			return nil
		}

		if d.IsDir() {
			hdr := &tar.Header{
				Name:     relSlash + "/",
				Mode:     0755,
				Typeflag: tar.TypeDir,
				ModTime:  info.ModTime().UTC(),
			}
			return tw.WriteHeader(hdr)
		}

		if !info.Mode().IsRegular() {
			return nil
		}
		fileCount++
		if fileCount > maxArchiveFiles {
			return fmt.Errorf("workspace exceeds %d exported files limit", maxArchiveFiles)
		}
		totalBytes += info.Size()
		if totalBytes > maxExtractBytes {
			return fmt.Errorf("workspace exceeds %d MiB export size limit", maxExtractBytes>>20)
		}

		mode := int64(0644)
		if info.Mode().Perm()&0111 != 0 {
			mode = 0755
		}
		hdr := &tar.Header{
			Name:     relSlash,
			Size:     info.Size(),
			Mode:     mode,
			Typeflag: tar.TypeReg,
			ModTime:  info.ModTime().UTC(),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		_, copyErr := io.CopyN(tw, f, info.Size())
		_ = f.Close()
		return copyErr
	})

	if walkErr != nil {
		_ = tw.Close()
		_ = gzw.Close()
		writeErr(w, http.StatusRequestEntityTooLarge, walkErr.Error())
		return
	}
	if err := tw.Close(); err != nil {
		_ = gzw.Close()
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("finalize tar: %v", err))
		return
	}
	if err := gzw.Close(); err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("finalize gzip: %v", err))
		return
	}

	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", `attachment; filename="workspace.tar.gz"`)
	w.Header().Set("Content-Length", strconv.Itoa(buf.Len()))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}

func (a *Agent) handleImportWorkspace(w http.ResponseWriter, r *http.Request) {
	body := http.MaxBytesReader(w, r.Body, maxImportArchiveBytes)
	gzr, err := gzip.NewReader(body)
	if err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("invalid gzip archive: %v", err))
		return
	}
	defer gzr.Close()

	tr := tar.NewReader(gzr)
	var totalBytes int64
	importedFiles := 0

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("corrupt tar stream: %v", err))
			return
		}

		if hdr.Typeflag == tar.TypeSymlink || hdr.Typeflag == tar.TypeLink {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("symlinks are not permitted in workspace import (%s)", hdr.Name))
			return
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeDir {
			continue
		}

		rawName := strings.TrimSpace(hdr.Name)
		if rawName == "" || rawName == "." || rawName == "./" {
			continue
		}
		if strings.HasPrefix(rawName, "/") || strings.HasPrefix(rawName, "\\") {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("absolute path rejected: %s", rawName))
			return
		}
		for _, seg := range strings.Split(filepath.ToSlash(rawName), "/") {
			if seg == ".." {
				writeErr(w, http.StatusBadRequest, fmt.Sprintf("path traversal rejected: %s", rawName))
				return
			}
		}

		target, pathErr := a.safePath(rawName)
		if pathErr != nil || target == a.workspace {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("invalid archive path: %s", rawName))
			return
		}

		if hdr.Typeflag == tar.TypeDir {
			if err := os.MkdirAll(target, 0755); err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			continue
		}

		importedFiles++
		if importedFiles > maxArchiveFiles {
			writeErr(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("archive exceeds %d file limit", maxArchiveFiles))
			return
		}
		if hdr.Size < 0 || totalBytes+hdr.Size > maxExtractBytes {
			writeErr(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("archive exceeds %d MiB decompressed limit", maxExtractBytes>>20))
			return
		}

		if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}

		perm := os.FileMode(0644)
		if hdr.Mode&0111 != 0 {
			perm = 0755
		}
		f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		written, copyErr := io.Copy(f, io.LimitReader(tr, maxExtractBytes-totalBytes+1))
		closeErr := f.Close()
		if copyErr != nil {
			writeErr(w, http.StatusInternalServerError, fmt.Sprintf("extract %s: %v", rawName, copyErr))
			return
		}
		if closeErr != nil {
			writeErr(w, http.StatusInternalServerError, closeErr.Error())
			return
		}
		totalBytes += written
		if totalBytes > maxExtractBytes {
			writeErr(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("archive exceeds %d MiB decompressed limit", maxExtractBytes>>20))
			return
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"imported_files": importedFiles,
		"bytes":          totalBytes,
	})
}

func (a *Agent) stopServiceByName(name string) bool {
	a.svcMu.Lock()
	svc, ok := a.services[name]
	if ok {
		delete(a.services, name)
	}
	a.svcMu.Unlock()
	if !ok {
		return false
	}
	if svc.pid > 0 {
		_ = syscall.Kill(-svc.pid, syscall.SIGKILL)
	}
	select {
	case <-svc.doneCh:
	case <-time.After(500 * time.Millisecond):
	}
	return true
}

func (a *Agent) handleStartService(w http.ResponseWriter, r *http.Request) {
	var req StartServiceRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("invalid request JSON: %v", err))
		return
	}
	if len(req.Command) == 0 && strings.TrimSpace(req.Code) == "" {
		writeErr(w, http.StatusBadRequest, "either 'code' or 'command' is required")
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "webapp"
	}
	if strings.ContainsAny(name, `/\ `) {
		writeErr(w, http.StatusBadRequest, "invalid service name")
		return
	}
	if req.Port != 0 && (req.Port < 1024 || req.Port > 65535 || req.Port == 8080) {
		writeErr(w, http.StatusBadRequest, "port must be between 1024 and 65535 (excluding guest-agent port 8080)")
		return
	}

	argv, cleanupCmd, err := resolveCommand(ExecRequest{
		Language: req.Language,
		Code:     req.Code,
		Command:  req.Command,
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	workDir := a.workspace
	if req.WorkDir != "" {
		workDir, err = a.safePath(req.WorkDir)
		if err != nil {
			cleanupCmd()
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := os.MkdirAll(workDir, 0755); err != nil {
			cleanupCmd()
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}

	// Replace any existing service with the same name so re-runs bind cleanly.
	a.stopServiceByName(name)

	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = workDir
	cmd.Env = append(os.Environ(), "PYTHONUNBUFFERED=1", "PYTHONDONTWRITEBYTECODE=1", "NODE_NO_WARNINGS=1")
	if req.Port > 0 {
		cmd.Env = append(cmd.Env, fmt.Sprintf("PORT=%d", req.Port))
	}
	for k, v := range req.Env {
		if k != "" && !strings.Contains(k, "=") {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}

	logs := newCappedBuffer(maxServiceLogSize)
	cmd.Stdout = logs
	cmd.Stderr = logs
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	if err := cmd.Start(); err != nil {
		cleanupCmd()
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("failed to start service: %v", err))
		return
	}

	svc := &managedService{
		name:      name,
		port:      req.Port,
		pid:       cmd.Process.Pid,
		startedAt: time.Now().UTC(),
		status:    "running",
		logs:      logs,
		doneCh:    make(chan struct{}),
	}

	a.svcMu.Lock()
	a.services[name] = svc
	a.svcMu.Unlock()

	go func() {
		defer cleanupCmd()
		waitErr := cmd.Wait()
		code := 0
		if waitErr != nil {
			var exitErr *exec.ExitError
			if errors.As(waitErr, &exitErr) {
				code = exitErr.ExitCode()
			} else {
				code = -1
			}
		}
		svc.mu.Lock()
		svc.status = "exited"
		svc.exitCode = code
		svc.mu.Unlock()
		close(svc.doneCh)
	}()

	// Wait for port readiness or fast-fail crash detection (allow extra compile time for Go/C++).
	if req.Port > 0 {
		waitDur := 8 * time.Second
		langLower := strings.ToLower(strings.TrimSpace(req.Language))
		if langLower == "go" || langLower == "golang" || langLower == "cpp" || langLower == "c++" || langLower == "c" {
			waitDur = 15 * time.Second
		}
		deadline := time.Now().Add(waitDur)
		v4Addr := fmt.Sprintf("127.0.0.1:%d", req.Port)
		v6Addr := fmt.Sprintf("[::1]:%d", req.Port)
		ready := false
		for time.Now().Before(deadline) {
			select {
			case <-svc.doneCh:
				snap := svc.snapshot()
				writeErr(w, http.StatusBadRequest, fmt.Sprintf("service %q exited early (code %d): %s", name, snap.ExitCode, strings.TrimSpace(snap.Logs)))
				return
			default:
			}
			for _, addr := range []string{v4Addr, v6Addr} {
				conn, dialErr := net.DialTimeout("tcp", addr, 100*time.Millisecond)
				if dialErr == nil {
					_ = conn.Close()
					ready = true
					break
				}
			}
			if ready {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if !ready {
			snap := svc.snapshot()
			a.stopServiceByName(name)
			logOut := strings.TrimSpace(snap.Logs)
			if logOut == "" {
				logOut = "(no stdout/stderr output captured)"
			}
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("service %q did not open port %d within %s: %s", name, req.Port, waitDur, logOut))
			return
		}
	} else {
		select {
		case <-svc.doneCh:
			snap := svc.snapshot()
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("service %q exited early (code %d): %s", name, snap.ExitCode, strings.TrimSpace(snap.Logs)))
			return
		case <-time.After(150 * time.Millisecond):
		}
	}

	writeJSON(w, http.StatusOK, svc.snapshot())
}

func (a *Agent) handleListServices(w http.ResponseWriter, _ *http.Request) {
	a.svcMu.Lock()
	list := make([]ServiceInfo, 0, len(a.services))
	for _, s := range a.services {
		list = append(list, s.snapshot())
	}
	a.svcMu.Unlock()

	sort.Slice(list, func(i, j int) bool {
		return list[i].StartedAt.After(list[j].StartedAt)
	})
	writeJSON(w, http.StatusOK, map[string]any{"services": list})
}

func (a *Agent) handleStopService(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		writeErr(w, http.StatusBadRequest, "missing 'name' query parameter")
		return
	}
	if !a.stopServiceByName(name) {
		writeErr(w, http.StatusNotFound, fmt.Sprintf("service %q not found", name))
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"stopped": name})
}

// handleProxy forwards /proxy/<port>/<subpath> to local guest services bound to
// 127.0.0.1, ::1, or 0.0.0.0 so host previews work even when a server binds only
// to localhost instead of 0.0.0.0.
func (a *Agent) handleProxy(w http.ResponseWriter, r *http.Request) {
	trimmed := strings.TrimPrefix(r.URL.Path, "/proxy/")
	parts := strings.SplitN(trimmed, "/", 2)
	port, err := strconv.Atoi(parts[0])
	if err != nil || port < 1024 || port > 65535 || port == 8080 {
		writeErr(w, http.StatusBadRequest, "proxy port must be between 1024 and 65535 (excluding 8080)")
		return
	}

	subPath := "/"
	if len(parts) == 2 && parts[1] != "" {
		subPath = "/" + parts[1]
	}

	target := &url.URL{
		Scheme: "http",
		Host:   fmt.Sprintf("127.0.0.1:%d", port),
	}

	dialer := &net.Dialer{Timeout: 2 * time.Second}
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.URL.Path = subPath
			pr.Out.URL.RawPath = ""
			pr.Out.URL.RawQuery = r.URL.RawQuery
			pr.Out.Host = target.Host
		},
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				conn, err4 := dialer.DialContext(ctx, "tcp4", fmt.Sprintf("127.0.0.1:%d", port))
				if err4 == nil {
					return conn, nil
				}
				conn6, err6 := dialer.DialContext(ctx, "tcp6", fmt.Sprintf("[::1]:%d", port))
				if err6 == nil {
					return conn6, nil
				}
				return nil, err4
			},
			ResponseHeaderTimeout: 30 * time.Second,
		},
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Del("X-Frame-Options")
			return nil
		},
		ErrorHandler: func(rw http.ResponseWriter, _ *http.Request, proxyErr error) {
			writeErr(rw, http.StatusBadGateway, fmt.Sprintf("guest loopback proxy to port %d failed: %v", port, proxyErr))
		},
	}

	rp.ServeHTTP(w, r)
}

// seedKernelEntropy credits the guest Linux kernel CRNG immediately at boot
// via RNDADDENTROPY using the 512-bit host CSPRNG seed passed on /proc/cmdline
// (strata.seed=<hex>). Without this, Linux 4.14 inside Firecracker without
// virtio-rng can take 5+ minutes to initialize CRNG, causing Node.js/OpenSSL
// getrandom() calls to block indefinitely on fresh microVMs.
func seedKernelEntropy() {
	if os.Geteuid() != 0 {
		return
	}

	const rndAddEntropy = 0x40085203 // _IOW('R', 0x03, int[2])
	type randPoolInfo struct {
		entropyCount int32
		bufSize      int32
		buf          [64]byte
	}

	var info randPoolInfo
	info.entropyCount = 512
	info.bufSize = 64

	// Fill with host-provided cryptographic seed from /proc/cmdline if present.
	seededFromCmdline := false
	if raw, err := os.ReadFile("/proc/cmdline"); err == nil {
		for _, tok := range strings.Fields(string(raw)) {
			if strings.HasPrefix(tok, "strata.seed=") {
				hexStr := strings.TrimPrefix(tok, "strata.seed=")
				if decoded, decErr := hex.DecodeString(hexStr); decErr == nil && len(decoded) > 0 {
					copy(info.buf[:], decoded)
					seededFromCmdline = true
					break
				}
			}
		}
	}
	if !seededFromCmdline {
		// Fallback mix of nanosecond clock & PID so CRNG still unblocks even without strata.seed.
		now := uint64(time.Now().UnixNano())
		pid := uint64(os.Getpid())
		for i := 0; i < 64; i += 8 {
			now ^= now << 13
			now ^= now >> 7
			now ^= now << 17
			binary.LittleEndian.PutUint64(info.buf[i:i+8], now^(pid*uint64(i+1)))
		}
	}

	f, err := os.OpenFile("/dev/urandom", os.O_WRONLY, 0)
	if err != nil {
		log.Printf("warning: could not open /dev/urandom for CRNG seeding: %v", err)
		return
	}
	defer f.Close()

	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), rndAddEntropy, uintptr(unsafe.Pointer(&info)))
	if errno != 0 {
		log.Printf("warning: RNDADDENTROPY ioctl failed: %v", errno)
		return
	}
	log.Printf("Guest kernel CRNG seeded (512 bits, host_seed=%t)", seededFromCmdline)
}

func main() {
	seedKernelEntropy()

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
