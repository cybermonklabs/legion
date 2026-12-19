package envoy

import (
	"testing"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerservertest"
)

// The listener's GET /v1/registry/<session_id> answers a live session whose id the interest bucket
// refuses as a key 200 with no roles and its topics the empty list (cmd/listener's
// TestTheSessionListKeepsASessionWhoseIDTheInterestBucketRefuses, which holds the route's answer
// and its log line). An earlier listener stored session ids past this one's write bound
// (listenerservertest.LegacySessionIDs); the unreadable one is past the interest bucket's get bound,
// and a direct bucket write can also store an id outside nats.go's key alphabet, `ses:bad`.
// Dispatch's envoy client reads a 413 or 400 from that route as a session that cannot exist
// (ErrNotFound), so it is asked through the real listener's route (listenerservertest): it must
// find each session.
func TestTheSessionListKeepsASessionWhoseIDTheInterestBucketRefuses(t *testing.T) {
	t.Parallel()
	const invalidKey = "ses:bad"
	server := listenerservertest.Start(t)
	_, unreadableLegacy := listenerservertest.LegacySessionIDs()
	for _, id := range []string{unreadableLegacy, invalidKey} {
		server.StoreSession(t, id, "refused")
	}

	dispatch := New(server.URL, WithToken(listenerservertest.SharedToken), WithCallDeadline(clock.DeadlineAt(testwait.GiveUpAt(t))))
	for _, id := range []string{unreadableLegacy, invalidKey} {
		t.Run("dispatch/"+id[:min(len(id), 8)], func(t *testing.T) {
			found, err := dispatch.Session(testwait.Context(t), id)
			if err != nil {
				t.Fatalf("Dispatch's envoy client asked for the live %d-byte session %.16s: %v; want it found", len(id), id, err)
			}
			if found.SessionID != id || found.Title != "refused" || len(found.Roles) != 0 {
				t.Fatalf("Dispatch's envoy client found %+v for the %d-byte session %.16s, want it by title with no roles", found, len(id), id)
			}
		})
	}
}
