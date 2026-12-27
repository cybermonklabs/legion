package outbox

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCompatibleEditMentionAdoptionKeepsThePendingTarget(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	const original = "s-original"
	const added = "s-added"
	const addedTarget = "session:" + added
	listener := newStandInListener(t, map[string]string{original: answersStored, added: answersOutage}, nil)
	rig := newRelayRig(t, listener)
	post := createdID(t, "the issue message before the mapping migration", dispatchAs(t, rig.handler, http.MethodPost,
		"/api/v1/issues/"+relayIssue+"/messages", map[string]any{
			"body": "The message before the move.", "target": "session:" + original, "delivery": "steer",
		}))
	originalIntent := requireCommittedIntents(t, rig.database, post, 1)[0]
	box := holding(t, rig.deps(t))
	box.scan(ctx, unfenced{})
	if got := intentByID(t, rig.database, originalIntent.ID); got.State != model.IntentSent {
		t.Fatalf("the original message before migration has intent %+v, want sent", got)
	}
	if got := listener.sendsUnder(post + ":steer"); len(got) != 1 || got[0].session != original || got[0].answered != sendStored {
		t.Fatalf("the original message's sends = %v, want one stored send to %s", got, original)
	}
	originalLane := listener.lanes.of(original)

	storetest.InstallRelease1Mapping(t, rig.database)
	storetest.ArmRelease1Mapping(t, rig.database)
	storetest.CarryRelease1Posts(t, rig.database, post)
	var form string
	var createdEvents int
	if err := rig.database.Pool.QueryRow(ctx, `
		select send_key_form, (select count(*) from events where type = 'comment.created' and payload->>'id' = $1::text)
		from comments where id = $1::text::uuid
	`, post).Scan(&form, &createdEvents); err != nil {
		t.Fatalf("read the carried message's form and creation events: %v", err)
	}
	if form != "message" || createdEvents != 0 {
		t.Fatalf("the carried message has form %q and %d comment.created events, want message and none", form, createdEvents)
	}
	response := dispatchAs(t, rig.handler, http.MethodPatch, "/api/v1/comments/"+post, map[string]any{
		"body": "The edited message for [T](dispatch://agent/" + added + ").",
	})
	if response.Code != http.StatusOK {
		t.Fatalf("the person's comment edit answered %d %s, want 200", response.Code, response.Body.String())
	}
	intents := intentsOfPost(t, rig.database, post)
	var mention model.DeliveryIntent
	for _, intent := range intents {
		if intent.PostKind == model.IntentPostComment && intent.Target == addedTarget {
			mention = intent
		}
	}
	if mention.ID == "" || mention.Attempt != 1 || mention.EventID == nil {
		t.Fatalf("the edit committed intents %+v, want T's original comment intent, local attempt 1, on the edit", intents)
	}
	box.scan(ctx, unfenced{})
	tried := intentByID(t, rig.database, mention.ID)
	if tried.State != model.IntentPending || tried.AttemptCount != 1 || tried.LastError == nil || tried.NextAttemptAt == nil {
		t.Errorf("T's temporarily refused intent = %+v, want one failed try and a pending retry with back-off", tried)
	}
	if sends := listener.allSends(); len(sends) != 2 || sends[1].session != added || sends[1].answered != sendOutage {
		t.Errorf("sends before adoption = %v, want S's send followed by T's retryable refusal", sends)
	}
	var physical int
	if err := rig.database.Pool.QueryRow(ctx, `
		select m.attempt from message_deliveries m
		join comment_deliveries c on c.comment_id = m.message_id
		  and c.target = m.comment_target and c.attempt = m.comment_attempt and c.post_attempt = m.attempt
		where m.message_id = $1 and c.target = $2 and c.attempt = 1 and m.state = 'pending' and c.state = 'pending'
	`, post, addedTarget).Scan(&physical); err != nil {
		t.Fatalf("read T's pending attempt and immutable witness on both sides: %v", err)
	}
	if physical != 2 {
		t.Fatalf("T's local attempt 1 maps to message attempt %d, want 2 after S's original attempt", physical)
	}
	if err := pgx.BeginFunc(ctx, rig.database.Pool, func(tx pgx.Tx) error {
		if err := rig.broker.LockOwners(ctx, tx, model.Event{IssueKey: new(relayIssue)}); err != nil {
			return err
		}
		if _, err := store.EnterPostAttemptWrite(ctx, tx, []string{post}); err != nil {
			return err
		}
		for _, side := range []struct {
			table, where string
		}{
			{"comment_deliveries", "comment_id = $1 and target = $2 and attempt = 1"},
			{"message_deliveries", "message_id = $1 and comment_target = $2 and comment_attempt = 1"},
		} {
			changed, err := tx.Exec(ctx, `update `+side.table+`
				set created_at = now() - `+model.DeliveryClaimLapseInterval+` - interval '1 second',
				    claimed_at = now() - `+model.DeliveryClaimLapseInterval+` - interval '1 second'
				where `+side.where+` and state = 'pending'`, post, addedTarget)
			if err != nil {
				return err
			}
			if changed.RowsAffected() != 1 {
				t.Errorf("aged %d %s rows, want T's one pending row", changed.RowsAffected(), side.table)
			}
		}
		_, err := tx.Exec(ctx, `update delivery_intents
			set next_attempt_at = now() + interval '1 hour', claimed_at = null where id = $1`, mention.ID)
		return err
	}); err != nil {
		t.Fatalf("age only T's pending pair and park its original intent: %v", err)
	}
	before := storetest.LaterReleaseRows(t, rig.database, []string{post},
		storetest.PostCommentSideReads[2], storetest.PostMessageSideReads[1], storetest.PostMessageSideReads[2])
	messageIntents := slices.DeleteFunc(slices.Clone(intentsOfPost(t, rig.database, post)), func(intent model.DeliveryIntent) bool {
		return intent.PostKind == model.IntentPostComment
	})
	sendsBefore := listener.allSends()
	adopted, lost, err := box.adoptOldBuildAttempts(ctx, unfenced{})
	if err != nil || lost {
		t.Fatalf("adopt T's aged mirror: lost=%t error=%v", lost, err)
	}
	if got := slices.DeleteFunc(intentsOfPost(t, rig.database, post), func(intent model.DeliveryIntent) bool {
		return intent.PostKind == model.IntentPostComment
	}); len(got) != len(messageIntents) {
		t.Errorf("adoption wrote message/broadcast intents %+v, want only the original %+v", got, messageIntents)
	}
	if adopted.took != 0 {
		t.Errorf("adoption took %d attempts, want none: T already has its original comment intent", adopted.took)
	}
	if _, failed, fenced, _ := box.relayDueIntents(ctx, unfenced{}, false); failed || fenced {
		t.Fatalf("relay after adoption: failed=%t fenced=%t", failed, fenced)
	}
	if sends := listener.allSends(); !slices.Equal(sends, sendsBefore) {
		t.Errorf("adoption caused extra listener sends: before %v, after %v", sendsBefore, sends)
	}
	if got := listener.lanes.of(original); !slices.Equal(got, originalLane) {
		t.Errorf("S's lane after adoption = %+v, want its original lane %+v", got, originalLane)
	}
	if after := storetest.LaterReleaseRows(t, rig.database, []string{post},
		storetest.PostCommentSideReads[2], storetest.PostMessageSideReads[1], storetest.PostMessageSideReads[2]); !maps.Equal(before, after) {
		t.Errorf("adoption changed T's pending pair or original intent:\n%s", storetest.LaterReleaseDiff(before, after))
	}
	if due := box.nextIntentPass(ctx, false, time.Time{}); due.adopting || due.relaying {
		t.Errorf("next pass = %+v, want none: the edit's event is not published, so its batch retries T's mention", due)
	}
	listener.answer(added, answersStored)
	dueIntent(t, rig.database, mention.ID)
	box.scan(ctx, unfenced{})
	if _, failed, fenced, _ := box.relayDueIntents(ctx, unfenced{}, false); failed || fenced {
		t.Fatalf("relay T's recovered listener: failed=%t fenced=%t", failed, fenced)
	}
	if got := intentByID(t, rig.database, mention.ID); got.State != model.IntentSent {
		t.Fatalf("T's original intent after recovery = %+v, want sent", got)
	}
	if row := commentAttempt(t, rig.database, post, addedTarget, 1); row.state != model.DeliveryStateSent {
		t.Errorf("T's local attempt = %+v, want sent", row)
	}
	if row := messageAttempt(t, rig.database, post, physical); row.state != model.DeliveryStateSent {
		t.Errorf("T's message twin = %+v, want sent", row)
	}
	stored := slices.DeleteFunc(listener.allSends(), func(send standInSend) bool {
		return send.session != added || send.answered != sendStored
	})
	if len(stored) != 1 || stored[0].attempt != 1 {
		t.Errorf("T's stored sends = %v, want its edit once under comment-local attempt 1", stored)
	}
	if got := listener.lanes.of(original); !slices.Equal(got, originalLane) {
		t.Errorf("S's lane after T's recovery = %+v, want no extra hand-on after %+v", got, originalLane)
	}
	if got := commentReceipts(t, rig.database, post, addedTarget, 1); got != 1 {
		t.Errorf("T's comment.delivery receipts = %d, want one", got)
	}
	if len(stored) == 1 {
		var frame struct {
			Event struct {
				ID   int64  `json:"id"`
				Seq  int64  `json:"seq"`
				Type string `json:"type"`
			} `json:"event"`
			Delivery contracts.DispatchCommentDelivery `json:"delivery"`
		}
		if err := json.Unmarshal([]byte(stored[0].frame), &frame); err != nil {
			t.Fatalf("decode T's delivered frame: %v", err)
		}
		if frame.Event.Type != "comment.created" || frame.Event.ID != 0 || frame.Event.Seq != 0 {
			t.Errorf("T's frame event = %+v, want an unstored comment.created event", frame.Event)
		}
		if frame.Delivery.CommentID != post || frame.Delivery.Target != addedTarget || frame.Delivery.Attempt != 1 ||
			frame.Delivery.EventKey != fmt.Sprintf("dispatch-%d", *mention.EventID) || frame.Delivery.EventID == "" {
			t.Errorf("T's delivery part = %+v, want its comment address and the edit's event key", frame.Delivery)
		}
	}
	if _, failed, fenced, _ := box.relayDueIntents(ctx, unfenced{}, true); failed || fenced {
		t.Fatalf("later relay/adoption pass: failed=%t fenced=%t", failed, fenced)
	}
	if got := len(listener.allSends()); got != len(sendsBefore)+1 {
		t.Errorf("later pass left %d listener calls, want only one recovery send after %d earlier calls", got, len(sendsBefore))
	}
}

const (
	claimantTarget = "session:" + compatibleClaimant
	mentionOfS     = "Now for [S](dispatch://agent/" + compatibleClaimant + ")."
)

var (
	unheldRole       = legionclaim.RoleToken("t", relayIssue, "reviewer")
	mentionOfTheRole = "Now for [the reviewer](dispatch://role/" + unheldRole + ")."
)

func untargeted(body string) map[string]any { return map[string]any{"body": body} }

func toS(body string) map[string]any {
	return map[string]any{"body": body, "target": claimantTarget, "delivery": "steer"}
}

func TestCompatibleEditMentionIsSentInPlaceOfItsCopy(t *testing.T) {
	t.Parallel()
	rig := newCompatibleRig(t, map[string]string{compatibleClaimant: answersStored}, nil)
	post := rig.moved(t, untargeted("The message before the move."))[0]
	before := len(rig.listener.lanes.of(compatibleClaimant))
	edit := rig.edit(t, post, mentionOfS)
	rig.scan(t)
	rig.scan(t)

	intent := rig.intent(t, model.IntentPostComment, post, claimantTarget, 1)
	if intent.State != model.IntentSent {
		t.Errorf("the mention's intent = %+v, want sent", intent)
	}
	if got, want := rig.handedSince(compatibleClaimant, before), []string{sendOf(intent.DedupeID)}; !slices.Equal(got, want) {
		t.Errorf("S was handed %v after the edit, want the mention alone, %v", got, want)
	}
	sends := rig.listener.sendsUnder(intent.DedupeID)
	if len(sends) != 1 {
		t.Fatalf("the listener took %v, want the mention once", sends)
	}
	rig.requireMarkedFrame(t, sends[0], wantedMark{post: post, target: claimantTarget, mode: "steer", attempt: 1, firstEvent: edit})
	comment, message := rig.sides(t, post, claimantTarget, 1)
	if want := (compatibleAttempt{state: model.DeliveryStateSent}); comment != want || message != want {
		t.Errorf("the attempt reads %+v on the comment and %+v on the message, want sent on both", comment, message)
	}
	if got := commentReceipts(t, rig.database, post, claimantTarget, 1); got != 1 {
		t.Errorf("the mention has %d comment.delivery receipts, want one", got)
	}
}

func TestCompatibleSessionsEditOfItsAnswerSendsTheMention(t *testing.T) {
	t.Parallel()
	const answerer = "s-answerer"
	rig := newCompatibleRig(t, map[string]string{compatibleClaimant: answersStored, answerer: answersStored}, nil)
	asked := rig.moved(t, map[string]any{"body": "Is the release ready?", "target": "session:" + answerer, "delivery": "steer"})[0]
	post := createdID(t, "the session's answer", rig.asSession(t, answerer, http.MethodPost, "/api/v1/comments/"+asked+"/reply",
		map[string]any{"attempt": 1, "body": "It is."}))
	eventOfPost(t, rig.database, "comment.answered", post)
	rig.scan(t)
	before := len(rig.listener.lanes.of(compatibleClaimant))
	edit := rig.edited(t, post, rig.asSession(t, answerer, http.MethodPatch, "/api/v1/comments/"+post, map[string]any{"body": mentionOfS}))
	rig.scan(t)
	rig.scan(t)

	intent := rig.intent(t, model.IntentPostComment, post, claimantTarget, 1)
	if got, want := rig.handedSince(compatibleClaimant, before), []string{sendOf(intent.DedupeID)}; !slices.Equal(got, want) {
		t.Fatalf("S was handed %v after the session's edit, want the mention alone, %v", got, want)
	}
	rig.requireMarkedFrame(t, rig.listener.sendsUnder(intent.DedupeID)[0],
		wantedMark{post: post, target: claimantTarget, mode: "steer", attempt: 1, firstEvent: edit})
	comment, message := rig.sides(t, post, claimantTarget, 1)
	if want := (compatibleAttempt{state: model.DeliveryStateSent}); intent.State != model.IntentSent || comment != want || message != want {
		t.Errorf("the intent reads %s and the attempt %+v on the comment and %+v on the message, want all sent", intent.State, comment, message)
	}
}

func TestCompatibleEditMentionRefusedLeavesTheCopiesInOrder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, body, target string
		holders            map[string]string
	}{
		{name: "S by its session", body: mentionOfS, target: claimantTarget},
		{name: "S by the role it holds", body: mentionOfTheRole, target: "role:" + unheldRole,
			holders: map[string]string{unheldRole: compatibleClaimant}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCompatibleRig(t, map[string]string{compatibleClaimant: answersStored}, row.holders)
			post := rig.moved(t, untargeted("The message before the move."))[0]
			before := len(rig.listener.lanes.of(compatibleClaimant))
			first := rig.edit(t, post, row.body)
			intent := rig.intent(t, model.IntentPostComment, post, row.target, 1)
			release := rig.listener.hold(t, intent.DedupeID)
			ctx := testwait.Context(t)
			rig.published.setNote(func(string, contracts.Envelope) string {
				var state string
				if err := rig.database.Pool.QueryRow(t.Context(), `
					select state from comment_deliveries where comment_id = $1 and target = $2
				`, post, row.target).Scan(&state); err != nil {
					return "unread: " + err.Error()
				}
				return state
			})
			scanned := make(chan struct{}, 1)
			go func() {
				rig.box.scan(ctx, unfenced{})
				scanned <- struct{}{}
			}()
			testwait.UntilBeforeAnswer(t, "the mention reached the listener", "the scan", scanned, func() ([]standInSend, bool) {
				sends := rig.listener.sendsUnder(intent.DedupeID)
				return sends, len(sends) == 1 && sends[0].answered == sendHeld
			})
			second := rig.edit(t, post, row.body+" Corrected.")
			beside := createdID(t, "a comment on a document", dispatchAs(t, rig.handler, http.MethodPost,
				"/api/v1/artifacts/"+projectDocument(t, rig.relayRig)+"/comments", untargeted("A comment beside the issue.")))
			rig.box.signal()
			waitFor(t, "a batch beside the held mention to publish the document's comment", func() bool {
				return publishedAt(t, rig.database, eventOfPost(t, rig.database, "comment.created", beside)) != nil
			})
			if got := rig.handedSince(compatibleClaimant, before); len(got) != 0 {
				t.Errorf("S was handed %v while its mention was pending, want nothing", got)
			}
			rig.listener.answer(compatibleClaimant, answersModeRefused)
			release()
			testwait.Receive(t, "the scan that sent the mention", scanned)
			// A copy that waited for the mention is due later than this test scans, and a late copy is no lost one.
			rig.dueEvent(t, first)
			rig.dueEvent(t, second)
			rig.scan(t)
			rig.scan(t)

			if got := rig.intent(t, model.IntentPostComment, post, row.target, 1); got.State != model.IntentFailed {
				t.Errorf("the refused mention's intent = %+v, want failed", got)
			}
			for _, copied := range rig.listener.lanes.of(compatibleClaimant)[before:] {
				if copied.note != model.DeliveryStateFailed {
					t.Errorf("S was handed %s while its mention read %q, want each copy after the refusal", copied.what, copied.note)
				}
			}
			want := []string{envelopeKey(first), envelopeKey(second)}
			if got := rig.handedSince(compatibleClaimant, before); !slices.Equal(got, want) {
				t.Fatalf("S was handed %v, want each edit's copy once and in order, %v", got, want)
			}
			if sends, listed := copySends(t, rig.copyTo(t, compatibleClaimant, first)); !listed || len(sends) != 0 {
				t.Errorf("the first edit's copy names %+v (listed %t), want an empty list: nothing of the refused send was stored", sends, listed)
			}
			if sends, listed := copySends(t, rig.copyTo(t, compatibleClaimant, second)); listed {
				t.Errorf("the second edit's copy names %+v, want no list: that edit gave no mention", sends)
			}
		})
	}
}

func TestCompatibleRoleMentionOfAnEditLeavesTheClaimantItsCopy(t *testing.T) {
	t.Parallel()
	const taker = "s-taker"
	for _, row := range []struct {
		name           string
		change         func(*standInListener)
		state, session string
		taken          bool
	}{
		{name: "refused before its attempt names a session", state: model.DeliveryStateFailed, session: sqlNull,
			change: func(l *standInListener) { l.refuseRoleLookup(unheldRole) }},
		{name: "sent to the session that took the role after the edit", state: model.DeliveryStateSent, session: taker, taken: true,
			change: func(l *standInListener) { l.moveRole(unheldRole, taker) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCompatibleRig(t, map[string]string{compatibleClaimant: answersStored, taker: answersStored},
				map[string]string{unheldRole: compatibleClaimant})
			post := rig.moved(t, untargeted("The message before the move."))[0]
			before := len(rig.listener.lanes.of(compatibleClaimant))
			edit := rig.edit(t, post, mentionOfTheRole)
			row.change(rig.listener)
			rig.scan(t)
			// A copy that waited for T's mention is late, not lost.
			rig.dueEvent(t, edit)
			rig.scan(t)

			attempt := commentAttempt(t, rig.database, post, "role:"+unheldRole, 1)
			if attempt.state != row.state || columnText(attempt.sessionID) != row.session {
				t.Errorf("the mention's attempt reads %s at the session %s, want %s at %s",
					attempt.state, columnText(attempt.sessionID), row.state, row.session)
			}
			var taken []string
			if row.taken {
				taken = []string{sendOf(rig.intent(t, model.IntentPostComment, post, "role:"+unheldRole, 1).DedupeID)}
			}
			if got := rig.handedSince(taker, 0); !slices.Equal(got, taken) {
				t.Errorf("T was handed %v, want %v", got, taken)
			}
			if got, want := rig.handedSince(compatibleClaimant, before), []string{envelopeKey(edit)}; !slices.Equal(got, want) {
				t.Errorf("S was handed %v, want the edit's copy once, %v", got, want)
			}
		})
	}
}

func claimedOnceKept(publisher Publisher, claim func()) *takenKeeps {
	return &takenKeeps{Publisher: publisher, takers: []func(func() <-chan error) <-chan error{
		func(publish func() <-chan error) <-chan error {
			stored, answer := publish(), make(chan error, 1)
			go func() {
				err := <-stored
				claim()
				answer <- err
			}()
			return answer
		},
	}}
}

func TestCompatibleEditMentionRefusedLeavesTheCopyKeptForItsRole(t *testing.T) {
	t.Parallel()
	hub := newRoleRig(t)
	rig := newCompatibleRig(t, nil, nil)
	laterExec(t, rig.database, "the issue, routed to the role and claimed by nobody",
		`update issues set route = $2, claimed_by = null, claimed_at = null where key = $1`, relayIssue, "role:"+unheldRole)
	post := rig.moved(t, untargeted("The message before the move."))[0]
	rig.listener.refuseKeeps(unheldRole, true)
	received, claimed := hub.receiver(t, compatibleClaimant), make(chan error, 1)
	deps, onHub := rig.deps(t), hub.deps()
	deps.RoleClaims, deps.Sessions, deps.KeptLanes = onHub.RoleClaims, onHub.Sessions, onHub.KeptLanes
	deps.Publisher = claimedOnceKept(hub.client, func() {
		claimed <- hub.claimUnder(unheldRole, compatibleClaimant, session.SessionEntry{SelfSubscribed: true})
	})
	rig.box = holding(t, deps)
	edit := rig.edit(t, post, mentionOfTheRole)
	rig.scan(t)
	rig.scan(t)

	if got := rig.intent(t, model.IntentPostComment, post, "role:"+unheldRole, 1); got.State != model.IntentFailed {
		t.Fatalf("the refused mention's intent = %+v, want failed", got)
	}
	keeps := keptCopies(t, hub.client, unheldRole)
	if len(keeps) != 1 || keeps[0].EventID != envelopeKey(edit) {
		t.Fatalf("the role's lane holds %v, want the edit's copy once, %s", eventIDs(keeps), envelopeKey(edit))
	}
	if err := testwait.Receive(t, "S's claim of the role, once the copy was kept", claimed); err != nil {
		t.Fatalf("S's claim of the role: %v", err)
	}
	handed := received.receivedNow(t, hub.client)
	if len(handed) != 1 || handed[0].EventID != envelopeKey(edit) {
		t.Fatalf("S was handed %v once it held the role, want the kept copy once, %s", eventIDs(handed), envelopeKey(edit))
	}
	for where, copied := range map[string]contracts.Envelope{"kept on the role's lane": keeps[0], "handed to S": handed[0]} {
		if sends, listed := copySends(t, copied); !listed || len(sends) != 0 {
			t.Errorf("the copy %s names %+v (listed %t), want an empty list", where, sends, listed)
		}
	}
}

func TestCompatibleEditMentionRetryIsSentWithTheEditsMark(t *testing.T) {
	t.Parallel()
	rig := newCompatibleRig(t, map[string]string{compatibleClaimant: answersModeRefused}, nil)
	post := rig.moved(t, untargeted("The message before the move."))[0]
	edit := rig.edit(t, post, mentionOfS)
	rig.scan(t)
	before := len(rig.listener.lanes.of(compatibleClaimant))
	rig.listener.answer(compatibleClaimant, answersStored)
	attempt := rig.retry(t, "comments", post, map[string]any{"target": claimantTarget, "delivery": "btw"})
	rig.scan(t)
	rig.scan(t)

	key := post + ":btw"
	if got, want := rig.handedSince(compatibleClaimant, before), []string{sendOf(key)}; attempt != 2 || !slices.Equal(got, want) {
		t.Fatalf("after Retry %d S was handed %v, want attempt 2 once, %v", attempt, got, want)
	}
	rig.requireMarkedFrame(t, rig.listener.sendsUnder(key)[0],
		wantedMark{post: post, target: claimantTarget, mode: "btw", attempt: 2, firstEvent: edit, retry: true})
}

func TestCompatibleEditMentionTakesReleaseOnesRetry(t *testing.T) {
	t.Parallel()
	for _, named := range []bool{true, false} {
		for _, answer := range []string{answersStored, answersModeRefused} {
			t.Run(fmt.Sprintf("its intent names an event %t, answered %q", named, answer), func(t *testing.T) {
				t.Parallel()
				rig := newCompatibleRig(t, map[string]string{compatibleClaimant: answer}, nil)
				post := rig.moved(t, untargeted("The message before the move."))[0]
				before := len(rig.listener.lanes.of(compatibleClaimant))
				edit := rig.edit(t, post, mentionOfS)
				retry := release1Retry{post: post, target: claimantTarget, mode: "btw", supersedes: 1}
				if named {
					retry.event = new(eventOfPost(t, rig.database, "message.created", post))
				}
				attempt := rig.release1Retry(t, retry)
				rig.scan(t)
				rig.dueEvent(t, edit)
				rig.scan(t)

				sends := rig.listener.sendsUnder(post + ":btw")
				if attempt != 2 || len(sends) != 1 {
					t.Fatalf("release 1's Retry %d was sent %v, want attempt 2 once", attempt, sends)
				}
				rig.requireMarkedFrame(t, sends[0],
					wantedMark{post: post, target: claimantTarget, mode: "btw", attempt: 2, firstEvent: edit, retry: true})
				want := []string{sendOf(post + ":btw")}
				if answer == answersModeRefused {
					want = []string{envelopeKey(edit)}
				}
				if got := rig.handedSince(compatibleClaimant, before); !slices.Equal(got, want) {
					t.Errorf("S was handed %v, want %v", got, want)
				}
			})
		}
	}
}

func TestCompatibleEditCopyWaitsForTheRetryOfItsRefusedMention(t *testing.T) {
	t.Parallel()
	for _, answer := range []string{answersStored, answersModeRefused} {
		t.Run(fmt.Sprintf("the Retry answered %q", answer), func(t *testing.T) {
			t.Parallel()
			rig := newCompatibleRig(t, map[string]string{compatibleClaimant: answersModeRefused}, nil)
			post := rig.moved(t, untargeted("The message before the move."))[0]
			before := len(rig.listener.lanes.of(compatibleClaimant))
			edit := rig.edit(t, post, mentionOfS)
			rig.scanWithEachCopyRefused(t)
			if got := rig.intent(t, model.IntentPostComment, post, claimantTarget, 1); got.State != model.IntentFailed {
				t.Fatalf("the first attempt's intent = %+v, want failed", got)
			}
			if at := publishedAt(t, rig.database, edit); at != nil {
				t.Fatalf("the edit's event was published at %v with S's copy refused", at)
			}
			rig.release1Retry(t, release1Retry{post: post, target: claimantTarget, mode: "btw"})
			rig.listener.answer(compatibleClaimant, answer)
			rig.dueEvent(t, edit)
			rig.box.scan(testwait.Context(t), unfenced{})
			if got := rig.handedSince(compatibleClaimant, before); len(got) != 0 {
				t.Errorf("S was handed %v while the Retry was pending, want nothing", got)
			}
			rig.pass(t)
			rig.dueEvent(t, edit)
			rig.scan(t)

			want := []string{sendOf(post + ":btw")}
			if answer == answersModeRefused {
				want = []string{envelopeKey(edit)}
			}
			if got := rig.handedSince(compatibleClaimant, before); !slices.Equal(got, want) {
				t.Errorf("S was handed %v, want %v", got, want)
			}
		})
	}
}

func TestCompatibleAttemptOfTwoIntentsIsSentOnce(t *testing.T) {
	t.Parallel()
	for _, seed := range []struct {
		name    string
		replies bool
		pair    func(t *testing.T, rig *compatibleRig, moved string) (post string, attempt int)
	}{
		{"a reply's first attempt", true, func(t *testing.T, rig *compatibleRig, moved string) (string, int) {
			return rig.mention(t, "Can you take this?", map[string]any{"reply_to": moved}, claimantTarget), 1
		}},
		{"a reply's first attempt that its comment intent tried and backed off", true, func(t *testing.T, rig *compatibleRig, moved string) (string, int) {
			reply := rig.mention(t, "Can you take this?", map[string]any{"reply_to": moved}, claimantTarget)
			rig.listener.answer(compatibleClaimant, answersOutage)
			rig.scan(t)
			tried := rig.intent(t, model.IntentPostComment, reply, claimantTarget, 1)
			if tried.State != model.IntentPending || tried.AttemptCount == 0 || tried.NextAttemptAt == nil {
				t.Fatalf("the reply's intent during the outage = %+v, want it tried and backed off", tried)
			}
			laterExec(t, rig.database, "the comment intent's next try, an hour ahead",
				`update delivery_intents set next_attempt_at = now() + interval '1 hour' where id = $1`, tried.ID)
			return reply, 1
		}},
		{"an attempt that this build's message Retry opened", true, func(t *testing.T, rig *compatibleRig, moved string) (string, int) {
			reply := rig.mention(t, "Can you take this?", map[string]any{"reply_to": moved}, claimantTarget)
			rig.listener.answer(compatibleClaimant, answersModeRefused)
			rig.scanWithEachCopyRefused(t)
			attempt := rig.retry(t, "messages", reply, map[string]any{"delivery": "aside"})
			if err := pgx.BeginFunc(testwait.Context(t), rig.database.Pool, func(tx pgx.Tx) error {
				return rig.commentIntent(t, tx, reply, claimantTarget, attempt, nil)
			}); err != nil {
				t.Fatalf("add release 1's comment intent: %v", err)
			}
			return reply, attempt
		}},
		{"release 1's Retry at the message's own target", false, func(t *testing.T, rig *compatibleRig, moved string) (string, int) {
			event := eventOfPost(t, rig.database, "message.created", moved)
			return moved, rig.release1Retry(t, release1Retry{post: moved, target: claimantTarget, mode: "aside", event: &event})
		}},
	} {
		for _, answer := range []string{answersStored, answersModeRefused} {
			t.Run(fmt.Sprintf("%s, answered %q", seed.name, answer), func(t *testing.T) {
				t.Parallel()
				rig := newCompatibleRig(t, map[string]string{compatibleClaimant: answersStored}, nil)
				moved := rig.moved(t, toS("The message before the move."))[0]
				before := len(rig.listener.lanes.of(compatibleClaimant))
				post, attempt := seed.pair(t, rig, moved)
				rig.listener.answer(compatibleClaimant, answer)
				paired := rig.intent(t, model.IntentPostComment, post, claimantTarget, attempt)
				rig.lapse(t, post, claimantTarget, attempt)
				if got := rig.retry(t, "messages", post, map[string]any{"delivery": paired.Delivery}); got != attempt {
					t.Fatalf("the message Retry answered attempt %d, want the lapsed attempt %d", got, attempt)
				}
				due, err := rig.box.loadDuePassIntents(testwait.Context(t), false)
				if err != nil {
					t.Fatalf("read the due intents: %v", err)
				}
				if slices.ContainsFunc(due, func(intent model.DeliveryIntent) bool { return intent.ID == paired.ID }) {
					t.Errorf("the due read took the comment intent of a pending pair")
				}
				sent := len(rig.listener.allSends())
				rig.scan(t)
				rig.pass(t)
				if seed.replies {
					rig.dueEvent(t, eventOfPost(t, rig.database, "comment.created", post))
				}
				rig.scan(t)

				state, attemptState, want := model.IntentSent, model.DeliveryStateSent, []string{sendOf(paired.DedupeID)}
				if answer == answersModeRefused {
					state, attemptState, want = model.IntentFailed, model.DeliveryStateFailed, nil
					if seed.replies {
						want = []string{envelopeKey(eventOfPost(t, rig.database, "comment.created", post))}
					}
				}
				if got := rig.handedSince(compatibleClaimant, before); !slices.Equal(got, want) {
					t.Errorf("S was handed %v, want %v", got, want)
				}
				if got := len(rig.listener.allSends()) - sent; got != 1 {
					t.Errorf("the listener took %d sends of the pair, want one", got)
				}
				ended := rig.intent(t, model.IntentPostComment, post, claimantTarget, attempt)
				receipt := laterString(t, rig.database, "the comment intent's receipt",
					`select coalesce(receipt_event_id::text, 'none') from delivery_intents where id = $1`, paired.ID)
				if ended.State != state || ended.AttemptCount != paired.AttemptCount || receipt != "none" {
					t.Errorf("the comment intent ended as %+v with receipt %s, want %s with no further try than %d and no receipt",
						ended, receipt, state, paired.AttemptCount)
				}
				for _, intent := range intentsOfPost(t, rig.database, post) {
					if intent.State == model.IntentPending {
						t.Errorf("%s intent %d is still pending after the outcome", intent.PostKind, intent.Attempt)
					}
				}
				comment, message := rig.sides(t, post, claimantTarget, attempt)
				if comment.state != attemptState || message.state != attemptState {
					t.Errorf("the attempt reads %+v on the comment and %+v on the message, want %s on both", comment, message, attemptState)
				}
				if got := commentReceipts(t, rig.database, post, claimantTarget, attempt); got != 0 {
					t.Errorf("the pair has %d comment.delivery receipts, want none beside the message's", got)
				}
				rig.laterCopyReachesS(t)
			})
		}
	}
}

func TestCompatibleSettledPairEndsWhateverItsCommentIntentWaitsFor(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		wait func(t *testing.T, rig *compatibleRig, moved, intent string)
	}{
		{"its first try", func(*testing.T, *compatibleRig, string, string) {}},
		{"a back-off of an hour", func(t *testing.T, rig *compatibleRig, _, intent string) {
			laterExec(t, rig.database, "the comment intent's next try, an hour ahead",
				`update delivery_intents set next_attempt_at = now() + interval '1 hour' where id = $1`, intent)
		}},
		{"a newer Retry that release 1 alone sends", func(t *testing.T, rig *compatibleRig, moved, _ string) {
			rig.release1Retry(t, release1Retry{post: moved, target: claimantTarget, mode: "aside",
				event: new(eventOfPost(t, rig.database, "message.created", moved))})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			rig := newCompatibleRig(t, map[string]string{compatibleClaimant: answersStored}, nil)
			moved := rig.moved(t, toS("The message before the move."))[0]
			attempt := rig.release1Retry(t, release1Retry{post: moved, target: claimantTarget, mode: "aside",
				event: new(eventOfPost(t, rig.database, "message.created", moved))})
			paired := rig.intent(t, model.IntentPostComment, moved, claimantTarget, attempt)
			rig.lapse(t, moved, claimantTarget, attempt)
			if got := rig.retry(t, "messages", moved, map[string]any{"delivery": "aside"}); got != attempt {
				t.Fatalf("the message Retry answered attempt %d, want the lapsed attempt %d", got, attempt)
			}
			rig.pass(t)
			if now := intentByID(t, rig.database, paired.ID); now.State != model.IntentPending {
				t.Fatalf("the comment intent = %+v after the pass that sent its pair, want it pending", now)
			}
			row.wait(t, rig, moved, paired.ID)
			behind := rig.intent(t, model.IntentPostComment, rig.mention(t, "One more for you.", nil, claimantTarget), claimantTarget, 1)
			laterExec(t, rig.database, "every event, published", `update events set published_at = now() where published_at is null`)

			if wake := rig.box.nextIntentPass(ctx, false, time.Time{}); !wake.relaying || wake.relay > retry.BaseDelay {
				t.Errorf("the intent pass wakes in %s (relaying %t), want within %s", wake.relay, wake.relaying, retry.BaseDelay)
			}
			due, err := rig.box.loadDuePassIntents(ctx, false)
			if err != nil {
				t.Fatalf("read the due intents: %v", err)
			}
			var read []string
			for _, intent := range due {
				read = append(read, intent.ID)
			}
			if want := []string{paired.ID, behind.ID}; !slices.Equal(read, want) {
				t.Errorf("the due read took %v, want the settled pair's comment intent and then the one behind it, %v", read, want)
			}
			rig.pass(t)
			for _, intent := range []model.DeliveryIntent{paired, behind} {
				if now := intentByID(t, rig.database, intent.ID); now.State != model.IntentSent {
					t.Errorf("after the next pass the intent = %+v, want sent", now)
				}
			}
			if sends := rig.listener.sendsUnder(paired.DedupeID); len(sends) != 1 {
				t.Errorf("the listener took %v, want the pair's one send", sends)
			}
			if wake := rig.box.nextIntentPass(ctx, false, time.Time{}); wake.relaying {
				t.Errorf("with both intents ended the intent pass still wakes in %s, want no wake", wake.relay)
			}
		})
	}
}

func TestCompatibleEditMentionKeptForARoleEndsWithItsOwnCopy(t *testing.T) {
	t.Parallel()
	rig := newCompatibleRig(t, map[string]string{compatibleClaimant: answersStored}, nil)
	post := rig.moved(t, untargeted("The message before the move."))[0]
	target := "role:" + unheldRole
	before := len(rig.listener.lanes.of(compatibleClaimant))
	rig.listener.keepAnother()
	first := rig.edit(t, post, mentionOfTheRole)
	rig.scan(t)
	var envelope string
	var sequence int
	if err := rig.database.Pool.QueryRow(testwait.Context(t), `
		select envelope_id, kept_sequence from comment_deliveries where comment_id = $1 and target = $2 and state = 'queued'
	`, post, target).Scan(&envelope, &sequence); err != nil {
		t.Fatalf("read the kept mention's envelope and lane sequence: %v", err)
	}
	rig.endKeep(t, post, unheldRole, envelope, sequence-1)
	if comment, message := rig.sides(t, post, target, 1); comment.state != model.DeliveryStateQueued || message.state != model.DeliveryStateQueued {
		t.Errorf("an earlier copy's notice left the attempt %+v and %+v, want queued on both", comment, message)
	}
	receipts := commentReceipts(t, rig.database, post, target, 1)
	rig.endKeep(t, post, unheldRole, envelope, sequence)
	want := compatibleAttempt{state: model.DeliveryStateFailed, failure: model.KeptDeliveryExpiredError(false)}
	if comment, message := rig.sides(t, post, target, 1); comment != want || message != want {
		t.Errorf("the attempt reads %+v on the comment and %+v on the message, want %+v on both", comment, message, want)
	}
	if got := commentReceipts(t, rig.database, post, target, 1) - receipts; got != 1 {
		t.Errorf("the expiry wrote %d comment.delivery receipts, want one", got)
	}
	second := rig.edit(t, post, mentionOfTheRole+" Corrected.")
	rig.scan(t)
	if got, want := rig.handedSince(compatibleClaimant, before), []string{envelopeKey(first), envelopeKey(second)}; !slices.Equal(got, want) {
		t.Errorf("S was handed %v, want each edit's copy, %v", got, want)
	}
}

func TestCompatibleMessageRetryLeavesAnotherTargetsAttempt(t *testing.T) {
	t.Parallel()
	const added = "s-added"
	const addedTarget = "session:" + added
	rig := newCompatibleRig(t, map[string]string{compatibleClaimant: answersStored, added: answersOutage}, nil)
	post := rig.moved(t, toS("The message before the move."))[0]
	rig.edit(t, post, "Now for [T](dispatch://agent/"+added+").")
	rig.scan(t)
	rig.lapse(t, post, addedTarget, 1)
	attemptOfT := func() string {
		return laterString(t, rig.database, "T's attempt", `
			select concat_ws('/', attempt, post_attempt, delivery, state) from comment_deliveries where comment_id = $1 and target = $2
		`, post, addedTarget)
	}
	before, handed := attemptOfT(), len(rig.listener.lanes.of(compatibleClaimant))
	rig.retry(t, "messages", post, map[string]any{"delivery": "aside"})
	rig.pass(t)
	if got, want := rig.handedSince(compatibleClaimant, handed), []string{sendOf(post + ":aside")}; !slices.Equal(got, want) {
		t.Errorf("S was handed %v, want the Retry, %v", got, want)
	}
	if after := attemptOfT(); after != before {
		t.Errorf("T's attempt reads %s after the Retry of M, want it as it was, %s", after, before)
	}
	rig.listener.answer(added, answersStored)
	dueIntent(t, rig.database, rig.intent(t, model.IntentPostComment, post, addedTarget, 1).ID)
	rig.scan(t)
	if got, want := rig.handedSince(added, 0), []string{sendOf(post + ":steer")}; !slices.Equal(got, want) {
		t.Errorf("T was handed %v, want the edit's mention once, %v", got, want)
	}
}

func TestCompatibleBaseLeavesReleaseOnesOwnAttempts(t *testing.T) {
	t.Parallel()
	rig := newCompatibleRig(t, map[string]string{compatibleClaimant: answersStored}, nil)
	alone := rig.directMessage(t, compatibleClaimant, "A direct post under a comment intent alone.")
	paired := rig.directMessage(t, compatibleClaimant, "A direct post that both kinds of intent name.")
	moved := rig.moved(t, toS("The message before the move."))[0]
	storetest.CarryRelease1Posts(t, rig.database, alone, paired)
	event := eventOfPost(t, rig.database, "message.created", moved)
	rig.release1Retry(t, release1Retry{post: moved, target: claimantTarget, mode: "steer", event: &event, connectedOnly: true})
	rig.release1Retry(t, release1Retry{post: alone, target: claimantTarget, mode: "steer"})
	attempt := rig.release1Retry(t, release1Retry{post: paired, target: claimantTarget, mode: "steer"})
	laterExec(t, rig.database, "the message intent of the direct post's Retry", `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, event_seq, addressee, reason, delivery, dedupe_id, claimed_at)
		select 'message', i.post_id, i.target, d.attempt, i.event_owner, i.event_seq, i.addressee, 'direct', i.delivery, i.dedupe_id, i.claimed_at
		from delivery_intents i
		join message_deliveries d on d.message_id = i.post_id and d.comment_target = i.target and d.comment_attempt = i.attempt
		where i.post_id = $1 and i.post_kind = 'comment' and i.attempt = $2
	`, paired, attempt)
	rig.intent(t, model.IntentPostMessage, paired, claimantTarget, 2)
	posts := []string{moved, alone, paired}
	reads := slices.Concat(storetest.PostCommentSideReads, storetest.PostMessageSideReads)
	before, sent := storetest.LaterReleaseRows(t, rig.database, posts, reads...), len(rig.listener.allSends())
	rig.scan(t)
	if err := rig.box.renewPendingIntentClaims(testwait.Context(t), rig.box.instance); err != nil {
		t.Fatalf("renew the pending claims: %v", err)
	}
	if after := storetest.LaterReleaseRows(t, rig.database, posts, reads...); !maps.Equal(after, before) {
		t.Errorf("the base changed release 1's attempts:\n%s", storetest.LaterReleaseDiff(before, after))
	}
	if got := len(rig.listener.allSends()) - sent; got != 0 {
		t.Errorf("the base sent %d of release 1's attempts, want none", got)
	}
	rig.laterCopyReachesS(t)
}

func TestCompatibleDeleteEndsAnEditMentionBeforeTheRelay(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"comments", "messages"} {
		t.Run("through the "+route+" route", func(t *testing.T) {
			t.Parallel()
			rig := newCompatibleRig(t, map[string]string{compatibleClaimant: answersStored}, nil)
			post := rig.moved(t, untargeted("The message before the move."))[0]
			before := len(rig.listener.lanes.of(compatibleClaimant))
			rig.edit(t, post, mentionOfS)
			key := rig.intent(t, model.IntentPostComment, post, claimantTarget, 1).DedupeID
			deleted := dispatchAs(t, rig.handler, http.MethodDelete, "/api/v1/"+route+"/"+post, nil)
			if deleted.Code != http.StatusOK {
				t.Fatalf("the delete answered %d %s, want 200", deleted.Code, deleted.Body.String())
			}
			var answer struct {
				Deliveries []struct {
					State string `json:"state"`
				} `json:"deliveries"`
			}
			if err := json.Unmarshal(deleted.Body.Bytes(), &answer); err != nil {
				t.Fatalf("decode the delete's answer: %v", err)
			}
			if len(answer.Deliveries) != 1 || answer.Deliveries[0].State != model.DeliveryStateFailed {
				t.Errorf("the delete answered %s, want the mention's one attempt failed", deleted.Body.String())
			}
			comment, message := rig.sides(t, post, claimantTarget, 1)
			if comment.state != model.DeliveryStateFailed || message.state != model.DeliveryStateFailed {
				t.Errorf("before any relay pass the attempt reads %+v and %+v, want failed on both", comment, message)
			}
			rig.scan(t)
			rig.scan(t)
			if got := rig.handedSince(compatibleClaimant, before); slices.Contains(got, sendOf(key)) {
				t.Errorf("S was handed %v, want nothing of the deleted mention", got)
			}
		})
	}
}

type framePlace struct {
	Project    string `json:"project"`
	ProjectKey string `json:"project_key"`
	IssueKey   string `json:"issue_key"`
	ArtifactID string `json:"artifact_id"`
	Slug       string `json:"artifact_slug"`
}

func requireBuiltFrame(t *testing.T, send standInSend, event, payload framePlace) {
	t.Helper()
	var frame struct {
		Event struct {
			framePlace
			Payload struct {
				framePlace
				Deliveries json.RawMessage `json:"deliveries"`
			} `json:"payload"`
		} `json:"event"`
	}
	if err := json.Unmarshal([]byte(send.frame), &frame); err != nil {
		t.Fatalf("decode the frame of %v: %v", send, err)
	}
	if frame.Event.framePlace != event || frame.Event.Payload.framePlace != payload {
		t.Errorf("the frame names %+v on its event and %+v on its payload, want %+v and %+v",
			frame.Event.framePlace, frame.Event.Payload.framePlace, event, payload)
	}
	if got := string(frame.Event.Payload.Deliveries); got != "[]" {
		t.Errorf("the frame of attempt %d has the deliveries %s, want an empty list", send.attempt, got)
	}
}

func TestCompatibleEditMentionOfAnAnswerIsSentAsItsComment(t *testing.T) {
	t.Parallel()
	const answerer, added = "s-answerer", "s-added"
	const addedTarget = "session:" + added
	for _, onDocument := range []bool{false, true} {
		for _, refused := range []bool{false, true} {
			t.Run(fmt.Sprintf("on a document %t, the first send refused %t", onDocument, refused), func(t *testing.T) {
				t.Parallel()
				rig := newCompatibleRig(t, map[string]string{answerer: answersStored, added: answersStored}, nil)
				storetest.ArmRelease1Mapping(t, rig.database)
				comments := "/api/v1/issues/" + relayIssue + "/comments"
				event, payload := framePlace{Project: "TT", IssueKey: relayIssue}, framePlace{IssueKey: relayIssue}
				if onDocument {
					document := projectDocument(t, rig.relayRig)
					comments = "/api/v1/artifacts/" + document + "/comments"
					event = framePlace{Project: "TT", ArtifactID: document}
					payload = framePlace{ProjectKey: "TT", ArtifactID: document,
						Slug: laterString(t, rig.database, "the document's slug", `select slug from artifacts where id = $1`, document)}
				}
				answer := answeredMention(t, rig.relayRig, comments, answerer)
				edit := rig.edited(t, answer, rig.asSession(t, answerer, http.MethodPatch, "/api/v1/comments/"+answer,
					map[string]any{"body": "Step one is right. [T](dispatch://agent/" + added + ") wrote it."}))
				key := rig.intent(t, model.IntentPostComment, answer, addedTarget, 1).DedupeID
				marks := []wantedMark{{post: answer, target: addedTarget, mode: "steer", attempt: 1, firstEvent: edit}}
				if refused {
					rig.listener.answer(added, answersModeRefused)
					rig.scan(t)
					if first := commentAttempt(t, rig.database, answer, addedTarget, 1); first.state != model.DeliveryStateFailed || first.failure == nil {
						t.Fatalf("the refused attempt reads %s with the error %s, want failed with the listener's", first.state, columnText(first.failure))
					}
					rig.listener.answer(added, answersStored)
					rig.retry(t, "comments", answer, map[string]any{"target": addedTarget, "delivery": "aside"})
					rig.scan(t)
					marks = append(marks, wantedMark{post: answer, target: addedTarget, mode: "aside", attempt: 2, firstEvent: edit, retry: true})
				}
				later := mentionOn(t, rig.relayRig, comments, "And step two?", added)
				rig.scan(t)
				rig.scan(t)

				want := []string{sendOf(key), sendOf(rig.intent(t, model.IntentPostComment, later, addedTarget, 1).DedupeID)}
				if got := rig.handedSince(added, 0); !slices.Equal(got, want) {
					t.Errorf("T was handed %v, want the edit's mention once and then the later one, %v", got, want)
				}
				sends := rig.listener.sendsUnder(key)
				if len(sends) != len(marks) {
					t.Fatalf("the listener took %v, want %d sends of the edit's mention", sends, len(marks))
				}
				for index, send := range sends {
					rig.requireMarkedFrame(t, send, marks[index])
					requireBuiltFrame(t, send, event, payload)
				}
				for post, attempt := range map[string]int{answer: len(marks), later: 1} {
					if got := commentAttempt(t, rig.database, post, addedTarget, attempt); got.state != model.DeliveryStateSent {
						t.Errorf("attempt %d of %s reads %s, want sent", attempt, post, got.state)
					}
				}
			})
		}
	}
}
