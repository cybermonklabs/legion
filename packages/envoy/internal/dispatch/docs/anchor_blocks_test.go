package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestBackfillAnchorBlocksPinsResolvableLegacyRowsOnce(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "Introduction.\n\nTarget passage.\n")
	askID := insertAnchoredAsk(t, service, artifactID, "Target passage")
	commentID := insertAnchoredComment(t, service, artifactID, "Target passage")

	first, err := service.BackfillAnchorBlocks(context.Background())
	if err != nil {
		t.Fatalf("backfill anchor blocks: %v", err)
	}
	if first.Asks != 1 || first.Comments != 1 || first.Skipped != 0 {
		t.Fatalf("first backfill = %#v, want both rows updated", first)
	}

	wantBlockID, err := service.BlockForQuote(context.Background(), artifactID, "Target passage")
	if err != nil {
		t.Fatalf("resolve target block: %v", err)
	}
	for _, row := range []struct {
		id    string
		table string
	}{{askID, "asks"}, {commentID, "comments"}} {
		var encoded []byte
		if err := service.store.Pool.QueryRow(context.Background(), "select anchor from "+row.table+" where id = $1", row.id).Scan(&encoded); err != nil {
			t.Fatalf("load %s anchor: %v", row.table, err)
		}
		var anchor model.Anchor
		if err := json.Unmarshal(encoded, &anchor); err != nil {
			t.Fatalf("decode %s anchor: %v", row.table, err)
		}
		if anchor.BlockID == nil || *anchor.BlockID != wantBlockID {
			t.Fatalf("%s block_id = %v, want %q", row.table, anchor.BlockID, wantBlockID)
		}
	}

	second, err := service.BackfillAnchorBlocks(context.Background())
	if err != nil {
		t.Fatalf("repeat backfill anchor blocks: %v", err)
	}
	if second.Asks != 0 || second.Comments != 0 || second.Skipped != 0 {
		t.Fatalf("second backfill = %#v, want idempotent no-op", second)
	}
}

// TestTheAnchorBlockBackfillWaitsForTheRowsOwnerOutsideItsTransaction holds the owner of an ask
// and a comment the backfill pins (backfillAnchorBlock, refs.LockItemOwner) in another session
// for storetest.HeldWaitSpan once the backfill's backend queues behind it, under each owner lock
// protocol (requireHeldDocumentRunOutside). The backfill waits on the hold's statement with no
// transaction older than storetest.HeldWaitTransactionBound, its wait and its write in different
// virtualtransactions, and once the lock is given back pins both rows.
func TestTheAnchorBlockBackfillWaitsForTheRowsOwnerOutsideItsTransaction(t *testing.T) {
	// Not parallel: it checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold.
	for _, protocol := range heldOwnerProtocols {
		t.Run(protocol.name, func(t *testing.T) {
			requireHeldDocumentRunOutside(t, protocol, storetest.HeldWaitSpan, readyHeldAnchorBackfill)
		})
	}
}

// readyHeldAnchorBackfill is an ask and a comment anchored in a document, whose anchors pin no
// block yet, and the backfill that pins them (BackfillAnchorBlocks), which takes the rows' owner.
func readyHeldAnchorBackfill(t *testing.T) heldDocumentRun {
	t.Helper()
	service, artifactID := newTestService(t)
	// No settlement runs during the hold: it would queue on the document's owner beside the backfill.
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Introduction.\n\nTarget passage.\n")
	askID := insertAnchoredAsk(t, service, artifactID, "Target passage")
	commentID := insertAnchoredComment(t, service, artifactID, "Target passage")
	var issueKey, documentID *string
	if err := service.store.Pool.QueryRow(context.Background(), `select issue_key, artifact_id::text from comments where id = $1`, commentID).Scan(&issueKey, &documentID); err != nil {
		t.Fatalf("read the comment's owner: %v", err)
	}
	owner := store.OwnerOf(issueKey, documentID)
	if owner == nil {
		t.Fatal("the comment stands under no owner, so this test proves nothing")
	}
	return heldDocumentRun{
		database: service.store,
		owner:    *owner,
		run: func(ctx context.Context) error {
			report, err := service.BackfillAnchorBlocks(ctx)
			if err == nil && (report.Asks != 1 || report.Comments != 1 || report.Skipped != 0) {
				err = fmt.Errorf("the backfill = %+v, want the ask and the comment pinned", report)
			}
			return err
		},
		wrote: func(t *testing.T) bool {
			t.Helper()
			var pinned int
			if err := service.store.Pool.QueryRow(context.Background(), `
				select (select count(*) from asks where id = $1 and anchor->>'block_id' is not null)
				     + (select count(*) from comments where id = $2 and anchor->>'block_id' is not null)
			`, askID, commentID).Scan(&pinned); err != nil {
				t.Fatalf("read the anchors' block ids: %v", err)
			}
			return pinned == 2
		},
	}
}

// A settlement's anchor refresh owns two fields of an anchor, the quote and the orphan flag. It
// reads each open row's anchor and writes it back, so a write of the whole column erases whatever
// another writer put in that anchor after the refresh read it - here the block id the one-time
// BackfillAnchorBlocks repair pins. The advisory lock holds the settlement in its update of the
// asks, after it read the rows and before it updates the comments.
//
// Both writers take the row's owner lock - the settlement through its version write
// (lockArtifactOwner), the backfill through refs.LockItemOwner - so the interleaving cannot happen
// and the backfill parks on that lock until the settlement commits. What the test proves is that
// they serialise on the owner and that both writes stand: the refresh clears the orphan flag, the
// backfill pins the block, and the row carries both at the end.
func TestAnchorRefreshAndBackfillSerialiseOnTheRowsOwner(t *testing.T) {
	t.Parallel()
	const holdKey = int64(4815162342)
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Introduction.\n\nTarget passage.\n\nOther passage.\n")
	askID := insertAnchoredAsk(t, service, artifactID, "Other passage")
	commentID := insertAnchoredComment(t, service, artifactID, "Target passage")

	// Both rows are stale: their marks are live but their anchors say orphaned, so the refresh
	// has a reason to write each one. The ask's block is already pinned, which is what keeps the
	// backfill off the row the settlement locks first.
	if _, err := service.store.Pool.Exec(context.Background(), `
		update asks
		set anchor = jsonb_set(jsonb_set(anchor, '{orphaned}', to_jsonb(true)), '{block_id}', to_jsonb('already-pinned'::text), true)
		where id = $1
	`, askID); err != nil {
		t.Fatalf("stale the ask anchor: %v", err)
	}
	if _, err := service.store.Pool.Exec(context.Background(), `
		update comments set anchor = jsonb_set(anchor, '{orphaned}', to_jsonb(true)) where id = $1
	`, commentID); err != nil {
		t.Fatalf("stale the comment anchor: %v", err)
	}
	wantBlockID, err := service.BlockForQuote(context.Background(), artifactID, "Target passage")
	if err != nil {
		t.Fatalf("resolve target block: %v", err)
	}

	if _, err := service.store.Pool.Exec(context.Background(), `
		create function dispatch_test_hold_anchor_refresh() returns trigger language plpgsql as $$
		begin
			perform pg_advisory_xact_lock(4815162342);
			return new;
		end;
		$$
	`); err != nil {
		t.Fatalf("create anchor refresh hold function: %v", err)
	}
	if _, err := service.store.Pool.Exec(context.Background(), `
		create trigger dispatch_test_hold_anchor_refresh
		before update on asks for each row
		when (new.anchor is distinct from old.anchor)
		execute function dispatch_test_hold_anchor_refresh()
	`); err != nil {
		t.Fatalf("create anchor refresh hold trigger: %v", err)
	}
	testcleanup.Add(t, func() {
		_, _ = service.store.Pool.Exec(context.Background(), `drop trigger if exists dispatch_test_hold_anchor_refresh on asks`)
		_, _ = service.store.Pool.Exec(context.Background(), `drop function if exists dispatch_test_hold_anchor_refresh()`)
	})

	// A content change is what makes the settlement write a version, and a version write is what
	// refreshes the anchors.
	editLiveTree(t, service, artifactID, replaceRun("Introduction.", "Intro."))
	settleCtx := testwait.Context(t)
	if err := service.waitForPendingUpdates(settleCtx, artifactID); err != nil {
		t.Fatalf("wait for live updates to reach persistence: %v", err)
	}
	if err := service.waitForDurableAppends(settleCtx, artifactID); err != nil {
		t.Fatalf("wait for live updates to become durable: %v", err)
	}
	state := service.room(artifactID)
	state.mu.Lock()
	generation := state.roomGeneration
	state.mu.Unlock()

	hold, err := service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin anchor refresh hold: %v", err)
	}
	defer hold.Rollback(context.Background())
	if _, err := hold.Exec(context.Background(), `select pg_advisory_xact_lock($1)`, holdKey); err != nil {
		t.Fatalf("hold the anchor refresh: %v", err)
	}

	settled := make(chan struct{})
	go func() {
		defer close(settled)
		service.settleRoom(artifactID, generation)
	}()
	waitForHeldAnchorRefresh(t, service, holdKey, settled)

	// The backfill runs beside the held settlement, in a goroutine: it takes the comment's owner
	// lock, which the settlement's version write holds (lockArtifactOwner, refs.LockItemOwner), so
	// it parks there until the settlement commits. Its own wait is the proof, read off pg_locks
	// rather than off a clock.
	backfilled := make(chan backfillResult, 1)
	go func() {
		report, err := service.BackfillAnchorBlocks(context.Background())
		backfilled <- backfillResult{report: report, err: err}
	}()
	waitForHeldOwnerLock(t, service, store.IssueOwner("DOC-1"), backfilled)

	if err := hold.Rollback(context.Background()); err != nil {
		t.Fatalf("release the anchor refresh: %v", err)
	}
	testwait.Receive(t, "settleRoom to return once the anchor refresh's hold rolled back", settled)

	result := testwait.Receive(t, "the backfill to finish once the settlement released the comment's owner lock", backfilled)
	if result.err != nil {
		t.Fatalf("backfill anchor blocks after the settlement: %v", result.err)
	}
	backfill := result.report
	if backfill.Asks != 0 || backfill.Comments != 1 {
		t.Fatalf("backfill after the settlement = %#v, want the comment alone", backfill)
	}

	var encoded []byte
	if err := service.store.Pool.QueryRow(context.Background(), `select anchor from comments where id = $1`, commentID).Scan(&encoded); err != nil {
		t.Fatalf("load comment anchor: %v", err)
	}
	var anchor model.Anchor
	if err := json.Unmarshal(encoded, &anchor); err != nil {
		t.Fatalf("decode comment anchor: %v", err)
	}
	if anchor.BlockID == nil || *anchor.BlockID != wantBlockID {
		t.Fatalf("comment block_id after the settlement = %v, want %q", anchor.BlockID, wantBlockID)
	}
	if anchor.Orphaned {
		t.Fatalf("comment anchor stayed orphaned, so the settlement never refreshed it")
	}
}

// waitForHeldAnchorRefresh returns once the settlement is inside its anchor refresh, waiting on
// the advisory lock the test holds. The lock's own wait queue is the settlement's observable
// position; nothing here assumes how long a step takes. A closed settled means settleRoom
// returned, which it cannot do while the test's lock holds it in the refresh, so the test fails
// at once.
func waitForHeldAnchorRefresh(t *testing.T, service *Service, key int64, settled <-chan struct{}) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the settlement to reach its anchor refresh: a transaction waiting on the test's advisory lock %d", key), func() (int, bool) {
		select {
		case <-settled:
			t.Fatalf("settleRoom returned before it reached its anchor refresh and waited on the test's advisory lock %d", key)
		default:
		}
		var waiting int
		if err := service.store.Pool.QueryRow(context.Background(), `
			select count(*) from pg_locks
			where locktype = 'advisory' and not granted
				and database = (select oid from pg_database where datname = current_database())
				and ((classid::bigint << 32) | objid::bigint) = $1
		`, key).Scan(&waiting); err != nil {
			t.Fatalf("read the anchor refresh hold: %v", err)
		}
		return waiting, waiting > 0
	})
}

// backfillResult is what a BackfillAnchorBlocks run on a goroutine of its own returned.
type backfillResult struct {
	report AnchorBlockBackfill
	err    error
}

// waitForHeldOwnerLock returns once a transaction is waiting on owner's lock, which is where a
// writer that takes it parks while another transaction holds it (store.LockOwner). The lock's own
// wait queue is that writer's observable position, read as waitForHeldAnchorRefresh reads the
// test's own key, so nothing here waits a fixed length for a step to happen. A value on returned
// means the call under test returned before it waited on the lock, so the test fails at once with
// that value.
func waitForHeldOwnerLock[T any](t *testing.T, service *Service, owner store.Owner, returned <-chan T) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("a transaction to wait on %s %s's owner lock", owner.Kind, owner.Key), func() (int, bool) {
		select {
		case result := <-returned:
			t.Fatalf("the call under test returned (%+v) before it waited on %s %s's owner lock", result, owner.Kind, owner.Key)
		default:
		}
		var waiting int
		if err := service.store.Pool.QueryRow(context.Background(), `
			select count(*) from pg_locks
			where locktype = 'advisory' and not granted and objsubid = 2
				and database = (select oid from pg_database where datname = current_database())
				and classid = ($2::bigint & 4294967295)::oid
				and objid = (hashtext($1)::bigint & 4294967295)::oid
		`, owner.LockKey(), int64(store.OwnerLockNamespace)).Scan(&waiting); err != nil {
			t.Fatalf("read the waiters on %s %s's owner lock: %v", owner.Kind, owner.Key, err)
		}
		return waiting, waiting > 0
	})
}

func TestBlockForQuoteLeavesTopLevelCrossBlockAnchorsUnpinned(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "One.\n\nTwo.\n")

	blockID, err := service.BlockForQuote(context.Background(), artifactID, "One. Two.")
	if err != nil {
		t.Fatalf("resolve cross-block quote: %v", err)
	}
	if blockID != "" {
		t.Fatalf("cross-block quote block_id = %q, want empty", blockID)
	}
}
