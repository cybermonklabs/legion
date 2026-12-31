//go:build testhooks

package outbox

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func storedPayloadOf(t *testing.T, kind, raw string) any {
	t.Helper()
	payload, err := model.DecodeEventPayload(kind, []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

func TestAnUndeliveredEventOfTheControllerReachesNoOwner(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		payload  any
		withhold bool
	}{
		"the controller's feed, just written":   {model.RoleUndeliveredEventPayload{EventType: model.ControllerFeedEventType}, true},
		"the controller's feed, stored":         {storedPayloadOf(t, model.RoleUndeliveredEventType, `{"event_type":"controller.feed"}`), true},
		"another event, stored":                 {storedPayloadOf(t, model.RoleUndeliveredEventType, `{"event_type":"issue.updated"}`), false},
		"the controller's feed, not decoded":    {model.UndecodedEventPayload(`{"event_type":"controller.feed","event_id":"invalid"}`), true},
		"a payload that does not name its type": {model.UndecodedEventPayload(`{"event_type":7}`), false},
	} {
		event := model.Event{ID: 42, Type: model.RoleUndeliveredEventType, Project: "TEST", Payload: tc.payload}
		frame, topics, err := Envelope(event, "")
		if err != nil {
			t.Fatal(err)
		}
		if (len(topics) == 0) != tc.withhold {
			t.Errorf("%s: owner subjects=%q, want withheld=%v", name, topics, tc.withhold)
		}
		item := &batchEvent{pendingEvent: pendingEvent{event: event}, item: frame}
		destinations, err := eventDestinations(item, &lookups{})
		if err != nil {
			t.Fatal(err)
		}
		if (len(destinations.list) == 0) != tc.withhold {
			t.Errorf("%s: destinations=%+v, want withheld=%v", name, destinations.list, tc.withhold)
		}
	}
}
