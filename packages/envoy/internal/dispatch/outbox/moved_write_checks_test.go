package outbox

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/poolguard"
)

// movedWriteCase is one kept census row of a write this package's tests drive whose lock wait runs
// before its transaction begins: ready seeds what the write needs on a database of its own and
// answers that database and the case storetest.RunCheckCase drives on it.
type movedWriteCase struct {
	row   string
	ready func(t *testing.T) (*store.Store, storetest.CheckCase)
}

// movedWriteCases are the relay census slice's rows whose write is this package's, and the relay's
// fenced writes of an intent alone (relay/R16, relay/R17), whose wait is this package's fence.
var movedWriteCases = []movedWriteCase{
	{"relay/R16", fencedDeferCheck},
	{"relay/R17", fencedRetryCheck},
	{"relay/R18", cannotKeepCheck},
	{"relay/R19", keptExpiryCheck},
	{"relay/R20", abandonedSettleCheck},
	{"relay/R21", heldListRenewalCheck},
	{"relay/R23", heldListAdoptionCheck},
}

// Each moved write still makes, after its outside wait, the check it made under its lock before
// the wait moved: every case changes the checked state while the write waits and requires the
// exact answer the changed state calls for.
//
//nolint:paralleltest // RunCheckCase samples each write's wait for a whole lock try, a wall-clock bound.
func TestMovedWritesKeepTheirChecks(t *testing.T) {
	for _, row := range movedWriteCases {
		t.Run(row.row, func(t *testing.T) {
			database, check := row.ready(t)
			storetest.RunCheckCase(t, database, check)
		})
	}
}

// heldPublisherHoldRow is the publisher hold's row as one of duty's statements holds it, the
// statement a takeover of the hold writes it in.
var heldPublisherHoldRow = storetest.HeldWaitLock{
	Take: func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update duty_holds set expires_at = expires_at where name = $1`, publisherHold)
		return err
	},
	Statement: publisherHoldRowWait,
}

// takeHoldOver gives the publisher hold to another process in the holder's transaction.
func takeHoldOver(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `update duty_holds set holder = gen_random_uuid() where name = $1`, publisherHold)
	return err
}

// fencedAnswer is a fenced write's error as a case names it: fenced for the fence's refusal.
func fencedAnswer(err error) string {
	if errors.Is(err, errIntentFenced) {
		return "err=fenced"
	}
	return "err=" + storetest.CheckErr(err)
}

// fencedRig is a direct message to session, which the stand-in listener answers as answer, its one
// delivery intent, and the fence of an outbox that holds the publisher hold.
func fencedRig(t *testing.T, session, answer string) (*relayRig, model.DeliveryIntent, model.Fence) {
	t.Helper()
	listener := newStandInListener(t, map[string]string{session: answer}, nil)
	rig := newRelayRig(t, listener)
	message := rig.directMessage(t, session, "A direct message whose relay's fenced write meets a takeover.")
	intent := requireCommittedIntents(t, rig.database, message, 1)[0]
	deps := rig.deps(t)
	return rig, intent, intentFence(deps, holding(t, deps).instance, intent)
}

// fencedDeferCheck: a relay that finds another sender's live claim on its attempt defers its
// intent, fenced by the publisher hold, whose row one of duty's statements holds; that statement
// gives the hold to another process meanwhile. The deferral's fence reads the hold, refuses the
// write and the intent is not deferred.
func fencedDeferCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	rig, intent, fence := fencedRig(t, "s-defer", answersStored)
	if _, err := rig.database.Pool.Exec(context.Background(),
		`update message_deliveries set claimed_at = clock_timestamp() where message_id = $1 and attempt = 1`, intent.PostID); err != nil {
		t.Fatalf("give the attempt another sender's live claim: %v", err)
	}
	return rig.database, storetest.CheckCase{
		Row:  "relay/R16",
		Form: "fenced",
		Lock: heldPublisherHoldRow,
		Write: func(ctx context.Context) string {
			_, err := rig.relay(ctx, intent, nil, fence)
			var deferred bool
			if readErr := rig.database.Pool.QueryRow(ctx, `select next_attempt_at is not null from delivery_intents where id = $1`, intent.ID).Scan(&deferred); readErr != nil {
				return fencedAnswer(err) + " deferred=" + storetest.CheckErr(readErr)
			}
			return fmt.Sprintf("%s deferred=%t", fencedAnswer(err), deferred)
		},
		Change: takeHoldOver,
		Want:   "err=fenced deferred=false",
	}
}

// fencedRetryCheck: a relay whose send met a listener outage records the try, fenced by the
// publisher hold, whose row one of duty's statements holds; that statement gives the hold to
// another process meanwhile. The record's fence reads the hold, refuses the write and the try is
// not counted.
func fencedRetryCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	rig, intent, fence := fencedRig(t, "s-retry", answersOutage)
	return rig.database, storetest.CheckCase{
		Row:  "relay/R17",
		Form: "fenced",
		Lock: heldPublisherHoldRow,
		Write: func(ctx context.Context) string {
			outcome, err := rig.relay(ctx, intent, nil, fence)
			var tries int
			if readErr := rig.database.Pool.QueryRow(ctx, `select attempt_count from delivery_intents where id = $1`, intent.ID).Scan(&tries); readErr != nil {
				return fencedAnswer(err) + " tries=" + storetest.CheckErr(readErr)
			}
			return fmt.Sprintf("%s retry=%t tries=%d", fencedAnswer(err), outcome.Retry, tries)
		},
		Change: takeHoldOver,
		Want:   "err=fenced retry=false tries=0",
	}
}

// expiryRowsOf is event's rows of outbox_role_copy_expiries, keep_attempt:outcome in keep order
// (owed for one not settled), and its role.undelivered records, as a case's answer names them.
func expiryRowsOf(ctx context.Context, database *store.Store, eventID int64) string {
	var rows string
	var undelivered int
	if err := database.Pool.QueryRow(ctx, `
		select coalesce(string_agg(keep_attempt || ':' || coalesce(outcome, 'owed'), ',' order by keep_attempt), ''),
		       (select count(*) from events where type = $2 and (payload ->> 'event_id')::bigint = $1)
		from outbox_role_copy_expiries where event_id = $1`, eventID, model.RoleUndeliveredEventType).Scan(&rows, &undelivered); err != nil {
		return "expiries=" + storetest.CheckErr(err)
	}
	return fmt.Sprintf("expiries=%s undelivered=%d", rows, undelivered)
}

// cannotKeepCheck: the expiry pass records a copy of an event to a role that the stream no longer
// holds, holding the event's owner, whose holder records meanwhile that another copy of the event is
// owed a keep. The record reads the other copy and settles its row carried, ending nothing.
func cannotKeepCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	rig := newRoleRig(t)
	const role = "expiry-check"
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	outbox := holding(t, rig.deps())
	owedExpiry(t, rig.database, event.ID, role, 1, 999991, nil)
	return rig.database, storetest.CheckCase{
		Row:  "relay/R18",
		Form: "BeginHolding",
		Lock: storetest.HeldOwner(store.IssueOwner("T-1"), store.OwnerHoldStatement),
		Write: func(ctx context.Context) string {
			_, failed := outbox.passKeptExpiries(ctx, unfenced{})
			return fmt.Sprintf("failed=%t %s", failed, expiryRowsOf(ctx, rig.database, event.ID))
		},
		Change: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `
				insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, next_attempt_at)
				values ($1, $2, 2, 999992, $3, now() - interval '30 minutes', now() - interval '10 minutes', now() + interval '1 hour')`,
				event.ID, role, fmt.Sprintf("dispatch-%d", event.ID))
			return err
		},
		Want: "failed=false expiries=1:carried,2:owed undelivered=0",
	}
}

// keptExpiryCheck: the expiry pass records the end of the copy the listener kept of a comment's
// delivery to a role, holding the comment's owner, whose holder queues meanwhile a second attempt of
// the delivery under the same copy. The record settles every unanswered attempt the copy carried, the
// second among them.
func keptExpiryCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	rig := newRoleRig(t)
	const role = "kept-delivery-check"
	seedIssue(t, rig.database, "T-1", nil)
	post := seedRolePost(t, rig.database, listenerwire.DispatchPostComment, role)
	kept := keepDelivery(t, rig, role, post)
	envelope := envelopeOf(t, kept).EventID
	seedRoleAttempts(t, rig.database, post, role, roleAttempt{
		attempt: 1, delivery: "aside", session: sqlNull, envelope: envelope, state: model.DeliveryStateQueued, failure: sqlNull,
	})
	outbox := holding(t, rig.deps())
	expire(t, rig.client, role, kept)
	return rig.database, storetest.CheckCase{
		Row:  "relay/R19",
		Form: "BeginHolding",
		Lock: storetest.HeldOwner(store.IssueOwner("T-1"), store.OwnerHoldStatement),
		Write: func(ctx context.Context) string {
			_, failed := outbox.passKeptExpiries(ctx, unfenced{})
			var attempts string
			if err := rig.database.Pool.QueryRow(ctx, `
				select string_agg(attempt || ':' || state, ',' order by attempt) from comment_deliveries where comment_id = $1`,
				post.ID).Scan(&attempts); err != nil {
				return fmt.Sprintf("failed=%t attempts=%s", failed, storetest.CheckErr(err))
			}
			return fmt.Sprintf("failed=%t attempts=%s", failed, attempts)
		},
		Change: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `
				insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, envelope_id, state)
				values ($1, $2, 2, 'aside', null, $3, 'queued')`, post.ID, "role:"+role, envelope)
			return err
		},
		Want: "failed=false attempts=1:failed,2:failed",
	}
}

// abandonedSettleCheck: the outbox settles a mention attempt no sender ever claimed past the sweep
// window, holding the comment's owner, whose holder claims the attempt meanwhile. The settle's guard
// reads the claim and leaves the attempt pending.
func abandonedSettleCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	database := storetest.Open(t)
	deps := Deps{Store: database, Publisher: &recordingPublisher{}, Broker: events.NewBroker()}
	route := "session:s1"
	seedIssue(t, database, "T-1", &route)
	alice := model.Actor{Kind: "user", ID: "alice"}
	commentID := seedComment(t, database, "T-1", alice, "@s1 are you there?", nil)
	mentioning := appendEvent(t, database, deps.Broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{
			Comment: model.Comment{ID: commentID, IssueKey: new("T-1"), Body: "@s1 are you there?", Mentions: mentionOf("s1")},
		},
	})
	seedMentionDelivery(t, database, commentID, "s1", "abandoned")
	return database, storetest.CheckCase{
		Row:  "relay/R20",
		Form: "BeginHolding",
		Lock: storetest.HeldOwner(store.IssueOwner("T-1"), store.OwnerHoldStatement),
		Write: func(ctx context.Context) string {
			comment := mentionComment{ctx: poolguard.WithTransactionTracking(ctx), deps: deps, event: mentioning, id: commentID}
			_, err := comment.settleAbandoned(sessionMentions, "s1")
			var state string
			if readErr := database.Pool.QueryRow(ctx, `select state from comment_deliveries where comment_id = $1`, commentID).Scan(&state); readErr != nil {
				return fmt.Sprintf("err=%s attempt=%s", storetest.CheckErr(err), storetest.CheckErr(readErr))
			}
			return fmt.Sprintf("err=%s attempt=%s", storetest.CheckErr(err), state)
		},
		Change: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update comment_deliveries set claimed_at = clock_timestamp() where comment_id = $1`, commentID)
			return err
		},
		Want: "err=nil attempt=pending",
	}
}

// claimRenewed is whether post's intent carries a claim younger than the renewal's age, and its
// attempt's state, as a case's answer names them.
func claimRenewed(ctx context.Context, database *store.Store, post string) string {
	var renewed bool
	var state string
	if err := database.Pool.QueryRow(ctx, `
		select i.claimed_at > now() - make_interval(secs => $2), d.state
		from delivery_intents i join comment_deliveries d on d.comment_id = i.post_id and d.target = i.target and d.attempt = i.attempt
		where i.post_id = $1`, post, intentClaimRenewEvery.Seconds()).Scan(&renewed, &state); err != nil {
		return "claim=" + storetest.CheckErr(err)
	}
	return fmt.Sprintf("renewed=%t attempt=%s", renewed, state)
}

// heldListRenewalCheck: the claim renewal finds a comment list held and renews its due claims
// holding the list's owner, whose holder settles the mention's attempt meanwhile. The renewal reads
// the attempt under its row's lock and renews nothing.
func heldListRenewalCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	rig := newRenewalRig(t)
	comment := rig.mention(t, "RN-1")
	outbox := holdingOn(t, rig.database)
	return rig.database, storetest.CheckCase{
		Row:  "relay/R21",
		Form: "RunHolding",
		Lock: storetest.HeldOwner(store.IssueOwner("RN-1"), store.OwnerHoldStatement),
		Write: func(ctx context.Context) string {
			err := outbox.renewPendingIntentClaims(ctx, outbox.instance)
			return fmt.Sprintf("err=%s %s", storetest.CheckErr(err), claimRenewed(ctx, rig.database, comment))
		},
		Change: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update comment_deliveries set state = 'sent' where comment_id = $1`, comment)
			return err
		},
		Want: "err=nil renewed=false attempt=sent",
	}
}

// heldListAdoptionCheck: the adoption of an earlier build's mention attempt waits for the list's
// owner, whose holder claims the attempt meanwhile, as that build's sender does. The adoption reads
// the claim under the attempt row's lock and adopts nothing.
func heldListAdoptionCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	rig := newRenewalRig(t)
	comment, intent := rig.earlierBuildMention(t, "RN-1")
	outbox := holdingOn(t, rig.database)
	owner := store.IssueOwner("RN-1")
	return rig.database, storetest.CheckCase{
		Row:  "relay/R23",
		Form: "RunHolding",
		Lock: storetest.HeldOwner(owner, store.OwnerHoldStatement),
		Write: func(ctx context.Context) string {
			mine, took, err := outbox.adoptAttempt(ctx, intent, &owner)
			var intents int
			if readErr := rig.database.Pool.QueryRow(ctx, `select count(*) from delivery_intents where post_id = $1`, comment).Scan(&intents); readErr != nil {
				return fmt.Sprintf("err=%s intents=%s", storetest.CheckErr(err), storetest.CheckErr(readErr))
			}
			return fmt.Sprintf("err=%s mine=%t took=%t intents=%d", storetest.CheckErr(err), mine, took, intents)
		},
		Change: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update comment_deliveries set claimed_at = clock_timestamp() where comment_id = $1`, comment)
			return err
		},
		Want: "err=nil mine=true took=false intents=0",
	}
}
