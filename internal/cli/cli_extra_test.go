package cli

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/erictheng93/pacer/internal/daemon"
	"github.com/erictheng93/pacer/internal/protocol"
)

// scripted records what the CLI sends and answers from its fields.
type scripted struct {
	client
	acquired []protocol.AcquireRequest
	renewed  []*int
	released []string
	forced   []bool

	onAcquire  func(n int) protocol.AcquireResponse // n counts from 1
	budget     protocol.Budget
	status     protocol.Status
	statusErr  error
	releaseErr error
	health     protocol.Health
}

func (s *scripted) Budget(context.Context, string) (protocol.Budget, error) { return s.budget, nil }
func (s *scripted) RecordRun(protocol.RunEvent) error                       { return nil }
func (s *scripted) Status(context.Context) (protocol.Status, error)         { return s.status, s.statusErr }
func (s *scripted) Health(context.Context) (protocol.Health, error)         { return s.health, nil }
func (s *scripted) List(context.Context) (protocol.LeaseList, error) {
	return protocol.LeaseList{}, nil
}
func (s *scripted) Acquire(_ context.Context, r protocol.AcquireRequest) (protocol.AcquireResponse, error) {
	s.acquired = append(s.acquired, r)
	return s.onAcquire(len(s.acquired)), nil
}
func (s *scripted) Renew(_ context.Context, _ string, ttl *int) (protocol.RenewResponse, error) {
	s.renewed = append(s.renewed, ttl)
	return protocol.RenewResponse{}, nil
}
func (s *scripted) Release(_ context.Context, id string) (protocol.ReleaseResponse, error) {
	s.released = append(s.released, id)
	return protocol.ReleaseResponse{LeaseID: id}, s.releaseErr
}
func (s *scripted) Stop(_ context.Context, force bool) (protocol.ShutdownResponse, error) {
	s.forced = append(s.forced, force)
	return protocol.ShutdownResponse{Stopped: true}, nil
}

func granted(int) protocol.AcquireResponse {
	return protocol.AcquireResponse{LeaseID: new("id"), GrantedCount: 1, TTLSeconds: 60}
}

// An omitted flag must stay omitted, so that the daemon's defaults apply.
func TestFlagsReachTheDaemon(t *testing.T) {
	s := &scripted{onAcquire: granted}
	h := newHarness(t, s)
	h.run("lease", "acquire", "--task", "a", "--count", "2", "--owner", "o")
	h.run("lease", "acquire", "--task", "a", "--count", "2", "--owner", "o", "--ttl", "0", "--strict", "--idempotency-key", "k")
	if want := []protocol.AcquireRequest{
		{TaskType: "a", RequestedCount: 2, Owner: "o"},
		{TaskType: "a", RequestedCount: 2, Owner: "o", TTLSeconds: new(0), AllowPartial: new(false), IdempotencyKey: "k"},
	}; !reflect.DeepEqual(s.acquired, want) {
		t.Errorf("acquire: got %+v", s.acquired)
	}
	h.run("lease", "renew", "--id", "x")
	h.run("lease", "renew", "--id", "x", "--ttl", "20")
	if want := []*int{nil, new(20)}; !reflect.DeepEqual(s.renewed, want) {
		t.Errorf("renew: got %v", s.renewed)
	}
	h.run("stop")
	h.run("stop", "--force")
	if want := []bool{false, true}; !reflect.DeepEqual(s.forced, want) {
		t.Errorf("stop: got %v", s.forced)
	}
}

func TestTextOutput(t *testing.T) {
	s := &scripted{}
	h := newHarness(t, s)
	want := func(code int, text string, args ...string) {
		t.Helper()
		if got := h.run(args...); got != code || !strings.Contains(h.out.String(), text) {
			t.Errorf("%q: exit %d, stdout %q, want %d and %q", args, got, h.out, code, text)
		}
	}
	s.budget = protocol.Budget{Throttle: true, RetryAfterMS: 5000}
	want(3, "retry after 5000 ms", "budget", "--task", "x")
	s.budget = protocol.Budget{Throttle: true, LimitingFactor: protocol.FactorCapacity}
	want(3, "limited by capacity", "budget", "--task", "x")
	if strings.Contains(h.out.String(), "retry") {
		t.Errorf("suggests a useless retry: %q", h.out)
	}
	want(0, "brake off", "status")
	s.status.CPUBrakeActive = true
	want(0, "brake ON", "status")
	want(0, "no active leases", "lease", "list")
	want(0, "daemon stopped", "stop")
	want(0, "daemon stopped", "stop", "--json=false")
	want(0, "nothing released", "lease", "release", "--id", "x")
}

func TestDoctorFailsWithoutStatus(t *testing.T) {
	h := newHarness(t, &scripted{statusErr: &daemon.UnavailableError{Message: "gone"}})
	code := h.run("doctor", "--json")
	if m := oneObject(t, h.out.String()); code != 1 || m["ok"] != false || checkStatus(t, m, "status") != "fail" {
		t.Errorf("exit %d: %v", code, m)
	}
}

func TestDaemonRejectsInvalidConfig(t *testing.T) {
	h := newHarness(t, nil)
	writeConfig(t, `{"nope":1}`)
	if code := h.run("daemon"); code != 2 || !strings.Contains(h.err.String(), "nope") {
		t.Errorf("exit %d: %s", code, h.err)
	}
}

func TestRunRenewsEveryThirdOfTheTTL(t *testing.T) {
	if got := (&app{}).period(60); got != 20*time.Second {
		t.Errorf("period %v", got)
	}
}

func TestRunRetriesWhenTold(t *testing.T) {
	const retry = 60
	var start time.Time
	var waited time.Duration // until the last request, so without starting the command
	s := &scripted{onAcquire: func(n int) protocol.AcquireResponse {
		waited = time.Since(start)
		if n < 4 {
			return protocol.AcquireResponse{Throttle: true, RetryAfterMS: retry, Reason: "busy"}
		}
		return granted(n)
	}}
	h := runHarness(t, s)
	start = time.Now()
	code := h.run(runArgs("--task x --owner me --wait 10s", "exit", "0")...)
	if code != 0 || len(s.acquired) != 4 || waited < 3*retry*time.Millisecond || waited > 3*time.Second {
		t.Errorf("exit %d after %v and %d requests", code, waited, len(s.acquired))
	}
	want := protocol.AcquireRequest{TaskType: "x", RequestedCount: 1, Owner: "me", AllowPartial: new(false)}
	if !reflect.DeepEqual(s.acquired[0], want) {
		t.Errorf("request %+v", s.acquired[0])
	}
	if n := strings.Count(h.err.String(), "waiting"); n != 1 {
		t.Errorf("announced the wait %d times: %q", n, h.err)
	}
}

func TestRunWaitZeroTriesOnce(t *testing.T) {
	s := &scripted{onAcquire: func(int) protocol.AcquireResponse {
		return protocol.AcquireResponse{Throttle: true, RetryAfterMS: 5000}
	}}
	h := runHarness(t, s)
	if code := h.run(runArgs("--task x --wait 0s", "exit", "0")...); code != 124 || len(s.acquired) != 1 {
		t.Errorf("exit %d after %d requests", code, len(s.acquired))
	}
}

// Ctrl+C may arrive while the daemon is granting: the slots must go back.
func TestRunSignalDuringAcquireReleases(t *testing.T) {
	var h *harness
	s := &scripted{}
	s.onAcquire = func(n int) protocol.AcquireResponse {
		h.signalChan(t) <- os.Interrupt
		return granted(n)
	}
	h = runHarness(t, s)
	marker := filepath.Join(t.TempDir(), "ran")
	if code := h.run(runArgs("--task x", "touch", marker)...); code != 130 || exists(marker)() {
		t.Errorf("exit %d, command ran: %v", code, exists(marker)())
	}
	if !reflect.DeepEqual(s.released, []string{"id"}) {
		t.Errorf("released %v", s.released)
	}
}

func TestRunSignalDuringRefusalHasNothingToRelease(t *testing.T) {
	var h *harness
	s := &scripted{}
	s.onAcquire = func(int) protocol.AcquireResponse {
		h.signalChan(t) <- os.Interrupt
		return protocol.AcquireResponse{Throttle: true, RetryAfterMS: 5000}
	}
	h = runHarness(t, s)
	if code := h.run(runArgs("--task x", "exit", "0")...); code != 130 || len(s.released) != 0 {
		t.Errorf("exit %d, released %v", code, s.released)
	}
}

func TestRunReleaseFailureKeepsExitCode(t *testing.T) {
	h := runHarness(t, &scripted{onAcquire: granted, releaseErr: &daemon.UnavailableError{Message: "gone"}})
	if code := h.run(runArgs("--task x", "exit", "9")...); code != 9 || !strings.Contains(h.err.String(), "gone") {
		t.Errorf("exit %d: %q", code, h.err)
	}
}

// Without this a daemon that gives no hint would be asked in a tight loop.
func TestRunWithoutRetryHintWaitsASecond(t *testing.T) {
	s := &scripted{onAcquire: func(int) protocol.AcquireResponse { return protocol.AcquireResponse{Throttle: true} }}
	h := runHarness(t, s)
	if code := h.run(runArgs("--task x --wait 1500ms", "exit", "0")...); code != 124 || len(s.acquired) != 3 {
		t.Errorf("exit %d after %d requests, want 3: at 0s, 1s and the deadline", code, len(s.acquired))
	}
}

// lost has no lease to renew, as after a daemon restart.
type lost struct{ *scripted }

func (lost) Renew(context.Context, string, *int) (protocol.RenewResponse, error) {
	return protocol.RenewResponse{}, &protocol.Error{Code: protocol.CodeLeaseNotFound, Message: "gone"}
}

// The command already runs with the slots it was told about, so booking fewer
// would hide its real load and booking more would waste the difference.
func TestRunReacquiresExactlyWhatItRunsWith(t *testing.T) {
	stop := filepath.Join(t.TempDir(), "stop")
	s := &scripted{onAcquire: func(n int) protocol.AcquireResponse {
		r := granted(n)
		// A slow child lets more heartbeats pass, and each one acquires again.
		if r.GrantedCount = 3; n >= 2 {
			r.LeaseID = new("second")
			os.WriteFile(stop, nil, 0o600)
		}
		return r
	}}
	h := runHarness(t, lost{s})
	h.app.heartbeat = 300 * time.Millisecond
	if code := h.run(runArgs("--task x --owner me --count 4 --allow-partial", "wait-file", stop)...); code != 7 {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	if len(s.acquired) < 2 {
		t.Fatal("the lease was not acquired again")
	}
	want := protocol.AcquireRequest{TaskType: "x", RequestedCount: 3, Owner: "me", AllowPartial: new(false)}
	if !reflect.DeepEqual(s.acquired[1], want) {
		t.Errorf("request %+v", s.acquired[1])
	}
	if !reflect.DeepEqual(s.released, []string{"second"}) {
		t.Errorf("released %v, want only the new lease", s.released)
	}
}

func TestJSONFlagValues(t *testing.T) {
	h := newHarness(t, nil)
	if code := h.run("budget", "--json=maybe"); code != 2 || errorCode(t, h.out.String()) != "invalid_argument" {
		t.Errorf("exit %d, stdout %q", code, h.out)
	}
	if code := h.run("budget", "--json=false"); code != 2 || h.out.String() != "" {
		t.Errorf("exit %d, stdout %q", code, h.out)
	}
	if h.run("--help"); h.out.String() != usage {
		t.Errorf("help is not plain text: %q", h.out)
	}
}

func TestStatusAndListText(t *testing.T) {
	b := newBroker(t)
	h := newHarness(t, brokerClient{b})
	id := take(t, b, "mem_heavy", 2)
	h.run("status")
	for _, want := range []string{"16 cores", "60000 MB free now", "65536 MB total", "1024 MB reserved", "1000000 MB free", "ms old", "1 active"} {
		if !strings.Contains(h.out.String(), want) {
			t.Errorf("status lacks %q:\n%s", want, h.out)
		}
	}
	h.run("lease", "list")
	lines := strings.Split(strings.TrimSpace(h.out.String()), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "LEASE ID") {
		t.Fatalf("list:\n%s", h.out)
	}
	if f := strings.Fields(lines[1]); len(f) != 6 || !reflect.DeepEqual(f[:4], []string{id, "mem_heavy", "2", "test"}) {
		t.Errorf("list row %q", f)
	}
	if h.run("lease", "release", "--id", id); h.out.String() != "lease "+id+" released\n" {
		t.Errorf("release: %q", h.out)
	}
}

func TestDoctorTextShowsOnlyWhatApplies(t *testing.T) {
	h := newHarness(t, brokerClient{newBroker(t)})
	if h.run("doctor"); !strings.HasPrefix(h.out.String(), "state dir: "+os.Getenv("PACER_HOME")+"\n") {
		t.Errorf("no state directory:\n%s", h.out)
	}
	if strings.Contains(h.out.String(), "effective_reserve_ram_mb") {
		t.Errorf("the reserve is not lowered here:\n%s", h.out)
	}
	writeConfig(t, `{"nope":1}`)
	if code := h.run("doctor"); code != 1 || strings.Contains(h.out.String(), "with defaults") || !strings.Contains(h.out.String(), "[fail] config") {
		t.Errorf("exit %d, an invalid file has no settings to show:\n%s", code, h.out)
	}
}

// The first grant's 1 s TTL means a renewal after a third of a second. The new
// lease has a longer one, so the old pace must not go on.
func TestRunRenewsAtThePaceOfTheCurrentLease(t *testing.T) {
	stop := filepath.Join(t.TempDir(), "stop")
	s := &scripted{onAcquire: func(n int) protocol.AcquireResponse {
		r := granted(n)
		if r.TTLSeconds = 1; n > 1 {
			r.TTLSeconds = 3600
			time.AfterFunc(1200*time.Millisecond, func() { os.WriteFile(stop, nil, 0o600) })
		}
		return r
	}}
	h := runHarness(t, lost{s})
	if code := h.run(runArgs("--task x", "wait-file", stop)...); code != 7 {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	if n := len(s.acquired); n != 2 { // each renewal of a lost lease acquires again
		t.Errorf("%d requests, want the first grant and one replacement", n)
	}
	if !strings.Contains(h.err.String(), "acquired a new one") {
		t.Errorf("the user was not told: %q", h.err)
	}
}

// lostForGood cannot get a new lease either.
type lostForGood struct {
	lost
	calls int
}

func (l *lostForGood) Acquire(ctx context.Context, r protocol.AcquireRequest) (protocol.AcquireResponse, error) {
	if l.calls++; l.calls > 1 {
		return protocol.AcquireResponse{}, &daemon.UnavailableError{Message: "daemon is down"}
	}
	return l.lost.Acquire(ctx, r)
}

func TestRunSurvivesFailedReacquire(t *testing.T) {
	h := runHarness(t, &lostForGood{lost: lost{&scripted{onAcquire: granted}}})
	h.app.heartbeat = 20 * time.Millisecond
	stop := filepath.Join(t.TempDir(), "stop")
	done := h.start(runArgs("--task x", "wait-file", stop))
	waitFor(t, "a warning", func() bool { return strings.Contains(h.err.String(), "daemon is down") })
	os.WriteFile(stop, nil, 0o600)
	if code := result(t, done); code != 7 {
		t.Errorf("exit %d, want the command's 7", code)
	}
}

func TestStatusShowsTheDaemon(t *testing.T) {
	h := newHarness(t, &scripted{status: protocol.Status{Version: "9.8.7", UptimeSeconds: 42}})
	if h.run("status"); !strings.Contains(h.out.String(), "9.8.7, up 42 s") {
		t.Errorf("%s", h.out)
	}
}

// The placeholder lets a command adapt to what was granted, so it must not
// insist on the full count unless told to.
func TestRunFillsInTheSlots(t *testing.T) {
	b := newBroker(t)
	h := runHarness(t, brokerClient{b})
	id := take(t, b, "mem_heavy", 2) // leaves 2 of 4
	if code := h.run(runArgs("--task mem_heavy --count 4", "echo", "-p", "__SLOTS__", "-j__SLOTS__/__SLOTS__")...); code != 0 {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	if got, want := h.out.String(), `args=["-p" "2" "-j2/2"]`; got != want {
		t.Errorf("stdout %q, want %q", got, want)
	}
	if code := h.run(runArgs("--task mem_heavy --count 4 --allow-partial=false --wait 0s", "echo", "__SLOTS__")...); code != 124 {
		t.Errorf("an explicit --allow-partial=false was ignored: exit %d", code)
	}
	b.Release(id)
}

// A nested run takes no lease, so it can only have what the outer one holds.
func TestRunNestedCount(t *testing.T) {
	for _, tc := range []struct {
		outer, count, want string
		warns              bool
	}{
		{"2", "8", "2", true},
		{"4", "3", "3", false},
		{"", "3", "3", false}, // unknown
	} {
		h := runHarness(t, nil)
		t.Setenv("PACER_LEASE_ID", "outer")
		t.Setenv("PACER_TASK_TYPE", "cpu_heavy")
		t.Setenv("PACER_GRANTED_COUNT", tc.outer)
		code := h.run(runArgs("--task cpu_heavy --count "+tc.count, "echo", "__SLOTS__")...)
		if want := `args=["` + tc.want + `"]`; code != 0 || h.out.String() != want {
			t.Errorf("%+v: exit %d, stdout %q, want %q", tc, code, h.out, want)
		}
		if warned := strings.Contains(h.err.String(), "outer pacer run"); warned != tc.warns {
			t.Errorf("%+v: stderr %q", tc, h.err)
		}
	}
}

// Asking a local daemon is cheap, and freed slots should not sit idle for 5 s.
func TestRunRetriesWithinASecond(t *testing.T) {
	s := &scripted{onAcquire: func(n int) protocol.AcquireResponse {
		if n == 1 {
			return protocol.AcquireResponse{Throttle: true, RetryAfterMS: 5000}
		}
		return granted(n)
	}}
	h := runHarness(t, s)
	start := time.Now()
	if code := h.run(runArgs("--task x --wait 10s", "exit", "0")...); code != 0 || time.Since(start) > 3*time.Second {
		t.Errorf("exit %d after %v", code, time.Since(start))
	}
}

// The daemon may run with older settings than the file doctor shows.
func TestDoctorWarnsAboutAnOutdatedDaemon(t *testing.T) {
	for _, tc := range []struct {
		health protocol.Health
		want   string // "" means no warning
	}{
		{protocol.Health{Version: "1.2.3"}, ""},
		{protocol.Health{Version: "1.2.3", RestartPending: true}, "pacer stop --force"},
		{protocol.Health{Version: "1.0.0"}, "1.2.3"},
	} {
		h := newHarness(t, &scripted{health: tc.health})
		code := h.run("doctor", "--json")
		status, message := "", ""
		for _, c := range oneObject(t, h.out.String())["checks"].([]any) {
			if c := c.(map[string]any); c["name"] == "daemon" {
				status, message = c["status"].(string), c["message"].(string)
			}
		}
		if want := map[bool]string{true: "ok", false: "warn"}[tc.want == ""]; code != 0 || status != want || !strings.Contains(message, tc.want) {
			t.Errorf("%+v: exit %d, %s: %s", tc.health, code, status, message)
		}
	}
}
