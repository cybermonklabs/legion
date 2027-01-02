package listenerwire_test

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
)

// TestEverySourceIsTheWordThatAnEnvelopeCarries: the listener labels a metric with these words, and a
// word in another spelling would count a real source as an unknown one, with no error.
func TestEverySourceIsTheWordThatAnEnvelopeCarries(t *testing.T) {
	t.Parallel()
	sources := listenerwire.EnvelopeSources()
	if len(sources) == 0 {
		t.Fatal("an envelope can carry no source")
	}
	for _, source := range sources {
		body, err := json.Marshal(map[string]any{
			"event_id": "e", "source": source, "source_event_id": "s", "topic": "notifications.agent.INFRA.ses_b",
			"dedupe_key": "d", "issued_at": 1, "payload_summary": "text", "trace_id": "t",
		})
		if err != nil {
			t.Fatal(err)
		}
		if item, err := listenerwire.DecodeEnvelope(body); err != nil || string(item.Source) != source {
			t.Errorf("an envelope with the source %s decodes to %q, %v", source, item.Source, err)
		}
	}
}

func TestADeliveryIsNamedAsTheAdapterShowsIt(t *testing.T) {
	t.Parallel()
	post := func(kind, direct, edited string) string {
		return `{"id":"post-1","author":{"kind":"` + kind + `","id":"alice"},"direct_session_id":"` + direct + `","edited_at":"` + edited + `"}`
	}
	aimed := func(event, delivery string) string {
		return `{"event":` + event + `,"delivery":` + delivery + `}`
	}
	event := func(kind, payload string) string { return `{"type":"` + kind + `","payload":` + payload + `}` }
	for _, row := range []struct {
		name, source, payload, eventID, want string
	}{
		{"a person's message that Dispatch delivers", "dispatch", aimed(event("message.created", post("user", "", "")), `{}`), "ev-1", "post-1"},
		{"an edit, at its time in UTC with nanoseconds", "dispatch", aimed(event("message.created", post("user", "", "2027-01-02T01:02:03.5+02:00")), `{}`), "ev-1", "post-1@2027-01-01T23:02:03.5Z"},
		{"an edit whose time is no RFC 3339 time", "dispatch", aimed(event("message.created", post("user", "", "yesterday")), `{}`), "ev-1", "post-1@yesterday"},
		{"a person's comment to one session", "dispatch", aimed(event("comment.created", post("user", "ses-1", "")), `{}`), "ev-1", "post-1"},
		{"a person's comment to nobody in particular", "dispatch", aimed(event("comment.created", post("user", "", "")), `{}`), "ev-1", "ev-1"},
		{"an agent's message", "dispatch", aimed(event("message.created", post("agent", "", "")), `{}`), "ev-1", "ev-1"},
		{"a person's message with no delivery", "dispatch", `{"event":` + event("message.created", post("user", "", "")) + `}`, "ev-1", "ev-1"},
		{"a person's message whose delivery is null", "dispatch", aimed(event("message.created", post("user", "", "")), `null`), "ev-1", "ev-1"},
		{"an event that is not wrapped, beside its delivery", "dispatch", `{"type":"message.created","payload":` + post("user", "", "") + `,"delivery":{}}`, "ev-1", "post-1"},
		{"the same payload from another source", "envoy", aimed(event("message.created", post("user", "", "")), `{}`), "ev-1", "ev-1"},
		{"a copy with no event id", "envoy", "hello", "", "stream-7:42"},
	} {
		got := listenerwire.DeliveryID(listenerwire.Envelope{Source: row.source, Payload: row.payload, EventID: row.eventID}, "stream-7:42")
		if got != row.want {
			t.Errorf("%s: the delivery id is %q, want %q", row.name, got, row.want)
		}
	}
}
