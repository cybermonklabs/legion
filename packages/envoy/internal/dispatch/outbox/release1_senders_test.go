package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	laterDirect  = "s-direct"
	laterCarried = "s-carried"
	laterRetried = "s-retried"
	laterCast    = "s-cast"
	laterTaken   = "s-taken"
	laterRolled  = "s-rolled"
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
	laterRaced   = "s-raced"
)

const (
	laterRounds          = 5
	laterPassChain       = 20
	laterNextPassRead    = "min(d.next_attempt_at)"
	laterDueReadMark     = "false as past_bound"
	laterRenewalMark     = "upd_intents as ("
	laterRelayLockedRead = "%d.requested_by, d.claimed_at + %"
	laterAgedClaim       = 3 * intentClaimRenewEvery
	laterEveryPost       = ""
	laterMessageSideOnly = ""
)

var laterAuthor = model.Actor{Kind: "user", ID: "alice"}

var laterPassRead = []string{"from delivery_intents newer", "union all"}

var laterPlanSizes = []int{1000, 16000}

// TestTheOutboxLeavesARelease1PostAlone: while this build serves one database beside a later
// release that keeps direct messages as comments, the outbox leaves every row only that release
// writes or relays as it found it - no send, no settle, no claim, no renewal of a claim, no
// adoption - and none of them holds back a row of this build behind it on its lane.
//
// The later release's rows are written by SQL, comments_one_owner dropped in the test's own
// database and T-1 routed to s-edited, each with an intent of this build behind it on its lane
// where it has an intent:
//   - a direct post (a comment with no issue and no document) to s-direct whose two attempts have no
//     claim, the first opened 30 hours ago and the second, a Retry's, 10 minutes ago, each with
//     its intent on agent:s-direct: the first's committed 30 hours ago and first tried in its
//     first minute, past the day of an intent tried inside it, the second's waiting out a back-off
//     (one intent to an attempt, as delivery_intents_attempt allows), with two direct messages to
//     s-direct behind them;
//   - two carried posts (a comment and a message of one id, with no comment.created) whose
//     attempts are mirrored on the message side and named there by their comment intents, due on
//     T-1's lane to s-carried - the first's new attempt under a lapsed claim, its first attempt
//     abandoned behind it, the second's attempt with no claim - with an issue comment to s-carried
//     behind them;
//   - a carried direct message whose new attempt a Retry of this build in the same mode took over
//     through the route, its claim aged past the claims' renewal on both sides, its message intent
//     due on agent:s-retried beside the later release's comment intent of the same attempt, with a
//     direct message to s-retried behind it;
//   - a carried broadcast copy to s-cast in the same state, the Retry's intent a broadcast one, with
//     a direct message to s-cast behind it;
//   - the comment-side pair a rollback can leave, on a reply of its own on T-1 to s-taken in the
//     carried thread, with its comment.created and its messages row: attempt 2, a Retry of this
//     build as a message whose message intent is due under the claim it took, and its copy on the
//     comment side that release's comment Retry took over with its claim, aged past the claims'
//     renewal, on both sides and its comment intent, also due, with an issue comment to s-taken
//     behind them;
//   - the shape a rollback leaves, on a reply of its own on T-1 to s-rolled in the carried thread:
//     attempt 2, named by a Retry of this build in its mode whose message intent is due under the
//     claim it took, and by that release's comment intent over its mirror, which took the attempt
//     with a claim of its own, aged past the claims' renewal, on both sides and waits out a
//     back-off, with an issue comment to s-rolled behind them;
//   - a carried post whose own first attempt only the adoption's comment arm owes;
//   - the first carried post's edit adding a mention of s-edited, T-1's session, its event still
//     to be published;
//   - a reply in the carried thread (a message and a comment of one id, with its comment.created,
//     still to be published), whose thread s-replied follows, whose comment intent the outbox
//     relays; then, with this build's relay of its message intents and its claims' renewal held,
//     the later release mirrors that attempt, sent, to the message side, a Retry of this build in
//     aside through the route opens message attempt 2 under a message intent, that release
//     mirrors attempt 2 to the comment side in step, both claims and the opening of attempt 2
//     lapse, an adoption pass takes nothing, and the hold ends;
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
// Beside them go a carried message to s-moved whose pending attempt, its claim lapsed and its
// comment side copied in step, no comment intent names, which this build adopts and sends, leaving
// the copy as it was; two direct messages of this build whose intents committed 30 hours ago and
// were never tried, one to s-late behind a direct message whose event is not published yet and one
// to s-flaky, whose listener is down until the test brings it up; one to s-early committed 30
// hours ago and first tried in its first minute; one to s-window committed 73 hours ago and never
// tried; and one to s-adopted that an older build left pending 60 hours ago, whose listener answers
// maybe_stored. The outbox reads the kept lanes and the expiry notices from the test's NATS server.
//
// The outbox's first intent pass adopts the messages to s-moved and to s-adopted, past the batches
// of later attempts older than them; sends each message of this build behind an intent of the later
// release, and the one to s-moved, each by its one relay in that pass; tries the messages to s-flaky
// and to s-adopted and backs them off, not failed; and fails the messages to s-early, past the day
// it was first tried in, and to s-window, past its window, with no send. While another transaction
// holds T-2's owner lock, the expiry pass reads past every notice of later-kept, queueing behind
// that lock at none, and records the end of each copy as its notice names it, which the later
// release reads to settle its own attempts, and settles the attempt of each post of this build
// behind the carried posts; once the ends are past their 73 hours, the prune deletes those of this
// build's posts and keeps the carried posts'. After a pass the test woke, the message to s-late is
// not sent ahead of the one before it. Once the earlier event is published and s-flaky's listener
// is up, both messages to s-late are sent, in their lane's order, and the one to s-flaky is sent.
// Once the adopted message's attempt is past its 72 hours, its intent is failed by a relay that
// read it past its bound and sent nothing. With the holder at rest the edit's event is published,
// to T-1's topic and to s-edited's, with no relay destination for its intent, and the reply's
// event is published with no copy to s-replied, which its mention reached. Each intent of this
// build and the reply's is settled. Then, after three more passes, each run to its end and
// followed by a claim renewal, and a read of when the intent pass is next due, every one of the
// later release's rows reads as it did - the comment side it mirrored of this build's Retries, the
// comment side of the carried message to s-moved, and the reply's comment, mention and message
// and the message side of its attempt 1 among them -, the stand-in listener took one send of each
// intent of this build, its Retry of the reply in aside among them, and of the reply's, and nothing
// else but the failed tries of the messages to s-flaky and to s-adopted, this build's Retries of
// the carried direct message and broadcast copy were neither tried nor sent and keep their aged
// claims, no send went under either key of the comment-side pair's attempt or of the rollback
// shape's, the pass names its next wake at the back-off of this build's Retries of the mirrored
// replies and none earlier for the back-offs of the later release's intents, the abandoned attempt
// is not settled, and, with comments, messages and events at the row counts of the package's plan
// test and every table they and their delivery rows are in analyzed, none of the outbox's reads
// scans them whole or reads them by no index condition.
// The adoption's read is planned with sequential scans discouraged: at 1,000 rows the planner may
// read messages whole as the inner side of its message arm's join, a choice of main's join that a
// fixture this small makes cheap, so its row shows that each of its reads of the posts tables has
// an index path.
//
// A comment intent of a mirrored attempt that a relay pass's due read hands on, before a Retry of
// this build in the same mode commits a message intent over that attempt, whose claim had lapsed -
// the Retry's claim mirrored to the comment side and lapsed on both sides and on the message
// intent, the comment intent's own claim older - is reached by the pass's relay and neither
// claimed nor sent, and the post's rows read as they did; so is one whose relay's locked read
// queues behind a transaction that takes the attempt with a new claim and commits such a message
// intent, its back-off, claim and tries left as they were; with no Retry it is sent once. With
// only the later release's intents waiting out a back-off, each one the pass may take, beside a
// pending message attempt that only a comment intent names, the intent pass names no time to wake
// and no adoption; once an intent of this build waits out one, it names that back-off. Each of the
// three renewals moves a claim of this build aged past the renewal threshold, beside the aged
// claims it leaves.
func TestTheOutboxLeavesARelease1PostAlone(t *testing.T) {
	t.Parallel()
	t.Run("a comment intent whose attempt a message intent comes to name after the due read is neither claimed nor sent", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name        string
			named, held bool
		}{
			{"a Retry of this build commits its message intent between the due read and the relay", true, false},
			{"the relay's locked read waits for a take that commits a message intent", false, true},
			{"no message intent names the attempt", false, false},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				laterRelayAcrossTheRetry(t, row.named, row.held)
			})
		}
	})
	t.Run("with only the later release's intents in back-off the intent pass names no time to wake", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		rig := newRelayRig(t, newStandInListener(t, map[string]string{laterDirect: answersStored}, nil))
		db := rig.database
		laterExec(t, db, "the drop of comments_one_owner", `alter table comments drop constraint comments_one_owner`)
		seedLaterDirectPost(t, db)
		thread := seedLaterCarriedRows(t, db, "s-carried, a message the later release carried, which the replies answer.", laterCarried)
		seedLaterRetriedByBoth(t, db, rig, thread, laterTaken, "s-taken, a reply in the moved thread that both builds retried.",
			model.IntentPostMessage)
		seedLaterRetriedByBoth(t, db, rig, thread, laterRolled,
			"s-rolled, a reply in the moved thread both builds retried before a rollback.", model.IntentPostComment)
		seedLaterNamedMessageAttempts(t, db, 1)
		var skipped, eligible, others, unnamed int
		if err := db.Pool.QueryRow(ctx, `
			select count(*) filter (where `+model.LaterReleaseIntentSQL("d")+`),
			       count(*) filter (where `+model.LaterReleaseIntentSQL("d")+` and `+intentPassEligibleSQL+`),
			       count(*) filter (where not `+model.LaterReleaseIntentSQL("d")+`),
			       (select count(*) from message_deliveries m
			        where m.state = 'pending' and m.claimed_at < now() - `+model.DeliveryClaimLapseInterval+`
			          and not exists (select 1 from delivery_intents i
			                          where i.post_kind in ('message', 'broadcast') and i.post_id = m.message_id
			                            and i.attempt = m.attempt))
			from delivery_intents d where d.state = 'pending' and d.next_attempt_at > now()
		`).Scan(&skipped, &eligible, &others, &unnamed); err != nil {
			t.Fatalf("read the pending intents waiting out a back-off: %v", err)
		}
		if skipped != 5 || eligible != skipped || others != 0 || unnamed != 1 {
			t.Fatalf("%d of the later release's intents wait out a back-off, %d of them ones the pass may take, beside %d "+
				"of this build's, and %d pending message attempts under a lapsed claim have no message intent, want the "+
				"direct post's two, the comment-side pair's message intent, the rollback shape's comment intent and the "+
				"comment intent of the message attempt that no message intent names, each one the pass may take, none "+
				"of this build's, and that one message attempt", skipped, eligible, others, unnamed)
		}
		outbox := New(rig.deps(t))
		if due := outbox.nextIntentPass(ctx, false, time.Time{}); due.relaying || due.adopting {
			t.Errorf("with only the later release's intents waiting out a back-off the intent pass names a wake in %s "+
				"(relaying %t) and an adoption in %s (adopting %t), want neither", due.relay, due.relaying, due.adopt, due.adopting)
		}
		message := rig.directMessage(t, laterDirect, "s-direct, a message of this build that waits out a back-off.")
		intent := requireCommittedIntents(t, db, message, 1)[0]
		laterExec(t, db, "the message's event, published, and its intent, backed off two hours", `
			with published as (update events set published_at = now() where id = $2)
			update delivery_intents
			set attempt_count = 1, next_attempt_at = now() + interval '2 hours', first_tried_at = now(),
			    last_error = 'the listener was not up'
			where id = $1
		`, intent.ID, eventOfPost(t, db, "message.created", message))
		if due := outbox.nextIntentPass(ctx, false, time.Time{}); !due.relaying || (due.relay-2*time.Hour).Abs() > time.Minute {
			t.Errorf("with an intent of this build waiting out a back-off two hours out the intent pass names a wake in %s "+
				"(relaying %t), want one at that back-off", due.relay, due.relaying)
		}
	})
	ctx := context.Background()
	answers := map[string]string{laterFlaky: answersOutage, laterAdopted: answersMaybeStored}
	for _, session := range []string{
		laterDirect, laterCarried, laterRetried, laterCast, laterTaken, laterRolled, laterMoved, laterEdited, laterReplied,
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
	nextMessage := rig.directMessage(t, laterDirect, "s-direct, a second message of this build behind the direct post.")
	carried := seedLaterCarriedPost(t, db)
	claimFree := seedLaterCarriedPostClaimFree(t, db)
	comment := rig.mention(t, "s-carried, a comment of this build behind the carried posts.", nil, "session:"+laterCarried)
	retried := seedLaterMovedRetry(t, db, rig, laterRetried, model.IntentPostMessage)
	retriedMessage := rig.directMessage(t, laterRetried, "s-retried, a message of this build behind the Retry.")
	cast := seedLaterMovedRetry(t, db, rig, laterCast, model.IntentPostBroadcast)
	castMessage := rig.directMessage(t, laterCast, "s-cast, a message of this build behind the Retry of the copy.")
	takenOver := seedLaterRetriedByBoth(t, db, rig, carried, laterTaken, "s-taken, a reply in the moved thread that both builds retried.",
		laterBothDue)
	takenOverComment := rig.mention(t, "s-taken, a comment of this build behind the comment-side pair.", nil, "session:"+laterTaken)
	rolled := seedLaterRetriedByBoth(t, db, rig, carried, laterRolled,
		"s-rolled, a reply in the moved thread both builds retried before a rollback.", model.IntentPostComment)
	rolledComment := rig.mention(t, "s-rolled, a comment of this build behind the shape a rollback leaves.", nil, "session:"+laterRolled)
	moved := seedLaterCarriedMessageOwed(t, db)
	owedCopy := seedLaterCopyTheCommentArmOwes(t, db)
	adopted := seedOldBuildMessage(t, db, rig)
	edit := seedLaterEdit(t, db, rig, carried)
	reply, replyKey := seedLaterReply(t, db, rig, carried)
	chooseThread(t, db, carried, laterReplied, true)
	earlier := rig.directMessage(t, laterLate, "s-late, a message whose event is not published yet.")
	old := rig.directMessage(t, laterLate, "s-late, a message whose intent committed 30 hours ago.")
	flaky := rig.directMessage(t, laterFlaky, "s-flaky, a message whose intent committed 30 hours ago.")
	early := rig.directMessage(t, laterEarly, "s-early, a message first tried in its first day.")
	window := rig.directMessage(t, laterWindow, "s-window, a message whose intent committed 73 hours ago.")
	mirrors := seedLaterRetryMirrors(t, db, batchSize)
	named := seedLaterNamedMessageAttempts(t, db, batchSize)
	roleExpiries := seedLaterRoleExpiries(t, db, keptLanes)
	retryClaims := map[string]*time.Time{}
	for _, post := range []string{retried, cast} {
		for _, intent := range intentsOfPost(t, db, post) {
			if intent.PostKind != model.IntentPostComment {
				retryClaims[intent.ID] = intent.ClaimedAt
			}
		}
	}

	behind := map[string]model.DeliveryIntent{
		"the first direct message behind the direct post's two intents":     requireCommittedIntents(t, db, message, 1)[0],
		"the second direct message behind the direct post's two intents":    requireCommittedIntents(t, db, nextMessage, 1)[0],
		"the issue comment behind the carried posts":                        requireCommittedIntents(t, db, comment, 1)[0],
		"the direct message behind the Retry of the carried direct message": requireCommittedIntents(t, db, retriedMessage, 1)[0],
		"the direct message behind the Retry of the carried broadcast copy": requireCommittedIntents(t, db, castMessage, 1)[0],
		"the issue comment behind the comment-side pair":                    requireCommittedIntents(t, db, takenOverComment, 1)[0],
		"the issue comment behind the shape a rollback leaves":              requireCommittedIntents(t, db, rolledComment, 1)[0],
	}
	intents := maps.Clone(behind)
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
		eventOfPost(t, db, "message.created", message), eventOfPost(t, db, "message.created", nextMessage),
		eventOfPost(t, db, "comment.created", comment), eventOfPost(t, db, "message.created", retriedMessage),
		eventOfPost(t, db, "message.created", castMessage), eventOfPost(t, db, "comment.created", takenOverComment),
		eventOfPost(t, db, "comment.created", rolledComment),
		eventOfPost(t, db, "message.created", early),
		eventOfPost(t, db, "message.created", old), eventOfPost(t, db, "message.created", flaky),
		eventOfPost(t, db, "message.created", window),
	})
	earlierEvent := eventOfPost(t, db, "message.created", earlier)
	laterExec(t, db, "the earlier message's event, held unpublished",
		`update events set next_attempt_at = now() + interval '1 hour' where id = $1`, earlierEvent)

	laterPosts := append([]string{direct.post, direct.abandonedPost, carried, claimFree, retried, cast, takenOver, rolled, owedCopy}, named...)
	laterPosts = append(laterPosts, roleExpiries.carried...)
	before := storetest.LaterReleaseRows(t, db, laterPosts, laterRowReads...)
	mirroredBefore := storetest.LaterReleaseRows(t, db, mirrors, laterMirroredReads...)
	movedBefore := storetest.LaterReleaseRows(t, db, []string{moved}, storetest.PostCommentSideReads...)
	replyBefore := laterReplyRows(t, db, reply)

	statements := &storetest.StatementArgsRecorder{}
	deps := rig.deps(t)
	relays := &laterRelays{
		t: t, listener: listener, statements: statements, database: db, parked: adopted,
		made: map[string][]laterRelay{},
	}
	ownerLockAsks := &laterLockAsks{key: store.IssueOwner(laterOwnedIssue).LockKey()}
	traced := tracedStore(t, db, multitracer.New(statements, relays, ownerLockAsks))
	deps.Store, deps.IntentStore = traced, traced
	deps.KeptLanes = keptLanes
	deps.Intents = relays.wrap(deps.Intents)
	timers := clocktest.New(time.Time{})
	var holderWaits atomic.Int64
	outbox := New(deps)
	outbox.clock = timers
	atRest := restReading(t, outbox)
	restingHook := outbox.afterServeWait
	outbox.afterServeWait = func() {
		restingHook()
		holderWaits.Add(1)
	}
	driven := laterOutbox{outbox: outbox, timers: timers, statements: statements, atRest: atRest}
	ownerLock, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds %s's owner lock: %v", laterOwnedIssue, err)
	}
	defer ownerLock.Rollback(context.Background())
	if err := store.LockOwner(ctx, ownerLock, store.IssueOwner(laterOwnedIssue)); err != nil {
		t.Fatalf("take %s's owner lock: %v", laterOwnedIssue, err)
	}
	t.Cleanup(runOn(t, outbox))

	driven.awaitPassEnd(t, 0, "the outbox's first intent pass")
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
	adoptedOne := len(adoptedIntents) == 1
	if !adoptedOne {
		t.Errorf("the older build's attempt has the intents %+v after the first pass, want one, adopted by it "+
			"past the batches of the later release's attempts older than it", adoptedIntents)
	}
	triedInTheFirstPass := []struct {
		name, answered string
		intent         model.DeliveryIntent
	}{
		{"the 30-hour message to s-flaky", sendOutage, flakyIntent},
	}
	var adoptedIntent model.DeliveryIntent
	if adoptedOne {
		adoptedIntent = adoptedIntents[0]
		triedInTheFirstPass = append(triedInTheFirstPass, struct {
			name, answered string
			intent         model.DeliveryIntent
		}{"the message to s-adopted, adopted 60 hours after its attempt opened", sendMaybeStored, adoptedIntent})
	}
	for _, tried := range triedInTheFirstPass {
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
	expiry := testwait.Until(t, "the expiry pass to read past the notices of the later release's carried role posts, "+
		"to queue behind "+laterOwnedIssue+"'s owner lock, or to end short of them", func() (laterExpiryPass, bool) {
		queued, err := ownerLockAsks.queuedBehind(ctx, ownerLock)
		if err != nil {
			t.Fatalf("read the backends queued behind %s's owner lock: %v", laterOwnedIssue, err)
		}
		pass := laterExpiryPass{waits: holderWaits.Load(), queued: queued, cursor: expiryCursor(t, db)}
		return pass, pass.cursor == int64(roleExpiries.last) || len(pass.queued) > 0 || pass.waits > 0
	})
	if expiry.cursor != int64(roleExpiries.last) {
		t.Errorf("the expiry pass stands at notice %d with the backends %v that asked for %s's owner lock queued behind "+
			"it, which another transaction holds, and the holder waiting %d times since it took the hold, want it past "+
			"every notice of %s (%d) without that lock before the holder first waits", expiry.cursor, expiry.queued,
			laterOwnedIssue, expiry.waits, laterRole, roleExpiries.last)
	}
	requireLaterRoleExpiriesPassed(t, db, roleExpiries)
	if err := ownerLock.Rollback(ctx); err != nil {
		t.Fatalf("release %s's owner lock: %v", laterOwnedIssue, err)
	}
	requireCarriedEndsOutliveThePrune(t, db, outbox.instance, roleExpiries)

	replyIntent := intents["the reply in the carried thread"]
	if driven.await(t, "the outbox to relay the reply in the carried thread under its comment intent", func() (string, bool) {
		now := intentByID(t, db, replyIntent.ID)
		return fmt.Sprintf("%s, the stand-in taking %v under %s", now.State, listener.sendsUnder(replyKey), replyKey),
			now.State != model.IntentPending
	}) {
		if now, sends := intentByID(t, db, replyIntent.ID), listener.sendsUnder(replyKey); now.State != model.IntentSent || len(sends) != 1 {
			t.Errorf("before this build's Retry of the reply its comment intent reads %+v (last error %v), the stand-in "+
				"taking %v under %s, want it sent once", now, now.LastError, sends, replyKey)
		}
	}
	release := relays.hold(reply)
	replyRetry := retryLaterReplyInOrder(t, db, rig, reply)
	intents["the Retry of this build of the reply as a message"] = intentByID(t, db, replyRetry)
	replyMirrorBefore := storetest.LaterReleaseRows(t, db, []string{reply}, laterMirroredReads...)
	maps.Copy(replyBefore, storetest.LaterReleaseRows(t, db, []string{reply}, laterSentMirrorRead))
	if adoption, _, err := outbox.adoptOldBuildAttempts(ctx, unfenced{}); err != nil || adoption.took > 0 {
		t.Errorf("an adoption pass once both claims of the reply's attempt 2 and its opening lapsed took %d attempts "+
			"(error %v), want none", adoption.took, err)
	}
	release()

	driven.awaitPass(t, "the intent pass a wake runs while the earlier message to s-late waits for its event")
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
	lateIntents := map[string]model.DeliveryIntent{
		"the direct message to s-late whose event was not published":       earlierIntent,
		"the direct message to s-late committed 30 hours ago, never tried": oldIntent,
		"the direct message to s-flaky committed 30 hours ago":             flakyIntent,
	}
	if driven.await(t, "the messages of this build to s-late and s-flaky settled", laterSettled(t, db, lateIntents)) {
		rig.requireSentInOrder(t, laterLate, []model.DeliveryIntent{earlierIntent, oldIntent})
	}
	maps.Copy(intents, lateIntents)

	if adoptedOne {
		triedAtAdoption := listener.sendsUnder(adoptedIntent.DedupeID)
		relayedBefore := len(relays.of(adoptedIntent.ID))
		laterExec(t, db, "the 13 hours that put the adopted message's attempt past its window", `
			with attempt as (
				update message_deliveries set created_at = created_at - interval '13 hours' where message_id = $1
			)
			update delivery_intents
			set created_at = created_at - interval '13 hours', first_tried_at = first_tried_at - interval '13 hours'
			where id = $2
		`, adopted, adoptedIntent.ID)
		dueIntent(t, db, adoptedIntent.ID)
		var settling *laterRelay
		driven.await(t, "a relay to settle the adopted message past its window", func() (string, bool) {
			since := relays.of(adoptedIntent.ID)[relayedBefore:]
			if at := slices.IndexFunc(since, func(relay laterRelay) bool { return relay.settled }); at >= 0 {
				settling = &since[at]
			}
			return fmt.Sprintf("relayed %+v since it was past its window", since), settling != nil
		})
		if given := intentByID(t, db, adoptedIntent.ID); given.State != model.IntentFailed || settling == nil ||
			!settling.pastBound || settling.sends > 0 {
			t.Errorf("the adopted message past its window reads %+v (last error %v), settled by the relay %+v, want it "+
				"failed by a relay that read it past its bound and sent nothing", given, given.LastError, settling)
		}
		if taken := listener.sendsUnder(adoptedIntent.DedupeID); len(taken) != len(triedAtAdoption) {
			t.Errorf("the stand-in took %v under the adopted message's key, want only %v, its tries inside its window",
				taken, triedAtAdoption)
		}
	}

	atRest("the holder resting after the passes the test woke")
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
	replyEvent := eventOfPost(t, db, "comment.created", reply)
	if publishedAt(t, db, replyEvent) == nil {
		t.Errorf("the reply's comment.created %d is unpublished with the holder at rest, want it published: the copy "+
			"s-replied's follow of the thread gives it waits", replyEvent)
	}
	if rig.published.tookOn(contracts.LegacyAgentSubject(laterReplied), replyEvent) {
		t.Errorf("the reply's comment.created %d went to %s's own subject, want no copy there: its mention reached it",
			replyEvent, laterReplied)
	}

	driven.await(t, "the relay to settle each intent behind the later release's rows, the reply's and this build's Retry of it",
		laterSettled(t, db, intents))
	reference := mirrors[0]
	for pass := range 3 {
		driven.awaitPass(t, fmt.Sprintf("intent pass %d after the rest", pass+1))
		aged := laterClaimAttempt(t, db.Pool, "the aged claim of this build's Retry of a mirrored reply", reference,
			laterMessageSideOnly, 2,
			"now() - make_interval(secs => $4)", `
			update delivery_intents set claimed_at = (select at from claim)
			where post_kind = 'message' and post_id = $1 and attempt = $3 and state = 'pending'
		`, laterAgedClaim.Seconds())
		if err := outbox.renewPendingIntentClaims(ctx, outbox.instance); err != nil {
			t.Fatalf("renew the pending intents' claims: %v", err)
		}
		for _, intent := range intentsOfPost(t, db, reference) {
			if intent.PostKind == model.IntentPostMessage && (intent.ClaimedAt == nil || !intent.ClaimedAt.After(aged)) {
				t.Errorf("this build's Retry of a mirrored reply carries the claim %v after renewal %d, want one later than "+
					"%v, the claim aged past the claims' renewal before it", intent.ClaimedAt, pass+1, aged)
			}
		}
	}
	if relays.renewals.Load() == 0 {
		t.Errorf("no statement the outbox ran held %q, the text the hold of the claims' renewal knows the renewal by, "+
			"though the test ran three renewals: that hold held nothing", laterRenewalMark)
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
			if intent.PostKind == model.IntentPostComment {
				continue
			}
			if intent.State != model.IntentPending || intent.AttemptCount != 0 || intent.FirstTriedAt != nil {
				t.Errorf("this build's Retry of %s reads %+v, want it pending, never tried and never claimed by a try", post, intent)
			}
			if aged := retryClaims[intent.ID]; aged == nil || intent.ClaimedAt == nil || !intent.ClaimedAt.Equal(*aged) {
				t.Errorf("this build's Retry of %s carries the claim %v after the renewals, want %v, aged past the claims' "+
					"renewal and left as it was", post, intent.ClaimedAt, aged)
			}
		}
	}
	for _, shape := range []struct {
		name, post, session string
	}{
		{"the comment-side pair's attempt", takenOver, laterTaken},
		{"the attempt of the shape a rollback leaves", rolled, laterRolled},
	} {
		for _, key := range []string{
			model.MessageIdempotencyKey(shape.post, "steer"), model.CommentMentionIdempotencyKey(shape.post, "session:"+shape.session, "steer"),
		} {
			if taken := listener.sendsUnder(key); len(taken) > 0 {
				t.Errorf("the stand-in took %v under %s, a key of both builds' intents of %s", taken, key, shape.name)
			}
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
		t.Errorf("this build's Retries of the mirrored replies have no pending intent, want each still waiting out its back-off")
	} else if mirrorsWait, due := time.Duration(*mirrorsDue)*time.Microsecond, outbox.nextIntentPass(ctx, false, time.Time{}); !due.relaying ||
		(due.relay-mirrorsWait).Abs() > time.Minute {
		t.Errorf("the intent pass names a wake in %s (relaying %t), want one at the back-off of this build's Retries of the "+
			"mirrored replies, %s out, and none earlier for the later release's intents waiting out a back-off",
			due.relay, due.relaying, mirrorsWait)
	}
	abandoned := mentionComment{ctx: ctx, deps: deps, id: carried, event: model.Event{
		IssueKey: new(relayIssue), Type: "comment.created", Actor: laterAuthor,
		Payload: map[string]any{"id": carried},
	}}
	if _, err := abandoned.settleAbandoned(targetMentions, "session:"+laterCarried); err != nil {
		t.Errorf("settle the carried post's abandoned attempt: %v", err)
	}

	if after := storetest.LaterReleaseRows(t, db, laterPosts, laterRowReads...); !maps.Equal(after, before) {
		t.Errorf("the later release's rows changed:\n%s", storetest.LaterReleaseDiff(before, after))
	}
	if after := storetest.LaterReleaseRows(t, db, mirrors, laterMirroredReads...); !maps.Equal(after, mirroredBefore) {
		t.Errorf("the comment attempts the later release mirrored of this build's Retries changed:\n%s",
			storetest.LaterReleaseDiff(mirroredBefore, after))
	}
	if after := storetest.LaterReleaseRows(t, db, []string{reply}, laterMirroredReads...); !maps.Equal(after, replyMirrorBefore) {
		t.Errorf("the comment attempt the later release mirrored of this build's Retry of the reply changed:\n%s",
			storetest.LaterReleaseDiff(replyMirrorBefore, after))
	}
	if after := storetest.LaterReleaseRows(t, db, []string{moved}, storetest.PostCommentSideReads...); !maps.Equal(after, movedBefore) {
		t.Errorf("the comment side the later release copied of the carried message's attempt changed:\n%s",
			storetest.LaterReleaseDiff(movedBefore, after))
	}
	if after := laterReplyRows(t, db, reply); !maps.Equal(after, replyBefore) {
		t.Errorf("the reply's comment, mention or message, or the message side the later release mirrored of its "+
			"attempt 1, changed:\n%s", storetest.LaterReleaseDiff(replyBefore, after))
	}

	reads := []struct {
		name      string
		fragments []string
		indexPath bool
	}{
		{"the intent pass's read of the due intents", laterPassRead, false},
		{"the adoption's read of the attempts an older build left", []string{"order by 11"}, true},
		{"the batch's read of its events' intents", []string{"waiting_on_newer"}, false},
		{"the read of when the intent pass is next due", []string{laterNextPassRead}, false},
	}
	ran := map[string]storetest.RecordedStatement{}
	for _, read := range reads {
		matched := statements.Matching(read.fragments...)
		if len(matched) == 0 {
			t.Errorf("the outbox ran no statement holding %q (%s)", read.fragments, read.name)
			continue
		}
		ran[read.name] = matched[len(matched)-1]
	}
	for _, size := range laterPlanSizes {
		laterPostsAtSize(t, db, size)
		for _, read := range reads {
			if statement, ok := ran[read.name]; ok {
				name := fmt.Sprintf("%s, at %d rows of each", read.name, size)
				storetest.RequireNoScanOfPosts(t, name, laterPlan(t, db, name, statement, read.indexPath))
			}
		}
	}
}

type laterExpiryPass struct {
	waits  int64
	queued []uint32
	cursor int64
}

func laterSettled(t *testing.T, db *store.Store, intents map[string]model.DeliveryIntent) func() (string, bool) {
	return func() (string, bool) {
		var reading []string
		settled := true
		for _, name := range slices.Sorted(maps.Keys(intents)) {
			now := intentByID(t, db, intents[name].ID)
			reading = append(reading, name+": "+now.State)
			settled = settled && now.State != model.IntentPending
		}
		return strings.Join(reading, "; "), settled
	}
}

type laterOutbox struct {
	outbox     *Outbox
	timers     *clocktest.Fake
	statements *storetest.StatementArgsRecorder
	atRest     func(what string)
}

func (o laterOutbox) passesSince(mark int) (ended bool, passes int) {
	all := o.statements.Matching()
	for index := mark; index < len(all); index++ {
		switch {
		case !slices.ContainsFunc(laterPassRead, func(fragment string) bool { return !strings.Contains(all[index].SQL, fragment) }):
			passes++
		case passes > 0 && strings.Contains(all[index].SQL, laterNextPassRead):
			ended = true
		}
	}
	return ended, passes
}

func (o laterOutbox) awaitPassEnd(t *testing.T, mark int, what string) bool {
	t.Helper()
	var ended bool
	passes := testwait.Until(t, what+" to end", func() (int, bool) {
		var passes int
		ended, passes = o.passesSince(mark)
		return passes, ended || passes >= laterPassChain
	})
	if !ended {
		t.Errorf("%s: the intent pass ran %d passes and read when it is next due after none", what, passes)
	}
	return ended
}

func (o laterOutbox) awaitPass(t *testing.T, what string) bool {
	t.Helper()
	mark := len(o.statements.Matching())
	o.outbox.signalIntents()
	o.outbox.signal()
	return o.awaitPassEnd(t, mark, what)
}

func (o laterOutbox) await(t *testing.T, what string, done func() (string, bool)) bool {
	t.Helper()
	for round := 1; ; round++ {
		reading, held := done()
		if held {
			return true
		}
		if round > laterRounds {
			t.Errorf("%s: not so after %d rounds of the outbox, each run until its intent pass and its holder came to rest: %s",
				what, laterRounds, reading)
			return false
		}
		fireArmed(o.timers)
		if !o.awaitPass(t, fmt.Sprintf("round %d's intent pass, for %s,", round, what)) {
			return false
		}
		o.atRest(fmt.Sprintf("round %d's holder to rest, for %s", round, what))
	}
}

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
		t.Run("the receipts of the "+behind.post.Kind+" behind a carried post", func(t *testing.T) {
			checkExpiredReceipts(t, deliveryReceipts(t, db, behind.post), behind.post, laterRole, []roleAttempt{behind.queued},
				model.KeptDeliveryExpiredError(false))
		})
	}
}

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

type laterRelay struct {
	pass      int
	pastBound bool
	sends     int
	settled   bool
}

type laterRelays struct {
	t          *testing.T
	listener   *standInListener
	statements *storetest.StatementArgsRecorder
	database   *store.Store
	parked     string

	mu       sync.Mutex
	held     string
	gate     chan struct{}
	made     map[string][]laterRelay
	renewals atomic.Int64
}

func (r *laterRelays) hold(post string) (release func()) {
	gate := make(chan struct{})
	r.mu.Lock()
	r.held, r.gate = post, gate
	r.mu.Unlock()
	return sync.OnceFunc(func() { close(gate) })
}

func (r *laterRelays) holding(post string) <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.gate == nil || (post != laterEveryPost && post != r.held) {
		return nil
	}
	return r.gate
}

func (r *laterRelays) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.Contains(data.SQL, laterRenewalMark) {
		return ctx
	}
	r.renewals.Add(1)
	if gate := r.holding(laterEveryPost); gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
		}
	}
	return ctx
}

func (r *laterRelays) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *laterRelays) wrap(relay model.RelayFunc) model.RelayFunc {
	return func(ctx context.Context, intent model.DeliveryIntent, turn *model.SendTurn, fence model.Fence) (model.IntentOutcome, error) {
		if gate := r.holding(intent.PostID); gate != nil && intent.PostKind != model.IntentPostComment {
			select {
			case <-gate:
			case <-ctx.Done():
				return model.IntentOutcome{}, ctx.Err()
			}
		}
		made := laterRelay{pass: len(r.statements.Matching(laterPassRead...)), pastBound: intent.GivesUp()}
		sendsBefore := len(r.listener.sendsUnder(intent.DedupeID))
		outcome, err := relay(ctx, intent, turn, fence)
		made.sends, made.settled = len(r.listener.sendsUnder(intent.DedupeID))-sendsBefore, err == nil && outcome.Settled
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

func (r *laterRelays) of(id string) []laterRelay {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.made[id])
}

func (r *laterRelays) passesOf(id string) []int {
	var passes []int
	for _, relay := range r.of(id) {
		passes = append(passes, relay.pass)
	}
	return passes
}

type laterLockAsks struct {
	key  string
	mu   sync.Mutex
	pids []uint32
}

func (l *laterLockAsks) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL != store.OwnerLockStatement || len(data.Args) < 2 {
		return ctx
	}
	if keys, ok := data.Args[1].([]string); ok && slices.Contains(keys, l.key) {
		l.mu.Lock()
		if pid := conn.PgConn().PID(); !slices.Contains(l.pids, pid) {
			l.pids = append(l.pids, pid)
		}
		l.mu.Unlock()
	}
	return ctx
}

func (l *laterLockAsks) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (l *laterLockAsks) queuedBehind(ctx context.Context, holder pgx.Tx) ([]uint32, error) {
	l.mu.Lock()
	asked := slices.Clone(l.pids)
	l.mu.Unlock()
	var queued []uint32
	for _, pid := range asked {
		behind, err := storetest.QueuedBehind(ctx, holder, pid)
		if err != nil {
			return nil, err
		}
		if behind {
			queued = append(queued, pid)
		}
	}
	return queued, nil
}

func laterReplyRows(t *testing.T, db *store.Store, reply string) map[string]string {
	t.Helper()
	rows := storetest.LaterReleaseRows(t, db, []string{reply}, slices.Concat(storetest.PostCommentSideReads, storetest.PostMessageSideReads)...)
	maps.DeleteFunc(rows, func(name, _ string) bool { return !slices.Contains(laterReplyTables, name) })
	maps.Copy(rows, storetest.LaterReleaseRows(t, db, []string{reply}, laterSentMirrorRead))
	return rows
}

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
	laterReplyTables    = []string{"comments", "comment_mentions", "messages"}
	laterSentMirrorRead = `select 'its message attempt 1', coalesce(string_agg(to_jsonb(r)::text, E'\n' order by r.message_id), '')
		 from message_deliveries r where r.message_id = any($1::uuid[]) and r.attempt = 1`
)

func laterPlan(t *testing.T, db *store.Store, name string, ran storetest.RecordedStatement, indexPath bool) json.RawMessage {
	t.Helper()
	ctx := context.Background()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the plan of %s: %v", name, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if indexPath {
		if _, err := tx.Exec(ctx, "set local enable_seqscan = off"); err != nil {
			t.Fatalf("discourage sequential scans for the plan of %s: %v", name, err)
		}
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (format json) "+ran.SQL, ran.Args...).Scan(&raw); err != nil {
		t.Fatalf("explain %s: %v\n%s", name, err, ran.SQL)
	}
	return explaintest.OnePlan(t, raw)
}

func laterRelayAcrossTheRetry(t *testing.T, named, held bool) {
	t.Helper()
	ctx := context.Background()
	listener := newStandInListener(t, map[string]string{laterRaced: answersStored}, nil)
	rig := newRelayRig(t, listener)
	post := seedLaterCommentRetryOfAMirror(t, rig.database, rig)
	var read model.DeliveryIntent
	for _, intent := range intentsOfPost(t, rig.database, post) {
		if intent.PostKind == model.IntentPostComment {
			read = intent
		}
	}
	commits := storetest.NewCommitBetweenReads(laterDueReadMark)
	deps := rig.deps(t)
	traced := tracedStore(t, rig.database, commits)
	deps.Store, deps.IntentStore = traced, traced
	relays := &laterRelays{
		t: t, listener: listener, statements: &storetest.StatementArgsRecorder{}, database: rig.database,
		made: map[string][]laterRelay{},
	}
	deps.Intents = relays.wrap(deps.Intents)
	reads := slices.Concat(storetest.PostCommentSideReads, storetest.PostMessageSideReads)
	var before map[string]string
	var queued laterQueuedBehind
	passEnded, takeEnded := make(chan struct{}), make(chan struct{})
	commits.Arm(func() {
		if held {
			before = laterHoldATake(t, rig.database, post, reads, &queued, passEnded, takeEnded)
			return
		}
		if named {
			what := "the Retry of this build in aside of the message whose attempt 2 the later release opened"
			if attempt := createdAttempt(t, what, dispatchAs(t, rig.handler, http.MethodPost,
				"/api/v1/messages/"+post+"/deliveries", map[string]any{"delivery": "aside"})); attempt != 2 {
				t.Errorf("%s answered attempt %d, want 2: the pending attempt, its claim lapsed, resumed", what, attempt)
			}
			committed := slices.DeleteFunc(intentsOfPost(t, rig.database, post), func(intent model.DeliveryIntent) bool {
				return intent.PostKind != model.IntentPostMessage || intent.Attempt != 2
			})
			if len(committed) != 1 || committed[0].State != model.IntentPending {
				t.Errorf("%s committed the message intents %+v of attempt 2, want one, pending", what, committed)
			} else {
				target := "session:" + laterRaced
				laterClaimAttempt(t, rig.database.Pool, "the Retry's claim, mirrored to the comment side and lapsed there, "+
					"on the message side and on its message intent", post, target, 2,
					"(select claimed_at from message_deliveries where message_id = $1 and attempt = $3) - make_interval(secs => $4)",
					`update delivery_intents set claimed_at = (select at from claim) where id = $5`,
					(2 * model.DeliveryClaimLapse).Seconds(), committed[0].ID)
				requireLaterInStep(t, rig.database, "the attempt 2 the Retry took", post, target, 2, committed[0].ID)
			}
		}
		before = storetest.LaterReleaseRows(t, rig.database, []string{post}, reads...)
	})
	if _, failed, fenced, _ := holding(t, deps).relayDueIntents(ctx, unfenced{}, false); failed || fenced {
		t.Errorf("the relay pass failed (%t) or was fenced (%t)", failed, fenced)
	}
	close(passEnded)
	if !commits.Fired() {
		t.Fatalf("the relay pass ran no due read, so nothing committed between it and the relay")
	}
	if held {
		testwait.Receive(t, "the take to commit once the relay pass queued behind it or ended", takeEnded)
		if !queued.relay {
			t.Errorf("the relay's locked read never queued behind the transaction that took the attempt, the "+
				"statements queued behind it being %q, want that read to wait for it", queued.others)
		}
	}
	relayed, now, sends := relays.of(read.ID), intentByID(t, rig.database, read.ID), listener.sendsUnder(read.DedupeID)
	if !named && !held {
		if len(relayed) != 1 || now.State != model.IntentSent || len(sends) != 1 {
			t.Errorf("with no message intent naming its attempt the comment intent reads %+v (last error %v) after the "+
				"pass, relayed %+v, the stand-in taking %v under its key, want it sent once by that pass",
				now, now.LastError, relayed, sends)
		}
		return
	}
	if len(relayed) != 1 || relayed[0].sends > 0 || len(listener.allSends()) > 0 {
		t.Errorf("the relay pass relayed the comment intent %+v, the stand-in taking %v, want it reached once and nothing sent",
			relayed, listener.allSends())
	}
	if now.State != model.IntentPending || now.AttemptCount != read.AttemptCount || now.FirstTriedAt != nil ||
		now.NextAttemptAt != nil || now.LastError != nil ||
		now.ClaimedAt == nil || read.ClaimedAt == nil || !now.ClaimedAt.Equal(*read.ClaimedAt) {
		t.Errorf("the comment intent reads %+v after the relay reached it, want it as the due read handed it: pending, "+
			"untried, with no back-off and no error, under the claim %v", now, read.ClaimedAt)
	}
	if after := storetest.LaterReleaseRows(t, rig.database, []string{post}, reads...); !maps.Equal(after, before) {
		t.Errorf("the relay of the comment intent changed the post's rows:\n%s", storetest.LaterReleaseDiff(before, after))
	}
}

func laterHoldATake(
	t *testing.T, db *store.Store, post string, reads []string, queued *laterQueuedBehind, passEnded <-chan struct{},
	ended chan<- struct{},
) map[string]string {
	t.Helper()
	ctx := context.Background()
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
	laterClaimAttempt(t, take, "the take of the mirrored attempt with a new claim and a message intent over it", post,
		"session:"+laterRaced, 2, "now()", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery,
		                              dedupe_id, claimed_at)
		select 'message', $1, $2, $3, 'issue:' || $4, $5, 'direct', 'aside', $6, at from claim
	`, relayIssue, laterRaced, model.MessageIdempotencyKey(post, "aside"))
	taken := map[string]string{}
	for _, read := range reads {
		var name, rows string
		if err := take.QueryRow(ctx, read, []string{post}).Scan(&name, &rows); err != nil {
			t.Fatalf("read the post's rows as the take leaves them: %v\n%s", err, read)
		}
		taken[name] = rows
	}
	watching = true
	holder := int64(take.Conn().PgConn().PID())
	go func() {
		defer close(ended)
		poll := time.NewTicker(testwait.Poll)
		defer poll.Stop()
	watch:
		for {
			if err := queued.read(ctx, db, holder); err != nil {
				t.Errorf("read the backends queued behind the take: %v", err)
				break watch
			}
			if queued.relay || len(queued.others) > 0 {
				break watch
			}
			select {
			case <-passEnded:
				break watch
			case <-poll.C:
			}
		}
		if err := take.Commit(ctx); err != nil {
			t.Errorf("commit the take of the mirrored attempt: %v", err)
		}
	}()
	return taken
}

type laterQueuedBehind struct {
	relay  bool
	others []string
}

func (q *laterQueuedBehind) read(ctx context.Context, db *store.Store, holder int64) error {
	rows, err := db.Pool.Query(ctx, `
		select query like $2, query from pg_stat_activity
		where datname = current_database() and $1::bigint = any(pg_blocking_pids(pid))
	`, holder, laterRelayLockedRead)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var relay bool
		var statement string
		if err := rows.Scan(&relay, &statement); err != nil {
			return err
		}
		if relay {
			q.relay = true
		} else {
			q.others = append(q.others, statement)
		}
	}
	return rows.Err()
}
