//go:build testhooks

package docs

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func beginRefusedAtItsStep(t *testing.T, service *Service) pgx.Tx {
	t.Helper()
	refuse := func(context.Context, pgx.Tx) error { return errors.New("a step refused the transaction") }
	tx, err := service.store.Pool.Begin(store.WithFenceStep(context.Background(), refuse))
	if err != nil {
		t.Fatalf("begin the write: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	return tx
}

// A commit that a step refused before its COMMIT (a *store.BeforeCommitError, as the Legion
// fence's step refuses one) is known to have rolled back, which a commit that failed otherwise is
// not: the room the write was made on does not fail, holds its text, and stands where it stood with
// none of the write's versions in flight, the write's slot is released, and the room still stores
// what a browser types. A commit that failed otherwise still fails the room, which reloads the
// durable document (TestFailedLiveWritesReloadTheDurableDocument).
func TestACommitRefusedBeforeItsCOMMITLeavesItsRoomAsItWas(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		fails bool
	}{
		{name: "refused before its COMMIT"},
		{name: "failed at its COMMIT", fails: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.hooks = newTestHooks()
			seedServiceText(t, service, artifactID, "before")
			ctx := context.Background()
			if err := service.warmLiveDocument(ctx, artifactID); err != nil {
				t.Fatalf("load the room: %v", err)
			}
			live := service.srv.GetDoc(artifactID)
			cursor := service.cursorOf(live)
			if cursor == nil {
				t.Fatal("the room keeps no cursor")
			}
			through, above := cursor.held()
			var tx pgx.Tx
			if row.fails {
				plain, err := service.store.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the write: %v", err)
				}
				defer func() { _ = plain.Rollback(ctx) }()
				tx = refusedCommitTx{Tx: plain}
			} else {
				tx = beginRefusedAtItsStep(t, service)
			}
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "replace", Find: "before", With: "after"}}, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
				t.Fatalf("apply the write: %v", err)
			}
			write := ledger.live[artifactID]
			if write == nil || write.point.cursor != cursor || len(write.versions) == 0 {
				t.Fatal("the write appended no update on the room's own fork, so its commit advances no cursor of the room")
			}
			err := ledger.Commit(ctx)
			counters, countErr := service.RoomCounters(artifactID)
			if countErr != nil {
				t.Fatalf("read the room's counters: %v", countErr)
			}
			if row.fails {
				if err == nil || errors.As(err, new(*store.BeforeCommitError)) || counters.RoomFailures != 1 {
					t.Fatalf("the commit answered %v and failed %d rooms, want its failure and the room failed", err, counters.RoomFailures)
				}
				return
			}
			if !errors.As(err, new(*store.BeforeCommitError)) {
				t.Fatalf("the commit answered %v, want the step's refusal", err)
			}
			if counters.RoomFailures != 0 {
				t.Fatalf("the refused commit failed %d rooms, want none", counters.RoomFailures)
			}
			if gotThrough, gotAbove := cursor.held(); gotThrough != through || !slices.Equal(gotAbove, above) {
				t.Fatalf("the room's cursor holds every update through %d and %v after the refused commit, want %d and %v as before it",
					gotThrough, gotAbove, through, above)
			}
			if waiting := inFlightVersions(cursor); len(waiting) != 0 {
				t.Fatalf("the room's cursor holds %v in flight after the refused commit, want none", waiting)
			}
			if !write.finished {
				t.Fatal("the refused write still holds its room's slot")
			}
			if service.srv.GetDoc(artifactID) != live {
				t.Fatal("the room was replaced after the refused commit")
			}
			if text, err := service.Text(ctx, artifactID); err != nil || text != "before\n" {
				t.Fatalf("the live document reads %q (%v) after the refused commit, want %q as before it", text, err, "before\n")
			}
			requireRoomStillWrites(t, service, artifactID, 1)
		})
	}
}

// A settlement that writes nothing of its own into its room still stores, with its version, the
// browser edits that the room holds unstored (Ledger.flushThrough). Where a step refuses its commit,
// the room holds no more than those edits, so it does not fail: each edit is stored once by its own
// append, and the room goes on writing.
func TestARefusedSettlementThatOnlyFlushedAnEditLeavesItsRoom(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	service.hooks = newTestHooks()
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	if err := service.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	if err := service.HoldRoomPersistenceUntilFlush(artifactID, time.Hour); err != nil {
		t.Fatalf("hold the room's appends: %v", err)
	}
	testcleanup.Add(t, func() { service.hooks.releaseFlushHold(artifactID) })
	typeInRoom(t, service, artifactID, 1, model.Actor{Kind: "user", ID: "bob"}, appendBlocks(t, "Bob's paragraph.\n"))
	testwait.Until(t, "Bob's edit to be handed to the room's persistence and held there", func() (int, bool) {
		return 0, !service.hasPendingUpdates(artifactID) && service.hasDurableAppend(artifactID)
	})
	saved, head := savedVersion(t, service.store, artifactID), storedHead(t, service.store, artifactID)

	var inTransaction int64
	step := func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `select max(version) from doc_updates where artifact_id = $1`, artifactID).Scan(&inTransaction); err != nil {
			return err
		}
		return errors.New("a step refused the transaction")
	}
	state := service.lockState(artifactID)
	generation := state.roomGeneration
	service.unlockState(artifactID, state)
	outcome := service.settleRoomWithin(store.WithFenceStep(ctx, step), artifactID, generation, false)
	if !errors.As(outcome.err, new(*store.BeforeCommitError)) {
		t.Fatalf("the settlement ended with %v, want the step's refusal", outcome.err)
	}
	if inTransaction != head+1 {
		t.Fatalf("the refused settlement reached its commit at update %d, want %d: Bob's edit and no repair", inTransaction, head+1)
	}
	if number, stored := savedVersion(t, service.store, artifactID), storedHead(t, service.store, artifactID); number != saved || stored != head {
		t.Fatalf("after the refusal the document is at version %d and update %d, want %d and %d as before it", number, stored, saved, head)
	}

	service.hooks.releaseFlushHold(artifactID)
	waitForLandedAppends(t, service, artifactID)
	counters, err := service.RoomCounters(artifactID)
	if err != nil {
		t.Fatalf("read the room's counters: %v", err)
	}
	if counters.RoomFailures != 0 {
		t.Fatalf("%d rooms failed around the refused settlement, want none", counters.RoomFailures)
	}
	requireRoomStillWrites(t, service, artifactID, 2)
	if stored := storedMarkdown(t, service.store, artifactID); strings.Count(stored, "Bob's paragraph.") != 1 {
		t.Fatalf("the stored document = %q, want Bob's paragraph once", stored)
	}
}

// A live write stores the browser edits its room holds unstored in its own transaction
// (Ledger.flushThrough). Where a step refuses that transaction, those edits are not stored, the room
// still holds them and does not fail, so each edit's own append must store it: one that starts after
// the refusal, and one that already waits on the document's advisory lock, which the refusal's
// rollback gives it before the refused write has dropped the version numbers it had in flight, the
// numbers that append then takes.
func TestABrowserEditThatARefusedWriteFlushedIsStoredByItsOwnAppend(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		queued bool
	}{
		{name: "an append that starts after the refusal"},
		{name: "an append queued behind the refused write", queued: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			service.hooks = newTestHooks()
			seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
			ctx := context.Background()
			if err := service.warmLiveDocument(ctx, artifactID); err != nil {
				t.Fatalf("load the room: %v", err)
			}
			waitForLandedAppends(t, service, artifactID)
			if err := service.HoldRoomPersistenceUntilFlush(artifactID, time.Hour); err != nil {
				t.Fatalf("hold the room's appends: %v", err)
			}
			testcleanup.Add(t, func() { service.hooks.releaseFlushHold(artifactID) })
			typeInRoom(t, service, artifactID, 1, model.Actor{Kind: "user", ID: "bob"}, appendBlocks(t, "Bob's paragraph.\n"))
			testwait.Until(t, "Bob's edit to be handed to the room's persistence and held there", func() (int, bool) {
				return 0, !service.hasPendingUpdates(artifactID) && service.hasDurableAppend(artifactID)
			})

			joined, ledger := service.Join(ctx, beginRefusedAtItsStep(t, service))
			defer ledger.Discard()
			if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{
				{Op: "insert", Markdown: "Agent's paragraph.", After: "Second."},
			}, model.Actor{Kind: "session", ID: "agent-session"}, nil); err != nil {
				t.Fatalf("an agent's edit into the resident room: %v", err)
			}
			if flush := ledger.flushFor(artifactID); flush == nil || len(flush.versions) == 0 {
				t.Fatal("the agent's write stored no edit of the room with its own, so nothing here is tested")
			}
			if row.queued {
				service.hooks.releaseFlushHold(artifactID)
				waitForLockWait(t, ctx, service.store, "%pg_advisory_xact_lock%", nil)
			}
			if err := ledger.Commit(ctx); !errors.As(err, new(*store.BeforeCommitError)) {
				t.Fatalf("the agent's commit answered %v, want the step's refusal", err)
			}
			if !row.queued {
				if stored := storedMarkdown(t, service.store, artifactID); strings.Contains(stored, "paragraph.") {
					t.Fatalf("the refused write stored %q, want neither its own text nor the edit it flushed", stored)
				}
				service.hooks.releaseFlushHold(artifactID)
			}

			waitForLandedAppends(t, service, artifactID)
			counters, err := service.RoomCounters(artifactID)
			if err != nil {
				t.Fatalf("read the room's counters: %v", err)
			}
			if counters.RoomFailures != 0 {
				t.Fatalf("%d rooms failed around the refused write, want none", counters.RoomFailures)
			}
			stored := storedMarkdown(t, service.store, artifactID)
			if strings.Count(stored, "Bob's paragraph.") != 1 || strings.Contains(stored, "Agent's paragraph.") {
				t.Fatalf("the stored document = %q, want Bob's paragraph once and not the refused write's", stored)
			}
			if waiting := inFlightVersions(residentCursor(t, service, artifactID)); len(waiting) != 0 {
				t.Fatalf("the room's cursor holds %v in flight once its append landed, want none", waiting)
			}
			requireRoomStillWrites(t, service, artifactID, 2)
			if stored := storedMarkdown(t, service.store, artifactID); strings.Count(stored, "Bob's paragraph.") != 1 {
				t.Fatalf("the stored document = %q after the room's next edit, want Bob's paragraph once", stored)
			}
		})
	}
}
