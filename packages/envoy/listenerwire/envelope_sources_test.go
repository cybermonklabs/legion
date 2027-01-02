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

func TestADaemonNoticeKeepsItsDeliveryIdentityAcrossRefusals(t *testing.T) {
	t.Parallel()
	const (
		origin  = "legion-daemon:LEGION"
		topic   = "notifications.role.legion-legion-legion-1-architect"
		key     = "legion-outbox:106:1767225600000000"
		summary = "held on LEGION-1"
		payload = `{"kind":"held"}`
		id      = "d0a02c51758eaf9fe31a153a62a3c8df"
	)
	for _, tc := range []struct{ origin, topic, key, want string }{
		{origin, topic, key, id},
		{origin, topic, key + ":r1", id},
		{origin, topic, key + ":r2", id},
		{"legion-daemon:OTHER", topic, key, "b35bdc59283f439c7ad8e8e681f7afda"},
		{origin, "notifications.role.legion-legion-legion-2-architect", key, "bf60499ea3c256191b3b39410772176e"},
		{origin, topic, "legion-outbox:107:1767225600000000", "28d3f0ad4e154590e0b710c49681dd7b"},
		{origin, topic, "legion-outbox:106:1767225600000001", "b7c75536a0f5925a741b6015fe446c65"},
		{origin, topic, "legion-outbox:106", ""},
		{origin, topic, "legion-outbox:0106:1767225600000000", ""},
		{origin, topic, key + ":r0", ""},
		{origin, topic, key + ":x1", ""},
		{origin, topic, key + ":r1:more", ""},
		{origin, topic, "envoy.role.forward." + key, ""},
		{"", topic, key, ""},
		{origin, "", key, ""},
	} {
		if got := listenerwire.DaemonNoticeEventID(tc.origin, tc.topic, tc.key, summary, payload); got != tc.want {
			t.Errorf("notice of %s on %s under %s = %q, want %q", tc.origin, tc.topic, tc.key, got, tc.want)
		}
	}
	if got := listenerwire.DaemonNoticeEventID(origin, topic, key, "held again", payload); got != "03da44d7bf6bcebbf8aa8e14b74c97cb" {
		t.Errorf("another summary under the same key has ID %q", got)
	}
	if got := listenerwire.DaemonNoticeEventID(origin, topic, key, summary, `{"kind":"released"}`); got != "3353cba02aba39eecb1d812485c7b768" {
		t.Errorf("another payload under the same key has ID %q", got)
	}
}
