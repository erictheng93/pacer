package broker

import (
	"math"
	"time"

	"github.com/erictheng93/pacer/internal/config"
	"github.com/erictheng93/pacer/internal/protocol"
)

// metrics is what the estimator needs to know about the machine right now.
type metrics struct {
	valid        bool
	logicalCores int
	cpuEMA       float64
	totalRAMMB   float64
	availRAMMB   float64 // the lower of the current value and the EMA
	diskFreeMB   float64
	brake        bool
}

type estimate struct {
	cpuFree, ramFree float64
	typeHeld         int // slots of this task type already leased
	maxSafe          int
	recommended      int
	factor           protocol.LimitingFactor
}

func ramReserveMB(cfg config.Config, totalRAMMB float64) float64 {
	return min(cfg.Reserve.RAMMB, totalRAMMB*0.2)
}

func slots(free, cost float64) int {
	// The epsilon absorbs float error; the cap keeps the int conversion defined.
	return int(min(math.Floor(max(0, free)/cost+1e-9), math.MaxInt32))
}

// emptyMachineSlots is how many slots would fit with no leases and no other load.
func emptyMachineSlots(cfg config.Config, m metrics, p config.Profile) int {
	cpu := float64(m.logicalCores) * (1 - cfg.Reserve.CPUPct/100)
	return min(slots(cpu, p.CPUCores), slots(m.totalRAMMB-ramReserveMB(cfg, m.totalRAMMB), p.RAMMB))
}

// estimateSlots implements IMPLEMENTATION.md sections 4.3 and 4.4. It is pure:
// the same inputs always give the same answer.
func estimateSlots(cfg config.Config, m metrics, leases []*lease, taskType string, now time.Time) estimate {
	var e estimate
	var cpuCost, ramCost, cpuPending, ramPending float64
	for _, l := range leases {
		p := cfg.Profiles[l.taskType]
		ramp := now.Sub(l.createdAt).Seconds() / float64(cfg.LeaseRampSeconds)
		pending := 1 - min(1, max(0, ramp))
		c, r := float64(l.count)*p.CPUCores, float64(l.count)*p.RAMMB
		cpuCost += c
		ramCost += r
		cpuPending += c * pending
		ramPending += r * pending
		if l.taskType == taskType {
			e.typeHeld += l.count
		}
	}

	// Ledger: leased cost never exceeds the machine, even if leases sit idle.
	// Measured: other programs' use, plus leased cost not yet visible in it.
	cores := float64(m.logicalCores)
	cpuUsable := cores * (1 - cfg.Reserve.CPUPct/100)
	e.cpuFree = max(0, min(cpuUsable-cpuCost, cpuUsable-cores*m.cpuEMA/100-cpuPending))
	ramReserve := ramReserveMB(cfg, m.totalRAMMB)
	e.ramFree = max(0, min(m.totalRAMMB-ramReserve-ramCost, m.availRAMMB-ramReserve-ramPending))

	p := cfg.Profiles[taskType]
	switch {
	case !m.valid:
		e.factor = protocol.FactorMetricsUnavailable
		return e
	case m.brake:
		e.factor = protocol.FactorCPUBrake
		return e
	case emptyMachineSlots(cfg, m, p) < 1:
		e.factor = protocol.FactorCapacity
		return e
	case m.diskFreeMB < cfg.Reserve.DiskFreeMB:
		e.factor = protocol.FactorDisk
		return e
	}

	cpuSlots, ramSlots := slots(e.cpuFree, p.CPUCores), slots(e.ramFree, p.RAMMB)
	e.maxSafe = min(cpuSlots, ramSlots)
	if p.MaxConcurrency > 0 {
		e.maxSafe = min(e.maxSafe, max(0, p.MaxConcurrency-e.typeHeld))
	}
	switch e.maxSafe {
	case ramSlots:
		e.factor = protocol.FactorRAM
	case cpuSlots:
		e.factor = protocol.FactorCPU
	default:
		e.factor = protocol.FactorProfileCap
	}
	if e.maxSafe > 0 {
		e.recommended = max(1, e.maxSafe*3/4)
	}
	return e
}
