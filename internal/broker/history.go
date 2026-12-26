package broker

import (
	"math"
	"time"

	"github.com/erictheng93/pacer/internal/protocol"
)

// giveUpAfter is how long after its last refusal a requester still counts as
// waiting. Agents may take a while between attempts.
const giveUpAfter = time.Minute

// Refusals of one owner and task type form a single wait until they are granted
// or stop asking. The count is not part of the key: agents may lower it.
type waitKey struct{ owner, taskType string }

type wait struct {
	since, last time.Time
	count       int
	factor      protocol.LimitingFactor
}

// seconds drops noise below a millisecond.
func seconds(d time.Duration) float64 { return math.Round(d.Seconds()*1000) / 1000 }

// The methods below need b.mu.

func (b *Broker) record(at time.Time, e protocol.Event) {
	if b.Record != nil {
		e.Time = at.UTC()
		e.AvailRAMMB = math.Round(e.AvailRAMMB)
		b.Record(e)
	}
}

func (b *Broker) recordRefusal(now time.Time, p params, factor protocol.LimitingFactor) {
	k := waitKey{p.owner, p.taskType}
	w, ok := b.waits[k]
	if !ok {
		w.since = now
	}
	w.last, w.count, w.factor = now, p.count, factor
	b.waits[k] = w
}

func (b *Broker) recordGrant(l *lease, factor protocol.LimitingFactor) {
	e := protocol.Event{Event: protocol.EventGranted, TaskType: l.taskType, Owner: l.owner,
		RequestedCount: l.params.count, GrantedCount: l.count, AvailRAMMB: l.lowestRAM}
	if l.count < l.params.count {
		e.LimitingFactor = factor
	}
	k := waitKey{l.owner, l.taskType}
	if w, ok := b.waits[k]; ok {
		e.WaitedSeconds = seconds(l.createdAt.Sub(w.since))
		delete(b.waits, k)
	}
	b.record(l.createdAt, e)
}

func (b *Broker) recordEnd(at time.Time, l *lease, how string) {
	b.record(at, protocol.Event{Event: protocol.EventEnded, TaskType: l.taskType, Owner: l.owner,
		RequestedCount: l.params.count, GrantedCount: l.count,
		HeldSeconds: seconds(at.Sub(l.createdAt)), End: how, AvailRAMMB: l.lowestRAM})
}

func (b *Broker) recordGivenUp(now time.Time) {
	for k, w := range b.waits {
		if now.Sub(w.last) > giveUpAfter {
			delete(b.waits, k)
			b.record(w.last, protocol.Event{Event: protocol.EventGaveUp, TaskType: k.taskType, Owner: k.owner,
				RequestedCount: w.count, WaitedSeconds: seconds(w.last.Sub(w.since)), LimitingFactor: w.factor,
				AvailRAMMB: b.sampler.latest.AvailRAMMB})
		}
	}
}

// Close records the leases that end with the daemon. Whoever is still waiting
// will ask the next daemon, so that is not giving up.
func (b *Broker) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	for _, l := range b.active(now) {
		delete(b.leases, l.id)
		b.recordEnd(now, l, protocol.EndDaemonStopped)
	}
}
