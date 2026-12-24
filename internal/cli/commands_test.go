package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/erictheng93/pacer/internal/daemon"
	"github.com/erictheng93/pacer/internal/protocol"
)

func TestUsageErrorsExit2(t *testing.T) {
	h := newHarness(t, nil)
	for _, args := range [][]string{
		{},
		{"bogus"},
		{"lease"},
		{"lease", "bogus"},
		{"budget"},
		{"budget", "--tsak", "cpu_heavy"},
		{"budget", "--task", "cpu_heavy", "extra"},
		{"lease", "acquire", "--count", "1", "--owner", "o"},
		{"lease", "acquire", "--task", "cpu_heavy", "--owner", "o"},
		{"lease", "acquire", "--task", "cpu_heavy", "--count", "1"},
		{"lease", "acquire", "--task", "cpu_heavy", "--count", "x", "--owner", "o"},
		{"lease", "renew"},
		{"lease", "release"},
		{"lease", "list", "extra"},
		{"status", "extra"},
		{"doctor", "--nope"},
		{"stop", "extra"},
		{"version", "extra"},
		{"mcp", "extra"},
		{"daemon", "--nope"},
	} {
		if code := h.run(args...); code != 2 || h.out.String() != "" || h.err.String() == "" {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", args, code, h.out, h.err)
		}
	}
}

func TestUsageErrorsAsJSON(t *testing.T) {
	h := newHarness(t, nil)
	for _, args := range [][]string{
		{"--json"},
		{"bogus", "--json"},
		{"lease", "--json"},
		{"budget", "--json"},
		{"budget", "--nope", "--json"}, // --json after the bad flag still counts
		{"lease", "release", "-json"},
		{"version", "--json"},
	} {
		if code := h.run(args...); code != 2 || errorCode(t, h.out.String()) != "invalid_argument" || h.err.String() == "" {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", args, code, h.out, h.err)
		}
	}
	// mcp's stdout carries only MCP.
	if code := h.run("mcp", "--json"); code != 2 || h.out.String() != "" {
		t.Errorf("mcp --json: exit %d, stdout %q", code, h.out)
	}
}

func TestHelpExits0(t *testing.T) {
	h := newHarness(t, nil)
	for _, args := range [][]string{
		{"-h"}, {"--help"}, {"help"}, {"budget", "-h"}, {"lease", "--help"}, {"lease", "acquire", "-h"},
		{"run", "--help"}, {"mcp", "-h"}, {"daemon", "--help"},
	} {
		if code := h.run(args...); code != 0 || !strings.Contains(h.out.String(), "pacer lease acquire") {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", args, code, h.out, h.err)
		}
	}
	if code := h.run("budget", "--help", "--json"); code != 0 {
		t.Errorf("exit %d", code)
	}
	oneObject(t, h.out.String())
}

func TestVersion(t *testing.T) {
	h := newHarness(t, nil)
	if code := h.run("version"); code != 0 || h.out.String() != "pacer 1.2.3\n" {
		t.Errorf("exit %d, stdout %q", code, h.out)
	}
}

func TestErrorExitCodes(t *testing.T) {
	cases := []struct {
		err      error
		exit     int
		jsonCode string
	}{
		{&protocol.Error{Code: protocol.CodeInvalidArgument, Message: "m"}, 2, "invalid_argument"},
		{&protocol.Error{Code: protocol.CodeIdempotencyKeyConflict, Message: "m"}, 2, "idempotency_key_conflict"},
		{&protocol.Error{Code: protocol.CodeLeaseNotFound, Message: "m"}, 5, "lease_not_found"},
		{&protocol.Error{Code: protocol.CodeProfileExceedsCapacity, Message: "m"}, 6, "profile_exceeds_capacity"},
		{&protocol.Error{Code: protocol.CodeActiveLeases, Message: "m"}, 4, "active_leases"},
		{&protocol.Error{Code: protocol.CodeForbidden, Message: "m"}, 1, "forbidden"},
		{&protocol.Error{Code: protocol.CodeInternal, Message: "m"}, 1, "internal"},
		{fmt.Errorf("wrapped: %w", &daemon.UnavailableError{Message: "no daemon"}), 4, "internal"},
		{&daemon.ConfigError{Err: errors.New("bad field")}, 2, "invalid_argument"},
		{errors.New("boom"), 1, "internal"},
	}
	for _, c := range cases {
		h := newHarness(t, failing{err: c.err})
		for _, args := range [][]string{
			{"budget", "--task", "cpu_heavy"},
			{"lease", "acquire", "--task", "cpu_heavy", "--count", "1", "--owner", "o"},
			{"lease", "renew", "--id", "x"},
			{"lease", "release", "--id", "x"},
			{"lease", "list"},
			{"status"},
			{"stop"},
		} {
			if code := h.run(args...); code != c.exit || h.out.String() != "" || h.err.String() == "" {
				t.Errorf("%q with %v: exit %d, stdout %q, stderr %q", args, c.err, code, h.out, h.err)
			}
			args = append(args, "--json")
			if code := h.run(args...); code != c.exit || errorCode(t, h.out.String()) != c.jsonCode {
				t.Errorf("%q with %v: exit %d, stdout %q", args, c.err, code, h.out)
			}
		}
	}
}

func TestBudgetAndLeaseLifecycle(t *testing.T) {
	h := newHarness(t, brokerClient{newBroker(t)})
	ok := func(want int, args ...string) map[string]any {
		t.Helper()
		if code := h.run(append(args, "--json")...); code != want {
			t.Fatalf("%q: exit %d, want %d: %s %s", args, code, want, h.out, h.err)
		}
		return oneObject(t, h.out.String())
	}

	if m := ok(0, "budget", "--task", "mem_heavy"); m["max_safe_concurrency"] != 4.0 {
		t.Errorf("budget: %v", m)
	}
	ok(2, "budget", "--task", "nope")

	m := ok(0, "lease", "acquire", "--task", "mem_heavy", "--count", "3", "--owner", "o", "--ttl", "30", "--idempotency-key", "k")
	id, _ := m["lease_id"].(string)
	if id == "" || m["granted_count"] != 3.0 || m["ttl_seconds"] != 30.0 {
		t.Fatalf("acquire: %v", m)
	}
	ok(2, "lease", "acquire", "--task", "mem_heavy", "--count", "2", "--owner", "o", "--idempotency-key", "k")
	ok(2, "lease", "acquire", "--task", "mem_heavy", "--count", "0", "--owner", "o")
	ok(2, "lease", "acquire", "--task", "mem_heavy", "--count", "1", "--owner", "o", "--ttl", "0")

	// Strict needs all of them; without it a partial grant is a success.
	if m := ok(3, "lease", "acquire", "--task", "mem_heavy", "--count", "2", "--owner", "p", "--strict"); m["granted_count"] != 0.0 || m["lease_id"] != nil {
		t.Errorf("strict: %v", m)
	}
	m = ok(0, "lease", "acquire", "--task", "mem_heavy", "--count", "2", "--owner", "p")
	if m["granted_count"] != 1.0 || m["partial"] != true {
		t.Errorf("partial: %v", m)
	}
	if m := ok(3, "budget", "--task", "mem_heavy"); m["throttle"] != true {
		t.Errorf("throttled budget: %v", m)
	}
	ok(3, "lease", "acquire", "--task", "mem_heavy", "--count", "1", "--owner", "q")
	ok(6, "lease", "acquire", "--task", "mem_heavy", "--count", "5", "--owner", "q", "--strict")

	if m := ok(0, "lease", "renew", "--id", id, "--ttl", "90"); m["ttl_seconds"] != 90.0 {
		t.Errorf("renew: %v", m)
	}
	if m := ok(0, "lease", "list"); len(m["leases"].([]any)) != 2 {
		t.Errorf("list: %v", m)
	}
	if h.run("lease", "list") != 0 || !strings.Contains(h.out.String(), id) {
		t.Errorf("list text: %q", h.out)
	}
	if m := ok(0, "status"); m["active_leases_count"] != 2.0 {
		t.Errorf("status: %v", m)
	}
	if h.run("status") != 0 || !strings.Contains(h.out.String(), "leases") {
		t.Errorf("status text: %q", h.out)
	}
	if h.run("budget", "--task", "cpu_heavy") != 0 || !strings.Contains(h.out.String(), "cpu_heavy") {
		t.Errorf("budget text: %q", h.out)
	}
	if h.run("lease", "renew", "--id", id) != 0 || !strings.Contains(h.out.String(), id) {
		t.Errorf("renew text: %q", h.out)
	}

	if m := ok(0, "lease", "release", "--id", id); m["released"] != true {
		t.Errorf("release: %v", m)
	}
	if m := ok(0, "lease", "release", "--id", id); m["released"] != false {
		t.Errorf("second release: %v", m)
	}
	ok(5, "lease", "renew", "--id", id)

	// Text mode, including the throttled and granted acquire.
	if h.run("lease", "acquire", "--task", "io_heavy", "--count", "1", "--owner", "o") != 0 || !strings.Contains(h.out.String(), "granted 1") {
		t.Errorf("acquire text: %q", h.out)
	}
	if h.run("lease", "acquire", "--task", "mem_heavy", "--count", "4", "--owner", "o", "--strict") != 3 || h.out.String() == "" {
		t.Errorf("throttled acquire text: %q", h.out)
	}
}

func TestStop(t *testing.T) {
	h := newHarness(t, brokerClient{})
	if code := h.run("stop", "--json"); code != 0 || oneObject(t, h.out.String())["stopped"] != true {
		t.Errorf("exit %d, %q", code, h.out)
	}
	// Stop with no daemon is the zero response.
	h = newHarness(t, failing{})
	if code := h.run("stop"); code != 0 || !strings.Contains(h.out.String(), "no daemon was running") {
		t.Errorf("exit %d, %q", code, h.out)
	}
}

func TestMCPRejectsInvalidConfig(t *testing.T) {
	h := newHarness(t, nil)
	writeConfig(t, `{"nope":1}`)
	if code := h.run("mcp"); code != 2 || h.out.String() != "" || !strings.Contains(h.err.String(), "nope") {
		t.Errorf("exit %d, stdout %q, stderr %q", code, h.out, h.err)
	}
}

func writeConfig(t *testing.T, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(os.Getenv("PACER_HOME"), "config.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func checkStatus(t *testing.T, report map[string]any, name string) string {
	t.Helper()
	for _, c := range report["checks"].([]any) {
		if m := c.(map[string]any); m["name"] == name {
			return m["status"].(string)
		}
	}
	t.Fatalf("no %q check in %v", name, report)
	return ""
}

func TestDoctor(t *testing.T) {
	h := newHarness(t, brokerClient{newBroker(t)})
	if runtime.GOOS != "windows" {
		os.Chmod(os.Getenv("PACER_HOME"), 0o700)
	}
	code := h.run("doctor", "--json")
	m := oneObject(t, h.out.String())
	if code != 0 || m["ok"] != true || m["state_dir"] != os.Getenv("PACER_HOME") {
		t.Fatalf("exit %d: %v", code, m)
	}
	if checkStatus(t, m, "config") != "ok" || checkStatus(t, m, "daemon") != "ok" {
		t.Errorf("%v", m)
	}
	if m["config"].(map[string]any)["reserve"].(map[string]any)["ram_mb"] != 1024.0 {
		t.Errorf("effective config: %v", m["config"])
	}
	if _, ok := m["effective_reserve_ram_mb"]; ok {
		t.Errorf("reserve is not lowered here: %v", m)
	}

	// The broker's machine has 64 GB, so a huge reserve is lowered to 20% of it.
	writeConfig(t, `{"reserve":{"ram_mb":999999}}`)
	if code := h.run("doctor"); code != 0 {
		t.Errorf("exit %d: %s", code, h.out)
	}
	for _, want := range []string{os.Getenv("PACER_HOME"), `"ram_mb": 999999`, "effective_reserve_ram_mb", "daemon"} {
		if !strings.Contains(h.out.String(), want) {
			t.Errorf("text lacks %q: %s", want, h.out)
		}
	}
}

func TestDoctorFailures(t *testing.T) {
	h := newHarness(t, failing{err: &daemon.UnavailableError{Message: "cannot listen"}})
	writeConfig(t, `{"nope":1}`)
	code := h.run("doctor", "--json")
	m := oneObject(t, h.out.String())
	if code != 1 || m["ok"] != false || checkStatus(t, m, "config") != "fail" || checkStatus(t, m, "daemon") != "fail" {
		t.Errorf("exit %d: %v", code, m)
	}
	if code := h.run("doctor"); code != 1 || !strings.Contains(h.out.String(), "cannot listen") {
		t.Errorf("exit %d: %s", code, h.out)
	}
}

func TestCheckPermissions(t *testing.T) {
	home := t.TempDir()
	inside := filepath.Join(home, ".pacer")
	if c := checkPermissions("windows", inside, home); c.Status != "ok" {
		t.Errorf("inside home: %+v", c)
	}
	for _, dir := range []string{t.TempDir(), filepath.Dir(home)} {
		if c := checkPermissions("windows", dir, home); c.Status != "warn" {
			t.Errorf("%s: %+v", dir, c)
		}
	}
	if runtime.GOOS == "windows" {
		return // Unix mode bits do not exist here
	}
	if c := checkPermissions("linux", inside, home); c.Status != "ok" {
		t.Errorf("missing dir: %+v", c)
	}
	os.Mkdir(inside, 0o700)
	if c := checkPermissions("linux", inside, home); c.Status != "ok" {
		t.Errorf("0700: %+v", c)
	}
	token := filepath.Join(inside, "daemon.json")
	os.WriteFile(token, nil, 0o600)
	os.Chmod(token, 0o644)
	if c := checkPermissions("linux", inside, home); c.Status != "warn" {
		t.Errorf("readable token: %+v", c)
	}
	os.Remove(token)
	os.Chmod(inside, 0o750)
	if c := checkPermissions("linux", inside, home); c.Status != "warn" {
		t.Errorf("0750: %+v", c)
	}
}

func TestInContainer(t *testing.T) {
	root := t.TempDir()
	if inContainer(root) {
		t.Error("empty root")
	}
	os.MkdirAll(filepath.Join(root, "proc", "1"), 0o700)
	cgroup := filepath.Join(root, "proc", "1", "cgroup")
	os.WriteFile(cgroup, []byte("0::/init.scope\n"), 0o600)
	if inContainer(root) {
		t.Error("plain cgroup")
	}
	os.WriteFile(cgroup, []byte("1:name=systemd:/docker/abc\n"), 0o600)
	if !inContainer(root) {
		t.Error("docker cgroup")
	}
	os.Remove(cgroup)
	os.WriteFile(filepath.Join(root, ".dockerenv"), nil, 0o600)
	if !inContainer(root) {
		t.Error(".dockerenv")
	}
}

func TestCheckContainer(t *testing.T) {
	root := t.TempDir()
	want := func(status string) {
		t.Helper()
		if c := checkContainer(root); c.Status != status {
			t.Errorf("got %+v, want %s", c, status)
		}
	}
	want("ok")
	os.WriteFile(filepath.Join(root, ".dockerenv"), nil, 0o600)
	want("warn")
	os.MkdirAll(filepath.Join(root, "sys", "fs", "cgroup"), 0o700)
	os.WriteFile(filepath.Join(root, "sys", "fs", "cgroup", "cgroup.controllers"), nil, 0o600)
	want("ok")
}
