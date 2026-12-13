//go:build !linux

package cli

import "os"

// isTerminal is the portable fallback: any character device is treated as a
// terminal. Linux builds use the termios ioctl in tty_linux.go instead, which
// correctly rejects /dev/null.
func isTerminal(f *os.File) bool {
	if f == nil {
		return false
	}
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0
}
