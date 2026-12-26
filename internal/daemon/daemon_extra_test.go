package daemon

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shirou/gopsutil/v4/process"

	"github.com/erictheng93/pacer/internal/broker"
	"github.com/erictheng93/pacer/internal/config"
	"github.com/erictheng93/pacer/internal/protocol"
	"github.com/erictheng93/pacer/internal/provider"
)

// newHandler returns a server without a listener, and a function that calls it.
func newHandler(t *testing.T) (*server, func(method, path, token, body string) *httptest.ResponseRecorder) {
	t.Helper()
	b := broker.New(config.Default(), fakeMachine(), time.Now)
	if err := b.WarmUp(t.Context()); err != nil {
		t.Fatal(err)
	}
	s := &server{broker: b, host: "h", token: "t", stop: func() {}}
	return s, func(method, path, token, body string) *httptest.ResponseRecorder {
		q := httptest.NewRequest(method, path, strings.NewReader(body))
		q.Host = "h"
		q.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, q)
		return w
	}
}

// Another local program that keeps knocking must not keep the daemon alive.
func TestOnlyAuthorizedRequestsCountAsActivity(t *testing.T) {
	t.Parallel()
	s, call := newHandler(t)
	if w := call("GET", "/v1/health", "wrong", ""); w.Code != 401 || !s.lastRequest.IsZero() {
		t.Errorf("status %d, last request %v", w.Code, s.lastRequest)
	}
	if w := call("GET", "/v1/health", "t", ""); w.Code != 200 || time.Since(s.lastRequest) > time.Second {
		t.Errorf("status %d, last request %v", w.Code, s.lastRequest)
	}
}

func TestClosingDaemonTurnsNewWorkAway(t *testing.T) {
	t.Parallel()
	s, call := newHandler(t)
	const body = `{"task_type":"cpu_heavy","requested_count":1,"owner":"me"}`
	id := *decode[protocol.AcquireResponse](t, call("POST", "/v1/leases", "t", body).Body.Bytes()).LeaseID
	if w := call("POST", "/v1/shutdown", "t", `{"force":true}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	if w := call("GET", "/v1/health", "t", ""); w.Code != 503 {
		t.Errorf("health = %d", w.Code)
	}
	if w := call("POST", "/v1/leases", "t", body); w.Code != 503 || len(s.broker.List().Leases) != 1 {
		t.Errorf("acquire = %d", w.Code)
	}
	if w := call("DELETE", "/v1/leases/"+id, "t", ""); w.Code != 200 {
		t.Errorf("release = %d", w.Code)
	}
}

func TestClientGivesUpAfterThreeLostRequests(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]http.HandlerFunc{
		"503":         func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) },
		"no response": func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) },
	} {
		dir := t.TempDir()
		var n atomic.Int32
		fakeDaemon(t, dir, func(w http.ResponseWriter, r *http.Request) { n.Add(1); answer(w, r) })
		_, err := NewClient(dir, "test").List(ctxT(t))
		wantUnavailable(t, err, "lost contact")
		if n := n.Load(); n != 3 {
			t.Errorf("%s: %d requests, want 3", name, n)
		}
	}
}

func TestClientRetriesA503(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var n atomic.Int32
	fakeDaemon(t, dir, func(w http.ResponseWriter, _ *http.Request) {
		if n.Add(1) == 1 {
			w.WriteHeader(503)
			return
		}
		io.WriteString(w, `{"leases":[]}`)
	})
	if _, err := NewClient(dir, "test").List(ctxT(t)); err != nil || n.Load() != 2 {
		t.Errorf("%v after %d requests", err, n.Load())
	}
}

func TestClientReportsUnreadableAnswers(t *testing.T) {
	t.Parallel()
	for body, c := range map[string]struct {
		status int
		words  string
	}{
		"<html>": {200, "unreadable response"},
		"oops":   {500, "unexpected HTTP 500"},
		"{}":     {404, "unexpected HTTP 404"},
	} {
		dir := t.TempDir()
		fakeDaemon(t, dir, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(c.status)
			io.WriteString(w, body)
		})
		_, err := NewClient(dir, "test").List(ctxT(t))
		wantUnavailable(t, err, c.words)
	}
}

// Go would repeat the token to another port of the same host.
func TestClientDoesNotFollowRedirects(t *testing.T) {
	t.Parallel()
	var reached atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached.Store(true)
		io.WriteString(w, `{"leases":[]}`)
	}))
	defer other.Close()
	dir := t.TempDir()
	fakeDaemon(t, dir, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL, http.StatusFound) })
	_, err := NewClient(dir, "test").List(ctxT(t))
	wantUnavailable(t, err, "302")
	if reached.Load() {
		t.Error("the redirect was followed")
	}
}

func TestUnusableStateFileIsReplaced(t *testing.T) {
	t.Parallel()
	for name, content := range map[string]string{"empty": "", "cut off": `{"pid":1,"po`} {
		dir := testDir(t, "")
		writeFile(t, filepath.Join(dir, stateFile), content)
		start := time.Now()
		h := health(t, NewClient(dir, "test"))
		st, err := readState(dir)
		if err != nil || st.PID != h.PID || h.PID == os.Getpid() {
			t.Errorf("%s: health %+v, state %+v, %v", name, h, st, err)
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("%s: took %v", name, d)
		}
	}
}

// signalling reports its first sample, which the daemon takes with the lock held.
type signalling struct {
	provider.MetricsProvider
	once  sync.Once
	begun chan struct{}
}

func (s *signalling) Snapshot(ctx context.Context) (provider.Snapshot, error) {
	s.once.Do(func() { close(s.begun) })
	return s.MetricsProvider.Snapshot(ctx)
}

// A daemon that is warming up has a lock but no address yet.
func TestStopDuringWarmUp(t *testing.T) {
	t.Parallel()
	dir := testDir(t, "")
	p := &signalling{MetricsProvider: fakeMachine(), begun: make(chan struct{})}
	done := make(chan error, 1)
	go func() { done <- Serve(context.Background(), Options{Dir: dir, Version: "test", Provider: p}) }()
	<-p.begun
	if _, err := os.Stat(filepath.Join(dir, stateFile)); err == nil {
		t.Fatal("daemon.json exists before the warm-up is over")
	}
	if r, err := NewClient(dir, "test").Stop(ctxT(t), false); err != nil || !r.Stopped {
		t.Fatalf("Stop = %+v, %v", r, err)
	}
	(&running{dir: dir, done: done}).exited(t, 3*time.Second)
}

func TestCancelDuringWarmUpIsACleanExit(t *testing.T) {
	t.Parallel()
	dir := testDir(t, "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := &signalling{MetricsProvider: fakeMachine(), begun: make(chan struct{})}
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, Options{Dir: dir, Version: "test", Provider: p}) }()
	<-p.begun
	cancel()
	(&running{dir: dir, done: done}).exited(t, 3*time.Second)
}

func TestServeFailsWithoutMetrics(t *testing.T) {
	t.Parallel()
	dir := testDir(t, "")
	broken := fakeMachine()
	broken.Set(provider.Snapshot{}, errors.New("no counters"))
	if err := Serve(context.Background(), Options{Dir: dir, Version: "test", Provider: broken}); err == nil || !strings.Contains(err.Error(), "no counters") {
		t.Errorf("Serve = %v", err)
	}
	if _, err := readState(dir); err == nil || locked(dir) {
		t.Error("a daemon that cannot measure still advertises itself")
	}
}

func TestDaemonKeepsSampling(t *testing.T) {
	t.Parallel()
	dir := testDir(t, "")
	machine := fakeMachine()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, Options{Dir: dir, Version: "test", Provider: machine}) }()
	defer func() { cancel(); <-done }()
	c := NewClient(dir, "test")
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := readState(dir); err == nil {
			break
		} else if time.Now().After(deadline) {
			t.Fatal(err)
		}
	}
	machine.Set(provider.Snapshot{LogicalCores: 10, CPUPercent: 42, TotalRAMMB: 32768, AvailRAMMB: 24000, DiskFreeMB: 100000}, nil)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		s, err := c.Status(ctxT(t))
		if err != nil {
			t.Fatal(err)
		}
		if s.CPUCurrentPct == 42 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no new sample: %+v", s)
		}
	}
}

// The idle time starts when the daemon is ready, not at the zero time.
func TestUnusedDaemonStaysForTheIdleTime(t *testing.T) {
	t.Parallel()
	r := serve(t, `{"idle_shutdown_seconds": 3}`)
	start := time.Now()
	r.exited(t, 8*time.Second)
	if d := time.Since(start); d < 2500*time.Millisecond {
		t.Errorf("exited after %v, want 3s", d)
	}
}

func TestIdleZeroNeverStops(t *testing.T) {
	t.Parallel()
	r := serve(t, `{"idle_shutdown_seconds": 0}`)
	select {
	case err := <-r.done:
		t.Fatalf("exited: %v", err)
	case <-time.After(2500 * time.Millisecond): // the check runs every second
	}
}

// A client that arrives as the idle daemon leaves must be sent to the next one.
func TestIdleDaemonClosesBeforeStopping(t *testing.T) {
	t.Parallel()
	s, call := newHandler(t)
	code := 0
	s.stop = func() {
		code = call("POST", "/v1/leases", "t", `{"task_type":"cpu_heavy","requested_count":1,"owner":"me"}`).Code
	}
	s.stopWhenIdle(ctxT(t), time.Second)
	if code != 503 {
		t.Errorf("acquire while stopping = %d, want 503", code)
	}
}

func TestLeasePathIsOneSegment(t *testing.T) {
	t.Parallel()
	_, call := newHandler(t)
	for _, c := range [][2]string{{"DELETE", "/v1/leases/a/b"}, {"POST", "/v1/leases/a/b/renew"}, {"POST", "/v1/leases/a/renew/x"}} {
		if w := call(c[0], c[1], "t", ""); w.Code != 404 || decode[protocol.ErrorBody](t, w.Body.Bytes()).Error.Code != protocol.CodeInvalidArgument {
			t.Errorf("%s %s = %d %s", c[0], c[1], w.Code, w.Body)
		}
	}
}

// lockedDir looks like a daemon that never gets ready.
func lockedDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	release, err := acquireLock(dir)
	if release == nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	return dir
}

func TestClientStopsWaitingForAStuckDaemon(t *testing.T) {
	t.Parallel()
	dir := lockedDir(t)
	start := time.Now()
	_, err := NewClient(dir, "test").Health(ctxT(t))
	wantUnavailable(t, err, "did not answer", logFile, "sandbox")
	if d := time.Since(start); d < 5*time.Second || d > 8*time.Second {
		t.Errorf("gave up after %v, want 5s", d)
	}
	// Spawning would open the log.
	if _, err := os.Stat(filepath.Join(dir, logFile)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("spawned a second daemon while the lock was held: %v", err)
	}
}

func TestCallerCanCancelTheWait(t *testing.T) {
	t.Parallel()
	c := NewClient(lockedDir(t), "test")
	for name, f := range map[string]func(context.Context) error{
		"start": func(ctx context.Context) error { _, err := c.Health(ctx); return err },
		"stop":  func(ctx context.Context) error { _, err := c.Stop(ctx, true); return err },
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		start := time.Now()
		err := f(ctx)
		cancel()
		wantUnavailable(t, err, context.DeadlineExceeded.Error())
		if d := time.Since(start); d > 2*time.Second {
			t.Errorf("%s returned after %v", name, d)
		}
	}
}

func TestStopAcceptsASuccessor(t *testing.T) {
	t.Parallel()
	dir := lockedDir(t)
	writeStateFile(t, dir, state{Token: "new"})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := NewClient(dir, "test").waitGone(ctx, state{Token: "old"}); err != nil {
		t.Errorf("the old daemon is gone, but: %v", err)
	}
	if err := NewClient(dir, "test").waitGone(ctx, state{Token: "new"}); err == nil {
		t.Error("the same daemon still holds the lock")
	}
}

func TestSpawnFailureIsUnavailable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, logFile), 0o700); err != nil { // cannot be opened as a log
		t.Fatal(err)
	}
	_, err := NewClient(dir, "test").Health(ctxT(t))
	wantUnavailable(t, err, "cannot start the daemon", "sandbox")
}

// Otherwise the user could not delete or unmount the project they called from.
func TestSpawnedDaemonRunsInItsStateDir(t *testing.T) {
	t.Parallel()
	dir := testDir(t, "")
	p, err := process.NewProcess(int32(health(t, NewClient(dir, "test")).PID))
	if err != nil {
		t.Fatal(err)
	}
	cwd, err := p.Cwd()
	if err != nil {
		t.Skip("this system does not tell:", err)
	}
	got, err1 := os.Stat(cwd)
	want, err2 := os.Stat(dir)
	if err1 != nil || err2 != nil || !os.SameFile(got, want) {
		t.Errorf("daemon runs in %q, want %q (%v, %v)", cwd, dir, err1, err2)
	}
}

// Windows refuses to replace daemon.json while a client reads it.
func TestRetryBriefly(t *testing.T) {
	t.Parallel()
	busy := errors.New("busy")
	for _, c := range []struct {
		name     string
		failures int
		err      error
		calls    int
		want     error
	}{
		{"passes in the end", 2, busy, 3, nil},
		{"never passes", 1000, busy, 50, busy},
		{"nothing to wait for", 1000, fs.ErrNotExist, 1, fs.ErrNotExist},
	} {
		n := 0
		err := retryBriefly(func() error {
			if n++; n <= c.failures {
				return c.err
			}
			return nil
		})
		if n != c.calls || !errors.Is(err, c.want) {
			t.Errorf("%s: %v after %d calls", c.name, err, n)
		}
	}
}

// An edited config.json takes effect by itself, but never at the cost of a lease.
func TestChangedConfigRestartsTheDaemon(t *testing.T) {
	t.Parallel()
	r := serve(t, `{"idle_shutdown_seconds": 0}`)
	pending := func() bool {
		_, b := r.do(t, "GET", "/v1/health", "")
		return decode[protocol.Health](t, b).RestartPending
	}
	if pending() {
		t.Error("restart pending although nothing changed")
	}
	_, b := r.do(t, "POST", "/v1/leases", `{"task_type":"cpu_heavy","requested_count":1,"owner":"me"}`)
	id := *decode[protocol.AcquireResponse](t, b).LeaseID
	writeFile(t, filepath.Join(r.dir, "config.json"), `{"idle_shutdown_seconds": 60, "reserve": {"cpu_pct": 50}}`)
	select {
	case err := <-r.done:
		t.Fatalf("exited while a lease was active: %v", err)
	case <-time.After(2500 * time.Millisecond): // the check runs every second
	}
	if !pending() {
		t.Error("the pending restart is not reported")
	}
	r.do(t, "DELETE", "/v1/leases/"+id, "")
	r.exited(t, 4*time.Second)

	// The next call simply gets a daemon with the new settings: 5 of 10 cores.
	got, err := NewClient(r.dir, "test").Budget(ctxT(t), "cpu_heavy")
	if err != nil || got.MaxSafeConcurrency != 5 {
		t.Errorf("budget after the restart: %+v, %v", got, err)
	}
}

func TestFingerprint(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	seen := map[string]bool{fingerprint(path): true}
	for _, change := range []func(){
		func() { writeFile(t, path, "{}") },
		func() { writeFile(t, path, "{ }") },
		func() { os.Chtimes(path, time.Time{}, time.Now().Add(-time.Hour)) }, // same size
	} {
		change()
		f := fingerprint(path)
		if seen[f] || f != fingerprint(path) {
			t.Errorf("change not noticed, or unstable: %q", f)
		}
		seen[f] = true
	}
}

// The history survives restarts, unlike the log, and stays private.
func TestHistoryFile(t *testing.T) {
	t.Parallel()
	r := serve(t, "")
	path := filepath.Join(r.dir, HistoryFile)
	writeFile(t, path, "earlier\n")
	r.do(t, "POST", "/v1/leases", `{"task_type":"cpu_heavy","requested_count":2,"owner":"me"}`)
	b, _ := os.ReadFile(path)
	if lines := strings.Split(string(b), "\n"); len(lines) != 3 || lines[0] != "earlier" || !strings.Contains(lines[1], `"event":"granted"`) {
		t.Fatalf("after a grant: %q", b)
	}
	r.do(t, "POST", "/v1/shutdown", `{"force":true}`)
	r.exited(t, 4*time.Second)
	b, _ = os.ReadFile(path)
	if !strings.Contains(string(b), `"end":"daemon_stopped"`) || strings.Contains(string(b), r.st.Token) {
		t.Errorf("after a forced stop: %q", b)
	}
}

// Losing the history must not cost anyone their slots.
func TestUnwritableHistoryDoesNotStopGrants(t *testing.T) {
	t.Parallel()
	r := serve(t, "")
	if err := os.Mkdir(filepath.Join(r.dir, HistoryFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if code, b := r.do(t, "POST", "/v1/leases", `{"task_type":"cpu_heavy","requested_count":1,"owner":"me"}`); code != 200 {
		t.Errorf("%d %s", code, b)
	}
}
