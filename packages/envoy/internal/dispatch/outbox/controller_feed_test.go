package outbox

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames/subjectnamestest"
	"github.com/sjawhar/envoy/roleresolution"
	"github.com/sjawhar/envoy/roleresolution/roleresolutiontest"
	"github.com/sjawhar/envoy/sessiontiming"
	"github.com/sjawhar/envoy/testnatsstream"
)

const (
	feedRole   = "legion-tt-controller"
	feedHolder = "ses_feed_controller"
	feedText   = "Created TT-1: Test issue\nTT-1 now serves board"
)

var feedTopic = subjectnamestest.RoleTopic(feedRole)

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
	answer, err := SelectWriteDestinations(t.Context(), t.Context, rig.deps(), []int64{event.ID})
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
	rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{Delivery: roleresolutiontest.DeliveryConsumer})
	const otherRole, otherHolder = "legion-other-controller", "ses_other_controller"
	rig.claim(t, otherRole, otherHolder, roleresolution.SessionEntry{Delivery: roleresolutiontest.DeliveryConsumer})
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

func TestAMarkedFeedGoesByItsRowAndAnUnmarkedOneByTheLookupEachToTheControllerOnce(t *testing.T) {
	t.Parallel()
	for _, written := range []struct {
		name   string
		marked bool
	}{
		{"its write recorded its row", true},
		{"its write recorded none", false},
	} {
		t.Run(written.name, func(t *testing.T) {
			t.Parallel()
			rig := newRoleRig(t)
			seedProject(t, rig.database)
			rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{Delivery: roleresolutiontest.DeliveryConsumer})
			rig.silent(t, feedTopic)
			recv := rig.receiver(t, feedHolder)
			if !written.marked {
				rig.broker.LeaveRecipients()
			}
			event := appendFeedCopy(t, rig, model.Actor{Kind: "user", ID: "alice"})
			row := storetest.RecipientRow{Kind: model.RecipientKindRole, Addressee: feedRole, Reason: model.RecipientReasonController, Place: 1, AtCommit: written.marked}
			if written.marked {
				if got := storetest.ReadRecipientRows(t, rig.database, []int64{event.ID})[event.ID]; !slices.Equal(got, []storetest.RecipientRow{row}) {
					t.Fatalf("the feed's write recorded the rows %+v, want its project's controller role alone, %+v", got, row)
				}
			}

			outbox := holding(t, rig.deps())
			outbox.scan(t.Context(), unfenced{})
			outbox.scan(t.Context(), unfenced{})

			item := requireOneFeedForward(t, rig, recv, event)
			requireFeedFrame(t, item, event, contracts.RoleForwardDedupePrefix+fmt.Sprintf("dispatch-%d", event.ID))
			if got := storetest.ReadRecipientRows(t, rig.database, []int64{event.ID})[event.ID]; !slices.Equal(got, []storetest.RecipientRow{row}) {
				t.Errorf("the sent feed has the rows %+v, want %+v", got, row)
			}
		})
	}
}

func TestAFeedCopyWaitsInDispatchWhileNoSessionHoldsTheRole(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	seedProject(t, rig.database)
	const previous = "ses_previous_feed_controller"
	if err := rig.sessions.Put(previous, roleresolution.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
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
	rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{Delivery: roleresolutiontest.DeliveryConsumer})
	dueNow(t, rig.database, event.ID)
	outbox.scan(t.Context(), unfenced{})
	item := requireOneFeedForward(t, rig, recv, event)
	requireFeedFrame(t, item, event, contracts.RoleForwardDedupePrefix+fmt.Sprintf("dispatch-%d", event.ID))
	if item.KeptAt != nil {
		t.Fatal("the new holder received a kept copy, not the pending feed")
	}
}

func TestAFeedThatWaitedWithNoMarkReachesTheControllerThatTakesTheRoleAfterTheMigration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newRoleRig(t)
	seedProject(t, rig.database)
	event := appendFeedCopy(t, rig, model.Actor{Kind: "user", ID: "alice"})
	storetest.ForgetRecipients(t, rig.database, event.ID)
	if _, err := rig.database.Pool.Exec(ctx, `delete from schema_migrations where version = 20270102054500`); err != nil {
		t.Fatalf("take back that the migration of the waiting feeds ran: %v", err)
	}
	if err := rig.database.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	want := []storetest.RecipientRow{{Kind: model.RecipientKindRole, Addressee: feedRole, Reason: model.RecipientReasonController, Place: 1}}
	if got := storetest.ReadRecipientRows(t, rig.database, []int64{event.ID})[event.ID]; !slices.Equal(got, want) {
		t.Fatalf("the migration gave the waiting feed the rows %+v, want %+v", got, want)
	}

	recv := rig.receiver(t, feedHolder)
	rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{Delivery: roleresolutiontest.DeliveryConsumer})
	holding(t, rig.deps()).scan(ctx, unfenced{})
	requireFeedFrame(t, requireOneFeedForward(t, rig, recv, event), event,
		contracts.RoleForwardDedupePrefix+fmt.Sprintf("dispatch-%d", event.ID))
}

func TestAFeedWaitsInDispatchWhenTheRecordedHolderIsGone(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	seedProject(t, rig.database)
	const previous = "ses_feed_controller_now_gone"
	rig.claimRegisteredAt(t, feedRole, previous, roleresolution.GoneHorizon+time.Minute)
	rig.silent(t, contracts.LegacyAgentSubject(previous))
	event := appendFeedCopy(t, rig, model.Actor{Kind: "user", ID: "alice"})
	outbox := holding(t, rig.deps())
	outbox.scan(t.Context(), unfenced{})
	if publishedAt(t, rig.database, event.ID) != nil || len(keptLane(t, rig.client, feedRole)) != 0 {
		t.Fatal("a gone holder's feed should remain unpublished in Dispatch, not in the kept lane")
	}
	recv := rig.receiver(t, feedHolder)
	rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{Delivery: roleresolutiontest.DeliveryConsumer})
	dueNow(t, rig.database, event.ID)
	outbox.scan(t.Context(), unfenced{})
	requireFeedFrame(t, requireOneFeedForward(t, rig, recv, event), event,
		contracts.RoleForwardDedupePrefix+fmt.Sprintf("dispatch-%d", event.ID))
}

func TestAFeedCopyWaitsForAnUnresponsiveHolder(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	seedProject(t, rig.database)
	rig.claimRegisteredAt(t, feedRole, feedHolder, sessiontiming.LiveWindow+time.Minute)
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
	if err := rig.sessions.Put(feedHolder, roleresolution.SessionEntry{MachineID: "test-machine", Delivery: roleresolutiontest.DeliveryConsumer}); err != nil {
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
	rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{Delivery: roleresolutiontest.DeliveryConsumer})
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
		"notifications.dispatch.issue.TT.TT-1.ask.answered",
		contracts.LegacyAgentSubject(route),
		contracts.LegacyAgentSubject(follower),
	}
	for _, subject := range subjects {
		if want := envoybustest.ForwardMsgID(controlKey, subject); !slices.Equal(storedMsgIDs(t, rig.conn, subject), []string{want}) {
			t.Fatalf("ordinary-route control on %s did not store exactly the answer %s", subject, controlKey)
		}
	}
	ownerCopies := storedCopies(t, rig.client, "notifications.dispatch.>")

	rig.silent(t, "notifications.dispatch.>")
	rig.silent(t, feedTopic)
	event := appendFeedCopy(t, rig, actor)
	outbox.scan(t.Context(), unfenced{})

	requireOneFeedForward(t, rig, recv, event)
	for _, subject := range subjects[1:] {
		if want := envoybustest.ForwardMsgID(controlKey, subject); !slices.Equal(storedMsgIDs(t, rig.conn, subject), []string{want}) {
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
	rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{Delivery: roleresolutiontest.DeliveryConsumer})
	recv := rig.receiver(t, feedHolder)
	actor := model.Actor{Kind: "session", ID: feedHolder}
	event := appendFeedCopy(t, rig, actor)

	holding(t, rig.deps()).scan(t.Context(), unfenced{})

	item := requireOneFeedForward(t, rig, recv, event)
	payload := requireFeedFrame(t, item, event, contracts.RoleForwardDedupePrefix+fmt.Sprintf("dispatch-%d", event.ID))
	if !payload.Write.Actor.SameAs(actor) {
		t.Fatalf("recorded write actor = %+v, want the controller %+v", payload.Write.Actor, actor)
	}
	if got, want := storedMsgIDs(t, rig.conn, recv.subject), envoybustest.ForwardMsgID(item.DedupeKey, recv.subject); !slices.Equal(got, []string{want}) {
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

	rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{Delivery: roleresolutiontest.DeliveryConsumer})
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
	rig.claim(t, feedRole, previous, roleresolution.SessionEntry{Delivery: roleresolutiontest.DeliveryConsumer})
	first := rig.receiver(t, previous)
	actor := model.Actor{Kind: "user", ID: "alice"}
	event := appendFeedCopy(t, rig, actor)
	outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
	outbox.scan(ctx, unfenced{})
	taken := requireOneFeedForward(t, rig, first, event)

	ordinary := appendFeedCopy(t, rig, actor)
	outbox.scan(ctx, unfenced{})
	if publishedAt(t, rig.database, ordinary.ID) == nil {
		t.Fatal("control feed was not sent to the previous holder")
	}
	rig.claimRegisteredAt(t, feedRole, previous, roleresolution.GoneHorizon+time.Minute)
	taken.DedupeKey = "agent.takeover.0123456789abcdef0123456789abcdef"
	if err := rig.client.PublishStoredAs(ctx, envoybustest.KeptRoleSubject(feedRole), taken, "feed-takeover-copy"); err != nil {
		t.Fatalf("store the listener's unread takeover copy: %v", err)
	}
	now := event.CreatedAt
	var unreadExpiry envoybustest.KeptCopyExpiry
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
		t.Errorf("the unread takeover copy ended with %d undelivered comments while the role was vacant", n)
	}
	data, err := json.Marshal(unreadExpiry)
	if err != nil {
		t.Fatalf("encode the repeated expiry notice: %v", err)
	}
	if _, err := rig.client.JS().Publish(envoybustest.KeptExpiredSubject(feedRole), data, natsgo.MsgId("another-listener-reports-the-same-feed-expiry")); err != nil {
		t.Fatalf("publish the same notice under a distinct message identity: %v", err)
	}
	outbox.passKeptExpiries(ctx, unfenced{})
	if rows := expiryRows(t, rig.database, event.ID, feedRole); len(rows) != 1 || rows[0].settled {
		t.Fatalf("the same unread copy produced expiry debt %+v, want one pending row", rows)
	}
	if err := rig.client.JS().DeleteMsg(testnatsstream.NotificationsStream, unreadExpiry.Sequence); err != nil {
		t.Fatalf("let the stream lose the verified takeover frame: %v", err)
	}

	recv := rig.receiver(t, feedHolder)
	rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{Delivery: roleresolutiontest.DeliveryConsumer})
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
	if _, err := rig.database.Pool.Exec(t.Context(), `update event_delivery_state
		set next_attempt_at = now() + interval '1 hour'
		where published_at is null and id in (select id from events where project_key = 'TT' and type = 'controller.feed')`); err != nil {
		t.Fatalf("hold back the first window of controller feeds: %v", err)
	}
	writes = append(writes, model.Event{
		ProjectKey: new("TT"), Type: "project.updated", Actor: actor, Payload: model.ProjectUpdatedEventPayload{Project: model.Project{Name: "Renamed"}},
	})
	appended := appendEvents(t, rig.database, rig.broker, writes...)
	control := appended[len(appended)-1]
	outbox.scan(t.Context(), unfenced{})
	if publishedAt(t, rig.database, event.ID) != nil {
		t.Error("the vacant project's first feed did not remain pending")
	}
	const subject = "notifications.dispatch.project.TT.project.updated"
	key := fmt.Sprintf("dispatch-%d", control.ID)
	if got := storedMsgIDs(t, rig.conn, subject); !slices.Equal(got, []string{envoybustest.ForwardMsgID(key, subject)}) {
		t.Fatalf("ordinary project event %s stored %v on %s; want exactly its ordinary copy", key, got, subject)
	}
}
