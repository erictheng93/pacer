//go:build unix

package cli

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// needsForward reports whether the command did not get the signal itself. The
// terminal sends Ctrl+C to its whole foreground process group; a second one
// makes many tools quit without cleaning up.
func needsForward(s os.Signal) bool {
	if s != syscall.SIGINT {
		return true
	}
	tty, err := os.Open("/dev/tty")
	if err != nil {
		return true
	}
	defer tty.Close()
	foreground, err := unix.IoctlGetInt(int(tty.Fd()), unix.TIOCGPGRP)
	return err != nil || foreground != unix.Getpgrp()
}
