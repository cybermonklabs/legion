package outbox

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestNoEventEnvelopeSaysAnythingAboutAReply(t *testing.T) {
	t.Parallel()
	const ask = "00000000-0000-0000-0000-000000000030"
	for _, tc := range []struct {
		name  string
		event model.Event
		want  string
	}{
		{
			name: "an answered ask, a receipt that stays silent",
			event: model.Event{
				ID: 1, Project: "TT", IssueKey: new("T-1"), Type: "ask.answered", CreatedAt: fixtureTime,
				Payload: map[string]any{"id": ask, "answer": "Approve", "urgency": "high"},
			},
		},
		{
			name: "an approved artifact, the other one",
			event: model.Event{
				ID: 2, Project: "TT", IssueKey: new("T-1"), Type: "artifact.approved", CreatedAt: fixtureTime,
				Payload: map[string]any{
					"artifact_id": "00000000-0000-0000-0000-000000000040",
					"name":        "spec.md", "version": 3, "ask_id": ask,
				},
			},
		},
		{
			name: "an opened ask, which wants an answer the envelope does not name",
			event: model.Event{
				ID: 3, Project: "TT", IssueKey: new("T-1"), Type: "ask.opened", CreatedAt: fixtureTime,
				Payload: map[string]any{"id": ask, "question": "Which approach?", "urgency": "high"},
			},
		},
		{
			name: "a comment",
			event: model.Event{
				ID: 4, Project: "TT", IssueKey: new("T-1"), Type: "comment.created", CreatedAt: fixtureTime,
				Payload: map[string]any{"id": "comment-9", "body": "Slice 3 is pushed."},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			item, err := envelope(tc.event, "", nil)
			if err != nil {
				t.Fatalf("envelope: %v", err)
			}
			if err := item.Validate(); err != nil {
				t.Fatalf("validate envelope: %v", err)
			}
			raw, err := json.Marshal(item)
			if err != nil {
				t.Fatalf("marshal envelope: %v", err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatalf("decode envelope %s: %v", raw, err)
			}
			got := string(fields["expects_reply"])
			if _, present := fields["expects_reply"]; !present {
				got = ""
			}
			if got != tc.want {
				t.Fatalf("expects_reply of %s = %q, want %q", tc.event.Type, got, tc.want)
			}
		})
	}
}
