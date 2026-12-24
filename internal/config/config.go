// Package config loads and validates ~/.pacer/config.json.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

type Config struct {
	EMAWindowSeconds       int        `json:"ema_window_seconds"`
	IdleShutdownSeconds    int        `json:"idle_shutdown_seconds"` // 0 = never
	DefaultLeaseTTLSeconds int        `json:"default_lease_ttl_seconds"`
	MaxLeaseTTLSeconds     int        `json:"max_lease_ttl_seconds"`
	LeaseRampSeconds       int        `json:"lease_ramp_seconds"`
	DiskPaths              []string   `json:"disk_paths"` // empty = the home directory's disk
	Reserve                Reserve    `json:"reserve"`
	BurstGuard             BurstGuard `json:"burst_guard"`
	Profiles               Profiles   `json:"profiles"`
}

type Reserve struct {
	CPUPct     float64 `json:"cpu_pct"`
	RAMMB      float64 `json:"ram_mb"`
	DiskFreeMB float64 `json:"disk_free_mb"`
}

type BurstGuard struct {
	CPUStopPct     float64 `json:"cpu_stop_pct"`
	CPUStopTicks   int     `json:"cpu_stop_ticks"`
	CPUResumePct   float64 `json:"cpu_resume_pct"`
	CPUResumeTicks int     `json:"cpu_resume_ticks"`
}

// Profile is the estimated cost of one slot of a task type.
type Profile struct {
	CPUCores       float64 `json:"cpu_cores"`
	RAMMB          float64 `json:"ram_mb"`
	MaxConcurrency int     `json:"max_concurrency"` // total over all leases; 0 = no cap
	Description    string  `json:"description"`
}

type Profiles map[string]Profile

// UnmarshalJSON merges field by field into existing profiles. The default
// behaviour would zero every field the file leaves out.
func (p *Profiles) UnmarshalJSON(b []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	if *p == nil {
		*p = Profiles{}
	}
	for name, body := range raw {
		prof := (*p)[name]
		if err := strictDecode(body, &prof); err != nil {
			return fmt.Errorf("profiles.%s: %w", name, err)
		}
		(*p)[name] = prof
	}
	return nil
}

func Default() Config {
	return Config{
		EMAWindowSeconds:       10,
		IdleShutdownSeconds:    1800,
		DefaultLeaseTTLSeconds: 60,
		MaxLeaseTTLSeconds:     3600,
		LeaseRampSeconds:       15,
		DiskPaths:              []string{},
		Reserve:                Reserve{CPUPct: 20, RAMMB: 1024, DiskFreeMB: 4096},
		BurstGuard:             BurstGuard{CPUStopPct: 95, CPUStopTicks: 5, CPUResumePct: 85, CPUResumeTicks: 3},
		Profiles: Profiles{
			"cpu_heavy":   {CPUCores: 1, RAMMB: 512, Description: "編譯、打包、密集運算或大型靜態分析"},
			"mem_heavy":   {CPUCores: 1, RAMMB: 3072, MaxConcurrency: 4, Description: "大型瀏覽器自動化、JVM/Node 記憶體密集測試"},
			"io_heavy":    {CPUCores: 0.5, RAMMB: 512, MaxConcurrency: 6, Description: "套件安裝、檔案掃描、大量 Git/磁碟讀寫"},
			"agent_spawn": {CPUCores: 0.5, RAMMB: 1024, MaxConcurrency: 6, Description: "開啟獨立的 AI 子代理（Sub-agent）"},
		},
	}
}

// Dir is the state directory: PACER_HOME if set, else ~/.pacer.
func Dir() (string, error) {
	if d := os.Getenv("PACER_HOME"); d != "" {
		return filepath.Abs(d)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".pacer"), nil
}

// Load applies the file on top of the defaults. Only a missing file yields the
// plain defaults; a file that exists but is wrong is an error.
func Load(path string) (Config, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Default(), nil
	}
	if err != nil {
		return Config{}, err
	}
	c, err := parse(b, Default())
	if err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

func parse(b []byte, base Config) (Config, error) {
	b = bytes.TrimPrefix(b, []byte("\ufeff")) // Windows PowerShell 5.1 adds a BOM
	if err := strictDecode(b, &base); err != nil {
		return Config{}, err
	}
	if err := rejectNull(b); err != nil {
		return Config{}, err
	}
	return base, base.validate()
}

// rejectNull reports nulls in valid JSON, which encoding/json would silently
// treat as "keep the default".
func rejectNull(b []byte) error {
	d := json.NewDecoder(bytes.NewReader(b))
	field := "the file"
	for {
		t, err := d.Token()
		if err != nil {
			return nil // io.EOF: strictDecode has already checked the syntax
		}
		if t == nil {
			return fmt.Errorf("%s must not be null", field)
		}
		if s, ok := t.(string); ok {
			field = s
		}
	}
}

func strictDecode(b []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("unexpected data after the JSON object")
	}
	return nil
}

func (c Config) validate() error {
	var errs []error
	check := func(ok bool, field, rule string) {
		if !ok {
			errs = append(errs, fmt.Errorf("%s must be %s", field, rule))
		}
	}
	check(c.EMAWindowSeconds > 0, "ema_window_seconds", "greater than 0")
	check(c.LeaseRampSeconds > 0, "lease_ramp_seconds", "greater than 0")
	check(c.IdleShutdownSeconds >= 0, "idle_shutdown_seconds", "0 or more")
	check(c.DefaultLeaseTTLSeconds >= 10, "default_lease_ttl_seconds", "at least 10")
	check(c.MaxLeaseTTLSeconds >= c.DefaultLeaseTTLSeconds && c.MaxLeaseTTLSeconds <= 86400,
		"max_lease_ttl_seconds", "between default_lease_ttl_seconds and 86400")
	check(c.Reserve.CPUPct >= 0 && c.Reserve.CPUPct < 100, "reserve.cpu_pct", "at least 0 and below 100")
	check(c.Reserve.RAMMB >= 0, "reserve.ram_mb", "0 or more")
	check(c.Reserve.DiskFreeMB >= 0, "reserve.disk_free_mb", "0 or more")
	g := c.BurstGuard
	check(g.CPUStopPct > 0 && g.CPUStopPct <= 100, "burst_guard.cpu_stop_pct", "above 0 and at most 100")
	check(g.CPUResumePct > 0 && g.CPUResumePct < g.CPUStopPct, "burst_guard.cpu_resume_pct", "above 0 and below cpu_stop_pct")
	check(g.CPUStopTicks > 0, "burst_guard.cpu_stop_ticks", "greater than 0")
	check(g.CPUResumeTicks > 0, "burst_guard.cpu_resume_ticks", "greater than 0")
	for _, name := range c.ProfileNames() {
		p, at := c.Profiles[name], "profiles."+name
		check(p.CPUCores > 0, at+".cpu_cores", "greater than 0")
		check(p.RAMMB > 0, at+".ram_mb", "greater than 0")
		check(p.MaxConcurrency >= 0, at+".max_concurrency", "0 or more")
	}
	return errors.Join(errs...)
}

// ProfileNames returns the task types in a stable order.
func (c Config) ProfileNames() []string {
	names := make([]string, 0, len(c.Profiles))
	for n := range c.Profiles {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}
