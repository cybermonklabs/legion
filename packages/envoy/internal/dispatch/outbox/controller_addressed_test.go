package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	envoystore "github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/roleresolution"
	"github.com/sjawhar/envoy/roleresolution/roleresolutiontest"
)

func TestDispatchCopiesDistinguishAddressedControllerReplies(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const issue = "TT-1"
	person := model.Actor{Kind: "user", ID: "alice"}
	controller := model.Actor{Kind: "session", ID: feedHolder}
	agent := model.Actor{Kind: "session", ID: "ses_asking_architect"}
	seedIssue(t, rig.database, issue, new("role:"+feedRole))
	rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{Delivery: roleresolutiontest.DeliveryConsumer})
	claimIssue(t, rig.database, issue, controller)
	recv := rig.receiver(t, feedHolder)
	controllerAsk := seedAsk(t, rig.database, issue, controller, "Which change should we make?")
	followedAsk := seedAsk(t, rig.database, issue, agent, "Which log should I read?")
	seedFollower(t, rig.database, followedAsk, feedHolder)
	seedFollower(t, rig.database, controllerAsk, agent.ID)
	root := seedComment(t, rig.database, issue, controller, "Controller thread", nil)
	unrelatedRoot := seedComment(t, rig.database, issue, person, "Other thread", nil)
	answered := seedComment(t, rig.database, issue, controller, "Controller reply", &unrelatedRoot)
	leftRoot := seedComment(t, rig.database, issue, person, "Unfollowed thread", nil)
	leftAnswer := seedComment(t, rig.database, issue, controller, "Controller in the unfollowed thread", &leftRoot)
	if _, err := rig.database.Pool.Exec(t.Context(), `
		insert into comment_thread_follows (comment_id, session_id, follows) values ($1, $2, false)
	`, leftRoot, feedHolder); err != nil {
		t.Fatal(err)
	}
	rootMessage := seedMessage(t, rig.database, issue, controller, "Controller message", nil)
	messageReply := seedMessage(t, rig.database, issue, person, "Person's reply", &rootMessage)
	deliveredReply := seedMessage(t, rig.database, issue, person, "Reply delivered to the controller", &rootMessage)
	legacyDeliveredReply := seedMessage(t, rig.database, issue, person, "Reply delivered by an older writer", &rootMessage)
	doc := seedDocument(t, rig.database, new(issue), "notes", controller, []model.Actor{controller, agent})

	outbox := holding(t, rig.guardedDeps(t, map[string]string{feedRole: feedHolder}))
	agentTarget, controllerTarget := "session:"+agent.ID, "session:"+feedHolder
	carried := model.Ask{ID: controllerAsk, Kind: "approval", Answer: &model.AskAnswer{Text: new("A carried review")}}
	for _, tc := range []struct {
		name, kind string
		actor      model.Actor
		notify     bool
		payload    any
		copies     int
	}{
		{"issue route", "comment.created", person, true, model.CommentEventPayload{}, 0},
		{"document credit", "artifact.human_edited", person, true, model.ArtifactHumanEditedEventPayload{ArtifactID: doc}, 0},
		{"unsubscribe request", "subscription.remove_requested", person, true, model.SubscriptionRemovedEventPayload{
			SessionID: feedHolder, Topics: []string{"notifications.dispatch.issue.TT-1.>"},
		}, 1},
		{"followed answer", "ask.answered", person, true, answeredPayload(model.Ask{ID: followedAsk}), 0},
		{"restored answer", "ask.answered", person, false, model.AskAnsweredEventPayload{
			AskEventPayload: model.AskEventPayload{Ask: model.Ask{ID: controllerAsk}, Restored: true},
		}, 0},
		{"carried approval", "ask.answered", person, true, answeredPayload(carried), 0},
		{"a later genuine approval", "ask.answered", person, true, answeredPayload(carried), 1},
		{"real answer", "ask.answered", person, true, answeredPayload(model.Ask{ID: controllerAsk}), 1},
		{"agent ask reply", "comment.created", agent, false, model.CommentEventPayload{Comment: model.Comment{AskID: &controllerAsk}}, 1},
		{"agent named answer", "ask.answered", agent, false, answeredPayload(model.Ask{ID: followedAsk}, "role:"+feedRole), 1},
		{"agent named role and session once", "ask.answered", agent, false, answeredPayload(model.Ask{ID: followedAsk}, "role:"+feedRole, "session:"+feedHolder), 1},
		{"person thread reply", "comment.created", person, true, model.CommentEventPayload{Comment: model.Comment{ReplyTo: &root}}, 1},
		{"person reply that names another session than its thread", "comment.created", person, true, model.CommentEventPayload{
			Comment: model.Comment{ReplyTo: &root}, ReplyTarget: agentTarget,
		}, 0},
		{"person reply that takes its thread's target", "comment.created", person, true, model.CommentEventPayload{
			Comment: model.Comment{ReplyTo: &root}, ReplyTarget: agentTarget, ReplyThreadTarget: agentTarget, InheritedTarget: true,
		}, 1},
		{"agent thread reply", "comment.created", agent, false, model.CommentEventPayload{Comment: model.Comment{ReplyTo: &root}}, 1},
		{"answer to a specific comment", "comment.created", agent, false, model.CommentEventPayload{Comment: model.Comment{ReplyTo: &unrelatedRoot, Answers: &answered}}, 1},
		{"exact comment reply after unfollow", "comment.created", person, true, model.CommentEventPayload{Comment: model.Comment{ReplyTo: &leftRoot, Answers: &leftAnswer}}, 1},
		{"incidental reply after unfollow", "comment.created", person, true, model.CommentEventPayload{Comment: model.Comment{ReplyTo: &leftRoot}}, 0},
		{"agent reply in a controller message thread", "message.created", agent, false, model.MessageEventPayload{Message: model.Message{InReplyTo: &messageReply}}, 1},
		{"exact message reply with inherited target", "message.answered", person, false, model.MessageEventPayload{
			Message: model.Message{InReplyTo: &rootMessage, Target: &agentTarget}, ThreadTarget: agentTarget, InheritedTarget: true,
		}, 1},
		{"message reply with a receipt for its controller author", "message.answered", person, false, model.MessageEventPayload{
			Message: model.Message{ID: deliveredReply, InReplyTo: &rootMessage, Target: &controllerTarget}, ThreadTarget: controllerTarget,
		}, 0},
		{"legacy message reply already delivered to its controller author", "message.answered", person, false, model.MessageEventPayload{
			Message: model.Message{ID: legacyDeliveredReply, InReplyTo: &rootMessage, Target: &controllerTarget}, ThreadTarget: controllerTarget,
		}, 0},
		{"message reply targeting its controller author without a receipt", "message.answered", person, false, model.MessageEventPayload{
			Message: model.Message{InReplyTo: &rootMessage, Target: &controllerTarget}, ThreadTarget: controllerTarget,
		}, 1},
		{"targeted message reply does not copy incidental thread root", "message.answered", person, false, model.MessageEventPayload{
			Message: model.Message{InReplyTo: &messageReply, Target: &agentTarget}, ThreadTarget: agentTarget, InheritedTarget: true,
		}, 0},
		{"another reply in a thread the controller joined", "comment.created", person, true, model.CommentEventPayload{Comment: model.Comment{ReplyTo: &unrelatedRoot}}, 0},
		{"claim change", "issue.released", person, false, model.IssueClaimEventPayload{Previous: &model.IssueClaim{Actor: controller}}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer := model.Event{
				IssueKey: new(issue), Type: tc.kind, Actor: tc.actor, Notify: tc.notify, Payload: tc.payload,
			}
			var event model.Event
			if tc.name == "carried approval" {
				event = appendEvents(t, rig.database, rig.broker, answer, model.Event{
					IssueKey: new(issue), Type: "artifact.approved", Actor: person,
					Payload: model.ArtifactReviewEventPayload{
						ArtifactID: doc, AskID: &controllerAsk, Actor: person, Version: 2,
						CarriesVersion: new(1), Reason: new("A carried review"),
					},
				})[0]
			} else {
				event = appendEvent(t, rig.database, rig.broker, answer)
			}
			if reply, _ := tc.payload.(model.MessageEventPayload); reply.ID == deliveredReply || reply.ID == legacyDeliveredReply {
				if _, err := rig.database.Pool.Exec(t.Context(), `update messages set target = $2 where id = $1`, reply.ID, controllerTarget); err != nil {
					t.Fatal(err)
				}
				if _, err := rig.database.Pool.Exec(t.Context(), `
					with receipt as (
						insert into message_deliveries (message_id, attempt, delivery, session_id, envelope_id, state, requested_by)
						values ($1, 1, 'aside', $2, 'delivered-reply-envelope', 'sent', '{"kind":"user","id":"alice"}')
						returning message_id, attempt
					)
					insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_seq, addressee, reason, delivery, dedupe_id, state, settled_at)
					select 'message', message_id, 'session:' || $2, attempt, $3, $4, $2, 'direct', 'aside', message_id::text || ':aside', 'sent', now()
					from receipt
					where $5
				`, reply.ID, feedHolder, event.ID, event.Seq, reply.ID == deliveredReply); err != nil {
					t.Fatal(err)
				}
				selected, err := SelectWriteDestinations(t.Context(), t.Context, rig.deps(), []int64{event.ID})
				if err != nil || len(selected) != 1 {
					t.Fatalf("select the already delivered reply's destinations: %+v, %v", selected, err)
				}
				for _, to := range selected[0].Items {
					if to.Kind == "session" && to.ID == feedHolder {
						t.Errorf("write selection names a second controller copy after its receipt: %+v", to)
					}
				}
			}
			outbox.scan(t.Context(), unfenced{})
			if publishedAt(t, rig.database, event.ID) == nil {
				attempts, failure, _ := eventState(t, rig.database, event.ID)
				t.Fatalf("event %d not published after %d attempts: %s", event.ID, attempts, publishFailure(failure))
			}
			key := fmt.Sprintf("dispatch-%d", event.ID)
			copies := 0
			for _, item := range recv.receivedNow(t, rig.client) {
				if item.EventID == key {
					copies++
				}
			}
			if copies != tc.copies {
				t.Errorf("controller received %d copies of %s, want %d", copies, key, tc.copies)
			}
		})
	}
}

func TestAControllerCopyOfAReplyInItsOwnThreadSaysItFollowsTheThread(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const issue = "TT-1"
	person := model.Actor{Kind: "user", ID: "alice"}
	controller := model.Actor{Kind: "session", ID: feedHolder}
	agent := model.Actor{Kind: "session", ID: "ses_replying_agent"}
	seedIssue(t, rig.database, issue, new("role:"+feedRole))
	rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{Delivery: roleresolutiontest.DeliveryConsumer})
	recv := rig.receiver(t, feedHolder)
	root := seedComment(t, rig.database, issue, controller, "Controller thread", nil)
	leftRoot := seedComment(t, rig.database, issue, controller, "Controller thread it left", nil)
	chooseThread(t, rig.database, leftRoot, feedHolder, false)
	otherRoot := seedComment(t, rig.database, issue, person, "Other thread", nil)
	answered := seedComment(t, rig.database, issue, controller, "Controller reply", &otherRoot)

	outbox := holding(t, rig.deps())
	for _, tc := range []struct {
		name    string
		actor   model.Actor
		notify  bool
		comment model.Comment
		copies  int
		follows bool
	}{
		{"person reply in its own thread", person, true, model.Comment{ReplyTo: &root}, 1, true},
		{"agent reply in its own thread", agent, false, model.Comment{ReplyTo: &root}, 1, true},
		{"answer to its comment in another thread", agent, false, model.Comment{ReplyTo: &otherRoot, Answers: &answered}, 1, false},
		{"reply in its own thread after it left", person, true, model.Comment{ReplyTo: &leftRoot}, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			event := appendEvent(t, rig.database, rig.broker, model.Event{
				IssueKey: new(issue), Type: "comment.created", Actor: tc.actor, Notify: tc.notify, Payload: model.CommentEventPayload{Comment: tc.comment},
			})
			outbox.scan(t.Context(), unfenced{})
			if publishedAt(t, rig.database, event.ID) == nil {
				attempts, failure, _ := eventState(t, rig.database, event.ID)
				t.Fatalf("event %d not published after %d attempts: %s", event.ID, attempts, publishFailure(failure))
			}
			key := fmt.Sprintf("dispatch-%d", event.ID)
			var copies []contracts.Envelope
			for _, item := range recv.receivedNow(t, rig.client) {
				if item.EventID == key {
					copies = append(copies, item)
				}
			}
			if len(copies) != tc.copies {
				t.Fatalf("controller received %d copies of %s, want %d", len(copies), key, tc.copies)
			}
			for _, item := range copies {
				if follows := strings.Contains(item.Payload, `"follows_thread":true`); follows != tc.follows {
					t.Errorf("controller copy of %s has follows_thread=%t, want %t", key, follows, tc.follows)
				}
			}
		})
	}
}

type controllerReplyRoles struct {
	standInRoles
}

func (controllerReplyRoles) ReadControllerHolders(context.Context) (map[string]struct{}, error) {
	return map[string]struct{}{feedHolder: {}, "ses_incidental_root": {}}, nil
}

func (r controllerReplyRoles) RoleClaim(ctx context.Context, role string) (envoystore.RoleClaim, error) {
	if role == "reply-role" {
		return envoystore.RoleClaim{HolderSessionID: feedHolder}, nil
	}
	return r.standInRoles.RoleClaim(ctx, role)
}

func controllerReplyRequest(t *testing.T, handler http.Handler, path string, body map[string]any) string {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(data)))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer agent-token")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, request)
	return createdID(t, path, w)
}

func controllerReplyRig(t *testing.T) (*relayRig, Deps) {
	t.Helper()
	listener := newStandInListener(t, map[string]string{feedHolder: answersStored, "ses_initial_holder": answersStored}, map[string]string{"reply-role": "ses_initial_holder"})
	rig := newRelayRig(t, listener)
	deps := rig.deps(t)
	deps.RoleClaims = controllerReplyRoles{deps.RoleClaims.(standInRoles)}
	return rig, deps
}

func TestControllerMessageReplyNeedsAnActualDeliveryReceipt(t *testing.T) {
	t.Parallel()
	rig, deps := controllerReplyRig(t)
	controller := model.Actor{Kind: "session", ID: feedHolder}
	initial := model.Actor{Kind: "session", ID: "ses_initial_holder"}
	path := "/api/v1/issues/" + relayIssue + "/messages"
	const role = "role:reply-role"
	parents := make([]string, 2)
	if !t.Run("deliver both original messages before the role moves", func(t *testing.T) {
		_, atRest := rig.runRelayOn(t, deps, nil)
		var sent []model.DeliveryIntent
		for i := range parents {
			parents[i] = controllerReplyRequest(t, rig.handler, path, map[string]any{
				"actor": controller, "body": fmt.Sprintf("Message %d to the initial role holder", i),
				"target": role, "delivery": "aside",
			})
			intents := intentsOfPost(t, rig.database, parents[i])
			if len(intents) != 1 {
				t.Fatalf("parent wrote %d intents, want one", len(intents))
			}
			sent = append(sent, awaitIntentSettled(t, rig.database, intents[0].ID))
		}
		rig.requireSentInOrder(t, initial.ID, sent)
		atRest("the original deliveries")
	}) {
		return
	}
	rig.listener.moveRole("reply-role", feedHolder)
	for i, name := range []string{"without another role lookup", "with a routine role lookup in the same batch"} {
		t.Run(name, func(t *testing.T) {
			var routine int64
			if i == 1 {
				if _, err := rig.database.Pool.Exec(t.Context(), `update issues set route = $2 where key = $1`, relayIssue, role); err != nil {
					t.Fatal(err)
				}
				post := createdID(t, "routine comment", dispatchAs(t, rig.handler, http.MethodPost,
					"/api/v2/issues/"+relayIssue+"/comments", map[string]any{"body": "Routine comment on the role-routed issue."}))
				routine = eventOfPost(t, rig.database, "comment.created", post)
			}
			reply := controllerReplyRequest(t, rig.handler, "/api/v2/messages/"+parents[i]+"/replies", map[string]any{
				"actor": initial, "body": "Answer from the old holder: " + name, "attempt": 1,
			})
			if intents := intentsOfPost(t, rig.database, reply); len(intents) != 0 {
				t.Fatalf("delivery reply created intents: %+v", intents)
			}
			event := eventOfPost(t, rig.database, "message.answered", reply)
			if publishedAt(t, rig.database, event) != nil || routine != 0 && publishedAt(t, rig.database, routine) != nil {
				t.Fatal("a staged event was published before the batch started")
			}
			_, atRest := rig.runRelayOn(t, deps, nil)
			atRest("the delivery reply")
			if routine != 0 {
				commentAt, replyAt := publishedAt(t, rig.database, routine), publishedAt(t, rig.database, event)
				if commentAt == nil || replyAt == nil || !commentAt.Equal(*replyAt) {
					t.Fatalf("the routine comment and reply did not settle in the same batch: %v, %v", commentAt, replyAt)
				}
				if got := countOfCopies(rig.listener.lanes.of(feedHolder), envelopeKey(routine)); got != 0 {
					t.Errorf("the controller got %d routine copies, want zero", got)
				}
			}
			if got := countOfCopies(rig.listener.lanes.of(feedHolder), envelopeKey(event)); got != 1 {
				t.Errorf("controller got %d copies of the no-intent answer, want one", got)
			}
		})
	}
	parent := parents[0]
	_, atRest := rig.runRelayOn(t, deps, nil)
	t.Run("real role delivery counts once", func(t *testing.T) {
		reply := createdID(t, "targeted issue reply", dispatchAs(t, rig.handler, http.MethodPost, path, map[string]any{
			"body": "Answer delivered through the inherited role", "in_reply_to": parent,
		}))
		intents := intentsOfPost(t, rig.database, reply)
		if len(intents) != 1 {
			t.Fatalf("targeted reply wrote %d intents, want one", len(intents))
		}
		rig.requireSentInOrder(t, feedHolder, []model.DeliveryIntent{awaitIntentSettled(t, rig.database, intents[0].ID)})
		event := eventOfPost(t, rig.database, "message.answered", reply)
		atRest("the genuine role delivery")
		if got := countOfCopies(rig.listener.lanes.of(feedHolder), envelopeKey(event)); got != 0 {
			t.Errorf("controller got %d extra event copies after its delivery, want zero", got)
		}
	})
	t.Run("a delivery to another holder does not count", func(t *testing.T) {
		rig.listener.moveRole("reply-role", initial.ID)
		reply := createdID(t, "issue reply whose relay finds another holder", dispatchAs(t, rig.handler, http.MethodPost, path, map[string]any{
			"body": "Inherited answer delivered to a different holder", "in_reply_to": parent,
			"target": role, "delivery": "aside", "inherit_target": true,
		}))
		intents := intentsOfPost(t, rig.database, reply)
		if len(intents) != 1 {
			t.Fatalf("targeted reply wrote %d intents, want one", len(intents))
		}
		settled := awaitIntentSettled(t, rig.database, intents[0].ID)
		if got := countOfCopies(rig.listener.lanes.of(initial.ID), sendOf(settled.DedupeID)); got != 1 || settled.State != model.IntentSent {
			t.Fatalf("the intent settled %s with %d sends to the actual holder, want sent and one copy", settled.State, got)
		}
		event := eventOfPost(t, rig.database, "message.answered", reply)
		atRest("the delivery to another holder")
		if got := countOfCopies(rig.listener.lanes.of(feedHolder), envelopeKey(event)); got != 1 {
			t.Errorf("controller got %d event copies when delivery went to another session, want one", got)
		}
	})
	t.Run("an explicit target gets no implicit reply copy", func(t *testing.T) {
		reply := createdID(t, "explicitly redirected issue reply", dispatchAs(t, rig.handler, http.MethodPost, path, map[string]any{
			"body": "Answer only to the explicitly selected session", "in_reply_to": parent,
			"target": "session:" + initial.ID, "delivery": "aside",
		}))
		intents := intentsOfPost(t, rig.database, reply)
		if len(intents) != 1 {
			t.Fatalf("targeted reply wrote %d intents, want one", len(intents))
		}
		settled := awaitIntentSettled(t, rig.database, intents[0].ID)
		if got := countOfCopies(rig.listener.lanes.of(initial.ID), sendOf(settled.DedupeID)); got != 1 || settled.State != model.IntentSent {
			t.Fatalf("the explicit recipient got %d sends with intent %s, want one sent", got, settled.State)
		}
		event := eventOfPost(t, rig.database, "message.answered", reply)
		atRest("the explicitly redirected reply")
		if got := countOfCopies(rig.listener.lanes.of(feedHolder), envelopeKey(event)); got != 0 {
			t.Errorf("controller got %d extra event copies for a different explicit recipient, want zero", got)
		}
	})
}

func TestControllerReceivesLegacyReplyWithTheThreadTarget(t *testing.T) {
	t.Parallel()
	rig, deps := controllerReplyRig(t)
	_, atRest := rig.runRelayOn(t, deps, nil)
	const recipient = "ses_initial_holder"
	const target = "session:" + recipient
	path := "/api/v1/issues/" + relayIssue + "/messages"
	parent := controllerReplyRequest(t, rig.handler, path, map[string]any{
		"actor": model.Actor{Kind: "session", ID: feedHolder},
		"body":  "Controller's message to the original session", "target": target, "delivery": "aside",
	})
	intents := intentsOfPost(t, rig.database, parent)
	if len(intents) != 1 {
		t.Fatalf("parent wrote %d intents, want one", len(intents))
	}
	original := awaitIntentSettled(t, rig.database, intents[0].ID)

	reply := createdID(t, "legacy composer reply", dispatchAs(t, rig.handler, http.MethodPost, path, map[string]any{
		"body": "Answer from the previous composer", "in_reply_to": parent, "target": target, "delivery": "aside",
	}))
	event := eventOfPost(t, rig.database, "message.answered", reply)
	var threadTarget string
	var flagged bool
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select payload->>'thread_target', payload ? 'inherited_target' from events where id = $1
	`, event).Scan(&threadTarget, &flagged); err != nil || threadTarget != target || flagged {
		t.Fatalf("recorded thread target %q, inheritance flag present %t, read error %v; want %q without the flag", threadTarget, flagged, err, target)
	}
	intents = intentsOfPost(t, rig.database, reply)
	if len(intents) != 1 {
		t.Fatalf("reply wrote %d intents, want one", len(intents))
	}
	rig.requireSentInOrder(t, recipient, []model.DeliveryIntent{original, awaitIntentSettled(t, rig.database, intents[0].ID)})
	atRest("the legacy composer reply")
	if got := countOfCopies(rig.listener.lanes.of(feedHolder), envelopeKey(event)); got != 1 {
		t.Errorf("controller got %d copies of the legacy reply, want one", got)
	}
}

func TestAControllerReplyWaitsForTheLegacyWritersPendingAttempt(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	ctx := t.Context()
	const issue, target = "T-1", "session:" + feedHolder
	rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{SelfSubscribed: true})
	recv := rig.receiver(t, feedHolder)
	seedIssue(t, rig.database, issue, nil)
	controller := model.Actor{Kind: "session", ID: feedHolder}
	alice := model.Actor{Kind: "user", ID: "alice"}
	parent := seedMessage(t, rig.database, issue, controller, "Can you reply?", nil)
	reply := seedMessage(t, rig.database, issue, alice, "Yes", &parent)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := rig.database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`update messages set target = $2 where id = $1`, reply, target)
	exec(`insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by, claimed_at)
		values ($1, 1, 'aside', $2, 'pending', '{"kind":"user","id":"alice"}', now())`, reply, feedHolder)
	event := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new(issue), Type: "message.answered", Actor: alice,
		Payload: model.MessageEventPayload{Message: model.Message{ID: reply, InReplyTo: &parent, Target: new(target)}, ThreadTarget: target},
	})
	deps := rig.deps()
	outbox := holding(t, deps)
	outbox.scan(ctx, unfenced{})

	if got := recv.receivedNow(t, rig.client); len(got) != 0 || publishedAt(t, rig.database, event.ID) != nil {
		t.Fatalf("outbox forwarded %v while the legacy attempt was pending, want no extra copy and the event still owed", got)
	}
	selected, err := SelectWriteDestinations(ctx, t.Context, deps, []int64{event.ID})
	if err != nil || len(selected) != 1 || !slices.ContainsFunc(selected[0].Items, func(item model.WriteRecipient) bool {
		return item.ID == feedHolder && item.State == "pending"
	}) {
		t.Fatalf("write selection = %+v, %v; want one pending controller destination", selected, err)
	}

	exec(`update message_deliveries set state = 'sent', envelope_id = 'legacy-sent' where message_id = $1`, reply)
	exec(`update event_delivery_state set next_attempt_at = now() - interval '1 second' where id = $1`, event.ID)
	outbox.scan(ctx, unfenced{})
	if got := recv.receivedNow(t, rig.client); len(got) != 0 || publishedAt(t, rig.database, event.ID) == nil {
		t.Fatalf("outbox forwarded %v after the legacy receipt, want no extra copy and the event settled", got)
	}
}

// TestAMessageReplyReadsItsAttemptOnTheComment: every stored message is a comment with the same id,
// and this build writes a message's attempts on that comment (#11493). A reply whose attempt at its
// controller author this build settled on the comment sends no second copy, though the older
// writer's record of the attempt still says pending. The control leaves the attempt pending past its
// duplicate window, and the controller gets its copy.
func TestAMessageReplyReadsItsAttemptOnTheComment(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		settled bool
		copies  int
	}{
		{name: "the comment's attempt is delivered", settled: true, copies: 0},
		{name: "control: the attempt is left pending past its window", settled: false, copies: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newRoleRig(t)
			ctx := t.Context()
			const issue, target = "T-1", "session:" + feedHolder
			rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{SelfSubscribed: true})
			recv := rig.receiver(t, feedHolder)
			seedIssue(t, rig.database, issue, nil)
			controller := model.Actor{Kind: "session", ID: feedHolder}
			alice := model.Actor{Kind: "user", ID: "alice"}
			parent := seedMessage(t, rig.database, issue, controller, "Can you reply?", nil)
			reply := seedMessage(t, rig.database, issue, alice, "Yes", &parent)
			if _, err := rig.database.Pool.Exec(ctx, `update messages set target = $2 where id = $1`, reply, target); err != nil {
				t.Fatal(err)
			}
			if _, err := rig.database.Pool.Exec(ctx, `
				insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by, created_at)
				values ($1, 1, 'aside', $2, 'pending', '{"kind":"user","id":"alice"}', now() - $3::interval)
			`, reply, feedHolder, 2*contracts.DeliveryDuplicateWindow); err != nil {
				t.Fatal(err)
			}
			if tc.settled {
				tx, err := rig.database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(context.Background())
				if _, err := tx.Exec(ctx, `select set_config('dispatch.mirroring', 'on', true)`); err != nil {
					t.Fatal(err)
				}
				settled, err := tx.Exec(ctx, `
					update comment_deliveries set state = 'sent', envelope_id = 'comment-sent'
					where comment_id = $1 and target = $2 and attempt = 1 and state = 'pending'
				`, reply, target)
				if err != nil || settled.RowsAffected() != 1 {
					t.Fatalf("settle the comment's attempt: %v, %d rows; want the one attempt the older writer stored", err, settled.RowsAffected())
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				var state string
				if err := rig.database.Pool.QueryRow(ctx, `select state from message_deliveries where message_id = $1 and attempt = 1`, reply).Scan(&state); err != nil || state != "pending" {
					t.Fatalf("the older writer's attempt is %q (%v), want it still pending", state, err)
				}
			}
			event := appendEvent(t, rig.database, rig.broker, model.Event{
				IssueKey: new(issue), Type: "message.answered", Actor: alice,
				Payload: model.MessageEventPayload{Message: model.Message{ID: reply, InReplyTo: &parent, Target: new(target)}, ThreadTarget: target},
			})
			holding(t, rig.deps()).scan(ctx, unfenced{})
			if got := recv.receivedNow(t, rig.client); len(got) != tc.copies || publishedAt(t, rig.database, event.ID) == nil {
				t.Fatalf("the controller got %d copies (%v) and the event is published %t, want %d copies and the event settled",
					len(got), got, publishedAt(t, rig.database, event.ID) != nil, tc.copies)
			}
		})
	}
}

func TestControllerReceivesAnExactDeliveredCommentReplyAfterUnfollow(t *testing.T) {
	t.Parallel()
	rig, deps := controllerReplyRig(t)
	_, atRest := rig.runRelayOn(t, deps, nil)
	controller := model.Actor{Kind: "session", ID: feedHolder}
	incidental := model.Actor{Kind: "session", ID: "ses_incidental_root"}
	initial := model.Actor{Kind: "session", ID: "ses_initial_holder"}
	root := seedComment(t, rig.database, relayIssue, incidental, "Unrelated root author", nil)
	path := "/api/v1/issues/" + relayIssue + "/comments"
	comment := controllerReplyRequest(t, rig.handler, path, map[string]any{
		"actor": controller, "body": "Question addressed to a recipient", "reply_to": root,
		"delivery": "aside", "mentions": []map[string]string{{"target": "session:" + initial.ID}},
	})
	intents := intentsOfPost(t, rig.database, comment)
	if len(intents) != 1 {
		t.Fatalf("comment wrote %d intents, want one", len(intents))
	}
	rig.requireSentInOrder(t, initial.ID, []model.DeliveryIntent{awaitIntentSettled(t, rig.database, intents[0].ID)})
	if _, err := rig.database.Pool.Exec(t.Context(), `
		insert into comment_thread_follows (comment_id, session_id, follows)
		values ($1, $2, false), ($1, $3, false)
		on conflict (comment_id, session_id) do update set follows = false
	`, root, controller.ID, incidental.ID); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, path, kind string
		input            map[string]any
	}{
		{"ordinary exact reply", path, "comment.created", map[string]any{"reply_to": comment}},
		{"reply through the delivery", "/api/v2/comments/" + comment + "/replies", "comment.answered", map[string]any{"attempt": 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.input["actor"], tc.input["body"] = initial, tc.name
			reply := controllerReplyRequest(t, rig.handler, tc.path, tc.input)
			event := eventOfPost(t, rig.database, tc.kind, reply)
			atRest(tc.name)
			if got := countOfCopies(rig.listener.lanes.of(controller.ID), envelopeKey(event)); got != 1 {
				t.Errorf("the exact author got %d copies of %s after unfollow, want one", got, tc.kind)
			}
			if got := countOfCopies(rig.listener.lanes.of(incidental.ID), envelopeKey(event)); got != 0 {
				t.Errorf("the unfollowed, incidental root author got %d copies of %s, want zero", got, tc.kind)
			}
		})
	}
}

func TestControllerAnswerRetryKeepsTheOtherAddress(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const issue = "TT-1"
	person := model.Actor{Kind: "user", ID: "alice"}
	seedIssue(t, rig.database, issue, nil)
	rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{Delivery: roleresolutiontest.DeliveryConsumer})
	recv := rig.receiver(t, feedHolder)
	ask := seedAsk(t, rig.database, issue, person, "Which change should we make?")
	direct := contracts.LegacyAgentSubject(feedHolder)
	for _, tc := range []struct {
		name, want string
		delivered  []string
		refused    map[string]string
		both       bool
	}{
		{"role forwarded before its holder changed", direct, []string{feedTopic}, nil, false},
		{"direct address was refused", feedTopic, nil, map[string]string{direct: "refused"}, false},
		{"a single forward reached both pending addresses", feedTopic, nil, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer := appendEvent(t, rig.database, rig.broker, model.Event{
				IssueKey: new(issue), Type: "ask.answered", Actor: person,
				Payload: answeredPayload(model.Ask{ID: ask}, "role:"+feedRole, "session:"+feedHolder),
			})
			if _, err := rig.database.Pool.Exec(t.Context(), `
				update event_delivery_state set published_destinations = coalesce($2::text[], '{}'),
				refused_destinations = coalesce($3::jsonb, '{}'), attempt_count = 1 where id = $1
			`, answer.ID, tc.delivered, tc.refused); err != nil {
				t.Fatal(err)
			}
			holding(t, rig.deps()).scan(t.Context(), unfenced{})
			id := fmt.Sprintf("dispatch-%d", answer.ID)
			var addresses []string
			for _, item := range recv.receivedNow(t, rig.client) {
				if item.EventID == id {
					addresses = append(addresses, item.Topic)
				}
			}
			if !slices.Equal(addresses, []string{tc.want}) {
				t.Fatalf("%s reached %v; want exactly one answer on %s", id, addresses, tc.want)
			}
			if tc.both {
				reached, _ := publishedDestinations(t, rig.database, answer.ID)
				if !slices.Contains(reached, direct) || !slices.Contains(reached, feedTopic) {
					t.Fatalf("successful forward recorded %v; want both %s and %s", reached, direct, feedTopic)
				}
			}
		})
	}
}
