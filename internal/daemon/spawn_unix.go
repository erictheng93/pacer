//go:build unix

package daemon

import (
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/unix"
)

// startDetached starts cmd in its own session, away from the terminal.
func startDetached(newCmd func() *exec.Cmd) error {
	cmd := newCmd()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	// Descriptors above stderr that our parent passed to us, such as a make
	// jobserver pipe, would stay open for the daemon's whole life. A nil entry
	// closes one in the child only.
	highest := 2
	for fd := 3; fd < 1024; fd++ {
		if flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); err == nil && flags&unix.FD_CLOEXEC == 0 {
			highest = fd
		}
	}
	cmd.ExtraFiles = make([]*os.File, highest-2)
	if err := cmd.Start(); err != nil {
		return err
	}
	// Waiting releases the handle and reaps the daemon if it exits before a
	// long-lived client such as "pacer mcp" does.
	go func() { _ = cmd.Wait() }()
	return nil
}
