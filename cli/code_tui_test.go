package cli

import (
	"strings"
	"testing"
)

// renderModel is a tiny helper that drives the TUI model without a terminal.
func renderModel(m tuiModel) []string {
	out := m.View()
	return strings.Split(out, "\n")
}

// TestTUIViewFitsTerminalWidth guarantees no rendered line overflows the
// terminal, which would cause wrapping artefacts in the alternate screen.
func TestTUIViewFitsTerminalWidth(t *testing.T) {
	runner := newHarnessRunner(harnessConfig{Model: "google/gemini-3.5-flash-lite", MaxTurns: 2})
	defer runner.cancel()

	m := newTUIModel(runner, runner.sess.cfg)
	m.width, m.height = 80, 24
	m.applyEvent(harnessEvent{Kind: evPhase, Phase: "ready", Text: "MicroVM sb-1234 ready in 412 ms", SandboxID: "sb-1234", BootMs: 412})
	m.applyEvent(harnessEvent{Kind: evUser, Text: "Add a FastAPI health endpoint and a test for it"})
	m.applyEvent(harnessEvent{Kind: evAssistant, Text: strings.Repeat("Implemented the endpoint and verified it with pytest. ", 6)})
	m.applyEvent(harnessEvent{Kind: evToolResult, Tool: "execute_shell", Input: "pytest -q", IsExec: true, ExitCode: 0, DurationMs: 1200, Text: "3 passed"})
	m.applyEvent(harnessEvent{Kind: evDiff, Diff: &workspaceDiff{
		Added:    []exportedFile{{Path: "app/main.py", Data: []byte("x")}},
		Modified: []exportedFile{{Path: "tests/test_health.py", Data: []byte("y")}},
		Deleted:  []string{"old/legacy.py"},
	}})

	lines := renderModel(m)
	if len(lines) != m.height {
		t.Fatalf("expected exactly %d rendered lines, got %d", m.height, len(lines))
	}
	for i, line := range lines {
		if w := visibleWidth(line); w > m.width {
			t.Fatalf("line %d is %d cells wide (max %d): %q", i, w, m.width, line)
		}
	}

	joined := stripANSI(strings.Join(lines, "\n"))
	for _, want := range []string{"StrataVM", "sb-1234", "verified", "app/main.py", "old/legacy.py", "Describe a task"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("rendered view is missing %q:\n%s", want, joined)
		}
	}
}

// TestTUIInputAndSubmit verifies typed text is echoed and forwarded to the
// runner exactly once on Enter.
func TestTUIInputAndSubmit(t *testing.T) {
	runner := newHarnessRunner(harnessConfig{Model: "m", MaxTurns: 1})
	defer runner.cancel()
	m := newTUIModel(runner, runner.sess.cfg)
	m.width, m.height = 100, 30

	for _, r := range "fix the bug" {
		updated, _ := m.handleKey(keyRunes(r))
		m = updated
	}
	if got := string(m.input); got != "fix the bug" {
		t.Fatalf("expected input %q, got %q", "fix the bug", got)
	}

	updated, _ := m.handleKey(keyEnter())
	m = updated
	if len(m.input) != 0 {
		t.Fatalf("input should be cleared after submit, got %q", string(m.input))
	}
	select {
	case p := <-runner.prompts:
		if p != "fix the bug" {
			t.Fatalf("runner received %q", p)
		}
	default:
		t.Fatal("expected the prompt to be queued on the runner")
	}
}

// TestTUIFailureBadge ensures a non-zero exit code flips the header badge and
// clears the verified flag that gates auto-export.
func TestTUIFailureBadge(t *testing.T) {
	runner := newHarnessRunner(harnessConfig{Model: "m", MaxTurns: 1})
	defer runner.cancel()
	m := newTUIModel(runner, runner.sess.cfg)
	m.width, m.height = 100, 30

	m.applyEvent(harnessEvent{Kind: evToolResult, Tool: "execute_shell", Input: "pytest", IsExec: true, ExitCode: 1, DurationMs: 900})
	if m.verified {
		t.Fatal("a failing command must clear the verified flag")
	}
	if m.failures != 1 {
		t.Fatalf("expected 1 failure, got %d", m.failures)
	}
	if !strings.Contains(stripANSI(m.View()), "failing") {
		t.Fatalf("header should show the failure badge:\n%s", stripANSI(m.View()))
	}
}

// TestTUIExportDecision checks that y/n answers the pending export question.
func TestTUIExportDecision(t *testing.T) {
	runner := newHarnessRunner(harnessConfig{Model: "m", MaxTurns: 1})
	defer runner.cancel()
	m := newTUIModel(runner, runner.sess.cfg)
	m.width, m.height = 100, 30

	m.applyEvent(harnessEvent{Kind: evApprove, Text: "Export 2 changed file(s)?"})
	if !m.pending {
		t.Fatal("expected a pending export decision")
	}
	updated, _ := m.handleKey(keyRunes('y'))
	m = updated
	if m.pending {
		t.Fatal("pending should clear after answering")
	}
	select {
	case ok := <-runner.decisions:
		if !ok {
			t.Fatal("expected approval")
		}
	default:
		t.Fatal("expected a decision on the runner channel")
	}
}

// TestTUIScrollClamped ensures the scroll offset never leaves the viewport in
// an invalid state.
func TestTUIScrollClamped(t *testing.T) {
	runner := newHarnessRunner(harnessConfig{Model: "m", MaxTurns: 1})
	defer runner.cancel()
	m := newTUIModel(runner, runner.sess.cfg)
	m.width, m.height = 60, 12
	for i := 0; i < 40; i++ {
		m.append("assistant", "line of chat output")
	}
	m.offset = 9999
	m.clampScroll()
	if m.offset > len(m.renderedLines()) {
		t.Fatalf("offset %d exceeds total lines %d", m.offset, len(m.renderedLines()))
	}
	m.offset = -5
	m.clampScroll()
	if m.offset < 0 {
		t.Fatalf("offset must not go negative, got %d", m.offset)
	}
}

// TestTUIQuitOnCtrlC checks that Ctrl+C cancels the session and asks Bubble Tea
// to leave the alternate screen.
func TestTUIQuitOnCtrlC(t *testing.T) {
	runner := newHarnessRunner(harnessConfig{Model: "m", MaxTurns: 1})
	m := newTUIModel(runner, runner.sess.cfg)
	m.width, m.height = 80, 24

	_, cmd := m.handleKey(keyCtrlC())
	if cmd == nil {
		t.Fatal("Ctrl+C must request a program quit")
	}
	if runner.ctx.Err() == nil {
		t.Fatal("Ctrl+C must cancel the session context")
	}
	runner.Stop()
}

// TestTUINarrowTerminalStaysLegible checks the header degrades gracefully: at
// 40 columns the badge and VM id survive and nothing overflows.
func TestTUINarrowTerminalStaysLegible(t *testing.T) {
	runner := newHarnessRunner(harnessConfig{Model: "google/gemini-3.5-flash-lite", MaxTurns: 1})
	defer runner.cancel()
	m := newTUIModel(runner, runner.sess.cfg)
	m.width, m.height = 40, 16
	m.applyEvent(harnessEvent{Kind: evPhase, Phase: "ready", Text: "ready", SandboxID: "sb-abcdef12", BootMs: 1200})

	lines := strings.Split(m.View(), "\n")
	joined := stripANSI(lines[0])
	if !strings.Contains(joined, "StrataVM") || !strings.Contains(joined, "verified") {
		t.Fatalf("narrow header lost its essentials: %q", joined)
	}
	for i, line := range lines {
		if w := visibleWidth(line); w > m.width {
			t.Fatalf("line %d overflows at 40 cols: %d cells (%q)", i, w, stripANSI(line))
		}
	}
}

// TestTUIEnterAfterSessionEndExits ensures a dead session cannot silently
// swallow prompts: Enter leaves the program instead of queueing into a closed
// channel.
func TestTUIEnterAfterSessionEndExits(t *testing.T) {
	runner := newHarnessRunner(harnessConfig{Model: "m", MaxTurns: 1})
	defer runner.cancel()
	m := newTUIModel(runner, runner.sess.cfg)
	m.width, m.height = 80, 20
	m.finished = true

	for _, r := range "another task" {
		next, _ := m.handleKey(keyRunes(r))
		m = next
	}
	_, cmd := m.handleKey(keyEnter())
	if cmd == nil {
		t.Fatal("Enter on a finished session must quit")
	}
	if view := stripANSI(m.View()); !strings.Contains(view, "session closed") {
		t.Fatalf("footer should explain the closed session:\n%s", view)
	}
}
