package cli

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The lines are what the daemon writes; days are local calendar days.
func writeHistory(t *testing.T) {
	t.Helper()
	day := func(ago, hour int) string {
		y, m, d := time.Now().Date()
		return time.Date(y, m, d-ago, hour, 0, 0, 0, time.Local).UTC().Format(time.RFC3339)
	}
	lines := strings.NewReplacer("OLD", day(40, 12), "YESTERDAY", day(1, 0), "TODAY", day(0, 0)).Replace(
		`{"time":"OLD","event":"granted","task_type":"io_heavy","owner":"a","requested_count":1,"granted_count":1}
{"time":"YESTERDAY","event":"granted","task_type":"cpu_heavy","owner":"run-12","requested_count":4,"granted_count":2,"waited_seconds":4,"limiting_factor":"ram"}
{"time":"YESTERDAY","event":"ended","task_type":"cpu_heavy","owner":"run-12","held_seconds":1800,"end":"released","avail_ram_mb":900}
broken line
{"time":"TODAY","event":"granted","task_type":"cpu_heavy","owner":"run-99","requested_count":1,"granted_count":1,"waited_seconds":8}
{"time":"TODAY","event":"ended","task_type":"cpu_heavy","owner":"run-99","held_seconds":1800,"end":"expired","avail_ram_mb":1500}
{"time":"TODAY","event":"granted","task_type":"agent_spawn","owner":"claude","requested_count":3,"granted_count":3}
{"time":"TODAY","event":"gave_up","task_type":"mem_heavy","owner":"claude","requested_count":3,"waited_seconds":60,"limiting_factor":"ram"}
`)
	if err := os.WriteFile(filepath.Join(os.Getenv("PACER_HOME"), "history.jsonl"), []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestStats(t *testing.T) {
	h := newHarness(t, nil) // reading the file needs no daemon
	writeHistory(t)
	if code := h.run("stats", "--json"); code != 0 {
		t.Fatal(code, h.err)
	}
	m := oneObject(t, h.out.String())
	for field, want := range map[string]float64{
		"days": 30, "total_uses": 4, "uses": 3, "limited": 2, "reduced": 1, "waited": 2, "average_wait_seconds": 6,
		"longest_wait_seconds": 8, "gave_up": 1, "gave_up_pct": 25, "expired": 1, "held_hours": 1, "lowest_avail_ram_mb": 900,
		"unreadable_lines": 1,
	} {
		if m[field] != want {
			t.Errorf("%s = %v, want %v", field, m[field], want)
		}
	}
	if o := m["by_owner"].(map[string]any); len(o) != 2 || o["pacer run"] != 2.0 || o["claude"] != 1.0 {
		t.Errorf("by_owner %v", o)
	}
	if k := m["by_task"].(map[string]any); len(k) != 2 || k["cpu_heavy"] != 2.0 || k["agent_spawn"] != 1.0 {
		t.Errorf("by_task %v", k)
	}
	days := m["by_day"].([]any)
	if len(days) != 2 {
		t.Fatalf("by_day %v", days)
	}
	if d := days[1].(map[string]any); d["date"] != time.Now().Format(time.DateOnly) || d["uses"] != 2.0 || d["gave_up"] != 1.0 {
		t.Errorf("today %v", d)
	}

	if h.run("stats", "--days", "1", "--json"); oneObject(t, h.out.String())["uses"] != 2.0 {
		t.Errorf("--days 1 means today: %s", h.out)
	}
	if code := h.run("stats"); code != 0 {
		t.Fatal(code)
	}
	for _, want := range []string{"4 uses", "last 30 days: 3 uses", "25.0%", "900 MB", "cpu_heavy 2", time.Now().Format(time.DateOnly)} {
		if !strings.Contains(h.out.String(), want) {
			t.Errorf("text lacks %q:\n%s", want, h.out)
		}
	}
	if code := h.run("stats", "--days", "0"); code != 2 {
		t.Errorf("--days 0: exit %d", code)
	}
}

func TestStatsWithoutHistory(t *testing.T) {
	h := newHarness(t, nil)
	if code := h.run("stats"); code != 0 || !strings.Contains(h.out.String(), "no uses recorded") {
		t.Errorf("exit %d: %s", code, h.out)
	}
	h.run("stats", "--json")
	if m := oneObject(t, h.out.String()); m["total_uses"] != 0.0 || m["last_used"] != nil || m["by_day"] == nil || m["usage"] == nil {
		t.Errorf("%v", m)
	}
}

func TestStatsShowUsagePerSlot(t *testing.T) {
	h := newHarness(t, nil)
	now := time.Now().UTC()
	at := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339Nano) }
	var log strings.Builder
	run := func(id, task, tool string, slots int, started, took time.Duration, usage string) {
		for _, e := range []string{`"event":"started"`, `"event":"finished","usage":` + usage} {
			fmt.Fprintf(&log, `{"time":%q,"run_id":%q,"task_type":%q,"tool":%q,"granted_count":%d,%s}`+"\n", at(started), id, task, tool, slots, e)
			started += took
		}
	}
	run("a", "cpu_heavy", "go test", 2, -time.Minute, 10*time.Second, `{"peak_rss_mb":1000,"cpu_seconds":30,"samples":9}`)
	run("b", "cpu_heavy", "go test", 1, -time.Minute, 20*time.Second, `{"peak_rss_mb":900,"cpu_seconds":10,"samples":9}`)
	run("c", "cpu_heavy", "go test", 1, -time.Minute, 10*time.Second, `{"peak_rss_mb":300,"cpu_seconds":10,"samples":9}`)
	run("d", "mem_heavy", "playwright", 1, -time.Minute, 10*time.Second, `{"peak_rss_mb":2000,"cpu_seconds":5,"samples":9}`)
	// Not usable: never sampled, too old, or without a start.
	run("e", "cpu_heavy", "go vet", 1, -time.Minute, time.Millisecond, `{"peak_rss_mb":null,"cpu_seconds":0,"samples":0}`)
	run("f", "cpu_heavy", "go build", 1, -72*time.Hour, time.Second, `{"peak_rss_mb":5,"cpu_seconds":1,"samples":1}`)
	fmt.Fprintf(&log, `{"time":%q,"event":"finished","run_id":"g","task_type":"cpu_heavy","tool":"make","granted_count":1,"usage":{"peak_rss_mb":5,"cpu_seconds":1,"samples":1}}`+"\n", at(0))
	if err := os.WriteFile(filepath.Join(os.Getenv("PACER_HOME"), "runs.jsonl"), []byte(log.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	// Midnight may lie between now and a minute ago.
	if code := h.run("stats", "--days", "2", "--json"); code != 0 {
		t.Fatal(code, h.err)
	}
	usage := oneObject(t, h.out.String())["usage"].([]any)
	want := []map[string]any{
		{"task_type": "cpu_heavy", "tool": "go test", "runs": 3.0, "median_ram_mb": 500.0, "max_ram_mb": 900.0, "cpu_cores": 1.0},
		{"task_type": "mem_heavy", "tool": "playwright", "runs": 1.0, "median_ram_mb": 2000.0, "max_ram_mb": 2000.0, "cpu_cores": 0.5},
	}
	if len(usage) != len(want) {
		t.Fatalf("usage %v", usage)
	}
	for i, w := range want {
		if got := usage[i].(map[string]any); !maps.Equal(got, w) {
			t.Errorf("got %v, want %v", got, w)
		}
	}
	h.run("stats", "--days", "2")
	for _, s := range []string{"measured per slot", "go test", "500 MB", "900 MB", "Docker"} {
		if !strings.Contains(h.out.String(), s) {
			t.Errorf("text lacks %q:\n%s", s, h.out)
		}
	}
}

func TestStatsCountStartsEvenWhenFinishMissing(t *testing.T) {
	h := newHarness(t, nil)
	now := time.Now().UTC()
	log := strings.NewReplacer("TODAY", now.Format(time.RFC3339), "OLD", now.Add(-72*time.Hour).Format(time.RFC3339)).Replace(
		`{"time":"OLD","event":"started"}
{"time":"TODAY","event":"finished"}
{"time":"TODAY","event":"started"}
invalid
`)
	if err := os.WriteFile(filepath.Join(os.Getenv("PACER_HOME"), "runs.jsonl"), []byte(log), 0600); err != nil {
		t.Fatal(err)
	}
	h.run("stats", "--days", "1", "--json")
	m := oneObject(t, h.out.String())
	if m["runs_started"] != 1.0 || m["uses"] != 0.0 || m["unreadable_lines"] != 1.0 {
		t.Fatal(m)
	}
}
