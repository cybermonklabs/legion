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
	laterNextPassRead    = "then now() else d.next_attempt_at"
	laterDueReadMark     = "false as past_bound"
	laterRenewalMark     = "upd_intents as ("
	laterRelayLockedRead = "d.requested_by, d.claimed_at + "
	laterAgedClaim       = 3 * intentClaimRenewEvery
)

var laterAuthor = model.Actor{Kind: "user", ID: "alice"}

var laterPassRead = []string{"from delivery_intents newer", "union all"}

var laterPlanSizes = []int{1000, 16000}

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
		laterExec(t, db, "the drop of comments_one_owner", `alter table comments drop constraint comments_one_owner`)
		seedLaterDirectPost(t, db)
		thread := seedLaterCarriedRows(t, db, "s-carried, a message the later release carried, which the replies answer.", laterCarried)
		seedLaterRetriedByBoth(t, db, rig, thread, laterRolled,
			"s-rolled, a reply in the moved thread both builds retried before a rollback.", model.IntentPostComment)
		seedLaterNamedMessageAttempts(t, db, 1)
		passedOver := model.IntentPassedOverSQL(false, "d")
		var skipped, eligible, others, unnamed int
		if err := db.Pool.QueryRow(ctx, `
			select count(*) filter (where `+passedOver+`),
			       count(*) filter (where `+passedOver+` and `+intentPassEligibleSQL+`),
			       count(*) filter (where not `+passedOver+`),
			       (select count(*) from message_deliveries m
			        where m.state = 'pending' and m.claimed_at < now() - `+model.DeliveryClaimLapseInterval+`
			          and not exists (select 1 from delivery_intents i
			                          where i.post_kind in ('message', 'broadcast') and i.post_id = m.message_id
			                            and i.attempt = m.attempt))
			from delivery_intents d where d.state = 'pending' and d.next_attempt_at > now()
		`).Scan(&skipped, &eligible, &others, &unnamed); err != nil {
			t.Fatalf("read the pending intents waiting out a back-off: %v", err)
		}
		if skipped != 4 || eligible != skipped || others != 0 || unnamed != 1 {
			t.Fatalf("%d intents that the pass leaves alone wait out a back-off, %d of them ones it could otherwise take, beside "+
				"%d that it takes, and %d pending message attempts under a lapsed claim have no message intent, want the direct "+
				"post's two, the comment intent of the pair and the comment intent of the message attempt that no message "+
				"intent names, none that it takes, and that one message attempt", skipped, eligible, others, unnamed)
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
	edited := seedLaterCarriedRows(t, db, "s-carried, a message the later release carried, then edited.", laterCarried)
	edit := seedLaterEdit(t, db, rig, edited)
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
	pairedComments := map[string]model.DeliveryIntent{}
	for name, post := range map[string]string{
		"the attempt that both builds retried":                   takenOver,
		"the attempt that both builds retried before a rollback": rolled,
	} {
		for _, read := range intentsOfPost(t, db, post) {
			if read.PostKind == model.IntentPostComment {
				pairedComments[name] = read
			} else {
				intents[name] = read
			}
		}
	}
	for _, read := range intentsOfPost(t, db, edited) {
		intents["the mention that the edit gave the carried message"] = read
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

	laterPosts := append([]string{direct.post, direct.abandonedPost, carried, claimFree, retried, cast, owedCopy}, named...)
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
	expiry := testwait.Until(t, "the expiry pass to read past the notices of the later release's carried role posts, "+
		"to queue behind "+laterOwnedIssue+"'s owner lock, or to end short of them", func() (laterExpiryPass, bool) {
		queued, err := storetest.QueuedAmong(ctx, ownerLock, ownerLockAsks.backends())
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
	if adoption, _, err := outbox.adoptOldBuildAttempts(ctx, unfenced{}); err != nil || adoption.took > 0 {
		t.Errorf("an adoption pass once both claims of the reply's attempt 2 and its opening lapsed took %d attempts "+
			"(error %v), want none", adoption.took, err)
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
	if topic := contracts.LegacyDispatchIssueSubject(relayIssue, "comment.edited"); !rig.published.tookOn(topic, edit) {
		t.Errorf("the carried post's edit %d reached no copy on %s", edit, topic)
	}
	if rig.published.tookOn(contracts.LegacyAgentSubject(laterEdited), edit) {
		t.Errorf("the carried post's edit %d went to %s's subject, which T-1's route names, want no copy there: its mention "+
			"reached that session", edit, laterEdited)
	}
	var destinations []string
	if err := db.Pool.QueryRow(ctx, `select published_destinations from events where id = $1`, edit).Scan(&destinations); err != nil {
		t.Fatalf("read where the edit %d went: %v", edit, err)
	}
	if !slices.ContainsFunc(destinations, func(destination string) bool { return strings.HasPrefix(destination, intentSubjectPrefix) }) {
		t.Errorf("the edit %d went to %v, want its mention's intent relayed among them", edit, destinations)
	}
	replyEvent := eventOfPost(t, db, "comment.created", reply)
	replyPublished := publishedAt(t, db, replyEvent)
	replyFallbacks := storetest.LaterReleaseRows(t, db, []string{reply}, storetest.PostFallbackCopiesRead)["fallback copies"]
	if replyPublished == nil || replyFallbacks != "0" {
		t.Errorf("the reply's comment.created %d is published at %v with the holder at rest, the outbox holding %s "+
			"fallback copies of the reply, want it published with none: the copy s-replied's follow of the thread "+
			"gives it waits, or is kept as a fallback once its wait ends", replyEvent, replyPublished, replyFallbacks)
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
	for name, paired := range pairedComments {
		if relayed := relays.of(paired.ID); len(relayed) != 0 {
			t.Errorf("the comment intent of %s was relayed %+v, want it left alone while its message intent sends", name, relayed)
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
		t.Errorf("the reply's comment, mention, message or fallback copies, or the message side the later release "+
			"mirrored of its attempt 1, changed:\n%s", storetest.LaterReleaseDiff(replyBefore, after))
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
	if _, err := pruneDeliveryRecords(context.Background(), db, holder); err != nil {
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
	laterPostTables      = []string{"comments", "comment_mentions", "messages"}
	laterMovedTables     = []string{"comments", "comment_mentions", "comment_deliveries", "comment receipts", "messages"}
	laterFirstMirrorRead = `select 'mirrored comment attempt 1', coalesce(string_agg(to_jsonb(r)::text, E'\n' order by r.comment_id), '')
		 from comment_deliveries r where r.comment_id = any($1::uuid[]) and r.attempt = 1`
	laterMirrorsReads   = slices.Concat(laterMirroredReads, []string{laterFirstMirrorRead})
	laterSentMirrorRead = `select 'its message attempt 1', coalesce(string_agg(to_jsonb(r)::text, E'\n' order by r.message_id), '')
		 from message_deliveries r where r.message_id = any($1::uuid[]) and r.attempt = 1`
	laterReplyReads = []string{laterSentMirrorRead, storetest.PostFallbackCopiesRead}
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
