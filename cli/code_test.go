package cli

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPackHostDirSkipsSecretsAndComputesDiff(t *testing.T) {
	src := t.TempDir()
	mustWrite := func(rel, content string) {
		t.Helper()
		full := filepath.Join(src, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}

	mustWrite("main.py", "print('v1')\n")
	mustWrite("utils/math.py", "def add(a,b): return a+b\n")
	mustWrite(".env", "SECRET_KEY=super-secret\n")
	mustWrite("prod.pem", "PRIVATE KEY")
	mustWrite("node_modules/pkg/index.js", "module.exports = {}")

	archive, baseline, skipped, err := packHostDir(src)
	if err != nil {
		t.Fatalf("packHostDir failed: %v", err)
	}
	if skipped != 2 {
		t.Fatalf("expected 2 skipped secret files (.env, prod.pem), got %d", skipped)
	}
	if len(baseline) != 2 {
		t.Fatalf("expected 2 packed files, got %d (%v)", len(baseline), baseline)
	}

	files, err := unpackArchiveInMemory(archive)
	if err != nil {
		t.Fatalf("unpackArchiveInMemory failed: %v", err)
	}
	if len(files) != 2 {
		t.Fatalf("expected 2 unpacked files, got %d", len(files))
	}

	// Simulate VM modifications: modify main.py, delete utils/math.py, add test_main.py
	modified := []exportedFile{
		{Path: "main.py", Data: []byte("print('v2')\n"), Mode: 0644},
		{Path: "test_main.py", Data: []byte("assert True\n"), Mode: 0644},
	}
	for i := range modified {
		modified[i].Hash = [32]byte{byte(i + 1)}
	}
	diff := computeWorkspaceDiff(baseline, modified)
	if len(diff.Added) != 1 || diff.Added[0].Path != "test_main.py" {
		t.Fatalf("unexpected Added: %+v", diff.Added)
	}
	if len(diff.Modified) != 1 || diff.Modified[0].Path != "main.py" {
		t.Fatalf("unexpected Modified: %+v", diff.Modified)
	}
	if len(diff.Deleted) != 1 || diff.Deleted[0] != "utils/math.py" {
		t.Fatalf("unexpected Deleted: %+v", diff.Deleted)
	}

	outDir := filepath.Join(t.TempDir(), "exported")
	if err := writeExportedFiles(outDir, append(diff.Added, diff.Modified...)); err != nil {
		t.Fatalf("writeExportedFiles failed: %v", err)
	}
	gotMain, err := os.ReadFile(filepath.Join(outDir, "main.py"))
	if err != nil || string(gotMain) != "print('v2')\n" {
		t.Fatalf("unexpected exported main.py: %q err=%v", string(gotMain), err)
	}
}

// TestPackHostDirSkipsStrataStateDir guards the invariant that the host-side
// session logs never get copied into the untrusted microVM.
func TestPackHostDirSkipsStrataStateDir(t *testing.T) {
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, ".strata", "sessions"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, ".strata", "sessions", "run.jsonl"), []byte("{}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "app.py"), []byte("print(1)\n"), 0644); err != nil {
		t.Fatal(err)
	}

	_, baseline, _, err := packHostDir(src)
	if err != nil {
		t.Fatalf("packHostDir failed: %v", err)
	}
	if _, ok := baseline["app.py"]; !ok {
		t.Fatalf("expected app.py to be packed, got %v", baseline)
	}
	for path := range baseline {
		if strings.HasPrefix(path, ".strata") {
			t.Fatalf(".strata must never be imported into the microVM, found %q", path)
		}
	}
}

// TestSessionLogRoundTrip verifies the .strata transcript and metadata files.
func TestSessionLogRoundTrip(t *testing.T) {
	project := t.TempDir()
	log, err := newSessionLog(project)
	if err != nil {
		t.Fatalf("newSessionLog: %v", err)
	}
	log.WriteEvent(harnessEvent{Kind: evUser, Role: "user", Text: "add a test"})
	log.WriteEvent(harnessEvent{Kind: evToolResult, Tool: "execute_shell", Input: "go test ./...", IsExec: true, ExitCode: 0, DurationMs: 812})
	log.WriteMeta(sessionMeta{SandboxID: "sb-test", Model: "google/gemini-3.5-flash-lite", Verified: true})
	path := log.Path()
	log.Close()

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read transcript: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 transcript records, got %d (%q)", len(lines), string(raw))
	}
	var rec sessionRecord
	if err := json.Unmarshal([]byte(lines[1]), &rec); err != nil {
		t.Fatalf("decode record: %v", err)
	}
	if rec.Tool != "execute_shell" || rec.ExitCode == nil || *rec.ExitCode != 0 || rec.DurationMs != 812 {
		t.Fatalf("unexpected record: %+v", rec)
	}

	if !strings.HasPrefix(path, filepath.Join(project, strataStateDirName)) {
		t.Fatalf("transcript must live under <project>/.strata, got %s", path)
	}

	metaPath := strings.TrimSuffix(path, ".jsonl") + ".meta.json"
	metaRaw, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatalf("read meta: %v", err)
	}
	var meta sessionMeta
	if err := json.Unmarshal(metaRaw, &meta); err != nil {
		t.Fatalf("decode meta: %v", err)
	}
	if meta.SandboxID != "sb-test" || !meta.Verified {
		t.Fatalf("unexpected meta: %+v", meta)
	}

	pointer, err := os.ReadFile(filepath.Join(project, strataStateDirName, "last-session"))
	if err != nil {
		t.Fatalf("read last-session pointer: %v", err)
	}
	if strings.TrimSpace(string(pointer)) != path {
		t.Fatalf("last-session points at %q, want %q", strings.TrimSpace(string(pointer)), path)
	}
}

// TestVerifiedTracksFailures locks in the auto-export gate: a single failing
// command must block the automatic host write.
func TestVerifiedTracksFailures(t *testing.T) {
	s := newHarnessSession(harnessConfig{MaxTurns: 3}, nil)
	if !s.Verified() {
		t.Fatal("a fresh session must be verified")
	}
	s.failures = 1
	if s.Verified() {
		t.Fatal("one failing command must clear Verified()")
	}
	if s.Failures() != 1 {
		t.Fatalf("expected 1 failure, got %d", s.Failures())
	}
}

// TestResolveOutDirPrecedence pins the export destination rules.
func TestResolveOutDirPrecedence(t *testing.T) {
	s := newHarnessSession(harnessConfig{OutDir: "/tmp/out", Dir: "/tmp/proj"}, nil)
	if got := s.ResolveOutDir(); got != "/tmp/out" {
		t.Fatalf("--out must win, got %q", got)
	}
	s = newHarnessSession(harnessConfig{Dir: "/tmp/proj"}, nil)
	if got := s.ResolveOutDir(); got != "/tmp/proj" {
		t.Fatalf("--dir must be the fallback, got %q", got)
	}
	s = newHarnessSession(harnessConfig{}, nil)
	s.sandboxID = "sb-abc"
	if got := s.ResolveOutDir(); got != "./strata-export-sb-abc" {
		t.Fatalf("unexpected default out dir: %q", got)
	}
}

// TestWrapTextKeepsPaneWidth checks the TUI wrapper never emits a line wider
// than the pane, including for unbroken long tokens.
func TestWrapTextKeepsPaneWidth(t *testing.T) {
	long := "prefix " + strings.Repeat("a", 200) + " suffix"
	for _, line := range wrapText(long, 40) {
		if len([]rune(line)) > 40 {
			t.Fatalf("line exceeds width 40: %q (%d runes)", line, len([]rune(line)))
		}
	}
	if got := wrapText("a\n\nb", 20); len(got) != 3 {
		t.Fatalf("expected blank line preserved, got %#v", got)
	}
}

// TestTranscriptIsReadableByLineScanner is a cheap sanity check that the JSONL
// format stays line-delimited even with embedded newlines in agent output.
func TestTranscriptIsReadableByLineScanner(t *testing.T) {
	project := t.TempDir()
	log, err := newSessionLog(project)
	if err != nil {
		t.Fatal(err)
	}
	log.WriteEvent(harnessEvent{Kind: evAssistant, Role: "assistant", Text: "line one\nline two\nline three"})
	log.Close()

	f, err := os.Open(log.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	count := 0
	for sc.Scan() {
		count++
		var rec sessionRecord
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			t.Fatalf("line %d is not valid JSON: %v", count, err)
		}
	}
	if count != 1 {
		t.Fatalf("expected 1 JSONL record, got %d", count)
	}
}

// TestFilterExportableDropsBuildArtefacts makes sure caches created while the
// agent verifies its work never land on the host.
func TestFilterExportableDropsBuildArtefacts(t *testing.T) {
	in := []exportedFile{
		{Path: "mathx.py"},
		{Path: ".pytest_cache/v/cache/nodeids"},
		{Path: "__pycache__/mathx.cpython-312.pyc"},
		{Path: "node_modules/left-pad/index.js"},
		{Path: "src/app.ts"},
		{Path: ".DS_Store"},
	}
	got := filterExportable(in)
	if len(got) != 2 {
		t.Fatalf("expected 2 exportable files, got %d: %+v", len(got), got)
	}
	if got[0].Path != "mathx.py" || got[1].Path != "src/app.ts" {
		t.Fatalf("unexpected survivors: %+v", got)
	}
}

// TestConsecutiveFailuresGateAutoExport encodes the rule that a fixed error
// stops blocking the export, while an unfixed one still does.
func TestConsecutiveFailuresGateAutoExport(t *testing.T) {
	s := newHarnessSession(harnessConfig{MaxTurns: 2}, nil)

	s.failures++
	s.totalFailures++
	if s.Verified() {
		t.Fatal("a trailing failure must block auto-export")
	}

	s.failures = 0 // a later command exited 0
	if !s.Verified() {
		t.Fatal("a green command must clear the block")
	}
	if s.TotalFailures() != 1 {
		t.Fatalf("total failures must still be reported, got %d", s.TotalFailures())
	}
}

// TestIsTerminalRejectsDevNull guards the TUI/plain-mode decision. /dev/null is
// a character device but not a terminal, so a backgrounded or piped run must
// never try to draw the alternate screen or block on stdin.
func TestIsTerminalRejectsDevNull(t *testing.T) {
	f, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("open %s: %v", os.DevNull, err)
	}
	defer f.Close()
	if isTerminal(f) {
		t.Fatal("/dev/null must not be treated as an interactive terminal")
	}
	if isTerminal(nil) {
		t.Fatal("a nil file must not be treated as a terminal")
	}
}

// TestShouldAutoExportGate pins the three-way export decision: verified runs
// auto-export, failing runs wait for a human unless --yes was explicit, and
// --no-auto-export always forces a review.
func TestShouldAutoExportGate(t *testing.T) {
	if !shouldAutoExport(true, true, false) {
		t.Fatal("a verified run must auto-export")
	}
	if shouldAutoExport(false, true, false) {
		t.Fatal("a failing run must not auto-export")
	}
	if !shouldAutoExport(false, true, true) {
		t.Fatal("--yes must override a failing run")
	}
	if shouldAutoExport(true, false, false) {
		t.Fatal("--no-auto-export must force a review even for a verified run")
	}
	if !shouldAutoExport(true, false, true) {
		t.Fatal("--yes with --no-auto-export is still an explicit approval")
	}
}
