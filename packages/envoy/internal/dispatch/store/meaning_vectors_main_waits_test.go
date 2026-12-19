package store

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

// meaningHold is how long each test's holder keeps its lock: past the five seconds no transaction
// of Dispatch may stay open, so a site that waits for it inside a transaction shows one older.
const meaningHold = 6 * time.Second

// oldestTransaction samples, every 50 ms until stop is called, the age of the oldest open
// transaction of db's database other than the holders' and its own, and answers the oldest it
// saw.
func oldestTransaction(t *testing.T, db *Store, holders ...uint32) (stop func() time.Duration) {
	t.Helper()
	excluded := make([]int32, len(holders))
	for index, pid := range holders {
		excluded[index] = int32(pid)
	}
	done := make(chan struct{})
	var mu sync.Mutex
	var oldest time.Duration
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			var seconds float64
			if err := db.Pool.QueryRow(context.Background(), `select coalesce(max(extract(epoch from clock_timestamp() - xact_start)), 0)::float8
				from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid()
				  and pid <> all($1::int[]) and xact_start is not null and state <> 'idle'`, excluded).Scan(&seconds); err == nil {
				mu.Lock()
				oldest = max(oldest, time.Duration(seconds*float64(time.Second)))
				mu.Unlock()
			}
			select {
			case <-done:
				return
			case <-time.After(50 * time.Millisecond):
			}
		}
	}()
	return func() time.Duration {
		close(done)
		wg.Wait()
		mu.Lock()
		defer mu.Unlock()
		return oldest
	}
}

// requireNoTransactionPastFiveSeconds runs site while holder holds its lock for meaningHold, then
// lets holder go and waits for site to end, and fails if any transaction but the holder's was
// open five seconds or more meanwhile.
func requireNoTransactionPastFiveSeconds(t *testing.T, db *Store, holder *pgx.Conn, release string, site func(context.Context) error) {
	t.Helper()
	ctx := testwait.Context(t)
	stop := oldestTransaction(t, db, holder.PgConn().PID())
	done := make(chan error, 1)
	go func() { done <- site(ctx) }()
	testwait.Span(t, meaningHold, "the holder keeps its lock this long, past a transaction's bound, the stimulus the site's transactions are measured against; nothing of the site shows the hold has lasted it")
	if _, err := holder.Exec(ctx, release); err != nil {
		t.Fatalf("release the holder: %v", err)
	}
	if err := testwait.Receive(t, "the site once the holder let go", done); err != nil {
		t.Fatalf("the site: %v", err)
	}
	if oldest := stop(); oldest >= 5*time.Second {
		t.Fatalf("a transaction of the site stayed open %s while the holder held its lock %s, want under 5 s", oldest, meaningHold)
	} else {
		t.Logf("the oldest transaction of the site was open %s while the holder held its lock %s", oldest, meaningHold)
	}
}

// seedMeaningSource gives LABL-1 an embeddings row holding a vector, unlabelled when unlabelled,
// and empties meaning_vectors, so the copy the row's trigger made is gone. The insert's trigger
// labels the row (embeddings_project_key_label), so an unlabelled row has its label cleared after.
func seedMeaningSource(t *testing.T, db *Store, unlabelled bool) {
	t.Helper()
	statements := []string{`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		 values ('issue', 'LABL-1', 'test', 'v1', 'v1', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'first', now())`}
	if unlabelled {
		statements = append(statements, `update embeddings set project_key = null where kind = 'issue' and id = 'LABL-1'`)
	}
	for _, sql := range append(statements, `truncate meaning_vectors`) {
		if _, err := db.Pool.Exec(context.Background(), sql); err != nil {
			t.Fatal(err)
		}
	}
}

// The project-key fill labels a source, which runs the vector trigger and its owner key. While the
// meaning vector fill holds that key, the label waits for nothing inside the fill's transaction.
func TestTheProjectKeyFillWaitsInNoTransactionForAMeaningOwnerKey(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	seedMeaningSource(t, db, true)
	execFixture(t, ctx, db, "reopen the fill", `update embeddings_project_key_backfill set done = false, kind = '', id = ''`)
	holder := connectForTest(t, ctx, db)
	const key = `hashtextextended('meaning_vectors:issue/LABL-1', 0)`
	if _, err := holder.Exec(ctx, `select pg_advisory_lock(`+key+`)`); err != nil {
		t.Fatal(err)
	}
	requireNoTransactionPastFiveSeconds(t, db, holder, `select pg_advisory_unlock(`+key+`)`, func(ctx context.Context) error {
		_, err := db.FillEmbeddingProjectKeys(ctx)
		return err
	})
	if project, ok := projectKeyOf(t, db, "issue", "LABL-1"); !ok || project != "LABL" {
		t.Fatalf("LABL-1 carries %q (%t) after the fill, want LABL", project, ok)
	}
}

// An owner repair runs in its own transaction; while one holds LABL-1's owner, the project-key
// fill's label of LABL-1 waits for nothing inside the fill's transaction.
func TestTheProjectKeyFillWaitsInNoTransactionForAnOwnerRepair(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	seedMeaningSource(t, db, true)
	execFixture(t, ctx, db, "reopen the fill", `update embeddings_project_key_backfill set done = false, kind = '', id = ''`)
	holder := connectForTest(t, ctx, db)
	if _, err := holder.Exec(ctx, `begin`); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, `select public.meaning_vectors_repair_owner('issue', 'LABL-1')`); err != nil {
		t.Fatalf("an owner repair of LABL-1: %v", err)
	}
	requireNoTransactionPastFiveSeconds(t, db, holder, `rollback`, func(ctx context.Context) error {
		_, err := db.FillEmbeddingProjectKeys(ctx)
		return err
	})
	if project, ok := projectKeyOf(t, db, "issue", "LABL-1"); !ok || project != "LABL" {
		t.Fatalf("LABL-1 carries %q (%t) after the fill, want LABL", project, ok)
	}
}

// fillUntilWritten runs fill batches until one writes or the pass is done, past every batch that
// yielded.
func fillUntilWritten(ctx context.Context, db *Store) error {
	for {
		batch, err := db.FillMeaningVectorsBatch(ctx, 200)
		switch {
		case errors.Is(err, ErrMeaningVectorsFillPaused):
		case err != nil:
			return err
		case batch.Written > 0 || batch.Done:
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// While an operator's update holds the fill's progress row, a batch waits for nothing inside its
// statement's transaction.
func TestTheMeaningVectorFillWaitsInNoTransactionForItsProgressRow(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	seedMeaningSource(t, db, false)
	execFixture(t, ctx, db, "run the fill", `update meaning_vectors_fill set kind = 'issue', id = '', done = false, paused = false, requires_backup = false`)
	holder := connectForTest(t, ctx, db)
	if _, err := holder.Exec(ctx, `begin`); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, `select 1 from meaning_vectors_fill for update`); err != nil {
		t.Fatal(err)
	}
	requireNoTransactionPastFiveSeconds(t, db, holder, `rollback`, func(ctx context.Context) error { return fillUntilWritten(ctx, db) })
}

// While a writer's uncommitted copy of LABL-1 holds the copy's key, the fill's insert of it waits
// for nothing inside the batch's transaction.
func TestTheMeaningVectorFillWaitsInNoTransactionForAHeldCopy(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	seedMeaningSource(t, db, false)
	execFixture(t, ctx, db, "run the fill", `update meaning_vectors_fill set kind = 'issue', id = '', done = false, paused = false, requires_backup = false`)
	holder := connectForTest(t, ctx, db)
	if _, err := holder.Exec(ctx, `begin`); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, `insert into meaning_vectors (project_key, kind, id, owner_id, model, embedding)
		values ('LABL', 'issue', 'LABL-1', 'LABL-1', 'first', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::halfvec(1536))`); err != nil {
		t.Fatal(err)
	}
	requireNoTransactionPastFiveSeconds(t, db, holder, `rollback`, func(ctx context.Context) error { return fillUntilWritten(ctx, db) })
}

// The fill copies nothing of a project with no partition of its own, and touches no default
// partition for it (migration 20261216010614): while an attach holds the default partition ACCESS
// EXCLUSIVE, the fill runs to its end with no batch refused a lock, writes no copy of MVFIL-1, and
// queues its owner for a repair awaiting MVFIL's partition.
func TestTheMeaningVectorFillQueuesAProjectWithNoPartitionAndLeavesTheDefaultPartitionAlone(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	execFixture(t, ctx, db, "seed a project with no partition and an issue holding a vector", `
		insert into projects (key, name, default_assignee) values ('MVFIL', 'Fill', 'alice@d.example');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('MVFIL-1', 'MVFIL', 1, 'Filled', '{"kind":"user","id":"alice"}', '00000001');
		update embeddings set embedding = ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector,
		  model = 'first', embedded_at = now() where kind = 'issue' and id = 'MVFIL-1';
		delete from meaning_vectors_owner_repairs;
		update meaning_vectors_fill set kind = 'issue', id = '', done = false, paused = false, requires_backup = false`)
	holder := connectForTest(t, ctx, db)
	if _, err := holder.Exec(ctx, `begin`); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, `lock table public.meaning_vectors_default in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	for done := false; !done; {
		batch, err := db.FillMeaningVectorsBatch(ctx, 200)
		if err != nil {
			t.Fatalf("a fill batch beside the held default partition: %v", err)
		}
		done = batch.Done
	}
	if took := time.Since(started); took > 2*time.Second {
		t.Errorf("the fill took %s beside the held default partition, want no wait", took)
	}
	if _, err := holder.Exec(ctx, `rollback`); err != nil {
		t.Fatal(err)
	}
	var copies, awaiting int
	if err := db.Pool.QueryRow(ctx, `select (select count(*) from meaning_vectors where kind = 'issue' and id = 'MVFIL-1'),
		(select count(*) from meaning_vectors_owner_repairs where kind = 'issue' and owner_id = 'MVFIL-1' and awaiting_partition = 'MVFIL')`).Scan(&copies, &awaiting); err != nil {
		t.Fatal(err)
	}
	if copies != 0 || awaiting != 1 {
		t.Fatalf("the fill left %d copies of MVFIL-1 and %d entries awaiting MVFIL's partition, want none and one", copies, awaiting)
	}
}

// While an attach holds the default partition, the index pass's first read waits for nothing.
func TestTheMeaningVectorIndexPassWaitsInNoTransactionForTheDefaultPartition(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	execFixture(t, ctx, db, "finish the fill", `update meaning_vectors_fill set done = true, paused = false, requires_backup = false`)
	holder := connectForTest(t, ctx, db)
	if _, err := holder.Exec(ctx, `begin`); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, `lock table public.meaning_vectors_default in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	requireNoTransactionPastFiveSeconds(t, db, holder, `rollback`, func(ctx context.Context) error {
		_, err := db.BuildMeaningVectorIndexes(ctx)
		return err
	})
}
