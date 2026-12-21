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

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	laterMoved   = "s-moved"
	laterEdited  = "s-edited"
	laterReplied = "s-replied"
	laterLate    = "s-late"
	laterFlaky   = "s-flaky"
	laterEarly   = "s-early"
	laterWindow  = "s-window"
	laterAdopted = "s-adopted"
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
//   - a carried direct message whose new attempt a Retry of this build in the same mode took over,
//     its message intent due on agent:s-retried beside the later release's comment intent of the
//     same attempt, with a direct message to s-retried behind it;
//   - a carried broadcast copy to s-cast in the same state, the Retry's intent a broadcast one, with
//     a direct message to s-cast behind it;
//   - a carried post whose own first attempt only the adoption's comment arm owes;
//   - the first carried post's edit adding a mention of s-edited, T-1's session, its event still
//     to be published;
//   - a reply in the carried thread (a message and a comment of one id, with its comment.created)
//     whose intent is relayed, and a Retry of this build of the reply as a message, whose message
//     attempt the later release mirrored to the comment side, both claims lapsed.
//
// Beside them go a carried message to s-moved whose pending attempt, its claim lapsed, no comment
// intent names, which this build adopts and sends; two direct messages of this build whose intents
// committed 30 hours ago and were never tried, one to s-late behind a direct message whose event is
// not published yet and one to s-flaky, whose listener is down until the test brings it up; a direct
// message to s-early committed 30 hours ago and first tried in its first minute; a direct message to
// s-window whose intent committed 73 hours ago and was never tried; and a message to s-adopted that
// an older build left pending 60 hours ago, whose listener answers maybe_stored.
//
// The outbox's first intent pass adopts the messages to s-moved and to s-adopted; sends each message
// of this build behind an intent of the later release, and the one to s-moved, each by its one relay
// in that pass; tries the messages to s-flaky and to s-adopted and backs them off, not failed; and
// fails the messages to s-early, past the day it was first tried in, and to s-window, past its
// window, with no send. After a pass the test woke, the message to s-late is not sent ahead of the
// one before it. Once the earlier event is published and s-flaky's listener is up, both messages to
// s-late are sent, in their lane's order, and the one to s-flaky is sent. Once the adopted message's
// attempt is past its 72 hours, its intent is failed by a relay that read it past its bound and sent
// nothing. With the holder at rest the edit's event is published, to T-1's topic and to s-edited's,
// with no relay destination for its intent. Then, after three more passes, each with a claim
// renewal, and a read of when the intent pass is next due, every one of the later release's rows
// reads as it did, the stand-in listener took one send of each intent of this build and of the
// reply's and nothing else but the failed tries of the messages to s-flaky and to s-adopted, this
// build's Retries of the carried direct message and broadcast copy were neither tried nor sent, the
// pass names no wake for the back-offs of the later release's intents, the abandoned attempt is not
// settled, and, with comments, messages and events at the row counts of the package's plan test,
// none of the outbox's reads scans them whole or reads them by no index condition.
func TestTheOutboxLeavesARelease1PostAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	answers := map[string]string{laterFlaky: answersOutage, laterAdopted: answersMaybeStored}
	for _, session := range []string{
		laterDirect, laterPast, laterCarried, laterRetried, laterCast, laterMoved, laterEdited, laterReplied, laterLate,
		laterEarly, laterWindow,
	} {
		answers[session] = answersStored
	}
	listener := newStandInListener(t, answers, nil)
	rig := newRelayRig(t, listener)
	db := rig.database
	laterExec(t, db, "the drop of comments_one_owner", `alter table comments drop constraint comments_one_owner`)
	laterExec(t, db, "T-1's route to the session the edit mentions",
		`update issues set route = $2 where key = $1`, relayIssue, "session:"+laterEdited)

	direct := seedLaterDirectPost(t, db)
	message := rig.directMessage(t, laterDirect, "s-direct, a message of this build behind the direct post.")
	past := seedLaterDirectPostPastItsDay(t, db)
	pastMessage := rig.directMessage(t, laterPast, "s-past, a message of this build behind the direct post.")
	carried := seedLaterCarriedPost(t, db)
	claimFree := seedLaterCarriedPostClaimFree(t, db)
	comment := rig.mention(t, "s-carried, a comment of this build behind the carried posts.", nil, "session:"+laterCarried)
	retried := seedLaterMovedRetry(t, db, laterRetried, model.IntentPostMessage)
	retriedMessage := rig.directMessage(t, laterRetried, "s-retried, a message of this build behind the Retry.")
	cast := seedLaterMovedRetry(t, db, laterCast, model.IntentPostBroadcast)
	castMessage := rig.directMessage(t, laterCast, "s-cast, a message of this build behind the Retry of the copy.")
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

	behind := map[string]model.DeliveryIntent{
		"the direct message behind the direct post in back-off":             requireCommittedIntents(t, db, message, 1)[0],
		"the direct message behind the direct post past its day":            requireCommittedIntents(t, db, pastMessage, 1)[0],
		"the issue comment behind the carried posts":                        requireCommittedIntents(t, db, comment, 1)[0],
		"the direct message behind the Retry of the carried direct message": requireCommittedIntents(t, db, retriedMessage, 1)[0],
		"the direct message behind the Retry of the carried broadcast copy": requireCommittedIntents(t, db, castMessage, 1)[0],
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
		eventOfPost(t, db, "message.created", castMessage), eventOfPost(t, db, "message.created", early),
		eventOfPost(t, db, "message.created", old), eventOfPost(t, db, "message.created", flaky),
		eventOfPost(t, db, "message.created", window),
	})
	earlierEvent := eventOfPost(t, db, "message.created", earlier)
	laterExec(t, db, "the earlier message's event, held unpublished",
		`update events set next_attempt_at = now() + interval '1 hour' where id = $1`, earlierEvent)

	laterPosts := []string{direct.post, direct.abandonedPost, past, carried, claimFree, retried, cast, owedCopy}
	before := laterRows(t, db, laterPosts, laterRowReads...)
	mirroredBefore := laterRows(t, db, []string{reply}, laterMirroredReads...)

	statements := &statementTracer{}
	deps := rig.deps(t)
	traced := tracedStore(t, db, statements)
	deps.Store, deps.IntentStore = traced, traced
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
	t.Cleanup(runOn(t, outbox))

	waitFor(t, "the outbox's first intent pass to end", func() bool {
		return len(statements.matching(laterPassRead...)) > 1 || arms.Load() > 0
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
		t.Fatalf("the older build's attempt has the intents %+v after the first pass, want one, adopted by it", adoptedIntents)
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
		ran := len(statements.matching(laterPassRead...))
		outbox.signalIntents()
		outbox.signal()
		waitFor(t, fmt.Sprintf("intent pass %d after the rest", pass+1), func() bool {
			return len(statements.matching(laterPassRead...)) > ran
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

	if due := outbox.nextIntentPass(ctx, false, time.Time{}); due.relaying {
		t.Errorf("the intent pass names a wake in %s with only the later release's intents waiting out a back-off, want none", due.relay)
	}
	abandoned := mentionComment{ctx: ctx, deps: deps, id: carried, event: model.Event{
		IssueKey: new(relayIssue), Type: "comment.created", Actor: laterAuthor,
		Payload: map[string]any{"id": carried},
	}}
	if _, err := abandoned.settleAbandoned(targetMentions, "session:"+laterCarried); err != nil {
		t.Fatalf("settle the carried post's abandoned attempt: %v", err)
	}

	if after := laterRows(t, db, laterPosts, laterRowReads...); !maps.Equal(after, before) {
		t.Errorf("the later release's rows changed:\n%s", laterRowsDiff(before, after))
	}
	if after := laterRows(t, db, []string{reply}, laterMirroredReads...); !maps.Equal(after, mirroredBefore) {
		t.Errorf("the comment attempt the later release mirrored of this build's Retry changed:\n%s",
			laterRowsDiff(mirroredBefore, after))
	}

	reads := []struct{ name, fragment string }{
		{"the intent pass's read of the due intents", "from delivery_intents newer"},
		{"the adoption's read of the attempts an older build left", "order by 11"},
		{"the batch's read of its events' intents", "waiting_on_newer"},
		{"the read of when the intent pass is next due", "min(d.next_attempt_at)"},
	}
	ran := map[string]tracedStatement{}
	for _, read := range reads {
		matched := statements.matching(read.fragment)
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
				requireNoScanOfPosts(t, db, fmt.Sprintf("%s, at %d rows of each", read.name, size), statement)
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
	statements *statementTracer
	database   *store.Store
	parked     string

	mu   sync.Mutex
	made map[string][]laterRelay
}

// wrap is relay, each of its calls recorded.
func (r *laterRelays) wrap(relay model.RelayFunc) model.RelayFunc {
	return func(ctx context.Context, intent model.DeliveryIntent, turn *model.SendTurn, fence model.Fence) (model.IntentOutcome, error) {
		made := laterRelay{pass: len(r.statements.matching(laterPassRead...)), pastBound: intent.GivesUp()}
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

// laterDirectPost is the later release's direct post on agent:s-direct and the direct post whose
// first attempt a second one overtook.
type laterDirectPost struct {
	post, abandonedPost string
}

// seedLaterDirectPost writes a direct post to s-direct as the later release writes one: the
// comment with no issue and no document, its mention, its pending attempt, opened ten minutes ago
// with no claim, its comment.created published, and its intent on agent:s-direct, first tried a
// minute after the attempt opened and backed off an hour. Beside it goes a second direct post whose
// first attempt, with no claim, a second one overtook, with that second attempt's intent due.
func seedLaterDirectPost(t *testing.T, db *store.Store) laterDirectPost {
	t.Helper()
	author := laterJSON(t, laterAuthor)
	target := "session:" + laterDirect
	post := laterString(t, db, "the direct post", `
		insert into comments (issue_key, artifact_id, author, body) values (null, null, $1, 'A direct post to s-direct.')
		returning id::text
	`, author)
	laterExec(t, db, "the direct post's mention", `
		insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')
	`, post, target)
	laterExec(t, db, "the direct post's attempt", `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at)
		values ($1, $2, 1, 'steer', $3, 'pending', null, now() - interval '10 minutes')
	`, post, target, laterDirect)
	var event int64
	if err := db.Pool.QueryRow(context.Background(), `
		insert into events (seq, type, actor, payload, notify, published_at)
		values (0, 'comment.created', $1, jsonb_build_object('id', $2::text, 'mentions', jsonb_build_array(
			jsonb_build_object('target', $3::text, 'delivery', 'steer'))), true, now())
		returning id
	`, author, post, target).Scan(&event); err != nil {
		t.Fatalf("seed the direct post's event: %v", err)
	}
	laterExec(t, db, "the direct post's intent, backed off", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, addressee, reason,
		                              delivery, dedupe_id, claimed_at, attempt_count, next_attempt_at, first_tried_at,
		                              last_error, created_at)
		select 'comment', $1, $2, 1, $3, 'agent:' || $4, $4, 'mention', 'steer', $5, d.claimed_at, 1,
		       now() + interval '1 hour', d.created_at + interval '1 minute', 'the listener was not up', d.created_at
		from comment_deliveries d where d.comment_id = $1 and d.target = $2 and d.attempt = 1
	`, post, target, event, laterDirect, model.CommentMentionIdempotencyKey(post, target, "steer"))

	abandoned := laterString(t, db, "the direct post with an overtaken attempt", `
		insert into comments (issue_key, artifact_id, author, body) values (null, null, $1, 'A direct post retried.')
		returning id::text
	`, author)
	laterExec(t, db, "the retried direct post's mention and attempts", `
		with mentioned as (insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer'))
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at)
		values ($1, $2, 1, 'steer', $3, 'pending', null, now() - interval '20 minutes'),
		       ($1, $2, 2, 'steer', $3, 'pending', now(), now() - interval '5 minutes')
	`, abandoned, target, laterDirect)
	laterExec(t, db, "the retried direct post's intent, due", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at, created_at)
		select 'comment', $1, $2, 2, 'agent:' || $3, $3, 'mention', 'steer', $4, d.claimed_at, d.created_at
		from comment_deliveries d where d.comment_id = $1 and d.target = $2 and d.attempt = 2
	`, abandoned, target, laterDirect, model.CommentMentionIdempotencyKey(abandoned, target, "steer"))
	return laterDirectPost{post: post, abandonedPost: abandoned}
}

// seedLaterDirectPostPastItsDay writes a direct post to s-past whose intent on agent:s-past, first
// tried a minute after its commit 30 hours ago, is past the day of an intent tried inside it and
// waits out a back-off, its attempt under the later release's claim, written now. It answers the
// post.
func seedLaterDirectPostPastItsDay(t *testing.T, db *store.Store) string {
	t.Helper()
	target := "session:" + laterPast
	post := laterString(t, db, "the direct post past its day", `
		insert into comments (issue_key, artifact_id, author, body) values (null, null, $1, 'A direct post to s-past.')
		returning id::text
	`, laterJSON(t, laterAuthor))
	laterExec(t, db, "the direct post's mention and its attempt", `
		with mentioned as (insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer'))
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at)
		values ($1, $2, 1, 'steer', $3, 'pending', now(), now() - interval '30 hours')
	`, post, target, laterPast)
	laterExec(t, db, "the direct post's intent, past its day", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at, attempt_count, next_attempt_at, first_tried_at, last_error,
		                              created_at)
		select 'comment', $1, $2, 1, 'agent:' || $3, $3, 'mention', 'steer', $4, d.claimed_at, 1,
		       now() + interval '1 hour', d.created_at + interval '1 minute', 'the listener was not up', d.created_at
		from comment_deliveries d where d.comment_id = $1 and d.target = $2 and d.attempt = 1
	`, post, target, laterPast, model.CommentMentionIdempotencyKey(post, target, "steer"))
	return post
}

// seedLaterCarriedPost writes a post the later release carried from messages into comments on
// T-1, to s-carried: the comment and the message of one id, with no comment.created, its mention,
// the message's two attempts and their copies on the comment side - the first pending under a
// claim that lapsed, the second the later release's new attempt, pending under a claim that
// lapsed later - and the new attempt's comment intent, due, on T-1's lane to s-carried.
func seedLaterCarriedPost(t *testing.T, db *store.Store) string {
	t.Helper()
	target := "session:" + laterCarried
	post := seedLaterCarriedRows(t, db, "s-carried, a message the later release carried into comments.", laterCarried)
	laterExec(t, db, "the carried post's attempts", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		values ($1, 1, 'steer', $2, 'pending', now() - interval '20 minutes', now() - interval '20 minutes', $3),
		       ($1, 2, 'steer', $2, 'pending', now() - interval '10 minutes', now() - interval '10 minutes', $3)
	`, post, laterCarried, laterJSON(t, laterAuthor))
	laterCopyAttempts(t, db, post, target)
	laterExec(t, db, "the carried post's new attempt's intent", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at)
		select 'comment', $1, $2, 2, 'issue:' || $3, $4, 'mention', 'steer', $5, d.claimed_at
		from comment_deliveries d where d.comment_id = $1 and d.target = $2 and d.attempt = 2
	`, post, target, relayIssue, laterCarried, model.CommentMentionIdempotencyKey(post, target, "steer"))
	return post
}

// seedLaterCarriedPostClaimFree writes another post the later release carried into comments on
// T-1, to s-carried, whose message attempt 1, pending with no claim and opened ten minutes ago, is
// copied to the comment side and named by its comment intent, due with no claim, on T-1's lane to
// s-carried: but for that intent the adoption's message arm would owe the attempt. It answers the
// post.
func seedLaterCarriedPostClaimFree(t *testing.T, db *store.Store) string {
	t.Helper()
	target := "session:" + laterCarried
	post := seedLaterCarriedRows(t, db, "s-carried, a message the later release carried, its attempt claim-free.", laterCarried)
	laterExec(t, db, "the claim-free carried post's attempt", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		values ($1, 1, 'steer', $2, 'pending', null, now() - interval '10 minutes', $3)
	`, post, laterCarried, laterJSON(t, laterAuthor))
	laterCopyAttempts(t, db, post, target)
	laterExec(t, db, "the claim-free carried post's comment intent", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at, created_at)
		select 'comment', $1, $2, 1, 'issue:' || $3, $4, 'mention', 'steer', $5, d.claimed_at, d.created_at
		from comment_deliveries d where d.comment_id = $1 and d.target = $2 and d.attempt = 1
	`, post, target, relayIssue, laterCarried, model.CommentMentionIdempotencyKey(post, target, "steer"))
	return post
}

// seedLaterMovedRetry writes a direct message to session that the later release carried into
// comments - the comment with no issue and no document and the message of one id, with no
// comment.created, and a broadcast's copy where kind is broadcast - whose attempt 1 failed and
// whose new attempt 2 the later release opened with its comment intent and mirrored on the message
// side, and the Retry of this build in the same mode that took that pending attempt over on the
// message side: its claim, written now, and its intent of kind, due, on agent:<session>. It
// answers the post.
func seedLaterMovedRetry(t *testing.T, db *store.Store, session, kind string) string {
	t.Helper()
	target := "session:" + session
	author := laterJSON(t, laterAuthor)
	body := session + ", a direct message the later release carried and retried."
	post := laterString(t, db, "the carried direct message", `
		insert into comments (issue_key, artifact_id, author, body) values (null, null, $1, $2) returning id::text
	`, author, body)
	var broadcast *string
	reason := "direct"
	if kind == model.IntentPostBroadcast {
		broadcast = new(laterString(t, db, "the broadcast", `
			insert into broadcasts (author, body, delivery) values ($1, $2, 'steer') returning id::text
		`, author, body))
		reason = model.IntentReasonBroadcast
	}
	laterExec(t, db, "the carried direct message's message and mention", `
		with mentioned as (insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer'))
		insert into messages (id, author, body, target, broadcast_id) select id, author, body, $2, $3 from comments where id = $1
	`, post, target, broadcast)
	laterExec(t, db, "the carried direct message's attempts", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, error, claimed_at, created_at, requested_by)
		values ($1, 1, 'steer', $2, 'failed', 'not sent: the listener refused it', now() - interval '30 minutes',
		        now() - interval '30 minutes', $3),
		       ($1, 2, 'steer', $2, 'pending', null, now() - interval '10 minutes', now() - interval '10 minutes', $3)
	`, post, session, author)
	laterCopyAttempts(t, db, post, target)
	laterExec(t, db, "the carried direct message's new attempt's comment intent", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at)
		select 'comment', $1, $2, 2, 'agent:' || $3, $3, 'mention', 'steer', $4, d.claimed_at
		from comment_deliveries d where d.comment_id = $1 and d.target = $2 and d.attempt = 2
	`, post, target, session, model.CommentMentionIdempotencyKey(post, target, "steer"))
	laterExec(t, db, "the Retry's claim of the message attempt and its intent", `
		with claimed as (
			update message_deliveries set claimed_at = now() where message_id = $1 and attempt = 2
			returning message_id, attempt, delivery, claimed_at
		)
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at)
		select $4, message_id, $2, attempt, 'agent:' || $3, $3, $5, delivery, $6, claimed_at from claimed
	`, post, target, session, kind, reason, model.MessageIdempotencyKey(post, "steer"))
	return post
}

// seedLaterCarriedMessageOwed writes a post the later release carried into comments on T-1, to
// s-moved, whose message attempt 1 is pending under a claim that lapsed, with no intent and no copy
// on the comment side: no comment intent names it, so the adoption's message arm owes it.
func seedLaterCarriedMessageOwed(t *testing.T, db *store.Store) string {
	t.Helper()
	post := seedLaterCarriedRows(t, db, "s-moved, a message the later release carried, its attempt owed.", laterMoved)
	laterExec(t, db, "the carried message's owed attempt", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		values ($1, 1, 'steer', $2, 'pending', now() - interval '10 minutes', now() - interval '10 minutes', $3)
	`, post, laterMoved, laterJSON(t, laterAuthor))
	return post
}

// seedLaterCopyTheCommentArmOwes writes another carried post to s-carried whose first attempt is
// pending under a lapsed claim and whose second failed, on both sides: the comment side's first
// attempt stands and is owed, with no intent of its own, while the message side's is not its
// message's latest.
func seedLaterCopyTheCommentArmOwes(t *testing.T, db *store.Store) string {
	t.Helper()
	post := seedLaterCarriedRows(t, db, "s-carried, a second message the later release carried.", laterCarried)
	laterExec(t, db, "the second carried post's attempts", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, error, claimed_at, created_at, requested_by)
		values ($1, 1, 'steer', $2, 'pending', null, now() - interval '10 minutes', now() - interval '10 minutes', $3),
		       ($1, 2, 'steer', $2, 'failed', 'not sent: the listener refused it', now() - interval '9 minutes',
		        now() - interval '9 minutes', $3)
	`, post, laterCarried, laterJSON(t, laterAuthor))
	laterCopyAttempts(t, db, post, "session:"+laterCarried)
	return post
}

// seedLaterCarriedRows writes the comment on T-1 and the message of the same id, targeted at
// session, with the comment's mention of session, and answers their id.
func seedLaterCarriedRows(t *testing.T, db *store.Store, body, session string) string {
	t.Helper()
	post := seedComment(t, db, relayIssue, laterAuthor, body, nil)
	laterExec(t, db, "the carried post's message", `
		insert into messages (id, issue_key, author, body, target) select id, issue_key, author, body, $2 from comments where id = $1
	`, post, "session:"+session)
	laterExec(t, db, "the carried post's mention", `
		insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')
	`, post, "session:"+session)
	return post
}

// laterCopyAttempts copies every attempt of message post to the comment side under target, every
// column as the message side holds it.
func laterCopyAttempts(t *testing.T, db *store.Store, post, target string) {
	t.Helper()
	laterExec(t, db, "the comment side's copies of the message's attempts", `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error, envelope_id,
		                                claimed_at, created_at, requested_by)
		select message_id, $2, attempt, delivery, session_id, state, error, envelope_id, claimed_at, created_at, requested_by
		from message_deliveries where message_id = $1
	`, post, target)
}

// seedLaterEdit writes the later release's edit of the carried post adding a mention of s-edited:
// the mention, its pending attempt, the comment.edited on T-1, still to be published, and the
// attempt's intent naming that event. It answers the event.
func seedLaterEdit(t *testing.T, db *store.Store, rig *relayRig, post string) int64 {
	t.Helper()
	target := "session:" + laterEdited
	laterExec(t, db, "the edit's mention and its attempt", `
		with mentioned as (insert into comment_mentions (comment_id, target, delivery, added_at) values ($1, $2, 'steer', now()))
		insert into comment_deliveries (comment_id, target, attempt, delivery, state, claimed_at)
		values ($1, $2, 1, 'steer', 'pending', now())
	`, post, target)
	edit := appendEvent(t, db, rig.broker, model.Event{
		IssueKey: new(relayIssue), Type: "comment.edited", Actor: laterAuthor,
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: post, IssueKey: new(relayIssue), Author: laterAuthor, Body: "s-carried and s-edited, a carried message edited.",
			Mentions: []model.Mention{
				{Target: "session:" + laterCarried, Delivery: "steer", SessionID: new(laterCarried)},
				{Target: target, Delivery: "steer", SessionID: new(laterEdited)},
			},
		}},
	})
	laterExec(t, db, "the edit's intent", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq, addressee,
		                              reason, delivery, dedupe_id, claimed_at)
		select 'comment', $1, $2, 1, $3, 'issue:' || $4, $5, $6, 'mention', 'steer', $7, d.claimed_at
		from comment_deliveries d where d.comment_id = $1 and d.target = $2 and d.attempt = 1
	`, post, target, edit.ID, relayIssue, edit.Seq, laterEdited, model.CommentMentionIdempotencyKey(post, target, "steer"))
	return edit.ID
}

// seedLaterReply writes the later release's reply in the carried thread, to s-replied: the
// comment on T-1 and the message of one id, its mention, its pending attempt, its comment.created,
// published, and its intent, due. It answers the reply and the key its intent sends under.
func seedLaterReply(t *testing.T, db *store.Store, rig *relayRig, thread string) (string, string) {
	t.Helper()
	target := "session:" + laterReplied
	body := "s-replied, a reply in the carried thread."
	reply := seedComment(t, db, relayIssue, laterAuthor, body, &thread)
	laterExec(t, db, "the reply's message", `
		insert into messages (id, issue_key, author, body, target, in_reply_to)
		select id, issue_key, author, body, $2, $3 from comments where id = $1
	`, reply, target, thread)
	laterExec(t, db, "the reply's mention and its attempt", `
		with mentioned as (insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer'))
		insert into comment_deliveries (comment_id, target, attempt, delivery, state, claimed_at)
		values ($1, $2, 1, 'steer', 'pending', now())
	`, reply, target)
	event := appendEvent(t, db, rig.broker, model.Event{
		IssueKey: new(relayIssue), Type: "comment.created", Actor: laterAuthor,
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: reply, IssueKey: new(relayIssue), Author: laterAuthor, Body: body, ReplyTo: &thread,
			Mentions: []model.Mention{{Target: target, Delivery: "steer", SessionID: new(laterReplied)}},
		}},
	})
	laterExec(t, db, "the reply's event, published", `update events set published_at = now() where id = $1`, event.ID)
	key := model.CommentMentionIdempotencyKey(reply, target, "steer")
	laterExec(t, db, "the reply's intent", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq, addressee,
		                              reason, delivery, dedupe_id, claimed_at)
		select 'comment', $1, $2, 1, $3, 'issue:' || $4, $5, $6, 'mention', 'steer', $7, d.claimed_at
		from comment_deliveries d where d.comment_id = $1 and d.target = $2 and d.attempt = 1
	`, reply, target, event.ID, relayIssue, event.Seq, laterReplied, key)
	return reply, key
}

// seedLaterReplyRetry writes a Retry of this build of the reply as a message to s-replied, and the
// later release's mirror of its attempt: the message's attempt 2, pending, its message intent,
// due, and the comment side's copy of that attempt, every column as the message side holds it,
// both claims lapsed. It answers the intent.
func seedLaterReplyRetry(t *testing.T, db *store.Store, reply string) string {
	t.Helper()
	target := "session:" + laterReplied
	laterExec(t, db, "the Retry's message attempt", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		values ($1, 2, 'steer', $2, 'pending', now() - interval '10 minutes', now() - interval '10 minutes', $3)
	`, reply, laterReplied, laterJSON(t, laterAuthor))
	intent := laterString(t, db, "the Retry's message intent", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at, created_at)
		select 'message', d.message_id, $2, d.attempt, 'issue:' || $3, $4, 'direct', d.delivery, $5, d.claimed_at, d.created_at
		from message_deliveries d where d.message_id = $1 and d.attempt = 2
		returning id::text
	`, reply, target, relayIssue, laterReplied, model.MessageIdempotencyKey(reply, "steer"))
	laterExec(t, db, "the later release's mirror of the Retry's attempt", `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at,
		                                requested_by)
		select message_id, $2, attempt, delivery, session_id, state, claimed_at, created_at, requested_by
		from message_deliveries where message_id = $1 and attempt = 2
	`, reply, target)
	return intent
}

// seedOldBuildMessage writes a message to s-adopted on T-1 as a build before the delivery intents
// left it: the message, its event, published, and attempt 1, pending, opened 60 hours ago under a
// claim that lapsed then, with no intent, which the outbox's first pass adopts. It answers the
// message.
func seedOldBuildMessage(t *testing.T, db *store.Store, rig *relayRig) string {
	t.Helper()
	target := "session:" + laterAdopted
	body := "s-adopted, a message an older build left pending."
	message := laterString(t, db, "the older build's message", `
		insert into messages (issue_key, author, body, target) values ($1, $2, $3, $4) returning id::text
	`, relayIssue, laterJSON(t, laterAuthor), body, target)
	laterExec(t, db, "the older build's attempt", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, created_at, requested_by)
		values ($1, 1, 'steer', $2, 'pending', now() - interval '60 hours', now() - interval '60 hours', $3)
	`, message, laterAdopted, laterJSON(t, laterAuthor))
	event := appendEvent(t, db, rig.broker, model.Event{
		IssueKey: new(relayIssue), Type: "message.created", Actor: laterAuthor,
		Payload: model.MessageEventPayload{Message: model.Message{
			ID: message, IssueKey: new(relayIssue), Author: laterAuthor, Body: body, Target: &target,
		}},
	})
	laterExec(t, db, "the older build's event, published", `update events set published_at = now() where id = $1`, event.ID)
	return message
}

// laterRowReads are the reads of every row of a post the later release wrote, by table, and
// laterMirroredReads those of the comment attempt 2 it mirrored of the reply's Retry. Each answers
// its rows as JSON in a fixed order, or a count, with $1 the posts' ids.
var (
	laterRowReads = []string{
		`select 'comments', coalesce(string_agg(to_jsonb(r)::text, E'\n' order by r.id), '') from comments r
		 where r.id = any($1::uuid[])`,
		`select 'comment_mentions', coalesce(string_agg(to_jsonb(r)::text, E'\n' order by r.comment_id, r.target), '')
		 from comment_mentions r where r.comment_id = any($1::uuid[])`,
		`select 'comment_deliveries', coalesce(string_agg(to_jsonb(r)::text, E'\n' order by r.comment_id, r.target, r.attempt), '')
		 from comment_deliveries r where r.comment_id = any($1::uuid[])`,
		`select 'comment receipts', count(*)::text from events
		 where type = 'comment.delivery' and payload ->> 'comment_id' = any($1::text[])`,
		`select 'fallback copies', count(*)::text from comment_fallback_copies where comment_id = any($1::uuid[])`,
		`select 'messages', coalesce(string_agg(to_jsonb(r)::text, E'\n' order by r.id), '') from messages r
		 where r.id = any($1::uuid[])`,
		`select 'message_deliveries', coalesce(string_agg(to_jsonb(r)::text, E'\n' order by r.message_id, r.attempt), '')
		 from message_deliveries r where r.message_id = any($1::uuid[])`,
		`select 'delivery_intents', coalesce(string_agg(to_jsonb(r)::text, E'\n' order by r.post_kind, r.post_id, r.target, r.attempt), '')
		 from delivery_intents r where r.post_id = any($1::uuid[])`,
		`select 'message receipts', count(*)::text from events
		 where type = 'message.delivery' and payload ->> 'message_id' = any($1::text[])`,
	}
	laterMirroredReads = []string{
		`select 'mirrored comment attempt', coalesce(string_agg(to_jsonb(r)::text, E'\n' order by r.comment_id), '')
		 from comment_deliveries r where r.comment_id = any($1::uuid[]) and r.attempt = 2`,
		`select 'its comment intents', count(*)::text from delivery_intents r
		 where r.post_kind = 'comment' and r.post_id = any($1::uuid[]) and r.attempt = 2`,
		`select 'its comment receipts', count(*)::text from events
		 where type = 'comment.delivery' and payload ->> 'comment_id' = any($1::text[]) and payload ->> 'attempt' = '2'`,
	}
)

// laterRows is what each of reads answers of posts, by the name it answers first.
func laterRows(t *testing.T, db *store.Store, posts []string, reads ...string) map[string]string {
	t.Helper()
	rows := map[string]string{}
	for _, read := range reads {
		var name, held string
		if err := db.Pool.QueryRow(context.Background(), read, posts).Scan(&name, &held); err != nil {
			t.Fatalf("read the later release's rows: %v\n%s", err, read)
		}
		rows[name] = held
	}
	return rows
}

// laterRowsDiff names each table whose rows differ between before and after, with both readings.
func laterRowsDiff(before, after map[string]string) string {
	var diff []string
	for _, name := range slices.Sorted(maps.Keys(before)) {
		if before[name] != after[name] {
			diff = append(diff, fmt.Sprintf("%s before:\n%s\n%s after:\n%s", name, before[name], name, after[name]))
		}
	}
	return strings.Join(diff, "\n")
}

// requireNoScanOfPosts fails t where the plan of what ran reads comments, messages or events whole,
// or by no index condition, as the planner plans it over the rows the database holds: the caller
// brings those tables to a plan test's size first (laterPostsAtSize), since over a handful of rows
// a scan is the cheapest read of each, however the statement is written.
func requireNoScanOfPosts(t *testing.T, db *store.Store, name string, ran tracedStatement) {
	t.Helper()
	var raw []byte
	if err := db.Pool.QueryRow(context.Background(), "explain (format json) "+ran.sql, ran.args...).Scan(&raw); err != nil {
		t.Fatalf("explain %s: %v\n%s", name, err, ran.sql)
	}
	plan := explaintest.OnePlan(t, raw)
	for _, relation := range []string{"comments", "messages", "events"} {
		if explaintest.SeqScansRelation(t, plan, relation) {
			t.Errorf("%s scans %s whole:\n%s", name, relation, explaintest.Outline(t, plan))
		}
		if unkeyed := explaintest.ScansWithoutIndexCondOf(t, plan, relation); len(unkeyed) > 0 {
			t.Errorf("%s reads %s by no index condition (%v):\n%s", name, relation, unkeyed, explaintest.Outline(t, plan))
		}
	}
}

// laterPostsAtSize brings comments, messages and events up to size rows each with posts on T-1
// that nothing delivers - comments and messages with no mention, no target and no attempt, and the
// comments' comment.created events, published - and analyzes the three tables, so a plan read next
// is the one the planner makes at that size.
func laterPostsAtSize(t *testing.T, db *store.Store, size int) {
	t.Helper()
	author := laterJSON(t, laterAuthor)
	laterExec(t, db, fmt.Sprintf("comments up to %d rows", size), `
		insert into comments (issue_key, author, body)
		select $1, $2, 'A comment the plan is read beside, ' || n
		from generate_series(1, $3::int - (select count(*) from comments)::int) n
	`, relayIssue, author, size)
	laterExec(t, db, fmt.Sprintf("messages up to %d rows", size), `
		insert into messages (issue_key, author, body)
		select $1, $2, 'A message the plan is read beside, ' || n
		from generate_series(1, $3::int - (select count(*) from messages)::int) n
	`, relayIssue, author, size)
	laterExec(t, db, fmt.Sprintf("events up to %d rows", size), `
		insert into events (issue_key, seq, type, actor, payload, notify, published_at)
		select $1, 1000000 + (select count(*) from events) + row_number() over (order by c.id), 'comment.created', $2,
		       jsonb_build_object('id', c.id::text), false, now()
		from comments c
		where c.body like 'A comment the plan is read beside, %'
		  and not exists (select 1 from events e where e.type = 'comment.created' and e.payload ->> 'id' = c.id::text)
		limit greatest($3::int - (select count(*) from events)::int, 0)
	`, relayIssue, author, size)
	laterExec(t, db, "the statistics of comments, messages and events", `analyze comments, messages, events`)
}

// laterExec runs one statement of the test's seed.
func laterExec(t *testing.T, db *store.Store, what, statement string, args ...any) {
	t.Helper()
	if _, err := db.Pool.Exec(context.Background(), statement, args...); err != nil {
		t.Fatalf("seed %s: %v", what, err)
	}
}

// laterString runs one statement of the test's seed and answers the one text it returns.
func laterString(t *testing.T, db *store.Store, what, statement string, args ...any) string {
	t.Helper()
	var value string
	if err := db.Pool.QueryRow(context.Background(), statement, args...).Scan(&value); err != nil {
		t.Fatalf("seed %s: %v", what, err)
	}
	return value
}

// laterJSON is value as the JSON a jsonb column takes.
func laterJSON(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %v: %v", value, err)
	}
	return encoded
}
