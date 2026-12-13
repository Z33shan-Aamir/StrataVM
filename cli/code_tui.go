package cli

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// ---------------------------------------------------------------------------
// Styles
// ---------------------------------------------------------------------------

var (
	tuiAccent = lipgloss.Color("212")
	tuiDim    = lipgloss.Color("241")
	tuiGreen  = lipgloss.Color("42")
	tuiRed    = lipgloss.Color("203")
	tuiYellow = lipgloss.Color("214")
	tuiCyan   = lipgloss.Color("45")

	styleHeaderBar = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("231")).
			Background(tuiAccent).
			Padding(0, 1)

	styleHeaderKey = lipgloss.NewStyle().Foreground(tuiDim)
	styleHeaderVal = lipgloss.NewStyle().Foreground(tuiCyan)

	styleUser      = lipgloss.NewStyle().Bold(true).Foreground(tuiCyan)
	styleAssistant = lipgloss.NewStyle().Foreground(lipgloss.Color("252"))
	styleTool      = lipgloss.NewStyle().Foreground(tuiDim)
	styleToolOK    = lipgloss.NewStyle().Foreground(tuiGreen)
	styleToolFail  = lipgloss.NewStyle().Foreground(tuiRed)
	styleInfo      = lipgloss.NewStyle().Foreground(tuiYellow)
	styleErr       = lipgloss.NewStyle().Bold(true).Foreground(tuiRed)
	styleDiffAdd   = lipgloss.NewStyle().Foreground(tuiGreen)
	styleDiffMod   = lipgloss.NewStyle().Foreground(tuiYellow)
	styleDiffDel   = lipgloss.NewStyle().Foreground(tuiRed)
	styleFooter    = lipgloss.NewStyle().Foreground(tuiDim)
	stylePrompt    = lipgloss.NewStyle().Bold(true).Foreground(tuiAccent)
	styleInput     = lipgloss.NewStyle().Foreground(lipgloss.Color("255"))
	styleBorder    = lipgloss.NewStyle().Foreground(lipgloss.Color("238"))
	styleBadge     = lipgloss.NewStyle().Foreground(tuiGreen).Bold(true)
	styleBadgeBad  = lipgloss.NewStyle().Foreground(tuiRed).Bold(true)
)

// ---------------------------------------------------------------------------
// Model
// ---------------------------------------------------------------------------

type chatLine struct {
	role string
	text string
}

type tuiModel struct {
	runner *harnessRunner
	cfg    harnessConfig

	width  int
	height int

	lines  []chatLine
	offset int

	input  []rune
	cursor int

	phase    string
	busy     bool
	pending  bool // waiting for a y/n export decision
	finished bool
	spinner  int

	sandboxID string
	bootMs    int64
	internet  bool
	verified  bool
	failures  int
	exported  int
	logPath   string
}

type spinnerTickMsg struct{}
type harnessClosedMsg struct{}

func newTUIModel(runner *harnessRunner, cfg harnessConfig) tuiModel {
	return tuiModel{
		runner:   runner,
		cfg:      cfg,
		internet: !cfg.NoNet,
		phase:    "provisioning microVM",
		busy:     true,
		verified: true,
		lines: []chatLine{
			{role: "info", text: "StrataVM safe agent — the model runs inside a disposable Firecracker microVM."},
			{role: "info", text: "Nothing reaches your host filesystem until a verified run is exported."},
			{role: "info", text: "Type a task and press Enter. Ctrl+C quits."},
		},
	}
}

func (m tuiModel) Init() tea.Cmd {
	cmds := []tea.Cmd{waitForHarnessEvent(m.runner.events), spinnerTick()}
	// `strata code "fix the tests"` starts working immediately; with no prompt
	// the TUI waits for the user to type a task.
	if p := strings.TrimSpace(m.cfg.Prompt); p != "" {
		cmds = append(cmds, func() tea.Msg { return initialPromptMsg(p) })
	}
	return tea.Batch(cmds...)
}

// initialPromptMsg carries the CLI-supplied task into the model after startup.
type initialPromptMsg string

func waitForHarnessEvent(ch <-chan harnessEvent) tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok {
			return harnessClosedMsg{}
		}
		return ev
	}
}

func spinnerTick() tea.Cmd {
	return tea.Tick(120*time.Millisecond, func(time.Time) tea.Msg { return spinnerTickMsg{} })
}

var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

func (m tuiModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.clampScroll()
		return m, nil

	case spinnerTickMsg:
		m.spinner = (m.spinner + 1) % len(spinnerFrames)
		return m, spinnerTick()

	case harnessClosedMsg:
		m.finished = true
		m.busy = false
		m.phase = "session ended — Ctrl+C to exit"
		return m, nil

	case initialPromptMsg:
		m.busy = true
		m.phase = "sending task to the agent"
		m.runner.Submit(string(msg))
		return m, nil

	case harnessEvent:
		m.applyEvent(msg)
		return m, waitForHarnessEvent(m.runner.events)

	case tea.KeyMsg:
		next, cmd := m.handleKey(msg)
		return next, cmd
	}
	return m, nil
}

func (m *tuiModel) applyEvent(ev harnessEvent) {
	switch ev.Kind {
	case evPhase:
		m.phase = ev.Text
		switch ev.Phase {
		case "ready", "attach":
			m.busy = false
		case "boot", "import", "diff", "thinking", "summarize":
			m.busy = true
		case "idle":
			m.busy = false
		}
		if ev.SandboxID != "" {
			m.sandboxID = ev.SandboxID
		}
		if ev.BootMs > 0 {
			m.bootMs = ev.BootMs
		}
		// Per-turn "thinking" phases belong in the footer spinner, not the
		// transcript; everything else is worth a chat line.
		if ev.Phase != "thinking" && ev.Phase != "idle" {
			m.append("info", ev.Text)
		}

	case evInfo:
		m.append("info", ev.Text)
		if strings.HasPrefix(ev.Text, "session log: ") {
			m.logPath = strings.TrimPrefix(ev.Text, "session log: ")
		}

	case evUser:
		m.append("user", ev.Text)
		m.busy = true

	case evAssistant:
		m.append("assistant", ev.Text)
		m.busy = false

	case evToolStart:
		m.append("tool", fmt.Sprintf("→ %s(%s)", ev.Tool, ev.Input))

	case evToolResult:
		if ev.IsExec {
			line := fmt.Sprintf("← %s %s · exit %d · %d ms", ev.Tool, ev.Input, ev.ExitCode, ev.DurationMs)
			if ev.TimedOut {
				line += " · TIMED OUT"
			}
			if ev.ExitCode != 0 || ev.TimedOut {
				m.failures++
				m.verified = false
				m.append("toolfail", line)
				return
			}
			// A green command supersedes earlier exploratory failures.
			m.failures = 0
			m.verified = true
			m.append("toolok", line)
			return
		}
		if ev.Input != "" {
			m.append("tool", fmt.Sprintf("← %s %s · %s", ev.Tool, ev.Input, ev.Text))
		} else {
			m.append("tool", fmt.Sprintf("← %s · %s", ev.Tool, ev.Text))
		}

	case evDiff:
		m.append("info", "Workspace diff")
		if ev.Diff == nil {
			return
		}
		for _, f := range ev.Diff.Added {
			m.append("diffadd", fmt.Sprintf("+ %s (%d B)", f.Path, len(f.Data)))
		}
		for _, f := range ev.Diff.Modified {
			m.append("diffmod", fmt.Sprintf("~ %s (%d B)", f.Path, len(f.Data)))
		}
		for _, p := range ev.Diff.Deleted {
			m.append("diffdel", fmt.Sprintf("- %s (deleted in VM, host copy kept)", p))
		}
		if len(ev.Diff.Added)+len(ev.Diff.Modified)+len(ev.Diff.Deleted) == 0 {
			m.append("info", "No files changed.")
		}

	case evApprove:
		m.pending = true
		m.busy = false
		m.append("info", ev.Text)

	case evExport:
		m.exported += ev.Files
		m.append("toolok", fmt.Sprintf("Exported %d file(s) → %s", ev.Files, ev.OutDir))
		m.busy = false
		m.phase = "exported — host updated"

	case evError:
		m.append("error", "ERROR: "+ev.Text)
		m.busy = false
		m.phase = "failed"

	}
}

func (m *tuiModel) append(role, text string) {
	text = strings.TrimRight(text, "\n")
	if strings.TrimSpace(text) == "" {
		return
	}
	m.lines = append(m.lines, chatLine{role: role, text: text})
	if m.offset < 0 {
		m.offset = 0
	}
}

func (m tuiModel) handleKey(msg tea.KeyMsg) (tuiModel, tea.Cmd) {
	// Export decision takes priority: a single y/n answers it.
	if m.pending {
		switch msg.Type {
		case tea.KeyCtrlC, tea.KeyEsc:
			m.pending = false
			m.runner.Decide(false)
			m.append("info", "Export declined.")
			return m, nil
		case tea.KeyEnter:
			m.pending = false
			m.runner.Decide(true)
			m.append("info", "Export approved.")
			return m, nil
		case tea.KeyRunes:
			switch strings.ToLower(string(msg.Runes)) {
			case "y":
				m.pending = false
				m.runner.Decide(true)
				m.append("info", "Export approved.")
			case "n":
				m.pending = false
				m.runner.Decide(false)
				m.append("info", "Export declined.")
			}
			return m, nil
		}
		return m, nil
	}

	switch msg.Type {
	case tea.KeyCtrlC, tea.KeyEsc:
		m.runner.cancel()
		return m, tea.Quit

	case tea.KeyPgUp:
		m.offset += m.chatHeight() - 2
		m.clampScroll()
		return m, nil

	case tea.KeyPgDown:
		m.offset -= m.chatHeight() - 2
		m.clampScroll()
		return m, nil

	case tea.KeyUp:
		m.offset++
		m.clampScroll()
		return m, nil

	case tea.KeyDown:
		m.offset--
		m.clampScroll()
		return m, nil

	case tea.KeyCtrlU:
		m.input = nil
		m.cursor = 0
		return m, nil

	case tea.KeyEnter:
		if m.finished {
			return m, tea.Quit
		}
		prompt := strings.TrimSpace(string(m.input))
		m.input = nil
		m.cursor = 0
		if prompt == "" {
			return m, nil
		}
		if prompt == "exit" || prompt == "quit" || prompt == ":q" {
			m.runner.cancel()
			return m, tea.Quit
		}
		m.busy = true
		m.phase = "sending task to the agent"
		m.runner.Submit(prompt)
		return m, nil

	case tea.KeyBackspace:
		if m.cursor > 0 {
			m.input = append(m.input[:m.cursor-1], m.input[m.cursor:]...)
			m.cursor--
		}
		return m, nil

	case tea.KeyDelete:
		if m.cursor < len(m.input) {
			m.input = append(m.input[:m.cursor], m.input[m.cursor+1:]...)
		}
		return m, nil

	case tea.KeyLeft:
		if m.cursor > 0 {
			m.cursor--
		}
		return m, nil

	case tea.KeyRight:
		if m.cursor < len(m.input) {
			m.cursor++
		}
		return m, nil

	case tea.KeySpace:
		m.insertRunes([]rune{' '})
		return m, nil

	case tea.KeyRunes:
		m.insertRunes(msg.Runes)
		return m, nil
	}
	return m, nil
}

func (m *tuiModel) insertRunes(runes []rune) {
	if len(runes) == 0 {
		return
	}
	tail := append([]rune{}, m.input[m.cursor:]...)
	m.input = append(m.input[:m.cursor], runes...)
	m.input = append(m.input, tail...)
	m.cursor += len(runes)
}

// ---------------------------------------------------------------------------
// Layout
// ---------------------------------------------------------------------------

func (m tuiModel) headerHeight() int { return 2 }
func (m tuiModel) footerHeight() int { return 3 }

func (m tuiModel) chatHeight() int {
	h := m.height - m.headerHeight() - m.footerHeight()
	if h < 3 {
		h = 3
	}
	return h
}

func (m *tuiModel) clampScroll() {
	total := len(m.renderedLines())
	maxOffset := total - m.chatHeight()
	if maxOffset < 0 {
		maxOffset = 0
	}
	if m.offset > maxOffset {
		m.offset = maxOffset
	}
	if m.offset < 0 {
		m.offset = 0
	}
}

// renderedLines flattens the chat log into width-wrapped physical lines.
func (m tuiModel) renderedLines() []chatLine {
	width := m.width - 3
	if width < 20 {
		width = 20
	}
	out := make([]chatLine, 0, len(m.lines)*2)
	for _, l := range m.lines {
		prefix := "  "
		if l.role == "user" {
			prefix = "› "
		}
		for _, wl := range wrapText(l.text, width-len(prefix)) {
			out = append(out, chatLine{role: l.role, text: prefix + wl})
		}
	}
	return out
}

func (m tuiModel) View() string {
	if m.width <= 0 || m.height <= 0 {
		return "StrataVM: measuring terminal…"
	}
	var b strings.Builder

	b.WriteString(m.renderHeader())
	b.WriteString("\n")

	all := m.renderedLines()
	h := m.chatHeight()
	end := len(all) - m.offset
	if end > len(all) {
		end = len(all)
	}
	start := end - h
	if start < 0 {
		start = 0
	}
	for i := 0; i < h; i++ {
		if start+i < end {
			b.WriteString(m.renderLine(all[start+i]))
		}
		b.WriteString("\n")
	}

	b.WriteString(m.renderFooter())
	return b.String()
}

func (m tuiModel) renderHeader() string {
	badge := styleBadge.Render("● verified")
	if !m.verified {
		badge = styleBadgeBad.Render(fmt.Sprintf("● %d failing", m.failures))
	}

	sb := m.sandboxID
	if sb == "" {
		sb = "booting…"
	}
	net := styleHeaderVal.Render("internet")
	if !m.internet {
		net = styleHeaderVal.Render("air-gapped")
	}
	model := strings.TrimPrefix(m.cfg.Model, "google/")

	sep := styleHeaderKey.Render(" │ ")
	// Segments are appended in priority order and dropped from the right when
	// the terminal is too narrow, so the badge and VM id always stay visible.
	segments := []string{
		styleHeaderBar.Render(" StrataVM "),
		badge,
		styleHeaderKey.Render("vm ") + styleHeaderVal.Render(sb),
		styleHeaderKey.Render("net ") + net,
	}
	if m.bootMs > 0 {
		segments = append(segments, styleHeaderKey.Render("boot ")+styleHeaderVal.Render(fmt.Sprintf("%dms", m.bootMs)))
	}
	segments = append(segments, styleHeaderKey.Render("model ")+styleHeaderVal.Render(model))

	line1 := ""
	for _, seg := range segments {
		candidate := seg
		if line1 != "" {
			candidate = line1 + sep + seg
		}
		if lipgloss.Width(candidate) > m.width {
			break
		}
		line1 = candidate
	}
	line2 := styleBorder.Render(strings.Repeat("─", maxInt(0, m.width)))
	return line1 + "\n" + line2
}

func (m tuiModel) renderLine(l chatLine) string {
	var styled string
	switch l.role {
	case "user":
		styled = styleUser.Render(l.text)
	case "assistant":
		styled = styleAssistant.Render(l.text)
	case "tool":
		styled = styleTool.Render(l.text)
	case "toolok":
		styled = styleToolOK.Render(l.text)
	case "toolfail":
		styled = styleToolFail.Render(l.text)
	case "info":
		styled = styleInfo.Render(l.text)
	case "error":
		styled = styleErr.Render(l.text)
	case "diffadd":
		styled = styleDiffAdd.Render(l.text)
	case "diffmod":
		styled = styleDiffMod.Render(l.text)
	case "diffdel":
		styled = styleDiffDel.Render(l.text)
	default:
		styled = l.text
	}
	return ansi.Truncate(styled, m.width, "")
}

func (m tuiModel) renderFooter() string {
	var b strings.Builder
	b.WriteString(styleBorder.Render(strings.Repeat("─", maxInt(0, m.width))))
	b.WriteString("\n")

	var status string
	switch {
	case m.pending:
		status = styleInfo.Render("Export the changed files to your host?  [y]es / [n]o")
	case m.busy:
		status = stylePrompt.Render(spinnerFrames[m.spinner]) + " " + styleFooter.Render(m.phase)
	case m.finished:
		status = styleErr.Render(m.phase)
	default:
		status = styleFooter.Render(m.phase)
		if m.logPath != "" {
			status += styleFooter.Render("   log " + m.logPath)
		}
	}
	b.WriteString(ansi.Truncate(status, m.width, "…"))
	b.WriteString("\n")

	if m.pending {
		b.WriteString(stylePrompt.Render("export? ") + styleInput.Render("y / n"))
		return b.String()
	}

	if m.finished {
		b.WriteString(stylePrompt.Render("› ") + styleFooter.Render("session closed — press Enter or Ctrl+C to exit"))
		return b.String()
	}

	shown := string(m.input)
	if shown == "" {
		hint := "Describe a task…  Enter to send · PgUp/PgDn scroll · Ctrl+C quit"
		b.WriteString(stylePrompt.Render("› ") + styleFooter.Render(ansi.Truncate(hint, maxInt(10, m.width-2), "…")))
		return b.String()
	}

	avail := m.width - 4
	if avail < 10 {
		avail = 10
	}
	runes := []rune(shown)
	startIdx := 0
	if m.cursor > avail {
		startIdx = m.cursor - avail
	}
	endIdx := startIdx + avail
	if endIdx > len(runes) {
		endIdx = len(runes)
	}
	b.WriteString(stylePrompt.Render("› ") + styleInput.Render(string(runes[startIdx:endIdx])))
	return b.String()
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

func wrapText(s string, width int) []string {
	if width < 8 {
		width = 8
	}
	var out []string
	for _, para := range strings.Split(s, "\n") {
		if strings.TrimSpace(para) == "" {
			out = append(out, "")
			continue
		}
		cur := ""
		flush := func() {
			if cur != "" {
				out = append(out, cur)
				cur = ""
			}
		}
		for _, w := range strings.Fields(para) {
			// Hard-split tokens wider than the pane (long paths, URLs).
			for len([]rune(w)) > width {
				flush()
				r := []rune(w)
				out = append(out, string(r[:width]))
				w = string(r[width:])
			}
			if cur == "" {
				cur = w
				continue
			}
			if len([]rune(cur))+1+len([]rune(w)) <= width {
				cur += " " + w
			} else {
				flush()
				cur = w
			}
		}
		flush()
	}
	if len(out) == 0 {
		out = append(out, "")
	}
	return out
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// ---------------------------------------------------------------------------
// Entry point
// ---------------------------------------------------------------------------

// runTUIHarness boots the microVM in the background and renders the interactive
// alternate-screen UI. Teardown happens after the program exits so the user
// never watches a half-drawn screen while Firecracker shuts down.
func runTUIHarness(cfg harnessConfig) error {
	runner := newHarnessRunner(cfg)
	runner.Start()

	model := newTUIModel(runner, cfg)
	p := tea.NewProgram(model, tea.WithAltScreen())

	final, err := p.Run()
	runner.Stop()

	if m, ok := final.(tuiModel); ok && m.exported > 0 {
		fmt.Printf("StrataVM exported %d file(s). Session log: %s\n", m.exported, m.logPath)
	}
	return err
}
