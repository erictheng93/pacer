// Package broker decides how many slots may run and tracks who holds them.
package broker

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/erictheng93/pacer/internal/config"
	"github.com/erictheng93/pacer/internal/protocol"
	"github.com/erictheng93/pacer/internal/provider"
)

const (
	sampleInterval = time.Second
	warmUpInterval = 200 * time.Millisecond
	warmUpSamples  = 5
	warmUpAttempts = 15

	minTTLSeconds = 10
	maxCount      = 256
	maxTextLen    = 128
	retryAfterMS  = 5000
)

// Broker is safe for concurrent use. One mutex covers both the metrics and the
// lease table, so checking and granting are a single step.
type Broker struct {
	cfg      config.Config
	provider provider.MetricsProvider
	now      func() time.Time

	// Record, if set before use, gets every usage event. It runs under mu.
	Record func(protocol.Event)

	mu      sync.Mutex
	sampler sampler
	leases  map[string]*lease
	waits   map[waitKey]wait
}

func New(cfg config.Config, p provider.MetricsProvider, now func() time.Time) *Broker {
	return &Broker{cfg: cfg, provider: p, now: now, sampler: sampler{cfg: cfg}, leases: map[string]*lease{}, waits: map[waitKey]wait{}}
}

// WarmUp collects the initial samples. No slots are granted until it succeeds.
// It must not run at the same time as Run.
func (b *Broker) WarmUp(ctx context.Context) error {
	// The first CPU reading only sets the baseline for the next one.
	_, err := b.provider.Snapshot(ctx)
	var samples []provider.Snapshot
	for range warmUpAttempts {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(warmUpInterval):
		}
		var s provider.Snapshot
		if s, err = b.provider.Snapshot(ctx); err != nil {
			continue
		}
		if samples = append(samples, s); len(samples) == warmUpSamples {
			b.mu.Lock()
			defer b.mu.Unlock()
			b.sampler.warm(samples)
			return nil
		}
	}
	return fmt.Errorf("warm-up got %d of %d samples: %w", len(samples), warmUpSamples, err)
}

// Run samples and sweeps expired leases every second until ctx is done.
func (b *Broker) Run(ctx context.Context) {
	// Sweeping has its own goroutine so that a slow sample cannot delay it.
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Go(func() {
		every(ctx, func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			b.purge(b.now())
		})
	})
	every(ctx, func() { b.sample(ctx) })
}

func every(ctx context.Context, f func()) {
	t := time.NewTicker(sampleInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			f()
		}
	}
}

func (b *Broker) sample(ctx context.Context) {
	s, err := b.provider.Snapshot(ctx) // outside the lock: this can be slow
	if err == nil {
		b.mu.Lock()
		ok := b.sampler.observe(s)
		for _, l := range b.leases {
			l.lowestRAM = min(l.lowestRAM, s.AvailRAMMB)
		}
		b.mu.Unlock()
		if ok {
			return
		}
		err = b.WarmUp(ctx)
	}
	if err != nil && ctx.Err() == nil {
		slog.Error("sampling failed", "error", err)
	}
}

// purge drops expired leases and waits. Callers hold b.mu.
func (b *Broker) purge(now time.Time) {
	for id, l := range b.leases {
		if !now.Before(l.expiresAt) {
			delete(b.leases, id)
			b.recordEnd(l.expiresAt, l, protocol.EndExpired)
		}
	}
	b.recordGivenUp(now)
}

// active returns unexpired leases, oldest first. Callers hold b.mu.
func (b *Broker) active(now time.Time) []*lease {
	b.purge(now)
	ls := make([]*lease, 0, len(b.leases))
	for _, l := range b.leases {
		ls = append(ls, l)
	}
	slices.SortFunc(ls, func(x, y *lease) int {
		return cmp.Or(x.createdAt.Compare(y.createdAt), strings.Compare(x.id, y.id))
	})
	return ls
}

func invalid(format string, a ...any) error {
	return &protocol.Error{Code: protocol.CodeInvalidArgument, Message: fmt.Sprintf(format, a...)}
}

// CheckTaskType returns an error if no profile has this name.
func (b *Broker) CheckTaskType(t string) error {
	if _, ok := b.cfg.Profiles[t]; !ok {
		return invalid("unknown task_type %q, want one of: %s", t, strings.Join(b.cfg.ProfileNames(), ", "))
	}
	return nil
}

func (b *Broker) checkTTL(ttl int) error {
	if ttl < minTTLSeconds || ttl > b.cfg.MaxLeaseTTLSeconds {
		return invalid("ttl_seconds must be between %d and %d", minTTLSeconds, b.cfg.MaxLeaseTTLSeconds)
	}
	return nil
}

// Budget reports what could be granted now. It reserves nothing.
func (b *Broker) Budget(taskType string) (protocol.Budget, error) {
	if err := b.CheckTaskType(taskType); err != nil {
		return protocol.Budget{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	leases := b.active(now)
	m := b.sampler.metrics(now)
	e := estimateSlots(b.cfg, m, leases, taskType, now)
	r := protocol.Budget{
		TaskType:               taskType,
		RecommendedConcurrency: e.recommended,
		MaxSafeConcurrency:     e.maxSafe,
		Throttle:               e.maxSafe == 0,
		LimitingFactor:         e.factor,
		ActiveLeasesCount:      len(leases),
		Reason:                 b.reason(e, m, taskType, len(leases)),
	}
	if r.Throttle && e.factor != protocol.FactorCapacity {
		r.RetryAfterMS = retryAfterMS
	}
	return r, nil
}

func (b *Broker) reason(e estimate, m metrics, taskType string, leases int) string {
	plural := "s"
	if leases == 1 {
		plural = ""
	}
	free := fmt.Sprintf("cpu: %.1f of %.1f cores free; ram: %.0f MB free (after reserves and %d active lease%s)",
		e.cpuFree, m.logicalCores, e.ramFree, leases, plural)
	switch e.factor {
	case protocol.FactorMetricsUnavailable:
		return "no recent resource sample; granting is paused"
	case protocol.FactorCPUBrake:
		return "cpu brake is on after sustained high load; " + free
	case protocol.FactorCapacity:
		return fmt.Sprintf("one %s slot needs more than this machine can offer", taskType)
	case protocol.FactorDisk:
		return fmt.Sprintf("disk: %.0f MB free, below the %.0f MB reserve; %s", m.diskFreeMB, b.cfg.Reserve.DiskFreeMB, free)
	case protocol.FactorProfileCap:
		return fmt.Sprintf("%s: %d of %d slots in use; %s", taskType, e.typeHeld, b.cfg.Profiles[taskType].MaxConcurrency, free)
	}
	return free
}

// Acquire grants slots atomically. Too few free slots is a normal response with
// GrantedCount 0; an error means the request itself can never succeed as sent.
func (b *Broker) Acquire(r protocol.AcquireRequest) (protocol.AcquireResponse, error) {
	var none protocol.AcquireResponse
	want := params{taskType: r.TaskType, count: r.RequestedCount, owner: r.Owner, ttl: b.cfg.DefaultLeaseTTLSeconds, allowPartial: true}
	if r.TTLSeconds != nil {
		want.ttl = *r.TTLSeconds
	}
	if r.AllowPartial != nil {
		want.allowPartial = *r.AllowPartial
	}
	if err := b.CheckTaskType(want.taskType); err != nil {
		return none, err
	}
	if err := b.checkTTL(want.ttl); err != nil {
		return none, err
	}
	if want.count < 1 || want.count > maxCount {
		return none, invalid("requested_count must be between 1 and %d", maxCount)
	}
	if n := utf8.RuneCountInString(want.owner); n < 1 || n > maxTextLen {
		return none, invalid("owner must be 1 to %d characters", maxTextLen)
	}
	if utf8.RuneCountInString(r.IdempotencyKey) > maxTextLen {
		return none, invalid("idempotency_key must be at most %d characters", maxTextLen)
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	leases := b.active(now)

	if r.IdempotencyKey != "" {
		for _, l := range leases {
			if l.key != r.IdempotencyKey {
				continue
			}
			if l.params != want {
				return none, &protocol.Error{Code: protocol.CodeIdempotencyKeyConflict,
					Message: "idempotency_key belongs to an active lease with different parameters"}
			}
			resp, exp := l.resp, l.expiresAt.UTC()
			resp.TTLSeconds, resp.ExpiresAt = l.ttl, &exp
			return resp, nil
		}
	}

	need := 1
	if !want.allowPartial {
		need = want.count
	}
	m := b.sampler.metrics(now)
	if m.valid {
		p := b.cfg.Profiles[want.taskType]
		most := emptyMachineSlots(b.cfg, m, p)
		if p.MaxConcurrency > 0 {
			most = min(most, p.MaxConcurrency)
		}
		if need > most {
			return none, &protocol.Error{Code: protocol.CodeProfileExceedsCapacity,
				Message: fmt.Sprintf("needs %d %s slots, but this machine can never offer more than %d", need, want.taskType, most)}
		}
	}

	e := estimateSlots(b.cfg, m, leases, want.taskType, now)
	resp := protocol.AcquireResponse{
		TaskType:       want.taskType,
		Owner:          want.owner,
		RequestedCount: want.count,
		TTLSeconds:     want.ttl,
		LimitingFactor: e.factor,
	}
	if e.maxSafe < need {
		resp.Throttle = true
		resp.RetryAfterMS = retryAfterMS
		resp.Reason = b.reason(e, m, want.taskType, len(leases))
		b.recordRefusal(now, want, e.factor)
		return resp, nil
	}

	id, exp := newLeaseID(), now.Add(time.Duration(want.ttl)*time.Second)
	expUTC := exp.UTC()
	resp.LeaseID, resp.ExpiresAt = &id, &expUTC
	resp.GrantedCount = min(want.count, e.maxSafe)
	resp.Partial = resp.GrantedCount < want.count
	resp.Reason = fmt.Sprintf("granted %d of %d requested", resp.GrantedCount, want.count)
	l := &lease{
		id: id, owner: want.owner, taskType: want.taskType, count: resp.GrantedCount, ttl: want.ttl,
		createdAt: now, expiresAt: exp, key: r.IdempotencyKey, params: want, resp: resp,
		lowestRAM: b.sampler.latest.AvailRAMMB,
	}
	b.leases[id] = l
	b.recordGrant(l, e.factor)
	return resp, nil
}

// Renew restarts the TTL. A nil ttl keeps the lease's current one.
func (b *Broker) Renew(id string, ttl *int) (protocol.RenewResponse, error) {
	if ttl != nil {
		if err := b.checkTTL(*ttl); err != nil {
			return protocol.RenewResponse{}, err
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	b.purge(now)
	l, ok := b.leases[id]
	if !ok {
		return protocol.RenewResponse{}, &protocol.Error{Code: protocol.CodeLeaseNotFound, Message: "lease does not exist or has expired"}
	}
	if ttl != nil {
		l.ttl = *ttl
	}
	l.expiresAt = now.Add(time.Duration(l.ttl) * time.Second)
	return protocol.RenewResponse{LeaseID: id, GrantedCount: l.count, TTLSeconds: l.ttl, ExpiresAt: l.expiresAt.UTC()}, nil
}

// Release is idempotent: an unknown lease is not an error.
func (b *Broker) Release(id string) protocol.ReleaseResponse {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	b.purge(now)
	l, ok := b.leases[id]
	if ok {
		delete(b.leases, id)
		b.recordEnd(now, l, protocol.EndReleased)
	}
	return protocol.ReleaseResponse{LeaseID: id, Released: ok}
}

func (b *Broker) List() protocol.LeaseList {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	infos := []protocol.LeaseInfo{} // encodes as [], not null
	for _, l := range b.active(now) {
		infos = append(infos, protocol.LeaseInfo{
			LeaseID: l.id, Owner: l.owner, TaskType: l.taskType, GrantedCount: l.count,
			AgeSeconds:          int(now.Sub(l.createdAt).Seconds()),
			RemainingTTLSeconds: int(math.Ceil(l.expiresAt.Sub(now).Seconds())),
		})
	}
	return protocol.LeaseList{Leases: infos}
}

func (b *Broker) Status() protocol.Status {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	s := &b.sampler
	return protocol.Status{
		LogicalCores:          s.latest.LogicalCores,
		CPUCurrentPct:         s.latest.CPUPercent,
		CPUEMAPct:             s.cpuEMA,
		TotalRAMMB:            s.latest.TotalRAMMB,
		AvailRAMCurrentMB:     s.latest.AvailRAMMB,
		AvailRAMEMAMB:         s.ramEMA,
		EffectiveReserveRAMMB: ramReserveMB(b.cfg, s.latest.TotalRAMMB),
		DiskFreeMB:            s.latest.DiskFreeMB,
		SampleAgeMS:           elapsed(s.latest.At, now).Milliseconds(),
		CPUBrakeActive:        s.brake,
		ActiveLeasesCount:     len(b.active(now)),
	}
}
