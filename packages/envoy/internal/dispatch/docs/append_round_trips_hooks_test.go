//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/persistence"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/xidwindowtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// A batch's commit goes by itself, since the batch takes its room's state between its writes and
// its commit (appendRoomTx). So the batch holds its transaction id over two round trips and the
// wait for the room's state between them, and the event log's safe horizon waits for all three.
//
// If this test fails because it is brittle, delete it.
func TestARoomsAppendBatchHoldsItsXidForItsWritesAndItsCommitAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, artifactID, recorder := tracedRoomService(t)
	versioned := service.persistence.(*PgVersioned)
	for range 2 {
		if _, err := versioned.AppendUpdatesWithCredit(ctx, artifactID,
			[]BrowserUpdate{{Update: paragraphUpdate(), ContentChanged: true}}); err != nil {
			t.Fatalf("seed the document's history: %v", err)
		}
	}
	head, err := versioned.head(ctx, service.store.Pool, artifactID)
	if err != nil {
		t.Fatalf("read the document's head: %v", err)
	}
	if head < 2 {
		t.Fatalf("the document stands at version %d, want at least 2", head)
	}
	ceiling := int64(head) - 1
	if _, err := service.store.Pool.Exec(ctx, `
		insert into doc_checkpoints (artifact_id, ceiling) values ($1, $2)
	`, artifactID, ceiling); err != nil {
		t.Fatalf("leave a half-done prune's checkpoint: %v", err)
	}

	recorder.reset()
	stored, err := versioned.AppendUpdatesWithCredit(ctx, artifactID,
		[]BrowserUpdate{{Update: paragraphUpdate(), ContentChanged: true}})
	if err != nil {
		t.Fatalf("append the room's update: %v", err)
	}
	if stored != persistence.Version(ceiling+1) {
		t.Fatalf("the append stored version %d, want %d: the prune's rest did not run with its writes",
			stored, ceiling+1)
	}
	var checkpoints int
	if err := service.store.Pool.QueryRow(ctx,
		`select count(*) from doc_checkpoints where artifact_id = $1`, artifactID).Scan(&checkpoints); err != nil {
		t.Fatalf("count the document's checkpoints: %v", err)
	}
	if checkpoints != 0 {
		t.Fatalf("the append left the prune's checkpoint standing")
	}

	if failure := appendXidWindowFailure(recorder.recorded()); failure != "" {
		t.Fatal(failure)
	}
}

func appendXidWindowFailure(recorded []roundTrip) string {
	writes := slices.IndexFunc(recorded, func(trip roundTrip) bool {
		return !trip.prepare && slices.ContainsFunc(trip.sql, xidwindowtest.XidAssigningSQL)
	})
	if writes < 0 {
		return fmt.Sprintf("the append sent no write, so nothing here says where its xid window is:\n\t%s",
			strings.Join(roundTripLabels(recorded), "\n\t"))
	}
	var window []roundTrip
	committed := false
	for _, trip := range recorded[writes:] {
		if trip.conn != recorded[writes].conn {
			continue
		}
		window = append(window, trip)
		if committed = !trip.prepare && slices.ContainsFunc(trip.sql, isCommit); committed {
			break
		}
	}
	labels := roundTripLabels(window)
	if !committed {
		return fmt.Sprintf("the append sent no commit after its writes, so nothing here says where its xid window ends:\n\t%s",
			strings.Join(labels, "\n\t"))
	}
	if want := []string{"the append's writes (one batch)", "commit"}; !slices.Equal(labels, want) {
		return fmt.Sprintf("the append holds a transaction id across %d round trips:\n\t%s\nwant its writes and then its commit alone, sent as no batch, since pgx prepares a batch's new statement in a round trip of its own:\n\t%s",
			len(labels), strings.Join(labels, "\n\t"), strings.Join(want, "\n\t"))
	}
	return ""
}

// A batch's writes can wait in PostgreSQL for a lock that another transaction holds. They wait with
// no deadline of the batch's own and without the room's state, so everything else in the room goes
// on, and the edit is stored once the lock goes. roomCommitTimeout bounds the commit alone.
func TestABatchWhoseWritesWaitForALockIsStoredOnceTheLockGoes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, artifactID, recorder := tracedRoomService(t)
	roomFailed := watchRoomFailed(t, service, artifactID)
	holder, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds doc_updates: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `lock table doc_updates in share mode`); err != nil {
		t.Fatalf("hold doc_updates: %v", err)
	}

	recorder.reset()
	editAsConnectedPeer(t, service, artifactID, 1, storedOrderBob, replaceRun("Second.", "Second, bob."))
	storetest.WaitForLockWaiters(t, holder, 1)
	trips := recorder.recorded()
	labels := roundTripLabels(trips)
	waiting := slices.Index(labels, "the append's writes (one batch)")
	if waiting < 0 {
		t.Fatalf("no round trip is the append's writes, so the one that waits for the lock is not the batch's:\n\t%s", strings.Join(labels, "\n\t"))
	}
	if trips[waiting].bounded {
		t.Error("the batch's writes wait for the lock under a deadline, want none: they are given up when it passes")
	}
	stateFree := make(chan struct{})
	go func() {
		if state := service.lockExistingState(artifactID); state != nil {
			service.unlockState(artifactID, state)
		}
		close(stateFree)
	}()
	testwait.Receive(t, "the room's state while the batch's writes wait for the lock", stateFree)
	if waiters, err := storetest.LockWaiters(ctx, holder); err != nil || waiters != 1 || roomFailed() {
		t.Fatalf("once the room's state was free, %d writes waited for the lock (%v) and the room had failed: %t; want the batch's writes still waiting in a room that has not failed",
			waiters, err, roomFailed())
	}

	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let doc_updates go: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	if stored := storedMarkdown(t, service.store, artifactID); !strings.Contains(stored, "Second, bob.") {
		t.Errorf("the stored document is %q once the lock had gone, want the edit that waited for it", stored)
	}
	if roomFailed() {
		t.Error("the room failed, want it kept: its batch only waited for a lock")
	}
}
