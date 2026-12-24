package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/erictheng93/pacer/internal/broker"
	"github.com/erictheng93/pacer/internal/config"
	"github.com/erictheng93/pacer/internal/protocol"
)

type running struct {
	dir  string
	st   state
	done chan error
	stop context.CancelFunc
}

// serve runs a daemon inside the test process and waits until it answers.
func serve(t *testing.T, config string) *running {
	t.Helper()
	dir := testDir(t, config)
	ctx, cancel := context.WithCancel(context.Background())
	r := &running{dir: dir, done: make(chan error, 1), stop: cancel}
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		r.done <- Serve(ctx, Options{Dir: dir, Version: "test", Provider: fakeMachine()})
	}()
	t.Cleanup(func() { cancel(); <-finished })
	deadline := time.Now().Add(5 * time.Second)
	for {
		st, err := readState(dir)
		if err == nil {
			r.st = st
			return r
		}
		if time.Now().After(deadline) {
			t.Fatalf("no daemon.json: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (r *running) exited(t *testing.T, within time.Duration) {
	t.Helper()
	select {
	case err := <-r.done:
		if err != nil {
			t.Fatalf("Serve: %v", err)
		}
	case <-time.After(within):
		t.Fatal("daemon is still running")
	}
	if _, err := os.Stat(filepath.Join(r.dir, "daemon.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("daemon.json left behind: %v", err)
	}
	if locked(r.dir) {
		t.Error("lock still held")
	}
}

func (r *running) do(t *testing.T, method, path, body string, edit ...func(*http.Request)) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, r.st.url(path), strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+r.st.Token)
	for _, e := range edit {
		e(req)
	}
	res, err := httpClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if ct := res.Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("%s %s: Content-Type %q, body %s", method, path, ct, b)
	}
	return res.StatusCode, b
}

func decode[T any](t *testing.T, b []byte) T {
	t.Helper()
	var v T
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&v); err != nil {
		t.Fatalf("decode %s: %v", b, err)
	}
	return v
}

func TestRoutes(t *testing.T) {
	t.Parallel()
	r := serve(t, "")

	if len(r.st.Token) != 64 || r.st.PID != os.Getpid() || r.st.Port == 0 || r.st.Version != "test" || r.st.APIVersion != protocol.APIVersion {
		t.Errorf("daemon.json = %+v", r.st)
	}

	ok := func(method, path, body string) []byte {
		t.Helper()
		status, b := r.do(t, method, path, body)
		if status != 200 {
			t.Fatalf("%s %s = %d %s", method, path, status, b)
		}
		return b
	}
	h := decode[protocol.Health](t, ok("GET", "/v1/health", ""))
	if h.Service != "pacer" || h.APIVersion != protocol.APIVersion || h.PID != os.Getpid() || h.Version != "test" {
		t.Errorf("health = %+v", h)
	}
	s := decode[protocol.Status](t, ok("GET", "/v1/status", ""))
	if s.Version != "test" || s.LogicalCores != 10 {
		t.Errorf("status = %+v", s)
	}
	bud := decode[protocol.Budget](t, ok("GET", "/v1/budget?task_type=cpu_heavy", ""))
	if bud.MaxSafeConcurrency != 8 {
		t.Errorf("budget = %+v", bud)
	}
	if got := string(ok("GET", "/v1/leases", "")); strings.TrimSpace(got) != `{"leases":[]}` {
		t.Errorf("empty list = %s", got)
	}
	a := decode[protocol.AcquireResponse](t, ok("POST", "/v1/leases",
		`{"task_type":"cpu_heavy","requested_count":2,"owner":"me","idempotency_key":"k"}`))
	if a.LeaseID == nil || a.GrantedCount != 2 {
		t.Fatalf("acquire = %+v", a)
	}
	id := *a.LeaseID
	if l := decode[protocol.LeaseList](t, ok("GET", "/v1/leases", "")); len(l.Leases) != 1 || l.Leases[0].LeaseID != id {
		t.Errorf("list = %+v", l)
	}
	for body, ttl := range map[string]int{"": 60, `{}`: 60, `{"ttl_seconds":120}`: 120} {
		if got := decode[protocol.RenewResponse](t, ok("POST", "/v1/leases/"+id+"/renew", body)); got.LeaseID != id || (body != "" && body != `{}` && got.TTLSeconds != ttl) {
			t.Errorf("renew %q = %+v", body, got)
		}
	}

	big := `{"owner":"` + strings.Repeat("x", 65<<10) + `"}`
	valid := `{"task_type":"cpu_heavy","requested_count":1,"owner":"me"}`
	for _, c := range []struct {
		name, method, path, body string
		status                   int
		code                     string
	}{
		{"bad json", "POST", "/v1/leases", `{`, 400, protocol.CodeInvalidArgument},
		{"empty body", "POST", "/v1/leases", ``, 400, protocol.CodeInvalidArgument},
		{"unknown field", "POST", "/v1/leases", `{"task_type":"cpu_heavy","requested_count":1,"owner":"me","x":1}`, 400, protocol.CodeInvalidArgument},
		{"trailing data", "POST", "/v1/leases", valid + `{}`, 400, protocol.CodeInvalidArgument},
		{"body too large", "POST", "/v1/leases", big, 400, protocol.CodeInvalidArgument},
		{"padding too large", "POST", "/v1/leases", valid + strings.Repeat(" ", 65<<10), 400, protocol.CodeInvalidArgument},
		{"bad count", "POST", "/v1/leases", `{"task_type":"cpu_heavy","requested_count":0,"owner":"me"}`, 400, protocol.CodeInvalidArgument},
		{"no task type", "GET", "/v1/budget", "", 400, protocol.CodeInvalidArgument},
		{"never fits", "POST", "/v1/leases", `{"task_type":"mem_heavy","requested_count":5,"owner":"me","allow_partial":false}`, 422, protocol.CodeProfileExceedsCapacity},
		{"key conflict", "POST", "/v1/leases", `{"task_type":"cpu_heavy","requested_count":1,"owner":"me","idempotency_key":"k"}`, 409, protocol.CodeIdempotencyKeyConflict},
		{"renew unknown", "POST", "/v1/leases/nope/renew", "", 404, protocol.CodeLeaseNotFound},
		{"renew bad ttl", "POST", "/v1/leases/" + id + "/renew", `{"ttl_seconds":1}`, 400, protocol.CodeInvalidArgument},
		{"renew unknown field", "POST", "/v1/leases/" + id + "/renew", `{"ttl":20}`, 400, protocol.CodeInvalidArgument},
		{"shutdown unknown field", "POST", "/v1/shutdown", `{"forced":true}`, 400, protocol.CodeInvalidArgument},
		{"shutdown with leases", "POST", "/v1/shutdown", `{"force":false}`, 409, protocol.CodeActiveLeases},
		{"shutdown empty body with leases", "POST", "/v1/shutdown", ``, 409, protocol.CodeActiveLeases},
		{"unknown path", "GET", "/v1/nope", "", 404, protocol.CodeInvalidArgument},
		{"trailing slash", "GET", "/v1/leases/", "", 404, protocol.CodeInvalidArgument},
		{"unclean path", "GET", "//v1/health", "", 404, protocol.CodeInvalidArgument},
		{"dot path", "DELETE", "/v1/leases/..", "", 404, protocol.CodeInvalidArgument},
		{"wrong method", "PUT", "/v1/leases", "", 405, protocol.CodeInvalidArgument},
		{"wrong method on health", "POST", "/v1/health", "", 405, protocol.CodeInvalidArgument},
		{"wrong method on lease", "GET", "/v1/leases/" + id, "", 405, protocol.CodeInvalidArgument},
	} {
		status, b := r.do(t, c.method, c.path, c.body)
		e := decode[protocol.ErrorBody](t, b).Error
		if status != c.status || e == nil || e.Code != c.code || e.Message == "" {
			t.Errorf("%s: got %d %s, want %d %s", c.name, status, b, c.status, c.code)
		}
	}

	auth := func(v string) func(*http.Request) {
		return func(q *http.Request) { q.Header.Set("Authorization", v) }
	}
	for _, c := range []struct {
		name   string
		edit   func(*http.Request)
		status int
		code   string
	}{
		{"no token", func(q *http.Request) { q.Header.Del("Authorization") }, 401, protocol.CodeUnauthorized},
		{"wrong token", auth("Bearer " + strings.Repeat("0", 64)), 401, protocol.CodeUnauthorized},
		{"no scheme", auth(r.st.Token), 401, protocol.CodeUnauthorized},
		{"origin", func(q *http.Request) { q.Header.Set("Origin", "http://127.0.0.1") }, 403, protocol.CodeForbidden},
		{"empty origin", func(q *http.Request) { q.Header["Origin"] = []string{""} }, 403, protocol.CodeForbidden},
		{"localhost host", func(q *http.Request) { q.Host = "localhost:" + strings.Split(q.URL.Host, ":")[1] }, 403, protocol.CodeForbidden},
		{"other host", func(q *http.Request) { q.Host = "evil.example" }, 403, protocol.CodeForbidden},
	} {
		for _, path := range []string{"/v1/health", "/v1/shutdown", "/nope"} {
			method := "GET"
			if path == "/v1/shutdown" {
				method = "POST"
			}
			status, b := r.do(t, method, path, `{"force":true}`, c.edit)
			e := decode[protocol.ErrorBody](t, b).Error
			if status != c.status || e == nil || e.Code != c.code {
				t.Errorf("%s %s: got %d %s, want %d %s", c.name, path, status, b, c.status, c.code)
			}
		}
	}

	if got := decode[protocol.ReleaseResponse](t, ok("DELETE", "/v1/leases/"+id, "")); !got.Released {
		t.Errorf("release = %+v", got)
	}
	if got := decode[protocol.ReleaseResponse](t, ok("DELETE", "/v1/leases/"+id, "")); got.Released {
		t.Errorf("second release = %+v", got)
	}
	if got := decode[protocol.ShutdownResponse](t, ok("POST", "/v1/shutdown", `{"force":false}`)); !got.Stopped {
		t.Errorf("shutdown = %+v", got)
	}
	r.exited(t, 3*time.Second)
}

func TestForcedShutdown(t *testing.T) {
	t.Parallel()
	r := serve(t, "")
	r.do(t, "POST", "/v1/leases", `{"task_type":"cpu_heavy","requested_count":1,"owner":"me"}`)
	if status, b := r.do(t, "POST", "/v1/shutdown", `{"force":true}`); status != 200 {
		t.Fatalf("shutdown = %d %s", status, b)
	}
	r.exited(t, 3*time.Second)
}

func TestSecondDaemonLeavesTheFirstAlone(t *testing.T) {
	t.Parallel()
	r := serve(t, "")
	log := filepath.Join(r.dir, "pacer.log")
	writeFile(t, log, "from the first daemon")
	before, _ := os.ReadFile(filepath.Join(r.dir, "daemon.json"))

	done := make(chan error, 1)
	go func() {
		done <- Serve(context.Background(), Options{Dir: r.dir, Version: "other", Provider: fakeMachine()})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("second Serve: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("second Serve did not return")
	}
	if after, _ := os.ReadFile(filepath.Join(r.dir, "daemon.json")); !bytes.Equal(before, after) {
		t.Errorf("daemon.json changed: %s", after)
	}
	if b, _ := os.ReadFile(log); string(b) != "from the first daemon" {
		t.Errorf("loser touched pacer.log: %q", b)
	}
}

func TestContextStopsDaemonAndStartTruncatesLog(t *testing.T) {
	t.Parallel()
	dir := testDir(t, "")
	log := filepath.Join(dir, "pacer.log")
	writeFile(t, log, "old run\n")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, Options{Dir: dir, Version: "test", Provider: fakeMachine()}) }()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := readState(dir); err == nil {
			break
		} else if time.Now().After(deadline) {
			t.Fatal(err)
		}
	}
	if b, _ := os.ReadFile(log); bytes.Contains(b, []byte("old run")) {
		t.Errorf("pacer.log not truncated: %q", b)
	}
	if runtime.GOOS != "windows" {
		for name, want := range map[string]fs.FileMode{".": 0o700, "daemon.json": 0o600, "daemon.lock": 0o600, "pacer.log": 0o600} {
			fi, err := os.Stat(filepath.Join(dir, name))
			if err != nil || fi.Mode().Perm() != want {
				t.Errorf("%s: %v %v, want %v", name, fi.Mode(), err, want)
			}
		}
	}
	cancel()
	(&running{dir: dir, done: done}).exited(t, 3*time.Second)
}

func TestIdleShutdown(t *testing.T) {
	t.Parallel()
	r := serve(t, `{"idle_shutdown_seconds": 1}`)
	_, b := r.do(t, "POST", "/v1/leases", `{"task_type":"cpu_heavy","requested_count":1,"owner":"me"}`)
	id := *decode[protocol.AcquireResponse](t, b).LeaseID
	select {
	case err := <-r.done:
		t.Fatalf("exited while a lease was active: %v", err)
	case <-time.After(2500 * time.Millisecond):
	}
	r.do(t, "DELETE", "/v1/leases/"+id, "")
	start := time.Now()
	r.exited(t, 4*time.Second)
	if d := time.Since(start); d < 900*time.Millisecond {
		t.Errorf("exited %v after the last request, want at least 1s", d)
	}
}

func TestServeConfigError(t *testing.T) {
	t.Parallel()
	dir := testDir(t, `{"nope": 1}`)
	err := Serve(context.Background(), Options{Dir: dir, Version: "test", Provider: fakeMachine()})
	var ce *ConfigError
	if !errors.As(err, &ce) {
		t.Fatalf("Serve = %v, want *ConfigError", err)
	}
	if locked(dir) {
		t.Error("lock still held")
	}
}

// Once a non-forced shutdown is accepted no lease may be granted, however the
// two requests interleave. Nothing is released, so "accepted" means "none".
func TestShutdownAndAcquireDoNotRace(t *testing.T) {
	t.Parallel()
	b := broker.New(config.Default(), fakeMachine(), time.Now)
	if err := b.WarmUp(context.Background()); err != nil {
		t.Fatal(err)
	}
	accepted, refused := 0, 0
	for i := range 300 {
		s := &server{broker: b, host: "h", token: "t", stop: func() {}}
		call := func(method, path, body string) *httptest.ResponseRecorder {
			q := httptest.NewRequest(method, path, strings.NewReader(body))
			q.Host = "h"
			q.Header.Set("Authorization", "Bearer t")
			w := httptest.NewRecorder()
			s.ServeHTTP(w, q)
			return w
		}
		var wg sync.WaitGroup
		var acquired, shut *httptest.ResponseRecorder
		start := make(chan struct{})
		acquire := func() {
			<-start
			acquired = call("POST", "/v1/leases", `{"task_type":"cpu_heavy","requested_count":1,"owner":"me"}`)
		}
		shutdown := func() { <-start; shut = call("POST", "/v1/shutdown", `{}`) }
		if i%2 == 0 {
			wg.Go(acquire)
			wg.Go(shutdown)
		} else {
			wg.Go(shutdown)
			wg.Go(acquire)
		}
		close(start)
		wg.Wait()
		granted := len(b.List().Leases)
		switch shut.Code {
		case 200:
			accepted++
			if granted != 0 || acquired.Code != 503 {
				t.Fatalf("shutdown accepted with %d leases, acquire = %d", granted, acquired.Code)
			}
		case 409:
			refused++
		default:
			t.Fatalf("shutdown = %d %s", shut.Code, shut.Body)
		}
		for _, l := range b.List().Leases {
			b.Release(l.LeaseID)
		}
		// After acceptance, a late acquire is refused.
		if shut.Code == 200 {
			if w := call("POST", "/v1/leases", `{"task_type":"cpu_heavy","requested_count":1,"owner":"me"}`); w.Code != 503 || len(b.List().Leases) != 0 {
				t.Fatalf("acquire after shutdown = %d %s", w.Code, w.Body)
			}
		}
	}
	t.Logf("accepted %d, refused %d", accepted, refused)
}
