//go:build linux

package cli

import (
	"os"

	"golang.org/x/sys/unix"
)

// isTerminal reports whether f is a real interactive terminal. A plain
// `ModeCharDevice` check is not enough: /dev/null is also a character device,
// which would make piped and backgrounded runs look interactive.
func isTerminal(f *os.File) bool {
	if f == nil {
		return false
	}
	_, err := unix.IoctlGetTermios(int(f.Fd()), unix.TCGETS)
	return err == nil
}
