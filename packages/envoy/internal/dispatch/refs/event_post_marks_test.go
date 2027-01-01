package refs

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestADeletedPostsStoredTextIsWithheldFromItsEvents(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	deleted := EventPostMarks{editedAt: &at, deletedAt: &at, deletedBy: &model.Actor{Kind: "user", ID: "alice"}, quoteCleared: true}
	for _, tc := range []struct {
		name, kind, payload, want string
		post                      EventPost
	}{
		{
			"a comment with a member no build declares", "comment.created",
			`{"id":"c-1","body":"gone","body_truncated":true,"suggestion":{"replace_with":"gone"},"anchor":{"artifact_id":"a-1","quote":"gone","future":9007199254740993},"future":9007199254740993}`,
			`{"anchor":{"artifact_id":"a-1","future":9007199254740993,"quote":""},"deleted_at":"2026-05-01T12:00:00Z","deleted_by":{"kind":"user","id":"alice"},"edited_at":"2026-05-01T12:00:00Z","future":9007199254740993,"id":"c-1"}`,
			EventPost{Kind: ItemComment, ID: "c-1"},
		},
		{
			"a comment whose nested members are stored by length", "comment.edited",
			`{"id":"c-1","body":"gone","references_changed":[{"id":"k-1","kind":"ask","issue_key":"DSP-1"}]}`,
			`{"deleted_at":"2026-05-01T12:00:00Z","deleted_by":{"kind":"user","id":"alice"},"edited_at":"2026-05-01T12:00:00Z","id":"c-1","references_changed":[{"id":"k-1","issue_key":"DSP-1","kind":"ask"}]}`,
			EventPost{Kind: ItemComment, ID: "c-1"},
		},
		{
			"a comment with no anchor", "comment.edited",
			`{"id":"c-1","body":"gone","anchor":null}`,
			`{"anchor":null,"deleted_at":"2026-05-01T12:00:00Z","deleted_by":{"kind":"user","id":"alice"},"edited_at":"2026-05-01T12:00:00Z","id":"c-1"}`,
			EventPost{Kind: ItemComment, ID: "c-1"},
		},
		{
			"a message that does not decode", "message.created",
			`{"id":"m-1","body":"gone","target":7}`,
			`{"deleted_at":"2026-05-01T12:00:00Z","deleted_by":{"kind":"user","id":"alice"},"edited_at":"2026-05-01T12:00:00Z","id":"m-1","target":7}`,
			EventPost{Kind: ItemMessage, ID: "m-1"},
		},
		{
			"a message that does not decode, with the name of its id in capitals", "message.created",
			`{"ID":"m-1","body":"gone","target":7}`,
			`{"ID":"m-1","deleted_at":"2026-05-01T12:00:00Z","deleted_by":{"kind":"user","id":"alice"},"edited_at":"2026-05-01T12:00:00Z","target":7}`,
			EventPost{Kind: ItemMessage, ID: "m-1"},
		},
	} {
		post, named := EventPostOf(tc.kind, []byte(tc.payload))
		if !named || post != tc.post {
			t.Errorf("%s: post = %+v (%t), want %+v", tc.name, post, named, tc.post)
		}
		got, err := MarkEventPayload(tc.kind, []byte(tc.payload), deleted)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != tc.want {
			t.Errorf("%s: payload = %s, want %s", tc.name, got, tc.want)
		}
	}
	for kind, payload := range map[string]string{
		"comment.created": `{"body":"no id"}`,
		"comment.deleted": `{"id":"c-1"}`,
		"message.created": `{"id":7}`,
	} {
		if post, named := EventPostOf(kind, []byte(payload)); named {
			t.Errorf("%s %s names %+v, want no post", kind, payload, post)
		}
	}
}
