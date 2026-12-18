package outbox

// Control rows for the frozen database clock in startRetryTest, on a scratch branch only and not
// part of any change. Both rows run retryShape, the rig of TestRunRetriesEventWhenRequiredAuthorRouteFails
// through startRetryTest's steps, and differ only in frozen, the one line this change adds. After
// the failed attempt the holder rests; the plant waits past the event's first back-off
// (retry.Delay(1)) and wakes the outbox, as some wake did on a loaded runner in run 49992374042.
// The row then waits for that wake's own scan, outbox.claims past its count at the rest, and for
// the rest after that scan, and only then runs the retry's check, so the check reads the event
// after the woken batch has run. Main's shape must fail at that check with CI's NULL read; this
// change's shape must pass every check of the row.

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func retryShape(t *testing.T, frozen bool) {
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

	// startRetryTest's steps, with its frozen clock under frozen.
	if frozen {
		outbox.deps.Store, _ = frozenDatabaseClock(t, outbox.deps.Store)
	}
	check := recordAttemptMoment(t, outbox.deps.Store)
	timers := clocktest.New(time.Time{})
	stop, atRest := runResting(t, outbox, timers)
	defer stop()

	waitFor(t, "issue topic publication despite a failing author route", func() bool {
		return len(publisher.all()) == 2 && publishedAt(t, database, event.ID) == nil
	})
	publisher.setFailTopic("")

	atRest("the holder resting after recording the failed attempt")
	before := outbox.claims.Load()
	time.Sleep(retry.Delay(1) + 500*time.Millisecond)
	select {
	case outbox.wake <- struct{}{}:
	default:
		t.Fatal("plant: a wake was already queued at the holder's rest")
	}
	waitFor(t, "the planted wake's scan", func() bool { return outbox.claims.Load() > before })
	atRest("the holder resting after the planted wake's scan")
	t.Logf("control: the planted wake's scan ran (claims %d to %d) and the holder rested; published before the retry: %v",
		before, outbox.claims.Load(), publishedAt(t, database, event.ID) != nil)

	// retryNow's steps after its own atRest, which the row has just passed.
	check(event.ID)
	plantRetry(t, outbox.deps.Store, timers, event.ID)
	waitFor(t, "retried publication once the author route succeeds", func() bool {
		return publishedAt(t, database, event.ID) != nil
	})
	items := publisher.all()
	if len(items) != 3 {
		t.Fatalf("published items after retry = %#v, want both issue subjects and the author route once each", items)
	}
	if items[0].Topic != "notifications.dispatch.issue.T-1.comment.created" {
		t.Fatalf("issue topic = %q, want notifications.dispatch.issue.T-1.comment.created", items[0].Topic)
	}
	if items[2].Topic != "notifications.agent.writer" {
		t.Fatalf("retried author route = %q, want notifications.agent.writer", items[2].Topic)
	}
}

// Main's shape: startRetryTest without the frozen clock. It must fail at check with CI's read.
func TestPlantRetryMainShapeFailsAtTheCheck(t *testing.T) {
	t.Parallel()
	retryShape(t, false)
	t.Error("control did not reproduce: main's shape passed the check after the woken batch ran")
}

// This change's shape: startRetryTest with the frozen clock. It must pass every check of the row.
func TestPlantRetryFixShapePassesAfterTheWokenBatch(t *testing.T) {
	t.Parallel()
	retryShape(t, true)
	t.Log("fixed: after the woken batch ran and the holder rested, the event waited for the row's retry")
}
