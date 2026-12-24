package daemon

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// startDetached starts cmd without a console. Go passes the child only its three
// standard handles, so it cannot keep our parent's pipes open.
func startDetached(newCmd func() *exec.Cmd) error {
	const flags = windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP
	start := func(flags uint32) (*exec.Cmd, error) {
		cmd := newCmd()
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: flags}
		return cmd, cmd.Start()
	}
	cmd, err := start(flags | windows.CREATE_BREAKAWAY_FROM_JOB)
	if err != nil { // the job object may forbid breaking away
		cmd, err = start(flags)
	}
	if err != nil {
		return err
	}
	return cmd.Process.Release()
}
