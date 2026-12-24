// Package daemon is the shared local process that owns the broker, and the
// client that finds or starts it.
package daemon

import (
	"context"

	"github.com/erictheng93/pacer/internal/provider"
)

type Options struct {
	Dir      string // state directory
	Version  string
	Provider provider.MetricsProvider // nil means the real machine
}

// Serve runs the daemon in the foreground until ctx is done, shutdown is
// requested, or it has been idle too long. It returns nil at once if another
// daemon already holds the lock.
func Serve(ctx context.Context, o Options) error { return errTODO }
