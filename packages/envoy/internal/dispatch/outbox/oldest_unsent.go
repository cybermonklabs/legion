package outbox

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// OldestUnsentMetric is the gauge of the age, in whole seconds, of the oldest committed event the
// outbox still owes a destination, served by the process that holds the publisher hold alone.
const OldestUnsentMetric = "envoy_dispatch_outbox_oldest_unsent_seconds"

const (
	// oldestUnsentReadEvery is how often, at most, the holder reads its oldest owed event: on a
	// ticker of its own beside its publish loop (readEvery), never on a scrape.
	oldestUnsentReadEvery = 5 * time.Second
	// oldestUnsentStale is how old a read may be and still be served: past it the gauge has no
	// sample, as it has none after a read that failed.
	oldestUnsentStale = 30 * time.Second
)

// readOldestUnsentSQL is the created_at of the oldest event the outbox owes: every committed event
// with published_at null, not a pending subscription command, whenever its next attempt is due.
// They are the predicates of the batch's fresh and retried reads (readBatchSQL) without the test of
// next_attempt_at <= now(), spelled as the partial indexes events_outbox_fresh and
// events_outbox_retry spell them, so each arm reads its index alone: an event in backoff stays
// counted until it is published, and one that reached some of its destinations is counted while
// it owes another.
const readOldestUnsentSQL = `
	select least(
		(select min(created_at) from events
		 where published_at is null and next_attempt_at is null
		   and (payload ->> 'pending') is distinct from 'true'),
		(select min(created_at) from events
		 where published_at is null and next_attempt_at is not null
		   and (payload ->> 'pending') is distinct from 'true'))
`

// oldestUnsent is the holder's last read of its oldest owed event, which OldestUnsentMetric
// serves: the age of that event on clock, 0 for a read that found none, and no sample while this
// process does not hold the publisher hold (serving), after a read that failed, or once the last
// read is older than oldestUnsentStale.
type oldestUnsent struct {
	clock   clock.Clock
	mu      sync.Mutex
	serving bool
	tried   time.Time
	read    time.Time
	failed  bool
	oldest  *time.Time
}

func newOldestUnsent(c clock.Clock) *oldestUnsent {
	return &oldestUnsent{clock: c}
}

// serve marks the holder's publish loop as running (true) or ended (false); after serve(true) the
// next read is due at once.
func (u *oldestUnsent) serve(serving bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.serving = serving
	u.tried = time.Time{}
}

// readIfDue reads the oldest owed event on pool as of the moment at, once oldestUnsentReadEvery
// has passed since the last try's moment, or at once after serve(true). readEvery passes each
// tick's grid moment, so the spacing is measured on the grid: a tick its reader took late does
// not make the next tick, taken on time, look early and skip its read. The read's moment is at
// too, from which the reading's staleness is counted (value).
func (u *oldestUnsent) readIfDue(ctx context.Context, pool *store.Pool, at time.Time) {
	u.mu.Lock()
	due := u.serving && (u.tried.IsZero() || at.Sub(u.tried) >= oldestUnsentReadEvery)
	if due {
		u.tried = at
	}
	u.mu.Unlock()
	if !due {
		return
	}
	var oldest *time.Time
	err := pool.QueryRow(ctx, readOldestUnsentSQL).Scan(&oldest)
	u.mu.Lock()
	defer u.mu.Unlock()
	if err != nil {
		u.failed = true
		if ctx.Err() == nil {
			slog.Warn("dispatch outbox: read the oldest unsent event", "error", err)
		}
		return
	}
	u.failed, u.read, u.oldest = false, at, oldest
}

// readEvery reads the oldest owed event on pool at once and then at each tick of a ticker
// oldestUnsentReadEvery apart, on the gauge's clock, until ctx ends. It runs beside the holder's
// publish loop rather than on it, so a send waiting for its acknowledgement, which holds that
// loop's scan, does not hold the read. The ticker is a clock.Ticker, which arms each tick only
// once the read before it has returned, so a test on a clocktest.Fake that sees the next tick
// armed knows the read is done. Each read goes through readIfDue with the tick's grid moment, so
// two reads are at least oldestUnsentReadEvery apart on the grid, and a tick that came late
// skips none.
func (u *oldestUnsent) readEvery(ctx context.Context, pool *store.Pool) {
	ticks := clock.NewTicker(u.clock, oldestUnsentReadEvery, true)
	defer ticks.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case fired := <-ticks.C():
			if ctx.Err() != nil {
				return
			}
			ticks.Took()
			u.readIfDue(ctx, pool, fired)
			ticks.Next()
		}
	}
}

// value is the gauge's sample, and false for none.
func (u *oldestUnsent) value() (int64, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	now := u.clock.Now()
	if !u.serving || u.failed || u.read.IsZero() || now.Sub(u.read) > oldestUnsentStale {
		return 0, false
	}
	if u.oldest == nil {
		return 0, true
	}
	return int64(max(now.Sub(*u.oldest), 0) / time.Second), true
}

// observeBusDeliveries observes, on the bus path of live delivery's series, each event of settled
// whose record marked it published and that this batch reached a destination of, at acked, the
// moment its batch's sends were all answered: its publish acknowledged, after however many
// retries. An event published with no destination reached by this batch made no publish to time.
// It answers the slowest of them from its commit to acked among those whose commit stamp is here,
// and how many wait for theirs (commitToAck).
func observeBusDeliveries(deps Deps, settled []*batchEvent, acked time.Time) commitToAck {
	var out commitToAck
	delivery := deps.Broker.Delivery()
	if delivery == nil {
		return out
	}
	for _, event := range settled {
		if event.outcome.state != published || len(event.outcome.reached) == 0 {
			continue
		}
		took, stamped := delivery.Delivered(events.DeliveredBus, event.event.ID, event.event.CreatedAt, acked)
		if !stamped {
			out.unstamped++
			continue
		}
		out.add(commitToAck{slowest: took, slowestID: event.event.ID, stamped: 1})
	}
	return out
}

// commitToAck is the slowest of a batch's bus deliveries (observeBusDeliveries) from its event's
// commit to the bus's acknowledgement, and that event's id, among the events whose commit stamp
// this process held when the acknowledgement was taken (stamped of them); and how many it held
// none for then (unstamped). Those wait for their stamp in live delivery's series, which observes
// them once it comes, and are left out of the slowest rather than taken as no time.
type commitToAck struct {
	slowest            time.Duration
	slowestID          int64
	stamped, unstamped int
}

// add keeps the slower of a's and b's slowest, and both of their counts.
func (a *commitToAck) add(b commitToAck) {
	if b.stamped > 0 && (a.stamped == 0 || b.slowest > a.slowest) {
		a.slowest, a.slowestID = b.slowest, b.slowestID
	}
	a.stamped += b.stamped
	a.unstamped += b.unstamped
}

// logAttrs are a's fields of the sent batch line: the slowest in milliseconds and its event's id
// where an event was stamped, and the count of those that were not where any was not.
func (a commitToAck) logAttrs() []any {
	var out []any
	if a.stamped > 0 {
		out = append(out, "max_commit_to_ack_ms", float64(a.slowest)/float64(time.Millisecond), "max_commit_to_ack_id", a.slowestID)
	}
	if a.unstamped > 0 {
		out = append(out, "commit_to_ack_unstamped", a.unstamped)
	}
	return out
}
