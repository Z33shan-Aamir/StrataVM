package cli

import (
	"regexp"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// These helpers exist so the TUI can be driven from unit tests without a real
// terminal. They are tiny wrappers over bubbletea/lipgloss primitives.

func keyRunes(r rune) tea.KeyMsg {
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}}
}

func keyEnter() tea.KeyMsg {
	return tea.KeyMsg{Type: tea.KeyEnter}
}

func keyCtrlC() tea.KeyMsg {
	return tea.KeyMsg{Type: tea.KeyCtrlC}
}

var ansiPattern = regexp.MustCompile("\x1b\\[[0-9;?]*[a-zA-Z]")

// stripANSI removes SGR/CSI escape sequences for assertions.
func stripANSI(s string) string {
	return ansiPattern.ReplaceAllString(s, "")
}

// visibleWidth is the number of terminal cells a styled line occupies.
func visibleWidth(s string) int {
	return lipgloss.Width(s)
}

var _ = ansi.StringWidth
