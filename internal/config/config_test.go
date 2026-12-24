package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func write(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadMissingFileUsesDefaults(t *testing.T) {
	c, err := Load(filepath.Join(t.TempDir(), "none.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c, Default()) {
		t.Fatalf("got %+v", c)
	}
	if c.MaxLeaseTTLSeconds != 3600 || c.Reserve.RAMMB != 1024 || c.Profiles["cpu_heavy"].RAMMB != 512 {
		t.Fatalf("unexpected defaults: %+v", c)
	}
}

// The spec's JSON block and the code must not drift apart.
func TestDefaultsMatchSpec(t *testing.T) {
	b, err := os.ReadFile("../../IMPLEMENTATION.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, _ := strings.Cut(strings.ReplaceAll(string(b), "\r\n", "\n"), "## 10. 設定檔")
	_, rest, _ = strings.Cut(rest, "```json\n")
	block, _, ok := strings.Cut(rest, "```")
	if !ok {
		t.Fatal("no JSON block in section 10")
	}
	c, err := parse([]byte(block), Config{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c, Default()) {
		t.Fatalf("spec %+v\ncode %+v", c, Default())
	}
}

func TestLoadMergesPartialFile(t *testing.T) {
	c, err := Load(write(t, `{"reserve":{"ram_mb":512},"profiles":{"cpu_heavy":{"ram_mb":900},"gpu":{"cpu_cores":1,"ram_mb":10}}}`))
	if err != nil {
		t.Fatal(err)
	}
	want := Default()
	want.Reserve.RAMMB = 512
	p := want.Profiles["cpu_heavy"]
	p.RAMMB = 900
	want.Profiles["cpu_heavy"] = p
	want.Profiles["gpu"] = Profile{CPUCores: 1, RAMMB: 10}
	if !reflect.DeepEqual(c, want) {
		t.Fatalf("got  %+v\nwant %+v", c, want)
	}
}

// Windows PowerShell 5.1 writes UTF-8 files with a BOM.
func TestLoadAcceptsBOM(t *testing.T) {
	c, err := Load(write(t, "\ufeff{\"lease_ramp_seconds\":20}"))
	if err != nil || c.LeaseRampSeconds != 20 {
		t.Fatalf("%v %v", c.LeaseRampSeconds, err)
	}
}

func TestLoadRejectsBadFiles(t *testing.T) {
	for name, tc := range map[string]struct{ body, mention string }{
		"syntax":           {`{`, "config.json"},
		"empty":            {``, "config.json"},
		"trailing data":    {`{} {}`, "config.json"},
		"unknown field":    {`{"listen_port":1}`, "listen_port"},
		"unknown nested":   {`{"reserve":{"cpu":1}}`, "cpu"},
		"unknown profile":  {`{"profiles":{"cpu_heavy":{"cores":1}}}`, "cores"},
		"wrong type":       {`{"lease_ramp_seconds":"x"}`, "lease_ramp_seconds"},
		"zero cpu cost":    {`{"profiles":{"cpu_heavy":{"cpu_cores":0}}}`, "profiles.cpu_heavy.cpu_cores"},
		"custom needs ram": {`{"profiles":{"x":{"cpu_cores":1}}}`, "profiles.x.ram_mb"},
		"negative cap":     {`{"profiles":{"cpu_heavy":{"max_concurrency":-1}}}`, "max_concurrency"},
		"cpu reserve 100":  {`{"reserve":{"cpu_pct":100}}`, "reserve.cpu_pct"},
		"negative ram":     {`{"reserve":{"ram_mb":-1}}`, "reserve.ram_mb"},
		"negative disk":    {`{"reserve":{"disk_free_mb":-1}}`, "reserve.disk_free_mb"},
		"resume >= stop":   {`{"burst_guard":{"cpu_resume_pct":95}}`, "burst_guard.cpu_resume_pct"},
		"stop > 100":       {`{"burst_guard":{"cpu_stop_pct":101}}`, "burst_guard.cpu_stop_pct"},
		"zero stop ticks":  {`{"burst_guard":{"cpu_stop_ticks":0}}`, "cpu_stop_ticks"},
		"zero resume":      {`{"burst_guard":{"cpu_resume_ticks":0}}`, "cpu_resume_ticks"},
		"ttl too short":    {`{"default_lease_ttl_seconds":9}`, "default_lease_ttl_seconds"},
		"ttl over max":     {`{"max_lease_ttl_seconds":30}`, "max_lease_ttl_seconds"},
		"max over a day":   {`{"max_lease_ttl_seconds":86401}`, "max_lease_ttl_seconds"},
		"zero ema":         {`{"ema_window_seconds":0}`, "ema_window_seconds"},
		"zero ramp":        {`{"lease_ramp_seconds":0}`, "lease_ramp_seconds"},
		"null file":        {`null`, "null"},
		"null field":       {`{"lease_ramp_seconds":null}`, "lease_ramp_seconds"},
		"null section":     {`{"reserve":null}`, "reserve"},
		"null profile":     {`{"profiles":{"cpu_heavy":null}}`, "cpu_heavy"},
		"null in list":     {`{"disk_paths":[null]}`, "disk_paths"},
		"negative idle":    {`{"idle_shutdown_seconds":-1}`, "idle_shutdown_seconds"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Load(write(t, tc.body))
			if err == nil || !strings.Contains(err.Error(), tc.mention) {
				t.Fatalf("want error mentioning %q, got %v", tc.mention, err)
			}
		})
	}
}

func TestDir(t *testing.T) {
	home := filepath.Clean(t.TempDir()) // GOTMPDIR may be spelled with slashes on Windows
	t.Setenv("PACER_HOME", home)
	if d, err := Dir(); err != nil || d != home {
		t.Fatalf("%q %v", d, err)
	}
	t.Setenv("PACER_HOME", "")
	u, _ := os.UserHomeDir()
	if d, err := Dir(); err != nil || d != filepath.Join(u, ".pacer") {
		t.Fatalf("%q %v", d, err)
	}
}
