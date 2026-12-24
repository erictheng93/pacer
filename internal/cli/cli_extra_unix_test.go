//go:build unix

package cli

import (
	"runtime"
	"testing"
)

// Programs such as busybox decide what to do from the name they were called by.
func TestRunKeepsTheCommandName(t *testing.T) {
	h := newHarness(t, &scripted{onAcquire: granted})
	if code := h.run("run", "--task", "x", "--", "sh", "-c", `echo "$0"`); code != 0 || h.out.String() != "sh\n" {
		t.Errorf("exit %d, called as %q", code, h.out)
	}
}

func TestDoctorReportsContainer(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux only")
	}
	h := newHarness(t, brokerClient{newBroker(t)})
	h.run("doctor", "--json")
	want := "ok"
	if inContainer("/") {
		want = "warn"
	}
	if got := checkStatus(t, oneObject(t, h.out.String()), "container"); got != want {
		t.Errorf("container check %q, want %q", got, want)
	}
}
