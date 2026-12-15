package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

// batchedOwner is the document whose windows the repair tests move between projects.
const batchedOwner = "33333333-3333-4333-8333-333333333333"

// seedMovedDocument gives LABL a document with windows windows holding vectors, whose copies the
// triggers write into LABL's partition, moves the document to MVTO, whose partition is attached, which
// queues its owner's repair and leaves every copy in LABL, observes the entry, and answers its id.
func seedMovedDocument(t *testing.T, db *Store, windows int) int64 {
	t.Helper()
	ctx := testwait.Context(t)
	execFixture(t, ctx, db, "seed MVTO", `insert into projects (key, name, default_assignee) values ('MVTO', 'Moved to', 'alice@d.example')`)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("attach MVTO's partition: %v", err)
	}
	execFixture(t, ctx, db, "seed the document", `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1::uuid, 'LABL', 'batched', 'Batched', 'doc', '{"kind":"user","id":"alice"}')`, batchedOwner)
	execFixture(t, ctx, db, "seed the windows", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		select 'document_block', $1 || '#b' || lpad(n::text, 3, '0'), 'test', 'v1', 'v1',
		       ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'first', now()
		  from generate_series(1, $2) n`, batchedOwner, windows)
	execFixture(t, ctx, db, "clear the seed's repairs", `delete from meaning_vectors_owner_repairs`)
	execFixture(t, ctx, db, "move the document", `update artifacts set project_key = 'MVTO' where id = $1::uuid`, batchedOwner)
	if err := observeMeaningVectorOwnerRepairs(ctx, db.Pool, 20); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := db.Pool.QueryRow(ctx, `select id from meaning_vectors_owner_repairs where kind = 'document_block' and owner_id = $1`, batchedOwner).Scan(&id); err != nil {
		t.Fatalf("the move queued no repair of the document: %v", err)
	}
	return id
}

// requireMovedCopies fails unless the document's windows windows each have one copy, in MVTO,
// holding its source's model and vector, and no queue entry of the document is left.
func requireMovedCopies(t *testing.T, db *Store, windows int) {
	t.Helper()
	var moved, stale, mismatched, queued int
	if err := db.Pool.QueryRow(context.Background(), `select
		(select count(*) from meaning_vectors where kind = 'document_block' and owner_id = $1 and project_key = 'MVTO'),
		(select count(*) from meaning_vectors where kind = 'document_block' and owner_id = $1 and project_key <> 'MVTO'),
		(select count(*) from meaning_vectors v join embeddings e on e.kind = v.kind and e.id = v.id
		  where v.kind = 'document_block' and v.owner_id = $1 and (v.model, v.embedding) is distinct from (e.model, e.embedding::halfvec(1536))),
		(select count(*) from meaning_vectors_owner_repairs where kind = 'document_block' and owner_id = $1)`, batchedOwner).
		Scan(&moved, &stale, &mismatched, &queued); err != nil {
		t.Fatal(err)
	}
	if moved != windows || stale != 0 || mismatched != 0 || queued != 0 {
		t.Fatalf("after the repair: %d copies in MVTO, %d elsewhere, %d unlike their source, %d queue entries; want %d, 0, 0, 0",
			moved, stale, mismatched, queued, windows)
	}
}

// slowCopies makes each copy written into meaning_vectors take delay, standing in for an insert
// into a partition's HNSW graph.
func slowCopies(t *testing.T, db *Store, delay string) {
	t.Helper()
	execFixture(t, testwait.Context(t), db, "slow every copy", `
		create function slow_meaning_copy() returns trigger language plpgsql as $$
		begin perform pg_sleep(`+delay+`); return new; end $$;
		create trigger slow_meaning_copy before insert on public.meaning_vectors
		for each row execute function slow_meaning_copy()`)
}

// A repair that stops after a batch leaves its queue entry at the batch it reached, and a source
// written meanwhile writes its own copy; the next pass resumes from that batch, and every copy is
// then in the owner's partition and none in another.
func TestAnOwnerRepairStoppedBetweenBatchesResumesWhereItStopped(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	const windows = 5
	id := seedMovedDocument(t, db, windows)
	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	key := meaningVectorOwnerHash(`$1::text`, `$2::text`)
	if _, err := conn.Exec(ctx, `select pg_advisory_lock(`+key+`)`, "document_block", batchedOwner); err != nil {
		t.Fatal(err)
	}
	last, deleted, err := repairMeaningVectorOwnerBatch(ctx, conn, id, "document_block", batchedOwner, "delete", "", 2)
	if err != nil || last != batchedOwner+"#b002" || deleted != 2 {
		t.Fatalf("the first batch walked through %q and deleted %d, %v; want #b002 and its two stale copies", last, deleted, err)
	}
	if _, err := conn.Exec(ctx, `select pg_advisory_unlock(`+key+`)`, "document_block", batchedOwner); err != nil {
		t.Fatal(err)
	}
	conn.Release()
	var phase, after string
	if err := db.Pool.QueryRow(ctx, `select repair_phase, repair_after from meaning_vectors_owner_repairs where id = $1`, id).Scan(&phase, &after); err != nil {
		t.Fatal(err)
	}
	if phase != "delete" || after != batchedOwner+"#b002" {
		t.Fatalf("the stopped repair recorded %q after %q, want the delete phase after #b002", phase, after)
	}
	execFixture(t, ctx, db, "re-embed a window not yet repaired", `update embeddings set model = 'second' where kind = 'document_block' and id = $1`, batchedOwner+"#b004")
	if n, err := RepairMeaningVectorOwners(ctx, db.Pool, 20, 2); err != nil || n != 1 {
		t.Fatalf("the next pass repaired %d, %v; want the document", n, err)
	}
	requireMovedCopies(t, db, windows)
}

// While a large owner's copies are written, each slowed to 100 ms as a graph insert can be, the
// batched repair keeps every transaction under its 2.5 s budget and writes the copies in a
// transaction for each batch, and every copy is in the owner's partition at the end. The control
// repairs the same owner as the release before the batches did, in one transaction, which stays
// open past the budget.
func TestAnOwnerRepairKeepsEachTransactionWithinItsBudget(t *testing.T) {
	t.Parallel()
	const windows, copies = 40, 4
	for _, control := range []bool{false, true} {
		name := "batched"
		if control {
			name = "control: one transaction"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			seedMovedDocument(t, db, windows)
			slowCopies(t, db, "0.1")
			stop := oldestTransaction(t, db)
			if control {
				tx, err := db.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				if _, err := tx.Exec(ctx, `select public.meaning_vectors_repair_owner('document_block', $1)`, batchedOwner); err != nil {
					t.Fatal(err)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				if oldest := stop(); oldest < 2500*time.Millisecond {
					t.Fatalf("control: the single-transaction repair of %d copies stayed open %s, want past the 2.5 s budget", windows, oldest)
				}
				return
			}
			if n, err := RepairMeaningVectorOwners(ctx, db.Pool, 20, copies); err != nil || n != 1 {
				t.Fatalf("the repair repaired %d, %v; want the document", n, err)
			}
			if oldest := stop(); oldest >= 2500*time.Millisecond {
				t.Fatalf("a transaction of the batched repair stayed open %s, want under its 2.5 s budget", oldest)
			}
			requireMovedCopies(t, db, windows)
			var transactions int
			if err := db.Pool.QueryRow(ctx, `select count(distinct xmin::text) from meaning_vectors where kind = 'document_block' and owner_id = $1`, batchedOwner).Scan(&transactions); err != nil {
				t.Fatal(err)
			}
			if transactions != windows/copies {
				t.Fatalf("the copies were written in %d transactions, want %d, one for each batch of %d", transactions, windows/copies, copies)
			}
		})
	}
}

// A writer that arrives while a repair holds its owner between batches waits for nothing inside a
// transaction: the fill's batch over the owner yields at once, and a request that holds the owner
// waits before its transaction begins and begins once the repair has ended.
func TestAWriterArrivingMidRepairWaitsInNoTransaction(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	const windows = 12
	seedMovedDocument(t, db, windows)
	slowCopies(t, db, "0.5")
	repaired := make(chan error, 1)
	go func() {
		_, err := RepairMeaningVectorOwners(ctx, db.Pool, 20, 1)
		repaired <- err
	}()
	testwait.Eventually(t, "the repair to commit its first copy", func() bool {
		var written int
		return db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where kind = 'document_block' and owner_id = $1 and project_key = 'MVTO'`,
			batchedOwner).Scan(&written) == nil && written > 0
	})
	execFixture(t, ctx, db, "run the fill over documents", `update meaning_vectors_fill set kind = 'document_block', id = '', done = false, paused = false, requires_backup = false`)
	started := time.Now()
	if _, err := db.FillMeaningVectorsBatch(ctx, 200); !errors.Is(err, ErrMeaningVectorsFillPaused) || !IsLockNotAvailable(err) {
		t.Fatalf("the fill's batch beside the repair answered %v, want a yield with 55P03", err)
	}
	if took := time.Since(started); took > time.Second {
		t.Errorf("the fill's batch beside the repair took %s, want no wait", took)
	}
	stop := oldestTransaction(t, db)
	type begun struct {
		tx    pgx.Tx
		queue int
		err   error
	}
	began := make(chan begun, 1)
	go func() {
		tx, err := db.Pool.BeginHolding(ctx, pgx.TxOptions{}, HoldKeys(MeaningVectorOwnerKey("document_block", batchedOwner+"#b001")))
		var queued int
		if err == nil {
			err = tx.QueryRow(ctx, `select count(*) from meaning_vectors_owner_repairs where kind = 'document_block' and owner_id = $1`, batchedOwner).Scan(&queued)
		}
		began <- begun{tx, queued, err}
	}()
	got := testwait.Receive(t, "the request once the repair let its owner go", began)
	if got.err != nil {
		t.Fatalf("the request: %v", got.err)
	}
	if got.queue != 0 {
		t.Errorf("the request began while the repair's entry was queued, want it to wait for the repair's end")
	}
	if err := got.tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the repair", repaired); err != nil {
		t.Fatalf("the repair: %v", err)
	}
	if oldest := stop(); oldest >= 5*time.Second {
		t.Fatalf("a transaction stayed open %s beside the repair, want none five seconds or more", oldest)
	}
	requireMovedCopies(t, db, windows)
}

// A repair's delete phase for an owner whose project is known reads the attached partitions alone,
// so while an attach holds the default partition ACCESS EXCLUSIVE it repairs a moved document at
// once; for an owner that is gone it reads every partition, the default one among them, so that
// batch is refused at its 1 ms lock_timeout and the owner stays queued, and is repaired once the
// attach has let go.
func TestTheOwnerRepairReadsTheDefaultPartitionOnlyForAGoneOwner(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	const windows = 3
	seedMovedDocument(t, db, windows)
	execFixture(t, ctx, db, "queue a gone owner with a stale copy", `
		insert into meaning_vectors (project_key, kind, id, owner_id, model, embedding)
		values ('LABL', 'issue', 'MVGONE-1', 'MVGONE-1', 'test', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::halfvec(1536));
		insert into meaning_vectors_owner_repairs (kind, owner_id, seen_at) values ('issue', 'MVGONE-1', clock_timestamp())`)
	goneCopies := func() int {
		return repairCount(t, db, `select count(*) from meaning_vectors_p_labl where kind = 'issue' and id = 'MVGONE-1'`)
	}
	holder := connectForTest(t, ctx, db)
	if _, err := holder.Exec(ctx, `begin`); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, `lock table public.meaning_vectors_default in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if n, err := RepairMeaningVectorOwners(ctx, db.Pool, 20, DefaultMeaningVectorOwnerRepairCopies); err != nil || n != 1 {
		t.Fatalf("the repair beside the attach repaired %d, %v; want the document alone", n, err)
	}
	if took := time.Since(started); took > time.Second {
		t.Errorf("the repair beside the attach took %s, want no wait", took)
	}
	if got := goneCopies(); got != 1 {
		t.Fatalf("beside the attach the gone owner's stale copy is gone (%d copies), want its batch refused and the copy left", got)
	}
	if _, err := holder.Exec(ctx, `rollback`); err != nil {
		t.Fatal(err)
	}
	requireMovedCopies(t, db, windows)
	if n, err := RepairMeaningVectorOwners(ctx, db.Pool, 20, DefaultMeaningVectorOwnerRepairCopies); err != nil || n != 1 {
		t.Fatalf("the repair once the attach let go repaired %d, %v; want the gone owner", n, err)
	}
	if got := goneCopies(); got != 0 {
		t.Fatalf("the gone owner's stale copy is still there (%d copies) after its repair", got)
	}
}

// An owner moved into a project with no partition of its own loses its stale copy at the repair's
// first pass, which runs the delete phase and leaves the entry awaiting the new project's
// partition, and gains its copy there once the partition is attached. The move rewrites the issue
// alone, so its embeddings row keeps no project and no trigger removes the LABL copy before the
// repair.
func TestAnOwnerMovedIntoAProjectWithNoPartitionLosesItsStaleCopyAtOnce(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	execFixture(t, ctx, db, "seed LABL-1's copy and move LABL-1 into a project with no partition", `
		insert into projects (key, name, default_assignee) values ('MVNEW', 'New', 'alice@d.example');
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		values ('issue', 'LABL-1', 'test', 'v1', 'v1', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'test', now());
		delete from meaning_vectors_owner_repairs;
		update issues set project_key = 'MVNEW' where key = 'LABL-1'`)
	copies := func(table string) int {
		return repairCount(t, db, `select count(*) from `+table+` where kind = 'issue' and id = 'LABL-1'`)
	}
	if stale := copies("meaning_vectors_p_labl"); stale != 1 {
		t.Fatalf("the move left %d copies in LABL's partition, want the stale one for the repair", stale)
	}
	repairRun(t, db, 10, 0)
	awaiting := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs where kind = 'issue' and owner_id = 'LABL-1' and awaiting_partition = 'MVNEW'`)
	if left := copies("meaning_vectors"); left != 0 || awaiting != 1 {
		t.Fatalf("after the pass before MVNEW's attach LABL-1 has %d copies and %d entries awaiting MVNEW, want none and one", left, awaiting)
	}
	attachMeaningVectorPartitions(t, db)
	repairRun(t, db, 10, 1)
	if moved, all := copies("meaning_vectors_p_mvnew"), copies("meaning_vectors"); moved != 1 || all != 1 {
		t.Fatalf("once MVNEW's partition is attached LABL-1 has %d copies, %d in MVNEW's partition, want one there", all, moved)
	}
}
