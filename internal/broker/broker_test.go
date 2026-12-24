package broker

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/erictheng93/pacer/internal/config"
	"github.com/erictheng93/pacer/internal/protocol"
	"github.com/erictheng93/pacer/internal/provider"
)

// fiveCores allows exactly 4 cpu_heavy slots: 5 cores minus the 20% reserve.
var fiveCores = provider.Snapshot{LogicalCores: 5, TotalRAMMB: 65536, AvailRAMMB: 60000, DiskFreeMB: 1e6}

// bubble runs f with virtual time against a warmed broker whose Run loop is active.
func bubble(t *testing.T, s provider.Snapshot, f func(*testing.T, *Broker, *provider.Fake)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		fake := provider.NewFake(s)
		b := New(config.Default(), fake, time.Now)
		if err := b.WarmUp(t.Context()); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); b.Run(ctx) }()
		defer func() { cancel(); <-done }()
		f(t, b, fake)
	})
}

func req(n int) protocol.AcquireRequest {
	return protocol.AcquireRequest{TaskType: "cpu_heavy", RequestedCount: n, Owner: "test"}
}

func acquire(t *testing.T, b *Broker, r protocol.AcquireRequest) protocol.AcquireResponse {
	t.Helper()
	resp, err := b.Acquire(r)
	if err != nil {
		t.Fatal(err)
	}
	if (resp.GrantedCount > 0) != (resp.LeaseID != nil && resp.ExpiresAt != nil) {
		t.Fatalf("lease fields disagree with granted_count: %+v", resp)
	}
	return resp
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	var e *protocol.Error
	if !errors.As(err, &e) || e.Code != code {
		t.Fatalf("want %s, got %v", code, err)
	}
}

func p[T any](v T) *T { return &v }

func TestBudgetMatchesSpecExample(t *testing.T) {
	s := provider.Snapshot{LogicalCores: 10, CPUPercent: 30, TotalRAMMB: 16384, AvailRAMMB: 9216, DiskFreeMB: 1e6}
	bubble(t, s, func(t *testing.T, b *Broker, _ *provider.Fake) {
		acquire(t, b, protocol.AcquireRequest{TaskType: "agent_spawn", RequestedCount: 1, Owner: "x"})
		time.Sleep(20 * time.Second)
		got, err := b.Budget("cpu_heavy")
		want := protocol.Budget{TaskType: "cpu_heavy", RecommendedConcurrency: 3, MaxSafeConcurrency: 5, LimitingFactor: "cpu", ActiveLeasesCount: 1,
			Reason: "cpu: 5.0 of 10.0 cores free; ram: 7168 MB free (after reserves and 1 active lease)"}
		if err != nil || got != want {
			t.Fatalf("got %+v %v", got, err)
		}
		_, err = b.Budget("nope")
		wantCode(t, err, protocol.CodeInvalidArgument)
	})
}

func TestAcquirePartialAndStrict(t *testing.T) {
	bubble(t, fiveCores, func(t *testing.T, b *Broker, _ *provider.Fake) {
		if r := acquire(t, b, req(3)); r.GrantedCount != 3 || r.Partial || r.Throttle || r.TTLSeconds != 60 {
			t.Fatalf("%+v", r)
		}
		strict := req(2)
		strict.AllowPartial = p(false)
		if r := acquire(t, b, strict); r.GrantedCount != 0 || r.Partial || !r.Throttle || r.RetryAfterMS != 5000 {
			t.Fatalf("strict: %+v", r)
		}
		if r := acquire(t, b, req(2)); r.GrantedCount != 1 || !r.Partial || r.Throttle || r.RetryAfterMS != 0 {
			t.Fatalf("partial: %+v", r)
		}
		if r := acquire(t, b, req(1)); r.GrantedCount != 0 || !r.Throttle || r.RetryAfterMS != 5000 || r.LimitingFactor != "cpu" {
			t.Fatalf("full: %+v", r)
		}
	})
}

func TestAcquireBeyondCapacityFailsPermanently(t *testing.T) {
	bubble(t, fiveCores, func(t *testing.T, b *Broker, _ *provider.Fake) {
		r := req(5)
		r.AllowPartial = p(false)
		_, err := b.Acquire(r)
		wantCode(t, err, protocol.CodeProfileExceedsCapacity)
		r.TaskType, r.RequestedCount = "io_heavy", 7 // cap is 6
		_, err = b.Acquire(r)
		wantCode(t, err, protocol.CodeProfileExceedsCapacity)
	})
}

func TestAcquireValidation(t *testing.T) {
	bubble(t, fiveCores, func(t *testing.T, b *Broker, _ *provider.Fake) {
		long := string(make([]byte, 129))
		for name, change := range map[string]func(*protocol.AcquireRequest){
			"task":      func(r *protocol.AcquireRequest) { r.TaskType = "nope" },
			"zero":      func(r *protocol.AcquireRequest) { r.RequestedCount = 0 },
			"257":       func(r *protocol.AcquireRequest) { r.RequestedCount = 257 },
			"no owner":  func(r *protocol.AcquireRequest) { r.Owner = "" },
			"owner":     func(r *protocol.AcquireRequest) { r.Owner = long },
			"key":       func(r *protocol.AcquireRequest) { r.IdempotencyKey = long },
			"ttl zero":  func(r *protocol.AcquireRequest) { r.TTLSeconds = p(0) },
			"ttl short": func(r *protocol.AcquireRequest) { r.TTLSeconds = p(9) },
			"ttl long":  func(r *protocol.AcquireRequest) { r.TTLSeconds = p(3601) },
		} {
			r := req(1)
			change(&r)
			if _, err := b.Acquire(r); err == nil {
				t.Errorf("%s: accepted", name)
			} else {
				wantCode(t, err, protocol.CodeInvalidArgument)
			}
		}
		if n := len(b.List().Leases); n != 0 {
			t.Fatalf("%d leases after rejected requests", n)
		}
	})
}

// A12: an idle lease past its ramp must keep its slots.
func TestIdleLeaseIsNotOversoldAfterRamp(t *testing.T) {
	bubble(t, fiveCores, func(t *testing.T, b *Broker, _ *provider.Fake) {
		if r := acquire(t, b, req(4)); r.GrantedCount != 4 {
			t.Fatalf("%+v", r)
		}
		for range 50 {
			time.Sleep(time.Second)
			if r := acquire(t, b, req(1)); r.GrantedCount != 0 {
				t.Fatalf("oversold: %+v", r)
			}
		}
	})
}

func TestLeaseExpiresAndRenews(t *testing.T) {
	bubble(t, fiveCores, func(t *testing.T, b *Broker, _ *provider.Fake) {
		id := *acquire(t, b, req(4)).LeaseID
		time.Sleep(50 * time.Second)
		if r, err := b.Renew(id, nil); err != nil || r.TTLSeconds != 60 || r.GrantedCount != 4 || time.Until(r.ExpiresAt) != time.Minute {
			t.Fatalf("%+v %v", r, err)
		}
		time.Sleep(59 * time.Second)
		if r, err := b.Renew(id, p(100)); err != nil || r.TTLSeconds != 100 {
			t.Fatalf("%+v %v", r, err)
		}
		time.Sleep(99 * time.Second)
		if r, err := b.Renew(id, nil); err != nil || r.TTLSeconds != 100 {
			t.Fatalf("a new TTL should stick: %+v %v", r, err)
		}
		_, err := b.Renew(id, p(5))
		wantCode(t, err, protocol.CodeInvalidArgument)
		time.Sleep(100 * time.Second)
		_, err = b.Renew(id, nil)
		wantCode(t, err, protocol.CodeLeaseNotFound)
		if r := acquire(t, b, req(4)); r.GrantedCount != 4 {
			t.Fatalf("slots not returned: %+v", r)
		}
	})
}

// The background sweep must work without any request touching the broker.
func TestRunSweepsExpiredLeases(t *testing.T) {
	bubble(t, fiveCores, func(t *testing.T, b *Broker, _ *provider.Fake) {
		if r := acquire(t, b, req(1)); r.GrantedCount != 1 {
			t.Fatalf("%+v", r)
		}
		time.Sleep(62 * time.Second)
		b.mu.Lock()
		defer b.mu.Unlock()
		if len(b.leases) != 0 {
			t.Fatal("expired lease still in the table 2 s after its TTL")
		}
	})
}

func TestReleaseIsIdempotent(t *testing.T) {
	bubble(t, fiveCores, func(t *testing.T, b *Broker, _ *provider.Fake) {
		id := *acquire(t, b, req(4)).LeaseID
		if !b.Release(id).Released || b.Release(id).Released {
			t.Fatal("want true then false")
		}
		if r := acquire(t, b, req(4)); r.GrantedCount != 4 {
			t.Fatalf("%+v", r)
		}
	})
}

func TestIdempotencyKey(t *testing.T) {
	bubble(t, fiveCores, func(t *testing.T, b *Broker, _ *provider.Fake) {
		r := req(2)
		r.IdempotencyKey = "k"
		first := acquire(t, b, r)
		time.Sleep(10 * time.Second)
		if _, err := b.Renew(*first.LeaseID, p(90)); err != nil {
			t.Fatal(err)
		}
		again := acquire(t, b, r)
		if *again.LeaseID != *first.LeaseID || again.GrantedCount != 2 || again.TTLSeconds != 90 || time.Until(*again.ExpiresAt) != 90*time.Second {
			t.Fatalf("%+v", again)
		}
		other := r
		other.RequestedCount = 1
		_, err := b.Acquire(other)
		wantCode(t, err, protocol.CodeIdempotencyKeyConflict)
		b.Release(*first.LeaseID)
		if fresh := acquire(t, b, r); *fresh.LeaseID == *first.LeaseID {
			t.Fatal("a released lease's key must be reusable")
		}
	})
}

func TestListAndStatus(t *testing.T) {
	bubble(t, fiveCores, func(t *testing.T, b *Broker, _ *provider.Fake) {
		if l := b.List().Leases; l == nil || len(l) != 0 {
			t.Fatalf("empty list must encode as [], got %#v", l)
		}
		id := *acquire(t, b, req(1)).LeaseID
		time.Sleep(5 * time.Second)
		id2 := *acquire(t, b, req(2)).LeaseID
		l := b.List().Leases
		want := protocol.LeaseInfo{LeaseID: id, Owner: "test", TaskType: "cpu_heavy", GrantedCount: 1, AgeSeconds: 5, RemainingTTLSeconds: 55}
		if len(l) != 2 || l[0] != want || l[1].LeaseID != id2 {
			t.Fatalf("%+v", l)
		}
		s := b.Status()
		if s.LogicalCores != 5 || s.ActiveLeasesCount != 2 || s.EffectiveReserveRAMMB != 2048 || s.AvailRAMCurrentMB != 60000 || s.SampleAgeMS > 1000 {
			t.Fatalf("%+v", s)
		}
	})
}

func TestBrakeStopsGrantsButNotRenewals(t *testing.T) {
	bubble(t, fiveCores, func(t *testing.T, b *Broker, f *provider.Fake) {
		id := *acquire(t, b, req(1)).LeaseID
		hot := fiveCores
		hot.CPUPercent = 100
		f.Set(hot, nil)
		time.Sleep(6 * time.Second)
		if r := acquire(t, b, req(1)); r.GrantedCount != 0 || r.LimitingFactor != "cpu_brake" {
			t.Fatalf("%+v", r)
		}
		if _, err := b.Renew(id, nil); err != nil {
			t.Fatal(err)
		}
	})
}

func TestFailedSamplingStopsGrantsThenRecovers(t *testing.T) {
	bubble(t, fiveCores, func(t *testing.T, b *Broker, f *provider.Fake) {
		f.Set(fiveCores, errors.New("boom"))
		time.Sleep(5 * time.Second)
		if r := acquire(t, b, req(1)); r.GrantedCount != 1 {
			t.Fatalf("a short outage should be tolerated: %+v", r)
		}
		time.Sleep(7 * time.Second)
		if r := acquire(t, b, req(1)); r.GrantedCount != 0 || r.LimitingFactor != "metrics_unavailable" || r.RetryAfterMS != 5000 {
			t.Fatalf("%+v", r)
		}
		f.Set(fiveCores, nil)
		time.Sleep(4 * time.Second)
		if r := acquire(t, b, req(1)); r.GrantedCount != 1 {
			t.Fatalf("no recovery: %+v", r)
		}
	})
}

func TestWarmUpFailsWhenProviderIsBroken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := provider.NewFake(fiveCores)
		f.Set(fiveCores, errors.New("boom"))
		if err := New(config.Default(), f, time.Now).WarmUp(t.Context()); err == nil {
			t.Fatal("want error")
		}
	})
}

func TestConcurrentAcquireNeverOversells(t *testing.T) {
	b := New(config.Default(), provider.NewFake(fiveCores), time.Now)
	first := fiveCores
	first.At = time.Now()
	b.sampler.warm([]provider.Snapshot{first})
	var wg sync.WaitGroup
	var mu sync.Mutex
	total := 0
	for range 200 {
		wg.Go(func() {
			r, err := b.Acquire(req(1))
			if err != nil {
				t.Error(err)
			}
			b.Budget("cpu_heavy")
			b.List()
			mu.Lock()
			total += r.GrantedCount
			mu.Unlock()
		})
	}
	wg.Wait()
	if total != 4 {
		t.Fatalf("granted %d, want exactly 4", total)
	}
}

type providerFunc func() provider.Snapshot

func (f providerFunc) Snapshot(context.Context) (provider.Snapshot, error) { return f(), nil }

// The first CPU reading covers an arbitrary interval, so it must not count.
func TestWarmUpDiscardsFirstReading(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		b := New(config.Default(), providerFunc(func() provider.Snapshot {
			s := fiveCores
			s.At = time.Now()
			if calls++; calls == 1 {
				s.CPUPercent = 100
			}
			return s
		}), time.Now)
		if err := b.WarmUp(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := b.Status().CPUEMAPct; got != 0 {
			t.Fatalf("EMA %v includes the first reading", got)
		}
	})
}
