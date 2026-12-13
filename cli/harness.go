package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Z33shan-Aamir/StrataVM/sandbox"
)

// harnessSystemPrompt is the persona given to the model. It is deliberately
// explicit about the isolation boundary: the agent may do anything it likes
// inside /workspace, and nothing it does can reach the host.
const harnessSystemPrompt = `You are Strata, a disciplined software engineer running inside a hardware-isolated Firecracker KVM microVM.

Environment:
- Your only writable workspace is /workspace (Python 3.12, Node.js, C++20, Go, Bash available).
- You have tools: list_files, read_file, write_file, execute_code, execute_shell.
- The microVM is disposable. The host machine is unreachable from here.

Rules:
1. Do the work end to end. Do not ask for confirmation; make reasonable choices and proceed.
2. Verify your work before finishing: run the project's tests, or at minimum execute the code you wrote and confirm a zero exit code.
3. Never leave stray temporary files, debug prints, or commented-out experiments behind.
4. If a command fails, read the error, fix the cause, and re-run it.
5. Finish with a short summary of what you changed and what you verified. Do not call more tools in that final message.`

// Exec timeouts. The guest agent caps a single execution at 60 s, so shell
// commands (pip install, npm install, test suites) get the full budget while
// code snippets stay short enough to keep the loop responsive.
const (
	harnessCodeTimeoutMs  = 45000
	harnessShellTimeoutMs = 60000
)

// harnessConfig is the fully-resolved configuration for one harness run.
type harnessConfig struct {
	Prompt     string
	Dir        string
	OutDir     string
	SandboxID  string
	Model      string
	APIKey     string
	MaxTurns   int
	KeepVM     bool
	NoNet      bool
	AutoYes    bool
	ProjectDir string
}

// Event kinds emitted by the harness engine.
const (
	evPhase      = "phase"      // lifecycle: booting, importing, thinking, verifying, exporting
	evUser       = "user"       // prompt submitted by the human
	evAssistant  = "assistant"  // model prose
	evToolStart  = "tool_start" // tool invocation about to run
	evToolResult = "tool_result"
	evDiff       = "diff"    // workspace diff computed
	evApprove    = "approve" // waiting for the human to approve an export
	evExport     = "export"
	evInfo       = "info"
	evError      = "error"
	evDone       = "done"
)

// harnessEvent is the single unit of progress shared by the TUI renderer, the
// plain-text renderer, and the on-disk session transcript.
type harnessEvent struct {
	Kind       string
	Phase      string
	Role       string
	Text       string
	Tool       string
	Input      string
	ExitCode   int
	IsExec     bool
	DurationMs int64
	TimedOut   bool
	Files      int
	OutDir     string
	Diff       *workspaceDiff
	Err        error
	SandboxID  string
	BootMs     int64
}

// harnessSession owns the whole lifecycle: microVM provisioning, project
// import, the tool-calling agent loop, diff computation, and export. It is
// driven by either the TUI or the plain renderer, and it never touches the
// host filesystem outside the approved export directory and .strata logs.
type harnessSession struct {
	cfg  harnessConfig
	emit func(harnessEvent)
	log  *sessionLog
	meta sessionMeta

	sandboxID   string
	createdHere bool
	baseline    map[string][32]byte
	messages    []map[string]any
	skipped     int

	failures      int // consecutive failures since the last successful exec
	totalFailures int
	runs          int
	turns         int
	exported      bool
	closed        bool
}

func newHarnessSession(cfg harnessConfig, emit func(harnessEvent)) *harnessSession {
	if emit == nil {
		emit = func(harnessEvent) {}
	}
	if cfg.MaxTurns < 1 {
		cfg.MaxTurns = 15
	}
	if cfg.ProjectDir == "" {
		if cfg.Dir != "" {
			cfg.ProjectDir = cfg.Dir
		} else {
			cfg.ProjectDir, _ = os.Getwd()
		}
	}
	meta := sessionMeta{
		Model:      cfg.Model,
		Prompt:     cfg.Prompt,
		ProjectDir: cfg.ProjectDir,
		StartedAt:  time.Now().UTC().Format(time.RFC3339),
		Internet:   !cfg.NoNet,
		MaxTurns:   cfg.MaxTurns,
	}
	return &harnessSession{cfg: cfg, emit: emit, meta: meta}
}

// StartLog attaches the host-side .strata transcript. A failure here is
// reported as an info event instead of aborting the run.
func (s *harnessSession) StartLog() {
	l, err := newSessionLog(s.cfg.ProjectDir)
	if err != nil {
		s.emit(harnessEvent{Kind: evInfo, Text: "session log disabled: " + err.Error()})
		return
	}
	s.log = l
	s.emit(harnessEvent{Kind: evInfo, Text: "session log: " + relTo(s.cfg.ProjectDir, l.Path())})
}

func relTo(base, target string) string {
	if r, err := filepath.Rel(base, target); err == nil && !strings.HasPrefix(r, "..") {
		return r
	}
	return target
}

func (s *harnessSession) send(ev harnessEvent) {
	s.log.WriteEvent(ev)
	s.emit(ev)
}

func (s *harnessSession) phase(name, text string) {
	s.send(harnessEvent{Kind: evPhase, Phase: name, Text: text})
}

// Provision boots a fresh microVM (or attaches to the one named by --sandbox).
func (s *harnessSession) Provision(ctx context.Context) error {
	if id := strings.TrimSpace(s.cfg.SandboxID); id != "" {
		s.sandboxID = id
		s.meta.SandboxID = id
		s.send(harnessEvent{Kind: evPhase, Phase: "attach", Text: "Attaching to microVM " + id, SandboxID: id})
		return nil
	}

	allowNet := !s.cfg.NoNet
	s.phase("boot", fmt.Sprintf("Booting Firecracker microVM (internet=%t)", allowNet))
	var sb sandbox.SandboxInfo
	if err := doAPIRequest(http.MethodPost, "/api/sandboxes", sandbox.CreateRequest{
		TenantID:      "harness",
		CPU:           1,
		MemoryMB:      512,
		TTLSec:        900,
		AllowInternet: &allowNet,
	}, &sb); err != nil {
		return err
	}
	s.sandboxID = sb.ID
	s.createdHere = true
	s.meta.SandboxID = sb.ID
	s.meta.BootMs = sb.BootTimeMs
	s.send(harnessEvent{
		Kind:      evPhase,
		Phase:     "ready",
		Text:      fmt.Sprintf("MicroVM %s ready in %d ms (ip=%s)", sb.ID, sb.BootTimeMs, sb.IPAddress),
		SandboxID: sb.ID,
		BootMs:    sb.BootTimeMs,
	})
	return nil
}

// ImportProject copies --dir into /workspace and records the SHA-256 baseline
// used later to compute an exact diff.
func (s *harnessSession) ImportProject(ctx context.Context) error {
	if strings.TrimSpace(s.cfg.Dir) == "" {
		return nil
	}
	s.phase("import", "Packing "+s.cfg.Dir)
	archive, hashes, skipped, err := packHostDir(s.cfg.Dir)
	if err != nil {
		return fmt.Errorf("pack --dir %s: %w", s.cfg.Dir, err)
	}
	s.baseline = hashes
	s.skipped = skipped
	res, err := uploadWorkspaceArchive(s.sandboxID, archive)
	if err != nil {
		return err
	}
	s.phase("import", fmt.Sprintf("Imported %d file(s) into /workspace (skipped %d secret/env file(s))", res.ImportedFiles, skipped))
	return nil
}

// RunPrompt performs one full agent turn loop: model → tools → model … until
// the model answers without requesting tools.
func (s *harnessSession) RunPrompt(ctx context.Context, prompt string) (string, error) {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return "", errors.New("prompt cannot be empty")
	}
	s.runs++
	s.meta.Runs = s.runs
	if s.meta.Prompt == "" {
		s.meta.Prompt = prompt
	}

	if len(s.messages) == 0 {
		s.messages = append(s.messages, map[string]any{"role": "system", "content": harnessSystemPrompt})
	}
	s.messages = append(s.messages, map[string]any{"role": "user", "content": prompt})
	s.send(harnessEvent{Kind: evUser, Role: "user", Text: prompt})

	var finalAnswer string
	for turn := 0; turn < s.cfg.MaxTurns; turn++ {
		if err := ctx.Err(); err != nil {
			return finalAnswer, err
		}
		s.turns++
		s.meta.Turns = s.turns
		s.phase("thinking", fmt.Sprintf("Turn %d/%d · %s", turn+1, s.cfg.MaxTurns, s.cfg.Model))

		msg, err := callOpenRouterChat(ctx, s.cfg.APIKey, s.cfg.Model, s.messages, true)
		if err != nil {
			return finalAnswer, err
		}
		s.messages = append(s.messages, msg)

		if text := extractORText(msg); text != "" {
			s.send(harnessEvent{Kind: evAssistant, Role: "assistant", Text: text})
		}

		calls := extractORToolCalls(msg)
		if len(calls) == 0 {
			finalAnswer = extractORText(msg)
			break
		}

		for idx, call := range calls {
			if err := ctx.Err(); err != nil {
				return finalAnswer, err
			}
			callID := call.ID
			if callID == "" {
				callID = fmt.Sprintf("call_%d_%d", turn, idx)
			}
			var args map[string]any
			_ = json.Unmarshal([]byte(call.Function.Arguments), &args)
			if args == nil {
				args = map[string]any{}
			}

			s.send(harnessEvent{Kind: evToolStart, Tool: call.Function.Name, Input: previewToolInput(call.Function.Name, args)})
			out, ev := s.execTool(ctx, call.Function.Name, args)
			s.send(ev)
			if ev.IsExec {
				if ev.ExitCode != 0 || ev.TimedOut {
					s.failures++
					s.totalFailures++
				} else {
					// A green command supersedes earlier exploratory failures:
					// `pytest` missing on turn 4 must not block an export after
					// `pip install pytest` + a passing run on turn 13.
					s.failures = 0
				}
			}

			raw, _ := json.Marshal(out)
			s.messages = append(s.messages, map[string]any{
				"role":         "tool",
				"tool_call_id": callID,
				"name":         call.Function.Name,
				"content":      string(raw),
			})
		}
	}

	if finalAnswer == "" {
		s.messages = append(s.messages, map[string]any{
			"role":    "user",
			"content": "Summarize what you built and verified inside /workspace without calling more tools.",
		})
		s.phase("summarize", "Requesting final summary")
		if msg, err := callOpenRouterChat(ctx, s.cfg.APIKey, s.cfg.Model, s.messages, false); err == nil {
			finalAnswer = extractORText(msg)
			if finalAnswer != "" {
				s.send(harnessEvent{Kind: evAssistant, Role: "assistant", Text: finalAnswer})
			}
		}
	}
	return finalAnswer, nil
}

// execTool dispatches one tool call into the microVM and returns both the JSON
// payload handed back to the model and a renderable event.
func (s *harnessSession) execTool(ctx context.Context, name string, args map[string]any) (any, harnessEvent) {
	started := time.Now()
	ev := harnessEvent{Kind: evToolResult, Tool: name}

	switch name {
	case "execute_code":
		lang, _ := args["language"].(string)
		if lang == "" {
			lang = "python"
		}
		snippet, _ := args["code"].(string)
		ev.Input = fmt.Sprintf("%s · %d lines", lang, countLines(snippet))
		ev.IsExec = true

		var res sandbox.ExecResult
		err := doAPIRequest(http.MethodPost, "/api/sandboxes/"+url.PathEscape(s.sandboxID)+"/exec", sandbox.ExecRequest{
			Language:  lang,
			Code:      snippet,
			TimeoutMs: harnessCodeTimeoutMs,
		}, &res)
		ev.DurationMs = time.Since(started).Milliseconds()
		if err != nil {
			ev.ExitCode = -1
			ev.Text = err.Error()
			return map[string]any{"error": err.Error(), "exit_code": -1}, ev
		}
		ev.ExitCode = res.ExitCode
		ev.TimedOut = res.TimedOut
		ev.DurationMs = res.DurationMs
		ev.Text = summarizeExec(res)
		return res, ev

	case "execute_shell":
		cmdStr, _ := args["command"].(string)
		ev.Input = truncateOneLine(cmdStr, 96)
		ev.IsExec = true

		var res sandbox.ExecResult
		err := doAPIRequest(http.MethodPost, "/api/sandboxes/"+url.PathEscape(s.sandboxID)+"/exec", sandbox.ExecRequest{
			Language:  "bash",
			Code:      cmdStr,
			TimeoutMs: harnessShellTimeoutMs,
		}, &res)
		ev.DurationMs = time.Since(started).Milliseconds()
		if err != nil {
			ev.ExitCode = -1
			ev.Text = err.Error()
			return map[string]any{"error": err.Error(), "exit_code": -1}, ev
		}
		ev.ExitCode = res.ExitCode
		ev.TimedOut = res.TimedOut
		ev.DurationMs = res.DurationMs
		ev.Text = summarizeExec(res)
		return res, ev

	case "list_files":
		var resp struct {
			Files []sandbox.FileEntry `json:"files"`
		}
		err := doAPIRequest(http.MethodGet, "/api/sandboxes/"+url.PathEscape(s.sandboxID)+"/files", nil, &resp)
		ev.DurationMs = time.Since(started).Milliseconds()
		if err != nil {
			ev.Text = err.Error()
			return map[string]any{"error": err.Error()}, ev
		}
		ev.Files = len(resp.Files)
		ev.Text = fmt.Sprintf("%d entries", len(resp.Files))
		return resp, ev

	case "read_file":
		relPath, _ := args["path"].(string)
		ev.Input = relPath
		var fc sandbox.FileContent
		err := doAPIRequest(http.MethodGet, "/api/sandboxes/"+url.PathEscape(s.sandboxID)+"/files/content?path="+url.QueryEscape(relPath), nil, &fc)
		ev.DurationMs = time.Since(started).Milliseconds()
		if err != nil {
			ev.Text = err.Error()
			return map[string]any{"error": err.Error()}, ev
		}
		ev.Files = 1
		ev.Text = fmt.Sprintf("%d B", fc.Size)
		return fc, ev

	case "write_file":
		relPath, _ := args["path"].(string)
		content, _ := args["content"].(string)
		ev.Input = relPath
		err := doAPIRequest(http.MethodPost, "/api/sandboxes/"+url.PathEscape(s.sandboxID)+"/files", sandbox.WriteFileRequest{
			Path:    relPath,
			Content: content,
		}, nil)
		ev.DurationMs = time.Since(started).Milliseconds()
		if err != nil {
			ev.Text = err.Error()
			return map[string]any{"error": err.Error()}, ev
		}
		ev.Files = 1
		ev.Text = fmt.Sprintf("%d B written", len(content))
		return map[string]any{"written": relPath, "bytes": len(content)}, ev

	default:
		ev.Text = "unknown tool"
		return map[string]any{"error": "unknown tool: " + name}, ev
	}
}

// previewToolInput renders a short, human-readable summary of a tool call so
// the UI can show what is about to run before it finishes.
func previewToolInput(name string, args map[string]any) string {
	switch name {
	case "execute_code":
		lang, _ := args["language"].(string)
		if lang == "" {
			lang = "python"
		}
		code, _ := args["code"].(string)
		return fmt.Sprintf("%s · %d lines", lang, countLines(code))
	case "execute_shell":
		cmd, _ := args["command"].(string)
		return truncateOneLine(cmd, 96)
	case "read_file", "write_file":
		p, _ := args["path"].(string)
		return p
	}
	return ""
}

func countLines(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(s, "\n") + 1
}

// summarizeExec produces the one-line result shown in the transcript.
func summarizeExec(res sandbox.ExecResult) string {
	out := strings.TrimSpace(res.Stdout)
	errOut := strings.TrimSpace(res.Stderr)
	pick := out
	if pick == "" {
		pick = errOut
	}
	if pick == "" {
		return "(no output)"
	}
	return truncateOneLine(pick, 160)
}

// Verified reports whether the agent left the workspace in a green state, i.e.
// the most recent executed command exited 0. Exploratory failures that were
// later fixed do not block the export.
func (s *harnessSession) Verified() bool { return s.failures == 0 }

// Failures is the number of consecutive failing executions.
func (s *harnessSession) Failures() int { return s.failures }

// TotalFailures counts every non-zero / timed-out execution in the session.
func (s *harnessSession) TotalFailures() int { return s.totalFailures }

// SandboxID is the microVM the session is attached to.
func (s *harnessSession) SandboxID() string { return s.sandboxID }

// PrepareDiff exports /workspace from the microVM and diffs it against the
// import baseline.
func (s *harnessSession) PrepareDiff(ctx context.Context) (workspaceDiff, error) {
	s.phase("diff", "Exporting /workspace from the microVM for review")
	archive, err := downloadWorkspaceArchive(s.sandboxID)
	if err != nil {
		return workspaceDiff{}, fmt.Errorf("download workspace export: %w", err)
	}
	exported, err := unpackArchiveInMemory(archive)
	if err != nil {
		return workspaceDiff{}, err
	}
	// The guest may create caches (.pytest_cache, __pycache__, node_modules…)
	// while verifying. Those are build artefacts, never deliverables, so they
	// are dropped before the diff is shown or exported.
	exported = filterExportable(exported)
	diff := computeWorkspaceDiff(s.baseline, exported)
	s.meta.Added = pathsOf(diff.Added)
	s.meta.Modified = pathsOf(diff.Modified)
	s.meta.Deleted = diff.Deleted
	s.send(harnessEvent{Kind: evDiff, Diff: &diff})
	return diff, nil
}

// filterExportable drops build artefacts and dependency caches from an export.
func filterExportable(files []exportedFile) []exportedFile {
	out := files[:0]
	for _, f := range files {
		if shouldSkipExportPath(f.Path) {
			continue
		}
		out = append(out, f)
	}
	return out
}

// shouldSkipExportPath reports whether a guest path is a build artefact that
// must never be written back to the host.
func shouldSkipExportPath(p string) bool {
	for _, seg := range strings.Split(filepath.ToSlash(p), "/") {
		if shouldSkipHostEntry(seg, true) {
			return true
		}
	}
	return shouldSkipHostEntry(filepath.Base(filepath.ToSlash(p)), false)
}

func pathsOf(files []exportedFile) []string {
	if len(files) == 0 {
		return nil
	}
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = f.Path
	}
	return out
}

// ResolveOutDir picks the export destination: --out, else --dir, else a fresh
// ./strata-export-<id> directory.
func (s *harnessSession) ResolveOutDir() string {
	if d := strings.TrimSpace(s.cfg.OutDir); d != "" {
		return d
	}
	if d := strings.TrimSpace(s.cfg.Dir); d != "" {
		return d
	}
	return "./strata-export-" + s.sandboxID
}

// ExportDiff writes added + modified files to the host. Deletions are never
// applied automatically: the host copy is preserved unless the user removes it.
func (s *harnessSession) ExportDiff(diff workspaceDiff) (string, int, error) {
	toWrite := append([]exportedFile{}, diff.Added...)
	toWrite = append(toWrite, diff.Modified...)
	if len(toWrite) == 0 {
		s.phase("export", "Nothing to export: /workspace matches the host")
		return "", 0, nil
	}
	outDir := s.ResolveOutDir()
	if err := writeExportedFiles(outDir, toWrite); err != nil {
		return outDir, 0, fmt.Errorf("export files to %s: %w", outDir, err)
	}
	s.exported = true
	s.meta.Exported = true
	s.meta.ExportDir = outDir
	s.meta.ExportedFiles = len(toWrite)
	s.send(harnessEvent{Kind: evExport, OutDir: outDir, Files: len(toWrite)})
	return outDir, len(toWrite), nil
}

// Close destroys the microVM (unless --keep) and flushes the session log.
func (s *harnessSession) Close() {
	if s.closed {
		return
	}
	s.closed = true
	if s.createdHere && !s.cfg.KeepVM && s.sandboxID != "" {
		if err := doAPIRequest(http.MethodDelete, "/api/sandboxes/"+url.PathEscape(s.sandboxID), nil, nil); err == nil {
			s.emit(harnessEvent{Kind: evInfo, Text: "Destroyed disposable microVM " + s.sandboxID})
		}
	}
	if s.log != nil {
		s.meta.EndedAt = time.Now().UTC().Format(time.RFC3339)
		s.meta.Verified = s.Verified()
		s.meta.FailedCmds = s.totalFailures
		s.log.WriteMeta(s.meta)
		s.log.Close()
	}
}
