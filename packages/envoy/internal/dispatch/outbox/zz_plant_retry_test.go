package outbox

// Control rows for the frozen database clock in startRetryTest, on a scratch branch only and not
// part of any change. plantLateWake waits past the event's first back-off and wakes the outbox, as
// some wake did on a loaded runner in run 49992374042: on the moving clock the event is then due
// and the woken batch publishes it with no retry of the row's; on the frozen clock it is not due.

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func plantLateWake(outbox *Outbox) {
	time.Sleep(retry.Delay(1) + 500*time.Millisecond)
	select {
	case outbox.wake <- struct{}{}:
	default:
	}
}

// Main's shape: the outbox on the moving database clock, the row's start as startRetryTest had it.
func TestPlantRetryMainShapeAWakePublishesTheEventBeforeTheRetry(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	root := seedComment(t, database, "T-1", model.Actor{Kind: "session", ID: "writer"}, "Draft", nil)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"),
		Type:     "comment.created",
		Actor:    model.Actor{Kind: "user", ID: "alice"},
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: "reply", IssueKey: new("T-1"), Body: "Reviewed", ReplyTo: &root,
		}},
	})
	publisher := &recordingPublisher{failTopic: "notifications.agent.writer"}
	outbox := outboxOn(database, publisher, broker)
	_ = recordAttemptMoment(t, database)
	stop, atRest := runResting(t, outbox, clocktest.New(time.Time{}))
	defer stop()
	waitFor(t, "issue topic publication despite a failing author route", func() bool {
		return len(publisher.all()) == 2 && publishedAt(t, database, event.ID) == nil
	})
	publisher.setFailTopic("")
	atRest("the holder resting after recording the failed attempt")
	plantLateWake(outbox)
	waitFor(t, "the event published by the woken batch, with no retry of the row's", func() bool {
		return publishedAt(t, database, event.ID) != nil
	})
	t.Log("reproduced: on the moving clock a wake's batch published the event before the row's retry, so its next_attempt_at is NULL, CI's read")
}

// This change's shape: the same rig through startRetryTest, now on the frozen clock, and the same
// late wake before the row's retry. The row's checks must all pass.
func TestPlantRetryFixShapeTheWokenBatchLeavesTheEventToTheRetry(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	root := seedComment(t, database, "T-1", model.Actor{Kind: "session", ID: "writer"}, "Draft", nil)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"),
		Type:     "comment.created",
		Actor:    model.Actor{Kind: "user", ID: "alice"},
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: "reply", IssueKey: new("T-1"), Body: "Reviewed", ReplyTo: &root,
		}},
	})
	publisher := &recordingPublisher{failTopic: "notifications.agent.writer"}
	outbox := outboxOn(database, publisher, broker)
	stop, retryNow := startRetryTest(t, outbox)
	defer stop()
	waitFor(t, "issue topic publication despite a failing author route", func() bool {
		return len(publisher.all()) == 2 && publishedAt(t, database, event.ID) == nil
	})
	publisher.setFailTopic("")
	plantLateWake(outbox)
	retryNow(event.ID)
	waitFor(t, "retried publication once the author route succeeds", func() bool {
		return publishedAt(t, database, event.ID) != nil
	})
	if items := publisher.all(); len(items) != 3 || items[2].Topic != "notifications.agent.writer" {
		t.Fatalf("published items after retry = %#v, want both issue subjects and the author route once each", items)
	}
	t.Log("fixed: the woken batch left the event to the row's retry")
}
