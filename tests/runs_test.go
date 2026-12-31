package tests

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/erictheng93/pacer/internal/daemon"
	"github.com/erictheng93/pacer/internal/protocol"
)

func TestCommandStartsAreNotAttemptsOrGrants(t *testing.T) {
	home := fakeDaemon(t, "")
	for range 4 {
		c := command(home, "hook")
		c.Stdin = strings.NewReader(`{"tool_input":{"command":"pacer run --task cpu_heavy -- go test ./..."}}`)
		if out, err := c.CombinedOutput(); err != nil || len(out) != 0 {
			t.Fatal(string(out), err)
		}
	}
	// A manual lease must not be counted as a command.
	if r := run(t, home, "lease", "acquire", "--task", "cpu_heavy", "--count", "1", "--owner", "manual"); r.code != 0 {
		t.Fatal(r)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c := command(home, "run", "--task", "cpu_heavy", "--count", "4", "--", self, "secret-__SLOTS__")
	c.Env = append(c.Env, "E2E_CHILD_SLEEP=750ms", "PACER_LEASE_ID=")
	var log bytes.Buffer
	c.Stderr = &log
	if err := c.Run(); err == nil || c.ProcessState.ExitCode() != 7 || bytes.Contains(log.Bytes(), []byte("pacer:")) {
		t.Fatal(err, log.String())
	}
	data, err := os.ReadFile(filepath.Join(home, daemon.RunsFile))
	if err != nil || bytes.Contains(data, []byte("secret")) || bytes.Contains(data, []byte(filepath.Base(self))) {
		t.Fatal(string(data), err)
	}
	lines := bytes.Split(bytes.TrimSpace(data), []byte("\n"))
	if len(lines) != 2 {
		t.Fatal(string(data))
	}
	var start, end protocol.RunEvent
	if json.Unmarshal(lines[0], &start) != nil || json.Unmarshal(lines[1], &end) != nil ||
		start.Event != "started" || start.Tool != "other" || start.TaskType != "cpu_heavy" || start.GrantedCount != 3 || start.RunID == "" || start.RunID != end.RunID ||
		end.Event != "finished" || end.Usage == nil || end.Usage.Samples == 0 || end.Usage.PeakRSSMB == nil || *end.Usage.PeakRSSMB <= 0 || end.Usage.CPUSeconds < 0 {
		t.Fatal(string(data))
	}
	type counts struct {
		Uses    int `json:"uses"`
		Started int `json:"runs_started"`
		Usage   []any
		Hook    struct {
			Paced int `json:"paced"`
		} `json:"hook"`
	}
	s := decode[counts](t, run(t, home, "stats", "--json"))
	if s.Hook.Paced != 4 || s.Uses != 2 || s.Started != 1 || len(s.Usage) != 1 {
		t.Fatal(s)
	}
}
