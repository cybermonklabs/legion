package outbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames/subjectnamestest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/roleresolution"
	"github.com/sjawhar/envoy/roleresolution/roleresolutiontest"
	"github.com/sjawhar/envoy/sessiontiming"
	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/envoy/topology"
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

func requireFeedAbsentFromWriteRecipients(t *testing.T, rig *roleRig, event model.Event) {
	t.Helper()
	answer, err := SelectWriteDestinations(t.Context(), t.Context, rig.deps(), []int64{event.ID})
	if err != nil {
		t.Fatalf("select the feed's write recipients: %v", err)
	}
	if len(answer) != 1 || answer[0].Event.ID != event.ID || len(answer[0].Subjects) != 0 || len(answer[0].Items) != 0 {
		t.Fatalf("write destinations = %+v, want the entry for event %d without a recipient or owner subject", answer, event.ID)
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
	requireFeedAbsentFromWriteRecipients(t, rig, event)

	item := requireOneFeedForward(t, rig, recv, event)
	requireFeedFrame(t, item, event, contracts.RoleForwardDedupePrefix+fmt.Sprintf("dispatch-%d", event.ID))
	if item.KeptAt != nil || len(keptCopies(t, rig.client, feedRole)) != 0 {
		t.Fatal("the live holder's feed should not take the kept lane")
	}
}

func TestAControllerFeedRecordsTheRoleServicesExactPlacement(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newRoleRig(t)
	seedProject(t, rig.database)
	const actual = "ses_feed_actual_holder"
	rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{Delivery: roleresolutiontest.DeliveryConsumer})
	sender := &toldRoles{}
	deps := rig.deps()
	deps.RoleSender = sender
	outbox := holding(t, deps)
	for _, holder := range []string{actual, ""} {
		event := appendFeedCopy(t, rig, model.Actor{Kind: "user", ID: "alice"})
		item, err := envelope(event, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		item.Topic = feedTopic
		if holder != "" {
			subject := contracts.LegacyAgentSubject(holder)
			item.DedupeKey = contracts.RoleForwardDedupeKey(item, holder)
			if err := rig.client.PublishStoredAs(ctx, subject, item, bus.ForwardMsgID(item.DedupeKey, subject)); err != nil {
				t.Fatalf("store the frame before the replayed service answer: %v", err)
			}
		}
		sender.tell(rolesend.Answer{Outcome: rolesend.Delivered, EventID: item.EventID, Holder: holder})
		outbox.scan(ctx, unfenced{})

		var due controllerFeedPlacement
		if err := rig.database.Pool.QueryRow(ctx, `
			select holder_session, sent_since from outbox_controller_feeds
			where event_id = $1 and accepted_at is null
		`, event.ID).Scan(&due.holder, &due.at); err != nil {
			t.Fatalf("read outstanding feed custody for event %d: %v", event.ID, err)
		}
		if due.holder != holder {
			t.Fatalf("outstanding feed custody holder = %q, want %q", due.holder, holder)
		}
		if holder != "" {
			retained, err := retainedControllerFeed(ctx, rig.client, bus.ControllerFeedReceiptIDs(item), event.Project, due.holder, due.at)
			if err != nil || !retained {
				t.Fatalf("find the exact stored frame from %s on %q: found %t, error %v", due.at, due.holder, retained, err)
			}
		}
	}
}

func TestARefusedControllerFeedSendsOneManifestForTheWholeStoredCascade(t *testing.T) {
	t.Parallel()
	t.Run("storage fits but relay does not", func(t *testing.T) {
		testControllerFeedManifest(t, true)
	})
	t.Run("storage does not fit", func(t *testing.T) {
		testControllerFeedManifest(t, false)
	})
}

func testControllerFeedManifest(t *testing.T, fitsStorage bool) {
	t.Helper()
	const limit = 64 << 10
	_, url := testnats.StartConfig(t, fmt.Sprintf("max_payload: %d\n", limit), []string{"-js"}, true)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	client, err := envoybustest.Connect([]string{url})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	rig := newRoleRigOn(t, url, client, testnats.Connect(t, url))
	seedProject(t, rig.database)
	rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{Delivery: roleresolutiontest.DeliveryConsumer})
	recv := rig.receiver(t, feedHolder)
	want := model.ControllerFeedEventPayload{
		Project: "TT",
		Write:   model.ControllerFeedWrite{EventType: "issue.updated", EventID: 42, Actor: model.Actor{Kind: "user", ID: "alice"}},
	}
	var lines []string
	changes := 280
	if fitsStorage {
		changes = 120
	}
	for i := 1; i <= changes; i++ {
		key := fmt.Sprintf("TT-%d", i)
		title := fmt.Sprintf("Issue %03d %s", i, strings.Repeat("work ", 18))
		want.Changes = append(want.Changes, model.ControllerFeedChange{
			Kind: "level", Issue: key, Title: title, Field: "resolved_priority", Before: new("2"), After: new("1"),
		})
		lines = append(lines, fmt.Sprintf("Resolved priority of %s %q changed from P2 to P1.", key, title))
	}
	want.Text = strings.Join(lines, "\n")
	input := model.Event{
		ProjectKey: new("TT"), Project: "TT", Type: model.ControllerFeedEventType, Actor: model.ControllerFeedActor,
	}
	const probeHolder = "ses_size_controller"
	probe := &natsgo.Msg{Subject: contracts.LegacyAgentSubject(probeHolder)}
	encodeForward := func(item contracts.Envelope) {
		t.Helper()
		probe.Header = natsgo.Header{
			natsgo.ExpectedStreamHdr: {bus.Stream},
			natsgo.MsgIdHdr:          {bus.ForwardMsgID(item.DedupeKey, probe.Subject)},
		}
		data, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		probe.Data = data
	}
	if fitsStorage {
		sample := input
		sample.ID, sample.Seq, sample.CreatedAt, sample.Notify, sample.Payload = 1, 1, fixtureTime, true, want
		item, err := envelope(sample, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		item.Topic, item.DedupeKey = feedTopic, contracts.RoleForwardDedupeKey(item, feedHolder)
		encodeForward(item)
		padding := limit - 24 - bus.MessageBytes(probe)
		if padding <= 0 {
			t.Fatalf("base fixture uses %d bytes, leaving %d for padding", bus.MessageBytes(probe), padding)
		}
		want.Text += strings.Repeat("p", padding)
	}
	input.Payload = want
	event := appendEvent(t, rig.database, rig.broker, input)
	item, err := envelope(event, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	item.Topic = feedTopic
	dedupe := contracts.RoleForwardDedupeKey(item, feedHolder)
	full := item
	full.DedupeKey = dedupe
	if got := rig.conn.MaxPayload(); got != limit {
		t.Fatalf("NATS max_payload = %d, want %d", got, limit)
	}
	encodeForward(full)
	size := bus.MessageBytes(probe)
	probeAck, err := rig.client.JS().PublishMsg(probe)
	if fitsStorage {
		if err != nil || size > limit {
			t.Fatalf("NATS could not store the %d-byte forward against the %d-byte limit: %v", size, limit, err)
		}
		stored, err := rig.client.JS().GetMsg(bus.Stream, probeAck.Sequence)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(stored.Data, probe.Data) {
			t.Fatalf("the probe at sequence %d does not hold the original envelope", probeAck.Sequence)
		}
		header := bus.RelayFrameHeader(recv.subject, probeAck.Sequence, strings.Repeat("f", bus.StreamIDBytes), 1, stored.Time, false, bus.RelayGapRetention)
		headerBytes := bus.MessageBytes(&natsgo.Msg{Header: header})
		relayBytes := len(stored.Data) + headerBytes
		t.Logf("NATS limit %d, stored probe %d (%d envelope + %d storage headers), full relay %d (%d relay headers)",
			limit, size, len(stored.Data), size-len(stored.Data), relayBytes, headerBytes)
		if relayBytes <= limit {
			t.Fatalf("the original forward would fit after relaying: %d bytes against the NATS limit of %d", relayBytes, limit)
		}
	} else {
		if !errors.Is(err, natsgo.ErrMaxPayload) || size <= limit {
			t.Fatalf("the %d-byte forward was not refused at the %d-byte NATS limit: %v", size, limit, err)
		}
		t.Logf("NATS refused the %d-byte forward against its %d-byte limit", size, limit)
	}

	outbox := holding(t, rig.deps())
	outbox.scan(t.Context(), unfenced{})
	outbox.scan(t.Context(), unfenced{})
	got := requireOneFeedForward(t, rig, recv, event)
	var frame struct {
		ID      int64  `json:"id"`
		Type    string `json:"type"`
		Project string `json:"project"`
		Quiet   bool   `json:"quiet"`
		Payload struct {
			Project string `json:"project"`
			Parts   struct {
				Changes   int `json:"changes"`
				TextBytes int `json:"text_bytes"`
			} `json:"parts"`
		} `json:"payload"`
	}
	if err := json.Unmarshal([]byte(got.Payload), &frame); err != nil {
		t.Fatal(err)
	}
	if frame.ID != event.ID || frame.Type != model.ControllerFeedEventType || frame.Project != "TT" || !frame.Quiet ||
		frame.Payload.Project != "TT" || frame.Payload.Parts.Changes != len(want.Changes) ||
		frame.Payload.Parts.TextBytes != len(want.Text) {
		t.Fatalf("wrong quiet manifest for event %d with %d changes and %d text bytes: %.512s",
			event.ID, len(want.Changes), len(want.Text), got.Payload)
	}
	if got.EventID != item.EventID || got.SourceEventID != item.SourceEventID || got.DedupeKey != dedupe {
		t.Fatalf("the manifest changed the event's forward identity: %+v", got)
	}
	stored, err := rig.client.JS().GetLastMsg(bus.Stream, recv.subject)
	if err != nil {
		t.Fatal(err)
	}
	manifestBytes := bus.MessageBytes(&natsgo.Msg{Data: stored.Data, Header: stored.Header})
	t.Logf("stored manifest %d (%d envelope + %d stored headers), %d changes, %d text bytes",
		manifestBytes, len(stored.Data), manifestBytes-len(stored.Data), len(want.Changes), len(want.Text))
	var persisted model.ControllerFeedEventPayload
	if err := rig.database.Pool.QueryRow(t.Context(), `select payload from events where id = $1`, event.ID).Scan(&persisted); err != nil {
		t.Fatal(err)
	}
	if persisted.Text != want.Text || !reflect.DeepEqual(persisted.Changes, want.Changes) {
		t.Fatal("the manifest did not retain the complete source payload")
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
			if written.marked {
				rig.broker.RecordRecipients()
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

	outbox := holding(t, rig.deps())
	outbox.scan(t.Context(), unfenced{})
	attempts, failure, destinations := eventState(t, rig.database, event.ID)
	if publishedAt(t, rig.database, event.ID) != nil || attempts != 1 ||
		!strings.Contains(publishFailure(failure), errControllerVacant.Error()) || len(destinations) != 0 ||
		len(keptCopies(t, rig.client, feedRole)) != 0 {
		t.Fatalf("vacant feed attempts = %d, error = %s, destinations = %v, want one pending attempt without a kept copy",
			attempts, publishFailure(failure), destinations)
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

	outbox := holding(t, rig.guardedDeps(t, map[string]string{feedRole: feedHolder}))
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

func TestARecordedControllerFeedExpirySurvivesRepeatedNoticesAndLossOfTheKeptCopy(t *testing.T) {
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
	requireFeedFrame(t, item, event, contracts.RoleForwardDedupePrefix+fmt.Sprintf("dispatch-%d", event.ID))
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

// The frames the different_time_or_payload row finds on the successor's subject are
// packages/contracts/fixtures/controller-feed-expiry-successor-frames.json, which envoy.test.ts of
// packages/pi-envoy hands to a successor controller to count the turns the feed starts.
func TestAControllerFeedExpiryReissuesOnlyWithoutAnExactReceipt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		accepted   bool
		persisted  bool
		wantCopies int
		wantExpiry string
	}{
		{name: "exact_receipt", accepted: true, wantCopies: 1, wantExpiry: expirySkipped},
		{name: "persisted_exact_receipt", accepted: true, persisted: true, wantCopies: 1, wantExpiry: expirySkipped},
		{name: "different_time_or_payload", wantCopies: 1, wantExpiry: expiryForwarded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newRoleRig(t)
			testnats.CreateStreamOn(t, rig.conn, natsgo.StreamConfig{
				Name: topology.ControllerFeedReceiptsStream, Subjects: []string{topology.ControllerFeedReceiptSubjects},
				MaxMsgsPerSubject: 1, Storage: natsgo.FileStorage, Replicas: 1,
			})
			seedProject(t, rig.database)
			const previous = "ses_controller_before_expiry"
			registered := roleresolution.SessionEntry{Delivery: roleresolutiontest.DeliveryConsumer}
			rig.claim(t, feedRole, previous, registered)
			recv := rig.receiver(t, previous)
			event := appendFeedCopy(t, rig, model.Actor{Kind: "user", ID: "alice"})
			outbox := holding(t, rig.deps())
			outbox.scan(ctx, unfenced{})
			taken := requireOneFeedForward(t, rig, recv, event)

			const heldKey = "agent.takeover.0123456789abcdef0123456789abcdef"
			taken.DedupeKey = heldKey
			rig.claimRegisteredAt(t, feedRole, previous, roleresolution.GoneHorizon+time.Minute)
			if err := rig.client.PublishStoredAs(ctx, envoybustest.KeptRoleSubject(feedRole), taken, "feed-takeover-copy"); err != nil {
				t.Fatalf("store the unread takeover copy: %v", err)
			}
			notice := expire(t, rig.client, feedRole, newestCopyOf(t, rig, feedRole, event.ID))
			passExpiries(t, outbox)
			if rows := expiryRows(t, rig.database, event.ID, feedRole); len(rows) != 1 || rows[0].sequence != notice.Sequence || rows[0].settled {
				t.Fatalf("expiry rows = %+v, want one pending row for takeover sequence %d", rows, notice.Sequence)
			}

			rig.claim(t, feedRole, feedHolder, registered)
			if _, err := rig.database.Pool.Exec(ctx, `update outbox_controller_feeds set check_at = now() where event_id = $1`, event.ID); err != nil {
				t.Fatalf("make custody recovery due: %v", err)
			}
			outbox.passControllerFeedCustody(ctx, unfenced{})
			subject := contracts.LegacyAgentSubject(feedHolder)
			before := storedOn(t, rig.client, subject)
			if len(before) != 1 {
				t.Fatalf("custody recovery stored %d copies on the successor's subject, want one", len(before))
			}
			recovered := envelopeOf(t, before[0])
			id, valid := bus.ControllerFeedOf(recovered)
			if !valid || recovered.EventID != taken.EventID || recovered.IssuedAt != taken.IssuedAt || recovered.Payload != taken.Payload {
				t.Fatalf("custody recovery stored %+v, want the original feed %s with the same source time and payload", recovered, taken.EventID)
			}
			streamID, err := rig.client.StreamID(ctx)
			if err != nil {
				t.Fatalf("read the notification stream's identity: %v", err)
			}
			receipt := bus.ControllerFeedReceipt{Recipient: feedHolder, StreamID: streamID, Sequence: before[0].Sequence}
			ids := []bus.ControllerFeedID{id}
			if !tc.accepted {
				wrongTime, wrongPayload := id, id
				wrongTime.IssuedAt--
				wrongPayload.Digest = contracts.ControllerFeedPayloadDigest(recovered.Payload + "\n")
				ids = []bus.ControllerFeedID{wrongTime, wrongPayload}
			}
			for _, receiptID := range ids {
				if err := rig.client.StoreControllerFeedReceipt(ctx, receiptID, receipt); err != nil {
					t.Fatalf("store the feed receipt: %v", err)
				}
			}
			_, acceptedAt, err := rig.client.ReadControllerFeedReceipt(ctx, id)
			if hasReceipt := !acceptedAt.IsZero(); err != nil || hasReceipt != tc.accepted {
				t.Fatalf("exact receipt accepted at %s (%v), want receipt present = %t", acceptedAt, err, tc.accepted)
			}
			if tc.persisted {
				if _, err := rig.database.Pool.Exec(ctx, `update outbox_controller_feeds set check_at = now() where event_id = $1`, event.ID); err != nil {
					t.Fatalf("make the accepted feed due for the custody check: %v", err)
				}
				outbox.passControllerFeedCustody(ctx, unfenced{})
				var recorded *time.Time
				if err := rig.database.Pool.QueryRow(ctx, `select accepted_at from outbox_controller_feeds where event_id = $1`, event.ID).Scan(&recorded); err != nil ||
					recorded == nil || !recorded.Equal(acceptedAt.Truncate(time.Microsecond)) {
					t.Fatalf("custody recorded acceptance at %v, want %s, error %v", recorded, acceptedAt, err)
				}
				js, err := rig.conn.JetStream()
				if err != nil {
					t.Fatal(err)
				}
				if err := js.PurgeStream(topology.ControllerFeedReceiptsStream, natsgo.Context(ctx)); err != nil {
					t.Fatalf("expire the receipt from JetStream: %v", err)
				}
				if _, left, err := rig.client.ReadControllerFeedReceipt(ctx, id); err != nil || !left.IsZero() {
					t.Fatalf("read exact broker receipt after expiry: accepted at %s, error %v", left, err)
				}
			}

			if _, err := rig.database.Pool.Exec(ctx, `update outbox_role_copy_expiries
				set next_attempt_at = now() where event_id = $1 and settled_at is null`, event.ID); err != nil {
				t.Fatalf("make the pending takeover expiry due: %v", err)
			}
			passExpiries(t, outbox)

			copies := storedOn(t, rig.client, subject)
			if len(copies) != tc.wantCopies || len(copies) > 0 && copies[0].Sequence != before[0].Sequence {
				t.Errorf("successor stores %d feed copies after expiry, want %d: the copy custody stored at sequence %d", len(copies), tc.wantCopies, before[0].Sequence)
			}
			if !tc.accepted {
				holdExpirySuccessorFrames(t, copies)
			}
			rows := expiryRows(t, rig.database, event.ID, feedRole)
			if len(rows) != 1 || rows[0].sequence != notice.Sequence || !rows[0].settled || rows[0].outcome == nil || rows[0].due != nil {
				t.Fatalf("expiry rows = %+v, want the takeover row settled with no further retry", rows)
			}
			if *rows[0].outcome != tc.wantExpiry {
				t.Errorf("expiry outcome = %q, want %q", *rows[0].outcome, tc.wantExpiry)
			}
		})
	}
}

var expirySuccessorFixture = filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "controller-feed-expiry-successor-frames.json")

type expirySuccessorFrames struct {
	Role   string   `json:"role"`
	Frames []string `json:"frames"`
}

func holdExpirySuccessorFrames(t *testing.T, stored []envoybustest.StoredMessage) {
	t.Helper()
	computed := expirySuccessorFrames{Role: feedRole, Frames: []string{}}
	for _, message := range stored {
		computed.Frames = append(computed.Frames, string(message.Data))
	}
	if *update {
		out, err := json.MarshalIndent(computed, "", "  ")
		if err != nil {
			t.Fatalf("encode %s: %v", expirySuccessorFixture, err)
		}
		if err := os.WriteFile(expirySuccessorFixture, append(out, '\n'), 0o644); err != nil {
			t.Fatalf("write %s: %v", expirySuccessorFixture, err)
		}
		return
	}
	data, err := os.ReadFile(expirySuccessorFixture)
	if err != nil {
		t.Fatalf("read %s: %v", expirySuccessorFixture, err)
	}
	var recorded expirySuccessorFrames
	if err := json.Unmarshal(data, &recorded); err != nil {
		t.Fatalf("decode %s: %v", expirySuccessorFixture, err)
	}
	got, want := framesWithoutEventTimes(t, computed.Frames), framesWithoutEventTimes(t, recorded.Frames)
	if recorded.Role != computed.Role || !reflect.DeepEqual(got, want) {
		t.Fatalf("%s does not hold the frames the successor's subject stores but for their event ids and times; rewrite it with -update:\ngot  %v\nwant %v",
			expirySuccessorFixture, got, want)
	}
}

func framesWithoutEventTimes(t *testing.T, frames []string) []map[string]any {
	t.Helper()
	normalized := make([]map[string]any, 0, len(frames))
	for _, frame := range frames {
		var fields map[string]any
		if err := json.Unmarshal([]byte(frame), &fields); err != nil {
			t.Fatalf("decode the frame %s: %v", frame, err)
		}
		var payload map[string]any
		if text, _ := fields["payload"].(string); json.Unmarshal([]byte(text), &payload) != nil {
			t.Fatalf("decode the payload of the frame %s", frame)
		}
		delete(payload, "id")
		delete(payload, "created_at")
		fields["payload"] = payload
		id, _ := fields["source_event_id"].(string)
		if key, ok := fields["dedupe_key"].(string); ok {
			fields["dedupe_key"] = strings.ReplaceAll(key, "dispatch-"+id, "dispatch-")
		}
		for _, field := range []string{"event_id", "source_event_id", "trace_id", "issued_at"} {
			delete(fields, field)
		}
		normalized = append(normalized, fields)
	}
	return normalized
}

func TestAnUnreadControllerFeedSurvivesNotificationStreamRetention(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newRoleRig(t)
	testnats.CreateStreamOn(t, rig.conn, natsgo.StreamConfig{
		Name: topology.ControllerFeedReceiptsStream, Subjects: []string{topology.ControllerFeedReceiptSubjects},
		MaxMsgsPerSubject: 1, Storage: natsgo.FileStorage, Replicas: 1,
	})
	seedProject(t, rig.database)
	const previous = "ses_custody_feed_previous"
	registered := roleresolution.SessionEntry{Delivery: roleresolutiontest.DeliveryConsumer}
	rig.claim(t, feedRole, previous, registered)
	recv := rig.receiver(t, previous)
	event := appendFeedCopy(t, rig, model.Actor{Kind: "user", ID: "alice"})
	outbox := holding(t, rig.deps())
	outbox.scan(ctx, unfenced{})
	original := requireOneFeedForward(t, rig, recv, event)
	held := storedOn(t, rig.client, recv.subject)
	if len(held) != 1 {
		t.Fatalf("the predecessor's subject stores %d copies, want the one unread feed", len(held))
	}

	rig.claimRegisteredAt(t, feedRole, previous, roleresolution.GoneHorizon+time.Minute)
	rig.claim(t, feedRole, feedHolder, registered)
	if err := rig.client.WriteTakeoverRecord(ctx, bus.TakeoverSubject(feedRole, previous, "feed-retention"), bus.TakeoverRecord{
		Role: feedRole, Previous: previous, ClaimedAt: time.Now().UnixMilli(),
	}); err != nil {
		t.Fatalf("write the takeover record the listener writes for the successor's claim: %v", err)
	}
	successor := contracts.LegacyAgentSubject(feedHolder)
	custody := func() {
		t.Helper()
		if _, err := rig.database.Pool.Exec(ctx, `update outbox_controller_feeds set check_at = to_timestamp(1) where event_id = $1`, event.ID); err != nil {
			t.Fatalf("make the retained feed due for the successor: %v", err)
		}
		outbox.passControllerFeedCustody(ctx, unfenced{})
		var checked bool
		if err := rig.database.Pool.QueryRow(ctx, `select check_at > now() from outbox_controller_feeds where event_id = $1`, event.ID).Scan(&checked); err != nil || !checked {
			t.Fatalf("the successor's Dispatch worker did not check the original feed's durable debt %d (%v)", event.ID, err)
		}
	}
	custody()
	if copies := storedOn(t, rig.client, successor); len(copies) != 0 {
		t.Fatalf("control: with the original feed still retained under an open takeover, custody stored %d copies on the successor, want none", len(copies))
	}

	if err := rig.client.JS().DeleteMsg(testnatsstream.NotificationsStream, held[0].Sequence); err != nil {
		t.Fatalf("let the stream lose the unread feed at %d: %v", held[0].Sequence, err)
	}
	if publishedAt(t, rig.database, event.ID) == nil {
		t.Fatalf("the source event %d lost its recorded publication while the broker expired its frame", event.ID)
	}
	custody()
	copies := storedOn(t, rig.client, successor)
	if len(copies) != 1 {
		t.Fatalf("after a custody check, the successor has %d stored copies of expired feed %s, want one", len(copies), original.EventID)
	}
	recovered := envelopeOf(t, copies[0])
	if recovered.EventID != original.EventID || recovered.IssuedAt != original.IssuedAt ||
		recovered.Payload != original.Payload || recovered.PayloadSummary != original.PayloadSummary {
		t.Fatalf("recovered feed %s changed payload bytes or summary: %+v", recovered.EventID, recovered)
	}
}

func TestControllerTakeoverSkipsAnIndividuallyAcknowledgedFeedAboveTheFloor(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newRoleRig(t)
	testnats.CreateStreamOn(t, rig.conn, natsgo.StreamConfig{
		Name: topology.ControllerFeedReceiptsStream, Subjects: []string{topology.ControllerFeedReceiptSubjects},
		MaxMsgsPerSubject: 1, Storage: natsgo.FileStorage, Replicas: 1,
	})
	seedProject(t, rig.database)
	const previous = "ses_custody_feed_previous"
	registered := roleresolution.SessionEntry{Delivery: roleresolutiontest.DeliveryConsumer}
	rig.claim(t, feedRole, previous, registered)
	recv := rig.receiver(t, previous)
	outbox := holding(t, rig.deps())
	actor := model.Actor{Kind: "user", ID: "alice"}
	feeds := []model.Event{appendFeedCopy(t, rig, actor), appendFeedCopy(t, rig, actor), appendFeedCopy(t, rig, actor)}
	for range feeds {
		outbox.scan(ctx, unfenced{})
	}
	for _, event := range feeds {
		if publishedAt(t, rig.database, event.ID) == nil {
			t.Fatalf("the first worker did not record the publication of feed %d", event.ID)
		}
	}
	held := storedOn(t, rig.client, recv.subject)
	if len(held) != len(feeds) {
		t.Fatalf("the predecessor's subject stores %d feeds, want %d", len(held), len(feeds))
	}
	later := envelopeOf(t, held[1])
	id, valid := bus.ControllerFeedOf(later)
	if !valid {
		t.Fatalf("the relay held no receipt identity for %s", later.EventID)
	}
	streamID, err := rig.client.StreamID(ctx)
	if err != nil {
		t.Fatalf("read the notification stream's identity: %v", err)
	}
	if err := rig.client.StoreControllerFeedReceipt(ctx, id, bus.ControllerFeedReceipt{
		Recipient: previous, StreamID: streamID, Sequence: held[1].Sequence,
	}); err != nil {
		t.Fatalf("store the receipt the listener writes when the predecessor accepts %s: %v", later.EventID, err)
	}

	rig.claimRegisteredAt(t, feedRole, previous, roleresolution.GoneHorizon+time.Minute)
	rig.claim(t, feedRole, feedHolder, registered)
	if err := rig.client.WriteTakeoverRecord(ctx, bus.TakeoverSubject(feedRole, previous, "feed-skip"), bus.TakeoverRecord{
		Role: feedRole, Previous: previous, ClaimedAt: time.Now().UnixMilli(),
	}); err != nil {
		t.Fatalf("write the takeover record the listener writes for the successor's claim: %v", err)
	}
	ids := []int64{feeds[0].ID, feeds[1].ID, feeds[2].ID}
	if _, err := rig.database.Pool.Exec(ctx, `update outbox_controller_feeds set check_at = to_timestamp(1) where event_id = any($1)`, ids); err != nil {
		t.Fatalf("make the three feeds due for the successor: %v", err)
	}
	outbox.passControllerFeedCustody(ctx, unfenced{})
	if copies := storedOn(t, rig.client, contracts.LegacyAgentSubject(feedHolder)); len(copies) != 0 {
		t.Fatalf("custody stored %d copies on the successor, want none: the listener's takeover copies the unread feeds and skips the accepted one", len(copies))
	}
	for i, event := range feeds {
		var accepted bool
		if err := rig.database.Pool.QueryRow(ctx, `select accepted_at is not null from outbox_controller_feeds where event_id = $1`, event.ID).Scan(&accepted); err != nil {
			t.Fatalf("read the custody of feed %d: %v", event.ID, err)
		}
		if accepted != (i == 1) {
			t.Errorf("feed %d recorded as accepted = %t, want %t: only the individually acknowledged feed holds a receipt", event.ID, accepted, i == 1)
		}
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
