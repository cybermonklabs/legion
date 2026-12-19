package mergebotstore

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// cursorCase is a repository whose staging claim row holds no half cursor, the cursor a save
// moves it to, and the lock each holding holds against that save: another pod's renewal of the
// claim in flight, of this build, which holds the claim key first, or of an earlier build. The
// locks are written out as SQL, so the test needs none of the code it judges.
func cursorCase(t *testing.T) (*Store, *store.Store, halfCursor, map[string]storetest.InvocationHold) {
	t.Helper()
	database := storetest.Open(t)
	s := New(database.Pool)
	if claimed, err := s.ClaimStagingStep(t.Context(), "acme/widgets", 0); err != nil || !claimed {
		t.Fatalf("claim the staging step: %t, %v", claimed, err)
	}
	at, id, ordinal := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC), uuid.Must(uuid.NewV7()), 1
	renewal := `update merge_bot_staging_claims set claimed_at = now() where repo = 'acme/widgets'`
	this := storetest.InvocationRows(`select pg_advisory_xact_lock(hashtext('merge_bot_staging_claims:' || 'acme/widgets'))`, renewal)
	earlier := storetest.InvocationRows(renewal)
	return s, database, halfCursor{at: &at, id: &id, ordinal: &ordinal}, map[string]storetest.InvocationHold{
		"a writer of this build": this, "a writer of an earlier build": earlier,
	}
}

// requireCursorSaved fails t unless the claim row holds after's cursor.
func requireCursorSaved(t *testing.T, database *store.Store, after halfCursor) {
	t.Helper()
	var ordinal *int
	if err := database.Pool.QueryRow(context.Background(), `select half_cursor_ordinal from merge_bot_staging_claims where repo = 'acme/widgets' and half_cursor_id = $1`, *after.id).Scan(&ordinal); err != nil || ordinal == nil || *ordinal != *after.ordinal {
		t.Fatalf("the saved cursor's ordinal %v, %v; want %d", ordinal, err, *after.ordinal)
	}
}

// A save of the half cursor beside another pod's renewal of the staging claim held 6 s waits for
// it before its transaction begins (Verification v27, merge bot sites): every transaction of the
// save ends within 5 s, no transaction that waited is the one that wrote, the one that wrote began
// after the holder let go, and the cursor is saved.
func TestAHalfCursorSaveWaitsForTheStagingClaimBeforeItsTransaction(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	for _, holding := range []string{"a writer of this build", "a writer of an earlier build"} {
		t.Run(holding, func(t *testing.T) {
			_, database, after, holds := cursorCase(t)
			storetest.RecordInvocationWrites(t, database, "merge_bot_staging_claims")
			named := New(storetest.InvocationStore(t, database, "merge-bot-cursor-save").Pool)
			err, invocation := storetest.WitnessInvocation(t, database, "merge-bot-cursor-save", holds[holding], func(ctx context.Context) error {
				return named.saveHalfCursor(ctx, "acme/widgets", halfCursor{}, after)
			})
			if err != nil {
				t.Fatalf("the save: %v", err)
			}
			invocation.RequireMovedWait(t)
			requireCursorSaved(t, database, after)
		})
	}
}

// A save whose context ends while it waits behind the claim's renewal answers the cancellation and
// leaves no transaction open and no lock held, and the same save once the holder let go saves.
func TestAHalfCursorSaveCancelledInItsWaitLeavesNothing(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	for _, holding := range []string{"a writer of this build", "a writer of an earlier build"} {
		t.Run(holding, func(t *testing.T) {
			s, database, after, holds := cursorCase(t)
			named := New(storetest.InvocationStore(t, database, "merge-bot-cursor-save").Pool)
			storetest.CancelledInvocation(t, database, "merge-bot-cursor-save", holds[holding], func(ctx context.Context) error {
				return named.saveHalfCursor(ctx, "acme/widgets", halfCursor{}, after)
			})
			if err := s.saveHalfCursor(t.Context(), "acme/widgets", halfCursor{}, after); err != nil {
				t.Fatal(err)
			}
			requireCursorSaved(t, database, after)
		})
	}
}
