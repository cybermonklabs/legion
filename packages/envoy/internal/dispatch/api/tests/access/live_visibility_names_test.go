//go:build testhooks

package access_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

// TestALiveEventNamesNothingOfAHiddenProject: ALPHA and BRAVO are private, bob is a member of ALPHA and
// carol of both. Two events of ALPHA's issue each name something of BRAVO: an issue that a published text
// refers to, and an agent that begins to follow a question. Bob gets both events without the name, from both
// versions of the event log, from an open socket and from a replay from position 0. Control: carol gets each
// name in each of the four.
func TestALiveEventNamesNothingOfAHiddenProject(t *testing.T) {
	t.Parallel()
	const last = "The last mark in the shared project"
	world := newLiveVisibilityWorld(t, nil)
	live := world.feeds(t)
	world.storeEvent(t, "ALPHA-1", "", "references.published", map[string]any{
		"references_changed": []map[string]any{{"kind": "issue", "id": "BRAVO-1"}},
	})
	world.storeEvent(t, "ALPHA-1", "", "ask.follower_added", map[string]any{"ask_id": uuid.NewString(), "session_id": liveAgentOfBravo})
	world.comment(t, "ALPHA-1", last)
	for login, both := range map[string]bool{liveReaderOfAlpha: false, liveReaderOfBoth: true} {
		for way, sent := range world.eventsSent(t, login, live[login], last) {
			for _, named := range []struct{ kind, what, name string }{
				{"references.published", "an issue that a text refers to", "BRAVO-1"},
				{"ask.follower_added", "an agent that follows a question", liveAgentOfBravo},
			} {
				t.Run(login+" reads "+named.what+" from "+way, func(t *testing.T) {
					if !strings.Contains(sent, `"`+named.kind+`"`) {
						t.Errorf("%s does not bring %s the %s of ALPHA-1: %s", way, login, named.kind, sent)
					}
					if strings.Contains(sent, named.name) != both {
						t.Errorf("%s names %s to %s: %t, want %t: %s", way, named.name, login, !both, both, sent)
					}
				})
			}
		}
	}
}
