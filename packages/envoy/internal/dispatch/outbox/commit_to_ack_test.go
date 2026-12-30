package outbox

import (
	"bytes"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
	publisher := &recordingPublisher{failTopic: "notifications.agent.planner", attempt: make(chan struct{}, 1)}
	outbox := outboxOn(database, publisher, broker)
	settled := make(chan struct{}, 1)
	notifySettled := notify(settled)
	outbox.afterRetryArmed = func(time.Duration) { notifySettled() }
	stop, retryNow := startRetryTest(t, outbox)
	defer stop()
	testwait.Receive(t, "the failed author-route publication", publisher.attempt)
	testwait.Receive(t, "the failed attempt's settlement and delivery observation", settled)
	if row := readEventRow(t, database, event.ID); row.attempts != 1 || row.nextAttempt == nil || row.publishedAt != nil {
		t.Fatalf("the failed author route left %+v, want one backed-off, unpublished attempt", row)
	}
	if sent := len(publisher.all()); sent != 2 {
		t.Fatalf("the failed attempt sent %d envelopes, want both issue subjects before the author-route retry", sent)
	}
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
	stop()
	count, sum = busSeries(t, registry)
	if count != 1 || math.Abs(sum-3) > 1e-9 {
		t.Fatalf("the publish was observed %d times summing %g s, want once at 3 s from its commit", count, sum)
	}
}

func TestTheSentBatchLineNamesItsSlowestCommitToAck(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
	fake := clocktest.New(now)
	broker := events.NewBroker()
	broker.TimeDelivery(events.NewLiveDelivery(metrics.New(), fake))
	broker.Delivery().Heard("", fmt.Sprintf("%d:11,15;%d:12;%d:13;%d:16", now.Add(-100*time.Millisecond).UnixMicro(),
		now.Add(-700*time.Millisecond).UnixMicro(), now.Add(-300*time.Millisecond).UnixMicro(), now.Add(-200*time.Millisecond).UnixMicro()))
	event := func(id int64, created time.Duration, state outcomeState) *batchEvent {
		e := &batchEvent{pendingEvent: pendingEvent{event: model.Event{ID: id, CreatedAt: now.Add(-created)}}}
		e.outcome = outcome{id: id, state: state, reached: []string{"notifications.dispatch.issue.T-1.updated"}}
		e.sends = []*chainSend{{event: e, state: reached}, {event: e, state: reached},
			{event: e, dest: destination{forward: &roleForward{skip: "no holder"}}, state: reached}}
		return e
	}
	acked := now.Add(50 * time.Millisecond)
	skipped := event(16, 10*time.Second, published)
	skipped.sends = skipped.sends[2:]
	var batch batchResult
	batch.commitToAck.add(observeBusDeliveries(Deps{Broker: broker}, []*batchEvent{event(11, 5*time.Second, published), event(15, 2*time.Second, owedAgain)}, acked))
	batch.commitToAck.add(observeBusDeliveries(Deps{Broker: broker}, []*batchEvent{event(12, 701*time.Millisecond, published), event(13, 301*time.Millisecond, published),
		event(14, 10*time.Second, published), skipped}, acked))
	batch.sent, batch.published, batch.firstID, batch.lastID = 5, 5, 11, 15
	var line bytes.Buffer
	slog.New(slog.NewTextHandler(&line, nil)).Info(sentBatchMessage, sentBatchAttrs(uuid.Nil, batch)...)
	for _, want := range []string{`msg="dispatch outbox: sent batch"`, " first_id=11 last_id=15 ", " max_commit_to_ack_ms=750 max_commit_to_ack_id=12 ",
		" commit_to_ack_sent_stamped=3 ", "commit_to_ack_unstamped=1"} {
		if !strings.Contains(line.String(), want) {
			t.Errorf("the sent batch line %q does not hold %q", line.String(), want)
		}
	}
	if waiting := broker.Delivery().Waiting(); waiting != 1 {
		t.Errorf("%d deliveries wait for their stamp, want event 14's", waiting)
	}

	var unsent batchResult
	unsent.sent, unsent.published, unsent.firstID, unsent.lastID = 1, 1, 20, 20
	line.Reset()
	slog.New(slog.NewTextHandler(&line, nil)).Info(sentBatchMessage, sentBatchAttrs(uuid.Nil, unsent)...)
	if strings.Contains(line.String(), "commit_to_ack") {
		t.Errorf("a batch that delivered nothing on the bus path names a commit-to-ack time: %q", line.String())
	}
}
