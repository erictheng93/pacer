package broker

import (
	"bytes"
	"errors"
	"log/slog"
	"math/rand/v2"
	"regexp"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/erictheng93/pacer/internal/config"
	"github.com/erictheng93/pacer/internal/protocol"
	"github.com/erictheng93/pacer/internal/provider"
)

// clock drives a broker that has no background loops, so nothing but the call
// under test can sweep leases or refresh metrics.
type clock struct {
	*Broker
	at   time.Time
	snap provider.Snapshot
}

func newClock(cfg config.Config, s provider.Snapshot) *clock {
	c := &clock{at: t0, snap: s}
	c.Broker = New(cfg, nil, func() time.Time { return c.at })
	c.advance(0)
	return c
}

// advance moves time and supplies a fresh, unchanged sample.
func (c *clock) advance(d time.Duration) {
	c.at = c.at.Add(d)
	c.snap.At = c.at
	c.sampler.warm([]provider.Snapshot{c.snap})
}

func TestWarmUpAveragesFiveSamples200msApart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start, calls := time.Now(), 0
		b := New(config.Default(), providerFunc(func() provider.Snapshot {
			s := fiveCores
			s.At = time.Now()
			s.CPUPercent = float64(10 * calls) // discarded, then 10, 20, 30, 40, 50
			calls++
			return s
		}), time.Now)
		if err := b.WarmUp(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := b.Status().CPUEMAPct; !near(got, 30) {
			t.Errorf("EMA starts at %v, want the mean 30", got)
		}
		if d := time.Since(start); d != time.Second {
			t.Errorf("warm-up took %v, want 5 intervals of 200ms", d)
		}
	})
}

// Every operation must drop expired leases itself: the background sweep may be
// up to a second away.
func TestEachOperationSweepsExpiredLeases(t *testing.T) {
	for name, check := range map[string]func(*clock, string) bool{
		"budget": func(c *clock, _ string) bool {
			r, err := c.Budget("cpu_heavy")
			return err == nil && r.MaxSafeConcurrency == 4 && r.ActiveLeasesCount == 0
		},
		"acquire": func(c *clock, _ string) bool {
			r, err := c.Acquire(req(4))
			return err == nil && r.GrantedCount == 4
		},
		"renew": func(c *clock, id string) bool {
			_, err := c.Renew(id, nil)
			var e *protocol.Error
			return errors.As(err, &e) && e.Code == protocol.CodeLeaseNotFound
		},
		"release": func(c *clock, id string) bool { return !c.Release(id).Released },
		"list":    func(c *clock, _ string) bool { return len(c.List().Leases) == 0 },
		"status":  func(c *clock, _ string) bool { return c.Status().ActiveLeasesCount == 0 },
	} {
		t.Run(name, func(t *testing.T) {
			c := newClock(config.Default(), fiveCores)
			id := *acquire(t, c.Broker, req(4)).LeaseID
			c.advance(time.Minute - time.Nanosecond)
			if n := len(c.List().Leases); n != 1 {
				t.Fatalf("lease gone before its TTL ended: %d left", n)
			}
			c.advance(time.Nanosecond) // exactly the TTL
			if !check(c, id) {
				t.Error("an expired lease was still in effect")
			}
		})
	}
}

func TestAcquireAcceptsLimitsInclusively(t *testing.T) {
	long := strings.Repeat("測", 128) // limits count characters, not bytes
	for name, change := range map[string]func(*protocol.AcquireRequest){
		"count 256": func(r *protocol.AcquireRequest) { r.RequestedCount = 256 },
		"owner 128": func(r *protocol.AcquireRequest) { r.Owner = long },
		"key 128":   func(r *protocol.AcquireRequest) { r.IdempotencyKey = long },
		"ttl 10":    func(r *protocol.AcquireRequest) { r.TTLSeconds = p(10) },
		"ttl 3600":  func(r *protocol.AcquireRequest) { r.TTLSeconds = p(3600) },
	} {
		t.Run(name, func(t *testing.T) {
			r := req(1)
			change(&r)
			if got := acquire(t, newClock(config.Default(), fiveCores).Broker, r); got.GrantedCount < 1 {
				t.Fatalf("%+v", got)
			}
		})
	}
}

func TestLeaseID(t *testing.T) {
	c := newClock(config.Default(), fiveCores)
	a, b := *acquire(t, c.Broker, req(1)).LeaseID, *acquire(t, c.Broker, req(1)).LeaseID
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(a) || a == b {
		t.Fatalf("ids %q and %q, want distinct 16-byte hex", a, b)
	}
}

func TestIdempotencyKeyFindsItsOwnLease(t *testing.T) {
	c := newClock(config.Default(), fiveCores)
	r1, r2 := req(1), req(1)
	r1.IdempotencyKey, r2.IdempotencyKey = "k1", "k2"
	acquire(t, c.Broker, req(1)) // no key
	id1, id2 := *acquire(t, c.Broker, r1).LeaseID, *acquire(t, c.Broker, r2).LeaseID
	if id1 == id2 {
		t.Fatal("two keys share a lease")
	}
	if got := *acquire(t, c.Broker, r2).LeaseID; got != id2 {
		t.Errorf("k2 returned %s, want %s", got, id2)
	}
	if n := len(c.List().Leases); n != 3 {
		t.Errorf("%d leases, want 3", n)
	}
}

func TestIdempotencyKeyComparesEveryParameter(t *testing.T) {
	c := newClock(config.Default(), fiveCores)
	r := req(1)
	r.IdempotencyKey = "k"
	id := *acquire(t, c.Broker, r).LeaseID

	same := r // spelling out the defaults is the same request
	same.TTLSeconds, same.AllowPartial = p(60), p(true)
	if got := *acquire(t, c.Broker, same).LeaseID; got != id {
		t.Error("explicit defaults took a second lease")
	}
	for name, change := range map[string]func(*protocol.AcquireRequest){
		"task_type":       func(r *protocol.AcquireRequest) { r.TaskType = "io_heavy" },
		"requested_count": func(r *protocol.AcquireRequest) { r.RequestedCount = 2 },
		"owner":           func(r *protocol.AcquireRequest) { r.Owner = "other" },
		"ttl_seconds":     func(r *protocol.AcquireRequest) { r.TTLSeconds = p(61) },
		"allow_partial":   func(r *protocol.AcquireRequest) { r.AllowPartial = p(false) },
	} {
		q := r
		change(&q)
		if _, err := c.Acquire(q); err == nil {
			t.Errorf("a different %s was accepted", name)
		} else {
			wantCode(t, err, protocol.CodeIdempotencyKeyConflict)
		}
	}
}

func TestThrottledRequestDoesNotBindItsKey(t *testing.T) {
	c := newClock(config.Default(), fiveCores)
	id := *acquire(t, c.Broker, req(4)).LeaseID
	r := req(1)
	r.IdempotencyKey = "k"
	if got := acquire(t, c.Broker, r); got.GrantedCount != 0 {
		t.Fatalf("%+v", got)
	}
	c.Release(id)
	r.RequestedCount = 2
	if got := acquire(t, c.Broker, r); got.GrantedCount != 2 {
		t.Fatalf("%+v", got)
	}
}

// Granting the whole capacity is possible; only one more is permanently impossible.
func TestStrictRequestAtExactCapacity(t *testing.T) {
	cfg := config.Default()
	cfg.Profiles["single"] = config.Profile{CPUCores: 1, RAMMB: 1, MaxConcurrency: 1}
	for task, most := range map[string]int{"cpu_heavy": 4, "agent_spawn": 6, "single": 1} {
		c := newClock(cfg, fiveCores)
		r := protocol.AcquireRequest{TaskType: task, RequestedCount: most + 1, Owner: "x", AllowPartial: p(false)}
		_, err := c.Acquire(r)
		wantCode(t, err, protocol.CodeProfileExceedsCapacity)
		r.RequestedCount = most
		if got := acquire(t, c.Broker, r); got.GrantedCount != most || got.Partial {
			t.Errorf("%s: %+v", task, got)
		}
	}
}

func TestTaskThatNeverFits(t *testing.T) {
	small := provider.Snapshot{LogicalCores: 4, TotalRAMMB: 2048, AvailRAMMB: 2000, DiskFreeMB: 1e6}
	c := newClock(config.Default(), small)
	b, err := c.Budget("mem_heavy")
	if err != nil || !b.Throttle || b.LimitingFactor != protocol.FactorCapacity || b.RetryAfterMS != 0 {
		t.Errorf("retrying cannot help, got %+v %v", b, err)
	}
	_, err = c.Acquire(protocol.AcquireRequest{TaskType: "mem_heavy", RequestedCount: 1, Owner: "x"})
	wantCode(t, err, protocol.CodeProfileExceedsCapacity)
}

// Without metrics the machine's size is unknown, so nothing is "permanent".
func TestNoMetricsIsTemporary(t *testing.T) {
	c := newClock(config.Default(), fiveCores)
	c.sampler = sampler{cfg: c.cfg}
	r := req(200)
	r.AllowPartial = p(false)
	if got := acquire(t, c.Broker, r); !got.Throttle || got.RetryAfterMS != 5000 || got.LimitingFactor != protocol.FactorMetricsUnavailable {
		t.Errorf("%+v", got)
	}
}

func TestBudgetThrottleAndRetry(t *testing.T) {
	c := newClock(config.Default(), fiveCores)
	acquire(t, c.Broker, req(3))
	if b, _ := c.Budget("cpu_heavy"); b.MaxSafeConcurrency != 1 || b.RecommendedConcurrency != 1 || b.Throttle || b.RetryAfterMS != 0 {
		t.Errorf("one slot left: %+v", b)
	}
	acquire(t, c.Broker, req(1))
	if b, _ := c.Budget("cpu_heavy"); b.MaxSafeConcurrency != 0 || !b.Throttle || b.RetryAfterMS != 5000 {
		t.Errorf("no slots left: %+v", b)
	}
}

// Nobody can act on an answer whose reason names the wrong cause.
func TestReasonNamesTheCause(t *testing.T) {
	c := newClock(config.Default(), fiveCores)
	budget := func(task, want string) {
		t.Helper()
		if b, err := c.Budget(task); err != nil || !strings.Contains(b.Reason, want) {
			t.Errorf("%s: reason %q, want it to mention %q (%v)", task, b.Reason, want, err)
		}
	}
	budget("cpu_heavy", "0 active leases")
	if r := acquire(t, c.Broker, req(1)); r.Reason != "granted 1 of 1 requested" {
		t.Errorf("reason %q", r.Reason)
	}
	acquire(t, c.Broker, req(3))
	budget("cpu_heavy", "2 active leases")
	if r := acquire(t, c.Broker, req(1)); !strings.Contains(r.Reason, "cpu: 0.0 of 5.0 cores free") {
		t.Errorf("throttled reason %q", r.Reason)
	}

	c = newClock(config.Default(), provider.Snapshot{LogicalCores: 64, TotalRAMMB: 131072, AvailRAMMB: 100000, DiskFreeMB: 1e6})
	acquire(t, c.Broker, protocol.AcquireRequest{TaskType: "io_heavy", RequestedCount: 6, Owner: "x"})
	budget("io_heavy", "6 of 6 slots")
	c.snap.DiskFreeMB = 100
	c.advance(0)
	budget("cpu_heavy", "disk: 100 MB free, below the 4096 MB reserve")
	c.sampler.brake = true
	budget("cpu_heavy", "cpu brake")
	c.sampler.ready = false
	budget("cpu_heavy", "no recent resource sample")
}

func TestSamplingFailureIsLogged(t *testing.T) {
	old := slog.Default()
	defer slog.SetDefault(old)
	var log bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	bubble(t, fiveCores, func(t *testing.T, _ *Broker, f *provider.Fake) {
		time.Sleep(1500 * time.Millisecond)
		synctest.Wait()
		if log.Len() != 0 {
			t.Errorf("healthy sampling logged %q", &log)
		}
		f.Set(fiveCores, errors.New("boom"))
		time.Sleep(time.Second)
		synctest.Wait()
		if !strings.Contains(log.String(), "boom") {
			t.Errorf("failure not logged: %q", &log)
		}
	})
}

// PRD: total lease cost never exceeds the ledger, whatever the mix of types and
// ages. The metrics stay idle throughout, so only the ledger can hold it back.
func TestRandomWorkloadNeverExceedsLedger(t *testing.T) {
	cfg := config.Default()
	s := provider.Snapshot{LogicalCores: 12, TotalRAMMB: 16384, AvailRAMMB: 16384, DiskFreeMB: 1e6}
	const cpuLimit, ramLimit = 12 * 0.8, 16384 - 1024
	c := newClock(cfg, s)
	rnd := rand.New(rand.NewPCG(1, 2))
	names, ids, full := cfg.ProfileNames(), []string{}, 0
	for step := range 5000 {
		c.advance(time.Duration(rnd.IntN(8000)) * time.Millisecond)
		task := names[rnd.IntN(len(names))]
		switch rnd.IntN(4) {
		case 0:
			if len(ids) > 0 {
				c.Release(ids[rnd.IntN(len(ids))])
			}
		case 1:
			if len(ids) > 0 {
				c.Renew(ids[rnd.IntN(len(ids))], nil)
			}
		default:
			n := 1 + rnd.IntN(8)
			b, err := c.Budget(task)
			if err != nil {
				t.Fatal(err)
			}
			r := acquire(t, c.Broker, protocol.AcquireRequest{TaskType: task, RequestedCount: n, Owner: "x"})
			if want := min(n, b.MaxSafeConcurrency); r.GrantedCount != want {
				t.Fatalf("step %d: granted %d %s, but the budget allowed %d", step, r.GrantedCount, task, want)
			}
			if r.LeaseID != nil {
				ids = append(ids, *r.LeaseID)
			} else {
				full++
			}
		}
		var cpu, ram float64
		held := map[string]int{}
		for _, l := range c.List().Leases {
			cpu += float64(l.GrantedCount) * cfg.Profiles[l.TaskType].CPUCores
			ram += float64(l.GrantedCount) * cfg.Profiles[l.TaskType].RAMMB
			held[l.TaskType] += l.GrantedCount
		}
		for task, n := range held {
			if most := cfg.Profiles[task].MaxConcurrency; most > 0 && n > most {
				t.Fatalf("step %d: %d %s slots, cap %d", step, n, task, most)
			}
		}
		if cpu > cpuLimit+1e-6 || ram > ramLimit+1e-6 {
			t.Fatalf("step %d: leased %.1f cores and %.0f MB", step, cpu, ram)
		}
	}
	if full == 0 {
		t.Fatal("the workload never filled the machine, so it proved nothing")
	}
}

// Section 7.2 shows expiry times in UTC, whatever the machine's zone.
func TestExpiryIsUTC(t *testing.T) {
	c := newClock(config.Default(), fiveCores)
	c.at = c.at.In(time.FixedZone("", 8*3600))
	r := req(1)
	r.IdempotencyKey = "k"
	first := acquire(t, c.Broker, r)
	renewed, err := c.Renew(*first.LeaseID, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, at := range map[string]time.Time{"acquire": *first.ExpiresAt, "repeat": *acquire(t, c.Broker, r).ExpiresAt, "renew": renewed.ExpiresAt} {
		if got := at.Format(time.RFC3339); got != "2026-01-01T12:01:00Z" {
			t.Errorf("%s: %s", name, got)
		}
	}
}
