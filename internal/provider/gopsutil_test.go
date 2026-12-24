package provider

import (
	"path/filepath"
	"testing"
	"time"
)

func TestGopsutilReadsThisMachine(t *testing.T) {
	g, err := NewGopsutil(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.Snapshot(t.Context()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	s, err := g.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if s.LogicalCores < 1 || s.CPUPercent < 0 || s.CPUPercent > 100 || s.TotalRAMMB < 256 ||
		s.AvailRAMMB <= 0 || s.AvailRAMMB > s.TotalRAMMB || s.DiskFreeMB <= 0 || time.Since(s.At) > time.Minute {
		t.Fatalf("implausible snapshot: %+v", s)
	}
	t.Logf("%+v", s)
}

func TestGopsutilFailsOnMissingDiskPath(t *testing.T) {
	g, err := NewGopsutil([]string{filepath.Join(t.TempDir(), "missing")})
	if err != nil {
		t.Fatal(err)
	}
	if s, err := g.Snapshot(t.Context()); err == nil {
		t.Fatalf("want error, got %+v", s)
	}
}
