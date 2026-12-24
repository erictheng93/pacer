package broker

import (
	"time"

	"github.com/erictheng93/pacer/internal/config"
	"github.com/erictheng93/pacer/internal/provider"
)

// maxSampleAge is both how old a sample may get before grants stop, and the
// gap between samples (such as system sleep) that makes the EMA meaningless.
const maxSampleAge = 10 * time.Second

// sampler smooths snapshots and runs the CPU brake. The broker's mutex guards it.
type sampler struct {
	cfg    config.Config
	latest provider.Snapshot
	cpuEMA float64
	ramEMA float64
	ready  bool
	brake  bool
	highs  int // consecutive samples at or above the stop threshold
	lows   int // consecutive samples below the resume threshold
}

// warm restarts smoothing from the mean of the samples.
func (s *sampler) warm(samples []provider.Snapshot) {
	*s = sampler{cfg: s.cfg, latest: samples[len(samples)-1], ready: true}
	n := float64(len(samples))
	for _, x := range samples {
		s.cpuEMA += x.CPUPercent / n
		s.ramEMA += x.AvailRAMMB / n
	}
}

// observe adds a regular 1 s sample. It returns false when a new warm-up is needed.
func (s *sampler) observe(x provider.Snapshot) bool {
	if !s.ready || elapsed(s.latest.At, x.At) > maxSampleAge {
		s.ready = false
		return false
	}
	s.latest = x
	alpha := 2 / float64(s.cfg.EMAWindowSeconds+1)
	s.cpuEMA += alpha * (x.CPUPercent - s.cpuEMA)
	s.ramEMA += alpha * (x.AvailRAMMB - s.ramEMA)

	g := s.cfg.BurstGuard
	s.highs++
	if x.CPUPercent < g.CPUStopPct {
		s.highs = 0
	}
	s.lows++
	if x.CPUPercent >= g.CPUResumePct {
		s.lows = 0
	}
	if s.highs >= g.CPUStopTicks {
		s.brake = true
	} else if s.lows >= g.CPUResumeTicks {
		s.brake = false
	}
	return true
}

func (s *sampler) metrics(now time.Time) metrics {
	return metrics{
		valid:        s.ready && elapsed(s.latest.At, now) <= maxSampleAge,
		logicalCores: s.latest.LogicalCores,
		cpuEMA:       s.cpuEMA,
		totalRAMMB:   s.latest.TotalRAMMB,
		availRAMMB:   min(s.latest.AvailRAMMB, s.ramEMA),
		diskFreeMB:   s.latest.DiskFreeMB,
		brake:        s.brake,
	}
}

// elapsed takes the larger of the monotonic and wall-clock difference, because
// some systems stop the monotonic clock while asleep.
func elapsed(from, to time.Time) time.Duration {
	return max(to.Sub(from), to.Round(0).Sub(from.Round(0)))
}
