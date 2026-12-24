package session

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
)

func TestDefaultRegistryWindowKeepsARegistrationLiveForFiveMinutes(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now().Truncate(time.Millisecond))
	registry, err := OpenSessionRegistry(t.Context(), setupNATS(t).Conn,
		WithSessionReplicas(1), WithSessionTTL(time.Hour), withSessionFakeClock(fake))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	const id = "ses_default_window"
	if err := registry.Put(id, SessionEntry{Port: 1, MachineID: "box"}); err != nil {
		t.Fatalf("register session: %v", err)
	}

	fake.Advance(5*time.Minute - time.Millisecond)
	if _, got := registry.Lookup(id); got != Live {
		t.Fatalf("just before the default window: got %s, want %s", got, Live)
	}
	fake.Advance(time.Millisecond)
	if _, got := registry.Lookup(id); got != Live {
		t.Fatalf("at the default window: got %s, want %s", got, Live)
	}
	fake.Advance(time.Millisecond)
	if _, got := registry.Lookup(id); got != Unresponsive {
		t.Fatalf("past the default window: got %s, want %s", got, Unresponsive)
	}
}
