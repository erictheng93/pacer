package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/erictheng93/pacer/internal/protocol"
)

func ctxT(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func acquireOne() protocol.AcquireRequest {
	return protocol.AcquireRequest{TaskType: "cpu_heavy", RequestedCount: 1, Owner: "me"}
}

func health(t *testing.T, c *Client) protocol.Health {
	t.Helper()
	h, err := c.Health(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	var pe *protocol.Error
	if !errors.As(err, &pe) || pe.Code != code {
		t.Errorf("err = %v, want %s", err, code)
	}
}

func wantUnavailable(t *testing.T, err error, words ...string) {
	t.Helper()
	var ue *UnavailableError
	if !errors.As(err, &ue) {
		t.Errorf("err = %v, want *UnavailableError", err)
		return
	}
	for _, w := range words {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("err = %q, want it to mention %q", err, w)
		}
	}
}

func TestConcurrentColdStart(t *testing.T) {
	t.Parallel()
	dir := testDir(t, "")
	var wg sync.WaitGroup
	pids := make([]int, 20)
	for i := range pids {
		wg.Go(func() {
			c := NewClient(dir, "test")
			h, err := c.Health(ctxT(t))
			if err != nil {
				t.Errorf("client %d: %v", i, err)
			}
			pids[i] = h.PID
		})
	}
	wg.Wait()
	for _, p := range pids {
		if p != pids[0] || p == 0 || p == os.Getpid() {
			t.Fatalf("pids = %v, want one spawned daemon", pids)
		}
	}
}

func TestClientCalls(t *testing.T) {
	t.Parallel()
	dir := testDir(t, "")
	c, ctx := NewClient(dir, "test"), ctxT(t)

	b, err := c.Budget(ctx, "cpu_heavy")
	if err != nil || b.MaxSafeConcurrency != 8 {
		t.Fatalf("Budget = %+v, %v", b, err)
	}
	_, err = c.Budget(ctx, "a b&c")
	wantCode(t, err, protocol.CodeInvalidArgument)
	a, err := c.Acquire(ctx, acquireOne())
	if err != nil || a.LeaseID == nil {
		t.Fatalf("Acquire = %+v, %v", a, err)
	}
	ttl := 30
	if r, err := c.Renew(ctx, *a.LeaseID, &ttl); err != nil || r.TTLSeconds != 30 {
		t.Errorf("Renew = %+v, %v", r, err)
	}
	if r, err := c.Renew(ctx, *a.LeaseID, nil); err != nil || r.TTLSeconds != 30 {
		t.Errorf("Renew = %+v, %v", r, err)
	}
	_, err = c.Renew(ctx, "a/b?c", nil)
	wantCode(t, err, protocol.CodeLeaseNotFound)
	if l, err := c.List(ctx); err != nil || len(l.Leases) != 1 {
		t.Errorf("List = %+v, %v", l, err)
	}
	if s, err := c.Status(ctx); err != nil || s.ActiveLeasesCount != 1 || s.Version != "test" {
		t.Errorf("Status = %+v, %v", s, err)
	}
	if r, err := c.Release(ctx, *a.LeaseID); err != nil || !r.Released {
		t.Errorf("Release = %+v, %v", r, err)
	}

	// A daemon that went away between calls is restarted.
	old := health(t, c).PID
	if _, err := c.Stop(ctx, true); err != nil {
		t.Fatal(err)
	}
	if p := health(t, c).PID; p == old {
		t.Errorf("pid %d did not change", p)
	}

	st, err := readState(dir)
	if err != nil {
		t.Fatal(err)
	}
	log, err := os.ReadFile(filepath.Join(dir, "pacer.log"))
	if err != nil || !strings.Contains(string(log), "daemon started") || strings.Contains(string(log), st.Token) {
		t.Errorf("pacer.log = %q, %v", log, err)
	}
}

func TestStop(t *testing.T) {
	t.Parallel()
	dir := testDir(t, "")
	c, ctx := NewClient(dir, "test"), ctxT(t)

	if r, err := c.Stop(ctx, false); err != nil || r.Stopped {
		t.Fatalf("Stop with no daemon = %+v, %v", r, err)
	}
	for _, name := range []string{"daemon.json", "daemon.lock", "pacer.log"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Stop created %s", name)
		}
	}
	if _, err := c.Acquire(ctx, acquireOne()); err != nil {
		t.Fatal(err)
	}
	_, err := c.Stop(ctx, false)
	wantCode(t, err, protocol.CodeActiveLeases)
	if !locked(dir) {
		t.Fatal("daemon gone after refusal")
	}
	if r, err := c.Stop(ctx, true); err != nil || !r.Stopped {
		t.Fatalf("forced Stop = %+v, %v", r, err)
	}
	if locked(dir) {
		t.Error("Stop returned before the lock was released")
	}
	health(t, c)
	if r, err := c.Stop(ctx, false); err != nil || !r.Stopped {
		t.Fatalf("Stop = %+v, %v", r, err)
	}
}

func TestStaleStateDeadPort(t *testing.T) {
	t.Parallel()
	dir := testDir(t, "")
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	writeStateFile(t, dir, state{PID: os.Getpid(), Port: port, Token: "old", APIVersion: protocol.APIVersion})
	c := NewClient(dir, "test")
	if r, err := c.Stop(ctxT(t), false); err != nil || r.Stopped {
		t.Errorf("Stop = %+v, %v", r, err)
	}
	if h := health(t, c); h.PID == os.Getpid() {
		t.Error("no new daemon")
	}
}

func fakeState(t *testing.T, dir string, srv *httptest.Server, token string) {
	t.Helper()
	_, p, _ := net.SplitHostPort(srv.Listener.Addr().String())
	port, _ := strconv.Atoi(p)
	writeStateFile(t, dir, state{PID: 1, Port: port, Token: token, APIVersion: protocol.APIVersion})
}

func TestStaleStatePortOfAnotherServer(t *testing.T) {
	t.Parallel()
	dir := testDir(t, "")
	// It even poses as pacer. The client must not contact it, neither before the
	// new daemon starts nor while that one holds the lock but is still warming up.
	var requests atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		json.NewEncoder(w).Encode(protocol.Health{Service: protocol.ServiceName, APIVersion: protocol.APIVersion, PID: 1})
	}))
	defer other.Close()
	fakeState(t, dir, other, "old")
	if h := health(t, NewClient(dir, "test")); h.PID <= 1 {
		t.Errorf("health = %+v", h)
	}
	if n := requests.Load(); n != 0 {
		t.Errorf("sent the token to another program %d times", n)
	}
}

// fakeDaemon answers health like pacer and leaves other requests to handle.
func fakeDaemon(t *testing.T, dir string, handle http.HandlerFunc) *httptest.Server {
	unlock, err := acquireLock(dir)
	if unlock == nil {
		t.Fatal("lock is taken", err)
	}
	t.Cleanup(unlock)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/health" {
			json.NewEncoder(w).Encode(protocol.Health{Service: "pacer", APIVersion: protocol.APIVersion})
			return
		}
		handle(w, r)
	}))
	t.Cleanup(srv.Close)
	fakeState(t, dir, srv, "first")
	return srv
}

func TestUnauthorizedRereadsStateOnce(t *testing.T) {
	t.Parallel()
	for _, restarted := range []bool{true, false} {
		dir := t.TempDir()
		var tokens []string
		var srv *httptest.Server
		srv = fakeDaemon(t, dir, func(w http.ResponseWriter, r *http.Request) {
			tokens = append(tokens, r.Header.Get("Authorization"))
			if restarted && r.Header.Get("Authorization") == "Bearer second" {
				io.WriteString(w, `{"leases":[]}`)
				return
			}
			fakeState(t, dir, srv, "second")
			w.WriteHeader(401)
			io.WriteString(w, `{"error":{"code":"unauthorized","message":"bad token"}}`)
		})
		_, err := NewClient(dir, "test").List(ctxT(t))
		if restarted && err != nil {
			t.Errorf("after restart: %v", err)
		}
		if !restarted {
			wantCode(t, err, protocol.CodeUnauthorized)
		}
		if len(tokens) != 2 {
			t.Errorf("requests = %v, want 2", tokens)
		}
	}
}

func TestAcquireRetryKeepsIdempotencyKey(t *testing.T) {
	t.Parallel()
	for _, given := range []string{"", "mine"} {
		dir := t.TempDir()
		var keys []string
		fakeDaemon(t, dir, func(w http.ResponseWriter, r *http.Request) {
			var q protocol.AcquireRequest
			json.NewDecoder(r.Body).Decode(&q)
			keys = append(keys, q.IdempotencyKey)
			if len(keys) == 1 {
				panic(http.ErrAbortHandler) // the response is lost
			}
			io.WriteString(w, `{"granted_count":1}`)
		})
		q := acquireOne()
		q.IdempotencyKey = given
		if a, err := NewClient(dir, "test").Acquire(ctxT(t), q); err != nil || a.GrantedCount != 1 {
			t.Fatalf("Acquire = %+v, %v", a, err)
		}
		if len(keys) != 2 || keys[0] == "" || keys[0] != keys[1] || given != "" && keys[0] != given {
			t.Errorf("keys = %q, given %q", keys, given)
		}
	}
}

func TestContextCancel(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	release := make(chan struct{})
	fakeDaemon(t, dir, func(http.ResponseWriter, *http.Request) { <-release })
	defer close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := NewClient(dir, "test").List(ctx)
	wantUnavailable(t, err)
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 2*time.Second {
		t.Errorf("err = %v after %v", err, time.Since(start))
	}
}

func TestInvalidConfigDoesNotSpawn(t *testing.T) {
	t.Parallel()
	dir := testDir(t, `{"reserve": {"cpu_pct": 200}}`)
	_, err := NewClient(dir, "test").Health(ctxT(t))
	var ce *ConfigError
	if !errors.As(err, &ce) || !strings.Contains(err.Error(), "reserve.cpu_pct") {
		t.Fatalf("err = %v, want *ConfigError", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "daemon.lock")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a daemon was spawned: %v", err)
	}
}

// Not parallel: PACER_TEST_API sets the version of the daemons spawned here.
func TestVersionMismatch(t *testing.T) {
	dir := testDir(t, "")
	ctx := ctxT(t)
	cur := NewClient(dir, "test")
	newer := NewClient(dir, "test")
	newer.api++
	older := NewClient(dir, "test")
	older.api--

	a, err := cur.Acquire(ctx, acquireOne())
	if err != nil {
		t.Fatal(err)
	}
	old := health(t, cur).PID
	t.Setenv("PACER_TEST_API", strconv.Itoa(newer.api))

	_, err = older.Health(ctx)
	wantUnavailable(t, err, "older", "API")
	_, err = newer.Acquire(ctx, acquireOne())
	wantUnavailable(t, err, "lease", "API")
	if p := health(t, cur).PID; p != old {
		t.Fatal("daemon with leases was replaced")
	}

	if _, err := cur.Release(ctx, *a.LeaseID); err != nil {
		t.Fatal(err)
	}
	h := health(t, newer)
	if h.PID == old || h.APIVersion != newer.api {
		t.Errorf("health = %+v, want a new daemon with API %d", h, newer.api)
	}
	_, err = cur.Health(ctx)
	wantUnavailable(t, err, "older")
	// Stop works across versions.
	if r, err := cur.Stop(ctx, false); err != nil || !r.Stopped {
		t.Errorf("Stop = %+v, %v", r, err)
	}
}

// An agent reading pacer's output must see EOF when the CLI exits, although the
// daemon it started lives on.
func TestSpawnedDaemonHoldsNoPipes(t *testing.T) {
	t.Parallel()
	dir := testDir(t, "")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "client", dir)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var extra *os.File
	if runtime.GOOS != "windows" {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		cmd.ExtraFiles, extra = []*os.File{w}, r // fd 3, like a make jobserver
		defer w.Close()
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if extra != nil {
		cmd.ExtraFiles[0].Close()
	}
	done := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(bufio.NewReader(out))
		if extra != nil {
			io.ReadAll(extra)
		}
		done <- string(b)
	}()
	select {
	case s := <-done:
		if _, err := strconv.Atoi(strings.TrimSpace(s)); err != nil {
			t.Errorf("client printed %q", s)
		}
	case <-time.After(8 * time.Second):
		t.Error("pipe still open: the daemon inherited it")
		cmd.Process.Kill()
	}
	if err := cmd.Wait(); err != nil {
		t.Error(err)
	}
	if !locked(dir) {
		t.Error("daemon did not outlive the client")
	}
}

// Clients testing the lock at the same moment must not take each other for a
// daemon: that would make a stale daemon.json look alive.
func TestLockTestsDoNotLookLikeADaemon(t *testing.T) {
	dir := t.TempDir()
	release, err := acquireLock(dir)
	if release == nil {
		t.Fatal(err)
	}
	if !locked(dir) {
		t.Error("a daemon's lock was not noticed")
	}
	release()
	var wg sync.WaitGroup
	var wrong atomic.Int32
	for range 16 {
		wg.Go(func() {
			for range 300 {
				if locked(dir) {
					wrong.Add(1)
				}
			}
		})
	}
	wg.Wait()
	if n := wrong.Load(); n != 0 {
		t.Errorf("%d of 4800 tests saw a daemon that does not exist", n)
	}
}

// A sandboxed agent may read the state directory but not write to it.
func TestLockTestNeedsOnlyReadAccess(t *testing.T) {
	dir := t.TempDir()
	release, err := acquireLock(dir)
	if release == nil {
		t.Fatal(err)
	}
	defer release()
	path := filepath.Join(dir, lockName)
	if err := os.Chmod(path, 0o400); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(path, 0o600) // or Windows cannot delete it
	if !locked(dir) {
		t.Error("the daemon went unnoticed because its lock file is read-only")
	}
}
