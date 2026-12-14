package outbox

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestAnExpiredKeptMessageClearsOnlyTheSettledAttemptsHold(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	post := seedRolePost(t, database, listenerwire.DispatchPostMessage, "held-expiry")
	seedRoleAttempts(t, database, post, "held-expiry",
		roleAttempt{attempt: 1, delivery: "steer", session: "", envelope: "kept-envelope", state: "queued", failure: sqlNull},
		roleAttempt{attempt: 2, delivery: "steer", session: "s1", envelope: "kept-envelope", state: "sent", failure: sqlNull})
	if _, err := database.Pool.Exec(t.Context(), `update message_deliveries set held_reason = 'record_unsaved', held_at = now() where message_id = $1`, post.ID); err != nil {
		t.Fatal(err)
	}
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	attempts, found, err := keptMessageAttempts(t.Context(), tx, post, "role:held-expiry")
	if err != nil || !found {
		t.Fatalf("read kept attempt: found=%t, %v", found, err)
	}
	settled, err := attempts.fail(t.Context(), tx, "kept-envelope", "The kept copy expired.")
	if err != nil || len(settled) != 1 || settled[0].attempt != 1 {
		t.Fatalf("expiry: %+v, %v", settled, err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	for attempt, wantHeld := range map[int]bool{1: false, 2: true} {
		var reason, stamp bool
		if err := database.Pool.QueryRow(t.Context(), `select held_reason is not null, held_at is not null from message_deliveries where message_id = $1 and attempt = $2`, post.ID, attempt).Scan(&reason, &stamp); err != nil {
			t.Fatal(err)
		}
		if reason != wantHeld || stamp != wantHeld {
			t.Errorf("attempt %d after kept-copy expiry: held reason=%t, timestamp=%t, want both %t", attempt, reason, stamp, wantHeld)
		}
	}
}
