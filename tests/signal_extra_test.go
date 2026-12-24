//go:build unix

package tests

import (
	"bufio"
	"os/signal"
	"syscall"
	"testing"
	"time"

	"github.com/erictheng93/pacer/internal/protocol"
)

// A real signal to pacer must reach the command and give the slots back.
func TestRunForwardsRealSignals(t *testing.T) {
	t.Parallel()
	home := fakeDaemon(t, "")
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT} {
		if signal.Ignored(sig) { // inherited, as under nohup; pacer rightly leaves it ignored
			t.Logf("%v is ignored here, not tested", sig)
			continue
		}
		c := command(home, "run", "--task", "cpu_heavy", "--", "/bin/sh", "-c", "trap 'exit 9' TERM INT; echo ready; while :; do sleep 0.1; done")
		c.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // no terminal, so nothing else delivers it
		out, err := c.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		// Ends the whole session, so that a lost signal fails instead of hanging.
		killer := time.AfterFunc(10*time.Second, func() { syscall.Kill(-c.Process.Pid, syscall.SIGKILL) })
		if line, err := bufio.NewReader(out).ReadString('\n'); line != "ready\n" {
			t.Fatalf("%q %v", line, err)
		}
		c.Process.Signal(sig)
		c.Wait()
		killer.Stop()
		if code := c.ProcessState.ExitCode(); code != 9 {
			t.Errorf("%v: exit %d, want the command's 9", sig, code)
		}
		if l := decode[protocol.LeaseList](t, run(t, home, "lease", "list", "--json")); len(l.Leases) != 0 {
			t.Errorf("%v: lease not released: %+v", sig, l)
		}
	}
}
