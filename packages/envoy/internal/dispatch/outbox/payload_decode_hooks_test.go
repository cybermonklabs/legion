//go:build testhooks

package outbox

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestControllerSourceWithholdingReadsExactStoredMember(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		raw      string
		withhold bool
	}{
		{`{"event_type":"controller.feed"}`, true},
		{`{"EVENT_TYPE":"controller.feed"}`, false},
		{`{"event_type":"controller.feed","EVENT_TYPE":"issue.updated"}`, true},
		{`{"event_type":"issue.updated","EVENT_TYPE":"controller.feed"}`, false},
		{`{"event_type":7}`, false},
	} {
		stored, err := model.DecodeEventPayload("deploy.recorded", []byte(tc.raw))
		if err != nil {
			t.Fatal(err)
		}
		var generic map[string]any
		if err := json.Unmarshal([]byte(tc.raw), &generic); err != nil {
			t.Fatal(err)
		}
		var members map[string]json.RawMessage
		if err := json.Unmarshal([]byte(tc.raw), &members); err != nil {
			t.Fatal(err)
		}
		for name, payload := range map[string]any{
			"undecoded": model.UndecodedEventPayload(tc.raw),
			"raw":       json.RawMessage(tc.raw),
			"declared":  stored,
			"generic":   generic,
			"members":   members,
		} {
			event := model.Event{ID: 42, Type: model.RoleUndeliveredEventType, Project: "TEST", Payload: payload}
			frame, topics, err := Envelope(event, "")
			if err != nil {
				t.Fatal(err)
			}
			if (len(topics) == 0) != tc.withhold {
				t.Errorf("%s %s: owner subjects=%q, want withheld=%v", name, tc.raw, topics, tc.withhold)
			}
			item := &batchEvent{pendingEvent: pendingEvent{event: event}, item: frame}
			destinations, err := eventDestinations(item, &lookups{})
			if err != nil {
				t.Fatal(err)
			}
			if (len(destinations.list) == 0) != tc.withhold {
				t.Errorf("%s %s: destinations=%+v, want withheld=%v", name, tc.raw, destinations.list, tc.withhold)
			}
		}
	}
	for _, payload := range []any{
		model.RoleUndeliveredEventPayload{EventType: model.ControllerFeedEventType},
		&model.RoleUndeliveredEventPayload{EventType: model.ControllerFeedEventType},
	} {
		if _, topics, err := Envelope(model.Event{ID: 42, Type: model.RoleUndeliveredEventType, Project: "TEST", Payload: payload}, ""); err != nil || len(topics) != 0 {
			t.Errorf("%T: owner subjects=%q (%v), want none", payload, topics, err)
		}
	}
}
