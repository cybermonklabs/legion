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
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
	if attempts, failure, _ := eventState(t, rig.database, event.ID); attempts != 0 || failure != nil ||
		publishedAt(t, rig.database, event.ID) != nil || len(keptLane(t, rig.client, feedRole)) != 0 {
		t.Fatalf("a gone holder left attempts=%d, error=%s; want the feed pending only in Dispatch", attempts, publishFailure(failure))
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

	// Advance the listener's expiry clock an hour at a time. If this build stores
	// a keep, report that copy's expiry as the listener does, using its real stream
	// identity. If it leaves delivery in Dispatch, make its next retry due.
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
	if attempts, failure, destinations := eventState(t, rig.database, event.ID); attempts != 0 ||
		len(destinations) != 0 || publishedAt(t, rig.database, event.ID) != nil {
		t.Errorf("four hours without a holder: attempts %d, failure %s, destinations %v; want an unpublished feed with no failed attempts",
			attempts, publishFailure(failure), destinations)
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

	// Only the first event had an unread takeover copy. The second has no expiry evidence.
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
	// Keep the first window in the future while a full input budget of later feeds is due.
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

func TestTheOutboxSeeksBothDeliveryLanesWithoutWalkingTheOther(t *testing.T) {
	t.Parallel()
	for _, fixture := range []struct {
		name       string
		feedEvents int
	}{{"no feed", 0}, {"mixed backlog", 8000}} {
		t.Run(fixture.name, func(t *testing.T) {
			ctx := t.Context()
			database := storetest.Open(t)
			seedProject(t, database)
			if _, err := database.Pool.Exec(ctx, `
				insert into events (project_key, seq, type, actor, payload, notify, next_attempt_at)
				select 'TT', n, case when n <= $1 then 'controller.feed' else 'project.updated' end,
					'{"kind":"system","id":"fixture"}', '{}', false,
					case when n % 2 = 0 then now() - interval '1 minute' end
				from generate_series(1, $1::int + 8000) n
			`, fixture.feedEvents); err != nil {
				t.Fatalf("write fresh and retry backlogs: %v", err)
			}
			if _, err := database.Pool.Exec(ctx, "analyze events"); err != nil {
				t.Fatalf("analyze the backlog: %v", err)
			}
			var raw []byte
			if err := database.Pool.QueryRow(ctx, "explain (analyze, buffers, format json) "+readBatchSQL,
				batchSize, []string{}, model.RecordEventTypes, recordLanePrefix, controllerFeedLanePrefix).Scan(&raw); err != nil {
				t.Fatalf("explain the live batch query: %v", err)
			}
			var explanation []struct{ Plan planNode }
			if err := json.Unmarshal(raw, &explanation); err != nil || len(explanation) != 1 {
				t.Fatalf("decode the live batch plan: %v: %s", err, raw)
			}
			t.Logf("claim plan with %d feeds and 8000 ordinary events:\n%s", fixture.feedEvents, raw)
			indexes := make(map[string]int)
			explanation[0].Plan.walk(func(node planNode) {
				if node.Relation == "events" && (node.NodeType == "Seq Scan" || node.RemovedByFilter >= batchSize) {
					t.Errorf("unbounded event read: %s on %s removed %.0f rows", node.NodeType, node.Index, node.RemovedByFilter)
				}
				indexes[node.Index]++
			})
			if indexes["events_outbox_delivery_lane_fresh"] == 0 || indexes["events_outbox_delivery_lane_due"] == 0 ||
				indexes["events_outbox_delivery_lane_owner"] == 0 {
				t.Errorf("batch did not seek the fresh, retry and owner prefixes: indexes %v", indexes)
			}
			items, _, _, err := readBatch(ctx, Deps{Store: database, lanes: newLanes(nil)})
			if err != nil {
				t.Fatalf("claim the fixture's due events: %v", err)
			}
			var ordinary, feeds int
			for _, item := range items {
				if item.event.Type == model.ControllerFeedEventType {
					feeds++
				} else {
					ordinary++
				}
			}
			if ordinary == 0 || (feeds > 0) != (fixture.feedEvents > 0) || ordinary+feeds != batchSize {
				t.Errorf("batch read %d ordinary and %d feed rows; want %d total with ordinary rows and feeds only when seeded", ordinary, feeds, batchSize)
			}
		})
	}
}

func TestADueRetryDoesNotWalkTheOtherDeliveryLane(t *testing.T) {
	t.Parallel()
	for _, fixture := range []struct {
		name       string
		sparseType string
		denseType  string
	}{
		{"ordinary retry behind many due feeds", "project.updated", model.ControllerFeedEventType},
		{"feed retry behind many due ordinary events", model.ControllerFeedEventType, "project.updated"},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			ctx := t.Context()
			database := storetest.Open(t)
			seedProject(t, database)
			// Place the single sparse event last in retry order, but give it the first id
			// so it is selected by the send budget once the retry query finds it.
			if _, err := database.Pool.Exec(ctx, `
				insert into events (project_key, seq, type, actor, payload, notify, next_attempt_at)
				select 'TT', n, case when n = 1 then $1 else $2 end,
					'{"kind":"system","id":"fixture"}', '{}', false,
					now() - case when n = 1 then interval '1 minute' else interval '2 minutes' end
				from generate_series(1, 4001) n order by n
			`, fixture.sparseType, fixture.denseType); err != nil {
				t.Fatalf("write the due retry backlog: %v", err)
			}
			var sparseID int64
			if err := database.Pool.QueryRow(ctx, `select id from events where type = $1`, fixture.sparseType).Scan(&sparseID); err != nil {
				t.Fatalf("read the sparse retry's identity: %v", err)
			}
			if _, err := database.Pool.Exec(ctx, "analyze events"); err != nil {
				t.Fatalf("analyze the due backlog: %v", err)
			}
			var raw []byte
			if err := database.Pool.QueryRow(ctx, "explain (analyze, buffers, format json) "+readBatchSQL,
				batchSize, []string{}, model.RecordEventTypes, recordLanePrefix, controllerFeedLanePrefix).Scan(&raw); err != nil {
				t.Fatalf("explain the live batch query: %v", err)
			}
			var explanation []struct{ Plan planNode }
			if err := json.Unmarshal(raw, &explanation); err != nil || len(explanation) != 1 {
				t.Fatalf("decode the live batch plan: %v: %s", err, raw)
			}
			t.Logf("claim plan with one due %s and 4000 due %s:\n%s", fixture.sparseType, fixture.denseType, raw)
			var eventScans int
			explanation[0].Plan.walk(func(node planNode) {
				if node.Relation != "events" {
					return
				}
				eventScans++
				if node.NodeType == "Seq Scan" || node.RemovedByFilter != 0 {
					t.Errorf("retry batch walks the other lane: %s on %s removed %.0f rows", node.NodeType, node.Index, node.RemovedByFilter)
				}
			})
			if eventScans == 0 {
				t.Fatal("the plan contained no scans of events")
			}
			items, _, _, err := readBatch(ctx, Deps{Store: database, lanes: newLanes(nil)})
			if err != nil {
				t.Fatalf("claim the due retry fixtures: %v", err)
			}
			var sparse, dense int
			for _, item := range items {
				switch {
				case item.event.ID == sparseID && item.event.Type == fixture.sparseType:
					sparse++
				case item.event.Type == fixture.denseType:
					dense++
				}
			}
			if sparse != 1 || dense != batchSize-1 {
				t.Errorf("selected %d sparse and %d dense retries; want one exact sparse retry %d and %d dense retries",
					sparse, dense, sparseID, batchSize-1)
			}
		})
	}
}
