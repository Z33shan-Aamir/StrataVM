package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// strataStateDirName is the host-side dot directory that stores agent session
// logs. It lives in the user's project directory (never inside the microVM) so
// the transcript survives even if the guest is destroyed or compromised.
const strataStateDirName = ".strata"

// sessionRecord is one line of the JSONL session transcript.
type sessionRecord struct {
	TS         string `json:"ts"`
	Kind       string `json:"kind"`
	Phase      string `json:"phase,omitempty"`
	Role       string `json:"role,omitempty"`
	Text       string `json:"text,omitempty"`
	Tool       string `json:"tool,omitempty"`
	Input      string `json:"input,omitempty"`
	ExitCode   *int   `json:"exit_code,omitempty"`
	DurationMs int64  `json:"duration_ms,omitempty"`
	TimedOut   bool   `json:"timed_out,omitempty"`
	Files      int    `json:"files,omitempty"`
	OutDir     string `json:"out_dir,omitempty"`
}

// sessionMeta is the human-readable companion to a transcript.
type sessionMeta struct {
	SandboxID     string   `json:"sandbox_id"`
	Model         string   `json:"model"`
	Prompt        string   `json:"prompt"`
	ProjectDir    string   `json:"project_dir"`
	StartedAt     string   `json:"started_at"`
	EndedAt       string   `json:"ended_at,omitempty"`
	BootMs        int64    `json:"boot_ms"`
	Internet      bool     `json:"internet"`
	MaxTurns      int      `json:"max_turns"`
	Turns         int      `json:"turns"`
	Runs          int      `json:"runs"`
	FailedCmds    int      `json:"failed_commands"`
	Verified      bool     `json:"verified"`
	Added         []string `json:"added,omitempty"`
	Modified      []string `json:"modified,omitempty"`
	Deleted       []string `json:"deleted,omitempty"`
	Exported      bool     `json:"exported"`
	ExportDir     string   `json:"export_dir,omitempty"`
	ExportedFiles int      `json:"exported_files"`
	Error         string   `json:"error,omitempty"`
}

// sessionLog appends harness events to <project>/.strata/sessions/<ts>.jsonl.
type sessionLog struct {
	mu       sync.Mutex
	file     *os.File
	path     string
	stateDir string
	base     string
	started  time.Time
}

// newSessionLog creates the .strata directory tree and opens a fresh
// transcript. Errors are returned so callers can decide to continue without
// logging (a read-only project dir must not abort an agent run).
func newSessionLog(projectDir string) (*sessionLog, error) {
	if strings.TrimSpace(projectDir) == "" {
		return nil, errors.New("empty project directory")
	}
	stateDir := filepath.Join(projectDir, strataStateDirName)
	sessDir := filepath.Join(stateDir, "sessions")
	if err := os.MkdirAll(sessDir, 0o755); err != nil {
		return nil, fmt.Errorf("create %s: %w", sessDir, err)
	}
	started := time.Now().UTC()
	base := started.Format("20060102T150405Z")
	path := filepath.Join(sessDir, base+".jsonl")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	return &sessionLog{file: f, path: path, stateDir: stateDir, base: base, started: started}, nil
}

// Path is the absolute path of the JSONL transcript.
func (s *sessionLog) Path() string {
	if s == nil {
		return ""
	}
	return s.path
}

// WriteEvent appends a single harness event. Failures are swallowed: the
// transcript is a convenience, not a correctness requirement.
func (s *sessionLog) WriteEvent(ev harnessEvent) {
	if s == nil {
		return
	}
	rec := sessionRecord{
		TS:         time.Now().UTC().Format(time.RFC3339Nano),
		Kind:       ev.Kind,
		Phase:      ev.Phase,
		Role:       ev.Role,
		Text:       ev.Text,
		Tool:       ev.Tool,
		Input:      ev.Input,
		DurationMs: ev.DurationMs,
		TimedOut:   ev.TimedOut,
		Files:      ev.Files,
		OutDir:     ev.OutDir,
	}
	// Only executed commands carry a meaningful exit code.
	if ev.IsExec {
		code := ev.ExitCode
		rec.ExitCode = &code
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.file == nil {
		return
	}
	_, _ = s.file.Write(append(raw, '\n'))
}

// WriteMeta persists the session summary next to the transcript.
func (s *sessionLog) WriteMeta(meta sessionMeta) {
	if s == nil {
		return
	}
	if meta.StartedAt == "" {
		meta.StartedAt = s.started.Format(time.RFC3339)
	}
	raw, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return
	}
	path := filepath.Join(filepath.Dir(s.path), s.base+".meta.json")
	_ = os.WriteFile(path, append(raw, '\n'), 0o644)
	// A stable pointer so `cat .strata/last-session` always shows the newest run.
	_ = os.WriteFile(filepath.Join(s.stateDir, "last-session"), []byte(s.path+"\n"), 0o644)
}

// Close flushes and closes the transcript file.
func (s *sessionLog) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.file != nil {
		_ = s.file.Close()
		s.file = nil
	}
}
