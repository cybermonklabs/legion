package outbox

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestRunPublishesPersistedAskOpenedEventID(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"),
		Type:     "ask.opened",
		Actor:    model.Actor{Kind: "session", ID: "session-1"},
		Payload: model.NewAskEventPayload(model.Ask{
			ID:       "5a660655-04ad-4ce0-8a9b-93dd03c412b7",
			IssueKey: new("T-1"),
			Question: "Which option?",
			State:    "open",
		}, model.ReferenceChanges{}),
	})
	publisher := &recordingPublisher{}
	stop := run(t, database, publisher, broker)
	defer stop()

	waitFor(t, "ask opening publication", func() bool {
		return len(publisher.all()) == 1 && publishedAt(t, database, event.ID) != nil
	})
	var stored struct {
		OpenedEventID int64 `json:"opened_event_id"`
	}
	var raw []byte
	if err := database.Pool.QueryRow(context.Background(), `select payload from events where id = $1`, event.ID).Scan(&raw); err != nil {
		t.Fatalf("read stored ask.opened payload: %v", err)
	}
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatalf("decode stored ask.opened payload: %v", err)
	}
	if stored.OpenedEventID != event.ID {
		t.Fatalf("stored opened_event_id=%d, want %d", stored.OpenedEventID, event.ID)
	}

	var published struct {
		Payload struct {
			OpenedEventID int64 `json:"opened_event_id"`
		} `json:"payload"`
	}
	if err := json.Unmarshal([]byte(publisher.all()[0].Payload), &published); err != nil {
		t.Fatalf("decode published envelope: %v", err)
	}
	if published.Payload.OpenedEventID != event.ID {
		t.Fatalf("published opened_event_id=%d, want %d", published.Payload.OpenedEventID, event.ID)
	}
}

// TestThePublisherForwardsAForcedOpeningWhole: an ask.opened carrying forced publishes with the
// same envelope fields as an ordinary opening (topic, summary, urgency, quiet, expects_reply) and
// forwards forced whole in its payload.
func TestThePublisherForwardsAForcedOpeningWhole(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)

	ordinaryPayload := model.NewAskEventPayload(model.Ask{
		ID:       "5a660655-04ad-4ce0-8a9b-93dd03c412b8",
		IssueKey: new("T-1"),
		Kind:     "question",
		Question: "Which queue carries the retry?",
		Urgency:  "high",
		State:    "open",
	}, model.ReferenceChanges{})
	ordinaryEvent := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"),
		Type:     "ask.opened",
		Actor:    model.Actor{Kind: "session", ID: "session-1"},
		Payload:  ordinaryPayload,
	})

	wantForced := &model.ForcedAsk{
		Past: []model.ForcedMatch{
			{Kind: "ask", Ref: "dispatch://T-1/ask/5a660655-04ad-4ce0-8a9b-93dd03c412b8"},
			{Kind: "decision", Ref: "dispatch://T-1/artifact/decisions-md@v2", Heading: "Retry policy", Occurrence: 0},
		},
	}
	forcedPayload := model.NewAskEventPayload(model.Ask{
		ID:       "5a660655-04ad-4ce0-8a9b-93dd03c412b9",
		IssueKey: new("T-1"),
		Kind:     "question",
		Question: "Which queue carries the retry?",
		Urgency:  "high",
		State:    "open",
	}, model.ReferenceChanges{})
	forcedPayload.Forced = wantForced
	forcedEvent := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"),
		Type:     "ask.opened",
		Actor:    model.Actor{Kind: "session", ID: "session-1"},
		Payload:  forcedPayload,
	})

	notMadeForced := &model.ForcedAsk{Past: []model.ForcedMatch{}, NotMade: true}
	notMadePayload := model.NewAskEventPayload(model.Ask{
		ID:       "5a660655-04ad-4ce0-8a9b-93dd03c412ba",
		IssueKey: new("T-1"),
		Kind:     "question",
		Question: "Which queue carries the retry?",
		Urgency:  "high",
		State:    "open",
	}, model.ReferenceChanges{})
	notMadePayload.Forced = notMadeForced
	notMadeEvent := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"),
		Type:     "ask.opened",
		Actor:    model.Actor{Kind: "session", ID: "session-1"},
		Payload:  notMadePayload,
	})

	publisher := &recordingPublisher{}
	stop := run(t, database, publisher, broker)
	defer stop()

	waitFor(t, "ask openings publication", func() bool {
		return len(publisher.all()) == 3 &&
			publishedAt(t, database, ordinaryEvent.ID) != nil &&
			publishedAt(t, database, forcedEvent.ID) != nil &&
			publishedAt(t, database, notMadeEvent.ID) != nil
	})
	items := publisher.all()
	plain := items[0]
	for idx, want := range []struct {
		name   string
		forced *model.ForcedAsk
	}{
		{"past matches", wantForced},
		{"not made", notMadeForced},
	} {
		got := items[idx+1]
		if got.Topic != plain.Topic || got.Source != plain.Source ||
			got.PayloadSummary != plain.PayloadSummary || got.Urgency != plain.Urgency ||
			got.InReplyTo != plain.InReplyTo || got.ExpectsReply != plain.ExpectsReply ||
			!reflect.DeepEqual(got.Sender, plain.Sender) {
			t.Fatalf("%s envelope = %+v, want ordinary envelope fields %+v", want.name, got, plain)
		}
		var env struct {
			Payload model.AskEventPayload `json:"payload"`
		}
		if err := json.Unmarshal([]byte(got.Payload), &env); err != nil {
			t.Fatalf("decode %s published payload: %v", want.name, err)
		}
		if !reflect.DeepEqual(env.Payload.Forced, want.forced) {
			t.Fatalf("%s published forced = %#v, want %#v", want.name, env.Payload.Forced, want.forced)
		}
	}
	var plainEnv struct {
		Payload map[string]json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal([]byte(plain.Payload), &plainEnv); err != nil {
		t.Fatalf("decode ordinary published payload: %v", err)
	}
	if _, hasForced := plainEnv.Payload["forced"]; hasForced {
		t.Fatalf("ordinary published payload unexpectedly carried forced: %s", plain.Payload)
	}
}
