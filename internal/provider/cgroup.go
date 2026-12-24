package provider

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// cgroup reads the cgroup v2 limits that bind this process. In a container the
// other sources describe the host.
// ponytail: ignores cpuset, memory.high and cgroup v1; add when someone uses them.
type cgroup struct {
	dirs  []string           // this process's cgroup and its visible ancestors
	usage map[string]float64 // CPU seconds used by each limited cgroup at the last sample
	at    time.Time
}

// newCgroup finds none on systems without cgroup v2. root is "/" except in tests.
func newCgroup(root string) *cgroup {
	c := &cgroup{}
	b, _ := os.ReadFile(filepath.Join(root, "proc/self/cgroup"))
	for line := range strings.Lines(string(b)) {
		p, ok := strings.CutPrefix(strings.TrimSpace(line), "0::")
		if !ok {
			continue
		}
		for p = path.Clean("/" + p); ; p = path.Dir(p) {
			c.dirs = append(c.dirs, filepath.Join(root, "sys/fs/cgroup", p))
			if p == "/" {
				break
			}
		}
	}
	return c
}

// limit lowers s to what the cgroups allow. CPUPercent becomes the busy share of
// the lowered core count, whether the cgroup or the host is what is busy.
func (c *cgroup) limit(s *Snapshot) error {
	hostCores := s.LogicalCores
	hostFree := hostCores * (1 - s.CPUPercent/100)
	free := hostFree
	elapsed := s.At.Sub(c.at).Seconds()
	usage := map[string]float64{}
	for _, dir := range c.dirs {
		cores, ok, err := cpuMax(dir)
		if err != nil {
			return err
		}
		if ok {
			usec, err := statValue(dir, "cpu.stat", "usage_usec")
			if err != nil {
				return err
			}
			usage[dir] = usec / 1e6
			used := cores // until there are two readings to compare
			if before, ok := c.usage[dir]; ok && elapsed > 0 {
				used = (usage[dir] - before) / elapsed
			}
			s.LogicalCores = min(s.LogicalCores, cores)
			free = min(free, max(0, cores-used))
		}

		limit, ok, err := memoryMax(dir)
		if err != nil {
			return err
		}
		if ok {
			current, err := number(dir, "memory.current")
			if err != nil {
				return err
			}
			cache, err := statValue(dir, "memory.stat", "inactive_file") // the kernel can drop it
			if err != nil {
				return err
			}
			s.TotalRAMMB = min(s.TotalRAMMB, limit/mb)
			s.AvailRAMMB = min(s.AvailRAMMB, max(0, limit-max(0, current-cache))/mb)
		}
	}
	c.usage, c.at = usage, s.At
	if s.LogicalCores < hostCores || free < hostFree {
		s.CPUPercent = 100 * max(0, 1-free/s.LogicalCores)
	}
	return nil
}

// read returns ok=false for a file that does not exist: there is no such limit.
func read(dir, name string) (content string, ok bool, err error) {
	b, err := os.ReadFile(filepath.Join(dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	return strings.TrimSpace(string(b)), err == nil, err
}

// cpuMax returns the quota in cores. The file holds "<quota|max> <period>".
func cpuMax(dir string) (cores float64, ok bool, err error) {
	s, ok, err := read(dir, "cpu.max")
	if !ok || strings.HasPrefix(s, "max") {
		return 0, false, err
	}
	var quota, period float64
	if _, err := fmt.Sscan(s, &quota, &period); err != nil || quota <= 0 || period <= 0 {
		return 0, false, fmt.Errorf("%s/cpu.max: unexpected content %q", dir, s)
	}
	return quota / period, true, nil
}

func memoryMax(dir string) (bytes float64, ok bool, err error) {
	if s, ok, err := read(dir, "memory.max"); !ok || s == "max" {
		return 0, false, err
	}
	bytes, err = number(dir, "memory.max")
	return bytes, err == nil, err
}

func number(dir, name string) (float64, error) {
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return 0, err
	}
	n, err := strconv.ParseFloat(strings.TrimSpace(string(b)), 64)
	if err != nil {
		return 0, fmt.Errorf("%s/%s: %w", dir, name, err)
	}
	return n, nil
}

// statValue finds "key number" in a file with one such pair per line.
func statValue(dir, name, key string) (float64, error) {
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return 0, err
	}
	for line := range strings.Lines(string(b)) {
		if f := strings.Fields(line); len(f) == 2 && f[0] == key {
			return strconv.ParseFloat(f[1], 64)
		}
	}
	return 0, fmt.Errorf("%s/%s: no %s", dir, name, key)
}
