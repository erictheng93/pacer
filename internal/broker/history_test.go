package broker

import (
	"slices"
	"testing"
	"time"

	"github.com/erictheng93/pacer/internal/protocol"
	"github.com/erictheng93/pacer/internal/provider"
)

// recorded runs f and returns the events, without their times.
func recorded(t *testing.T, f func(*testing.T, *Broker, *provider.Fake)) []protocol.Event {
	t.Helper()
	var events []protocol.Event
	bubble(t, fiveCores, func(t *testing.T, b *Broker, fake *provider.Fake) {
		b.Record = func(e protocol.Event) {
			if d := time.Since(e.Time); d < 0 || d > 2*time.Minute || e.Time.Location() != time.UTC {
				t.Errorf("event time %v at %v", e.Time, time.Now())
			}
			e.Time = time.Time{}
			events = append(events, e)
		}
		f(t, b, fake)
	})
	return events
}

func wantEvents(t *testing.T, got []protocol.Event, want ...protocol.Event) {
	t.Helper()
	for i := range want {
		want[i].TaskType = "cpu_heavy"
		if want[i].Owner == "" {
			want[i].Owner = "test"
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("events:\n got %+v\nwant %+v", got, want)
	}
}

func TestHistoryOfALease(t *testing.T) {
	got := recorded(t, func(t *testing.T, b *Broker, fake *provider.Fake) {
		l := acquire(t, b, req(2))
		low := fiveCores
		low.AvailRAMMB = 50000
		fake.Set(low, nil)
		time.Sleep(3 * time.Second)
		fake.Set(fiveCores, nil)
		time.Sleep(2 * time.Second)
		b.Renew(*l.LeaseID, nil)
		b.Release(*l.LeaseID)
		b.Release(*l.LeaseID) // not a second end
	})
	wantEvents(t, got,
		protocol.Event{Event: "granted", RequestedCount: 2, GrantedCount: 2, AvailRAMMB: 60000},
		protocol.Event{Event: "ended", RequestedCount: 2, GrantedCount: 2, HeldSeconds: 5, End: "released", AvailRAMMB: 50000})
}

func TestHistoryOfUnreleasedLeases(t *testing.T) {
	got := recorded(t, func(t *testing.T, b *Broker, _ *provider.Fake) {
		acquire(t, b, req(1))
		time.Sleep(90 * time.Second) // the TTL is 60 s
		acquire(t, b, req(1))
		time.Sleep(10 * time.Second)
		b.Close()
	})
	granted := protocol.Event{Event: "granted", RequestedCount: 1, GrantedCount: 1, AvailRAMMB: 60000}
	expired, stopped := granted, granted
	expired.Event, expired.HeldSeconds, expired.End = "ended", 60, "expired"
	stopped.Event, stopped.HeldSeconds, stopped.End = "ended", 10, "daemon_stopped"
	wantEvents(t, got, granted, expired, granted, stopped)
}

// Retrying every second is one wait, not many refusals.
func TestHistoryOfWaiting(t *testing.T) {
	got := recorded(t, func(t *testing.T, b *Broker, _ *provider.Fake) {
		l := acquire(t, b, req(4))
		other := req(3)
		other.Owner = "other"
		for range 5 {
			acquire(t, b, other)
			time.Sleep(time.Second)
		}
		b.Release(*l.LeaseID)
		acquire(t, b, other)
		acquire(t, b, req(4)) // only one left
	})
	wantEvents(t, got,
		protocol.Event{Event: "granted", RequestedCount: 4, GrantedCount: 4, AvailRAMMB: 60000},
		protocol.Event{Event: "ended", RequestedCount: 4, GrantedCount: 4, HeldSeconds: 5, End: "released", AvailRAMMB: 60000},
		protocol.Event{Event: "granted", Owner: "other", RequestedCount: 3, GrantedCount: 3, WaitedSeconds: 5, AvailRAMMB: 60000},
		protocol.Event{Event: "granted", RequestedCount: 4, GrantedCount: 1, LimitingFactor: "cpu", AvailRAMMB: 60000})
}

func TestHistoryOfGivingUp(t *testing.T) {
	got := recorded(t, func(t *testing.T, b *Broker, _ *provider.Fake) {
		long := req(4)
		long.TTLSeconds = p(600)
		l := acquire(t, b, long)
		other := req(2)
		other.Owner = "other"
		acquire(t, b, other)
		time.Sleep(10 * time.Second)
		acquire(t, b, other)
		time.Sleep(100 * time.Second)
		b.Release(*l.LeaseID)
		acquire(t, b, other) // a new attempt, which did not wait
	})
	wantEvents(t, got,
		protocol.Event{Event: "granted", RequestedCount: 4, GrantedCount: 4, AvailRAMMB: 60000},
		protocol.Event{Event: "gave_up", Owner: "other", RequestedCount: 2, WaitedSeconds: 10, LimitingFactor: "cpu", AvailRAMMB: 60000},
		protocol.Event{Event: "ended", RequestedCount: 4, GrantedCount: 4, HeldSeconds: 110, End: "released", AvailRAMMB: 60000},
		protocol.Event{Event: "granted", Owner: "other", RequestedCount: 2, GrantedCount: 2, AvailRAMMB: 60000})
}

// A repeated key returns the same lease, so it is not another use.
func TestHistoryCountsARepeatedRequestOnce(t *testing.T) {
	got := recorded(t, func(t *testing.T, b *Broker, _ *provider.Fake) {
		r := req(1)
		r.IdempotencyKey = "k"
		acquire(t, b, r)
		acquire(t, b, r)
	})
	if len(got) != 1 {
		t.Errorf("%+v", got)
	}
}
