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
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/session"
	envoystore "github.com/sjawhar/envoy/internal/store"
)

const (
	feedRole   = "legion-tt-controller"
	feedTopic  = "notifications.role.legion-tt-controller"
	feedHolder = "ses_feed_controller"
	feedText   = "Created TT-1: Test issue\nTT-1 now serves board"
)

func appendFeedCopy(t *testing.T, rig *roleRig, actor model.Actor) model.Event {
	t.Helper()
	return appendEvent(t, rig.database, rig.broker, model.Event{
		ProjectKey: new("TT"), Project: "TT", Type: model.ControllerFeedEventType, Actor: model.ControllerFeedActor,
		Payload: model.ControllerFeedEventPayload{
			Project: "TT",
			Write:   model.ControllerFeedWrite{EventType: "issue.created", EventID: 42, Actor: actor},
			Changes: []model.ControllerFeedChange{
				{Kind: "created", Issue: "TT-1", Title: "Test issue"},
				{Kind: "membership", Issue: "TT-1", Priority: "board"},
			},
			Text: feedText,
		},
	})
}

func TestDispatchCopiesDistinguishAddressedControllerReplies(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const issue = "TT-1"
	person := model.Actor{Kind: "user", ID: "alice"}
	controller := model.Actor{Kind: "session", ID: feedHolder}
	agent := model.Actor{Kind: "session", ID: "ses_asking_architect"}
	seedIssue(t, rig.database, issue, new("role:"+feedRole))
	rig.claim(t, feedRole, feedHolder, session.SessionEntry{Delivery: session.DeliveryConsumer})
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
	doc := seedDocument(t, rig.database, new(issue), "notes", controller, []model.Actor{controller, agent})

	outbox := holding(t, rig.deps())
	for _, tc := range []struct {
		name, kind string
		actor      model.Actor
		notify     bool
		payload    map[string]any
		copies     int
	}{
		{"issue route", "comment.created", person, true, nil, 0},
		{"document credit", "artifact.human_edited", person, true, map[string]any{"artifact_id": doc}, 0},
		{"subscription change", "subscription.removed", person, true, map[string]any{"session_id": feedHolder}, 0},
		{"followed answer", "ask.answered", person, true, map[string]any{"id": followedAsk}, 0},
		{"restored answer", "ask.answered", person, false, map[string]any{"id": controllerAsk, "restored": true}, 0},
		{"carried approval", "ask.answered", person, true, map[string]any{"id": controllerAsk, "kind": "approval", "answer": map[string]any{"text": "A carried review"}}, 0},
		{"a later genuine approval", "ask.answered", person, true, map[string]any{"id": controllerAsk, "kind": "approval", "answer": map[string]any{"text": "A carried review"}}, 1},
		{"real answer", "ask.answered", person, true, map[string]any{"id": controllerAsk}, 1},
		{"agent ask reply", "comment.created", agent, false, map[string]any{"ask_id": controllerAsk}, 1},
		{"agent named answer", "ask.answered", agent, false, map[string]any{"id": followedAsk, "named_targets": []string{"role:" + feedRole}}, 1},
		{"agent named role and session once", "ask.answered", agent, false, map[string]any{"id": followedAsk, "named_targets": []string{"role:" + feedRole, "session:" + feedHolder}}, 1},
		{"person thread reply", "comment.created", person, true, map[string]any{"reply_to": root}, 1},
		{"agent thread reply", "comment.created", agent, false, map[string]any{"reply_to": root}, 1},
		{"answer to a specific comment", "comment.created", agent, false, map[string]any{"reply_to": unrelatedRoot, "answers": answered}, 1},
		{"exact comment reply after unfollow", "comment.created", person, true, map[string]any{"reply_to": leftRoot, "answers": leftAnswer}, 1},
		{"incidental reply after unfollow", "comment.created", person, true, map[string]any{"reply_to": leftRoot}, 0},
		{"agent reply in a controller message thread", "message.created", agent, false, map[string]any{"in_reply_to": messageReply}, 1},
		{"exact message reply with inherited target", "message.answered", person, false, map[string]any{
			"in_reply_to": rootMessage, "target": "session:" + agent.ID, "thread_target": "session:" + agent.ID, "inherited_target": true,
		}, 1},
		{"message reply with a receipt for its controller author", "message.answered", person, false, map[string]any{
			"id": deliveredReply, "in_reply_to": rootMessage, "target": "session:" + feedHolder, "thread_target": "session:" + feedHolder,
		}, 0},
		{"message reply targeting its controller author without a receipt", "message.answered", person, false, map[string]any{
			"in_reply_to": rootMessage, "target": "session:" + feedHolder, "thread_target": "session:" + feedHolder,
		}, 1},
		{"targeted message reply does not copy incidental thread root", "message.answered", person, false, map[string]any{
			"in_reply_to": messageReply, "target": "session:" + agent.ID, "thread_target": "session:" + agent.ID, "inherited_target": true,
		}, 0},
		{"another reply in a thread the controller joined", "comment.created", person, true, map[string]any{"reply_to": unrelatedRoot}, 0},
		{"claim change", "issue.released", person, false, map[string]any{"previous_claim": map[string]any{"actor": controller}}, 0},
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
			if tc.payload["id"] == deliveredReply {
				if _, err := rig.database.Pool.Exec(t.Context(), `
					with receipt as (
						insert into message_deliveries (message_id, attempt, delivery, session_id, envelope_id, state, requested_by)
						values ($1, 1, 'aside', $2, 'delivered-reply-envelope', 'sent', '{"kind":"user","id":"alice"}')
						returning message_id, attempt
					)
					insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_seq, addressee, reason, delivery, dedupe_id, state, settled_at)
					select 'message', message_id, 'session:' || $2, attempt, $3, $4, $2, 'direct', 'aside', message_id::text || ':aside', 'sent', now()
					from receipt
				`, deliveredReply, feedHolder, event.ID, event.Seq); err != nil {
					t.Fatal(err)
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
	rig.claim(t, feedRole, feedHolder, session.SessionEntry{Delivery: session.DeliveryConsumer})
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
		payload map[string]any
		copies  int
		follows bool
	}{
		{"person reply in its own thread", person, true, map[string]any{"reply_to": root}, 1, true},
		{"agent reply in its own thread", agent, false, map[string]any{"reply_to": root}, 1, true},
		{"answer to its comment in another thread", agent, false, map[string]any{"reply_to": otherRoot, "answers": answered}, 1, false},
		{"reply in its own thread after it left", person, true, map[string]any{"reply_to": leftRoot}, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			event := appendEvent(t, rig.database, rig.broker, model.Event{
				IssueKey: new(issue), Type: "comment.created", Actor: tc.actor, Notify: tc.notify, Payload: tc.payload,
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
	rig.claim(t, feedRole, feedHolder, session.SessionEntry{Delivery: session.DeliveryConsumer})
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
				Payload: map[string]any{"id": ask, "named_targets": []string{"role:" + feedRole, "session:" + feedHolder}},
			})
			if _, err := rig.database.Pool.Exec(t.Context(), `
				update events set published_destinations = coalesce($2::text[], '{}'),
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

func TestAFeedSummaryNormalizesAndBoundsTheFirstLineWithoutChangingThePayload(t *testing.T) {
	t.Parallel()
	body := "  Wrap\tthis  " + strings.Repeat("界", 160) + "\nOther detail"
	item, err := envelope(model.Event{
		ID: 1, Project: "TT", ProjectKey: new("TT"), Type: model.ControllerFeedEventType, Actor: model.ControllerFeedActor,
		Payload: model.ControllerFeedEventPayload{Project: "TT", Text: body},
	}, "", nil)
	if err != nil {
		t.Fatalf("encode the controller feed: %v", err)
	}
	const prefix = "TT controller feed: Wrap this "
	if want := prefix + strings.Repeat("界", 160-len(prefix)); item.PayloadSummary != want {
		t.Errorf("feed summary = %q, want a normalized first line of at most 160 runes (%q)", item.PayloadSummary, want)
	}
	var frame struct {
		Payload model.ControllerFeedEventPayload `json:"payload"`
	}
	if err := json.Unmarshal([]byte(item.Payload), &frame); err != nil {
		t.Fatalf("decode the controller feed: %v", err)
	}
	if frame.Payload.Text != body {
		t.Errorf("feed payload text = %q, want the complete unchanged body", frame.Payload.Text)
	}
}

func requireFeedRecipient(t *testing.T, rig *roleRig, event model.Event, state, holder string) {
	t.Helper()
	answer, err := SelectWriteDestinations(t.Context(), rig.deps(), []int64{event.ID})
	if err != nil {
		t.Fatalf("select the feed's write recipients: %v", err)
	}
	if len(answer) != 1 || len(answer[0].Subjects) != 0 || len(answer[0].Items) != 1 {
		t.Fatalf("write destinations = %+v, want one role and no owner subject", answer)
	}
	recipient := answer[0].Items[0]
	var sessionID string
	if recipient.SessionID != nil {
		sessionID = *recipient.SessionID
	}
	if recipient.Kind != "role" || recipient.ID != feedRole || recipient.State != state || sessionID != holder {
		t.Fatalf("write recipient = %s %s (%s) at %q, want role %s (%s) at %q",
			recipient.Kind, recipient.ID, recipient.State, sessionID, feedRole, state, holder)
	}
}

func requireFeedFrame(t *testing.T, item contracts.Envelope, event model.Event, dedupeKey string) model.ControllerFeedEventPayload {
	t.Helper()
	key := fmt.Sprintf("dispatch-%d", event.ID)
	if item.EventID != key || item.SourceEventID != fmt.Sprint(event.ID) || item.DedupeKey != dedupeKey ||
		item.Source != "dispatch" || item.SourceSession != "" || item.Topic != feedTopic {
		t.Fatalf("feed envelope = %+v, want Dispatch event %s under key %s on %s, with no source session", item, key, dedupeKey, feedTopic)
	}
	if item.PayloadSummary != "TT controller feed: Created TT-1: Test issue" {
		t.Fatalf("feed summary = %q, want the project's heading and first line only", item.PayloadSummary)
	}
	if !contracts.DispatchPayloadIsEvent([]byte(item.Payload)) {
		t.Fatalf("the edge's Dispatch reader did not recognize the feed: %s", item.Payload)
	}
	var frame struct {
		ID      int64                            `json:"id"`
		Type    string                           `json:"type"`
		Project string                           `json:"project"`
		Actor   model.Actor                      `json:"actor"`
		Notify  bool                             `json:"notify"`
		Quiet   *bool                            `json:"quiet"`
		Payload model.ControllerFeedEventPayload `json:"payload"`
	}
	if err := json.Unmarshal([]byte(item.Payload), &frame); err != nil {
		t.Fatalf("decode the feed frame: %v", err)
	}
	if frame.ID != event.ID || frame.Type != "controller.feed" || frame.Project != "TT" ||
		frame.Actor.Kind != "system" || frame.Actor.ID != "controller-feed" || !frame.Notify || frame.Quiet == nil || *frame.Quiet {
		t.Fatalf("feed frame = %s, want a non-quiet system event for project TT with notify set", item.Payload)
	}
	if frame.Payload.Project != "TT" || frame.Payload.Text != feedText || frame.Payload.Write.EventID != 42 ||
		frame.Payload.Write.EventType != "issue.created" || len(frame.Payload.Changes) != 2 || frame.Payload.Changes[1].Priority != "board" {
		t.Fatalf("feed payload = %s, want both changes and all lines of text with the source event", item.Payload)
	}
	return frame.Payload
}

func requireOneFeedForward(t *testing.T, rig *roleRig, recv *receiver, event model.Event) contracts.Envelope {
	t.Helper()
	if publishedAt(t, rig.database, event.ID) == nil {
		attempts, failure, _ := eventState(t, rig.database, event.ID)
		t.Fatalf("feed %d was not published: attempts %d, error %s", event.ID, attempts, publishFailure(failure))
	}
	if _, _, destinations := eventState(t, rig.database, event.ID); !slices.Equal(destinations, []string{feedTopic}) {
		t.Fatalf("published destinations = %v, want only %s", destinations, feedTopic)
	}
	forwards := recv.receivedNow(t, rig.client)
	if len(forwards) != 1 {
		t.Fatalf("holder received %d forwards, want one", len(forwards))
	}
	if copies := storedCopies(t, rig.client, recv.subject); copies != 1 {
		t.Fatalf("holder subject %s stores %d copies, want one", recv.subject, copies)
	}
	return forwards[0]
}

func TestAFeedCopyIsForwardedToTheControllerRoleHolder(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	seedProject(t, rig.database)
	if _, err := rig.database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'TT'`); err != nil {
		t.Fatalf("make the feed project private: %v", err)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee) values ('OTHER', 'Other', 'alice')`); err != nil {
		t.Fatalf("create the other project: %v", err)
	}
	rig.claim(t, feedRole, feedHolder, session.SessionEntry{Delivery: session.DeliveryConsumer})
	const otherRole, otherHolder = "legion-other-controller", "ses_other_controller"
	rig.claim(t, otherRole, otherHolder, session.SessionEntry{Delivery: session.DeliveryConsumer})
	other := rig.receiver(t, otherHolder)
	rig.silent(t, feedTopic)
	recv := rig.receiver(t, feedHolder)
	event := appendFeedCopy(t, rig, model.Actor{Kind: "user", ID: "alice"})

	outbox := holding(t, rig.deps())
	outbox.scan(t.Context(), unfenced{})
	outbox.scan(t.Context(), unfenced{})

	if got := storedCopies(t, rig.client, other.subject); got != 0 {
		t.Errorf("the other project's controller received %d copies, want none", got)
	}
	requireFeedRecipient(t, rig, event, "routed", feedHolder)

	item := requireOneFeedForward(t, rig, recv, event)
	requireFeedFrame(t, item, event, contracts.RoleForwardDedupePrefix+fmt.Sprintf("dispatch-%d", event.ID))
	if item.KeptAt != nil || len(keptCopies(t, rig.client, feedRole)) != 0 {
		t.Fatal("the live holder's feed should not take the kept lane")
	}
}

func TestAFeedCopyWaitsInDispatchWhileNoSessionHoldsTheRole(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	seedProject(t, rig.database)
	const previous = "ses_previous_feed_controller"
	if err := rig.sessions.Put(previous, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
		t.Fatalf("register the former controller: %v", err)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `
		insert into project_controllers (project_key, session, written_at, publication_revision, published_session)
		values ('TT', $1, now(), 1, $1)
	`, previous); err != nil {
		t.Fatalf("record the former controller in Dispatch: %v", err)
	}
	rig.silent(t, contracts.LegacyAgentSubject(previous))
	rig.silent(t, feedTopic)
	recv := rig.receiver(t, feedHolder)
	event := appendFeedCopy(t, rig, model.Actor{Kind: "user", ID: "alice"})
	requireFeedRecipient(t, rig, event, "pending", "")

	outbox := holding(t, rig.deps())
	outbox.scan(t.Context(), unfenced{})
	if publishedAt(t, rig.database, event.ID) != nil || len(keptCopies(t, rig.client, feedRole)) != 0 {
		t.Fatal("the vacant role's feed should remain unpublished in Dispatch, not in the kept lane")
	}
	rig.claim(t, feedRole, feedHolder, session.SessionEntry{Delivery: session.DeliveryConsumer})
	dueNow(t, rig.database, event.ID)
	outbox.scan(t.Context(), unfenced{})
	item := requireOneFeedForward(t, rig, recv, event)
	requireFeedFrame(t, item, event, contracts.RoleForwardDedupePrefix+fmt.Sprintf("dispatch-%d", event.ID))
	if item.KeptAt != nil {
		t.Fatal("the new holder received a kept copy, not the pending feed")
	}
}

func TestAFeedWaitsInDispatchWhenTheRecordedHolderIsGone(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	seedProject(t, rig.database)
	const previous = "ses_feed_controller_now_gone"
	rig.claimRegisteredAt(t, feedRole, previous, session.GoneHorizon+time.Minute)
	rig.silent(t, contracts.LegacyAgentSubject(previous))
	event := appendFeedCopy(t, rig, model.Actor{Kind: "user", ID: "alice"})
	outbox := holding(t, rig.deps())
	outbox.scan(t.Context(), unfenced{})
	if publishedAt(t, rig.database, event.ID) != nil || len(keptLane(t, rig.client, feedRole)) != 0 {
		t.Fatal("a gone holder's feed should remain unpublished in Dispatch, not in the kept lane")
	}
	recv := rig.receiver(t, feedHolder)
	rig.claim(t, feedRole, feedHolder, session.SessionEntry{Delivery: session.DeliveryConsumer})
	dueNow(t, rig.database, event.ID)
	outbox.scan(t.Context(), unfenced{})
	requireFeedFrame(t, requireOneFeedForward(t, rig, recv, event), event,
		contracts.RoleForwardDedupePrefix+fmt.Sprintf("dispatch-%d", event.ID))
}

func TestAFeedCopyWaitsForAnUnresponsiveHolder(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	seedProject(t, rig.database)
	rig.claimRegisteredAt(t, feedRole, feedHolder, session.LiveWindow+time.Minute)
	claim := rig.roleClaim(t, feedRole)
	recv := rig.receiver(t, feedHolder)
	event := appendFeedCopy(t, rig, model.Actor{Kind: "user", ID: "alice"})
	requireFeedRecipient(t, rig, event, "pending", feedHolder)

	outbox := holding(t, rig.deps())
	outbox.scan(t.Context(), unfenced{})

	attempts, failure, destinations := eventState(t, rig.database, event.ID)
	if publishedAt(t, rig.database, event.ID) != nil || attempts != 1 || !strings.Contains(publishFailure(failure), "unresponsive") || len(destinations) != 0 {
		t.Fatalf("feed attempts = %d, failure = %s, destinations = %v, want one pending attempt", attempts, publishFailure(failure), destinations)
	}
	if len(keptCopies(t, rig.client, feedRole)) != 0 || len(recv.receivedNow(t, rig.client)) != 0 {
		t.Fatal("the feed was kept or sent before its holder answered")
	}
	if got := rig.roleClaim(t, feedRole); got.HolderSessionID != claim.HolderSessionID || got.ClaimedAt != claim.ClaimedAt {
		t.Fatalf("claim after the attempt = %+v, want the existing claim %+v", got, claim)
	}
	if err := rig.sessions.Put(feedHolder, session.SessionEntry{MachineID: "test-machine", Delivery: session.DeliveryConsumer}); err != nil {
		t.Fatalf("refresh the existing holder: %v", err)
	}
	dueNow(t, rig.database, event.ID)
	outbox.scan(t.Context(), unfenced{})
	outbox.scan(t.Context(), unfenced{})

	item := requireOneFeedForward(t, rig, recv, event)
	requireFeedFrame(t, item, event, contracts.RoleForwardDedupePrefix+fmt.Sprintf("dispatch-%d", event.ID))
	if item.KeptAt != nil {
		t.Fatal("the retry should forward the pending event, not a kept copy")
	}
}

func TestAFeedCopyReachesNoOwnerTopicRouteOrFollower(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const route, follower = "ses_feed_issue_route", "ses_feed_ask_follower"
	seedIssue(t, rig.database, "TT-1", new("session:"+route))
	actor := model.Actor{Kind: "user", ID: "alice"}
	askID := seedAsk(t, rig.database, "TT-1", actor, "Which issue is first?")
	seedFollower(t, rig.database, askID, follower)
	rig.claim(t, feedRole, feedHolder, session.SessionEntry{Delivery: session.DeliveryConsumer})
	recv := rig.receiver(t, feedHolder)
	control := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new("TT-1"), Type: "ask.answered", Actor: actor,
		Payload: model.AskAnsweredEventPayload{AskEventPayload: model.NewAskEventPayload(model.Ask{
			ID: askID, IssueKey: new("TT-1"), Author: actor, Question: "Which issue is first?", State: "answered",
			Answer: &model.AskAnswer{User: actor.ID, Selected: []string{}, Text: new("TT-1 is first."), At: fixtureTime},
		}, model.ReferenceChanges{}, "")},
	})

	outbox := holding(t, rig.deps())
	outbox.scan(t.Context(), unfenced{})
	controlKey := fmt.Sprintf("dispatch-%d", control.ID)
	subjects := []string{
		"notifications.dispatch.issue.TT-1.ask.answered",
		"notifications.dispatch.issue.TT.TT-1.ask.answered",
		contracts.LegacyAgentSubject(route),
		contracts.LegacyAgentSubject(follower),
	}
	for _, subject := range subjects {
		if want := bus.ForwardMsgID(controlKey, subject); !slices.Equal(storedMsgIDs(t, rig.conn, subject), []string{want}) {
			t.Fatalf("ordinary-route control on %s did not store exactly the answer %s", subject, controlKey)
		}
	}
	ownerCopies := storedCopies(t, rig.client, "notifications.dispatch.>")

	rig.silent(t, "notifications.dispatch.>")
	rig.silent(t, feedTopic)
	event := appendFeedCopy(t, rig, actor)
	outbox.scan(t.Context(), unfenced{})

	requireOneFeedForward(t, rig, recv, event)
	for _, subject := range subjects[2:] {
		if want := bus.ForwardMsgID(controlKey, subject); !slices.Equal(storedMsgIDs(t, rig.conn, subject), []string{want}) {
			t.Errorf("%s did not store only the ordinary answer %s", subject, controlKey)
		}
	}
	if copies := storedCopies(t, rig.client, "notifications.dispatch.>"); copies != ownerCopies {
		t.Errorf("owner topics store %d copies, want just the %d ordinary copies", copies, ownerCopies)
	}
}

func TestAFeedCopyCausedByTheControllerReachesIt(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	seedProject(t, rig.database)
	rig.claim(t, feedRole, feedHolder, session.SessionEntry{Delivery: session.DeliveryConsumer})
	recv := rig.receiver(t, feedHolder)
	actor := model.Actor{Kind: "session", ID: feedHolder}
	event := appendFeedCopy(t, rig, actor)

	holding(t, rig.deps()).scan(t.Context(), unfenced{})

	item := requireOneFeedForward(t, rig, recv, event)
	payload := requireFeedFrame(t, item, event, contracts.RoleForwardDedupePrefix+fmt.Sprintf("dispatch-%d", event.ID))
	if !payload.Write.Actor.SameAs(actor) {
		t.Fatalf("recorded write actor = %+v, want the controller %+v", payload.Write.Actor, actor)
	}
	if got, want := storedMsgIDs(t, rig.conn, recv.subject), bus.ForwardMsgID(item.DedupeKey, recv.subject); !slices.Equal(got, []string{want}) {
		t.Fatalf("forward message IDs = %v, want only %s", got, want)
	}
}

func TestAFeedCopyReachesAControllerAfterFourHoursOfVacancy(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newRoleRig(t)
	seedProject(t, rig.database)
	recv := rig.receiver(t, feedHolder)
	event := appendFeedCopy(t, rig, model.Actor{Kind: "user", ID: "alice"})
	outbox := holding(t, rig.deps())
	outbox.scan(ctx, unfenced{})

	now := event.CreatedAt
	for hour := 1; hour <= 4; hour++ {
		now = now.Add(time.Hour)
		if lane := keptLane(t, rig.client, feedRole); len(lane) == hour {
			notice := expiryNoticeOf(t, feedRole, lane[len(lane)-1])
			notice.KeptAt = now.Add(-time.Hour).UnixMilli()
			notice.DroppedAt = now.UnixMilli()
			if err := rig.client.PublishKeptCopyExpiry(ctx, notice); err != nil {
				t.Fatalf("expire controller feed at hour %d: %v", hour, err)
			}
			outbox.passKeptExpiries(ctx, unfenced{})
		}
		dueNow(t, rig.database, event.ID)
		outbox.scan(ctx, unfenced{})
	}
	if _, _, destinations := eventState(t, rig.database, event.ID); len(destinations) != 0 || publishedAt(t, rig.database, event.ID) != nil {
		t.Errorf("four hours without a holder: destinations %v; want an unpublished feed", destinations)
	}

	rig.claim(t, feedRole, feedHolder, session.SessionEntry{Delivery: session.DeliveryConsumer})
	dueNow(t, rig.database, event.ID)
	outbox.scan(ctx, unfenced{})
	outbox.scan(ctx, unfenced{})
	item := requireOneFeedForward(t, rig, recv, event)
	requireFeedFrame(t, item, event, contracts.RoleForwardDedupePrefix+fmt.Sprintf("dispatch-%d", event.ID))
}

func TestAnUnreadControllerTakeoverCopyReachesALaterHolder(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newRoleRig(t)
	seedProject(t, rig.database)
	const previous = "ses_controller_before_takeover"
	rig.claim(t, feedRole, previous, session.SessionEntry{Delivery: session.DeliveryConsumer})
	first := rig.receiver(t, previous)
	actor := model.Actor{Kind: "user", ID: "alice"}
	event := appendFeedCopy(t, rig, actor)
	outbox := holding(t, rig.deps())
	outbox.scan(ctx, unfenced{})
	taken := requireOneFeedForward(t, rig, first, event)

	ordinary := appendFeedCopy(t, rig, actor)
	outbox.scan(ctx, unfenced{})
	if publishedAt(t, rig.database, ordinary.ID) == nil {
		t.Fatal("control feed was not sent to the previous holder")
	}
	rig.claimRegisteredAt(t, feedRole, previous, session.GoneHorizon+time.Minute)
	taken.DedupeKey = "agent.takeover.0123456789abcdef0123456789abcdef"
	if err := rig.client.PublishStoredAs(ctx, bus.KeptRoleSubject(feedRole), taken, "feed-takeover-copy"); err != nil {
		t.Fatalf("store the listener's unread takeover copy: %v", err)
	}
	now := event.CreatedAt
	var unreadExpiry bus.KeptCopyExpiry
	for hour := 1; hour <= 4; hour++ {
		now = now.Add(time.Hour)
		if lane := keptLane(t, rig.client, feedRole); len(lane) == hour {
			notice := expiryNoticeOf(t, feedRole, lane[len(lane)-1])
			notice.KeptAt = now.Add(-time.Hour).UnixMilli()
			notice.DroppedAt = now.UnixMilli()
			if hour == 1 {
				unreadExpiry = notice
			}
			if err := rig.client.PublishKeptCopyExpiry(ctx, notice); err != nil {
				t.Fatalf("expire the takeover copy at hour %d: %v", hour, err)
			}
		}
		outbox.passKeptExpiries(ctx, unfenced{})
	}
	if n := undeliveredCount(t, rig.database, event.ID); n != 0 {
		t.Errorf("the unread takeover copy ended with %d terminal receipts while the role was vacant", n)
	}
	data, err := json.Marshal(unreadExpiry)
	if err != nil {
		t.Fatalf("encode the repeated expiry notice: %v", err)
	}
	if _, err := rig.client.JS().Publish(bus.KeptExpiredSubject(feedRole), data, natsgo.MsgId("another-listener-reports-the-same-feed-expiry")); err != nil {
		t.Fatalf("publish the same notice under a distinct message identity: %v", err)
	}
	outbox.passKeptExpiries(ctx, unfenced{})
	if rows := expiryRows(t, rig.database, event.ID, feedRole); len(rows) != 1 || rows[0].settled {
		t.Fatalf("the same unread copy produced expiry debt %+v, want one pending row", rows)
	}
	if err := rig.client.JS().DeleteMsg(bus.Stream, unreadExpiry.Sequence); err != nil {
		t.Fatalf("let the stream lose the verified takeover frame: %v", err)
	}

	recv := rig.receiver(t, feedHolder)
	rig.claim(t, feedRole, feedHolder, session.SessionEntry{Delivery: session.DeliveryConsumer})
	if _, err := rig.database.Pool.Exec(ctx, `update outbox_role_copy_expiries
		set next_attempt_at = now() where event_id = $1 and settled_at is null`, event.ID); err != nil {
		t.Fatalf("make the previously recorded takeover expiry due after the claim: %v", err)
	}
	dueNow(t, rig.database, event.ID)
	outbox.passKeptExpiries(ctx, unfenced{})
	outbox.scan(ctx, unfenced{})
	outbox.passKeptExpiries(ctx, unfenced{})
	item := requireOneFeedForward(t, rig, recv, event)
	requireFeedFrame(t, item, event, contracts.RoleForwardDedupeKey(taken, feedHolder))
	if item.PayloadSummary != taken.PayloadSummary {
		t.Errorf("reconstructed summary = %q, want original %q", item.PayloadSummary, taken.PayloadSummary)
	}
	if copies := storedCopies(t, rig.client, "notifications.dispatch.project.TT.controller.feed"); copies != 0 {
		t.Errorf("the project owner subject stored %d feed copies; want none", copies)
	}
	if publishedAt(t, rig.database, ordinary.ID) == nil {
		t.Fatal("the control feed without an unread takeover copy was reopened")
	}
}

func TestAVacantControllerFeedBacklogDoesNotBlockItsProjectEvents(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	seedProject(t, rig.database)
	actor := model.Actor{Kind: "user", ID: "alice"}
	event := appendFeedCopy(t, rig, actor)
	writes := make([]model.Event, 0, batchSize+1)
	for range batchSize {
		writes = append(writes, model.Event{
			ProjectKey: new("TT"), Type: model.ControllerFeedEventType, Actor: model.ControllerFeedActor, Payload: event.Payload,
		})
	}
	appendEvents(t, rig.database, rig.broker, writes...)
	outbox := holding(t, rig.deps())
	outbox.scan(t.Context(), unfenced{})
	if _, err := rig.database.Pool.Exec(t.Context(), `update events
		set next_attempt_at = now() + interval '1 hour'
		where project_key = 'TT' and type = 'controller.feed' and published_at is null`); err != nil {
		t.Fatalf("hold back the first window of controller feeds: %v", err)
	}
	writes = append(writes, model.Event{
		ProjectKey: new("TT"), Type: "project.updated", Actor: actor, Payload: map[string]any{"name": "Renamed"},
	})
	appended := appendEvents(t, rig.database, rig.broker, writes...)
	control := appended[len(appended)-1]
	outbox.scan(t.Context(), unfenced{})
	if publishedAt(t, rig.database, event.ID) != nil {
		t.Error("the vacant project's first feed did not remain pending")
	}
	const subject = "notifications.dispatch.project.TT.project.updated"
	key := fmt.Sprintf("dispatch-%d", control.ID)
	if got := storedMsgIDs(t, rig.conn, subject); !slices.Equal(got, []string{bus.ForwardMsgID(key, subject)}) {
		t.Fatalf("ordinary project event %s stored %v on %s; want exactly its ordinary copy", key, got, subject)
	}
}
