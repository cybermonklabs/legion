package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/multitracer"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roleresolution"
)

const (
	laterDirect   = "s-direct"
	laterCarried  = "s-carried"
	laterRetried  = "s-retried"
	laterCast     = "s-cast"
	laterTaken    = "s-taken"
	laterRolled   = "s-rolled"
	laterMoved    = "s-moved"
	laterEdited   = "s-edited"
	laterReplied  = "s-replied"
	laterLate     = "s-late"
	laterFlaky    = "s-flaky"
	laterEarly    = "s-early"
	laterWindow   = "s-window"
	laterAdopted  = "s-adopted"
	laterMirror   = "s-mirrored"
	laterNamed    = "s-named"
	laterRaced    = "s-raced"
	laterPaired   = "s-paired"
	laterHeld     = "s-held"
	laterHeldRole = "later-held"
)

const (
	laterRounds          = 5
	laterPassChain       = 20
	laterNextPassRead    = "min(d.next_attempt_at)"
	laterDueReadMark     = "false as past_bound"
	laterRenewalMark     = "upd_intents as ("
	laterRelayLockedRead = "d.requested_by, d.claimed_at + "
	laterAgedClaim       = 3 * intentClaimRenewEvery
)

var laterAuthor = model.Actor{Kind: "user", ID: "alice"}

var laterPassRead = []string{"from delivery_intents newer", "union all"}

var laterPlanSizes = []int{1000, 16000}

// TestTheOutboxLeavesARelease1PostAlone: while this build serves one database beside a later
// release that keeps direct messages as comments, the outbox leaves every row only that release
// writes or relays as it found it - no send, no settle, no claim, no renewal of a claim, no
// adoption - and none of them holds back a row of this build behind it on its lane.
//
// The later release's rows are written by SQL, comments_one_owner_or_session dropped in the test's own
// database and T-1 routed to s-edited, each with an intent of this build behind it on its lane
// where it has an intent, and each comment intent of that release on a post with a message side
// under the message's own key (model.MessageIdempotencyKey), as that release commits it:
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
//     relays under its own key; then, with this build's relay of its message intents and its
//     claims' renewal held, the later release mirrors that attempt, sent, to the message side, a
//     Retry of this build in aside through the route opens message attempt 2 under a message
//     intent, that release mirrors attempt 2 to the comment side in step, both claims and the
//     opening of attempt 2 lapse, an adoption pass takes nothing, and the hold ends;
//   - two full batches (batchSize each), older than any attempt an older build left and owed but
//     for an intent that names each, which only the adoption's read leaves out: replies on T-1 to
//     s-mirrored, each with a Retry of this build as a message, pending under a claim that lapsed
//     66 hours ago, its message intent waiting out a back-off three hours out, which the later
//     release mirrored to the comment side in step; and posts on T-1 the later release carried
//     into comments, to s-named, whose message attempt and its comment side are pending in step
//     under a claim that lapsed 65 hours ago, named by a comment intent that waits out a back-off;
//   - two posts to the role later-kept that it carried into comments, one on no issue and no
//     document and one on T-2, each with its attempt on both sides queued with no session and no
//     reply under the copy of its delivery kept on the role's kept lane, which names it as a
//     comment; their expiry notices come in that order, the first's with its forward unconfirmed,
//     and then the notices of two posts of this build on T-1 to the role, a comment's and then a
//     message's, each with its attempt queued under a copy of its own.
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
// read it past its bound and sent nothing. With the holder at rest the edit's event is published
// to T-1's topic and to s-edited's, whose attempt only the later release sends, with no relay
// destination for its intent, and the reply's event is published with no copy to s-replied, which
// its mention reached. Each intent of this build and the reply's is settled. Then, after three more
// passes,
// each run to its end and followed by a claim renewal, and a read of when the intent pass is next
// due, every one of the later release's rows reads as it did - the mirrored replies' posts and
// comment attempts, the carried message to s-moved but for the attempt this build adopts, and the
// reply's comment, mention, message and the message side of its attempt 1 among
// them -, the stand-in listener took one send of each intent of this build, its Retry of the reply
// in aside among them, and of the reply's, and nothing else but the failed tries of the messages
// to s-flaky and to s-adopted, this build's Retries of the carried direct message and broadcast
// copy were neither tried nor sent and keep their aged claims, no send went under either key of
// the comment-side pair's attempt or of the rollback shape's, the pass names its next wake at the
// back-off of this build's Retries of the mirrored replies and none earlier for the back-offs of
// the later release's intents, the abandoned attempt is not settled, and, with comments, messages
// and events at the row counts of the package's plan test and every table they and their delivery
// rows are in analyzed, none of the outbox's reads scans them whole or reads them by no index
// condition.
// The adoption's read is planned with sequential scans discouraged: at 1,000 rows the planner may
// read messages whole as the inner side of its message arm's join, a choice that a fixture this
// small makes cheap, so its row shows that each of its reads of the posts tables has
// an index path.
//
// A comment intent of a mirrored attempt that a relay pass's due read hands on, before a Retry of
// this build in the same mode commits a message intent over that attempt, whose claim had lapsed -
// the Retry's claim mirrored to the comment side and lapsed on both sides and on the message
// intent, the comment intent's own claim older - is reached by the pass's relay and neither
// claimed nor sent, and the post's rows read as they did; so is one whose relay's locked read
// queues behind a transaction that takes the attempt with a new claim and commits such a message
// intent, its back-off, claim and tries left as they were; with no Retry it is sent once, under
// its own key. With only the later release's intents waiting out a back-off, each one the pass may
// take, beside a pending message attempt that only a comment intent names, the intent pass names
// no time to wake and the adoption takes nothing; once an intent of this build waits out one, the
// pass names that back-off. Each of the three renewals moves a claim of this build aged past the renewal
// threshold, beside the aged claims it leaves.
func TestTheOutboxLeavesARelease1PostAlone(t *testing.T) {
	t.Parallel()
	t.Run("a comment intent whose attempt a message intent comes to name after the due read is neither claimed nor sent", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name string
			race laterRace
		}{
			{"a Retry of this build commits its message intent between the due read and the relay", laterRetryCommits},
			{"the relay's locked read waits for a take that commits a message intent", laterTakeQueuesTheRelay},
			{"no message intent names the attempt", laterNoRace},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				laterRelayAcrossTheRetry(t, row.race)
			})
		}
	})
	t.Run("with only the later release's intents in back-off the intent pass names no time to wake", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		rig := newRelayRig(t, newStandInListener(t, map[string]string{laterDirect: answersStored}, nil))
		db := rig.database
		laterExec(t, db, "the drop of comments_one_owner_or_session", `alter table comments drop constraint comments_one_owner_or_session`)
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
		outbox := holding(t, rig.deps(t))
		if due := outbox.nextIntentPass(ctx, false); due.relaying {
			t.Errorf("with only the later release's intents waiting out a back-off the intent pass names a wake in %s, "+
				"want none", due.relay)
		}
		if took, lost, err := outbox.adoptOldBuildAttempts(ctx, unfenced{}); err != nil || lost || took != 0 {
			t.Errorf("with only the later release's attempts pending the adoption took %d (lost %t, error %v), want none", took, lost, err)
		}
		message := rig.directMessage(t, laterDirect, "s-direct, a message of this build that waits out a back-off.")
		intent := requireCommittedIntents(t, db, message, 1)[0]
		laterExec(t, db, "the message's event, published, and its intent, backed off two hours", `
			with published as (update event_delivery_state set published_at = now() where id = $2)
			update delivery_intents
			set attempt_count = 1, next_attempt_at = now() + interval '2 hours', first_tried_at = now(),
			    last_error = 'the listener was not up'
			where id = $1
		`, intent.ID, eventOfPost(t, db, "message.created", message))
		if due := outbox.nextIntentPass(ctx, false); !due.relaying || (due.relay-2*time.Hour).Abs() > time.Minute {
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
	laterExec(t, db, "the drop of comments_one_owner_or_session", `alter table comments drop constraint comments_one_owner_or_session`)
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
		update event_delivery_state set published_at = now() where id = any($1)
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
		`update event_delivery_state set next_attempt_at = now() + interval '1 hour' where id = $1`, earlierEvent)

	laterPosts := append([]string{direct.post, direct.abandonedPost, carried, claimFree, retried, cast, takenOver, rolled, owedCopy}, named...)
	laterPosts = append(laterPosts, roleExpiries.carried...)
	before := storetest.LaterReleaseRows(t, db, laterPosts, laterRowReads...)
	mirroredBefore := laterPostRows(t, db, mirrors, laterPostTables, laterMirrorsReads...)
	movedBefore := laterPostRows(t, db, []string{moved}, laterMovedTables)
	replyBefore := laterPostRows(t, db, []string{reply}, laterPostTables, laterReplyReads...)

	statements := &storetest.StatementArgsRecorder{}
	deps := rig.deps(t)
	relays := &laterRelays{
		t: t, listener: listener, statements: statements, database: db, parked: adopted,
		made: map[string][]laterRelay{},
	}
	ownerLockAsks := laterAskingOwnerLock(store.IssueOwner(laterOwnedIssue).LockKey())
	traced := tracedStore(t, db, multitracer.New(statements, relays, ownerLockAsks))
	deps.Store, deps.IntentStore = traced, traced
	deps.KeptLanes = keptLanes
	deps.Intents = relays.wrap(deps.Intents)
	// The durable applies acknowledgements asynchronously. Record when each transaction
	// finishes so a later acknowledgement cannot hide a notice processed after the first wait.
	var recorded, firstWaitAt atomic.Uint64
	setBeforeKeptNoticeAck(t, &deps, func(sequence uint64) error {
		recorded.Store(sequence)
		return nil
	})
	timers := clocktest.New(time.Time{})
	var holderWaits atomic.Int64
	outbox := New(deps)
	outbox.clock = timers
	atRest := restReading(t, outbox)
	addBeforeServeWait(t, outbox, func() {
		if holderWaits.Load() == 0 {
			firstWaitAt.Store(recorded.Load())
		}
		holderWaits.Add(1)
	})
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
	expiry := testwait.Until(t, "the expiry pass to read past the notices of the later release's carried role posts, "+
		"to queue behind "+laterOwnedIssue+"'s owner lock, or to end short of them", func() (laterExpiryPass, bool) {
		queued, err := storetest.QueuedAmong(ctx, ownerLock, ownerLockAsks.backends())
		if err != nil {
			t.Fatalf("read the backends queued behind %s's owner lock: %v", laterOwnedIssue, err)
		}
		pass := laterExpiryPass{recorded: recorded.Load(), waits: holderWaits.Load(), queued: queued}
		if pass.waits > 0 {
			pass.recorded = firstWaitAt.Load()
		}
		return pass, pass.recorded == roleExpiries.last || len(pass.queued) > 0 || pass.waits > 0
	})
	if expiry.recorded != roleExpiries.last {
		t.Errorf("the expiry pass recorded through notice %d with backends %v queued behind %s's owner lock and %d holder waits, "+
			"want notice %d recorded before the holder first waits or queues on the owner lock",
			expiry.recorded, expiry.queued, laterOwnedIssue, expiry.waits, roleExpiries.last)
	} else if acked := keptNoticesAckedTo(t, keptLanes, roleExpiries.last); acked != roleExpiries.last {
		t.Errorf("the durable acknowledged through notice %d, want %d", acked, roleExpiries.last)
	}

	testwait.Eventually(t, "the outbox's first intent pass to end", func() bool {
		ended, passes := driven.passesSince(0)
		return ended || passes >= laterPassChain
	})
	if ended, passes := driven.passesSince(0); !ended {
		t.Fatalf("the outbox's first intent pass ran %d passes and read when it is next due after none", passes)
	}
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
				"taking %v under %s, want it sent once under that key, its own", now, now.LastError, sends, replyKey)
		}
	}
	releaseRelay, releaseRenewal := relays.holdRelayOf(reply), relays.holdRenewal()
	replyRetry := retryLaterReplyInOrder(t, db, rig, reply)
	intents["the Retry of this build of the reply as a message"] = intentByID(t, db, replyRetry)
	replyMirrorBefore := storetest.LaterReleaseRows(t, db, []string{reply}, laterMirroredReads...)
	maps.Copy(replyBefore, storetest.LaterReleaseRows(t, db, []string{reply}, laterSentMirrorRead))
	if took, _, err := outbox.adoptOldBuildAttempts(ctx, unfenced{}); err != nil || took > 0 {
		t.Errorf("an adoption pass once both claims of the reply's attempt 2 and its opening lapsed took %d attempts "+
			"(error %v), want none", took, err)
	}
	releaseRelay()
	releaseRenewal()

	driven.awaitPass(t, "the intent pass a wake runs while the earlier message to s-late waits for its event")
	if sends := listener.sendsUnder(oldIntent.DedupeID); len(sends) > 0 {
		t.Errorf("the listener took %v under the 30-hour message's key while the message before it on s-late's lane "+
			"waited for its event, want none: it went out of its lane's order", sends)
	}
	if held := intentByID(t, db, oldIntent.ID); held.State != model.IntentPending {
		t.Errorf("the 30-hour message's intent reads %+v (last error %v) behind the earlier message, want it pending",
			held, held.LastError)
	}

	laterExec(t, db, "the earlier message's event, due", `update event_delivery_state set next_attempt_at = now() where id = $1`, earlierEvent)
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
	if topic := contracts.DispatchIssueSubject("TT", relayIssue, "comment.edited"); !rig.published.tookOn(topic, edit) {
		t.Errorf("the carried post's edit %d reached no copy on %s", edit, topic)
	}
	if !rig.published.tookOn(contracts.LegacyAgentSubject(laterEdited), edit) {
		t.Errorf("the carried post's edit %d reached no copy on %s's subject, which T-1's route names, want one: the later "+
			"release's attempt of the edit's mention can still fail", edit, laterEdited)
	}
	var destinations []string
	if err := db.Pool.QueryRow(ctx, `select published_destinations from event_delivery where id = $1`, edit).Scan(&destinations); err != nil {
		t.Fatalf("read where the edit %d went: %v", edit, err)
	}
	for _, destination := range destinations {
		if strings.HasPrefix(destination, intentSubjectPrefix) {
			t.Errorf("the edit %d went to %v, a relay destination of the later release's intent among them", edit, destinations)
		}
	}
	replyEvent := eventOfPost(t, db, "comment.created", reply)
	replyPublished := publishedAt(t, db, replyEvent)
	if replyPublished == nil {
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
		aged := laterClaimAttempt(t, db.Pool, "the aged claim of this build's Retry of a mirrored reply on its message side",
			reference, 2, laterAgedClaim)
		laterExec(t, db, "that claim on the Retry's message intent", `
			update delivery_intents set claimed_at = $2
			where post_kind = 'message' and post_id = $1 and attempt = 2 and state = 'pending'
		`, reference, aged)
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
			model.MessageIdempotencyKey(shape.post, "steer"), model.CommentMentionIdempotencyKey(shape.post, "session:"+shape.session, "steer", 1),
		} {
			if taken := listener.sendsUnder(key); len(taken) > 0 {
				t.Errorf("the stand-in took %v under %s, a key of %s: the message's own, which both builds' intents "+
					"carry, or its mention's", taken, key, shape.name)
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
	} else if mirrorsWait, due := time.Duration(*mirrorsDue)*time.Microsecond, outbox.nextIntentPass(ctx, false); !due.relaying ||
		(due.relay-mirrorsWait).Abs() > time.Minute {
		t.Errorf("the intent pass names a wake in %s (relaying %t), want one at the back-off of this build's Retries of the "+
			"mirrored replies, %s out, and none earlier for the later release's intents waiting out a back-off",
			due.relay, due.relaying, mirrorsWait)
	}

	if after := storetest.LaterReleaseRows(t, db, laterPosts, laterRowReads...); !maps.Equal(after, before) {
		t.Errorf("the later release's rows changed:\n%s", storetest.LaterReleaseDiff(before, after))
	}
	if after := laterPostRows(t, db, mirrors, laterPostTables, laterMirrorsReads...); !maps.Equal(after, mirroredBefore) {
		t.Errorf("the posts and comment attempts the later release mirrored of this build's Retries changed:\n%s",
			storetest.LaterReleaseDiff(mirroredBefore, after))
	}
	if after := storetest.LaterReleaseRows(t, db, []string{reply}, laterMirroredReads...); !maps.Equal(after, replyMirrorBefore) {
		t.Errorf("the comment attempt the later release mirrored of this build's Retry of the reply changed:\n%s",
			storetest.LaterReleaseDiff(replyMirrorBefore, after))
	}
	if after := laterPostRows(t, db, []string{moved}, laterMovedTables); !maps.Equal(after, movedBefore) {
		t.Errorf("the carried message's message, or the comment side the later release copied of its attempt, changed:\n%s",
			storetest.LaterReleaseDiff(movedBefore, after))
	}
	if after := laterPostRows(t, db, []string{reply}, laterPostTables, laterReplyReads...); !maps.Equal(after, replyBefore) {
		t.Errorf("the reply's comment, mention or message, or the message side the later release "+
			"mirrored of its attempt 1, changed:\n%s", storetest.LaterReleaseDiff(replyBefore, after))
	}

	reads := []struct {
		name      string
		fragments []string
		indexPath bool
	}{
		{"the intent pass's read of the due intents", laterPassRead, false},
		{"the adoption's read of the attempts an older build left", []string{"order by 11"}, true},
		{"the batch's read of its events' intents", []string{"left_to_later"}, false},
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

// TestALaterReleasesAttemptEndsNoSessionsCopy: a reply in a thread the later
// release carried onto T-1 mentions s-paired, its comment.created still to be published, and
// s-paired's attempt of it is one that only that release will send. T-1 routes to s-paired, so
// the event's route copy is bound for the session the attempt is for. The rows:
//   - the reply's attempt 1, pending on both sides under a claim that lapsed, named by that
//     release's comment intent on the event and by the message intent a Retry of this build in
//     steer committed over it, opened 10 minutes ago, and opened 73 hours ago, past the window in
//     which any build sends it;
//   - that release's mirror of a reply whose comment.created names no intent, its attempt 2 a
//     message attempt of a Retry of this build, mirrored to the comment side and named there by
//     that release's comment intent;
//   - a reply whose mirrored attempt 2 a comment Retry of an older build took, under the mention's
//     one key, its comment intent on the event beside the message intent of the same attempt, which
//     the copy decision reads;
//   - a reply whose own intent of attempt 1 waits behind a newer pending intent of its key that
//     both builds' intents of attempt 2 leave to that release;
//   - the same with a failed attempt before the two: the copy carries that attempt's key, so a
//     session that holds the mention drops it.
//
// The role rows mention the role later-held, which starts held by s-held, in place of
// s-paired, and s-held claims T-1, so the event's claimant copy is bound for s-held and its route
// copy for s-paired:
//   - the carried post's own edit, its attempt of the role pending and naming no session;
//   - that release's mirror of a reply whose comment.created names no intent, its role attempt a
//     pair naming no session;
//   - the carried post's edit whose role attempt records s-held while the role moves to s-paired;
//   - the carried post's edit whose unpinned role claim names a lapsed holder.
//
// The three last rows are of an attempt that release delivered before the outbox read the event: the
// paired reply's sent, the same queued, and the carried post's edit sent to the role's holder. That
// session has the comment, so it gets no copy.
//
// In each, the outbox publishes the event and sends the session a pending attempt is bound for one
// copy of it, sends the route copy of a role row to s-paired, and the post's rows on both sides, its
// intents and attempts among them, read as they did. Once SQL
// fails the attempt, a further pass sends no second copy.
func TestALaterReleasesAttemptEndsNoSessionsCopy(t *testing.T) {
	t.Parallel()
	pairedOpened := func(opened time.Duration) func(*testing.T, *store.Store, *relayRig, string, string) (string, int64) {
		return func(t *testing.T, db *store.Store, rig *relayRig, thread, session string) (string, int64) {
			return seedLaterPairedReply(t, db, rig, thread, session, opened)
		}
	}
	for _, row := range []struct {
		name      string
		seed      func(*testing.T, *store.Store, *relayRig, string, string) (string, int64)
		role      bool
		lapsed    bool
		failed    bool
		delivered string
	}{
		{name: "a paired attempt opened 10 minutes ago", seed: pairedOpened(10 * time.Minute)},
		{name: "a paired attempt opened 73 hours ago", seed: pairedOpened(73 * time.Hour)},
		{name: "an answer, which has a comment.answered and no comment.created", seed: seedLaterPairedAnswer},
		{name: "a mirror whose comment.created names no intent, its attempt 2 a pair", seed: seedLaterMirroredPair},
		{name: "a pair a comment Retry of an older build made over the mirror of attempt 2", seed: seedLaterRetriedOverItsMirror},
		{name: "an intent of attempt 1 held behind a newer pair of its key", seed: seedLaterHeldBehindAPair},
		{name: "an intent of attempt 2 held behind a newer pair, attempt 1 failed", seed: seedLaterHeldBehindAPairPastAFailure, failed: true},
		{name: "the carried post's edit mentioning a role, its attempt naming no session", seed: seedLaterRoleEdit, role: true},
		{name: "a mirror whose comment.created names no intent, its role attempt a pair", seed: seedLaterRolePair, role: true},
		{name: "the carried post's edit mentioning a role, its attempt naming its session", seed: func(t *testing.T, db *store.Store, rig *relayRig, thread, role string) (string, int64) {
			post, event := seedLaterRoleEdit(t, db, rig, thread, role)
			laterExec(t, db, "the session on the role attempt", `update comment_deliveries set session_id = $2 where comment_id = $1 and target like 'role:%'`, post, laterHeld)
			rig.listener.moveRole(role, laterPaired)
			return post, event
		}, role: true},
		{name: "a carried edit whose unpinned role claim still names a lapsed holder", seed: seedLaterRoleEdit, role: true, lapsed: true},
		{name: "a paired attempt that release sent", seed: pairedOpened(10 * time.Minute), delivered: model.DeliveryStateSent},
		{name: "a paired attempt that release queued", seed: pairedOpened(10 * time.Minute), delivered: model.DeliveryStateQueued},
		{name: "the carried post's edit mentioning a role, its attempt sent to the holder", seed: seedLaterRoleEdit, role: true, delivered: model.DeliveryStateSent},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			bound, mentioned, holders := laterPaired, laterPaired, map[string]string(nil)
			if row.role {
				bound, mentioned, holders = laterHeld, laterHeldRole, map[string]string{laterHeldRole: laterHeld}
			}
			rig := newRelayRig(t, newStandInListener(t, map[string]string{laterPaired: answersStored}, holders))
			db := rig.database
			laterExec(t, db, "the drop of comments_one_owner_or_session", `alter table comments drop constraint comments_one_owner_or_session`)
			laterExec(t, db, "T-1's route to s-paired",
				`update issues set route = $2 where key = $1`, relayIssue, "session:"+laterPaired)
			if row.role {
				claimIssue(t, db, relayIssue, model.Actor{Kind: "session", ID: laterHeld})
			}
			thread := seedLaterCarriedRows(t, db, "s-carried, a message the later release carried, which the reply answers.", laterCarried)
			post, event := row.seed(t, db, rig, thread, mentioned)
			posts, events := []string{post}, []int64{event}
			if row.lapsed {
				legacyPost, legacyEvent := seedLaterRolePair(t, db, rig, thread, mentioned)
				posts = append(posts, legacyPost)
				events = append(events, legacyEvent)
			}
			wantCopies := 1
			if row.delivered != "" {
				wantCopies = 0
				laterExec(t, db, "the later release's delivery of its attempt", `
					update comment_deliveries set state = $2, session_id = $3, envelope_id = 'later-envelope', claimed_at = null
					where comment_id = $1 and state = 'pending'
				`, post, row.delivered, bound)
				laterExec(t, db, "the settled intents of that attempt", `
					update delivery_intents set state = $2, settled_at = now() where post_id = $1 and state = 'pending'
				`, post, row.delivered)
			}
			sides := slices.Concat(storetest.PostCommentSideReads, storetest.PostMessageSideReads)
			before := storetest.LaterReleaseRows(t, db, posts, sides...)

			publisher := &laterRolePublisher{lanePublisher: rig.published}
			deps := rig.deps(t)
			deps.Publisher = publisher
			if row.lapsed {
				holder := roleClaimStub{
					holder: bound, seenAgo: 2 * roleresolution.GoneHorizon, windows: roleresolution.Windows{Now: roleRigNow},
				}
				deps.RoleClaims, deps.Sessions = holder, holder
				resolved, err := roleresolution.ResolveHolder(context.Background(), deps.RoleClaims, deps.Sessions, mentioned)
				if err != nil {
					t.Fatal(err)
				}
				if resolved.State != roleresolution.Lapsed || resolved.Holder != bound {
					t.Fatalf("the role resolved to state %q and holder %q, want lapsed with holder %q", resolved.State, resolved.Holder, bound)
				}
			}
			stop, atRest := runResting(t, New(deps), clocktest.New(time.Time{}))
			t.Cleanup(stop)
			atRest("the holder resting once it read the post's event")
			for _, ev := range events {
				if publishedAt(t, db, ev) == nil {
					t.Errorf("the post's event %d is unpublished with the holder at rest, want it published: a copy of it "+
						"waits on the later release's attempt", ev)
				}
				if count := publisher.copies(contracts.LegacyAgentSubject(bound), ev); count != wantCopies {
					t.Errorf("the post's event %d went to %s's subject %d times, the session the later release's attempt is bound for, "+
						"want %d: one while that attempt can still fail, none once it was delivered", ev, bound, count, wantCopies)
				}
				if row.failed {
					want := []string{contracts.AgentSendDedupeKey(bound, model.CommentMentionIdempotencyKey(post, "session:"+bound, "steer", 1))}
					if keys := publisher.copyKeys(contracts.LegacyAgentSubject(bound), ev); !slices.Equal(keys, want) {
						t.Errorf("the copy of the post's event %d to %s carries the keys %q, want the failed attempt's, %q", ev, bound, keys, want)
					}
				}
				if row.role {
					if count := publisher.copies(contracts.LegacyAgentSubject(laterPaired), ev); count != 1 {
						t.Errorf("the post's event %d reached %s's subject %d times, which T-1's route names and which holds "+
							"no role, want exactly one route copy", ev, laterPaired, count)
					}
				}
			}
			if sends := rig.listener.allSends(); len(sends) != 0 {
				t.Errorf("listener took relay sends %+v, want none", sends)
			}
			if after := storetest.LaterReleaseRows(t, db, posts, sides...); !maps.Equal(after, before) {
				t.Errorf("the post's rows changed while the outbox published its event:\n%s", storetest.LaterReleaseDiff(before, after))
			}
			laterExec(t, db, "the failure of the later release's attempts", `
				update comment_deliveries set state = 'failed', error = 'the later release could not send it'
				where comment_id = any($1::uuid[]) and state = 'pending'
			`, posts)
			further := holding(t, deps)
			further.scan(context.Background(), unfenced{})
			for _, ev := range events {
				if count := publisher.copies(contracts.LegacyAgentSubject(bound), ev); count != wantCopies {
					t.Errorf("after a further pass, %s has %d copies of the post's event %d, want the %d it was handed", bound, count, ev, wantCopies)
				}
			}
		})
	}
}

type laterExpiryPass struct {
	waits    int64
	queued   []uint32
	recorded uint64
}

func requireLaterRoleExpiriesPassed(t *testing.T, db *store.Store, expiries laterRoleExpiries) {
	t.Helper()
	ends := keptDeliveryEnds(t, db)
	if !maps.Equal(ends, expiries.ends) {
		t.Errorf("the recorded ends of kept deliveries are %+v, want the end of each copy whose notice the pass read, %+v", ends, expiries.ends)
	}
	if told := laterString(t, db, "the carried role posts that a comment calls undelivered", `
		select coalesce(string_agg(id, ', '), 'none') from unnest($1::text[]) id
		where exists (select 1 from comments where author ->> 'kind' = 'system' and body like '%' || id || '%')
	`, expiries.carried); told != "none" {
		t.Errorf("a comment calls the carried posts %s undelivered, want none: the later release settles them", told)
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
	if _, err := deleteKeptDeliveryExpiries(context.Background(), db.Pool, holder); err != nil {
		t.Fatalf("prune the recorded ends of kept deliveries: %v", err)
	}
	want := maps.Clone(expiries.ends)
	maps.DeleteFunc(want, func(_ string, end keptDeliveryExpiryRow) bool { return !slices.Contains(expiries.carried, end.post) })
	ends := keptDeliveryEnds(t, db)
	if !maps.Equal(ends, want) {
		t.Errorf("the ends of kept deliveries past their retention after the prune are %+v, want only the carried posts', %+v", ends, want)
	}
}

func laterPostRows(t *testing.T, db *store.Store, posts, tables []string, reads ...string) map[string]string {
	t.Helper()
	sides := storetest.LaterReleaseRows(t, db, posts, slices.Concat(storetest.PostCommentSideReads, storetest.PostMessageSideReads)...)
	rows := map[string]string{}
	for _, table := range tables {
		held, ok := sides[table]
		if !ok {
			t.Fatalf("no read of a post's comment side or message side answers %q, a table these rows name", table)
		}
		rows[table] = held
	}
	maps.Copy(rows, storetest.LaterReleaseRows(t, db, posts, reads...))
	return rows
}

var (
	laterRowReads      = slices.Concat(storetest.PostCommentSideReads, storetest.PostMessageSideReads)
	laterMirroredReads = []string{
		`select 'mirrored comment attempt', coalesce(string_agg(to_jsonb(r)::text, E'\n' order by r.comment_id), '')
		 from comment_deliveries r where r.comment_id = any($1::uuid[]) and r.attempt = 2`,
		`select 'its comment intents', count(*)::text from delivery_intents r
		 where r.post_kind = 'comment' and r.post_id = any($1::uuid[]) and r.attempt = 2`,
		`select 'its comment receipts', count(*)::text from events
		 where type = 'comment.delivery' and payload ->> 'comment_id' = any($1::text[]) and payload ->> 'attempt' = '2'`,
	}
	laterPostTables      = []string{"comments", "comment_mentions", "messages"}
	laterMovedTables     = []string{"comments", "comment_mentions", "comment_deliveries", "comment receipts", "messages"}
	laterFirstMirrorRead = `select 'mirrored comment attempt 1', coalesce(string_agg(to_jsonb(r)::text, E'\n' order by r.comment_id), '')
		 from comment_deliveries r where r.comment_id = any($1::uuid[]) and r.attempt = 1`
	laterMirrorsReads   = slices.Concat(laterMirroredReads, []string{laterFirstMirrorRead})
	laterSentMirrorRead = `select 'its message attempt 1', coalesce(string_agg(to_jsonb(r)::text, E'\n' order by r.message_id), '')
		 from message_deliveries r where r.message_id = any($1::uuid[]) and r.attempt = 1`
	laterReplyReads = []string{laterSentMirrorRead}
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
