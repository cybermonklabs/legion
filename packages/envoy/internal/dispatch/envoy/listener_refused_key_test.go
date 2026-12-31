package envoy

import (
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerservertest"
)

func TestTheSessionListKeepsASessionWhoseIDTheInterestBucketRefuses(t *testing.T) {
	t.Parallel()
	const invalidKey = "ses:bad"
	server := listenerservertest.Start(t, listenerservertest.WithFinishedPrivateProjects())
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
