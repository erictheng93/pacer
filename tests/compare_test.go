package tests

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/erictheng93/pacer/internal/daemon"
	"github.com/erictheng93/pacer/internal/measure"
	"github.com/erictheng93/pacer/internal/protocol"
)

// TestCompareBuilds is an opt-in experiment, not a CI performance threshold.
// Run alone on an otherwise quiet machine. Use the real sampler and default
// policy, warming the daemon outside the timed interval. Reverse the order in
// the second pair to reduce sensitivity to cache warming and background load.
func TestCompareBuilds(t *testing.T) {
	if os.Getenv("PACER_COMPARE") != "1" {
		t.Skip("set PACER_COMPARE=1 to compare two simultaneous full builds")
	}
	home := realHome(t)
	if r := run(t, home, "status"); r.code != 0 {
		t.Fatal(r.stderr)
	}
	for _, paced := range []bool{false, true, true, false} {
		compareBuilds(t, home, paced)
	}
}

func compareBuilds(t *testing.T, home string, paced bool) {
	dir := t.TempDir()
	const jobs = 2
	var output [jobs]bytes.Buffer
	var roots []int
	done := make(chan error, jobs)
	start := time.Now()
	for i := range jobs {
		// Force recompilation in both arms. Keep compiler-internal parallelism
		// identical and bound even the unmanaged arm to two jobs per build.
		path := filepath.Join(dir, []string{"a", "b"}[i])
		workers := "2"
		if paced {
			workers = "__SLOTS__"
		}
		args := []string{"build", "-a", "-p", workers, "-o", path, "../cmd/pacer"}
		var cmd *exec.Cmd
		if paced {
			cmd = command(home, append([]string{"run", "--task", "cpu_heavy", "--count", "2", "--", "go"}, args...)...)
		} else {
			cmd = exec.Command("go", args...)
			cmd.Env = os.Environ()
		}
		cmd.Env = append(cmd.Env, "GOMAXPROCS=2", "PACER_LEASE_ID=", "PACER_GRANTED_COUNT=", "PACER_TASK_TYPE=")
		cmd.Stdout, cmd.Stderr = &output[i], &output[i]
		if err := cmd.Start(); err != nil {
			for range roots {
				<-done
			}
			t.Fatal(err)
		}
		roots = append(roots, cmd.Process.Pid)
		go func() { done <- cmd.Wait() }()
	}
	var tree measure.Tree
	tree.Sample(roots...)
	tick := time.NewTicker(measure.Interval)
	defer tick.Stop()
	for remaining := jobs; remaining > 0; {
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
			remaining--
		case <-tick.C:
			tree.Sample(roots...)
		}
	}
	elapsed := time.Since(start)
	if t.Failed() {
		t.Fatal(output[0].String(), output[1].String())
	}
	u := tree.Usage()
	if u.PeakRSSMB == nil {
		t.Fatal("no memory sample")
	}
	var grants []int
	if paced {
		f, err := os.Open(filepath.Join(home, daemon.RunsFile))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		lines := bufio.NewScanner(f)
		for lines.Scan() {
			var e protocol.RunEvent
			if err := json.Unmarshal(lines.Bytes(), &e); err != nil {
				t.Fatal(err)
			}
			if e.Event == "started" && !e.Time.Before(start) {
				grants = append(grants, e.GrantedCount)
			}
		}
		if lines.Err() != nil || len(grants) != jobs {
			t.Fatal("missing starts", grants, lines.Err())
		}
	}
	t.Logf("paced=%t wall=%.2fs combined sampled peak RSS=%.1f MiB samples=%d grants=%v", paced, elapsed.Seconds(), *u.PeakRSSMB, u.Samples, grants)
}
