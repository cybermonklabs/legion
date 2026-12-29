//go:build testhooks

package docs

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// deadlockTheNextLinkWrite ends the next statement that writes a document's links as Postgres ends a deadlock. The count of
// tries is a sequence, which a rollback leaves as it is.
func deadlockTheNextLinkWrite(t *testing.T, ctx context.Context, database *store.Store) (tries func() int) {
	t.Helper()
	if _, err := database.Pool.Exec(ctx, `
		create sequence link_writes;
		create function deadlock_link_write() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
		begin
			if nextval('link_writes') = 1 then
				raise exception 'deadlock detected' using errcode = 'deadlock_detected';
			end if;
			return null;
		end $$;
		create trigger deadlock_link_write before delete on block_refs for each statement execute function deadlock_link_write();
	`); err != nil {
		t.Fatalf("deadlock the next write of a document's links: %v", err)
	}
	return func() int {
		t.Helper()
		var tries int
		if err := database.Pool.QueryRow(ctx, `select case when is_called then last_value else 0 end from link_writes`).Scan(&tries); err != nil {
			t.Fatalf("count the writes of the document's links: %v", err)
		}
		return tries
	}
}

func latestStoredMarkdown(t *testing.T, ctx context.Context, database *store.Store, artifactID string) string {
	t.Helper()
	var markdown string
	if err := database.Pool.QueryRow(ctx, `
		select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, artifactID).Scan(&markdown); err != nil {
		t.Fatalf("read the document's latest version: %v", err)
	}
	return markdown
}

const (
	typedBefore = "First.\n\nSecond.\n"
	typedAfter  = "First, as DOC-7 says.\n\nSecond.\n"
)

// TestASettlementThatEndsInADeadlockIsMadeAgainByItself: the edit was stored as it was typed, so the settlement that ends
// takes nothing of it along, and the document's own timer makes the next one.
func TestASettlementThatEndsInADeadlockIsMadeAgainByItself(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	fake := clocktest.New(time.Now())
	service, artifactID := newSettleRetryService(t, fake)
	seedServiceText(t, service, artifactID, typedBefore)
	settleCurrentGeneration(t, service, artifactID)
	tries := deadlockTheNextLinkWrite(t, ctx, service.store)

	stored := storedUpdateCount(t, service.store, artifactID)
	editAsConnectedPeer(t, service, artifactID, 1, storedOrderBob, replaceRun("First.", "First, as DOC-7 says."))
	waitForLandedAppends(t, service, artifactID)
	for settlement := range 2 {
		due := fake.Now().Add(service.settle)
		fake.AwaitArmedAt(t, "the document's next settlement", due)
		fake.Advance(service.settle)
		testwait.Until(t, "the settlement to write the document's links", func() (int, bool) {
			made := tries()
			return made, made > settlement
		})
		if settlement == 0 {
			if got := latestStoredMarkdown(t, ctx, service.store, artifactID); got != typedBefore {
				t.Fatalf("the settlement that ended in a deadlock left the version %q, want %q", got, typedBefore)
			}
			if got := storedUpdateCount(t, service.store, artifactID); got <= stored {
				t.Fatalf("the document holds %d stored edits after the deadlock, want more than the %d before the edit", got, stored)
			}
		}
	}
	testwait.Until(t, "the next settlement to store what was typed", func() (string, bool) {
		got := latestStoredMarkdown(t, ctx, service.store, artifactID)
		return got, got == typedAfter
	})
}

// TestASettlementThatEndsInADeadlockLeavesTheRoomItsUnstoredEdit: an edit that is not stored yet is stored in the
// settlement's own transaction, so the deadlock takes that write back.
func TestASettlementThatEndsInADeadlockLeavesTheRoomItsUnstoredEdit(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	service, artifactID, entered, release := heldAppendService(t)
	stored := storedUpdateCount(t, service.store, artifactID)
	editAsConnectedPeer(t, service, artifactID, 1, storedOrderBob, replaceRun("First.", "First, as DOC-7 says."))
	awaitHeldAppend(t, entered)
	tries := deadlockTheNextLinkWrite(t, ctx, service.store)

	settleNow(service, artifactID)
	if made := tries(); made != 1 {
		t.Fatalf("the settlement wrote the document's links %d times, want once, so that it ended in the deadlock", made)
	}
	if got := storedUpdateCount(t, service.store, artifactID); got != stored {
		t.Fatalf("the document holds %d stored edits after the deadlock, want the %d before the edit", got, stored)
	}

	release()
	waitForLandedAppends(t, service, artifactID)
	if got := storedUpdateCount(t, service.store, artifactID); got != stored+1 {
		t.Fatalf("the document holds %d stored edits once its room stored again, want %d: the edit, once", got, stored+1)
	}
	settleCurrentGeneration(t, service, artifactID)
	if got := latestStoredMarkdown(t, ctx, service.store, artifactID); got != typedAfter {
		t.Fatalf("the settlement after the deadlock stored %q, want %q", got, typedAfter)
	}
	assertStoredOrder(t, service, artifactID)
}
