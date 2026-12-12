package upkeep_test

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAVersionWriteWaitingOnASlotFollowsItsPrimaryArtifact(t *testing.T) {
	f := openFixture(t, true)
	f.api(t)
	w, _ := f.worker(t)
	must(t, w.Activate(t.Context()))
	from := f.create(t, "Source title", "Before the replacement.")
	to := f.create(t, "Destination title", "")
	exec(t, f.Pool, `update artifacts set is_primary = false, slug = 'destination-original'
		where id = $1`, to.PrimaryArtifactID)
	drain(t, w, f)

	// The mover already owns the old slot. Wait until the version trigger has
	// looked up that owner and is waiting for the slot, then move before committing.
	move := begin(t, f, pgx.ReadCommitted)
	must(t, upkeep.LockSlots(t.Context(), move, upkeep.ItemSlot("issue", from.Key)))
	replacement := begin(t, f, pgx.ReadCommitted)
	var xid string
	must(t, replacement.QueryRow(t.Context(), `select pg_current_xact_id()::text`).Scan(&xid))
	write := async(func() error {
		_, err := replacement.Exec(t.Context(), `update artifact_versions set markdown = 'After the move.'
			where artifact_id = $1 and number = 1`, from.PrimaryArtifactID)
		return err
	})
	storetest.WaitForLockWaiters(t, move, 1)
	exec(t, move, `update artifacts set issue_key = $2 where id = $1`, from.PrimaryArtifactID, to.Key)
	must(t, move.Commit(t.Context()))
	must(t, testwait.Receive(t, "the version replacement to get the old slot", write))
	must(t, replacement.Commit(t.Context()))

	drain(t, w, f)
	want := currentText(t, f, to.Key)
	requireQueue(t, f, to.Key, want)
	if n := number(t, f, `select count(*) from search_upkeep_enqueues
		where id = $1 and write_xid = $2::text::xid8 and content_hash = $3 and outcome = 'queued'`,
		to.Key, xid, hash(want)); n != 1 {
		t.Fatalf("the version write queued the destination's new text %d times under its own transaction, want 1", n)
	}
}

func waitForLocked(t *testing.T, f *fixture, pid int32) {
	t.Helper()
	testwait.Eventually(t, "the transaction to wait on another writer", func() bool {
		return number(t, f, `select cardinality(pg_blocking_pids($1))`, pid) != 0
	})
}

func gate(t *testing.T, f *fixture, on, kept bool) {
	t.Helper()
	g, err := upkeep.ReadGate(t.Context(), f.Pool)
	must(t, err)
	if g.On != on || g.KeptTriggers != kept {
		t.Fatalf("gate = %+v, want on=%v kept=%v", g, on, kept)
	}
}
