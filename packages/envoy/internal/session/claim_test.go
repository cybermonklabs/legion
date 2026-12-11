package session

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// Session routes are keyed by session ID, but a harness can keep session state on shared disk, so
// several live processes can hold the same session at once: the process explicitly driving it,
// plus any process that merely has it loaded. Every such process heartbeats a claim, and the
// route follows whichever claim was written last.

func TestSessionRegistry_PutWritesTheLatestClaimThrough(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(10*time.Minute), WithSessionRequestWait(testwait.UntilGiveUp(t)))
	if err != nil {
		t.Fatalf("failed to open session registry: %v", err)
	}

	if err := reg.Put("ses_rehomed", SessionEntry{MachineID: "m", Dir: "/work/bystander"}); err != nil {
		t.Fatalf("bystander put failed: %v", err)
	}
	if err := reg.Put("ses_rehomed", SessionEntry{MachineID: "m", Dir: "/work/driver"}); err != nil {
		t.Fatalf("driver put failed: %v", err)
	}

	got, err := reg.Get("ses_rehomed")
	if err != nil {
		t.Fatalf("get failed: %v", err)
	}
	if got.Dir != "/work/driver" {
		t.Fatalf("expected the latest claim to take the route, got %+v", got)
	}
	if got.UpdatedAt == 0 {
		t.Fatalf("expected the write to stamp the entry with the moment of the claim, got %+v", got)
	}
}

// A registration's write answers the registration time it stamped (PutWithin), and so does a role
// claim's refresh (PutClearingGap), from the pass whose write landed: cmd/listener stamps the
// renewal and the claim that follow in the same request with it, so the answer is the moment the
// stored record carries, which a role lookup judges the session by.
func TestTheRegistrationWritesAnswerTheTimeTheyStamped(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	now := &clock{}
	r := openBindingRegistry(t, client, WithSessionClock(now.Now))
	ctx := testwait.Context(t)
	const sessionID = "ses_stamp_answered"
	requireStamped := func(what string, answered int64) {
		t.Helper()
		stored, found, err := r.StoredByWriter(ctx, sessionID)
		if err != nil || !found {
			t.Fatalf("read %s after %s: found=%t err=%v", sessionID, what, found, err)
		}
		if answered <= 0 || answered != stored.UpdatedAt {
			t.Fatalf("%s answered the registration time %d, want the %d its record carries", what, answered, stored.UpdatedAt)
		}
	}

	registered, err := r.PutWithin(ctx, sessionID, SessionEntry{MachineID: "edge-a", Projects: []string{"PRIV"}})
	if err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	requireStamped("the registration", registered)

	now.advance(time.Second)
	_, _, refreshed, err := r.PutClearingGap(ctx, sessionID, "edge-a", true, []string{"PRIV"})
	if err != nil {
		t.Fatalf("PutClearingGap(%s): %v", sessionID, err)
	}
	requireStamped("the claim's refresh", refreshed)
	if refreshed <= registered {
		t.Fatalf("the refresh a second after the registration answered %d, the registration %d: want the refresh's own, later stamp", refreshed, registered)
	}
}
