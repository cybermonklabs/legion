package store

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMeaningVectorRepairDoesNotOverwriteNewWindow(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	seedOwnerToRepair(t, ctx, db, repairedDocument, 2)
	repair, err := claimMeaningVectorOwnerRepair(ctx, db.Pool, nil)
	if err != nil || repair == nil {
		t.Fatalf("claim the document: %v, %v", repair, err)
	}
	const key = "9182173633501"
	slowCopies(t, ctx, db, "0", `if new.model = 'second' then perform set_config('lock_timeout', '0', true); perform pg_advisory_xact_lock(`+key+`); end if;`)
	barrier, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = barrier.Rollback(context.Background()) }()
	readerSQL(t, barrier, `select pg_advisory_xact_lock(`+key+`)`)
	ended := make(chan error, 1)
	go func() {
		_, err := repair.batch(ctx, db.Pool, 0)
		ended <- err
	}()
	var repairPID int32
	testwait.Until(t, "the repair to hold its owner key before copying", func() (int32, bool) {
		if err := db.Pool.QueryRow(ctx, `select coalesce((select pid from pg_stat_activity where datname = current_database()
			and $1 = any(pg_blocking_pids(pid)) limit 1), 0)`, int(barrier.Conn().PgConn().PID())).Scan(&repairPID); err != nil {
			t.Fatal(err)
		}
		return repairPID, repairPID != 0
	})
	writer, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Release()
	var writerPID int32
	if err := writer.QueryRow(ctx, `select pg_backend_pid()`).Scan(&writerPID); err != nil {
		t.Fatal(err)
	}
	written := make(chan error, 1)
	go func() {
		_, err := writer.Exec(ctx, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
			values ('document_block', $1, 'late', 'v3', 'v3', array_fill(0.02::real, array[1536])::vector, 'third', now())`, repairedDocument+"#a00")
		written <- err
	}()
	blocked := testwait.Until(t, "the late window to finish or wait for the owner's key", func() (bool, bool) {
		if len(written) != 0 {
			return false, true
		}
		var waits bool
		if err := db.Pool.QueryRow(ctx, `select $1 = any(pg_blocking_pids($2))`, repairPID, writerPID).Scan(&waits); err != nil {
			t.Fatal(err)
		}
		return waits, waits
	})
	if !blocked {
		t.Error("the late window wrote beside an uncommitted repair instead of waiting for its owner key")
	}
	if err := barrier.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the first repair batch", ended); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the late window's write", written); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, "remove the copy barrier", `drop trigger slow_copy on meaning_vectors; drop function public.slow_copy()`)
	finishRepairs(t, ctx, db)
	if n := repairCount(t, db, `select count(*) from meaning_vectors where kind = 'document_block' and id = $1
		and model = 'third' and embedding = array_fill(0.02::real, array[1536])::halfvec(1536)`, repairedDocument+"#a00"); n != 1 {
		t.Errorf("the late window has %d current copies after repair, want 1", n)
	}
	if n := copiesOf(t, db, repairedDocument, "second"); n != 2 {
		t.Errorf("the repair left %d of the earlier windows current, want 2", n)
	}
}
