package provider

import (
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// cgroupFiles writes files below a fake filesystem root.
func cgroupFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// host is a machine with 24 cores, 25% busy, and 6000 of 8000 MB available.
func host(at time.Time) Snapshot {
	return Snapshot{At: at, LogicalCores: 24, CPUPercent: 25, TotalRAMMB: 8000, AvailRAMMB: 6000, DiskFreeMB: 1}
}

func wantSnapshot(t *testing.T, got Snapshot, cores, pct, total, avail float64) {
	t.Helper()
	for _, v := range [][2]float64{{got.LogicalCores, cores}, {got.CPUPercent, pct}, {got.TotalRAMMB, total}, {got.AvailRAMMB, avail}} {
		if math.Abs(v[0]-v[1]) > 1e-6 {
			t.Errorf("got %+v, want %v cores %v%% busy, %v of %v MB", got, cores, pct, avail, total)
			return
		}
	}
}

func TestCgroupLimits(t *testing.T) {
	const self, dir = "proc/self/cgroup", "sys/fs/cgroup/"
	limited := map[string]string{
		self: "0::/\n", dir + "cpu.max": "150000 100000\n", dir + "cpu.stat": "usage_usec 1000000\nuser_usec 5\n",
		dir + "memory.max": "1073741824\n", dir + "memory.current": "536870912\n",
		dir + "memory.stat": "anon 1\ninactive_file 104857600\nactive_file 7\n",
	}
	for _, tc := range []struct {
		name                    string
		change                  map[string]string // on top of limited
		used                    string            // cpu.stat one second later
		hostPct                 float64
		cores, pct, total, free float64
	}{
		{"quota idle", nil, "usage_usec 1000000", 25, 1.5, 0, 1024, 612},
		{"quota half used", nil, "usage_usec 1750000", 25, 1.5, 50, 1024, 612},
		{"quota exhausted", nil, "usage_usec 2600000", 25, 1.5, 100, 1024, 612},
		{"host busier than the quota", nil, "usage_usec 1000000", 96.875, 1.5, 50, 1024, 612},
		{"no CPU limit", map[string]string{dir + "cpu.max": "max 100000"}, "usage_usec 9000000", 25, 24, 25, 1024, 612},
		{"no memory limit", map[string]string{dir + "memory.max": "max"}, "usage_usec 1000000", 25, 1.5, 0, 8000, 6000},
		{"limits above the host", map[string]string{dir + "cpu.max": "9900000 100000", dir + "memory.max": "99999999999999"},
			"usage_usec 1000000", 25, 24, 25, 8000, 6000},
		{"over the memory limit", map[string]string{dir + "memory.current": "2073741824"}, "usage_usec 1000000", 25, 1.5, 0, 1024, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, at := t.TempDir(), time.Now()
			cgroupFiles(t, root, limited)
			cgroupFiles(t, root, tc.change)
			c := newCgroup(root)
			first := host(at)
			if err := c.limit(&first); err != nil {
				t.Fatal(err)
			}
			cgroupFiles(t, root, map[string]string{dir + "cpu.stat": tc.used + "\n"})
			s := host(at.Add(time.Second))
			s.CPUPercent = tc.hostPct
			if err := c.limit(&s); err != nil {
				t.Fatal(err)
			}
			wantSnapshot(t, s, tc.cores, tc.pct, tc.total, tc.free)
		})
	}
}

// A parent's limit binds as well, and its other children use it up too.
func TestCgroupParentLimits(t *testing.T) {
	root, at := t.TempDir(), time.Now()
	const child, parent = "sys/fs/cgroup/a/b/", "sys/fs/cgroup/a/"
	cgroupFiles(t, root, map[string]string{
		"proc/self/cgroup": "1:name=systemd:/x\n0::/a/b\n",
		child + "cpu.max":  "200000 100000", child + "cpu.stat": "usage_usec 0",
		parent + "cpu.max": "400000 100000", parent + "cpu.stat": "usage_usec 0",
		child + "memory.max": "max", parent + "memory.max": "1073741824",
		parent + "memory.current": "1048576", parent + "memory.stat": "inactive_file 0",
	})
	c := newCgroup(root)
	s := host(at)
	if err := c.limit(&s); err != nil {
		t.Fatal(err)
	}
	cgroupFiles(t, root, map[string]string{parent + "cpu.stat": "usage_usec 3000000"})
	s = host(at.Add(time.Second))
	if err := c.limit(&s); err != nil {
		t.Fatal(err)
	}
	wantSnapshot(t, s, 2, 50, 1024, 1023) // 1 of the parent's 4 cores is left
}

func TestCgroupWithoutLimitsChangesNothing(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"no cgroups":    nil,
		"version 1":     {"proc/self/cgroup": "4:memory:/docker/x\n", "sys/fs/cgroup/memory.max": "1"},
		"root cgroup":   {"proc/self/cgroup": "0::/\n", "sys/fs/cgroup/cpu.stat": "usage_usec 1"},
		"outside mount": {"proc/self/cgroup": "0::/../../x\n", "memory.max": "1"},
	} {
		root := t.TempDir()
		cgroupFiles(t, root, files)
		s := host(time.Now())
		want := s
		if err := newCgroup(root).limit(&s); err != nil || s != want {
			t.Errorf("%s: %+v, %v", name, s, err)
		}
	}
}

// Ignoring an unreadable limit would hand out the host's resources.
func TestCgroupUnreadableLimitIsAnError(t *testing.T) {
	const dir = "sys/fs/cgroup/"
	for name, files := range map[string]map[string]string{
		"cpu.max":         {dir + "cpu.max": "lots"},
		"cpu.max zero":    {dir + "cpu.max": "1 0"},
		"cpu.stat":        {dir + "cpu.max": "1000 1000"},
		"memory.max":      {dir + "memory.max": ""},
		"memory.current":  {dir + "memory.max": "1000"},
		"memory.stat":     {dir + "memory.max": "1000", dir + "memory.current": "1"},
		"memory.stat key": {dir + "memory.max": "1000", dir + "memory.current": "1", dir + "memory.stat": "anon 1"},
	} {
		root := t.TempDir()
		cgroupFiles(t, root, map[string]string{"proc/self/cgroup": "0::/"})
		cgroupFiles(t, root, files)
		s := host(time.Now())
		if err := newCgroup(root).limit(&s); err == nil {
			t.Errorf("%s: no error, got %+v", name, s)
		}
	}
}
