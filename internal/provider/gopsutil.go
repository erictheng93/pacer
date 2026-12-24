package provider

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/mem"
)

const mb = 1 << 20

// Gopsutil samples the real machine.
type Gopsutil struct {
	cores     int
	diskPaths []string
	cgroup    *cgroup
}

// NewGopsutil watches the given paths, or the home directory if there are none.
func NewGopsutil(diskPaths []string) (*Gopsutil, error) {
	if len(diskPaths) == 0 {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		diskPaths = []string{home}
	}
	cores, err := cpu.Counts(true)
	if err != nil {
		return nil, fmt.Errorf("count CPUs: %w", err)
	}
	if cores < 1 {
		return nil, errors.New("count CPUs: got none")
	}
	return &Gopsutil{cores: cores, diskPaths: diskPaths, cgroup: newCgroup("/")}, nil
}

// Snapshot reports CPU use since the previous call, so the first result covers
// an arbitrary interval and callers must discard it.
func (g *Gopsutil) Snapshot(ctx context.Context) (Snapshot, error) {
	pct, err := cpu.PercentWithContext(ctx, 0, false)
	if err != nil {
		return Snapshot{}, fmt.Errorf("cpu: %w", err)
	}
	if len(pct) != 1 {
		return Snapshot{}, fmt.Errorf("cpu: got %d readings, want 1", len(pct))
	}
	vm, err := mem.VirtualMemoryWithContext(ctx)
	if err != nil {
		return Snapshot{}, fmt.Errorf("memory: %w", err)
	}
	s := Snapshot{
		LogicalCores: float64(g.cores),
		CPUPercent:   pct[0],
		TotalRAMMB:   float64(vm.Total) / mb,
		AvailRAMMB:   float64(vm.Available) / mb,
	}
	for i, path := range g.diskPaths {
		u, err := disk.UsageWithContext(ctx, path)
		if err != nil {
			return Snapshot{}, fmt.Errorf("disk %s: %w", path, err)
		}
		if free := float64(u.Free) / mb; i == 0 || free < s.DiskFreeMB {
			s.DiskFreeMB = free
		}
	}
	s.At = time.Now()
	if err := g.cgroup.limit(&s); err != nil {
		return Snapshot{}, fmt.Errorf("cgroup: %w", err)
	}
	return s, nil
}
