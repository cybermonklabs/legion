package outbox

import (
	"context"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The other sender finishes only once the batch has read the intent as pending, since a batch makes no
// relay of an intent that it reads as settled. Nothing tells the batch when that sender's send was answered,
// so a time for each of the event's topics is still no time for the event.
//
//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault).
func TestAnAlreadyFinishedRelayLeavesItsEventUnacked(t *testing.T) {
	const session = "s-finished"
	topics := []string{
		contracts.LegacyDispatchIssueSubject(relayIssue, "comment.created"),
		contracts.DispatchIssueSubject("TT", relayIssue, "comment.created"),
	}
	for _, row := range []struct {
		name       string
		topicSends int
		sent       string
	}{
		{"already-finished-relay", 0, "0"},
		{"acknowledged-topic-with-finished-relay", 2, "1"},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
			rig := newRelayRig(t, listener)
			registry := metrics.New()
			delivery := events.NewLiveDelivery(registry, clock.Real())
			rig.broker.TimeDeliveries(delivery)

			post := rig.mention(t, "A mention that another sender finishes.", nil, "session:"+session)
			intent := requireCommittedIntents(t, rig.database, post, 1)[0]
			event := eventOfPost(t, rig.database, "comment.created", post)
			delivery.Heard(commitNotice(*intent.EventCreatedAt, model.Event{ID: event, CreatedAt: *intent.EventCreatedAt}))
			if row.topicSends == 0 {
				if _, err := rig.database.Pool.Exec(ctx, `update events set published_destinations = $2 where id = $1`, event, topics); err != nil {
					t.Fatalf("record the event's topics as reached by an earlier batch: %v", err)
				}
			}

			acknowledgedAt := intent.EventCreatedAt.Add(3 * time.Second)
			publisher := newAcknowledgingPublisher(clocktest.New(acknowledgedAt))
			publisher.sent = make(chan struct{}, 16)
			relays := 0
			var acknowledged []time.Time
			var other, own model.IntentOutcome
			var otherErr, ownErr error
			deps := rig.deps(t)
			deps.Publisher = publisher
			deps.Intents = func(ctx context.Context, selected model.DeliveryIntent, turn *model.SendTurn, fence model.Fence) (model.IntentOutcome, error) {
				relays++
				for range row.topicSends {
					select {
					case <-publisher.sent:
					case <-ctx.Done():
						return model.IntentOutcome{}, ctx.Err()
					}
				}
				publisher.mu.Lock()
				acknowledged = slices.Collect(maps.Values(publisher.read))
				publisher.mu.Unlock()
				other, otherErr = rig.relay(ctx, selected, nil, model.Fence{})
				own, ownErr = rig.relay(ctx, selected, turn, fence)
				return own, ownErr
			}
			outbox := holding(t, deps)
			var logged logtest.Buffer
			logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
			if end := outbox.scan(ctx, unfenced{}); end != (scanEnd{}) {
				t.Fatalf("the scan ended %+v", end)
			}
			delivery.SendLast(ctx, rig.database.Pool)

			if want := (model.IntentOutcome{Settled: true, State: model.IntentSent}); relays != 1 || otherErr != nil || other != want {
				t.Fatalf("in %d relays of the batch the other sender answered %+v, %v, want %+v in one", relays, other, otherErr, want)
			}
			if want := (model.IntentOutcome{Settled: true, State: model.IntentSent, Unsent: true}); ownErr != nil || own != want {
				t.Fatalf("the batch's own relay answered %+v, %v, want %+v", own, ownErr, want)
			}
			if sends := listener.allSends(); len(sends) != 1 || sends[0].key != intent.DedupeID || sends[0].answered != sendStored {
				t.Fatalf("the listener took %v, want the other sender's send alone, stored under %q", sends, intent.DedupeID)
			}
			if len(acknowledged) != row.topicSends || slices.ContainsFunc(acknowledged, func(at time.Time) bool { return !at.Equal(acknowledgedAt) }) {
				t.Fatalf("when the other sender began, the batch's topic sends were acknowledged at %v, want %d at %v",
					acknowledged, row.topicSends, acknowledgedAt)
			}
			reached := readEventRow(t, rig.database, event).destinations
			for _, topic := range topics {
				if !slices.Contains(reached, topic) {
					t.Fatalf("event %d is recorded as sent to %v, want %s among them", event, reached, topic)
				}
			}

			written := logged.Lines(sentBatchMessage)
			var line string
			for batch := range strings.Lines(written) {
				for _, ids := range eventSets(t, lineFields(batch)) {
					if slices.Contains(ids, event) {
						line += batch
					}
				}
			}
			t.Logf("%s holds events %v", row.name, []int64{event})
			t.Logf("%s wrote: %s", row.name, strings.TrimSuffix(line, "\n"))
			if count := strings.Count(line, "\n"); count != 1 {
				t.Fatalf("%d sent-batch lines name event %d, want one:\n%s", count, event, written)
			}
			fields := lineFields(line)
			if fields["sent"] != row.sent {
				t.Errorf("the line counts %s events sent, want %s:\n%s", fields["sent"], row.sent, line)
			}
			if got, want := eventSets(t, fields), (map[string][]int64{"unacked_ids": {event}}); !reflect.DeepEqual(got, want) {
				t.Errorf("the line names %v, want %v:\n%s", got, want, line)
			}
			for _, key := range []string{"max_commit_to_ack_ms", "max_commit_to_ack_id"} {
				if value, given := fields[key]; given {
					t.Errorf("the line gives %s as %s for a batch that timed no event:\n%s", key, value, line)
				}
			}
			// The other sender's receipt is an event of its own, which the same scan publishes. No notice gives
			// its commit time, so the histogram holds it as unstamped, and holds nothing else.
			receipts := float64(commentReceipts(t, rig.database, post, intent.Target, intent.Attempt))
			for _, metric := range []struct {
				series string
				want   float64
			}{
				{events.LiveDeliveryMetric + `_count{path="bus"}`, receipts},
				{events.LiveDeliveryUnstampedMetric + `{path="bus"}`, receipts},
				{events.LiveDeliveryUntimedMetric + `{path="bus",reason="no_bus_answer"}`, 1},
			} {
				if got := metricValue(t, registry, metric.series); got != metric.want {
					t.Errorf("%s = %v, want %v", metric.series, got, metric.want)
				}
			}
		})
	}
}
