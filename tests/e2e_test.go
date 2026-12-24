// Package tests runs the real pacer executable against the acceptance criteria
// in PRD.md section 8.
package tests

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shirou/gopsutil/v4/process"

	"github.com/erictheng93/pacer/internal/daemon"
	"github.com/erictheng93/pacer/internal/protocol"
	"github.com/erictheng93/pacer/internal/provider"
)

var pacer string // path of the built executable

func TestMain(m *testing.M) {
	// The test binary doubles as the command that "pacer run" executes.
	if d := os.Getenv("E2E_CHILD_SLEEP"); d != "" {
		n, _ := time.ParseDuration(d)
		fmt.Println("lease", os.Getenv("PACER_LEASE_ID"), os.Getenv("PACER_GRANTED_COUNT"), os.Getenv("PACER_TASK_TYPE"))
		time.Sleep(n)
		os.Exit(7)
	}
	os.Exit(func() int {
		dir, err := os.MkdirTemp("", "pacer-e2e")
		if err != nil {
			panic(err)
		}
		defer os.RemoveAll(dir)
		pacer = filepath.Join(dir, "pacer")
		if runtime.GOOS == "windows" {
			pacer += ".exe"
		}
		if out, err := exec.Command("go", "build", "-o", pacer, "../cmd/pacer").CombinedOutput(); err != nil {
			panic(string(out))
		}
		return m.Run()
	}())
}

func command(home string, args ...string) *exec.Cmd {
	c := exec.Command(pacer, args...)
	c.Env = append(os.Environ(), "PACER_HOME="+home)
	return c
}

type result struct {
	code           int
	stdout, stderr string
}

// run waits for the pipes to close too, so it hangs if a daemon inherits them.
func run(t testing.TB, home string, args ...string) result {
	t.Helper()
	c := command(home, args...)
	var out, errOut bytes.Buffer
	c.Stdout, c.Stderr = &out, &errOut
	err := c.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Error(err)
	}
	return result{c.ProcessState.ExitCode(), out.String(), errOut.String()}
}

// decode requires stdout to be exactly one JSON object.
func decode[T any](t testing.TB, r result) T {
	t.Helper()
	var v T
	d := json.NewDecoder(strings.NewReader(r.stdout))
	if err := d.Decode(&v); err != nil {
		t.Errorf("stdout is not JSON: %v\n%+v", err, r)
	} else if _, err := d.Token(); err != io.EOF {
		t.Errorf("extra output after the JSON object: %q", r.stdout)
	}
	return v
}

type state struct {
	PID   int    `json:"pid"`
	Port  int    `json:"port"`
	Token string `json:"token"`
}

func readState(home string) (state, error) {
	var s state
	b, err := os.ReadFile(filepath.Join(home, "daemon.json"))
	if err == nil {
		err = json.Unmarshal(b, &s)
	}
	return s, err
}

// fakeDaemon serves a machine that fits exactly 4 cpu_heavy slots.
func fakeDaemon(t *testing.T, config string) string {
	t.Helper()
	home := t.TempDir()
	if config != "" {
		if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fake := provider.NewFake(provider.Snapshot{LogicalCores: 5, TotalRAMMB: 65536, AvailRAMMB: 60000, DiskFreeMB: 1e6})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- daemon.Serve(ctx, daemon.Options{Dir: home, Version: "dev", Provider: fake}) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	for range 100 {
		if _, err := readState(home); err == nil {
			return home
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("daemon did not start")
	return ""
}

// realHome is a state directory whose daemon is started by the CLI itself.
func realHome(t *testing.T) string {
	home := t.TempDir()
	t.Cleanup(func() { run(t, home, "stop", "--force") })
	return home
}

// mcpClient speaks raw JSON-RPC so that any stray stdout byte is an error.
type mcpClient struct {
	in  io.WriteCloser
	out *bufio.Scanner
	id  int
}

func newMCP(t *testing.T, home string) *mcpClient {
	t.Helper()
	c := command(home, "mcp")
	in, _ := c.StdinPipe()
	out, _ := c.StdoutPipe()
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		in.Close()
		killer := time.AfterFunc(10*time.Second, func() { t.Error("pacer mcp did not exit when stdin closed"); c.Process.Kill() })
		defer killer.Stop()
		c.Wait()
	})
	m := &mcpClient{in: in, out: bufio.NewScanner(out)}
	m.out.Buffer(nil, 1<<20)
	if err := m.call("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "e2e", "version": "1"}}, nil); err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(in, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	return m
}

func (m *mcpClient) call(method string, params, result any) error {
	m.id++
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.id, "method": method, "params": params})
	fmt.Fprintf(m.in, "%s\n", b)
	for m.out.Scan() {
		var msg struct {
			JSONRPC string           `json:"jsonrpc"`
			ID      *int             `json:"id"`
			Result  json.RawMessage  `json:"result"`
			Error   *json.RawMessage `json:"error"`
		}
		if err := json.Unmarshal(m.out.Bytes(), &msg); err != nil || msg.JSONRPC != "2.0" {
			return fmt.Errorf("not JSON-RPC on stdout: %q", m.out.Text())
		}
		if msg.ID == nil || *msg.ID != m.id {
			continue
		}
		if msg.Error != nil {
			return fmt.Errorf("%s", *msg.Error)
		}
		if result == nil {
			return nil
		}
		return json.Unmarshal(msg.Result, result)
	}
	return fmt.Errorf("stdout closed: %v", m.out.Err())
}

func (m *mcpClient) tool(name string, args map[string]any, out any) (isError bool, err error) {
	var r struct {
		IsError           bool            `json:"isError"`
		StructuredContent json.RawMessage `json:"structuredContent"`
	}
	if err := m.call("tools/call", map[string]any{"name": name, "arguments": args}, &r); err != nil {
		return false, err
	}
	if r.IsError {
		return true, nil
	}
	return false, json.Unmarshal(r.StructuredContent, out)
}

func TestA2_MixedClientsNeverOversell(t *testing.T) {
	t.Parallel()
	home := fakeDaemon(t, "")
	mcps := []*mcpClient{newMCP(t, home), newMCP(t, home)}
	var wg sync.WaitGroup
	granted := make(chan int, 7)
	start := make(chan struct{})
	for range 5 {
		wg.Go(func() {
			<-start
			r := run(t, home, "lease", "acquire", "--task", "cpu_heavy", "--count", "1", "--owner", "cli", "--json")
			a := decode[protocol.AcquireResponse](t, r)
			if (r.code == 0) != (a.GrantedCount == 1) || (r.code == 3) != (a.GrantedCount == 0) {
				t.Errorf("exit code disagrees with the result: %+v", r)
			}
			granted <- a.GrantedCount
		})
	}
	for _, m := range mcps {
		wg.Go(func() {
			<-start
			var a protocol.AcquireResponse
			if isErr, err := m.tool("acquire_lease", map[string]any{"task_type": "cpu_heavy", "requested_count": 1, "owner": "mcp"}, &a); err != nil || isErr {
				t.Errorf("isError=%v err=%v", isErr, err)
			}
			granted <- a.GrantedCount
		})
	}
	close(start)
	wg.Wait()
	close(granted)
	total := 0
	for n := range granted {
		total += n
	}
	if total != 4 {
		t.Fatalf("granted %d slots, want exactly 4", total)
	}
}

func TestA3_CrashedHolderLosesItsSlots(t *testing.T) {
	t.Parallel()
	home := fakeDaemon(t, "")
	r := run(t, home, "lease", "acquire", "--task", "cpu_heavy", "--count", "4", "--owner", "crashed", "--ttl", "10", "--json")
	if a := decode[protocol.AcquireResponse](t, r); a.GrantedCount != 4 {
		t.Fatalf("%+v", r)
	}
	begin := time.Now()
	for {
		r = run(t, home, "lease", "acquire", "--task", "cpu_heavy", "--count", "4", "--owner", "next", "--strict", "--json")
		if r.code == 0 {
			break
		}
		if time.Since(begin) > 12*time.Second {
			t.Fatalf("slots not returned within 2 s of expiry: %+v", r)
		}
		time.Sleep(200 * time.Millisecond)
	}
	if d := time.Since(begin); d < 9*time.Second {
		t.Fatalf("slots returned early, after %v", d)
	}
}

func TestA6_RunKeepsLeaseAlive(t *testing.T) {
	t.Parallel()
	home := fakeDaemon(t, `{"default_lease_ttl_seconds":10}`)
	self, _ := os.Executable()
	c := command(home, "run", "--task", "cpu_heavy", "--count", "3", "--", self)
	c.Env = append(c.Env, "E2E_CHILD_SLEEP=25s")
	var out bytes.Buffer
	c.Stdout = &out
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(22 * time.Second) // more than two TTLs
	l := decode[protocol.LeaseList](t, run(t, home, "lease", "list", "--json"))
	if len(l.Leases) != 1 || l.Leases[0].GrantedCount != 3 || l.Leases[0].AgeSeconds < 20 {
		t.Errorf("lease was not kept alive: %+v", l)
	}
	c.Wait()
	if code := c.ProcessState.ExitCode(); code != 7 {
		t.Errorf("exit code %d, want the child's 7", code)
	}
	if f := strings.Fields(out.String()); len(f) != 4 || len(f[1]) != 32 || f[2] != "3" || f[3] != "cpu_heavy" {
		t.Errorf("child environment or stdout: %q", out.String())
	}
	if l := decode[protocol.LeaseList](t, run(t, home, "lease", "list", "--json")); len(l.Leases) != 0 {
		t.Errorf("lease not released: %+v", l)
	}
}

func TestA7_ConcurrentColdStart(t *testing.T) {
	home := realHome(t)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			r := run(t, home, "status", "--json")
			if s := decode[protocol.Status](t, r); r.code != 0 || s.LogicalCores < 1 {
				t.Errorf("%+v", r)
			}
		})
	}
	wg.Wait()
	time.Sleep(time.Second) // losers of the lock race exit
	if n := daemons(t); n != 1 {
		t.Fatalf("%d daemons running, want 1", n)
	}
}

// daemons counts processes of our own build, so a user's pacer is not involved.
func daemons(t *testing.T) (n int) {
	t.Helper()
	ps, err := process.Processes()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range ps {
		if exe, err := p.Exe(); err == nil && filepath.Base(filepath.Dir(exe)) == filepath.Base(filepath.Dir(pacer)) {
			n++
		}
	}
	return n
}

func TestColdStartIsFastAndStopWorks(t *testing.T) {
	home := realHome(t)
	begin := time.Now()
	r := run(t, home, "budget", "--task", "cpu_heavy", "--json")
	if d := time.Since(begin); d > 3*time.Second {
		t.Errorf("cold start took %v, want under 3 s", d)
	}
	if b := decode[protocol.Budget](t, r); b.TaskType != "cpu_heavy" || (r.code == 3) != b.Throttle || (r.code == 0) == b.Throttle {
		t.Fatalf("%+v", r)
	}
	s, err := readState(home)
	if err != nil {
		t.Fatal(err)
	}
	if log, _ := os.ReadFile(filepath.Join(home, "pacer.log")); bytes.Contains(log, []byte(s.Token)) {
		t.Error("the token is in pacer.log")
	}
	if r := run(t, home, "stop", "--json"); r.code != 0 {
		t.Fatalf("%+v", r)
	}
	if _, err := readState(home); err == nil {
		t.Error("daemon.json still exists after stop")
	}
	if r := run(t, home, "stop", "--json"); r.code != 0 {
		t.Errorf("stop with nothing running: %+v", r)
	}
}

func TestStopRefusesWithActiveLeases(t *testing.T) {
	t.Parallel()
	home := fakeDaemon(t, "")
	run(t, home, "lease", "acquire", "--task", "cpu_heavy", "--count", "1", "--owner", "x")
	r := run(t, home, "stop", "--json")
	if e := decode[protocol.ErrorBody](t, r); r.code != 4 || e.Error == nil || e.Error.Code != protocol.CodeActiveLeases {
		t.Fatalf("%+v", r)
	}
	if r := run(t, home, "stop", "--force", "--json"); r.code != 0 {
		t.Fatalf("%+v", r)
	}
}

func TestA8_InvalidConfig(t *testing.T) {
	t.Parallel()
	home := realHome(t)
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(`{"reserve":{"cpu_pct":100}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	r := run(t, home, "budget", "--task", "cpu_heavy", "--json")
	if e := decode[protocol.ErrorBody](t, r); r.code != 2 || e.Error == nil || !strings.Contains(e.Error.Message, "reserve.cpu_pct") {
		t.Fatalf("%+v", r)
	}
	if r := run(t, home, "mcp"); r.code != 2 || r.stdout != "" {
		t.Fatalf("mcp: %+v", r)
	}
	if r := run(t, home, "run", "--task", "cpu_heavy", "--", "go", "version"); r.code != 125 {
		t.Fatalf("run: %+v", r)
	}
	if r := run(t, home, "doctor", "--json"); r.code != 1 {
		t.Fatalf("doctor: %+v", r)
	}
}

func TestExitCodes(t *testing.T) {
	t.Parallel()
	home := fakeDaemon(t, "")
	for _, tc := range []struct {
		want int
		args string
	}{
		{0, "budget --task cpu_heavy --json"},
		{2, "budget --tsak cpu_heavy --json"},
		{2, "budget --json"},
		{2, "budget --task nope --json"},
		{2, "nonsense --json"},
		{2, "lease acquire --task cpu_heavy --count 0 --owner x --json"},
		{5, "lease renew --id nope --json"},
		{0, "lease release --id nope --json"},
		{6, "lease acquire --task cpu_heavy --count 5 --owner x --strict --json"},
		{0, "lease acquire --task cpu_heavy --count 9 --owner x --json"}, // partial: 4 of 9
		{3, "lease acquire --task cpu_heavy --count 1 --owner x --json"},
		{3, "budget --task cpu_heavy --json"},
		{0, "status --json"},
		{0, "lease list --json"},
	} {
		r := run(t, home, strings.Fields(tc.args)...)
		if r.code != tc.want {
			t.Errorf("%s: exit %d, want %d\n%+v", tc.args, r.code, tc.want, r)
		}
		decode[map[string]any](t, r)
	}
	for want, args := range map[int]string{
		124: "run --task cpu_heavy --wait 1s -- go version",
		125: "run --task cpu_heavy --count 5 -- go version",
		127: "run --task cpu_heavy -- no-such-command-xyz",
	} {
		if r := run(t, home, strings.Fields(args)...); r.code != want || r.stdout != "" {
			t.Errorf("%s: want %d, got %+v", args, want, r)
		}
	}
}

func TestA9_MCPFlow(t *testing.T) {
	t.Parallel()
	home := fakeDaemon(t, "")
	m := newMCP(t, home)
	var tools struct {
		Tools []struct{ Name string }
	}
	if err := m.call("tools/list", map[string]any{}, &tools); err != nil || len(tools.Tools) != 4 {
		t.Fatalf("%+v %v", tools, err)
	}
	var a, none protocol.AcquireResponse
	if isErr, err := m.tool("acquire_lease", map[string]any{"task_type": "cpu_heavy", "requested_count": 4, "owner": "x"}, &a); err != nil || isErr || a.GrantedCount != 4 {
		t.Fatalf("%+v %v %v", a, isErr, err)
	}
	if isErr, err := m.tool("acquire_lease", map[string]any{"task_type": "cpu_heavy", "requested_count": 1, "owner": "x"}, &none); err != nil || isErr || !none.Throttle || none.LeaseID != nil {
		t.Fatalf("%+v %v %v", none, isErr, err)
	}
	var rn protocol.RenewResponse
	if isErr, err := m.tool("renew_lease", map[string]any{"lease_id": *a.LeaseID, "ttl_seconds": 120}, &rn); err != nil || isErr || rn.TTLSeconds != 120 {
		t.Fatalf("%+v %v %v", rn, isErr, err)
	}
	var rl protocol.ReleaseResponse
	if isErr, err := m.tool("release_lease", map[string]any{"lease_id": *a.LeaseID}, &rl); err != nil || isErr || !rl.Released {
		t.Fatalf("%+v %v %v", rl, isErr, err)
	}
	if isErr, err := m.tool("renew_lease", map[string]any{"lease_id": *a.LeaseID}, &rn); err != nil || !isErr {
		t.Fatalf("renewing a released lease: isError=%v err=%v", isErr, err)
	}
}

// An MCP server outlives its daemon, which may stop when idle.
func TestMCPSurvivesDaemonRestart(t *testing.T) {
	t.Parallel()
	home := realHome(t)
	m := newMCP(t, home)
	var b protocol.Budget
	for i := range 2 {
		if isErr, err := m.tool("get_concurrency_budget", map[string]any{"task_type": "io_heavy"}, &b); err != nil || isErr {
			t.Fatalf("call %d: isError=%v err=%v", i, isErr, err)
		}
		if r := run(t, home, "stop"); r.code != 0 {
			t.Fatalf("%+v", r)
		}
	}
}

func TestA11_HTTPSecurity(t *testing.T) {
	t.Parallel()
	home := fakeDaemon(t, "")
	s, err := readState(home)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/v1/health", "/v1/status", "/v1/leases", "/v1/budget?task_type=cpu_heavy"} {
		for name, tc := range map[string]struct {
			token, origin, host string
			want                int
		}{
			"ok":        {s.Token, "", "", 200},
			"no token":  {"", "", "", 401},
			"bad token": {"x" + s.Token, "", "", 401},
			"origin":    {s.Token, "http://127.0.0.1", "", 403},
			"host":      {s.Token, "", "evil.example", 403},
		} {
			req, _ := http.NewRequest("GET", fmt.Sprintf("http://127.0.0.1:%d%s", s.Port, path), nil)
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			req.Host = tc.host
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != tc.want {
				t.Errorf("%s %s: got %d, want %d", path, name, resp.StatusCode, tc.want)
			}
		}
	}
}
