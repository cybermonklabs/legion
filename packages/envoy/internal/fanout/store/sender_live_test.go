//go:build natslive

package store

import (
	"testing"
	"testing/synctest"
)

// A source's stated sender, which its publication digest reads, is the envelope's
// sender.session_id: an envelope naming its sender states it; a body that is no envelope, plain
// text or JSON that is no object, states none; and an envelope that names no sender, or whose
// sender is null, states none.
func TestTheStatedSenderIsTheEnvelopesSenderSessionID(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rows := []struct {
			name, body, want string
		}{
			{"an envelope naming its sender", `{"event_id":"evt-1","topic":"test","sender":{"session_id":"ses_a","machine":"m1"}}`, "ses_a"},
			{"a body that is plain text", "plain text", ""},
			{"a JSON body that is no object", `["ses_a"]`, ""},
			{"an envelope that names no sender", `{"event_id":"evt-1","topic":"test"}`, ""},
			{"an envelope whose sender is null", `{"event_id":"evt-1","sender":null}`, ""},
		}
		for _, row := range rows {
			if got := statedSender([]byte(row.body)); got != row.want {
				t.Errorf("%s states the sender %q, want %q", row.name, got, row.want)
			}
		}
	})
}
