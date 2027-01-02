package outbox

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type laterRaceRun struct {
	rig        *relayRig
	post       string
	read       model.DeliveryIntent
	relays     *laterRelays
	relayReads *laterRunning
	reads      []string
	before     map[string]string
	passEnded  chan struct{}
	commits    *storetest.CommitBetweenReads
	outbox     *Outbox
}

type laterRace func(ctx context.Context, t *testing.T, run *laterRaceRun) (verdict func())

type laterRaceSeed func(t *testing.T, rig *relayRig) (post string, read model.DeliveryIntent)

func laterRelayAcrossTheRetry(t *testing.T, race laterRace) {
	t.Helper()
	newLaterRaceRun(t, laterCommentIntentOfTheMirror).relayAcross(testwait.Context(t), t, race)()
}

func newLaterRaceRun(t *testing.T, seed laterRaceSeed) *laterRaceRun {
	t.Helper()
	listener := newStandInListener(t, map[string]string{laterRaced: answersStored}, nil)
	relayReads := laterRunningStatement(laterRelayLockedRead)
	rig := newRelayRig(t, listener, func(input *api.DepsInput) { input.Store = tracedStore(t, input.Store, relayReads) })
	run := &laterRaceRun{
		rig: rig, relayReads: relayReads, reads: slices.Concat(storetest.PostCommentSideReads, storetest.PostMessageSideReads),
		passEnded: make(chan struct{}), commits: storetest.NewCommitBetweenReads(laterDueReadMark),
	}
	run.post, run.read = seed(t, rig)
	deps := rig.deps(t)
	traced := tracedStore(t, rig.database, run.commits)
	deps.Store, deps.IntentStore = traced, traced
	run.relays = &laterRelays{
		t: t, listener: listener, statements: &storetest.StatementArgsRecorder{}, database: rig.database,
		made: map[string][]laterRelay{},
	}
	deps.Intents = run.relays.wrap(deps.Intents)
	run.outbox = holding(t, deps)
	return run
}

func (run *laterRaceRun) relayAcross(ctx context.Context, t *testing.T, race laterRace) (verdict func()) {
	t.Helper()
	run.commits.Arm(func() { verdict = race(ctx, t, run) })
	run.pass(ctx, t)
	close(run.passEnded)
	if !run.commits.Fired() {
		t.Fatalf("the relay pass ran no due read, so nothing committed between it and the relay")
	}
	return verdict
}

func (run *laterRaceRun) pass(ctx context.Context, t *testing.T) {
	t.Helper()
	if _, failed, fenced, _ := run.outbox.relayDueIntents(ctx, unfenced{}, false); failed || fenced {
		t.Errorf("the relay pass failed (%t) or was fenced (%t)", failed, fenced)
	}
}

func laterCommentIntentOfTheMirror(t *testing.T, rig *relayRig) (string, model.DeliveryIntent) {
	t.Helper()
	post := seedLaterCommentRetryOfAMirror(t, rig.database, rig)
	var read model.DeliveryIntent
	for _, intent := range intentsOfPost(t, rig.database, post) {
		if intent.PostKind == model.IntentPostComment {
			read = intent
		}
	}
	if key := model.MessageIdempotencyKey(post, "aside"); read.DedupeID != key {
		t.Fatalf("the later release's comment intent of the mirrored attempt carries the key %q, want the message's own, %q",
			read.DedupeID, key)
	}
	return post, read
}

func (run *laterRaceRun) otherSide() string {
	if run.read.PostKind == model.IntentPostComment {
		return model.IntentPostMessage
	}
	return model.IntentPostComment
}

func (run *laterRaceRun) rows(t *testing.T) map[string]string {
	t.Helper()
	return storetest.LaterReleaseRows(t, run.rig.database, []string{run.post}, run.reads...)
}

func laterNoRace(_ context.Context, t *testing.T, run *laterRaceRun) func() {
	run.before = run.rows(t)
	return func() { laterSentOnce(t, run) }
}

func laterRetryCommits(_ context.Context, t *testing.T, run *laterRaceRun) func() {
	what := "the Retry of this build in aside of the message whose attempt 2 the later release opened"
	if attempt := createdAttempt(t, what, dispatchAs(t, run.rig.handler, http.MethodPost,
		"/api/v1/messages/"+run.post+"/deliveries", map[string]any{"delivery": "aside"})); attempt != 2 {
		t.Errorf("%s answered attempt %d, want 2: the pending attempt, its claim lapsed, resumed", what, attempt)
	}
	committed := slices.DeleteFunc(intentsOfPost(t, run.rig.database, run.post), func(intent model.DeliveryIntent) bool {
		return intent.PostKind != model.IntentPostMessage || intent.Attempt != 2
	})
	if len(committed) != 1 || committed[0].State != model.IntentPending {
		t.Errorf("%s committed the message intents %+v of attempt 2, want one, pending", what, committed)
	} else {
		target := "session:" + laterRaced
		claim := laterClaimAttempt(t, run.rig.database.Pool, "the Retry's claim, lapsed on the message side and as the "+
			"mirror copies it", run.post, 2, 2*model.DeliveryClaimLapse, target)
		laterClaimIntent(t, run.rig.database, "that claim on the Retry's message intent", committed[0].ID, claim)
		requireLaterInStep(t, run.rig.database, "the attempt 2 the Retry took", run.post, target, 2, committed[0].ID)
	}
	run.before = run.rows(t)
	return func() { laterNeitherClaimedNorSent(t, run) }
}

func laterThenSent(take laterRace) laterRace {
	return func(ctx context.Context, t *testing.T, run *laterRaceRun) func() {
		verdict := take(ctx, t, run)
		execOne(t, run.rig, "send the taken attempt on the comment side",
			`update comment_deliveries set state = 'sent' where comment_id = $1 and attempt = 2`, run.post)
		execOne(t, run.rig, "send the taken attempt on the message side",
			`update message_deliveries set state = 'sent' where message_id = $1 and attempt = 2`, run.post)
		return verdict
	}
}

func laterTakeQueuesTheRelay(ctx context.Context, t *testing.T, run *laterRaceRun) func() {
	var ended <-chan laterQueuedBehind
	run.before, ended = laterHoldATake(ctx, t, run)
	return func() {
		queued := testwait.Receive(t, "the take to commit once the relay's locked read queued behind it or the pass ended", ended)
		if !queued.relay {
			t.Errorf("the relay's locked read never queued behind the transaction that took the attempt, the statements "+
				"queued behind it on backends not in the earlier snapshot of that read's backends being %q, want that "+
				"read to wait for it", queued.others)
		}
		laterNeitherClaimedNorSent(t, run)
	}
}

func laterSentOnce(t *testing.T, run *laterRaceRun) {
	t.Helper()
	relayed, now, sends := run.relays.of(run.read.ID), intentByID(t, run.rig.database, run.read.ID), run.rig.listener.allSends()
	if len(relayed) != 1 || now.State != model.IntentSent || len(sends) != 1 || sends[0].key != run.read.DedupeID {
		t.Errorf("with no %s intent naming its attempt the %s intent reads %+v (last error %v) after the "+
			"pass, relayed %+v, the stand-in taking %v, want it sent once by that pass, under its own key %s",
			run.otherSide(), run.read.PostKind, now, now.LastError, relayed, sends, run.read.DedupeID)
	}
}

func laterNeitherClaimedNorSent(t *testing.T, run *laterRaceRun) {
	t.Helper()
	relayed, now := run.relays.of(run.read.ID), intentByID(t, run.rig.database, run.read.ID)
	if len(relayed) != 1 || relayed[0].sends > 0 || len(run.rig.listener.allSends()) > 0 {
		t.Errorf("the relay pass relayed the %s intent %+v, the stand-in taking %v, want it reached once and nothing sent",
			run.read.PostKind, relayed, run.rig.listener.allSends())
	}
	if now.State != model.IntentPending || now.AttemptCount != run.read.AttemptCount || now.FirstTriedAt != nil ||
		now.NextAttemptAt != nil || now.LastError != nil ||
		now.ClaimedAt == nil || run.read.ClaimedAt == nil || !now.ClaimedAt.Equal(*run.read.ClaimedAt) {
		t.Errorf("the %s intent reads %+v after the relay reached it, want it as the due read handed it: pending, "+
			"untried, with no back-off and no error, under the claim %v", run.read.PostKind, now, run.read.ClaimedAt)
	}
	if after := run.rows(t); !maps.Equal(after, run.before) {
		t.Errorf("the relay of the %s intent changed the post's rows:\n%s", run.read.PostKind,
			storetest.LaterReleaseDiff(run.before, after))
	}
}

func laterHoldATake(ctx context.Context, t *testing.T, run *laterRaceRun) (map[string]string, <-chan laterQueuedBehind) {
	t.Helper()
	db := run.rig.database
	target := "session:" + laterRaced
	take, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the take of the mirrored attempt: %v", err)
	}
	watching := false
	defer func() {
		if !watching {
			_ = take.Rollback(context.Background())
		}
	}()
	claim := laterClaimAttempt(t, take, "the take of the mirrored attempt with a new claim on both sides", run.post, 2, 0, target)
	if _, err := take.Exec(ctx, `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at)
		values ('message', $1, $2, 2, 'issue:' || $3, $4, 'direct', 'aside', $5, $6)
	`, run.post, target, relayIssue, laterRaced, model.MessageIdempotencyKey(run.post, "aside"), claim); err != nil {
		t.Fatalf("commit this build's message intent over the attempt in the take: %v", err)
	}
	taken := map[string]string{}
	for _, read := range run.reads {
		var name, rows string
		if err := take.QueryRow(ctx, read, []string{run.post}).Scan(&name, &rows); err != nil {
			t.Fatalf("read the post's rows as the take leaves them: %v\n%s", err, read)
		}
		taken[name] = rows
	}
	watching = true
	ended := make(chan laterQueuedBehind, 1)
	go func() {
		var queued laterQueuedBehind
		holder := int64(store.BackendPID(take))
		if err := testwait.InHelper("laterHoldATake", "the relay's locked read to queue behind the take, or the relay pass "+
			"to end", func() bool {
			seen, err := queued.read(ctx, t, db, take, holder, run.relayReads)
			if err != nil {
				t.Errorf("read the backends queued behind the take: %v", err)
				return true
			}
			select {
			case <-run.passEnded:
				return true
			default:
				return seen
			}
		}); err != nil {
			t.Errorf("%v", err)
		}
		if err := take.Commit(ctx); err != nil {
			t.Errorf("commit the take of the mirrored attempt: %v", err)
		}
		ended <- queued
	}()
	return taken, ended
}

type laterQueuedBehind struct {
	relay  bool
	others []string
}

func (q *laterQueuedBehind) read(
	ctx context.Context, t *testing.T, db *store.Store, take pgx.Tx, holder int64, relayReads *laterRunning,
) (bool, error) {
	snapshot := relayReads.backends()
	queued, err := storetest.QueuedAmong(ctx, take, snapshot)
	if err != nil {
		return false, err
	}
	if slices.ContainsFunc(queued, relayReads.runs) {
		q.relay = true
		return true, nil
	}
	earlier := make([]int64, len(snapshot))
	for index, pid := range snapshot {
		earlier[index] = int64(pid)
	}
	rows, err := db.Pool.Query(ctx, `
		select query from pg_stat_activity
		where datname = current_database() and $1::bigint = any(pg_blocking_pids(pid)) and pid <> all($2::bigint[])
	`, holder, earlier)
	if err != nil {
		return false, err
	}
	statements, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return false, err
	}
	for _, statement := range statements {
		if !slices.Contains(q.others, statement) {
			t.Logf("a backend not in the earlier snapshot of the relay's locked read's backends queued behind the take: %s",
				statement)
			q.others = append(q.others, statement)
		}
	}
	return false, nil
}

const laterAdoptionRead = "order by 11"

// TestTheMessageRelayLeavesAnAttemptALaterReleasesCommentIntentCameToName: a message of this
// build on T-1 to s-raced, its attempt 1 sent, has a Retry of this build in aside whose message
// intent of attempt 2 is due, and the later release mirrored the message into comments, with its
// comment.created and both attempts in step. When that release's comment Retry in aside takes its
// mirror of attempt 2, its claim lapsed on both sides, and commits a comment intent over it under the
// message's own key, between the relay pass's due read and the message relay's locked read, the
// relay reaches the message intent once and neither claims nor sends it: the intent keeps its claim,
// with no try, no back-off and no error, and the post's rows read as they did. So does it where that
// release has settled the attempt sent on both sides by then. With no comment Retry
// the message intent is sent once, under its own key.
func TestTheMessageRelayLeavesAnAttemptALaterReleasesCommentIntentCameToName(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		race laterRace
	}{
		{"a comment Retry of the later release commits its comment intent between the due read and the relay", laterCommentRetryCommits},
		{"a comment Retry of the later release commits its comment intent and settles the attempt before the relay", laterCommentRetrySettles},
		{"no comment intent names the attempt", laterNoRace},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			newLaterRaceRun(t, laterMessageIntentOfAMirroredRetry).relayAcross(testwait.Context(t), t, row.race)()
		})
	}
}

// TestARelayThatCannotReadAPostLeavesAnAttemptTheLaterReleaseTook: a day after its commit, and past
// its window, an intent whose rows this build cannot decode ends with its attempt, and neither is
// sent. A day after its commit, an intent no relay tried yet ends refused, since the relay's second
// read before the send confirms its rows unreadable; past its window it ends failed. Where an
// intent of the other kind comes to name that attempt between the pass's due read and the relay,
// the attempt is the later release's: it stays as that release left it, pending under its claim or
// sent, and the intent stays pending.
func TestARelayThatCannotReadAPostLeavesAnAttemptTheLaterReleaseTook(t *testing.T) {
	t.Parallel()
	const spoilMessage = `update message_deliveries set requested_by = '5' where message_id = $1 and attempt = 2`
	for _, row := range []struct {
		name  string
		seed  laterRaceSeed
		spoil string
		race  laterRace
		age   time.Duration
		taken bool
		ends  string
	}{
		{"a comment's mention, taken", laterCommentIntentOfTheMirror, unreadableResolver, laterRetryCommits, model.IntentMaxRetryAge, true, ""},
		{"a comment's mention, taken and sent", laterCommentIntentOfTheMirror, unreadableResolver, laterThenSent(laterRetryCommits), model.IntentMaxRetryAge, true, ""},
		{"a comment's mention", laterCommentIntentOfTheMirror, unreadableResolver, laterNoRace, model.IntentMaxRetryAge, false, model.IntentRefused},
		{"a comment's mention past its window", laterCommentIntentOfTheMirror, unreadableResolver, laterNoRace, model.IntentSendWindow, false, model.IntentFailed},
		{"a message, taken", laterMessageIntentOfAMirroredRetry, spoilMessage, laterCommentRetryCommits, model.IntentMaxRetryAge, true, ""},
		{"a message, taken and sent", laterMessageIntentOfAMirroredRetry, spoilMessage, laterThenSent(laterCommentRetryCommits), model.IntentMaxRetryAge, true, ""},
		{"a message", laterMessageIntentOfAMirroredRetry, spoilMessage, laterNoRace, model.IntentMaxRetryAge, false, model.IntentRefused},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			run := newLaterRaceRun(t, row.seed)
			ageIntent(t, run.rig.database, run.read.ID, row.age)
			run.commits.Arm(func() {
				row.race(ctx, t, run)
				laterExec(t, run.rig.database, "a value of the post that no build decodes", row.spoil, run.post)
				run.before = run.rows(t)
			})
			if _, _, fenced, _ := run.outbox.relayDueIntents(ctx, unfenced{}, false); fenced || !run.commits.Fired() {
				t.Fatalf("the relay pass was fenced (%t) or ran no due read (%t)", fenced, !run.commits.Fired())
			}
			if row.taken {
				laterNeitherClaimedNorSent(t, run)
				return
			}
			if now, sends := intentByID(t, run.rig.database, run.read.ID), run.rig.listener.allSends(); now.State != row.ends || len(sends) > 0 {
				t.Errorf("the %s intent %s old whose rows cannot be read reads %s, the stand-in taking %v, want it %s and nothing sent (%+v)",
					run.read.PostKind, row.age, now.State, sends, row.ends, now)
			}
			if after := run.rows(t); maps.Equal(after, run.before) {
				t.Errorf("the end of the %s intent changed none of the post's rows, want its attempt failed", run.read.PostKind)
			}
		})
	}
}

// TestTheCommentRelayLeavesACopiedMessageWithNoCreatedEvent: this message, which the later release
// copied into comments, has no comment.created. A relay handed that release's comment intent of the
// copy sends nothing and changes no row: the attempt is that release's to send.
func TestTheCommentRelayLeavesACopiedMessageWithNoCreatedEvent(t *testing.T) {
	t.Parallel()
	rig := newRelayRig(t, newStandInListener(t, map[string]string{laterMoved: answersStored}, nil))
	post := seedLaterCarriedMessageOwed(t, rig.database)
	laterCommentIntentOfTheOwedCopy(t, rig, post)
	intent := intentsOfPost(t, rig.database, post)[0]
	reads := slices.Concat(storetest.PostCommentSideReads, storetest.PostMessageSideReads)
	before := storetest.LaterReleaseRows(t, rig.database, []string{post}, reads...)

	outcome, err := rig.relay(testwait.Context(t), intent, nil, model.Fence{})
	if err != nil || outcome.Settled {
		t.Errorf("the relay of the copy's comment intent answered %+v (error %v), want it left as it was", outcome, err)
	}
	if sends := rig.listener.allSends(); len(sends) > 0 {
		t.Errorf("the stand-in took %v, want nothing: the later release sends the copy", sends)
	}
	if after := storetest.LaterReleaseRows(t, rig.database, []string{post}, reads...); !maps.Equal(after, before) {
		t.Errorf("the relay of the copy's comment intent changed the post's rows:\n%s", storetest.LaterReleaseDiff(before, after))
	}
}

// TestARetryOfACopiedMessagesMentionHoldsUpNoMessage: the later release copied a message, which this
// build still has to send, into comments, and a person retries the mention on that copy. The Retry
// opens an attempt of its own, which waits for the later release, as every comment intent of such a
// copy does. The message's own attempt goes out at once, under the message's key.
func TestARetryOfACopiedMessagesMentionHoldsUpNoMessage(t *testing.T) {
	t.Parallel()
	const target = "session:" + laterMoved
	rig := newRelayRig(t, newStandInListener(t, map[string]string{laterMoved: answersStored}, nil))
	post := seedLaterCarriedMessageOwed(t, rig.database)
	retried := dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/comments/"+post+"/deliveries",
		map[string]any{"delivery": "steer", "target": target})
	if attempt := createdAttempt(t, "the Retry of the copy's mention", retried); attempt != 2 {
		t.Fatalf("the Retry opened attempt %d, want 2 beside the message's attempt 1", attempt)
	}

	_, atRest := rig.runRelay(t, clocktest.New(time.Time{}))
	waitFor(t, "the message's attempt 1 to be sent", func() bool {
		return messageAttempt(t, rig.database, post, 1).state == model.DeliveryStateSent
	})
	atRest("the holder resting once the message went out")

	if sends := rig.listener.allSends(); len(sends) != 1 || sends[0].key != model.MessageIdempotencyKey(post, "steer") {
		t.Errorf("the stand-in took %v, want the message's attempt alone, under the message's key", sends)
	}
	if attempt := commentAttempt(t, rig.database, post, target, 2); attempt.state != model.DeliveryStatePending {
		t.Errorf("the Retry's attempt reads %+v, want it pending for the later release", attempt)
	}
	for _, intent := range intentsOfPost(t, rig.database, post) {
		if intent.PostKind == model.IntentPostComment && (intent.Attempt != 2 || intent.State != model.IntentPending) {
			t.Errorf("the comment intent of the copy reads %+v, want attempt 2's alone, pending", intent)
		}
	}
}

// TestTheIntentPassSendsTheIntentBehindALaterReleasesIntentInItsNextPass: behind the later
// release's comment intent of the mirrored attempt that TestTheOutboxLeavesARelease1PostAlone's
// race relays, on its lane (T-1's, to s-raced), goes a comment of this build that mentions s-raced,
// its event published. A Retry of this build commits its message intent over that attempt between
// the relay pass's due read and the relay, so that pass neither claims nor sends the comment intent
// and sends nothing of the comment behind it. The next pass leaves the later release's intent out
// and sends the comment once, under its own key.
func TestTheIntentPassSendsTheIntentBehindALaterReleasesIntentInItsNextPass(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	run := newLaterRaceRun(t, laterCommentIntentOfTheMirror)
	db := run.rig.database
	comment := run.rig.mention(t, "s-raced, a comment of this build behind the later release's comment intent.", nil,
		"session:"+laterRaced)
	behind := requireCommittedIntents(t, db, comment, 1)[0]
	if behind.EventOwner != run.read.EventOwner || behind.Target != run.read.Target {
		t.Fatalf("the comment's intent is on %s to %s, want the lane of the later release's comment intent, %s to %s",
			behind.EventOwner, behind.Target, run.read.EventOwner, run.read.Target)
	}
	laterExec(t, db, "the comment's event, published", `update event_delivery_state set published_at = now() where id = $1`,
		eventOfPost(t, db, "comment.created", comment))

	run.relayAcross(ctx, t, laterRetryCommits)()
	if now, sends := intentByID(t, db, behind.ID), run.rig.listener.sendsUnder(behind.DedupeID); now.State != model.IntentPending ||
		len(sends) > 0 {
		t.Errorf("the comment behind the later release's comment intent reads %+v (last error %v) after the pass whose "+
			"relay of that intent answered that the attempt is the later release's, the stand-in taking %v under its key, "+
			"want it pending and unsent: that answer stops the lane for the pass", now, now.LastError, sends)
	}
	run.pass(ctx, t)
	if now, sends := intentByID(t, db, behind.ID), run.rig.listener.sendsUnder(behind.DedupeID); now.State != model.IntentSent ||
		len(sends) != 1 {
		t.Errorf("the comment behind the later release's comment intent reads %+v (last error %v) after the next pass, "+
			"the stand-in taking %v under its key, want it sent once by that pass", now, now.LastError, sends)
	}
	if relayed, sends := run.relays.of(run.read.ID), run.rig.listener.sendsUnder(run.read.DedupeID); len(relayed) != 1 ||
		len(sends) > 0 {
		t.Errorf("the later release's comment intent was relayed %+v over the two passes, the stand-in taking %v under its "+
			"key, want it reached by the first pass alone and nothing sent: the next pass's due read leaves it out",
			relayed, sends)
	}
}

// TestTheAdoptionTakesNoAttemptAnIntentComesToNameAfterItsRead: an intent that comes to name an
// attempt between the adoption's read of the attempts an older build left and its claim of that
// attempt keeps the claim off it. The message arm reads a carried message's attempt to s-moved,
// pending under a lapsed claim and copied in step to the comment side, which no intent names; then
// the later release commits a comment intent over that copy, under its lapsed claim. The comment
// arm reads attempt 2 of a reply the later release wrote in a thread it carried onto T-1, mirrored in
// step to the comment side; then a Retry of this build in steer resumes that attempt under a message
// intent. In each the adoption takes no attempt, and the post's rows, its attempts and intents among
// them, read as they did once the intent committed.
func TestTheAdoptionTakesNoAttemptAnIntentComesToNameAfterItsRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		seed  func(t *testing.T, rig *relayRig) string
		names func(t *testing.T, rig *relayRig, post string)
	}{
		{
			"a comment intent of the later release names a message attempt the adoption read as owed",
			func(t *testing.T, rig *relayRig) string { return seedLaterCarriedMessageOwed(t, rig.database) },
			laterCommentIntentOfTheOwedCopy,
		},
		{
			"a message intent of a Retry of this build names a mention attempt the adoption read as owed",
			seedLaterReplyOwedOnBothSides, laterRetryOfTheOwedMirror,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRelayRig(t, newStandInListener(t, nil, nil))
			db := rig.database
			post := row.seed(t, rig)
			reads := slices.Concat(storetest.PostCommentSideReads, storetest.PostMessageSideReads)
			commits := storetest.NewCommitBetweenReads(laterAdoptionRead)
			deps := rig.deps(t)
			traced := tracedStore(t, db, commits)
			deps.Store, deps.IntentStore = traced, traced
			var before map[string]string
			commits.Arm(func() {
				row.names(t, rig, post)
				before = storetest.LaterReleaseRows(t, db, []string{post}, reads...)
			})
			took, lost, err := holding(t, deps).adoptOldBuildAttempts(testwait.Context(t), unfenced{})
			if err != nil || lost {
				t.Errorf("the adoption failed (%v) or lost the hold (%t)", err, lost)
			}
			if !commits.Fired() {
				t.Fatalf("the adoption ran no read of the attempts an older build left, so no intent came to name one " +
					"between that read and its claim")
			}
			if took > 0 {
				t.Errorf("the adoption took %d attempts, want none: an intent came to name the attempt it read as owed "+
					"before its claim", took)
			}
			if after := storetest.LaterReleaseRows(t, db, []string{post}, reads...); !maps.Equal(after, before) {
				t.Errorf("the adoption changed the post's rows:\n%s", storetest.LaterReleaseDiff(before, after))
			}
		})
	}
}

func laterMessageIntentOfAMirroredRetry(t *testing.T, rig *relayRig) (string, model.DeliveryIntent) {
	t.Helper()
	db := rig.database
	target := "session:" + laterRaced
	author := laterJSON(t, laterAuthor)
	body := "s-raced, a message of this build retried, which the later release mirrored into comments."
	post := laterString(t, db, "the message of this build", `
		insert into messages (issue_key, author, body, target) values ($1, $2, $3, $4) returning id::text
	`, relayIssue, author, body, target)
	laterExec(t, db, "the message's attempt, sent", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, envelope_id, claimed_at, created_at,
		                                requested_by)
		values ($1, 1, 'steer', $2, 'sent', 'envelope-raced', now() - interval '20 minutes', now() - interval '20 minutes', $3)
	`, post, laterRaced, author)
	what := "the Retry of this build in aside of the message"
	if attempt := createdAttempt(t, what, dispatchAs(t, rig.handler, http.MethodPost,
		"/api/v1/messages/"+post+"/deliveries", map[string]any{"delivery": "aside"})); attempt != 2 {
		t.Fatalf("%s answered attempt %d, want 2: an attempt of its own beside the sent one", what, attempt)
	}
	read := requireCommittedIntents(t, db, post, 1)[0]
	if key := model.MessageIdempotencyKey(post, "aside"); read.PostKind != model.IntentPostMessage || read.Attempt != 2 ||
		read.DedupeID != key {
		t.Fatalf("%s committed the intent %+v, want a message intent of attempt 2 under %s", what, read, key)
	}
	laterExec(t, db, "the later release's mirror of the message as a comment", `
		insert into comments (id, issue_key, author, body) select id, issue_key, author, body from messages where id = $1
	`, post)
	laterExec(t, db, "the mirrored comment's mention", `
		insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')
	`, post, target)
	created := appendEvent(t, db, rig.broker, model.Event{
		IssueKey: new(relayIssue), Type: "comment.created", Actor: laterAuthor,
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: post, IssueKey: new(relayIssue), Author: laterAuthor, Body: body,
			Mentions: []model.Mention{{Target: target, Delivery: "steer", SessionID: new(laterRaced)}},
		}},
	})
	laterExec(t, db, "the mirror's comment.created, published", `update event_delivery_state set published_at = now() where id = $1`, created.ID)
	laterCopyAttempts(t, db, post, target)
	return post, read
}

func laterCommentRetryCommits(_ context.Context, t *testing.T, run *laterRaceRun) func() {
	db, target := run.rig.database, "session:"+laterRaced
	claim := laterClaimAttempt(t, db.Pool, "the later release's comment Retry's claim of its mirror of attempt 2, lapsed "+
		"on both sides", run.post, 2, 2*model.DeliveryClaimLapse, target)
	intent := laterString(t, db, "that comment Retry's comment intent of attempt 2, under its claim", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at)
		values ('comment', $1, $2, 2, 'issue:' || $3, $4, 'mention', 'aside', $5, $6)
		returning id::text
	`, run.post, target, relayIssue, laterRaced, model.MessageIdempotencyKey(run.post, "aside"), claim)
	requireLaterInStep(t, db, "the attempt 2 the comment Retry took", run.post, target, 2, intent)
	run.before = run.rows(t)
	return func() { laterNeitherClaimedNorSent(t, run) }
}

func laterCommentRetrySettles(ctx context.Context, t *testing.T, run *laterRaceRun) func() {
	verdict := laterCommentRetryCommits(ctx, t, run)
	db := run.rig.database
	laterExec(t, db, "the later release's settle of attempt 2 on the message side", `
		update message_deliveries set state = 'sent', envelope_id = 'later-envelope' where message_id = $1 and attempt = 2
	`, run.post)
	laterExec(t, db, "the later release's settle of attempt 2 on the comment side", `
		update comment_deliveries set state = 'sent', envelope_id = 'later-envelope' where comment_id = $1 and attempt = 2
	`, run.post)
	run.before = run.rows(t)
	return verdict
}

func laterCommentIntentOfTheOwedCopy(t *testing.T, rig *relayRig, post string) {
	t.Helper()
	laterExec(t, rig.database, "the later release's comment intent of the copy of the carried message's attempt, under "+
		"its lapsed claim", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at)
		select 'comment', d.comment_id, d.target, d.attempt, 'issue:' || $2, $3, 'mention', d.delivery, $4, d.claimed_at
		from comment_deliveries d where d.comment_id = $1 and d.attempt = 1
	`, post, relayIssue, laterMoved, model.MessageIdempotencyKey(post, "steer"))
}

func seedLaterReplyOwedOnBothSides(t *testing.T, rig *relayRig) string {
	t.Helper()
	thread := seedLaterCarriedRows(t, rig.database, "s-carried, a message the later release carried, which the reply answers.",
		laterCarried)
	post := seedLaterThreadReply(t, rig.database, rig, thread, laterRaced,
		"s-raced, a reply in the carried thread whose attempts no intent names.")
	laterCopyAttempts(t, rig.database, post, "session:"+laterRaced)
	return post
}

func laterRetryOfTheOwedMirror(t *testing.T, rig *relayRig, post string) {
	t.Helper()
	what := "the Retry of this build in steer of the reply"
	if attempt := createdAttempt(t, what, dispatchAs(t, rig.handler, http.MethodPost,
		"/api/v1/messages/"+post+"/deliveries", map[string]any{"delivery": "steer"})); attempt != 2 {
		t.Errorf("%s answered attempt %d, want 2: the pending attempt, its claim lapsed, resumed", what, attempt)
	}
	committed := slices.DeleteFunc(intentsOfPost(t, rig.database, post), func(intent model.DeliveryIntent) bool {
		return intent.PostKind != model.IntentPostMessage || intent.Attempt != 2
	})
	if len(committed) != 1 || committed[0].State != model.IntentPending {
		t.Errorf("%s committed the message intents %+v of attempt 2, want one, pending", what, committed)
	}
}

// A Retry of the later release takes the first message's attempt after the batch read both
// messages' events and before the relay locks it. This build then sends neither, and counts no
// failure: the first event's next read leaves the attempt to that release, and the second
// message goes out behind it.
func TestAnAttemptTheLaterReleaseTakesDuringABatchFailsNoEvent(t *testing.T) {
	t.Parallel()
	target := "session:" + laterRaced
	rig := newRelayRig(t, newStandInListener(t, map[string]string{laterRaced: answersStored}, nil))
	db := rig.database
	var posts [2]string
	var intents [2]model.DeliveryIntent
	var written [2]int64
	for index := range posts {
		posts[index] = createdID(t, "a message to "+target, dispatchAs(t, rig.handler, http.MethodPost,
			"/api/v1/issues/"+relayIssue+"/messages",
			map[string]any{"body": "Please look.", "target": target, "delivery": "steer"}))
		intents[index] = requireCommittedIntents(t, db, posts[index], 1)[0]
		written[index] = eventOfPost(t, db, "message.created", posts[index])
	}
	deps, failures := countingRefusals(rig.deps(t))
	relay := deps.Intents
	take := sync.OnceFunc(func() {
		laterExec(t, db, "the later release's comment intent, which takes the first message's attempt", `
			insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
			                              dedupe_id, claimed_at)
			select 'comment', post_id, target, attempt, event_owner, addressee, 'mention', delivery, dedupe_id, claimed_at
			from delivery_intents where id = $1
		`, intents[0].ID)
	})
	deps.Intents = func(ctx context.Context, intent model.DeliveryIntent, turn *model.SendTurn, fence model.Fence) (model.IntentOutcome, error) {
		take()
		outcome, err := relay(ctx, intent, turn, fence)
		if intent.ID == intents[0].ID && (err != nil || !outcome.LeftToLaterRelease || !outcome.Unsent || outcome.Settled || outcome.Retry) {
			t.Errorf("the relay of the attempt the later release took answered %+v, %v, want it left pending without a send or retry", outcome, err)
		}
		return outcome, err
	}
	outbox := holding(t, deps)
	scan := func() {
		t.Helper()
		if _, err := scanBatch(testwait.Context(t), outbox.deps, unfenced{}, outbox.instance); err != nil {
			t.Fatalf("scan a batch: %v", err)
		}
	}

	scan()

	if sends := rig.listener.allSends(); len(sends) != 0 {
		t.Errorf("the batch sent %v, want nothing: the later release sends the first message, and the second waits behind it", sends)
	}
	for index, id := range written {
		if row := readEventRow(t, db, id); row.publishedAt != nil || row.attempts != 0 {
			t.Errorf("event %d has published_at %v and attempt_count %d after the batch, want it unpublished with no attempt counted",
				index+1, row.publishedAt, row.attempts)
		}
		dueNow(t, db, id)
	}
	response := httptest.NewRecorder()
	failures.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if body := response.Body.String(); strings.Contains(body, "envoy_dispatch_outbox_publish_failures_total{") {
		t.Errorf("/metrics body = %q, want no publish failure counted", body)
	}

	scan()

	if sends := rig.listener.allSends(); len(sends) != 1 || sends[0].key != intents[1].DedupeID {
		t.Errorf("the listener took %v, want the second message alone, once", sends)
	}
	first, second := readEventRow(t, db, written[0]), readEventRow(t, db, written[1])
	if first.publishedAt == nil || second.publishedAt == nil {
		t.Errorf("the events have published_at %v and %v after the second batch, want both published", first.publishedAt, second.publishedAt)
	}
	if slices.Contains(first.destinations, intentSubject(intents[0].ID)) || !slices.Contains(second.destinations, intentSubject(intents[1].ID)) {
		t.Errorf("the events record the destinations %v and %v, want the second's to name its message's intent, and the first's not to",
			first.destinations, second.destinations)
	}
	if left := intentByID(t, db, intents[0].ID); left.State != model.IntentPending || left.AttemptCount != 0 {
		t.Errorf("the first message's intent reads %+v, want it pending with no try counted", left)
	}
}

func TestACopyBehindTheMentionALaterReleaseTookIsDueAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		prepare func(t *testing.T, rig *relayRig, comment string, intent model.DeliveryIntent)
	}{
		{"the relay reads the comment", func(*testing.T, *relayRig, string, model.DeliveryIntent) {}},
		{"no build reads the comment and the mention is past its day", func(t *testing.T, rig *relayRig, comment string, intent model.DeliveryIntent) {
			execOne(t, rig, "leave a resolver that no build decodes", unreadableResolver, comment)
			ageIntent(t, rig.database, intent.ID, model.IntentMaxRetryAge)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRelayRig(t, newStandInListener(t, map[string]string{laterRaced: answersStored}, nil))
			db := rig.database
			claimIssue(t, db, relayIssue, model.Actor{Kind: "session", ID: laterRaced})
			comment := rig.mention(t, "Please look.", nil, "session:"+laterRaced)
			intent := requireCommittedIntents(t, db, comment, 1)[0]
			created := eventOfPost(t, db, "comment.created", comment)
			row.prepare(t, rig, comment, intent)
			deps, failures := countingRefusals(rig.admittedDeps(t))
			relay := deps.Intents
			deps.Intents = func(ctx context.Context, relayed model.DeliveryIntent, turn *model.SendTurn, fence model.Fence) (model.IntentOutcome, error) {
				laterExec(t, db, "the later release's message intent, which takes the mention's attempt", `
					insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
					                              dedupe_id, claimed_at)
					select 'message', post_id, target, attempt, event_owner, addressee, 'direct', delivery, dedupe_id, claimed_at
					from delivery_intents where id = $1
				`, intent.ID)
				return relay(ctx, relayed, turn, fence)
			}
			outbox := holding(t, deps)
			scan := func() batchResult {
				t.Helper()
				result, err := scanBatch(testwait.Context(t), outbox.deps, unfenced{}, outbox.instance)
				if err != nil {
					t.Fatalf("scan a batch: %v", err)
				}
				return result
			}
			copies := func() int { return countOfCopies(rig.listener.lanes.of(laterRaced), envelopeKey(created)) }

			if first := scan(); first.blocked || first.natsLost {
				t.Errorf("the batch reads %+v, want neither blocked nor NATS lost: nothing it sent failed", first)
			}
			event := readEventRow(t, db, created)
			if event.publishedAt != nil || event.attempts != 0 || event.nextAttempt == nil {
				t.Errorf("the event has published_at %v, attempt_count %d and next_attempt_at %v, want it unpublished, with no attempt counted and due again",
					event.publishedAt, event.attempts, event.nextAttempt)
			}
			if sends, copied := rig.listener.allSends(), copies(); len(sends) != 0 || copied != 0 {
				t.Errorf("the batch sent %v and %d copies, want neither", sends, copied)
			}
			response := httptest.NewRecorder()
			failures.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
			if body := response.Body.String(); strings.Contains(body, "envoy_dispatch_outbox_publish_failures_total{") {
				t.Errorf("/metrics body = %q, want no publish failure counted", body)
			}

			dueNow(t, db, created)
			scan()

			if sends, copied := rig.listener.allSends(), copies(); len(sends) != 0 || copied != 1 {
				t.Errorf("after the next batch the listener took %v and the session has %d copies, want no send of the mention and one copy", sends, copied)
			}
			if publishedAt(t, db, created) == nil {
				t.Error("the event is not published once its copy went out")
			}
		})
	}
}
