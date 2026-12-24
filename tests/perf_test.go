package tests

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/shirou/gopsutil/v4/process"
)

// TestA10_Performance measures PRD section 6 on this machine. Set PACER_PERF to
// the idle time, which the PRD defines as 5m.
func TestA10_Performance(t *testing.T) {
	idle, err := time.ParseDuration(os.Getenv("PACER_PERF"))
	if err != nil {
		t.Skip("set PACER_PERF=5m to run")
	}
	home := realHome(t)
	run(t, home, "status")
	s, err := readState(home)
	if err != nil {
		t.Fatal(err)
	}
	p, err := process.NewProcess(int32(s.PID))
	if err != nil {
		t.Fatal(err)
	}
	cpu := func() float64 {
		c, err := p.Times()
		if err != nil {
			t.Fatal(err)
		}
		return c.User + c.System
	}
	before := cpu()
	time.Sleep(idle)
	pct := (cpu() - before) / idle.Seconds() * 100
	mem, err := p.MemoryInfo()
	if err != nil {
		t.Fatal(err)
	}
	rss := float64(mem.RSS) / (1 << 20)

	var times []time.Duration
	for range 1000 {
		req, _ := http.NewRequest("GET", fmt.Sprintf("http://127.0.0.1:%d/v1/budget?task_type=cpu_heavy", s.Port), nil)
		req.Header.Set("Authorization", "Bearer "+s.Token)
		begin := time.Now()
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		times = append(times, time.Since(begin))
	}
	slices.Sort(times)
	t.Logf("idle %v: rss %.1f MB, cpu %.3f%% of one core, budget p50 %v p99 %v", idle, rss, pct, times[500], times[990])
	if rss >= 30 || pct >= 0.5 || times[500] >= 20*time.Millisecond || times[990] >= 50*time.Millisecond {
		t.Error("over the limits in PRD section 6")
	}
}
