package outbox

import (
	"context"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// requireOldestUnsent fails unless the gauge reads want, or no sample when sampled is false.
func requireOldestUnsent(t *testing.T, unsent *oldestUnsent, want int64, sampled bool, state string) {
	t.Helper()
	if got, ok := unsent.value(); ok != sampled || (sampled && got != want) {
		t.Fatalf("%s: the gauge reads %d (sampled %v), want %d (sampled %v)", state, got, ok, want, sampled)
	}
}

// The gauge of the oldest unsent event is the age of the oldest event the outbox owes, on the
// holder's clock: 0 with none owed; an event owed 12 s is 12; the only owed event, backed off with
// its next attempt 30 s ahead, is its age still; one that reached a destination of its own and
// owes another is counted while it owes it; a drained outbox is 0 again. A process that no longer
// holds the publisher hold serves no sample, nor does one whose last read failed or is older than
// 30 s. Every read is the outbox's own, on the database, and every moment the fake clock's, set
// from the event's own created_at.
func TestOldestUnsentIsTheOldestOwedEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	var began time.Time
	if err := database.Pool.QueryRow(ctx, `select now()`).Scan(&began); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	fake := clocktest.New(began)
	unsent := newOldestUnsent(fake)
	requireOldestUnsent(t, unsent, 0, false, "before the holder's loop runs")
	unsent.serve(true)
	unsent.readIfDue(ctx, database.Pool)
	requireOldestUnsent(t, unsent, 0, true, "no event owed")

	event := appendEvent(t, database, events.NewBroker(), model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"), Body: "owed"},
	})
	var created time.Time
	if err := database.Pool.QueryRow(ctx, `select created_at from events where id = $1`, event.ID).Scan(&created); err != nil {
		t.Fatalf("read the event's created_at: %v", err)
	}
	step := func(after time.Duration, statement string) {
		t.Helper()
		if statement != "" {
			if _, err := database.Pool.Exec(ctx, statement, event.ID); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		fake.Set(created.Add(after))
		unsent.readIfDue(ctx, database.Pool)
	}
	step(12*time.Second, "")
	requireOldestUnsent(t, unsent, 12, true, "one event owed for 12 s")
	step(18*time.Second, `update events set next_attempt_at = now() + interval '30 seconds', attempt_count = 1 where id = $1`)
	requireOldestUnsent(t, unsent, 18, true, "the only owed event backed off 30 s ahead")
	step(24*time.Second, `update events set published_destinations = array['notifications.dispatch.issue.T-1.message.created'] where id = $1`)
	requireOldestUnsent(t, unsent, 24, true, "an event that reached one destination and owes another")
	step(30*time.Second, `update events set published_at = now(), next_attempt_at = null where id = $1`)
	requireOldestUnsent(t, unsent, 0, true, "the outbox drained")

	unsent.serve(false)
	requireOldestUnsent(t, unsent, 0, false, "this process no longer holding the publisher hold")
	unsent.serve(true)
	failed, cancel := context.WithCancel(ctx)
	cancel()
	fake.Set(created.Add(36 * time.Second))
	unsent.readIfDue(failed, database.Pool)
	requireOldestUnsent(t, unsent, 0, false, "the last read failed")
	fake.Set(created.Add(42 * time.Second))
	unsent.readIfDue(ctx, database.Pool)
	requireOldestUnsent(t, unsent, 0, true, "the read after it answered")
	fake.Set(created.Add(42*time.Second + oldestUnsentStale + time.Second))
	requireOldestUnsent(t, unsent, 0, false, "the last read older than 30 s")

	// The gauge on /metrics is the holder's alone: it has a sample while the outbox publishes and
	// none once it stops.
	registry := metrics.New()
	_, url := testnats.Start(t)
	process := startProcessWith(t, "holder", database, url, &sendCounter{}, func(_ *bus.Client, deps *Deps) { deps.Metrics = registry }, nil)
	waitFor(t, "the outbox taking the publisher hold", process.outbox.Publishing)
	testwait.Until(t, "the holder's gauge to have a sample", func() (string, bool) {
		text := string(registry.Text(OldestUnsentMetric))
		return text, strings.Contains(text, "\n"+OldestUnsentMetric+" 0\n")
	})
	process.stop()
	if text := string(registry.Text(OldestUnsentMetric)); strings.Contains(text, "\n"+OldestUnsentMetric+" ") {
		t.Fatalf("a stopped outbox still serves a sample:\n%s", text)
	}
}

// busSeries is the bus path of LiveDeliveryMetric: its count and its sum.
func busSeries(t *testing.T, registry *metrics.Registry) (int64, float64) {
	t.Helper()
	var count int64
	var sum float64
	for line := range strings.SplitSeq(string(registry.Text(events.LiveDeliveryMetric)), "\n") {
		cut := strings.LastIndexByte(line, ' ')
		if cut < 0 {
			continue
		}
		switch line[:cut] {
		case events.LiveDeliveryMetric + `_count{path="bus"}`:
			count, _ = strconv.ParseInt(line[cut+1:], 10, 64)
		case events.LiveDeliveryMetric + `_sum{path="bus"}`:
			sum, _ = strconv.ParseFloat(line[cut+1:], 64)
		}
	}
	return count, sum
}

// An event's publish is timed once, from its commit to the acknowledgement of the attempt that
// published it: a first attempt that failed on one destination observes nothing, and the retry 3
// s after the commit, on the delivery clock, observes 3 s.
func TestABusPublishIsTimedFromCommitToItsAck(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	deliveries := clocktest.New(time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC))
	registry := metrics.New()
	broker.TimeDelivery(events.NewLiveDelivery(registry, deliveries))
	seedIssue(t, database, "T-1", nil)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "subscription.removed", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: map[string]any{
			"session_id": "planner",
			"by":         map[string]any{"kind": "user", "id": "alice"},
			"topics":     []any{"notifications.dispatch.issue.T-1.>"},
		},
	})
	broker.Publish(event)
	publisher := &recordingPublisher{failTopic: "notifications.agent.planner"}
	stop, retryNow := startRetryTest(t, outboxOn(database, publisher, broker))
	defer stop()
	waitFor(t, "the first attempt, failing on the author route", func() bool { return len(publisher.all()) == 1 })
	if count, _ := busSeries(t, registry); count != 0 {
		t.Fatalf("a failed attempt observed %d bus deliveries, want none", count)
	}
	deliveries.Advance(3 * time.Second)
	publisher.setFailTopic("")
	retryNow(event.ID)
	waitFor(t, "the retry to publish the event", func() bool { return publishedAt(t, database, event.ID) != nil })
	var count int64
	var sum float64
	waitFor(t, "the publish's observation", func() bool {
		count, sum = busSeries(t, registry)
		return count > 0
	})
	if count != 1 || math.Abs(sum-3) > 1e-9 {
		t.Fatalf("the publish was observed %d times summing %g s, want once at 3 s from its commit", count, sum)
	}
}
