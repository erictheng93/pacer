package tests

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/erictheng93/pacer/internal/daemon"
	"github.com/erictheng93/pacer/internal/protocol"
	"github.com/erictheng93/pacer/internal/provider"
)

// A daemon restart forgets every lease. The running command must survive it and
// its slots must be booked again with the new daemon.
func TestRunSurvivesDaemonRestart(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(`{"default_lease_ttl_seconds":10}`), 0o600); err != nil {
		t.Fatal(err)
	}
	serve := func() (stop func()) {
		fake := provider.NewFake(provider.Snapshot{LogicalCores: 5, TotalRAMMB: 65536, AvailRAMMB: 60000, DiskFreeMB: 1e6})
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- daemon.Serve(ctx, daemon.Options{Dir: home, Version: "dev", Provider: fake}) }()
		for range 100 {
			if _, err := readState(home); err == nil {
				return func() {
					cancel()
					if err := <-done; err != nil {
						t.Error(err)
					}
				}
			}
			time.Sleep(50 * time.Millisecond)
		}
		cancel()
		t.Fatal("daemon did not start")
		return nil
	}
	leases := func() []protocol.LeaseInfo {
		return decode[protocol.LeaseList](t, run(t, home, "lease", "list", "--json")).Leases
	}

	stop := serve()
	self, _ := os.Executable()
	c := command(home, "run", "--task", "cpu_heavy", "--count", "3", "--", self)
	c.Env = append(c.Env, "E2E_CHILD_SLEEP=10s")
	if err := c.Start(); err != nil {
		stop()
		t.Fatal(err)
	}
	var old []protocol.LeaseInfo
	for i := 0; i < 50 && len(old) == 0; i++ {
		time.Sleep(50 * time.Millisecond)
		old = leases()
	}
	stop()
	stop = serve() // well before the first renewal, 3.3 s after the grant
	defer func() { stop() }()
	if len(old) != 1 {
		t.Fatalf("before the restart: %+v", old)
	}

	time.Sleep(6 * time.Second)
	if now := leases(); len(now) != 1 || now[0].GrantedCount != 3 || now[0].LeaseID == old[0].LeaseID || now[0].Owner != old[0].Owner {
		t.Errorf("after the restart: %+v, before: %+v", now, old)
	}
	c.Wait()
	if code := c.ProcessState.ExitCode(); code != 7 {
		t.Errorf("exit code %d, want the child's 7", code)
	}
	if left := leases(); len(left) != 0 {
		t.Errorf("the new lease was not released: %+v", left)
	}
}
