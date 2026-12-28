package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/erictheng93/pacer/internal/broker"
	"github.com/erictheng93/pacer/internal/daemon"
	"github.com/erictheng93/pacer/internal/protocol"
)

const childEnv = "PACER_CLI_TEST_CHILD"

// TestMain lets the test binary stand in for the command pacer runs.
func TestMain(m *testing.M) {
	if os.Getenv(childEnv) != "" {
		os.Exit(child(os.Args[1:]))
	}
	os.Exit(m.Run())
}

func child(args []string) int {
	switch args[0] {
	case "exit":
		n, _ := strconv.Atoi(args[1])
		return n
	case "env":
		for _, kv := range os.Environ() {
			if strings.HasPrefix(strings.ToUpper(kv), "PACER_") && !strings.HasPrefix(kv, childEnv) {
				fmt.Println(kv)
			}
		}
	case "echo":
		io.Copy(os.Stdout, os.Stdin)
		fmt.Fprint(os.Stderr, "child-stderr")
		fmt.Printf("args=%q", args[1:])
	case "touch":
		os.WriteFile(args[1], nil, 0o600)
	case "wait-file": // run until the test creates the file
		os.WriteFile(args[1]+".ready", nil, 0o600)
		for range 1000 {
			if _, err := os.Stat(args[1]); err == nil {
				return 7
			}
			time.Sleep(10 * time.Millisecond)
		}
		return 99
	case "wait-signal":
		c := make(chan os.Signal, 1)
		signal.Notify(c, os.Interrupt, syscall.SIGTERM)
		os.WriteFile(args[1], nil, 0o600)
		select {
		case s := <-c:
			return 40 + int(s.(syscall.Signal))
		case <-time.After(10 * time.Second):
			return 99
		}
	case "kill-self":
		p, _ := os.FindProcess(os.Getpid())
		p.Kill()
		time.Sleep(10 * time.Second)
	}
	return 0
}

// runHarness also arranges for the test binary to act as the command.
func runHarness(t *testing.T, c client) *harness {
	h := newHarness(t, c)
	t.Setenv(childEnv, "1")
	return h
}

// runArgs builds "pacer run <flags> -- <this test binary> <childArgs>".
func runArgs(flags string, childArgs ...string) []string {
	return slices.Concat([]string{"run"}, strings.Fields(flags), []string{"--", os.Args[0]}, childArgs)
}

func held(b *broker.Broker) []protocol.LeaseInfo { return b.List().Leases }

func take(t *testing.T, b *broker.Broker, task string, n int) string {
	t.Helper()
	r, err := b.Acquire(protocol.AcquireRequest{TaskType: task, RequestedCount: n, Owner: "test"})
	if err != nil || r.GrantedCount != n {
		t.Fatal(r, err)
	}
	return *r.LeaseID
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 500 {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting for " + what)
}

func exists(path string) func() bool {
	return func() bool { _, err := os.Stat(path); return err == nil }
}

func (h *harness) start(args []string) <-chan int {
	done := make(chan int, 1)
	go func() { done <- h.app.main(args) }()
	return done
}

func result(t *testing.T, done <-chan int) int {
	t.Helper()
	select {
	case code := <-done:
		return code
	case <-time.After(15 * time.Second):
		t.Fatal("pacer run did not return")
		return 0
	}
}

func TestRunPassesThroughAndReleases(t *testing.T) {
	b := newBroker(t)
	h := runHarness(t, brokerClient{b})
	for _, want := range []int{0, 3, 125} {
		if code := h.run(runArgs("--task mem_heavy --count 2", "exit", strconv.Itoa(want))...); code != want {
			t.Errorf("exit %d, want %d: %s", code, want, h.err)
		}
		if len(held(b)) != 0 {
			t.Fatal("lease not released")
		}
	}

	h.app.stdin = strings.NewReader("from-stdin ")
	if code := h.run(runArgs("--task cpu_heavy", "echo", "a b", "--", "-h", "$HOME")...); code != 0 {
		t.Fatal(code, h.err)
	}
	if got, want := h.out.String(), `from-stdin args=["a b" "--" "-h" "$HOME"]`; got != want {
		t.Errorf("stdout %q, want %q", got, want)
	}
	if h.err.String() != "child-stderr" {
		t.Errorf("stderr %q", h.err)
	}
}

func TestRunEnvironmentAndOwner(t *testing.T) {
	b := newBroker(t)
	h := runHarness(t, brokerClient{b})
	// An outer agent_spawn lease does not stop this run from taking its own.
	t.Setenv("PACER_LEASE_ID", "outer")
	t.Setenv("PACER_TASK_TYPE", "agent_spawn")
	t.Setenv("PACER_GRANTED_COUNT", "9")
	take(t, b, "mem_heavy", 2)
	if code := h.run(runArgs("--task mem_heavy --count 4 --allow-partial", "env")...); code != 0 {
		t.Fatal(code, h.err)
	}
	var keys []string
	env := map[string]string{}
	for _, line := range strings.Fields(h.out.String()) {
		k, v, _ := strings.Cut(line, "=")
		keys, env[k] = append(keys, k), v
	}
	slices.Sort(keys)
	if want := []string{"PACER_GRANTED_COUNT", "PACER_HOME", "PACER_LEASE_ID", "PACER_TASK_TYPE"}; !slices.Equal(keys, want) {
		t.Errorf("duplicate or missing variables: %v", keys)
	}
	if env["PACER_GRANTED_COUNT"] != "2" || env["PACER_TASK_TYPE"] != "mem_heavy" || len(env["PACER_LEASE_ID"]) != 32 {
		t.Errorf("env: %v", env)
	}

	// The default owner names this process.
	stop := filepath.Join(t.TempDir(), "stop")
	done := h.start(runArgs("--task io_heavy", "wait-file", stop))
	waitFor(t, "the lease", func() bool { return len(held(b)) == 2 })
	if got := held(b)[1].Owner; got != "run-"+strconv.Itoa(os.Getpid()) {
		t.Errorf("owner %q", got)
	}
	os.WriteFile(stop, nil, 0o600)
	result(t, done)
}

func TestRunNestedTakesNoLease(t *testing.T) {
	h := runHarness(t, nil) // nil: any use of the daemon fails the test
	t.Setenv("PACER_LEASE_ID", "outer")
	t.Setenv("PACER_TASK_TYPE", "cpu_heavy")
	if code := h.run(runArgs("--task mem_heavy --count 3", "env")...); code != 0 {
		t.Fatal(code, h.err)
	}
	if !strings.Contains(h.out.String(), "PACER_LEASE_ID=outer") || strings.Contains(h.out.String(), "PACER_GRANTED_COUNT") {
		t.Errorf("env: %q", h.out)
	}
	if code := h.run(runArgs("--task mem_heavy", "exit", "5")...); code != 5 {
		t.Error(code)
	}
}

func TestRunBeforeStartFailures(t *testing.T) {
	h := runHarness(t, nil) // no case here may acquire
	plain := filepath.Join(t.TempDir(), "plain.txt")
	os.WriteFile(plain, []byte("text"), 0o600)
	for _, c := range []struct {
		args []string
		want int
	}{
		{[]string{"run"}, 125},
		{[]string{"run", "--task", "cpu_heavy"}, 125},
		{[]string{"run", "--task", "cpu_heavy", "--"}, 125},
		{[]string{"run", "--task", "cpu_heavy", "go", "version"}, 125},
		{[]string{"run", "stray", "--task", "cpu_heavy", "--", "go"}, 125},
		{[]string{"run", "--", "go"}, 125},
		{[]string{"run", "--tsak", "x", "--", "go"}, 125},
		{[]string{"run", "--json", "--task", "cpu_heavy", "--", "go"}, 125},
		{[]string{"run", "--task", "cpu_heavy", "--wait", "soon", "--", "go"}, 125},
		{[]string{"run", "--task", "cpu_heavy", "--wait", "-1s", "--", "go"}, 125},
		{[]string{"run", "--task", "cpu_heavy", "--", "pacer-no-such-command"}, 127},
		{[]string{"run", "--task", "cpu_heavy", "--", filepath.Join(t.TempDir(), "missing")}, 127},
		{[]string{"run", "--task", "cpu_heavy", "--", t.TempDir()}, 126},
	} {
		if code := h.run(c.args...); code != c.want || h.out.String() != "" || h.err.String() == "" {
			t.Errorf("%q: exit %d, want %d; stdout %q stderr %q", c.args, code, c.want, h.out, h.err)
		}
	}
	if runtime.GOOS != "windows" {
		if code := h.run("run", "--task", "cpu_heavy", "--", plain); code != 126 {
			t.Errorf("not executable: %d %s", code, h.err)
		}
		t.Setenv("PATH", filepath.Dir(plain))
		if code := h.run("run", "--task", "cpu_heavy", "--", "plain.txt"); code != 126 {
			t.Errorf("not executable in PATH: %d %s", code, h.err)
		}
	}
}

// A file that looks executable but cannot start must not keep its slots.
func TestRunStartFailureReleases(t *testing.T) {
	b := newBroker(t)
	h := runHarness(t, brokerClient{b})
	bad := filepath.Join(t.TempDir(), "bad.exe")
	os.WriteFile(bad, []byte("not a program"), 0o700)
	if code := h.run("run", "--task", "cpu_heavy", "--", bad); code != 126 {
		t.Errorf("exit %d: %s", code, h.err)
	}
	if len(held(b)) != 0 {
		t.Error("lease not released")
	}
}

func TestRunPacerFailures(t *testing.T) {
	for _, err := range []error{
		&daemon.UnavailableError{Message: "no daemon"},
		&daemon.ConfigError{Err: fmt.Errorf("bad")},
		&protocol.Error{Code: protocol.CodeInternal, Message: "m"},
	} {
		h := runHarness(t, failing{err: err})
		if code := h.run(runArgs("--task cpu_heavy", "exit", "0")...); code != 125 || h.err.String() == "" {
			t.Errorf("%v: exit %d", err, code)
		}
	}
}

func TestRunWaiting(t *testing.T) {
	b := newBroker(t)
	h := runHarness(t, brokerClient{b})
	id := take(t, b, "mem_heavy", 3)
	marker := filepath.Join(t.TempDir(), "ran")

	// Without --allow-partial one free slot is not enough. The retry interval is
	// 5 s, which must not be slept past the deadline.
	start := time.Now()
	code := h.run(runArgs("--task mem_heavy --count 2 --wait 300ms", "touch", marker)...)
	if d := time.Since(start); code != 124 || d < 300*time.Millisecond || d > 2*time.Second {
		t.Errorf("exit %d after %v: %s", code, d, h.err)
	}
	if exists(marker)() || len(held(b)) != 1 {
		t.Error("command ran or lease leaked")
	}

	// Capacity problems never wait.
	start = time.Now()
	if code := h.run(runArgs("--task mem_heavy --count 5 --wait 1m", "exit", "0")...); code != 125 || time.Since(start) > time.Second {
		t.Errorf("exit %d after %v: %s", code, time.Since(start), h.err)
	}

	// Slots freed while waiting are picked up.
	time.AfterFunc(100*time.Millisecond, func() { b.Release(id) })
	take(t, b, "mem_heavy", 1)
	if code := h.run(runArgs("--task mem_heavy --count 2 --wait 1s", "exit", "0")...); code != 0 {
		t.Errorf("exit %d: %s", code, h.err)
	}
}

func TestRunSignalWhileWaiting(t *testing.T) {
	b := newBroker(t)
	take(t, b, "mem_heavy", 4)
	for sig, want := range map[os.Signal]int{os.Interrupt: 130, syscall.SIGTERM: 143} {
		h := runHarness(t, brokerClient{b})
		marker := filepath.Join(t.TempDir(), "ran")
		done := h.start(runArgs("--task mem_heavy --wait 1m", "touch", marker))
		h.signalChan(t) <- sig
		if code := result(t, done); code != want || exists(marker)() {
			t.Errorf("%v: exit %d, want %d", sig, code, want)
		}
	}
}

// flaky drops the lease in the real broker before the first renewal, so that
// renewal gets a genuine lease_not_found.
type flaky struct {
	brokerClient
	once     sync.Once
	onDrop   func()
	renewErr error // if set, every renewal fails with it
}

func (f *flaky) Renew(ctx context.Context, id string, ttl *int) (protocol.RenewResponse, error) {
	if f.renewErr != nil {
		return protocol.RenewResponse{}, f.renewErr
	}
	f.once.Do(func() {
		f.b.Release(id)
		if f.onDrop != nil {
			f.onDrop()
		}
	})
	return f.brokerClient.Renew(ctx, id, ttl)
}

func TestRunRenews(t *testing.T) {
	b := newBroker(t)
	h := runHarness(t, brokerClient{b})
	h.app.heartbeat = 20 * time.Millisecond
	stop := filepath.Join(t.TempDir(), "stop")
	done := h.start(runArgs("--task io_heavy", "wait-file", stop))
	waitFor(t, "the lease", func() bool { return len(held(b)) == 1 })
	// The broker reports whole seconds, rounded up: a renewal after one second of
	// waiting brings the remaining TTL back to 60.
	time.Sleep(1100 * time.Millisecond)
	if got := held(b)[0].RemainingTTLSeconds; got != 60 {
		t.Errorf("remaining TTL %d, not renewed", got)
	}
	os.WriteFile(stop, nil, 0o600)
	if code := result(t, done); code != 7 || len(held(b)) != 0 || h.err.String() != "" {
		t.Errorf("exit %d, leases %v, stderr %q", code, held(b), h.err)
	}
}

func TestRunReacquiresLostLease(t *testing.T) {
	b := newBroker(t)
	var blocker string
	c := &flaky{brokerClient: brokerClient{b}}
	// Someone else takes the slots, so the first re-acquire fails.
	c.onDrop = func() { blocker = take(t, b, "mem_heavy", 3) }
	h := runHarness(t, c)
	h.app.heartbeat = 20 * time.Millisecond
	take(t, b, "mem_heavy", 1)
	stop := filepath.Join(t.TempDir(), "stop")
	done := h.start(runArgs("--task mem_heavy --count 4 --allow-partial", "wait-file", stop))
	waitFor(t, "a failed re-acquire", func() bool { return strings.Contains(h.err.String(), "retry") })
	b.Release(blocker)
	waitFor(t, "a new lease", func() bool { return len(held(b)) == 2 })
	if got := held(b)[1].GrantedCount; got != 3 {
		t.Errorf("re-acquired %d, want the granted 3", got)
	}
	os.WriteFile(stop, nil, 0o600)
	if code := result(t, done); code != 7 || len(held(b)) != 1 {
		t.Errorf("exit %d, leases %v: %s", code, held(b), h.err)
	}
}

func TestRunRenewFailureOnlyWarns(t *testing.T) {
	b := newBroker(t)
	h := runHarness(t, &flaky{brokerClient: brokerClient{b}, renewErr: &daemon.UnavailableError{Message: "gone"}})
	h.app.heartbeat = 20 * time.Millisecond
	stop := filepath.Join(t.TempDir(), "stop")
	done := h.start(runArgs("--task io_heavy", "wait-file", stop))
	waitFor(t, "a warning", func() bool { return strings.Contains(h.err.String(), "gone") })
	os.WriteFile(stop, nil, 0o600)
	if code := result(t, done); code != 7 || len(held(b)) != 0 {
		t.Errorf("exit %d: %s", code, h.err)
	}
}

func TestRunSignalWhileRunning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the console delivers Ctrl+C to the child itself")
	}
	b := newBroker(t)
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		if !needsForward(sig) {
			continue // in a terminal pacer leaves Ctrl+C to it, and nobody presses it here
		}
		h := runHarness(t, brokerClient{b})
		ready := filepath.Join(t.TempDir(), "ready")
		done := h.start(runArgs("--task io_heavy", "wait-signal", ready))
		ch := h.signalChan(t)
		waitFor(t, "the child", exists(ready))
		ch <- sig
		if code := result(t, done); code != 40+int(sig) || len(held(b)) != 0 {
			t.Errorf("%v: exit %d, leases %v: %s", sig, code, held(b), h.err)
		}
	}
	h := runHarness(t, brokerClient{b})
	if code := h.run(runArgs("--task io_heavy", "kill-self")...); code != 128+9 || len(held(b)) != 0 {
		t.Errorf("killed child: exit %d: %s", code, h.err)
	}
}

func TestRunIgnoresSignalsOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows only")
	}
	b := newBroker(t)
	h := runHarness(t, brokerClient{b})
	stop := filepath.Join(t.TempDir(), "stop")
	done := h.start(runArgs("--task io_heavy", "wait-file", stop))
	ch := h.signalChan(t)
	waitFor(t, "the child", exists(stop+".ready")) // a signal before it starts cancels the run
	ch <- os.Interrupt
	time.Sleep(200 * time.Millisecond)
	os.WriteFile(stop, nil, 0o600)
	if code := result(t, done); code != 7 || len(held(b)) != 0 {
		t.Errorf("exit %d: %s", code, h.err)
	}
}

// signalChan returns the channel pacer listens on, once it is listening.
func (h *harness) signalChan(t *testing.T) chan<- os.Signal {
	t.Helper()
	select {
	case ch := <-h.signals:
		return ch
	case <-time.After(5 * time.Second):
		t.Fatal("pacer is not listening for signals")
		return nil
	}
}
