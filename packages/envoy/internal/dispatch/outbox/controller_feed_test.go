package outbox

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/session"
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
			"in_reply_to": rootMessage, "target": "session:" + agent.ID, "thread_target": "session:" + agent.ID,
		}, 1},
		{"message reply already targets its controller author", "message.answered", person, false, map[string]any{
			"in_reply_to": rootMessage, "target": "session:" + feedHolder, "thread_target": "session:" + feedHolder,
		}, 0},
		{"targeted message reply does not copy incidental thread root", "message.answered", person, false, map[string]any{
			"in_reply_to": messageReply, "target": "session:" + agent.ID, "thread_target": "session:" + agent.ID,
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
