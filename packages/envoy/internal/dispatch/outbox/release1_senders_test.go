package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The sessions of TestTheOutboxLeavesARelease1PostAlone, one for each lane a row of it is on.
const (
	laterDirect  = "s-direct"
	laterPast    = "s-past"
	laterCarried = "s-carried"
	laterRetried = "s-retried"
	laterCast    = "s-cast"
	laterTaken   = "s-taken"
	laterMoved   = "s-moved"
	laterEdited  = "s-edited"
	laterReplied = "s-replied"
	laterLate    = "s-late"
	laterFlaky   = "s-flaky"
	laterEarly   = "s-early"
	laterWindow  = "s-window"
	laterAdopted = "s-adopted"
	laterMirror  = "s-mirrored"
	laterNamed   = "s-named"
)

// laterAuthor writes every post of the test.
var laterAuthor = model.Actor{Kind: "user", ID: "alice"}

// laterPassRead names the intent pass's read of the due intents (loadDuePassIntents) among the
// statements the outbox ran: each pass runs it once, before any relay of the pass.
var laterPassRead = []string{"from delivery_intents newer", "union all"}

// laterPlanSizes are the row counts of comments, messages and events at which the test reads the
// outbox's plans: the backlogs at which TestTheClaimSkipsPendingCommandsAndBackedOffRows reads
// the plan of the event claim.
var laterPlanSizes = []int{1000, 16000}

// TestTheOutboxLeavesARelease1PostAlone: while this build serves one database beside a later
// release that keeps direct messages as comments, the outbox leaves every row only that release
// writes or relays as it found it - no send, no settle, no claim, no renewal of a claim, no
// adoption - and none of them holds back a row of this build behind it on its lane.
//
// The later release's rows are written by SQL, comments_one_owner dropped in the test's own
// database and T-1 routed to s-edited, each with an intent of this build behind it on its lane
// where it has an intent:
//   - a direct post (a comment with no issue and no document) whose attempt has no claim and whose
//     intent waits out a back-off on agent:s-direct, with a direct message to s-direct behind it;
//   - a direct post whose intent, first tried in its first minute, committed 30 hours ago, past
//     the day of an intent tried inside it, on agent:s-past, its attempt under the later
//     release's live claim, with a direct message to s-past behind it;
//   - two carried posts (a comment and a message of one id, with no comment.created) whose
//     attempts are mirrored on the message side and named there by their comment intents, due on
//     T-1's lane to s-carried - the first's new attempt under a lapsed claim, its first attempt
//     abandoned behind it, the second's attempt with no claim - with an issue comment to s-carried
//     behind them;
//   - a carried direct message whose new attempt a Retry of this build in the same mode took over
//     through the route, its message intent due on agent:s-retried beside the later release's
//     comment intent of the same attempt, with a direct message to s-retried behind it;
//   - a carried broadcast copy to s-cast in the same state, the Retry's intent a broadcast one, with
//     a direct message to s-cast behind it;
//   - a reply of the later release on T-1 to s-taken in the carried thread, with its comment.created,
//     whose attempt 2, a Retry of this build as a message, waits out a back-off under its message
//     intent, and whose copy of that attempt on the comment side that release's comment Retry took
//     over with its claim and its comment intent, due, with an issue comment to s-taken behind them;
//   - a carried post whose own first attempt only the adoption's comment arm owes;
//   - the first carried post's edit adding a mention of s-edited, T-1's session, its event still
//     to be published;
//   - a reply in the carried thread (a message and a comment of one id, with its comment.created)
//     whose intent is relayed, and a Retry of this build of the reply as a message, whose message
//     attempt the later release mirrored to the comment side, both claims lapsed;
//   - two full batches (batchSize each), older than any attempt an older build left and owed but
//     for an intent that names each, which only the adoption's read leaves out: replies on T-1 to
//     s-mirrored, each with a Retry of this build as a message, pending under a claim that lapsed
//     66 hours ago, its message intent waiting out a back-off three hours out, which the later
//     release mirrored to the comment side in step; and posts on T-1 the later release carried
//     into comments, to s-named, whose message attempt and its comment side are pending in step
//     under a claim that lapsed 65 hours ago, named by a comment intent that waits out a back-off;
//   - two posts to the role later-kept that it carried into comments, one on T-2 and one on no
//     issue and no document, each with its attempt on both sides queued with no session and no
//     reply under the copy of its delivery kept on the role's kept lane, which names it as a
//     comment; the expiry notice of each, the second's with its forward unconfirmed, comes just
//     before the notice of a post of this build on T-1 to the role, a message behind the first and
//     a comment behind the second, its attempt queued under a copy of its own.
//
// Beside them go a carried message to s-moved whose pending attempt, its claim lapsed, no comment
// intent names, which this build adopts and sends; two direct messages of this build whose intents
// committed 30 hours ago and were never tried, one to s-late behind a direct message whose event is
// not published yet and one to s-flaky, whose listener is down until the test brings it up; a direct
// message to s-early committed 30 hours ago and first tried in its first minute; a direct message to
// s-window whose intent committed 73 hours ago and was never tried; and a message to s-adopted that
// an older build left pending 60 hours ago, whose listener answers maybe_stored. The outbox reads
// the kept lanes and the expiry notices from a NATS server of the test's own.
//
// The outbox's first intent pass adopts the messages to s-moved and to s-adopted, past the batches
// of later attempts older than them; sends each message of this build behind an intent of the later
// release, and the one to s-moved, each by its one relay in that pass; tries the messages to s-flaky
// and to s-adopted and backs them off, not failed; and fails the messages to s-early, past the day
// it was first tried in, and to s-window, past its window, with no send. While another transaction
// holds T-2's owner lock, the expiry pass reads past every notice of later-kept and records the end
// of each copy as its notice names it, which the later release reads to settle its own attempts,
// and settles the attempt of each post of this build behind the carried posts; once the ends are
// past their 73 hours, the prune deletes those of this build's posts and keeps the carried posts'.
// After a pass the test woke, the message to s-late is not sent ahead of the
// one before it. Once the earlier event is published and s-flaky's listener is up, both messages to
// s-late are sent, in their lane's order, and the one to s-flaky is sent. Once the adopted message's
// attempt is past its 72 hours, its intent is failed by a relay that read it past its bound and sent
// nothing. With the holder at rest the edit's event is published, to T-1's topic and to s-edited's,
// with no relay destination for its intent. Then, after three more passes, each with a claim
// renewal, and a read of when the intent pass is next due, every one of the later release's rows
// reads as it did, the comment side it mirrored of this build's Retries among them, the stand-in
// listener took one send of each intent of this build and of the reply's and nothing else but the
// failed tries of the messages to s-flaky and to s-adopted, this build's Retries of the carried
// direct message and broadcast copy were neither tried nor sent, no send went under either key of
// the attempt both builds retried, the pass names its next wake at the back-off of this build's
// Retries of the mirrored replies and none earlier for the back-offs of the later release's
// intents, the abandoned attempt is not settled, and, with comments, messages and events at the
// row counts of the package's plan test, none of the outbox's reads scans them whole or reads them
// by no index condition.
func TestTheOutboxLeavesARelease1PostAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	answers := map[string]string{laterFlaky: answersOutage, laterAdopted: answersMaybeStored}
	for _, session := range []string{
		laterDirect, laterPast, laterCarried, laterRetried, laterCast, laterTaken, laterMoved, laterEdited, laterReplied,
		laterLate, laterEarly, laterWindow,
	} {
		answers[session] = answersStored
	}
	listener := newStandInListener(t, answers, nil)
	rig := newRelayRig(t, listener)
	db := rig.database
	laterExec(t, db, "the drop of comments_one_owner", `alter table comments drop constraint comments_one_owner`)
	_, keptLanes := streamClient(t)
	laterExec(t, db, "T-1's route to the session the edit mentions",
		`update issues set route = $2 where key = $1`, relayIssue, "session:"+laterEdited)

	direct := seedLaterDirectPost(t, db)
	message := rig.directMessage(t, laterDirect, "s-direct, a message of this build behind the direct post.")
	past := seedLaterDirectPostPastItsDay(t, db)
	pastMessage := rig.directMessage(t, laterPast, "s-past, a message of this build behind the direct post.")
	carried := seedLaterCarriedPost(t, db)
	claimFree := seedLaterCarriedPostClaimFree(t, db)
	comment := rig.mention(t, "s-carried, a comment of this build behind the carried posts.", nil, "session:"+laterCarried)
	retried := seedLaterMovedRetry(t, db, rig, laterRetried, model.IntentPostMessage)
	retriedMessage := rig.directMessage(t, laterRetried, "s-retried, a message of this build behind the Retry.")
	cast := seedLaterMovedRetry(t, db, rig, laterCast, model.IntentPostBroadcast)
	castMessage := rig.directMessage(t, laterCast, "s-cast, a message of this build behind the Retry of the copy.")
	takenOver := seedLaterRetriesOfAReply(t, db, rig, carried)
	takenOverComment := rig.mention(t, "s-taken, a comment of this build behind the Retries of a reply.", nil, "session:"+laterTaken)
	moved := seedLaterCarriedMessageOwed(t, db)
	owedCopy := seedLaterCopyTheCommentArmOwes(t, db)
	edit := seedLaterEdit(t, db, rig, carried)
	reply, replyKey := seedLaterReply(t, db, rig, carried)
	replyRetry := seedLaterReplyRetry(t, db, reply)
	earlier := rig.directMessage(t, laterLate, "s-late, a message whose event is not published yet.")
	old := rig.directMessage(t, laterLate, "s-late, a message whose intent committed 30 hours ago.")
	flaky := rig.directMessage(t, laterFlaky, "s-flaky, a message whose intent committed 30 hours ago.")
	early := rig.directMessage(t, laterEarly, "s-early, a message first tried in its first day.")
	window := rig.directMessage(t, laterWindow, "s-window, a message whose intent committed 73 hours ago.")
	adopted := seedOldBuildMessage(t, db, rig)
	mirrors := seedLaterRetryMirrors(t, db, batchSize)
	named := seedLaterNamedMessageAttempts(t, db, batchSize)
	roleExpiries := seedLaterRoleExpiries(t, db, keptLanes)

	behind := map[string]model.DeliveryIntent{
		"the direct message behind the direct post in back-off":             requireCommittedIntents(t, db, message, 1)[0],
		"the direct message behind the direct post past its day":            requireCommittedIntents(t, db, pastMessage, 1)[0],
		"the issue comment behind the carried posts":                        requireCommittedIntents(t, db, comment, 1)[0],
		"the direct message behind the Retry of the carried direct message": requireCommittedIntents(t, db, retriedMessage, 1)[0],
		"the direct message behind the Retry of the carried broadcast copy": requireCommittedIntents(t, db, castMessage, 1)[0],
		"the issue comment behind both builds' Retries of a reply":          requireCommittedIntents(t, db, takenOverComment, 1)[0],
	}
	intents := maps.Clone(behind)
	intents["the Retry of this build of the reply as a message"] = intentByID(t, db, replyRetry)
	for _, read := range intentsOfPost(t, db, reply) {
		if read.PostKind == model.IntentPostComment {
			intents["the reply in the carried thread"] = read
		}
	}
	earlierIntent := requireCommittedIntents(t, db, earlier, 1)[0]
	oldIntent := requireCommittedIntents(t, db, old, 1)[0]
	flakyIntent := requireCommittedIntents(t, db, flaky, 1)[0]
	laterExec(t, db, "the 30 hours since the old messages' intents committed",
		`update delivery_intents set created_at = now() - interval '30 hours' where id = any($1::uuid[])`,
		[]string{oldIntent.ID, flakyIntent.ID})
	earlyIntent := requireCommittedIntents(t, db, early, 1)[0]
	laterExec(t, db, "the 30 hours since the message to s-early committed, tried in its first minute", `
		update delivery_intents
		set created_at = now() - interval '30 hours', first_tried_at = now() - interval '30 hours' + interval '1 minute',
		    attempt_count = 1, next_attempt_at = now(), last_error = 'the listener was not up'
		where id = $1
	`, earlyIntent.ID)
	windowIntent := requireCommittedIntents(t, db, window, 1)[0]
	laterExec(t, db, "the 73 hours since the message to s-window committed",
		`update delivery_intents set created_at = now() - interval '73 hours' where id = $1`, windowIntent.ID)
	laterExec(t, db, "the events of this build's writes, published as a batch beside them left them", `
		update events set published_at = now() where id = any($1)
	`, []int64{
		eventOfPost(t, db, "message.created", message), eventOfPost(t, db, "message.created", pastMessage),
		eventOfPost(t, db, "comment.created", comment), eventOfPost(t, db, "message.created", retriedMessage),
		eventOfPost(t, db, "message.created", castMessage), eventOfPost(t, db, "comment.created", takenOverComment),
		eventOfPost(t, db, "message.created", early),
		eventOfPost(t, db, "message.created", old), eventOfPost(t, db, "message.created", flaky),
		eventOfPost(t, db, "message.created", window),
	})
	earlierEvent := eventOfPost(t, db, "message.created", earlier)
	laterExec(t, db, "the earlier message's event, held unpublished",
		`update events set next_attempt_at = now() + interval '1 hour' where id = $1`, earlierEvent)

	laterPosts := append([]string{direct.post, direct.abandonedPost, past, carried, claimFree, retried, cast, takenOver, owedCopy}, named...)
	laterPosts = append(laterPosts, roleExpiries.carried...)
	before := storetest.LaterReleaseRows(t, db, laterPosts, laterRowReads...)
	mirrored := append([]string{reply}, mirrors...)
	mirroredBefore := storetest.LaterReleaseRows(t, db, mirrored, laterMirroredReads...)

	statements := &storetest.StatementArgsRecorder{}
	deps := rig.deps(t)
	traced := tracedStore(t, db, statements)
	deps.Store, deps.IntentStore = traced, traced
	deps.KeptLanes = keptLanes
	relays := &laterRelays{
		t: t, listener: listener, statements: statements, database: db, parked: adopted,
		made: map[string][]laterRelay{},
	}
	deps.Intents = relays.wrap(deps.Intents)
	timers := clocktest.New(time.Time{})
	var arms atomic.Int64
	outbox := New(deps)
	outbox.clock = timers
	outbox.afterIntentPassArmed = func(time.Duration) { arms.Add(1) }
	atRest := restReading(t, outbox)
	// A pass that took a carried post's owner lock would wait on this one.
	ownerLock, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds %s's owner lock: %v", laterOwnedIssue, err)
	}
	defer ownerLock.Rollback(context.Background())
	if err := store.LockOwner(ctx, ownerLock, store.IssueOwner(laterOwnedIssue)); err != nil {
		t.Fatalf("take %s's owner lock: %v", laterOwnedIssue, err)
	}
	t.Cleanup(runOn(t, outbox))

	waitFor(t, "the outbox's first intent pass to end", func() bool {
		return len(statements.Matching(laterPassRead...)) > 1 || arms.Load() > 0
	})
	for _, name := range slices.Sorted(maps.Keys(behind)) {
		intent := behind[name]
		if passes, now := relays.passesOf(intent.ID), intentByID(t, db, intent.ID); !slices.Equal(passes, []int{1}) ||
			now.State != model.IntentSent {
			t.Errorf("%s reads %+v (last error %v) after the first pass, relayed in the passes %v, want it sent by its "+
				"one relay in the first pass: the later release's intent before it on its lane held it back",
				name, now, now.LastError, passes)
		}
	}
	movedIntents := intentsOfPost(t, db, moved)
	if len(movedIntents) != 1 || movedIntents[0].State != model.IntentSent || !slices.Equal(relays.passesOf(movedIntents[0].ID), []int{1}) {
		t.Errorf("the carried message's attempt no comment intent names has the intents %+v after the first pass, "+
			"want one, adopted and sent by its one relay in that pass", movedIntents)
	}
	for _, intent := range movedIntents {
		intents["the carried message's attempt no comment intent names, adopted"] = intent
	}
	adoptedIntents := intentsOfPost(t, db, adopted)
	if len(adoptedIntents) != 1 {
		t.Fatalf("the older build's attempt has the intents %+v after the first pass, want one, adopted by it "+
			"past the batches of the later release's attempts older than it", adoptedIntents)
	}
	adoptedIntent := adoptedIntents[0]
	for _, tried := range []struct {
		name, answered string
		intent         model.DeliveryIntent
	}{
		{"the 30-hour message to s-flaky", sendOutage, flakyIntent},
		{"the message to s-adopted, adopted 60 hours after its attempt opened", sendMaybeStored, adoptedIntent},
	} {
		now, passes, sends := intentByID(t, db, tried.intent.ID), relays.passesOf(tried.intent.ID), listener.sendsUnder(tried.intent.DedupeID)
		if len(passes) == 0 || passes[0] != 1 || now.State != model.IntentPending || now.NextAttemptAt == nil ||
			len(sends) == 0 || len(sendsAnsweredOtherThan(sends, tried.answered)) > 0 {
			t.Errorf("%s reads %+v (last error %v) after the first pass, relayed in the passes %v, the stand-in taking %v, "+
				"want it tried in the first pass, each send answered %s, and pending, backed off: it is inside its bound",
				tried.name, now, now.LastError, passes, sends, tried.answered)
		}
	}
	for name, intent := range map[string]model.DeliveryIntent{
		"the message to s-early, past the day it was first tried in": earlyIntent,
		"the message to s-window, past its window, never tried":      windowIntent,
	} {
		if now, sends := intentByID(t, db, intent.ID), listener.sendsUnder(intent.DedupeID); now.State != model.IntentFailed || len(sends) > 0 {
			t.Errorf("%s reads %+v (last error %v) after the first pass, the stand-in taking %v under its key, "+
				"want it failed by that pass with no send", name, now, now.LastError, sends)
		}
	}
	laterAwaitSettled(t, db, "the relay to settle each intent behind the later release's rows, and the reply's", intents)
	testwait.Until(t, "the expiry pass to read past the notices of the later release's carried role posts", func() (int64, bool) {
		cursor := expiryCursor(t, db)
		return cursor, cursor == int64(roleExpiries.last)
	})
	requireLaterRoleExpiriesPassed(t, db, roleExpiries)
	if err := ownerLock.Rollback(ctx); err != nil {
		t.Fatalf("release %s's owner lock: %v", laterOwnedIssue, err)
	}
	requireCarriedEndsOutliveThePrune(t, db, outbox.instance, roleExpiries)

	waitFor(t, "a pass to arm its timer for a back-off", func() bool { return arms.Load() > 0 })
	passes := arms.Load()
	outbox.signalIntents()
	waitFor(t, "the pass the wake ran to end", func() bool { return arms.Load() > passes })
	if sends := listener.sendsUnder(oldIntent.DedupeID); len(sends) > 0 {
		t.Errorf("the listener took %v under the 30-hour message's key while the message before it on s-late's lane "+
			"waited for its event, want none: it went out of its lane's order", sends)
	}
	if held := intentByID(t, db, oldIntent.ID); held.State != model.IntentPending {
		t.Errorf("the 30-hour message's intent reads %+v (last error %v) behind the earlier message, want it pending",
			held, held.LastError)
	}

	laterExec(t, db, "the earlier message's event, due", `update events set next_attempt_at = now() where id = $1`, earlierEvent)
	listener.answer(laterFlaky, answersStored)
	dueIntent(t, db, flakyIntent.ID)
	outbox.signal()
	lateIntents := map[string]model.DeliveryIntent{
		"the direct message to s-late whose event was not published":       earlierIntent,
		"the direct message to s-late committed 30 hours ago, never tried": oldIntent,
		"the direct message to s-flaky committed 30 hours ago":             flakyIntent,
	}
	awaitFiring(t, timers, "the messages of this build to s-late and s-flaky settled", func() bool {
		for _, intent := range lateIntents {
			if intentByID(t, db, intent.ID).State == model.IntentPending {
				return false
			}
		}
		return true
	})
	rig.requireSentInOrder(t, laterLate, []model.DeliveryIntent{earlierIntent, oldIntent})
	maps.Copy(intents, lateIntents)

	triedAtAdoption := listener.sendsUnder(adoptedIntent.DedupeID)
	laterExec(t, db, "the 13 hours that put the adopted message's attempt past its window", `
		with attempt as (
			update message_deliveries set created_at = created_at - interval '13 hours' where message_id = $1
		)
		update delivery_intents
		set created_at = created_at - interval '13 hours', first_tried_at = first_tried_at - interval '13 hours'
		where id = $2
	`, adopted, adoptedIntent.ID)
	dueIntent(t, db, adoptedIntent.ID)
	awaitFiring(t, timers, "the adopted message past its window settled", func() bool {
		return intentByID(t, db, adoptedIntent.ID).State != model.IntentPending
	})
	adoptedRelays := relays.of(adoptedIntent.ID)
	if given := intentByID(t, db, adoptedIntent.ID); given.State != model.IntentFailed || len(adoptedRelays) == 0 ||
		!adoptedRelays[len(adoptedRelays)-1].pastBound || adoptedRelays[len(adoptedRelays)-1].sends > 0 {
		t.Errorf("the adopted message past its window reads %+v (last error %v), relayed %+v, want it failed by a relay "+
			"that read it past its bound and sent nothing", given, given.LastError, adoptedRelays)
	}
	if taken := listener.sendsUnder(adoptedIntent.DedupeID); len(taken) != len(triedAtAdoption) {
		t.Errorf("the stand-in took %v under the adopted message's key, want only %v, its tries inside its window",
			taken, triedAtAdoption)
	}

	atRest("the holder resting once every intent of this build has settled")
	if publishedAt(t, db, edit) == nil {
		t.Errorf("the carried post's edit %d is unpublished with the holder at rest, want it published: a copy of it waits", edit)
	}
	for _, topic := range []string{
		contracts.LegacyDispatchIssueSubject(relayIssue, "comment.edited"), contracts.LegacyAgentSubject(laterEdited),
	} {
		if !rig.published.tookOn(topic, edit) {
			t.Errorf("the carried post's edit %d reached no copy on %s", edit, topic)
		}
	}
	var destinations []string
	if err := db.Pool.QueryRow(ctx, `select published_destinations from events where id = $1`, edit).Scan(&destinations); err != nil {
		t.Fatalf("read where the edit %d went: %v", edit, err)
	}
	for _, destination := range destinations {
		if strings.HasPrefix(destination, intentSubjectPrefix) {
			t.Errorf("the edit %d went to %v, a relay destination of the later release's intent among them", edit, destinations)
		}
	}

	for pass := range 3 {
		ran := len(statements.Matching(laterPassRead...))
		outbox.signalIntents()
		outbox.signal()
		waitFor(t, fmt.Sprintf("intent pass %d after the rest", pass+1), func() bool {
			return len(statements.Matching(laterPassRead...)) > ran
		})
		if err := outbox.renewPendingIntentClaims(ctx, outbox.instance); err != nil {
			t.Fatalf("renew the pending intents' claims: %v", err)
		}
	}

	for _, name := range slices.Sorted(maps.Keys(intents)) {
		if settled := intentByID(t, db, intents[name].ID); settled.State != model.IntentSent {
			t.Errorf("%s settled %+v (last error %v), want sent", name, settled, settled.LastError)
		}
	}
	sent := map[string]bool{}
	for _, intent := range intents {
		sent[intent.DedupeID] = true
		if taken := sendsAnsweredOtherThan(listener.sendsUnder(intent.DedupeID), sendOutage); len(taken) != 1 {
			t.Errorf("the stand-in took %v under %s, want one send", taken, intent.DedupeID)
		}
	}
	if !sent[replyKey] {
		t.Errorf("the reply's intent carries a key other than %s", replyKey)
	}
	for _, send := range listener.allSends() {
		failedTry := (send.answered == sendOutage && send.key == flakyIntent.DedupeID) ||
			(send.answered == sendMaybeStored && send.key == adoptedIntent.DedupeID)
		if !sent[send.key] && !failedTry {
			t.Errorf("the stand-in took %s, which is no send of an intent of this build's or of the reply's", send)
		}
	}
	for _, post := range []string{retried, cast} {
		key := model.MessageIdempotencyKey(post, "steer")
		if taken := listener.sendsUnder(key); len(taken) > 0 {
			t.Errorf("the stand-in took %v under %s, the key of this build's Retry of an attempt the later release sends", taken, key)
		}
		for _, intent := range intentsOfPost(t, db, post) {
			if intent.PostKind != model.IntentPostComment && (intent.State != model.IntentPending || intent.AttemptCount != 0 || intent.FirstTriedAt != nil) {
				t.Errorf("this build's Retry of %s reads %+v, want it pending, never tried and never claimed by a try", post, intent)
			}
		}
	}
	for _, key := range []string{
		model.MessageIdempotencyKey(takenOver, "steer"), model.CommentMentionIdempotencyKey(takenOver, "session:"+laterTaken, "steer"),
	} {
		if taken := listener.sendsUnder(key); len(taken) > 0 {
			t.Errorf("the stand-in took %v under %s, a key of both builds' Retries of the reply's attempt 2", taken, key)
		}
	}

	var mirrorsDue *int64
	if err := db.Pool.QueryRow(ctx, `
		select (extract(epoch from min(next_attempt_at) - now()) * 1000000)::bigint from delivery_intents
		where post_kind = 'message' and post_id = any($1::uuid[]) and state = 'pending'
	`, mirrors).Scan(&mirrorsDue); err != nil {
		t.Fatalf("read when this build's Retries of the mirrored replies are next due: %v", err)
	}
	if mirrorsDue == nil {
		t.Fatalf("this build's Retries of the mirrored replies have no pending intent, want each still waiting out its back-off")
	}
	mirrorsWait := time.Duration(*mirrorsDue) * time.Microsecond
	if due := outbox.nextIntentPass(ctx, false, time.Time{}); !due.relaying || (due.relay-mirrorsWait).Abs() > time.Minute {
		t.Errorf("the intent pass names a wake in %s (relaying %t), want one at the back-off of this build's Retries of the "+
			"mirrored replies, %s out, and none earlier for the later release's intents waiting out a back-off",
			due.relay, due.relaying, mirrorsWait)
	}
	abandoned := mentionComment{ctx: ctx, deps: deps, id: carried, event: model.Event{
		IssueKey: new(relayIssue), Type: "comment.created", Actor: laterAuthor,
		Payload: map[string]any{"id": carried},
	}}
	if _, err := abandoned.settleAbandoned(targetMentions, "session:"+laterCarried); err != nil {
		t.Fatalf("settle the carried post's abandoned attempt: %v", err)
	}

	if after := storetest.LaterReleaseRows(t, db, laterPosts, laterRowReads...); !maps.Equal(after, before) {
		t.Errorf("the later release's rows changed:\n%s", storetest.LaterReleaseDiff(before, after))
	}
	if after := storetest.LaterReleaseRows(t, db, mirrored, laterMirroredReads...); !maps.Equal(after, mirroredBefore) {
		t.Errorf("the comment attempts the later release mirrored of this build's Retries changed:\n%s",
			storetest.LaterReleaseDiff(mirroredBefore, after))
	}

	reads := []struct{ name, fragment string }{
		{"the intent pass's read of the due intents", "from delivery_intents newer"},
		{"the adoption's read of the attempts an older build left", "order by 11"},
		{"the batch's read of its events' intents", "waiting_on_newer"},
		{"the read of when the intent pass is next due", "min(d.next_attempt_at)"},
	}
	ran := map[string]storetest.RecordedStatement{}
	for _, read := range reads {
		matched := statements.Matching(read.fragment)
		if len(matched) == 0 {
			t.Errorf("the outbox ran no statement holding %q (%s)", read.fragment, read.name)
			continue
		}
		ran[read.name] = matched[len(matched)-1]
	}
	for _, size := range laterPlanSizes {
		laterPostsAtSize(t, db, size)
		for _, read := range reads {
			if statement, ok := ran[read.name]; ok {
				name := fmt.Sprintf("%s, at %d rows of each", read.name, size)
				storetest.RequireNoScanOfPosts(t, name, laterPlan(t, db, name, statement))
			}
		}
	}
}

// laterAwaitSettled waits until the relay has settled each of intents, naming each one's state in
// the reading a give-up prints.
func laterAwaitSettled(t *testing.T, db *store.Store, what string, intents map[string]model.DeliveryIntent) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		var reading []string
		settled := true
		for _, name := range slices.Sorted(maps.Keys(intents)) {
			now := intentByID(t, db, intents[name].ID)
			reading = append(reading, name+": "+now.State)
			settled = settled && now.State != model.IntentPending
		}
		return strings.Join(reading, "; "), settled
	})
}

// requireLaterRoleExpiriesPassed fails t unless the expiry pass recorded the end of each copy whose
// notice it read, and no other, and settled the attempt of each post of this build behind the later
// release's carried posts: failed with its envelope cleared, and one receipt of it.
func requireLaterRoleExpiriesPassed(t *testing.T, db *store.Store, expiries laterRoleExpiries) {
	t.Helper()
	ends := keptDeliveryEnds(t, db)
	if !maps.Equal(ends, expiries.ends) {
		t.Errorf("the recorded ends of kept deliveries are %+v, want the end of each copy whose notice the pass read, %+v", ends, expiries.ends)
	}
	for _, behind := range expiries.behind {
		if got := roleAttempts(t, db, behind.post); !slices.Equal(got, []roleAttempt{expiredAttempt(behind.queued)}) {
			t.Errorf("the %s %s behind a carried post has the attempts %+v, want its queued one settled", behind.post.Kind, behind.post.ID, got)
		}
		checkExpiredReceipts(t, deliveryReceipts(t, db, behind.post), behind.post, laterRole, []roleAttempt{behind.queued},
			model.KeptDeliveryExpiredError(false))
	}
}

// requireCarriedEndsOutliveThePrune moves every recorded end of a kept delivery past its 73 hours,
// prunes them as holder's expiry pass does (store.PruneKeptDeliveryExpiries), and fails t unless the
// prune kept the ends of the later release's carried posts and deleted the rest.
func requireCarriedEndsOutliveThePrune(t *testing.T, db *store.Store, holder uuid.UUID, expiries laterRoleExpiries) {
	t.Helper()
	laterExec(t, db, "the 74 hours since each end was recorded",
		`update kept_delivery_expiries set recorded_at = recorded_at - interval '74 hours'`)
	if _, err := store.PruneKeptDeliveryExpiries(context.Background(), db.Pool, publisherHold, holder); err != nil {
		t.Fatalf("prune the recorded ends of kept deliveries: %v", err)
	}
	want := maps.Clone(expiries.ends)
	maps.DeleteFunc(want, func(_ string, end keptDeliveryExpiryRow) bool { return !slices.Contains(expiries.carried, end.post) })
	ends := keptDeliveryEnds(t, db)
	if !maps.Equal(ends, want) {
		t.Errorf("the ends of kept deliveries past their retention after the prune are %+v, want only the carried posts', %+v", ends, want)
	}
}

// laterRelay is one relay the outbox made of an intent: the intent pass it ran in, counted by the
// due reads the outbox had run as it began (laterPassRead), whether the outbox read the intent past
// its bound, and how many sends the stand-in took under the intent's key while it ran.
type laterRelay struct {
	pass      int
	pastBound bool
	sends     int
}

// laterRelays records each relay the outbox makes, by intent (wrap). The outbox relays one intent
// once at a time, so the sends under its key while a relay of it runs are that relay's. After each
// relay of an intent of the post parked that ends in a retry, it holds the intent's next try an
// hour out, so no try of it falls between the test's steps until the test makes it due.
type laterRelays struct {
	t          *testing.T
	listener   *standInListener
	statements *storetest.StatementArgsRecorder
	database   *store.Store
	parked     string

	mu   sync.Mutex
	made map[string][]laterRelay
}

// wrap is relay, each of its calls recorded.
func (r *laterRelays) wrap(relay model.RelayFunc) model.RelayFunc {
	return func(ctx context.Context, intent model.DeliveryIntent, turn *model.SendTurn, fence model.Fence) (model.IntentOutcome, error) {
		made := laterRelay{pass: len(r.statements.Matching(laterPassRead...)), pastBound: intent.GivesUp()}
		sendsBefore := len(r.listener.sendsUnder(intent.DedupeID))
		outcome, err := relay(ctx, intent, turn, fence)
		made.sends = len(r.listener.sendsUnder(intent.DedupeID)) - sendsBefore
		if err == nil && outcome.Retry && intent.PostID == r.parked {
			if _, parkErr := r.database.Pool.Exec(context.Background(), `
				update delivery_intents set next_attempt_at = now() + interval '1 hour' where id = $1 and state = 'pending'
			`, intent.ID); parkErr != nil {
				r.t.Errorf("hold the next try of the intent %s an hour out: %v", intent.ID, parkErr)
			}
		}
		r.mu.Lock()
		r.made[intent.ID] = append(r.made[intent.ID], made)
		r.mu.Unlock()
		return outcome, err
	}
}

// of is every relay of the intent id so far, in the order each ended.
func (r *laterRelays) of(id string) []laterRelay {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.made[id])
}

// passesOf is the pass of every relay of the intent id so far.
func (r *laterRelays) passesOf(id string) []int {
	var passes []int
	for _, relay := range r.of(id) {
		passes = append(passes, relay.pass)
	}
	return passes
}

// laterRowReads are the reads of every row of a post the later release wrote, by table, and
// laterMirroredReads those of the comment attempt 2 it mirrored of each Retry of this build as a
// message, the reply's and the mirrored replies'. Each answers its rows as JSON in a fixed order,
// or a count, with $1 the posts' ids.
var (
	laterRowReads = slices.Concat(storetest.PostCommentSideReads, []string{storetest.PostFallbackCopiesRead},
		storetest.PostMessageSideReads)
	laterMirroredReads = []string{
		`select 'mirrored comment attempt', coalesce(string_agg(to_jsonb(r)::text, E'\n' order by r.comment_id), '')
		 from comment_deliveries r where r.comment_id = any($1::uuid[]) and r.attempt = 2`,
		`select 'its comment intents', count(*)::text from delivery_intents r
		 where r.post_kind = 'comment' and r.post_id = any($1::uuid[]) and r.attempt = 2`,
		`select 'its comment receipts', count(*)::text from events
		 where type = 'comment.delivery' and payload ->> 'comment_id' = any($1::text[]) and payload ->> 'attempt' = '2'`,
	}
)

// laterPlan is the plan of ran, the read name, as the planner plans it over the rows the database
// holds: the caller brings comments, messages and events to a plan test's size first
// (laterPostsAtSize), since over a handful of rows a scan is the cheapest read of each, however the
// statement is written.
func laterPlan(t *testing.T, db *store.Store, name string, ran storetest.RecordedStatement) json.RawMessage {
	t.Helper()
	var raw []byte
	if err := db.Pool.QueryRow(context.Background(), "explain (format json) "+ran.SQL, ran.Args...).Scan(&raw); err != nil {
		t.Fatalf("explain %s: %v\n%s", name, err, ran.SQL)
	}
	return explaintest.OnePlan(t, raw)
}
