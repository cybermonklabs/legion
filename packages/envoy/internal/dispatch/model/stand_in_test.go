package model

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestStandInFrameLeavesOutOnlyWhatIsLargeAndStaysReadable(t *testing.T) {
	t.Parallel()
	const long = StandInFieldBytes + 1
	encoded := func(value any) string {
		t.Helper()
		text, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("encode %T: %v", value, err)
		}
		return string(text)
	}
	alice := Actor{Kind: "user", ID: "alice"}
	event := func(kind string, payload any) map[string]any {
		return map[string]any{
			"id": 7, "seq": 3, "issue_key": "PRIV-1", "project": "PRIV", "type": kind, "actor": alice, "payload": payload,
		}
	}
	const post, attempt = "8f14e45f-ceea-467a-9c1e-000000000001", "8f14e45f-ceea-467a-9c1e-000000000002"
	body := strings.Repeat("a", long)
	message := map[string]any{
		"id": post, "body": body, "reply_body": body, "target": "session:s1", "in_reply_to": nil, "author": alice,
		"issue_key": "PRIV-1", "deliveries": []any{}, "created_at": "2026-12-29T00:00:00Z",
	}
	mention := Mention{Target: "session:s1", Delivery: "steer"}
	attempts := []CommentDelivery{{CommentID: post, Target: "session:s1", Attempt: 1, Delivery: "steer", State: DeliveryStatePending}}
	for len(encoded(attempts)) <= StandInFieldBytes {
		attempts = append(attempts, CommentDelivery{CommentID: post, Target: "session:s2", Attempt: 1, Delivery: "steer", State: DeliveryStatePending})
	}
	comment := map[string]any{
		"id": post, "body": body, "artifact_id": nil, "artifact_name": strings.Repeat("n", long), "reply_to": nil, "ask_id": nil,
		"author": alice, "issue_key": "PRIV-1", "created_at": "2026-12-29T00:00:00Z",
		"mentions": []Mention{mention, mention, mention, mention, mention}, "deliveries": attempts,
	}
	for _, tc := range []struct {
		name    string
		event   map[string]any
		mode    map[string]any
		absent  []string
		present map[string]string
	}{
		{name: "an event", event: event("message.created", message), absent: []string{"body", "reply_body"}, present: map[string]string{"id": encoded(post), "deliveries": "[]"}},
		{
			name: "a delivery of a message", event: event("message.created", message),
			mode: map[string]any{"attempt": 1, "mode": "steer"}, absent: []string{"reply_body"},
			present: map[string]string{"id": encoded(post), "body": `""`, "body_truncated": "true", "target": `"session:s1"`, "deliveries": "[]"},
		},
		{
			name: "a delivery of a comment", event: event("comment.created", comment),
			mode: map[string]any{"attempt": 1, "mode": "steer", "comment_id": attempt, "target": "session:s1"},
			present: map[string]string{
				"id": encoded(post), "body": `""`, "body_truncated": "true", "mentions": "[]",
				"deliveries": encoded(attempts[:1]), "artifact_name": encoded(strings.Repeat("n", long)),
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			frame := encoded(tc.event)
			if tc.mode != nil {
				frame = encoded(map[string]any{"event": tc.event, "delivery": tc.mode})
			}
			if !contracts.DispatchPayloadIsEvent([]byte(frame)) {
				t.Fatalf("UNKNOWN: a host does not read the whole frame %s", frame)
			}
			small := StandInFrame(frame)
			if !contracts.DispatchPayloadIsEvent([]byte(small)) {
				t.Fatalf("a host does not read the small frame %s", small)
			}
			var read map[string]json.RawMessage
			if err := json.Unmarshal([]byte(small), &read); err != nil {
				t.Fatalf("decode %s: %v", small, err)
			}
			if tc.mode != nil {
				if got, want := string(read["delivery"]), encoded(tc.mode); got != want {
					t.Errorf("the small frame's delivery is %s, want %s", got, want)
				}
				inner := read["event"]
				read = nil
				if err := json.Unmarshal(inner, &read); err != nil {
					t.Fatalf("decode the small frame's event %s: %v", inner, err)
				}
			}
			for _, field := range []string{"id", "seq", "issue_key", "project", "type", "actor"} {
				if got, want := string(read[field]), encoded(tc.event[field]); got != want {
					t.Errorf("the small frame's %s is %s, want %s", field, got, want)
				}
			}
			var payload map[string]json.RawMessage
			if err := json.Unmarshal(read["payload"], &payload); err != nil {
				t.Fatalf("decode the small payload %s: %v", read["payload"], err)
			}
			if string(payload["payload_omitted"]) != "true" {
				t.Errorf("the small payload %s does not say that the payload is left out", read["payload"])
			}
			for _, field := range tc.absent {
				if value, ok := payload[field]; ok {
					t.Errorf("the small payload holds %s of %d bytes, want it left out", field, len(value))
				}
			}
			for field, want := range tc.present {
				if got := string(payload[field]); got != want {
					t.Errorf("the small payload's %s is %s, want %s", field, got, want)
				}
			}
		})
	}
}
