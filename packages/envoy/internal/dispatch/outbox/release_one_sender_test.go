package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/attempts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func (rig *relayRig) directPost(t *testing.T, session, body string) string {
	t.Helper()
	return createdID(t, "the direct post "+body, dispatchAs(t, rig.handler, "POST", "/api/v2/agents/"+session+"/comments",
		map[string]any{"body": body, "delivery": "steer"}))
}

func dueIntentOf(t *testing.T, outbox *Outbox, wanted model.DeliveryIntent) (model.DeliveryIntent, bool) {
	t.Helper()
	intents, err := outbox.loadDuePassIntents(context.Background(), true, nil)
	if err != nil {
		t.Fatalf("read the due delivery intents: %v", err)
	}
	for _, intent := range intents {
		if attempts.KeyOf(intent) == attempts.KeyOf(wanted) {
			return intent, true
		}
	}
	return model.DeliveryIntent{}, false
}

func dateIntent(t *testing.T, database *store.Store, id string, committed, created, firstTried float64) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		with intent as (
			update delivery_intents set created_at = now() - make_interval(secs => $2::float8 * 3600),
			       first_tried_at = case when $4::float8 < 0 then null else now() - make_interval(secs => $4::float8 * 3600) end,
			       next_attempt_at = null
			where id = $1
			returning post_id, target, attempt
		)
		update comment_deliveries d set created_at = now() - make_interval(secs => $3::float8 * 3600)
		from intent where d.comment_id = intent.post_id and d.target = intent.target and d.attempt = intent.attempt`,
		id, committed, created, firstTried); err != nil {
		t.Fatalf("date the delivery intent %s: %v", id, err)
	}
}

// TestTheRelayGivesUpNoIntentBeforeItsBound: one bound for both builds. An intent first tried
// within IntentMaxRetryAge of its commit is settled failed at its commit plus IntentMaxRetryAge
// with no further send; any other intent - one never tried, or one first tried at 48 h, as after a
// long rollback - keeps its window bound, the earlier of its commit and its attempt's
// creation plus the duplicate window (72 h), and is tried until then and settled failed with no
// send once past it, tried or not; the bound of an attempt that was put in the queue long after it
// opened counts from its opening. Each give-up names the bound that applied. A relay that read 24 h from
// the commit for every intent fails the 71 h and the 60 h rows; one that read 72 h for every
// intent fails the IntentMaxRetryAge rows.
//
// Each site that reads an intent's expiry has a row whose clock is set from IntentMaxRetryAge,
// so a site that spells its own copy of that bound fails its row once the constant moves: the
// pass's past-bound read (an intent backed off across its bound is read and settled at it), the
// relay's check before its send (an intent whose turn opens past its bound) and its retry rule (no
// retry whose next try starts past the bound).
func TestTheRelayGivesUpNoIntentBeforeItsBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const session, backedOff, failing = "s-bound", "s-bound-backed-off", "s-bound-failing"
	listener := newStandInListener(t, map[string]string{
		session: answersStored, backedOff: answersStored, failing: answersOutage,
	}, nil)
	rig := newRelayRig(t, listener)
	outbox := New(rig.deps(t))
	day := model.IntentMaxRetryAge.Hours()
	dayHours := strconv.Itoa(int(model.IntentMaxRetryAge / time.Hour))
	relay := func(t *testing.T, intent model.DeliveryIntent) {
		t.Helper()
		if _, err := rig.relay(ctx, intent, nil, model.Fence{}); err != nil {
			t.Fatalf("relay the intent: %v", err)
		}
	}
	requireDueInsideBound := func(t *testing.T, intent model.DeliveryIntent) model.DeliveryIntent {
		t.Helper()
		due, read := dueIntentOf(t, outbox, intent)
		if !read || due.PastBound {
			t.Fatalf("the intent read %+v, want it due inside its bound", due)
		}
		return due
	}
	requireGaveUp := func(t *testing.T, intent model.DeliveryIntent, hours string) {
		t.Helper()
		settled := intentByID(t, rig.database, intent.ID)
		sends := listener.sendsUnder(intent.DedupeID)
		if settled.State != model.IntentFailed || len(sends) != 0 || settled.LastError == nil ||
			!strings.Contains(*settled.LastError, hours+" hours") {
			t.Errorf("the intent settled %+v (error %v) after %d sends, want failed with no send, naming %s hours",
				settled, settled.LastError, len(sends), hours)
		}
	}
	for _, row := range []struct {
		name                           string
		committed, created, firstTried float64
		sent                           bool
		hours                          string
	}{
		{"an untried intent at 71 h is tried", 71, 71, -1, true, ""},
		{"an untried intent at 72 h is settled failed", 72, 72, -1, false, "72"},
		{"an intent first tried at 1 h is settled failed at IntentMaxRetryAge", day, day, day - 1, false, dayHours},
		{"an intent first tried at 48 h is tried at 60 h", 60, 60, 12, true, ""},
		{"an intent first tried at 48 h is settled failed at 72 h though tried", 72, 72, 24, false, "72"},
		{"the bound of an attempt queued 71 h after it opened counts from its opening", 1, 72, -1, false, "72"},
	} {
		t.Run(row.name, func(t *testing.T) {
			post := rig.directPost(t, session, "A direct post: "+row.name)
			intent := requireCommittedIntents(t, rig.database, post, 1)[0]
			dateIntent(t, rig.database, intent.ID, row.committed, row.created, row.firstTried)
			due, read := dueIntentOf(t, outbox, intent)
			if !read {
				t.Fatalf("the intent pass does not read the intent %s", intent.ID)
			}
			relay(t, due)
			if !row.sent {
				requireGaveUp(t, intent, row.hours)
				return
			}
			settled := intentByID(t, rig.database, intent.ID)
			if sends := listener.sendsUnder(intent.DedupeID); settled.State != model.IntentSent || len(sends) != 1 {
				t.Errorf("the intent settled %+v after %d sends, want sent once", settled, len(sends))
			}
		})
	}
	t.Run("an intent first tried at 1 h and backed off across IntentMaxRetryAge is settled failed at it", func(t *testing.T) {
		post := rig.directPost(t, backedOff, "A direct post backed off across its bound")
		intent := requireCommittedIntents(t, rig.database, post, 1)[0]
		dateIntent(t, rig.database, intent.ID, day, day, day-1)
		if _, err := rig.database.Pool.Exec(ctx, `
			update delivery_intents set next_attempt_at = now() + interval '1 hour' where id = $1`, intent.ID); err != nil {
			t.Fatalf("back the intent off: %v", err)
		}
		due, read := dueIntentOf(t, outbox, intent)
		if !read || !due.PastBound {
			t.Fatalf("the intent pass read %+v (read %v), want it read past its bound while it is backed off", due, read)
		}
		relay(t, due)
		requireGaveUp(t, intent, dayHours)
	})
	t.Run("an intent first tried at 1 h that waited for its turn across IntentMaxRetryAge", func(t *testing.T) {
		post := rig.directPost(t, session, "A direct post that waits for its turn")
		intent := requireCommittedIntents(t, rig.database, post, 1)[0]
		dateIntent(t, rig.database, intent.ID, day-0.01, day-0.01, day-1.01)
		due := requireDueInsideBound(t, intent)
		dateIntent(t, rig.database, intent.ID, day+0.01, day+0.01, day-0.99)
		due.CreatedAt = due.CreatedAt.Add(-time.Minute)
		first := due.CreatedAt.Add(time.Hour)
		due.FirstTriedAt = &first
		relay(t, due)
		requireGaveUp(t, intent, dayHours)
	})
	t.Run("an intent first tried at 1 h whose next try would start past IntentMaxRetryAge", func(t *testing.T) {
		const tries = 10
		post := rig.directPost(t, failing, "A direct post whose send fails near its bound")
		intent := requireCommittedIntents(t, rig.database, post, 1)[0]
		committed := (model.IntentMaxRetryAge - retry.Delay(tries+1)/2).Hours()
		dateIntent(t, rig.database, intent.ID, committed, committed, committed-1)
		if _, err := rig.database.Pool.Exec(ctx, `update delivery_intents set attempt_count = $2 where id = $1`,
			intent.ID, tries); err != nil {
			t.Fatalf("count the intent's earlier tries: %v", err)
		}
		relay(t, requireDueInsideBound(t, intent))
		settled := intentByID(t, rig.database, intent.ID)
		sends := listener.sendsUnder(intent.DedupeID)
		if settled.State != model.IntentFailed || settled.NextAttemptAt != nil || len(sends) != 1 || sends[0].answered != sendOutage {
			t.Errorf("the intent reads %+v after the sends %v, want failed after its one failed send, with no try set after it",
				settled, sends)
		}
	})
}

// TestReleaseOneSendsAtOnceWhatAnOlderProcessOpened: a message intent that a process of the release
// before committed under its own live claim is sent once by the first pass of the process that holds
// the outbox, under the key the older process sends it by, whether or not that process still serves.
//
// If this test fails because it is brittle, delete it.
func TestReleaseOneSendsAtOnceWhatAnOlderProcessOpened(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const session = "s-older-intent"
	listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
	rig := newRelayRig(t, listener)
	box := holding(t, rig.deps(t))
	message := rig.baseDirectMessage(t, session, "A message the older process has just committed.")
	intent := requireCommittedIntents(t, rig.database, message, 1)[0]
	if intent.PostKind != model.IntentPostMessage {
		t.Fatalf("the older process committed a %s intent, want a message intent", intent.PostKind)
	}
	if _, err := rig.database.Pool.Exec(ctx, `update event_delivery_state set published_at = now() where id = $1`, *intent.EventID); err != nil {
		t.Fatalf("publish the message's event: %v", err)
	}
	if pass := box.relayDueIntents(ctx, unfenced{}); pass.failed || pass.fenced {
		t.Fatalf("the pass failed=%v fenced=%v", pass.failed, pass.fenced)
	}
	if sends := listener.sendsUnder(intent.DedupeID); len(sends) != 1 || sends[0].answered != sendStored {
		t.Errorf("the pass sent %v under the message's key %s, want one stored send", sends, intent.DedupeID)
	}
	if attempt := messageAttempt(t, rig.database, message, 1); attempt.state != model.DeliveryStateSent {
		t.Errorf("the message's own attempt reads %+v, want sent", attempt)
	}
}

func holdLostAfterTheSend(listener *standInListener, key string) model.Fence {
	return model.Fence{
		Hold: func(context.Context, pgx.Tx) error {
			if len(listener.sendsUnder(key)) != 0 {
				return errors.New("the publisher hold was lost")
			}
			return nil
		},
	}
}

// TestAnAttemptWithTwoRowsInTheOldQueueIsSentOnce: an older build could store a second row in
// delivery_intents for one attempt, under a key of its own. The attempt keeps the key of the row
// that came first, so it is sent once under that key and never under the other, also where a send
// under it went out already and its outcome was lost.
func TestAnAttemptWithTwoRowsInTheOldQueueIsSentOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const session = "s-twice"
	listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
	rig := newRelayRig(t, listener)
	box := holding(t, rig.deps(t))
	for _, tried := range []bool{false, true} {
		t.Run(fmt.Sprintf("sent once already %t", tried), func(t *testing.T) {
			message := rig.baseDirectMessage(t, session, fmt.Sprintf("A message with two rows, sent %t", tried))
			first := requireCommittedIntents(t, rig.database, message, 1)[0]
			if tried {
				if _, err := rig.relay(ctx, first, nil, holdLostAfterTheSend(listener, first.DedupeID)); err == nil {
					t.Fatal("the first relay settled, want its settle fenced")
				}
				if sends := listener.sendsUnder(first.DedupeID); len(sends) != 1 || sends[0].answered != sendStored {
					t.Fatalf("the first relay sent %v, want one stored send", sends)
				}
			}
			var second string
			if err := rig.database.Pool.QueryRow(ctx, `
				insert into delivery_intents (`+storetest.DeliveryIntentColumns+`, created_at)
				select 'comment', post_id, target, attempt, null, event_owner, 0, addressee, 'mention', delivery, connected_only,
				       post_id::text || ':' || target || ':' || delivery, claimed_at, created_at - interval '1 minute'
				from delivery_intents where id = $1
				returning dedupe_id`, first.ID).Scan(&second); err != nil {
				t.Fatalf("write the attempt's second row: %v", err)
			}
			seedExec(t, rig.database, "the message's event as published", `update event_delivery_state set published_at = now() where id = $1`, *first.EventID)
			for range 2 {
				if pass := box.relayDueIntents(ctx, unfenced{}); pass.failed || pass.fenced {
					t.Fatalf("the intent pass failed=%v fenced=%v", pass.failed, pass.fenced)
				}
			}
			if settled := intentByID(t, rig.database, first.ID); settled.State != model.IntentSent {
				t.Errorf("the first row settled %+v, want sent", settled)
			}
			if sends := listener.sendsUnder(second); len(sends) != 0 {
				t.Errorf("the listener took %v under the second row's key %q, want none", sends, second)
			}
			if copies := countOfCopies(listener.lanes.of(session), sendOf(first.DedupeID)); copies != 1 {
				t.Errorf("%s's subject holds %d copies under the first row's key, want the post once", session, copies)
			}
		})
	}
}

// TestAWaitingAttemptIsNotSentOnceALaterOneWasDelivered: of a message's two attempts, the first
// still waits when the listener takes the second, and whichever build opened the second, the
// first's relay refuses it: the attempt is failed, with no send.
//
// If this test fails because it is brittle, delete it.
func TestAWaitingAttemptIsNotSentOnceALaterOneWasDelivered(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const session = "s-latest"
	listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
	rig := newRelayRig(t, listener)
	outbox := New(rig.deps(t))
	for _, row := range []struct{ name, later string }{
		{"the older build opened the later one", `
			insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
			values ($1, 2, 'btw', $2, 'sent', '{"kind":"user","id":"alice"}')`},
		{"release 1 opened the later one", `
			insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, requested_by)
			values ($1, 'session:' || $2, 2, 'btw', $2, 'sent', '{"kind":"user","id":"alice"}')`},
	} {
		t.Run(row.name, func(t *testing.T) {
			message := rig.baseDirectMessage(t, session, "A message somebody retries: "+row.name)
			waiting := requireCommittedIntents(t, rig.database, message, 1)[0]
			if _, err := rig.database.Pool.Exec(ctx, row.later, message, session); err != nil {
				t.Fatalf("open the later attempt: %v", err)
			}
			due, read := dueIntentOf(t, outbox, waiting)
			if !read {
				t.Fatalf("the pass does not read the waiting attempt's intent")
			}
			if _, err := rig.relay(ctx, due, nil, model.Fence{}); err != nil {
				t.Fatalf("relay the waiting intent: %v", err)
			}
			settled := intentByID(t, rig.database, waiting.ID)
			var attempt string
			if err := rig.database.Pool.QueryRow(ctx, `select state from comment_deliveries where comment_id = $1 and attempt = 1`, message).Scan(&attempt); err != nil {
				t.Fatalf("read the waiting attempt: %v", err)
			}
			if sends := listener.sendsUnder(waiting.DedupeID); settled.State != model.IntentRefused || attempt != model.DeliveryStateFailed || len(sends) != 0 {
				t.Errorf("the waiting attempt is %q and its intent settled %+v after %d sends, want the attempt failed, the intent refused and no send",
					attempt, settled, len(sends))
			}
		})
	}
}

// TestACarriedPostsAttemptFrameIsBuiltFromItsRow: a carried post has only message.* events, so
// the frame release 1 sends for its attempt is a comment.created built from the comment row: id and
// seq 0, not notifying, its author as actor and its creation as created_at, its issue and its
// project for a carried targeted issue message (so a plugin answers it at the comment reply route)
// and none for a carried direct message, whose payload names its session; the delivery line names
// the comment and the attempt. A relay that looked for a stored comment.created sends nothing for a
// carried post.
func TestACarriedPostsAttemptFrameIsBuiltFromItsRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const session = "s-frame"
	listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
	rig := newRelayRig(t, listener)
	for _, row := range []struct {
		name, issue, project string
	}{
		{"a carried targeted issue message", relayIssue, "TT"},
		{"a carried direct message", "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			var carried string
			if err := rig.database.Pool.QueryRow(ctx, `
				insert into messages (issue_key, author, body, target) values (nullif($1, ''), '{"kind":"user","id":"alice"}', 'A carried post.', 'session:'||$2)
				returning id::text`, row.issue, session).Scan(&carried); err != nil {
				t.Fatalf("write a base message: %v", err)
			}
			if _, err := rig.database.Pool.Exec(ctx, `
				insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
				values ($1, 1, 'steer', $2, 'sent', '{"kind":"user","id":"alice"}')`, carried, session); err != nil {
				t.Fatalf("write its sent attempt: %v", err)
			}
			retried := dispatchAs(t, rig.handler, "POST", "/api/v1/comments/"+carried+"/deliveries", map[string]any{"delivery": "steer"})
			attempt := createdAttempt(t, "a release-1 Retry of the carried post", retried)
			var intent model.DeliveryIntent
			for _, candidate := range intentsOfPost(t, rig.database, carried) {
				if candidate.PostKind == model.IntentPostComment && candidate.Attempt == attempt {
					intent = candidate
				}
			}
			if intent.ID == "" {
				t.Fatalf("the Retry committed no comment intent of attempt %d", attempt)
			}
			if settled := awaitIntentSettledBy(t, rig, intent); settled.State != model.IntentSent {
				t.Fatalf("the Retry's intent settled %+v, want sent", settled)
			}
			sends := listener.sendsUnder(intent.DedupeID)
			if len(sends) != 1 {
				t.Fatalf("the Retry was sent %v, want once", sends)
			}
			var frame struct {
				Event struct {
					ID        int64           `json:"id"`
					Seq       int64           `json:"seq"`
					Type      string          `json:"type"`
					IssueKey  *string         `json:"issue_key"`
					Artifact  *string         `json:"artifact_id"`
					Project   string          `json:"project"`
					Notify    bool            `json:"notify"`
					Actor     model.Actor     `json:"actor"`
					CreatedAt time.Time       `json:"created_at"`
					Payload   json.RawMessage `json:"payload"`
				} `json:"event"`
				Delivery map[string]any `json:"delivery"`
			}
			if err := json.Unmarshal([]byte(sends[0].frame), &frame); err != nil {
				t.Fatalf("decode the frame %s: %v", sends[0].frame, err)
			}
			var payload struct {
				ID              string  `json:"id"`
				IssueKey        *string `json:"issue_key"`
				DirectSessionID *string `json:"direct_session_id"`
			}
			if err := json.Unmarshal(frame.Event.Payload, &payload); err != nil {
				t.Fatalf("decode the frame's payload: %v", err)
			}
			wantIssue := (*string)(nil)
			if row.issue != "" {
				wantIssue = &row.issue
			}
			if frame.Event.Type != "comment.created" || frame.Event.ID != 0 || frame.Event.Seq != 0 || frame.Event.Notify ||
				frame.Event.Actor.ID != "alice" || frame.Event.CreatedAt.IsZero() || frame.Event.Artifact != nil ||
				!equalString(frame.Event.IssueKey, wantIssue) || frame.Event.Project != row.project ||
				payload.ID != carried || !equalString(payload.IssueKey, wantIssue) {
				t.Errorf("the frame's event = %+v, payload %s; want a comment.created of the row with issue %v and project %q",
					frame.Event, frame.Event.Payload, wantIssue, row.project)
			}
			if row.issue == "" && (payload.DirectSessionID == nil || *payload.DirectSessionID != session) {
				t.Errorf("the carried direct message's payload names direct_session_id %v, want %s", payload.DirectSessionID, session)
			}
			if frame.Delivery["comment_id"] != carried || frame.Delivery["attempt"] != float64(attempt) || frame.Delivery["target"] != "session:"+session {
				t.Errorf("the frame's delivery = %v, want comment %s attempt %d to session:%s", frame.Delivery, carried, attempt, session)
			}
		})
	}
}

func equalString(a, b *string) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}

func awaitIntentSettledBy(t *testing.T, rig *relayRig, intent model.DeliveryIntent) model.DeliveryIntent {
	t.Helper()
	for range 4 {
		if current := intentByID(t, rig.database, intent.ID); current.State != model.IntentPending {
			return current
		}
		if _, err := rig.relay(context.Background(), intentByID(t, rig.database, intent.ID), nil, model.Fence{}); err != nil {
			t.Fatalf("relay %s: %v", intent.ID, err)
		}
	}
	return intentByID(t, rig.database, intent.ID)
}
