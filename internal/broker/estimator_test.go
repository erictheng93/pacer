package broker

import (
	"math"
	"testing"
	"time"

	"github.com/erictheng93/pacer/internal/config"
	"github.com/erictheng93/pacer/internal/protocol"
)

var t0 = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

func held(taskType string, n int, age time.Duration) []*lease {
	return []*lease{{taskType: taskType, count: n, createdAt: t0.Add(-age)}}
}

func healthy(cores int, totalRAM, cpu, avail float64) metrics {
	return metrics{valid: true, logicalCores: float64(cores), totalRAMMB: totalRAM, cpuEMA: cpu, availRAMMB: avail, diskFreeMB: 1e6}
}

// IMPLEMENTATION.md section 4.6.
func TestEstimateSpecCases(t *testing.T) {
	for _, tc := range []struct {
		name     string
		m        metrics
		leases   []*lease
		task     string
		cpu, ram float64
		max, rec int
		factor   protocol.LimitingFactor
	}{
		{"A settled", healthy(10, 16384, 30, 9216), held("agent_spawn", 1, time.Minute), "cpu_heavy", 5, 8192, 5, 3, "cpu"},
		{"B just granted", healthy(10, 16384, 10, 12000), held("cpu_heavy", 2, 3*time.Second), "cpu_heavy", 5.4, 10156.8, 5, 3, "cpu"},
		{"C low RAM", healthy(8, 16384, 20, 4000), nil, "mem_heavy", 4.8, 2976, 0, 0, "ram"},
		{"D idle lease", healthy(10, 16384, 0, 14000), held("cpu_heavy", 8, time.Minute), "cpu_heavy", 0, 11264, 0, 0, "cpu"},
		{"E RAM below reserve", healthy(8, 16384, 20, 900), nil, "cpu_heavy", 4.8, 0, 0, 0, "ram"},
		{"F type cap reached", healthy(64, 131072, 25, 100000), held("io_heavy", 6, time.Minute), "io_heavy", 35.2, 98976, 0, 0, "profile_cap"},
		{"G 4 GB machine", healthy(4, 4096, 20, 2048), nil, "cpu_heavy", 2.4, 1228.8, 2, 1, "ram"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := estimateSlots(config.Default(), tc.m, tc.leases, tc.task, t0)
			if math.Abs(e.cpuFree-tc.cpu) > 1e-6 || math.Abs(e.ramFree-tc.ram) > 1e-6 ||
				e.maxSafe != tc.max || e.recommended != tc.rec || e.factor != tc.factor {
				t.Fatalf("got %+v", e)
			}
		})
	}
}

// Each step removes the highest-priority cause, so the next one must surface.
func TestEstimateFactorPriority(t *testing.T) {
	cfg := config.Default()
	cfg.Profiles["huge"] = config.Profile{CPUCores: 100, RAMMB: 1}
	m := healthy(10, 16384, 100, 0)
	m.valid, m.brake, m.diskFreeMB = false, true, 0
	check := func(task string, want protocol.LimitingFactor) {
		t.Helper()
		if e := estimateSlots(cfg, m, nil, task, t0); e.factor != want || e.maxSafe != 0 || e.recommended != 0 {
			t.Fatalf("want %s, got %+v", want, e)
		}
	}
	check("huge", "metrics_unavailable")
	m.valid = true
	check("huge", "cpu_brake")
	m.brake = false
	check("huge", "capacity")
	check("cpu_heavy", "disk")
	m.diskFreeMB = 1e6
	check("cpu_heavy", "ram")
	m.availRAMMB = 16000
	check("cpu_heavy", "cpu")
}

func TestEstimateHugeSlotCountDoesNotOverflow(t *testing.T) {
	cfg := config.Default()
	cfg.Profiles["tiny"] = config.Profile{CPUCores: 1e-300, RAMMB: 1e-300}
	if e := estimateSlots(cfg, healthy(10, 16384, 0, 14000), nil, "tiny", t0); e.maxSafe <= 0 {
		t.Fatalf("got %+v", e)
	}
}
