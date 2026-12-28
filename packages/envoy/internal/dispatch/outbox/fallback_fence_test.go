package outbox

import (
	"context"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

type deadlinePassingOnTopic struct {
	recordingPublisher
	topic  string
	passed atomic.Bool
}

func (p *deadlinePassingOnTopic) Deadline() time.Time {
	if p.passed.Load() {
		return passedDeadline
	}
	return openDeadline
}

func (p *deadlinePassingOnTopic) WindowUntil(deadline func() time.Time) bus.Sender {
	return deadlineWindow{Sender: p, deadline: deadline}
}

func (p *deadlinePassingOnTopic) PublishAsync(item contracts.Envelope) <-chan error {
	answer := p.recordingPublisher.PublishAsync(item)
	if item.Topic == p.topic {
		p.passed.Store(true)
	}
	return answer
}

func TestAFallbackPassRecordsACopyWhoseAnswerOutlastedTheHoldsDeadline(t *testing.T) {
	const sessionTopic = "notifications.agent.s1"
	var logged lockedBuffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))

	ctx := poolguard.WithTransactionTracking(context.Background())
	database := storetest.Open(t)
	publisher := &deadlinePassingOnTopic{topic: sessionTopic}
	deps := Deps{Store: database, Publisher: publisher, Broker: events.NewBroker()}
	commentID := seedHeldFallbackCopy(ctx, t, deps)

	bareOutbox(deps, holdingProcess(t, database)).publishFallbackCopies(ctx, publisher)

	if !publisher.passed.Load() {
		t.Fatalf("the pass sent nothing to %s, so the hold's deadline never passed during an answer and the test holds nothing; the pass logged:\n%s",
			sessionTopic, logged.String())
	}
	copies := topicsOf(publisher.all())[2:]
	if len(copies) != 1 || copies[0] != sessionTopic {
		t.Fatalf("the pass published %#v, want s1's copy alone: the window took it before the deadline passed; the pass logged:\n%s",
			copies, logged.String())
	}
	row := readHeldCopy(t, database, commentID, sessionTopic)
	if row.attempts != 0 || !row.settled || !row.published {
		t.Fatalf("the held copy has attempts=%d settled=%v published=%v, want it settled published with no attempt counted: "+
			"its send went out under the hold, so the answer is the hold's to record whenever it came; the pass logged:\n%s",
			row.attempts, row.settled, row.published, logged.String())
	}
	if logged := logged.String(); strings.Contains(logged, "was not recorded") {
		t.Fatalf("the pass left itself unrecorded, so the next holder sends the copy again:\n%s", logged)
	}
}

func TestAFallbackPassWhoseHoldAnotherProcessTookRecordsNothing(t *testing.T) {
	const sessionTopic = "notifications.agent.s1"
	for _, tc := range []struct {
		name string
		lose func(t *testing.T, database *store.Store)
	}{
		{
			name: "another process takes the hold over",
			lose: func(t *testing.T, database *store.Store) { holdRow(t, database, uuid.New()) },
		},
		{
			name: "the hold lapses with nobody taking it",
			lose: func(t *testing.T, database *store.Store) {
				t.Helper()
				if _, err := database.Pool.Exec(context.Background(),
					`update duty_holds set expires_at = now() - interval '1 second' where name = $1`, publisherHold); err != nil {
					t.Errorf("let the publisher hold lapse: %v", err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logged lockedBuffer
			logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))

			ctx := poolguard.WithTransactionTracking(context.Background())
			database := storetest.Open(t)
			publisher := &takeoverPublisher{topic: sessionTopic}
			deps := Deps{Store: database, Publisher: publisher, Broker: events.NewBroker()}
			commentID := seedHeldFallbackCopy(ctx, t, deps)
			var lost atomic.Bool
			publisher.takeOver = func() {
				lost.Store(true)
				tc.lose(t, database)
			}

			before := databaseNow(t, database)
			bareOutbox(deps, holdingProcess(t, database)).publishFallbackCopies(ctx, unfenced{})
			after := databaseNow(t, database)

			if !lost.Load() {
				t.Fatalf("the pass published no copy, so the hold was never taken from it and the test holds nothing; the pass logged:\n%s",
					logged.String())
			}
			row := readHeldCopy(t, database, commentID, sessionTopic)
			if row.attempts != 0 || row.settled || row.published || row.due == nil {
				t.Fatalf("the held copy has attempts=%d settled=%v published=%v next_attempt_at=%v, want it as the claim "+
					"left it: unsettled, unpublished, no attempt counted, for the pass of whoever holds the hold now; the pass logged:\n%s",
					row.attempts, row.settled, row.published, row.due, logged.String())
			}
			if row.due.Before(before.Add(fallbackClaim)) || row.due.After(after.Add(fallbackClaim)) {
				t.Fatalf("the held copy is due at %v, want the claim the pass took, fallbackClaim = %v out: a row the "+
					"record passed over is claimable again when that claim lapses, not stranded and not released early",
					*row.due, fallbackClaim)
			}
		})
	}
}

func TestAFallbackPassWhoseHoldAnotherProcessTookBeforeItsClaimRecordsNothing(t *testing.T) {
	const sessionTopic = "notifications.agent.s1"
	var logged lockedBuffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))

	ctx := poolguard.WithTransactionTracking(context.Background())
	database := storetest.Open(t)
	publisher := &recordingPublisher{}
	deps := Deps{Store: database, Publisher: publisher, Broker: events.NewBroker()}
	commentID := seedHeldFallbackCopy(ctx, t, deps)
	stale := holdingProcess(t, database)
	holdRow(t, database, uuid.New())

	before := databaseNow(t, database)
	bareOutbox(deps, stale).publishFallbackCopies(ctx, unfenced{})
	after := databaseNow(t, database)

	if copies := topicsOf(publisher.all())[2:]; len(copies) != 1 || copies[0] != sessionTopic {
		t.Fatalf("the pass published %#v, want s1's copy alone: the pass whose record the guard must refuse is one "+
			"that claimed and sent; the pass logged:\n%s", copies, logged.String())
	}
	row := readHeldCopy(t, database, commentID, sessionTopic)
	if row.attempts != 0 || row.settled || row.published || row.due == nil {
		t.Fatalf("the held copy has attempts=%d settled=%v published=%v next_attempt_at=%v, want it as the claim "+
			"left it: the hold was another process's before this pass claimed, so what the pass came to is that "+
			"process's own pass to decide; the pass logged:\n%s",
			row.attempts, row.settled, row.published, row.due, logged.String())
	}
	if row.due.Before(before.Add(fallbackClaim)) || row.due.After(after.Add(fallbackClaim)) {
		t.Fatalf("the held copy is due at %v, want the claim the pass took, fallbackClaim = %v out: a row the "+
			"record passed over is claimable again when that claim lapses, not stranded and not released early",
			*row.due, fallbackClaim)
	}
}

type resumedPastTheDeadline struct{}

func (resumedPastTheDeadline) Deadline() time.Time { return passedDeadline }

func TestAFallbackPassResumedPastItsHoldsDeadlineClaimsNothing(t *testing.T) {
	const sessionTopic = "notifications.agent.s1"
	var logged lockedBuffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))

	ctx := poolguard.WithTransactionTracking(context.Background())
	database := storetest.Open(t)
	publisher := &recordingPublisher{}
	deps := Deps{Store: database, Publisher: publisher, Broker: events.NewBroker()}
	commentID := seedHeldFallbackCopy(ctx, t, deps)
	if _, err := database.Pool.Exec(ctx,
		`update comment_deliveries set state = 'sent' where comment_id = $1`, commentID); err != nil {
		t.Fatalf("settle the resend of the mention: %v", err)
	}
	held := readHeldCopy(t, database, commentID, sessionTopic)

	full, failed, _ := bareOutbox(deps, holdingProcess(t, database)).publishFallbackCopies(ctx, resumedPastTheDeadline{})

	if full || failed {
		t.Fatalf("the pass reports full=%v failed=%v, want neither: it claimed no row and no statement of it failed",
			full, failed)
	}
	if copies := topicsOf(publisher.all())[2:]; len(copies) != 0 {
		t.Fatalf("the pass published %#v past its hold's deadline, want nothing sent: the window refuses every one "+
			"of them anyway; the pass logged:\n%s", copies, logged.String())
	}
	row := readHeldCopy(t, database, commentID, sessionTopic)
	switch {
	case row.attempts != held.attempts || row.settled || row.published:
		t.Fatalf("the held copy has attempts=%d settled=%v published=%v, want it as the scan left it, attempts=%d "+
			"and undecided: a pass past its hold's deadline decides no row; the pass logged:\n%s",
			row.attempts, row.settled, row.published, held.attempts, logged.String())
	case (row.due == nil) != (held.due == nil), row.due != nil && !row.due.Equal(*held.due):
		t.Fatalf("the held copy is due at %v, want the %v the scan left it: a pass past its hold's deadline claims "+
			"no row, so the row is the live holder's pass's now and not held out of it for fallbackClaim = %v",
			row.due, held.due, fallbackClaim)
	}
	bareOutbox(deps, holdingProcess(t, database)).publishFallbackCopies(ctx, unfenced{})
	if settled := readHeldCopy(t, database, commentID, sessionTopic); !settled.settled || settled.published {
		t.Fatalf("the holder's own pass left the held copy settled=%v published=%v, want it settled with nothing "+
			"published: the row the pass past its deadline left alone is this one's to decide; the passes logged:\n%s",
			settled.settled, settled.published, logged.String())
	}
}

func TestAFallbackPassWhoseHoldLapsedBeforeItsClaimRecordsNothingBesideItsNextHolder(t *testing.T) {
	const sessionTopic = "notifications.agent.s1"
	var logged lockedBuffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))

	ctx := poolguard.WithTransactionTracking(context.Background())
	database := storetest.Open(t)
	publisher := &takeoverPublisher{topic: sessionTopic}
	deps := Deps{Store: database, Publisher: publisher, Broker: events.NewBroker()}
	commentID := seedHeldFallbackCopy(ctx, t, deps)
	stale := holdingProcess(t, database)
	if _, err := database.Pool.Exec(ctx,
		`update duty_holds set expires_at = now() - interval '1 second' where name = $1`, publisherHold); err != nil {
		t.Fatalf("let the publisher hold lapse before the pass claims: %v", err)
	}
	var took atomic.Bool
	publisher.takeOver = func() {
		took.Store(true)
		holdRow(t, database, uuid.New())
	}

	before := databaseNow(t, database)
	bareOutbox(deps, stale).publishFallbackCopies(ctx, unfenced{})
	after := databaseNow(t, database)

	if !took.Load() {
		t.Fatalf("the pass published no copy, so nobody took the lapsed hold while it sent and the test holds "+
			"nothing; the pass logged:\n%s", logged.String())
	}
	row := readHeldCopy(t, database, commentID, sessionTopic)
	if row.attempts != 0 || row.settled || row.published || row.due == nil {
		t.Fatalf("the held copy has attempts=%d settled=%v published=%v next_attempt_at=%v, want it as the claim "+
			"left it: the pass held nothing when it claimed, so what it came to is the pass's of whoever holds the "+
			"hold now; the pass logged:\n%s",
			row.attempts, row.settled, row.published, row.due, logged.String())
	}
	if row.due.Before(before.Add(fallbackClaim)) || row.due.After(after.Add(fallbackClaim)) {
		t.Fatalf("the held copy is due at %v, want the claim the pass took, fallbackClaim = %v out: a row the "+
			"record passed over is claimable again when that claim lapses, not stranded and not released early",
			*row.due, fallbackClaim)
	}
}
