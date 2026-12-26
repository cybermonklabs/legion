package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// directPost posts alice's direct post of body to session, delivered steer, and answers its id.
func (rig *relayRig) directPost(t *testing.T, session, body string) string {
	t.Helper()
	return createdID(t, "the direct post "+body, dispatchAs(t, rig.handler, "POST", "/api/v1/agents/"+session+"/comments",
		map[string]any{"body": body, "delivery": "steer"}))
}

// dueIntent reads intent as the intent pass reads it now, its bound on the database's clock, or
// false where the pass does not read it.
func dueIntentOf(t *testing.T, outbox *Outbox, id string) (model.DeliveryIntent, bool) {
	t.Helper()
	earlier, err := outbox.deps.earlierCommentPosts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	intents, err := outbox.loadDuePassIntents(context.Background(), true, earlier)
	if err != nil {
		t.Fatalf("read the due delivery intents: %v", err)
	}
	for _, intent := range intents {
		if intent.ID == id {
			return intent, true
		}
	}
	return model.DeliveryIntent{}, false
}

// ageIntent moves intent's commit, its attempt's creation and its first try back by the hours
// given, as the database's clock moved ahead reads them; a negative first try leaves it untried.
func ageIntent(t *testing.T, database *store.Store, id string, committed, created, firstTried float64) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		with intent as (
			update delivery_intents set created_at = now() - make_interval(secs => $2::float8 * 3600),
			       first_tried_at = case when $4::float8 < 0 then null else now() - make_interval(secs => $4::float8 * 3600) end,
			       next_attempt_at = null
			where id = $1
			returning post_kind, post_id, target, attempt
		)
		update comment_deliveries d set created_at = now() - make_interval(secs => $3::float8 * 3600)
		from intent where `+model.IntentAttemptSQL("intent", "d"),
		id, committed, created, firstTried); err != nil {
		t.Fatalf("age the delivery intent %s: %v", id, err)
	}
}

// TestTheRelayGivesUpNoIntentBeforeItsBound: one bound for both builds. An intent first tried
// within IntentMaxRetryAge of its commit is settled failed at its commit plus IntentMaxRetryAge
// with no further send; any other intent - one never tried, or one first tried at 48 h while a
// base process served - keeps its window bound, the earlier of its commit and its attempt's
// creation plus the duplicate window (72 h), and is tried until then and settled failed with no
// send once past it, tried or not; an adopted carried attempt's bound counts from its creation
// where that is earlier. Each give-up names the bound that applied. A relay that read 24 h from
// the commit for every intent fails the 71 h and the 60 h rows; one that read 72 h for every
// intent fails the IntentMaxRetryAge rows.
//
// Each site that reads an intent's expiry has a row whose clock is set from IntentMaxRetryAge,
// so a site that spells its own copy of that bound fails its row once the constant moves: the
// pass's past-bound read (an intent backed off across its bound is read and settled at it), the
// relay's check before its send (an intent whose turn opens past its bound), its retry rule (no
// retry whose next try starts past the bound) and its deferral of an intent another sender holds
// (no next try set past the bound).
func TestTheRelayGivesUpNoIntentBeforeItsBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	// Each row that can leave its intent pending posts to a session of its own, so that intent
	// holds no later row's intent behind it in its lane.
	const session, backedOff, failing, held = "s-bound", "s-bound-backed-off", "s-bound-failing", "s-bound-held"
	listener := newStandInListener(t, map[string]string{
		session: answersStored, backedOff: answersStored, failing: answersOutage, held: answersStored,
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
	requireDueInsideBound := func(t *testing.T, id string) model.DeliveryIntent {
		t.Helper()
		due, read := dueIntentOf(t, outbox, id)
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
		{"an adopted attempt's bound counts from its creation", 1, 72, -1, false, "72"},
	} {
		t.Run(row.name, func(t *testing.T) {
			post := rig.directPost(t, session, "A direct post: "+row.name)
			intent := requireCommittedIntents(t, rig.database, post, 1)[0]
			ageIntent(t, rig.database, intent.ID, row.committed, row.created, row.firstTried)
			due, read := dueIntentOf(t, outbox, intent.ID)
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
	// The pass's past-bound read: an intent past its bound is read whatever its back-off, and not
	// left pending until the back-off runs out.
	t.Run("an intent first tried at 1 h and backed off across IntentMaxRetryAge is settled failed at it", func(t *testing.T) {
		post := rig.directPost(t, backedOff, "A direct post backed off across its bound")
		intent := requireCommittedIntents(t, rig.database, post, 1)[0]
		ageIntent(t, rig.database, intent.ID, day, day, day-1)
		if _, err := rig.database.Pool.Exec(ctx, `
			update delivery_intents set next_attempt_at = now() + interval '1 hour' where id = $1`, intent.ID); err != nil {
			t.Fatalf("back the intent off: %v", err)
		}
		due, read := dueIntentOf(t, outbox, intent.ID)
		if !read || !due.PastBound {
			t.Fatalf("the intent pass read %+v (read %v), want it read past its bound while it is backed off", due, read)
		}
		relay(t, due)
		requireGaveUp(t, intent, dayHours)
	})
	// The relay's check before its send: an intent read inside its bound whose turn opens past it.
	t.Run("an intent first tried at 1 h that waited for its turn across IntentMaxRetryAge", func(t *testing.T) {
		post := rig.directPost(t, session, "A direct post that waits for its turn")
		intent := requireCommittedIntents(t, rig.database, post, 1)[0]
		ageIntent(t, rig.database, intent.ID, day-0.01, day-0.01, day-1.01)
		due := requireDueInsideBound(t, intent.ID)
		ageIntent(t, rig.database, intent.ID, day+0.01, day+0.01, day-0.99)
		due.CreatedAt = due.CreatedAt.Add(-time.Minute)
		first := due.CreatedAt.Add(time.Hour)
		due.FirstTriedAt = &first
		relay(t, due)
		requireGaveUp(t, intent, dayHours)
	})
	// The relay's retry rule: a send that fails inside the bound is not retried where its next try
	// would start past it.
	t.Run("an intent first tried at 1 h whose next try would start past IntentMaxRetryAge", func(t *testing.T) {
		const tries = 10
		post := rig.directPost(t, failing, "A direct post whose send fails near its bound")
		intent := requireCommittedIntents(t, rig.database, post, 1)[0]
		// The bound falls halfway between this try and the next.
		committed := (model.IntentMaxRetryAge - retry.Delay(tries+1)/2).Hours()
		ageIntent(t, rig.database, intent.ID, committed, committed, committed-1)
		if _, err := rig.database.Pool.Exec(ctx, `update delivery_intents set attempt_count = $2 where id = $1`,
			intent.ID, tries); err != nil {
			t.Fatalf("count the intent's earlier tries: %v", err)
		}
		relay(t, requireDueInsideBound(t, intent.ID))
		settled := intentByID(t, rig.database, intent.ID)
		sends := listener.sendsUnder(intent.DedupeID)
		if settled.State != model.IntentFailed || settled.NextAttemptAt != nil || len(sends) != 1 || sends[0].answered != sendOutage {
			t.Errorf("the intent reads %+v after the sends %v, want failed after its one failed send, with no try set after it",
				settled, sends)
		}
	})
	// The relay's deferral of an intent another sender holds: its next try is the moment that
	// sender's claim lapses or its bound, whichever comes first.
	t.Run("an intent first tried at 1 h whose attempt another sender holds across IntentMaxRetryAge", func(t *testing.T) {
		post := rig.directPost(t, held, "A direct post another sender holds across its bound")
		intent := requireCommittedIntents(t, rig.database, post, 1)[0]
		// The claim taken below lapses at least half a lease after the bound.
		committed := (model.IntentMaxRetryAge - model.DeliveryClaimLapse/2).Hours()
		ageIntent(t, rig.database, intent.ID, committed, committed, committed-1)
		due := requireDueInsideBound(t, intent.ID)
		if _, err := rig.database.Pool.Exec(ctx, `
			update comment_deliveries d set claimed_at = now()
			from delivery_intents i
			where i.id = $1 and d.comment_id = i.post_id and d.target = i.target and d.attempt = i.attempt`, intent.ID); err != nil {
			t.Fatalf("give another sender a live claim on the intent's attempt: %v", err)
		}
		relay(t, due)
		settled := intentByID(t, rig.database, intent.ID)
		bound := settled.CreatedAt.Add(model.IntentMaxRetryAge)
		if sends := listener.sendsUnder(intent.DedupeID); settled.State != model.IntentPending || len(sends) != 0 ||
			settled.NextAttemptAt == nil || !settled.NextAttemptAt.Equal(bound) {
			t.Errorf("the intent reads %+v (next try %v) after %d sends, want pending with no send, its next try at its bound %s",
				settled, settled.NextAttemptAt, len(sends), bound)
		}
	})
}

// earlierBuildLive writes a live process of the base build as its registration writes one, and
// answers a func that removes it. The base pin (RELEASE_ONE_BASE_COMMIT in
// packages/envoy/scripts/dispatch-build-pins.txt) carries the owner lock floor 91be99d7ce57, so it
// registers owner lock protocol 1, Legion state intake 1 and its feature rows; it writes no
// server_process_comment_posts row, which is what tells a process of a build before release 1.
func earlierBuildLive(t *testing.T, database *store.Store) func() {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(context.Background(), `
		with registered as (
			insert into server_processes (instance, commit, owner_lock_protocol, legion_state_intake, heartbeat_at)
			values (gen_random_uuid(), 'earlier-build', 1, 1, now())
			returning instance
		), ranks as (
			insert into server_process_rank_lock_order (instance, rank_lock_order) select instance, 1 from registered
		), keywords as (
			insert into server_process_keyword_spec_vectors (instance, keyword_spec_vectors) select instance, 1 from registered
		), excerpts as (
			insert into server_process_excerpts_owed_by_document (instance) select instance from registered
		)
		select instance::text from registered`).Scan(&id); err != nil {
		t.Fatalf("write a live process of an earlier build: %v", err)
	}
	return func() {
		if _, err := database.Pool.Exec(context.Background(), `
			with ranks as (
				delete from server_process_rank_lock_order where instance = $1
			), keywords as (
				delete from server_process_keyword_spec_vectors where instance = $1
			), excerpts as (
				delete from server_process_excerpts_owed_by_document where instance = $1
			)
			delete from server_processes where instance = $1`, id); err != nil {
			t.Fatalf("remove the earlier build's process: %v", err)
		}
	}
}

// releaseOneDeps is the rig's Deps with the release-1 sender's read of a live earlier build.
func (rig *relayRig) releaseOneDeps(t *testing.T) Deps {
	t.Helper()
	deps := rig.deps(t)
	deps.EarlierCommentPosts = func(ctx context.Context) (bool, error) {
		return processes.EarlierCommentPosts(ctx, rig.database.Pool)
	}
	return deps
}

// TestReleaseOneRelaysNoMessageIntentWhileABaseProcessIsLive: while a process of a build before
// release 1 is live, release 1's intent pass reads no message-kind intent, leaving it to the base;
// once none is live it relays it once, under the message's key <id>:<mode>; and while one is live
// it relays an intent committed 48 h back. A pass that read every intent sends the first; one that
// read no message intent ever sends neither of the others.
func TestReleaseOneRelaysNoMessageIntentWhileABaseProcessIsLive(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const session = "s-base-live"
	listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
	rig := newRelayRig(t, listener)
	outbox := New(rig.releaseOneDeps(t))
	removed := earlierBuildLive(t, rig.database)
	message := rig.baseDirectMessage(t, session, "A message a base process writes.")
	intent := requireCommittedIntents(t, rig.database, message, 1)[0]
	if _, read := dueIntentOf(t, outbox, intent.ID); read {
		t.Errorf("the pass reads the message intent %s while a base process is live, want it left to the base", intent.ID)
	}
	removed()
	due, read := dueIntentOf(t, outbox, intent.ID)
	if !read {
		t.Fatalf("the pass does not read the message intent once no base process is live")
	}
	if _, err := rig.relay(ctx, due, nil, model.Fence{}); err != nil {
		t.Fatalf("relay the message intent: %v", err)
	}
	if sends := listener.sendsUnder(model.MessageIdempotencyKey(message, "steer")); len(sends) != 1 {
		t.Errorf("the message was sent %v, want once under %s", sends, model.MessageIdempotencyKey(message, "steer"))
	}

	earlierBuildLive(t, rig.database)
	old := rig.baseDirectMessage(t, session, "A message a base process wrote two days ago.")
	oldIntent := requireCommittedIntents(t, rig.database, old, 1)[0]
	if _, err := rig.database.Pool.Exec(ctx, `update delivery_intents set created_at = now() - interval '48 hours' where id = $1`, oldIntent.ID); err != nil {
		t.Fatalf("move the intent's commit 48 h back: %v", err)
	}
	if _, read := dueIntentOf(t, outbox, oldIntent.ID); !read {
		t.Errorf("the pass does not read a message intent committed 48 h back while a base process is live")
	}
}

// TestReleaseOneLeavesAMovedPostsAttemptToTheBaseWhileItIsLive: while a process of a build before
// release 1 is live, release 1's adoption leaves a carried post's pending attempt with no intent
// to the base's message senders; once none is live it adopts it as the message's, under
// <id>:<mode>, from the comment side alone. An adoption that read the message side, or took the
// attempt while the base serves, fails.
func TestReleaseOneLeavesAMovedPostsAttemptToTheBaseWhileItIsLive(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const session = "s-carried"
	listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
	rig := newRelayRig(t, listener)
	outbox := New(rig.releaseOneDeps(t))
	holdRow(t, rig.database, outbox.instance)
	removed := earlierBuildLive(t, rig.database)
	carried := uuid.NewString()
	tx := beginPostAttemptFixture(t, rig.database, carried)
	if _, err := tx.Exec(ctx, `
		insert into messages (id, author, body, target)
		values ($1, '{"kind":"user","id":"alice"}', 'A carried post.', 'session:'||$2)`, carried, session); err != nil {
		t.Fatalf("write a base message: %v", err)
	}
	k, n := reservePostAttemptFixture(t, tx, carried, "session:"+session, 1, 1)
	if _, err := tx.Exec(ctx, `
		insert into message_deliveries (message_id, attempt, comment_target, comment_attempt, delivery, session_id, state, created_at, requested_by)
		values ($1, $2, $3, $4, 'steer', '', 'pending', now() - interval '5 minutes', '{"kind":"user","id":"alice"}')`,
		carried, k, "session:"+session, n); err != nil {
		t.Fatalf("write its pending attempt: %v", err)
	}
	commitPostAttemptFixture(t, tx)
	if _, lost, err := outbox.adoptOldBuildAttempts(ctx, heldHold{}, true); err != nil || lost {
		t.Fatalf("the adoption: lost %t, %v", lost, err)
	}
	if intents := intentsOfPost(t, rig.database, carried); len(intents) != 0 {
		t.Errorf("the adoption took the carried attempt %+v while a base process is live, want it left to the base", intents)
	}
	removed()
	if _, lost, err := outbox.adoptOldBuildAttempts(ctx, heldHold{}, false); err != nil || lost {
		t.Fatalf("the adoption: lost %t, %v", lost, err)
	}
	intents := intentsOfPost(t, rig.database, carried)
	if len(intents) != 1 || intents[0].PostKind != model.IntentPostMessage || intents[0].DedupeID != model.MessageIdempotencyKey(carried, "steer") {
		t.Errorf("the adoption wrote %+v, want one message intent under %s", intents, model.MessageIdempotencyKey(carried, "steer"))
	}
}

// TestReleaseOneTakesWhatItLeftAnEarlierBuildOnceItEnds: while a process of a build before release 1
// is live, the intent pass leaves that build a message intent it committed and a carried attempt
// with no intent. No notice comes when that process ends, so the pass arms its relay timer and its
// adoption timer to read the earlier build's liveness again within a live window
// (processes.LiveWindow), and once no such process is live, the pass those timers start adopts the
// carried attempt and relays both, each once under the message's key. With nothing left to the
// earlier build, it arms neither timer for it. A pass that armed the adoption at the 48 h bound
// and the relay not at all would leave both until then.
func TestReleaseOneTakesWhatItLeftAnEarlierBuildOnceItEnds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const direct, carried = "s-left-direct", "s-left-carried"
	listener := newStandInListener(t, map[string]string{direct: answersStored, carried: answersStored}, nil)
	rig := newRelayRig(t, listener)
	box := holding(t, rig.releaseOneDeps(t))
	removed := earlierBuildLive(t, rig.database)
	if due := box.nextIntentPass(ctx, false, intentPassState{earlier: true}); due.relaying || due.adopting {
		t.Fatalf("the next intent pass is %+v with nothing left to the earlier build, want no timer", due)
	}

	message := rig.baseDirectMessage(t, direct, "A message the base committed while it serves.")
	intent := requireCommittedIntents(t, rig.database, message, 1)[0]
	if _, err := rig.database.Pool.Exec(ctx, `update events set published_at = now() where id = $1`, *intent.EventID); err != nil {
		t.Fatalf("publish the base message's event: %v", err)
	}
	post := uuid.NewString()
	tx := beginPostAttemptFixture(t, rig.database, post)
	if _, err := tx.Exec(ctx, `
		insert into messages (id, author, body, target)
		values ($1, '{"kind":"user","id":"alice"}', 'A carried post.', 'session:'||$2)`, post, carried); err != nil {
		t.Fatalf("write a base message: %v", err)
	}
	k, n := reservePostAttemptFixture(t, tx, post, "session:"+carried, 1, 1)
	if _, err := tx.Exec(ctx, `
		insert into message_deliveries (message_id, attempt, comment_target, comment_attempt, delivery, session_id, state, created_at, requested_by)
		values ($1, $2, $3, $4, 'steer', '', 'pending', now() - interval '5 minutes', '{"kind":"user","id":"alice"}')`,
		post, k, "session:"+carried, n); err != nil {
		t.Fatalf("write its pending attempt: %v", err)
	}
	commitPostAttemptFixture(t, tx)
	keys := map[string]string{message: model.MessageIdempotencyKey(message, "steer"), post: model.MessageIdempotencyKey(post, "steer")}

	_, failed, fenced, pass := box.relayDueIntents(ctx, unfenced{}, true)
	if failed || fenced {
		t.Fatalf("the pass while the earlier build is live failed=%v fenced=%v", failed, fenced)
	}
	for _, key := range keys {
		if sends := listener.sendsUnder(key); len(sends) != 0 {
			t.Fatalf("the pass sent %v under %s while the earlier build is live, want it left to that build", sends, key)
		}
	}
	if intents := intentsOfPost(t, rig.database, post); len(intents) != 0 {
		t.Fatalf("the pass adopted the carried attempt %+v while the earlier build is live, want it left to that build", intents)
	}
	due := box.nextIntentPass(ctx, false, pass)
	if !due.relaying || due.relay > processes.LiveWindow || !due.adopting || due.adopt > processes.LiveWindow {
		t.Fatalf("the next intent pass is %+v while it leaves the earlier build a message intent and a carried attempt, "+
			"want its relay and its adoption armed within a live window (%s): no notice comes when that build's process ends",
			due, processes.LiveWindow)
	}

	removed()
	if _, failed, fenced, _ := box.relayDueIntents(ctx, unfenced{}, true); failed || fenced {
		t.Fatalf("the pass once no earlier build is live failed=%v fenced=%v", failed, fenced)
	}
	for post, key := range keys {
		if sends := listener.sendsUnder(key); len(sends) != 1 || sends[0].answered != sendStored {
			t.Errorf("the pass once no earlier build is live sent %v under %s's key %s, want one stored send", sends, post, key)
		}
	}
}

func TestWorkLeftToABaseThatEndsBeforeTheNextPassIsScheduledIsRetried(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const direct, carried = "s-base-ends-direct", "s-base-ends-carried"
	listener := newStandInListener(t, map[string]string{direct: answersStored, carried: answersStored}, nil)
	rig := newRelayRig(t, listener)
	box := holding(t, rig.releaseOneDeps(t))
	removed := earlierBuildLive(t, rig.database)
	message := rig.baseDirectMessage(t, direct, "A base message left pending across the fleet's last departure.")
	intent := requireCommittedIntents(t, rig.database, message, 1)[0]
	if intent.NextAttemptAt != nil {
		t.Fatalf("the base's new intent has a next attempt at %s, want none", *intent.NextAttemptAt)
	}
	if _, err := rig.database.Pool.Exec(ctx, `update events set published_at = now() where id = $1`, *intent.EventID); err != nil {
		t.Fatalf("publish the base message's event: %v", err)
	}
	post := uuid.NewString()
	tx := beginPostAttemptFixture(t, rig.database, post)
	if _, err := tx.Exec(ctx, `
		insert into messages (id, author, body, target)
		values ($1, '{"kind":"user","id":"alice"}', 'A carried post left across departure.', 'session:'||$2)`, post, carried); err != nil {
		t.Fatalf("write a base message: %v", err)
	}
	k, n := reservePostAttemptFixture(t, tx, post, "session:"+carried, 1, 1)
	if _, err := tx.Exec(ctx, `
		insert into message_deliveries (message_id, attempt, comment_target, comment_attempt, delivery, session_id, state, created_at, requested_by)
		values ($1, $2, $3, $4, 'steer', '', 'pending', now() - interval '5 minutes', '{"kind":"user","id":"alice"}')`,
		post, k, "session:"+carried, n); err != nil {
		t.Fatalf("write its pending attempt: %v", err)
	}
	commitPostAttemptFixture(t, tx)
	keys := map[string]string{
		message: model.MessageIdempotencyKey(message, "steer"),
		post:    model.MessageIdempotencyKey(post, "steer"),
	}

	full, failed, fenced, pass := box.relayDueIntents(ctx, unfenced{}, true)
	if full || failed || fenced {
		t.Fatalf("the pass while the base is live answered full=%v failed=%v fenced=%v, want no work", full, failed, fenced)
	}
	if !pass.earlier {
		t.Fatalf("the pass read no live base, so it did not leave work to that build")
	}
	if settled := intentByID(t, rig.database, intent.ID); settled.State != model.IntentPending || settled.NextAttemptAt != nil {
		t.Fatalf("the pass left the base's intent %+v, want pending with no next attempt", settled)
	}
	if intents := intentsOfPost(t, rig.database, post); len(intents) != 0 {
		t.Fatalf("the pass adopted the carried attempt %+v while the base is live, want none", intents)
	}
	for _, key := range keys {
		if sends := listener.sendsUnder(key); len(sends) != 0 {
			t.Fatalf("the pass sent %v under %s while the base is live, want none", sends, key)
		}
	}

	// Fleet departure sends no intent wake. Scheduling must retain the fleet reading
	// that left this work out, even after the base's registration has gone.
	removed()
	due := box.nextIntentPass(ctx, false, pass)
	if !due.relaying || due.relay != earlierBuildRecheck || !due.adopting || due.adopt != earlierBuildRecheck {
		t.Fatalf("the next intent pass is %+v after the base left an intent with no next attempt and a carried attempt, want both timers in %s", due, earlierBuildRecheck)
	}
	_, failed, fenced, pass = box.relayDueIntents(ctx, unfenced{}, true)
	if failed || fenced {
		t.Fatalf("the next pass after the base ended failed=%v fenced=%v", failed, fenced)
	}
	if pass.earlier {
		t.Errorf("the next pass still reads the removed base as live")
	}
	if settled := intentByID(t, rig.database, intent.ID); settled.State != model.IntentSent {
		t.Errorf("the next pass settled the base's intent %+v, want sent", settled)
	}
	for id, key := range keys {
		if sends := listener.sendsUnder(key); len(sends) != 1 || sends[0].answered != sendStored {
			t.Errorf("the next pass sent %v under %s's key %s, want one stored send", sends, id, key)
		}
	}
	if due := box.nextIntentPass(ctx, false, pass); due.relaying || due.adopting {
		t.Errorf("the next intent pass is %+v once both settled, want neither timer armed", due)
	}
}

// heldHold is a publisher hold whose loss deadline is an hour away, for a pass a test drives
// itself.
type heldHold struct{}

func (heldHold) Deadline() time.Time { return time.Now().Add(time.Hour) }

// TestAnAttemptWithAnIntentOfEachKindIsPublishedOnce: an attempt that holds a comment-kind intent
// and a message-kind intent is release 1's to publish whatever the base's liveness: the intent
// committed first is published under its key, and the other settles with its outcome, sending
// nothing, whichever of the two came first and whichever of the two a pass reaches first. The
// comment-kind intent names no event, so a pass reaches it first in every row. Where the message
// intent's send already went out under its key and its settle was lost, the publish under that
// same key is the repeat the listener drops, so the session holds the post once. Where a base
// message Retry resumed the attempt and moved its claim onto the message intent, the first intent
// still publishes it. A pass that relayed both sends twice; one that relayed the intent it reached
// first sends under the later key; one that left the first intent behind the later one's claim
// sends nothing.
func TestAnAttemptWithAnIntentOfEachKindIsPublishedOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const session = "s-twice"
	listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
	rig := newRelayRig(t, listener)
	outbox := New(rig.releaseOneDeps(t))
	earlierBuildLive(t, rig.database)
	for _, row := range []struct {
		name string
		// commit is the comment-kind intent's commit, and claim the claim it carries, each an
		// expression over the message intent's row.
		commit, claim string
		// commentFirst is that the comment-kind intent was committed first.
		commentFirst bool
		// tried is that the message intent's send went out once before, its settle lost.
		tried bool
	}{
		{name: "the comment intent committed first", commit: "created_at - interval '1 minute'", claim: "claimed_at", commentFirst: true},
		{name: "the message intent committed first", commit: "created_at + interval '1 second'", claim: "claimed_at"},
		{name: "the message intent committed first and sent once already", commit: "created_at + interval '1 second'", claim: "claimed_at", tried: true},
		{
			name:   "a base message Retry moved the attempt's claim onto the message intent",
			commit: "created_at - interval '1 minute'", claim: "claimed_at - interval '1 minute'", commentFirst: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			message := rig.baseDirectMessage(t, session, "A moved post with an intent of each kind: "+row.name)
			base := requireCommittedIntents(t, rig.database, message, 1)[0]
			if row.tried {
				if _, err := rig.relay(ctx, base, nil, model.Fence{
					Hold: func(context.Context, pgx.Tx) error { return errors.New("the publisher hold was lost") },
				}); err == nil {
					t.Fatalf("the message intent's first relay settled, want its settle fenced")
				}
				if sends := listener.sendsUnder(base.DedupeID); len(sends) != 1 || sends[0].answered != sendStored {
					t.Fatalf("the message intent's first relay sent %v, want one stored send", sends)
				}
			}
			twinID := writeCommentTwin(t, rig.database, base.ID, row.claim, row.commit)
			for range 2 {
				intents, err := outbox.loadDuePassIntents(ctx, true, true)
				if err != nil {
					t.Fatalf("read the due intents: %v", err)
				}
				for _, intent := range intents {
					if intent.PostID == message {
						if _, err := rig.relay(ctx, intent, nil, model.Fence{}); err != nil {
							t.Fatalf("relay %s: %v", intent.ID, err)
						}
					}
				}
			}
			first, other := intentByID(t, rig.database, twinID), intentByID(t, rig.database, base.ID)
			if !row.commentFirst {
				first, other = other, first
			}
			if first.State != model.IntentSent || other.State != model.IntentSent {
				t.Errorf("the first intent settled %+v and the other %+v, want both sent", first, other)
			}
			if sends := listener.sendsUnder(other.DedupeID); len(sends) != 0 {
				t.Errorf("the listener took %v under the later intent's key %q, want none: the first intent's key %q publishes the attempt",
					sends, other.DedupeID, first.DedupeID)
			}
			if sends := listener.sendsUnder(first.DedupeID); !row.tried && len(sends) != 1 {
				t.Errorf("the listener took %v under the first intent's key, want one send", sends)
			}
			if copies := countOfCopies(listener.lanes.of(session), sendOf(first.DedupeID)); copies != 1 {
				t.Errorf("%s's subject holds %d copies under the first intent's key, want the post once", session, copies)
			}
		})
	}
}

// writeCommentTwin writes the comment-kind intent of the attempt the message intent id settles,
// its claim and its commit each an expression over that intent's row, and answers its id.
func writeCommentTwin(t *testing.T, database *store.Store, id, claim, commit string) string {
	t.Helper()
	var twinID string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into delivery_intents (`+model.DeliveryIntentInsertColumns+`, created_at)
		select 'comment', i.post_id, i.target, d.attempt, null, i.event_owner, 0, i.addressee, 'mention', i.delivery, i.connected_only,
		       i.post_id::text || ':' || i.target || ':' || i.delivery, i.`+claim+`, i.`+commit+`
		from delivery_intents i
		join comment_deliveries d on `+model.IntentAttemptSQL("i", "d")+`
		where i.id = $1
		returning id::text`, id).Scan(&twinID); err != nil {
		t.Fatalf("write the attempt's comment-kind intent: %v", err)
	}
	return twinID
}

// TestAPairsFirstIntentIsRelayedOnceUnderTheGuard: of an attempt with a message-kind intent M,
// committed first, and a comment-kind intent C, the event's batch relays M, whose event it
// publishes, and the intent pass relays C, which names no event, and C's relay relays M first
// (relayFirstOfPair in internal/dispatch/api): both reach M at once. With the first relay of M
// held after it handed its turn on and before its settle (Deps.afterIntentHandOn), the other's
// relay of M makes no send, whichever of the two came first: the listener takes M once under its
// key and nothing under C's, and C settles with M's outcome, on the pass after M's settle where
// the pass met M in flight. A relay of the pair's first intent outside Deps.relaying publishes M
// twice.
func TestAPairsFirstIntentIsRelayedOnceUnderTheGuard(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const session = "s-pair-guard"
	listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
	rig := newRelayRig(t, listener)
	box := holding(t, rig.deps(t))
	pass := func() <-chan error {
		done := make(chan error, 1)
		go func() {
			_, failed, fenced, _ := box.relayDueIntents(ctx, unfenced{}, false)
			if failed || fenced {
				done <- fmt.Errorf("the intent pass failed=%v fenced=%v", failed, fenced)
				return
			}
			done <- nil
		}()
		return done
	}
	for _, row := range []struct {
		name string
		// passFirst is that the pass's relay of C takes M first, and the batch's relay of M meets it.
		passFirst bool
	}{
		{name: "the batch's relay of M first"},
		{name: "the pass's relay of C first", passFirst: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			post := rig.baseDirectMessage(t, session, "A moved post the batch and the pass reach at once: "+row.name)
			message := requireCommittedIntents(t, rig.database, post, 1)[0]
			comment := intentByID(t, rig.database,
				writeCommentTwin(t, rig.database, message.ID, "claimed_at", "created_at + interval '1 second'"))
			due, err := box.loadDuePassIntents(ctx, false, false)
			if err != nil {
				t.Fatalf("read the due delivery intents: %v", err)
			}
			if slices.ContainsFunc(due, func(intent model.DeliveryIntent) bool { return intent.ID == message.ID }) {
				t.Fatalf("the pass reads M %s, want it left to its event's batch", message.ID)
			}
			handedOn, proceed := make(chan struct{}), make(chan struct{})
			var first sync.Once
			box.deps.afterIntentHandOn = func(model.DeliveryIntent) {
				held := false
				first.Do(func() { held = true })
				if held {
					close(handedOn)
					<-proceed
				}
			}
			resume := sync.OnceFunc(func() { close(proceed) })
			t.Cleanup(resume)
			batch := func() <-chan error {
				return relayIntentDestination(ctx, box.deps, unfenced{}, box.instance, message, model.NewSendTurn(nil))
			}

			if row.passFirst {
				passed := pass()
				testwait.Receive(t, "the pass's relay of M to hand its turn on", handedOn)
				err := testwait.Receive(t, "the batch's relay of M", batch())
				if sends := listener.sendsUnder(message.DedupeID); len(sends) != 1 {
					t.Fatalf("the listener took %v under M's key %q, want one send: the batch relayed M beside the pass's relay of it",
						sends, message.DedupeID)
				}
				if !errors.As(err, new(intentRetryError)) {
					t.Errorf("the batch's relay of M answered %v, want it held by another sender, to be tried again", err)
				}
				resume()
				if err := testwait.Receive(t, "the pass", passed); err != nil {
					t.Fatal(err)
				}
			} else {
				batched := batch()
				testwait.Receive(t, "the batch's relay of M to hand its turn on", handedOn)
				if err := testwait.Receive(t, "the pass", pass()); err != nil {
					t.Fatal(err)
				}
				if sends := listener.sendsUnder(message.DedupeID); len(sends) != 1 {
					t.Fatalf("the listener took %v under M's key %q, want one send: the pass's relay of C relayed M beside the batch's",
						sends, message.DedupeID)
				}
				if pending := intentByID(t, rig.database, comment.ID); pending.State != model.IntentPending {
					t.Errorf("C settled %+v while the batch's relay of M was in flight, want it left pending", pending)
				}
				resume()
				if err := testwait.Receive(t, "the batch's relay of M", batched); err != nil {
					t.Fatalf("the batch's relay of M answered %v, want M settled", err)
				}
				if err := testwait.Receive(t, "the pass after M's settle", pass()); err != nil {
					t.Fatal(err)
				}
			}

			settled := intentByID(t, rig.database, message.ID)
			if settled.State != model.IntentSent {
				t.Errorf("M settled %+v, want sent", settled)
			}
			if other := intentByID(t, rig.database, comment.ID); other.State != settled.State {
				t.Errorf("C settled %+v, want M's outcome %q", other, settled.State)
			}
			if sends := listener.sendsUnder(message.DedupeID); len(sends) != 1 || sends[0].answered != sendStored {
				t.Errorf("the listener took %v under M's key, want one stored send", sends)
			}
			if sends := listener.sendsUnder(comment.DedupeID); len(sends) != 0 {
				t.Errorf("the listener took %v under C's key %q, want none", sends, comment.DedupeID)
			}
		})
	}
}

// TestAPassRelaysAPairsFirstIntentAloneAndSettlesTheOtherNext: one intent pass reads both
// intents of an attempt with a message-kind and a comment-kind intent, and the session's later
// message, all in one lane, the comment-kind intent ahead of the message-kind one since it names
// no event. The pass relays the intent committed first alone, whichever of the two that is and
// wherever it stands in the lane: the listener takes the attempt once under that intent's key and
// the later message behind it in the same pass, and the pass is due again at once, and that next
// pass settles the other intent with the first's outcome, with no send. A pass that relayed both
// side by side has one of the two refused while the other relays the attempt (Deps.relaying), and
// that refusal, which writes no back-off, stops the lane's turns behind it: the later message is
// not sent in that pass, nor the attempt where the relay behind the refused one held it.
func TestAPassRelaysAPairsFirstIntentAloneAndSettlesTheOtherNext(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const session = "s-one-lane"
	listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
	rig := newRelayRig(t, listener)
	box := holding(t, rig.deps(t))
	published := func(post string) model.DeliveryIntent {
		intent := requireCommittedIntents(t, rig.database, post, 1)[0]
		if _, err := rig.database.Pool.Exec(ctx, `update events set published_at = now() where id = $1`, *intent.EventID); err != nil {
			t.Fatalf("publish the event of %s: %v", post, err)
		}
		return intent
	}
	for _, row := range []struct {
		name string
		// commit is the comment-kind intent's commit, an expression over the message intent's row.
		commit string
		// commentFirst is that the comment-kind intent was committed first.
		commentFirst bool
	}{
		{name: "the message intent committed first", commit: "created_at + interval '1 second'"},
		{name: "the comment intent committed first", commit: "created_at - interval '1 minute'", commentFirst: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			message := published(rig.baseDirectMessage(t, session, "A moved post whose attempt holds an intent of each kind: "+row.name))
			comment := intentByID(t, rig.database, writeCommentTwin(t, rig.database, message.ID, "claimed_at", row.commit))
			later := published(rig.baseDirectMessage(t, session, "The session's next message: "+row.name))
			for _, intent := range []model.DeliveryIntent{message, comment, later} {
				if _, read := dueIntentOf(t, box, intent.ID); !read {
					t.Fatalf("the pass does not read the intent %s", intent.ID)
				}
			}
			first, other := message, comment
			if row.commentFirst {
				first, other = comment, message
			}

			full, failed, fenced, _ := box.relayDueIntents(ctx, unfenced{}, false)
			if failed || fenced {
				t.Fatalf("the intent pass failed=%v fenced=%v", failed, fenced)
			}
			if sends := listener.sendsUnder(first.DedupeID); len(sends) != 1 || sends[0].answered != sendStored {
				t.Errorf("the pass sent %v under the first intent's key, want one stored send", sends)
			}
			if sends := listener.sendsUnder(later.DedupeID); len(sends) != 1 || sends[0].answered != sendStored {
				t.Errorf("the pass sent %v under the later message's key, want one stored send behind the attempt", sends)
			}
			for _, intent := range []model.DeliveryIntent{first, later} {
				if settled := intentByID(t, rig.database, intent.ID); settled.State != model.IntentSent {
					t.Errorf("the intent %s settled %+v after the pass, want sent", intent.ID, settled)
				}
			}
			if left := intentByID(t, rig.database, other.ID); left.State != model.IntentPending {
				t.Errorf("the pass relayed the intent committed later, %+v, want it left to the next pass", left)
			}
			if !full {
				t.Fatalf("the pass is not due again at once, want the next pass to settle the intent it left")
			}

			if _, failed, fenced, _ := box.relayDueIntents(ctx, unfenced{}, false); failed || fenced {
				t.Fatalf("the next intent pass failed=%v fenced=%v", failed, fenced)
			}
			if settled := intentByID(t, rig.database, other.ID); settled.State != model.IntentSent {
				t.Errorf("the next pass settled the intent it was left as %+v, want the first's outcome, sent", settled)
			}
			if sends := listener.sendsUnder(first.DedupeID); len(sends) != 1 {
				t.Errorf("the listener took %v under the first intent's key, want one send", sends)
			}
			if sends := listener.sendsUnder(other.DedupeID); len(sends) != 0 {
				t.Errorf("the listener took %v under the later intent's key %q, want none", sends, other.DedupeID)
			}
		})
	}
}

// TestOnlyTheLatestAttemptOfAMovedPostIsSent: of a moved post's attempts to one target, release 1
// sends only the latest, and settles an earlier pending one failed as superseded with no send. A
// relay that sent the earlier attempt hands the session two copies.
func TestOnlyTheLatestAttemptOfAMovedPostIsSent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const session = "s-latest"
	listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
	rig := newRelayRig(t, listener)
	outbox := New(rig.releaseOneDeps(t))
	message := rig.baseDirectMessage(t, session, "A moved post a base Retry opened again.")
	earlier := requireCommittedIntents(t, rig.database, message, 1)[0]
	tx := beginPostAttemptFixture(t, rig.database, message)
	k, n := reservePostAttemptFixture(t, tx, message, "session:"+session, 2, 2)
	if _, err := tx.Exec(ctx, `
		insert into message_deliveries (message_id, attempt, comment_target, comment_attempt, delivery, session_id, state, requested_by)
		values ($1, $2, $3, $4, 'btw', '', 'pending', '{"kind":"user","id":"alice"}')`, message, k, "session:"+session, n); err != nil {
		t.Fatalf("open the later attempt: %v", err)
	}
	commitPostAttemptFixture(t, tx)
	due, read := dueIntentOf(t, outbox, earlier.ID)
	if !read {
		t.Fatalf("the pass does not read the earlier attempt's intent")
	}
	if _, err := rig.relay(ctx, due, nil, model.Fence{}); err != nil {
		t.Fatalf("relay the earlier intent: %v", err)
	}
	settled := intentByID(t, rig.database, earlier.ID)
	if settled.State == model.IntentSent || len(listener.sendsUnder(earlier.DedupeID)) != 0 {
		t.Errorf("the earlier attempt's intent settled %+v after %d sends, want superseded with no send",
			settled, len(listener.sendsUnder(earlier.DedupeID)))
	}
}

// TestReleaseOneHoldsNoIntentBehindABaseIntent: a release-1 intent to a session is sent on time
// though an earlier base message intent to that session waits, left to the base while it serves.
// A pass that kept the base intent in the session's lane holds the release-1 post behind it.
func TestReleaseOneHoldsNoIntentBehindABaseIntent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const session = "s-lane"
	listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
	rig := newRelayRig(t, listener)
	outbox := New(rig.releaseOneDeps(t))
	earlierBuildLive(t, rig.database)
	message := rig.baseDirectMessage(t, session, "A base message waiting for the base.")
	base := requireCommittedIntents(t, rig.database, message, 1)[0]
	if _, err := rig.database.Pool.Exec(ctx, `update delivery_intents set next_attempt_at = now() + interval '1 hour' where id = $1`, base.ID); err != nil {
		t.Fatalf("back the base intent off: %v", err)
	}
	post := rig.directPost(t, session, "A release-1 post behind it.")
	later := requireCommittedIntents(t, rig.database, post, 1)[0]
	if _, read := dueIntentOf(t, outbox, later.ID); !read {
		t.Errorf("the pass holds the release-1 intent %s behind the base intent the base serves", later.ID)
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
			carried := uuid.NewString()
			tx := beginPostAttemptFixture(t, rig.database, carried)
			if _, err := tx.Exec(ctx, `
				insert into messages (id, issue_key, author, body, target)
				values ($1, nullif($2, ''), '{"kind":"user","id":"alice"}', 'A carried post.', 'session:'||$3)`,
				carried, row.issue, session); err != nil {
				t.Fatalf("write a base message: %v", err)
			}
			k, n := reservePostAttemptFixture(t, tx, carried, "session:"+session, 1, 1)
			if _, err := tx.Exec(ctx, `
				insert into message_deliveries (message_id, attempt, comment_target, comment_attempt, delivery, session_id, state, requested_by)
				values ($1, $3, $4, $5, 'steer', $2, 'sent', '{"kind":"user","id":"alice"}')`,
				carried, session, k, "session:"+session, n); err != nil {
				t.Fatalf("write its sent attempt: %v", err)
			}
			commitPostAttemptFixture(t, tx)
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

// equalString reports whether a and b hold the same string, or are both nil.
func equalString(a, b *string) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}

// awaitIntentSettledBy relays intent through the rig's relay until it settles, and answers it.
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
