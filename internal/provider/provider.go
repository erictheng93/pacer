// Package provider samples the machine's resources.
package provider

import (
	"context"
	"time"
)

// Snapshot is one sample. Capacities are float64 so that subtracting a reserve
// can go negative instead of wrapping around.
type Snapshot struct {
	At           time.Time
	LogicalCores float64 // a container may be limited to a fraction
	CPUPercent   float64 // whole machine, 0-100
	TotalRAMMB   float64
	AvailRAMMB   float64
	DiskFreeMB   float64 // smallest free space among the watched paths
}

type MetricsProvider interface {
	Snapshot(context.Context) (Snapshot, error)
}
