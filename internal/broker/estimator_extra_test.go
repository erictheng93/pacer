package broker

import (
	"testing"
	"time"

	"github.com/erictheng93/pacer/internal/config"
	"github.com/erictheng93/pacer/internal/protocol"
)

func wantEstimate(t *testing.T, e estimate, max, rec int, f protocol.LimitingFactor) {
	t.Helper()
	if e.maxSafe != max || e.recommended != rec || e.factor != f {
		t.Errorf("got %+v, want max %d, recommended %d, factor %s", e, max, rec, f)
	}
}

// Ties go to the earlier factor in section 4.4: ram, cpu, profile_cap.
func TestEstimateTies(t *testing.T) {
	cfg := config.Default()
	cfg.Reserve.RAMMB = 0
	cfg.Profiles["x"] = config.Profile{CPUCores: 1, RAMMB: 1000, MaxConcurrency: 4}
	for _, tc := range []struct {
		name  string
		cores int
		avail float64
		max   int
		want  protocol.LimitingFactor
	}{
		{"all equal", 5, 4000, 4, "ram"},
		{"cpu and cap", 5, 9000, 4, "cpu"},
		{"ram and cap", 10, 4000, 4, "ram"},
		{"cap alone", 10, 9000, 4, "profile_cap"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantEstimate(t, estimateSlots(cfg, healthy(tc.cores, 16384, 0, tc.avail), nil, "x", t0), tc.max, 3, tc.want)
		})
	}
}

func TestEstimateRecommended(t *testing.T) {
	cfg := config.Default()
	cfg.Reserve.CPUPct = 0
	for free, want := range map[int]int{0: 0, 1: 1, 2: 1, 3: 2, 4: 3, 8: 6, 9: 6} {
		m := healthy(100, 1e6, float64(100-free), 1e6)
		if e := estimateSlots(cfg, m, nil, "cpu_heavy", t0); e.maxSafe != free || e.recommended != want {
			t.Errorf("max %d: got %+v, want recommended %d", free, e, want)
		}
	}
}

func TestEstimateCapCountsOnlyItsOwnType(t *testing.T) {
	m := healthy(64, 131072, 0, 131072)
	leases := append(held("agent_spawn", 5, time.Minute), held("io_heavy", 4, time.Minute)...)
	wantEstimate(t, estimateSlots(config.Default(), m, leases, "io_heavy", t0), 2, 1, "profile_cap")

	cfg := config.Default()
	cfg.Profiles["single"] = config.Profile{CPUCores: 1, RAMMB: 1, MaxConcurrency: 1}
	wantEstimate(t, estimateSlots(cfg, m, nil, "single", t0), 1, 1, "profile_cap")
}

// A default that costs more than a small computer has could never be granted.
func TestDefaultProfilesFitASmallComputer(t *testing.T) {
	for name, p := range config.Default().Profiles {
		if emptyMachineSlots(config.Default(), healthy(2, 4096, 0, 4096), p) < 1 {
			t.Errorf("%s does not fit 2 cores and 4 GB", name)
		}
	}
}

func TestEstimateDiskAtReserveIsEnough(t *testing.T) {
	m := healthy(10, 16384, 0, 16384)
	m.diskFreeMB = 4096
	wantEstimate(t, estimateSlots(config.Default(), m, nil, "cpu_heavy", t0), 8, 6, "cpu")
	m.diskFreeMB = 4095.9
	wantEstimate(t, estimateSlots(config.Default(), m, nil, "cpu_heavy", t0), 0, 0, "disk")
}

// The capacity check compares one slot with what is left after both reserves.
func TestEstimateCapacityBoundary(t *testing.T) {
	m := healthy(10, 10000, 0, 10000) // 8 cores and 8976 MB after reserves
	for _, tc := range []struct {
		p    config.Profile
		want protocol.LimitingFactor
	}{
		{config.Profile{CPUCores: 8, RAMMB: 1}, "cpu"},
		{config.Profile{CPUCores: 8.01, RAMMB: 1}, "capacity"},
		{config.Profile{CPUCores: 1, RAMMB: 8976}, "ram"},
		{config.Profile{CPUCores: 1, RAMMB: 8977}, "capacity"},
	} {
		cfg := config.Default()
		cfg.Profiles["x"] = tc.p
		n := 1
		if tc.want == "capacity" {
			n = 0
		}
		wantEstimate(t, estimateSlots(cfg, m, nil, "x", t0), n, n, tc.want)
	}
}

// Several idle leases of fractional cost: 2×1.5 + 6×0.5 + 1 = 7 of 8 cores.
func TestEstimateLedgerSumsMixedLeases(t *testing.T) {
	leases := held("io_heavy", 2, time.Minute)
	leases = append(leases, held("agent_spawn", 6, time.Minute)...)
	leases = append(leases, held("cpu_heavy", 1, time.Minute)...)
	e := estimateSlots(config.Default(), healthy(10, 65536, 0, 65536), leases, "cpu_heavy", t0)
	if !near(e.cpuFree, 1) || !near(e.ramFree, 65536-1024-2*1024-6*256-512) {
		t.Errorf("%+v", e)
	}
	wantEstimate(t, e, 1, 1, "cpu")
}

// A lease granted "in the future" (clock set back) counts as fully pending.
func TestEstimateRampIsClamped(t *testing.T) {
	m := healthy(10, 65536, 10, 65536)
	for age, want := range map[time.Duration]float64{-time.Hour: 5, 0: 5, 7500 * time.Millisecond: 6, 15 * time.Second: 6, time.Hour: 6} {
		// 8 usable − 1 measured − pending; the ledger allows 8 − 2.
		if e := estimateSlots(config.Default(), m, held("cpu_heavy", 2, age), "cpu_heavy", t0); !near(e.cpuFree, want) {
			t.Errorf("age %v: cpu free %v, want %v", age, e.cpuFree, want)
		}
	}
}

func TestSamplerGapOfExactlyTenSecondsIsTolerated(t *testing.T) {
	s := warmed(10, 10000)
	if !s.observe(snap(10, 10, 10000)) {
		t.Fatal("only a gap over 10 s needs a new warm-up")
	}
}
