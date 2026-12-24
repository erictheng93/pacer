package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/erictheng93/pacer/internal/provider"
)

// The test binary doubles as the pacer executable: clients spawn
// os.Executable() with "daemon", and one test needs a separate client process.
func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == "daemon" {
		if v := os.Getenv("PACER_TEST_API"); v != "" {
			apiVersion, _ = strconv.Atoi(v)
		}
		err := Serve(context.Background(), Options{Dir: os.Getenv("PACER_HOME"), Version: "test", Provider: fakeMachine()})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if len(os.Args) == 3 && os.Args[1] == "client" {
		h, err := NewClient(os.Args[2], "test").Health(context.Background())
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(h.PID)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// fakeMachine has room for eight cpu_heavy slots.
func fakeMachine() *provider.Fake {
	return provider.NewFake(provider.Snapshot{LogicalCores: 10, TotalRAMMB: 32768, AvailRAMMB: 24000, DiskFreeMB: 100000})
}

// testDir is a state directory whose daemons are stopped, and have exited,
// before it is removed. The idle timeout is a net for leaked daemons.
func testDir(t *testing.T, config string) string {
	t.Helper()
	dir := t.TempDir()
	if config == "" {
		config = `{"idle_shutdown_seconds": 60}`
	}
	writeFile(t, filepath.Join(dir, "config.json"), config)
	t.Cleanup(func() {
		st, stateErr := readState(dir)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if _, err := NewClient(dir, "test").Stop(ctx, true); err != nil {
			t.Errorf("cleanup: %v", err)
		}
		// Windows cannot remove the directory while a process still runs in it.
		if stateErr == nil && st.PID != os.Getpid() {
			if p, err := os.FindProcess(st.PID); err == nil {
				p.Wait() // fails for non-children on Unix, where it does not matter
			}
		}
	})
	return dir
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeStateFile(t *testing.T, dir string, st state) {
	t.Helper()
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "daemon.json"), string(b))
}
