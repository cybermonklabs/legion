package events

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/retry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

// CommittedMetric is the counter of the events this process committed, by type.
const CommittedMetric = "envoy_dispatch_events_committed_total"

const otherEventType = "other"

var committedTypes = func() []string {
	types := append(slices.Clone(contracts.DispatchEventTypes), "access_group.changed")
	slices.Sort(types)
	return types
}()

func committedType(eventType string) string {
	if _, known := slices.BinarySearch(committedTypes, eventType); known {
		return eventType
	}
	return otherEventType
}

const (
	feedLookupTimeout      = 5 * time.Second
	feedLookupStarvedAfter = 5 * time.Second
)

var feedLookupRetry = retry.Backoff{Base: 50 * time.Millisecond, Cap: 5 * time.Second}

const feedsOfCauses = `select count(*) from events
	where id > $1 and type = '` + model.ControllerFeedEventType + `' and payload->'write'->>'event_id' = any($2::bigint[]::text[])`

type committedCount struct {
	counter *metrics.Counter
	pool    *store.Pool
	clock   clock.Clock

	lifetime context.Context
	running  duty.Work

	mu      sync.Mutex
	causes  []int64
	looking bool
}

// Count registers CommittedMetric on registry and counts on it every event the broker is handed as
// committed from then on (Committed). cmd/dispatch calls it before the boot's first commit.
//
// No writer can hand over a controller feed, since the trigger events_controller_feed stores it as
// the write commits, after every other event of the write. So for each committed event that can cause
// one, the process that committed it reads the feeds from pool in the background, and reads again
// until a read succeeds. The caller calls stop before it closes pool: stop cancels that lookup and
// waits for it. Feeds that no lookup had counted by then stay uncounted.
func (b *Broker) Count(registry *metrics.Registry, pool *store.Pool) (stop func()) {
	lifetime, end := context.WithCancel(context.Background())
	count := &committedCount{pool: pool, clock: clock.Real(), lifetime: lifetime, counter: registry.NewCounter(CommittedMetric,
		"Events this process committed to the event log, by type; other for a type Dispatch does not write")}
	b.committed.Store(count)
	return func() {
		end()
		count.running.Close()
	}
}

// Committed stamps and counts the events of one committed write without publishing them locally.
// Each writer calls Committed, Publish or PublishAt once, with every event of the write, as soon as its
// transaction commits.
func (b *Broker) Committed(committed ...model.Event) {
	b.committedAt(b.CommitReturned(), committed)
}

func (b *Broker) committedAt(at time.Time, committed []model.Event) {
	b.delivery.Load().committed(at, committed)
	if count := b.committed.Load(); count != nil {
		count.add(committed)
	}
}

func (c *committedCount) add(committed []model.Event) {
	var causes []int64
	for _, event := range committed {
		c.counter.Inc([2]string{"type", committedType(event.Type)})
		if mayCauseFeed(event) {
			causes = append(causes, event.ID)
		}
	}
	if len(causes) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.causes = append(c.causes, causes...)
	if !c.looking {
		c.looking = c.running.Go(c.countFeeds)
	}
}

func (c *committedCount) countFeeds() {
	var wait time.Duration
	for {
		causes := c.waitingCauses()
		if len(causes) == 0 || !c.awaitSpareConnection(len(causes)) {
			return
		}
		feeds, err := c.readFeeds(causes)
		if err == nil {
			c.countedFeeds(feeds, len(causes))
			wait = 0
			continue
		}
		if c.lifetime.Err() != nil {
			return
		}
		slog.Warn("dispatch: could not count the controller feeds of committed events; retrying", "events", len(causes), "error", err)
		wait = feedLookupRetry.Next(wait)
		if c.clock.Sleep(c.lifetime, wait) != nil {
			return
		}
	}
}

func (c *committedCount) awaitSpareConnection(events int) bool {
	began, warned := c.clock.Now(), false
	var wait time.Duration
	for !leavesAConnection(c.pool) {
		if waited := c.clock.Now().Sub(began); waited >= feedLookupStarvedAfter && !warned {
			slog.Warn("dispatch: the count of controller feeds waits for a spare database connection", "events", events, "waited", waited)
			warned = true
		}
		wait = feedLookupRetry.Next(wait)
		if c.clock.Sleep(c.lifetime, wait) != nil {
			return false
		}
	}
	return true
}

func (c *committedCount) waitingCauses() []int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.looking = len(c.causes) > 0
	return c.causes
}

func (c *committedCount) countedFeeds(feeds int64, causes int) {
	if feeds > 0 {
		c.counter.Add(feeds, [2]string{"type", model.ControllerFeedEventType})
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.causes = c.causes[causes:]
}

func (c *committedCount) readFeeds(causes []int64) (feeds int64, err error) {
	ctx, cancel := c.clock.WithTimeout(poolguard.WithTransactionTracking(c.lifetime), feedLookupTimeout)
	defer cancel()
	err = c.pool.QueryRow(ctx, feedsOfCauses, slices.Min(causes), causes).Scan(&feeds)
	return feeds, err
}

func mayCauseFeed(e model.Event) bool {
	switch e.Type {
	case "issue.created", "issue.closed", model.PriorityUpdatedEventType:
		return true
	case "issue.updated":
		update, err := model.IssueUpdated.Payload(e)
		return err != nil || slices.Contains(update.Changed, "priority") || slices.Contains(update.Changed, "advances") ||
			slices.Contains(update.Changed, "resolved_priority") && !resolvedPriorityOnly(update)
	}
	return false
}
