package provider

import (
	"context"
	"sync"
	"time"
)

// Fake is a MetricsProvider for tests. It is safe for concurrent use.
type Fake struct {
	mu   sync.Mutex
	snap Snapshot
	err  error
}

func NewFake(s Snapshot) *Fake { return &Fake{snap: s} }

// Set replaces the result of later samples. At is stamped on each sample.
func (f *Fake) Set(s Snapshot, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.snap, f.err = s, err
}

func (f *Fake) Snapshot(context.Context) (Snapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.snap
	s.At = time.Now()
	return s, f.err
}
