package events

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheBrokerKeepsAForcedAsksPayloadWhole: Broker.Append stamps opened_event_id onto ask.opened
// and publishes the payload it was given, keeping forced whole both in the stored event row and in
// the published event, and leaving forced absent on an ordinary opening.
func TestTheBrokerKeepsAForcedAsksPayloadWhole(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedEventOwners(t, database)
	broker := NewBroker()
	stream, cancel := broker.Subscribe()
	defer cancel()

	for _, tc := range []struct {
		name   string
		forced *model.ForcedAsk
	}{
		{name: "ordinary opening", forced: nil},
		{name: "forced past matches", forced: &model.ForcedAsk{Past: []model.ForcedMatch{
			{Kind: "ask", Ref: "dispatch://PP-1/ask/11111111-1111-1111-1111-111111111111"},
			{Kind: "decision", Ref: "dispatch://PP-1/artifact/decisions-md@v2", Heading: "Retry policy", Occurrence: 1},
		}}},
		{name: "forced past restricted only", forced: &model.ForcedAsk{Past: []model.ForcedMatch{}}},
		{name: "forced with check not made", forced: &model.ForcedAsk{Past: []model.ForcedMatch{}, NotMade: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			askID := uuid.NewString()
			payload := model.NewAskEventPayload(model.Ask{
				ID:       askID,
				IssueKey: new("PP-1"),
				Kind:     "question",
				Author:   model.Actor{Kind: "session", ID: "session-forced"},
				Question: "Which queue carries the retry?",
				State:    "open",
			}, model.ReferenceChanges{})
			payload.Forced = tc.forced

			appended := appendEvent(t, database, broker, model.Event{
				IssueKey: new("PP-1"),
				Type:     "ask.opened",
				Actor:    model.Actor{Kind: "session", ID: "session-forced"},
				Payload:  payload,
			})
			broker.Publish(appended)
			published := testwait.Receive(t, "published ask.opened", stream)

			for label, ev := range map[string]model.Event{"appended": appended, "published": published} {
				got, ok := ev.Payload.(model.AskEventPayload)
				if !ok {
					t.Fatalf("%s payload type = %T, want model.AskEventPayload", label, ev.Payload)
				}
				if got.OpenedEventID == nil || *got.OpenedEventID != appended.ID {
					t.Fatalf("%s opened_event_id = %v, want %d", label, got.OpenedEventID, appended.ID)
				}
				if !reflect.DeepEqual(got.Forced, tc.forced) {
					t.Fatalf("%s forced = %#v, want %#v", label, got.Forced, tc.forced)
				}
			}

			var raw []byte
			if err := database.Pool.QueryRow(context.Background(), `select payload from events where id = $1`, appended.ID).Scan(&raw); err != nil {
				t.Fatalf("read stored payload: %v", err)
			}
			var stored model.AskEventPayload
			if err := json.Unmarshal(raw, &stored); err != nil {
				t.Fatalf("decode stored payload: %v", err)
			}
			if stored.OpenedEventID == nil || *stored.OpenedEventID != appended.ID {
				t.Fatalf("stored opened_event_id = %v, want %d", stored.OpenedEventID, appended.ID)
			}
			if !reflect.DeepEqual(stored.Forced, tc.forced) {
				t.Fatalf("stored forced = %#v, want %#v", stored.Forced, tc.forced)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatalf("decode stored keys: %v", err)
			}
			_, hasForced := fields["forced"]
			if hasForced != (tc.forced != nil) {
				t.Fatalf("stored payload has forced=%v, want %v (raw=%s)", hasForced, tc.forced != nil, raw)
			}
		})
	}
}

// TestAnAsksIdentityEventIsItsForcedOpening: OpenedEventIDs and QueueOpenedEventIDs resolve a
// forced ask's identity event to its forced ask.opened, as they do for an ordinary opening, and
// keep that identity even after later ask.opened (reopen) events are appended.
func TestAnAsksIdentityEventIsItsForcedOpening(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedEventOwners(t, database)
	broker := NewBroker()

	ordinaryID := uuid.NewString()
	forcedID := uuid.NewString()

	ordinaryOpen := appendEvent(t, database, broker, model.Event{
		IssueKey: new("PP-1"),
		Type:     "ask.opened",
		Actor:    model.Actor{Kind: "session", ID: "session-ordinary"},
		Payload: model.NewAskEventPayload(model.Ask{
			ID:       ordinaryID,
			IssueKey: new("PP-1"),
			Kind:     "question",
			Question: "Ordinary question?",
			State:    "open",
		}, model.ReferenceChanges{}),
	})

	forcedPayload := model.NewAskEventPayload(model.Ask{
		ID:       forcedID,
		IssueKey: new("PP-1"),
		Kind:     "question",
		Question: "Forced question?",
		State:    "open",
	}, model.ReferenceChanges{})
	forcedPayload.Forced = &model.ForcedAsk{Past: []model.ForcedMatch{
		{Kind: "ask", Ref: "dispatch://PP-1/ask/" + ordinaryID},
	}}
	forcedOpen := appendEvent(t, database, broker, model.Event{
		IssueKey: new("PP-1"),
		Type:     "ask.opened",
		Actor:    model.Actor{Kind: "session", ID: "session-forced"},
		Payload:  forcedPayload,
	})
	// A later ask.opened without forced (such as an issue reopening) must not replace the identity.
	_ = appendEvent(t, database, broker, model.Event{
		IssueKey: new("PP-1"),
		Type:     "ask.opened",
		Actor:    model.Actor{Kind: "user", ID: "alice"},
		Payload: model.NewAskEventPayload(model.Ask{
			ID:       forcedID,
			IssueKey: new("PP-1"),
			Kind:     "question",
			Question: "Forced question?",
			State:    "open",
		}, model.ReferenceChanges{}),
	})

	want := map[string]int64{
		ordinaryID: ordinaryOpen.ID,
		forcedID:   forcedOpen.ID,
	}
	got, err := OpenedEventIDs(context.Background(), database.Pool, []string{ordinaryID, forcedID})
	if err != nil {
		t.Fatalf("OpenedEventIDs: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("OpenedEventIDs = %v, want %v", got, want)
	}

	batched := map[string]int64{}
	var batch pgx.Batch
	QueueOpenedEventIDs(&batch, []string{ordinaryID, forcedID}, batched)
	if err := database.Pool.SendBatch(context.Background(), &batch).Close(); err != nil {
		t.Fatalf("QueueOpenedEventIDs batch: %v", err)
	}
	if !reflect.DeepEqual(batched, want) {
		t.Fatalf("QueueOpenedEventIDs = %v, want %v", batched, want)
	}
}
