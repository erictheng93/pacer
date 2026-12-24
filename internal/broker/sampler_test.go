package broker

import (
	"math"
	"testing"
	"time"

	"github.com/erictheng93/pacer/internal/config"
	"github.com/erictheng93/pacer/internal/provider"
)

func snap(sec int, cpu, avail float64) provider.Snapshot {
	return provider.Snapshot{At: t0.Add(time.Duration(sec) * time.Second), LogicalCores: 10, CPUPercent: cpu, TotalRAMMB: 16384, AvailRAMMB: avail, DiskFreeMB: 1e6}
}

func warmed(cpu, avail float64) *sampler {
	s := &sampler{cfg: config.Default()}
	s.warm([]provider.Snapshot{snap(0, cpu, avail)})
	return s
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-6 }

func TestSamplerWarmUsesMean(t *testing.T) {
	s := &sampler{cfg: config.Default()}
	if s.metrics(t0).valid {
		t.Fatal("valid before warm-up")
	}
	s.warm([]provider.Snapshot{snap(0, 10, 8000), snap(0, 30, 6000)})
	if !near(s.cpuEMA, 20) || !near(s.ramEMA, 7000) || !s.metrics(t0).valid {
		t.Fatalf("%+v", s)
	}
}

func TestSamplerEMA(t *testing.T) {
	s := warmed(10, 10000)
	s.observe(snap(1, 100, 4500))
	a := 2.0 / 11
	if !near(s.cpuEMA, 10+a*90) || !near(s.ramEMA, 10000-a*5500) {
		t.Fatalf("cpu %v ram %v", s.cpuEMA, s.ramEMA)
	}
}

func TestSamplerRAMIsPessimistic(t *testing.T) {
	s := warmed(10, 10000)
	s.observe(snap(1, 10, 4000))
	if got := s.metrics(t0.Add(time.Second)).availRAMMB; got != 4000 {
		t.Fatalf("after a drop want the current value, got %v", got)
	}
	s.observe(snap(2, 10, 16000))
	if got := s.metrics(t0.Add(2 * time.Second)).availRAMMB; !near(got, s.ramEMA) || got >= 16000 {
		t.Fatalf("after a rise want the EMA, got %v", got)
	}
}

func TestSamplerBrake(t *testing.T) {
	s := warmed(10, 10000)
	sec := 0
	feed := func(cpu float64, n int) {
		for range n {
			sec++
			s.observe(snap(sec, cpu, 10000))
		}
	}
	feed(100, 1)
	feed(50, 1)
	if s.brake {
		t.Fatal("one spike set the brake")
	}
	feed(95, 4)
	feed(94, 1)
	feed(95, 4)
	if s.brake {
		t.Fatal("non-consecutive highs set the brake")
	}
	feed(95, 1)
	if !s.brake {
		t.Fatal("5 consecutive highs did not set the brake")
	}
	feed(84, 2)
	feed(85, 1)
	feed(84, 2)
	if !s.brake {
		t.Fatal("brake released too early")
	}
	feed(84, 1)
	if s.brake {
		t.Fatal("3 consecutive lows did not release the brake")
	}
}

func TestSamplerStaleAndGap(t *testing.T) {
	s := warmed(10, 10000)
	if !s.metrics(t0.Add(10 * time.Second)).valid {
		t.Fatal("10 s old sample should still be valid")
	}
	if s.metrics(t0.Add(10*time.Second + time.Millisecond)).valid {
		t.Fatal("sample older than 10 s should be invalid")
	}
	if s.observe(snap(11, 10, 10000)) {
		t.Fatal("a gap over 10 s must demand a new warm-up")
	}
	if s.metrics(t0.Add(11 * time.Second)).valid {
		t.Fatal("must stay invalid until warmed again")
	}
	s.warm([]provider.Snapshot{snap(12, 40, 9000)})
	if !near(s.cpuEMA, 40) || !s.metrics(t0.Add(12*time.Second)).valid {
		t.Fatalf("%+v", s)
	}
}
