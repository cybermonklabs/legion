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
				ID: 1, IssueKey: new("T-1"), Project: "TT", Type: "ask.answered", CreatedAt: fixtureTime,
				Payload: answeredPayload(model.Ask{ID: ask, Urgency: "high", Answer: &model.AskAnswer{Selected: []string{"Approve"}}}),
			},
		},
		{
			name: "an approved artifact, the other one",
			event: model.Event{
				ID: 2, IssueKey: new("T-1"), Project: "TT", Type: "artifact.approved", CreatedAt: fixtureTime,
				Payload: model.ArtifactReviewEventPayload{
					ArtifactID: "00000000-0000-0000-0000-000000000040",
					Name:       "spec.md", Version: 3, AskID: new(ask),
				},
			},
		},
		{
			name: "an opened ask, which wants an answer the envelope does not name",
			event: model.Event{
				ID: 3, IssueKey: new("T-1"), Project: "TT", Type: "ask.opened", CreatedAt: fixtureTime,
				Payload: model.NewAskOpenedEventPayload(model.Ask{ID: ask, Question: "Which approach?", Urgency: "high"}, model.ReferenceChanges{}, ""),
			},
		},
		{
			name: "a comment",
			event: model.Event{
				ID: 4, IssueKey: new("T-1"), Project: "TT", Type: "comment.created", CreatedAt: fixtureTime,
				Payload: model.CommentEventPayload{Comment: model.Comment{ID: "comment-9", Body: "Slice 3 is pushed."}},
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
