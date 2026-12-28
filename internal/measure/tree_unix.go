//go:build !windows

package measure

import "github.com/shirou/gopsutil/v4/process"

func childPIDs() map[int32][]int32 {
	pids, _ := process.Pids()
	children := make(map[int32][]int32)
	for _, pid := range pids {
		p := &process.Process{Pid: pid}
		if parent, err := p.Ppid(); err == nil {
			children[parent] = append(children[parent], pid)
		}
	}
	return children
}
