// Package measure samples resident memory and CPU time of local process trees.
// It cannot attribute remote work, external daemons or unsampled short children.
package measure

import (
	"os"
	"runtime"
	"time"

	"github.com/shirou/gopsutil/v4/process"

	"github.com/erictheng93/pacer/internal/protocol"
)

const Interval = 250 * time.Millisecond

type identity struct {
	pid  int32
	born int64
}

// Keep the highest CPU reading per process so a missed sample cannot cause
// double counting. Sum RSS within each snapshot before taking its peak.
type Tree struct {
	previous      map[identity]float64
	cpu, childCPU float64
	peak          uint64
	samples       int
}

func (t *Tree) observe(rss uint64, times map[identity]float64, root int32) {
	if t.previous == nil {
		t.previous = make(map[identity]float64)
	}
	for id, seconds := range times {
		delta := max(0, seconds-t.previous[id])
		t.previous[id] = max(t.previous[id], seconds)
		t.cpu += delta
		if id.pid != root {
			t.childCPU += delta
		}
	}
	if rss > 0 {
		t.peak = max(t.peak, rss)
		t.samples++
	}
}

func (t *Tree) Sample(roots ...int) {
	if len(roots) == 0 {
		return
	}
	children := childPIDs()
	now := make(map[identity]float64)
	seen := make(map[int32]bool)
	var rss uint64
	var visit func(int32, int64)
	visit = func(pid int32, parentBorn int64) {
		if seen[pid] {
			return
		}
		seen[pid] = true
		p := &process.Process{Pid: pid}
		born, err := p.CreateTime()
		if err != nil || born < parentBorn {
			return
		}
		if m, err := p.MemoryInfo(); err == nil {
			rss += m.RSS
		}
		if c, err := p.Times(); err == nil {
			now[identity{pid, born}] = c.User + c.System
		}
		for _, child := range children[pid] {
			visit(child, born)
		}
	}
	for _, pid := range roots {
		visit(int32(pid), 0)
	}
	t.observe(rss, now, int32(roots[0]))
}

func (t *Tree) Usage() protocol.RunUsage {
	u := protocol.RunUsage{CPUSeconds: t.cpu, Samples: t.samples}
	if t.samples > 0 {
		mb := float64(t.peak) / (1 << 20)
		u.PeakRSSMB = &mb
	}
	return u
}

// Watch takes a first sample immediately. The caller invokes the returned
// function once, after Wait, to collect the result.
func Watch(pid int) func(*os.ProcessState) protocol.RunUsage {
	stop := make(chan struct{})
	done := make(chan Tree, 1)
	go func() {
		var t Tree
		ticker := time.NewTicker(Interval)
		defer ticker.Stop()
		for {
			t.Sample(pid)
			select {
			case <-stop:
				done <- t
				return
			case <-ticker.C:
			}
		}
	}()
	return func(state *os.ProcessState) protocol.RunUsage {
		close(stop)
		t := <-done
		u := t.Usage()
		// Unix wait accounting can include descendants the process waited
		// for. Do not add those CPU seconds to the same sampled children.
		waited := (state.UserTime() + state.SystemTime()).Seconds()
		if runtime.GOOS == "windows" {
			// Windows reports only the root. Retain the sampled children.
			u.CPUSeconds = waited + t.childCPU
		} else {
			u.CPUSeconds = max(waited, u.CPUSeconds)
		}
		return u
	}
}
