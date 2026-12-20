package store

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// windowedOwner is the document whose windows the window read test repairs. Its id sorts among the
// other documents' of the test, some before it and some after, so a read that walks embeddings_pkey
// in id order from the batch's start walks other documents' windows, whichever end it starts from.
const windowedOwner = "50000000-0000-4000-8000-000000000001"

// meaningRepairStatementBound is the statement_timeout of an owner repair's batch
// (meaningVectorOwnerRepairBatchBounds): the batch is one statement, so on production's storage it
// must end within it.
const meaningRepairStatementBound = 3500 * time.Millisecond

// seekVector is the vector every copy and window of these tests holds.
const seekVector = `('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')`

// batchPlans runs one batch of the repair of kind/owner, in phase after after, as the function the
// repair calls, on a connection of its own that holds the owner's key, on which auto_explain sends
// the client, as a notice, the analyzed plan of every statement the function runs; it answers
// those plans and the batch's error.
func batchPlans(t *testing.T, db *Store, kind, owner, phase, after string, copies int) ([]json.RawMessage, error) {
	t.Helper()
	ctx := context.Background()
	config := db.Pool.Config().ConnConfig.Copy()
	var logged []string
	config.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) { logged = append(logged, notice.Message) }
	connection, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("open a connection for the plans: %v", err)
	}
	defer connection.Close(ctx)
	for _, setting := range []string{
		`load 'auto_explain'`,
		`set auto_explain.log_min_duration = 0`,
		`set auto_explain.log_nested_statements = on`,
		`set auto_explain.log_analyze = on`,
		`set auto_explain.log_timing = off`,
		`set auto_explain.log_format = json`,
		`set auto_explain.log_level = notice`,
		`set client_min_messages = notice`,
	} {
		if _, err := connection.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	if _, err := connection.Exec(ctx, `select pg_advisory_lock(`+meaningVectorOwnerHash(`$1::text`, `$2::text`)+`)`, kind, owner); err != nil {
		t.Fatalf("hold the owner's key: %v", err)
	}
	logged = nil
	_, batchErr := connection.Exec(ctx, `select last_id, changed from public.meaning_vectors_repair_owner_batch($1, $2, $3, nullif($4, ''), $5)`,
		kind, owner, phase, after, copies)
	var plans []json.RawMessage
	for _, message := range logged {
		start := strings.Index(message, "{")
		if start < 0 {
			continue
		}
		var entry struct {
			Plan json.RawMessage `json:"Plan"`
		}
		if err := json.Unmarshal([]byte(message[start:]), &entry); err != nil {
			t.Fatalf("read the plan auto_explain sent: %v\n%s", err, message)
		}
		plans = append(plans, entry.Plan)
	}
	return plans, batchErr
}

// sourceReads is each read of embeddings or of a partition of meaning_vectors in plans.
func sourceReads(t *testing.T, plans []json.RawMessage) []explaintest.ScanRead {
	t.Helper()
	var reads []explaintest.ScanRead
	for _, plan := range plans {
		for _, read := range explaintest.ScanReads(t, plan) {
			if read.Relation == "embeddings" || read.Relation == "meaning_vectors_default" || strings.HasPrefix(read.Relation, "meaning_vectors_p_") {
				reads = append(reads, read)
			}
		}
	}
	return reads
}

// coldTime runs run on conn's backend once the server's shared buffers are emptied
// (pg_buffercache_evict_all), so every page it needs is read again, and answers its elapsed time and
// the pages that backend read over it, from its I/O statistics, which a forced flush makes current
// before each read of them.
func coldTime(t *testing.T, db *Store, conn *pgx.Conn, run func() error) (time.Duration, int64) {
	t.Helper()
	ctx := context.Background()
	backendReads := func() (int32, int64) {
		t.Helper()
		if _, err := conn.Exec(ctx, `select pg_stat_force_next_flush()`); err != nil {
			t.Fatalf("flush the backend's statistics: %v", err)
		}
		var pid int32
		var pages int64
		if err := conn.QueryRow(ctx, `select pg_backend_pid(), coalesce(sum(read_bytes), 0)::bigint / current_setting('block_size')::bigint
			from pg_stat_get_backend_io(pg_backend_pid()) where object = 'relation'`).Scan(&pid, &pages); err != nil {
			t.Fatalf("read the backend's pages read: %v", err)
		}
		return pid, pages
	}
	execFixture(t, ctx, db, "pg_buffercache", `create extension if not exists pg_buffercache`)
	pidBefore, readBefore := backendReads()
	execFixture(t, ctx, db, "an emptied shared buffer cache", `select pg_buffercache_evict_all()`)
	started := time.Now()
	if err := run(); err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(started)
	pidAfter, readAfter := backendReads()
	if pidAfter != pidBefore {
		t.Fatalf("the backend changed from %d to %d, so its pages read are not counted", pidBefore, pidAfter)
	}
	return elapsed, readAfter - readBefore
}

// chargedRepairBatch runs one batch of the repair of queue entry id, of kind/owner in phase after
// after, on worker (workerStore), whose connection holds the owner's key, cold (coldTime). It
// answers the last id the batch walked, its elapsed time and the pages it read.
func chargedRepairBatch(t *testing.T, db, worker *Store, id int64, kind, owner, phase, after string, copies int) (string, time.Duration, int64) {
	t.Helper()
	ctx := context.Background()
	conn, err := worker.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `select pg_advisory_lock(`+meaningVectorOwnerHash(`$1::text`, `$2::text`)+`)`, kind, owner); err != nil {
		t.Fatalf("hold the owner's key: %v", err)
	}
	defer func() {
		if _, err := conn.Exec(ctx, `select pg_advisory_unlock_all()`); err != nil {
			t.Errorf("give the owner's key back: %v", err)
		}
	}()
	var last string
	elapsed, pages := coldTime(t, db, conn.Conn(), func() error {
		var err error
		last, _, err = repairMeaningVectorOwnerBatch(ctx, conn, id, kind, owner, phase, after, copies)
		return err
	})
	return last, elapsed, pages
}

// requireBatchReadsAtMostItsBatch runs the batch of queue entry id, of kind/owner in phase after
// after, once for its plans (batchPlans) and once cold (chargedRepairBatch), and fails where a read
// of embeddings or of a partition of meaning_vectors read more rows than the batch's copies, or the
// cold batch, with each page it read charged at pageCharge, took its statement bound. It answers the
// last id the cold batch walked.
func requireBatchReadsAtMostItsBatch(t *testing.T, db, worker *Store, id int64, kind, owner, phase, after, label string) string {
	t.Helper()
	copies := DefaultMeaningVectorOwnerRepairCopies
	plans, err := batchPlans(t, db, kind, owner, phase, after, copies)
	if err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	if len(plans) == 0 {
		t.Fatalf("%s: auto_explain sent no plan of the batch, so its reads are not known", label)
	}
	for _, read := range sourceReads(t, plans) {
		if read.RowsRead > float64(copies) {
			t.Errorf("%s: %s, want at most the batch's %d", label, read, copies)
		}
	}
	last, elapsed, pages := chargedRepairBatch(t, db, worker, id, kind, owner, phase, after, copies)
	charged := elapsed + time.Duration(pages)*pageCharge
	t.Logf("%s, cold: %s elapsed, %d pages read, %s charged at %s a page", label, elapsed, pages, charged, pageCharge)
	if charged >= meaningRepairStatementBound {
		t.Errorf("%s took %s charged (%s elapsed, %d pages read), want under its %s statement bound",
			label, charged, elapsed, pages, meaningRepairStatementBound)
	}
	return last
}

// requireFirstMiddleAndLastBatches runs, through requireBatchReadsAtMostItsBatch, the batch from the
// start of the owner's ids, the one after the id ids names at its middle, and the one after its
// last, which walks nothing. ids reads the owner's ids in the database's collation, which the
// batches walk.
func requireFirstMiddleAndLastBatches(t *testing.T, db, worker *Store, id int64, kind, owner, phase, ids string) {
	t.Helper()
	ctx := context.Background()
	if first := requireBatchReadsAtMostItsBatch(t, db, worker, id, kind, owner, phase, "", owner+"'s first "+phase+" batch"); first == "" {
		t.Errorf("%s's first %s batch walked nothing", owner, phase)
	}
	var middle, last string
	if err := db.Pool.QueryRow(ctx, `select (array_agg(o.id order by o.id))[(count(*) / 2 + 1)::int], max(o.id) from (`+ids+`) o`, owner).Scan(&middle, &last); err != nil {
		t.Fatalf("read %s's ids: %v", owner, err)
	}
	if walked := requireBatchReadsAtMostItsBatch(t, db, worker, id, kind, owner, phase, middle, owner+"'s middle "+phase+" batch"); walked == "" {
		t.Errorf("%s's %s batch after %s walked nothing", owner, phase, middle)
	}
	if walked := requireBatchReadsAtMostItsBatch(t, db, worker, id, kind, owner, phase, last, owner+"'s last "+phase+" batch"); walked != "" {
		t.Errorf("%s's %s batch past its last id walked through %q, want nothing", owner, phase, walked)
	}
}

// queueRepair queues the repair of kind/owner at phase and answers its entry's id.
func queueRepair(t *testing.T, db *Store, kind, owner, phase string) int64 {
	t.Helper()
	var id int64
	if err := db.Pool.QueryRow(context.Background(), `insert into meaning_vectors_owner_repairs (kind, owner_id, repair_phase)
		values ($1, $2, $3) returning id`, kind, owner, phase).Scan(&id); err != nil {
		t.Fatalf("queue %s/%s's repair: %v", kind, owner, err)
	}
	return id
}

// seedDocuments writes a document of LABL for each owner.
func seedDocuments(t *testing.T, db *Store, owners ...string) {
	t.Helper()
	for _, owner := range owners {
		execFixture(t, context.Background(), db, "seed the document "+owner, `insert into artifacts (id, project_key, slug, name, kind, created_by)
			values ($1::uuid, 'LABL', 's' || $1, 'Document ' || $1, 'doc', '{"kind":"user","id":"alice"}')`, owner)
	}
}

// An owner repair's insert batch reads at most its batch of windows and stays within its statement
// bound cold, with every page it read from storage charged at pageCharge: the first batch, the
// middle one and the one past the owner's last window, of a document of 814 windows, the most
// windows of one owner on the recipe's fixture, among 300,366 windows of other documents whose ids
// sort before and after its own, one in ten of them holding a vector, and each of its own windows
// on a heap page of its own as the queue's writes of vectors leave them, and of a document of 5,000
// windows. The read of 20261218025452 read every window of the owner on each batch.
func TestAnOwnerRepairBatchReadsOnlyItsOwnersWindows(t *testing.T) {
	// Not parallel: it times batches and empties the server's shared buffers before each
	// (pg_buffercache_evict_all), and the package's tests beside it would move both.
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	const windows, othersEach, embeddedEvery = 814, 369, 10
	const larger, largerWindows = "60000000-0000-4000-8000-000000005000", 5000
	seedDocuments(t, db, windowedOwner, larger)
	// Each of the document's windows is written ahead of othersEach windows of other documents, so
	// no two of its windows share a heap page. The seed runs no trigger (session_replication_role
	// replica): the batch reads embeddings alone, and the copies the triggers would write into
	// LABL's partition and the repairs they would queue for the other documents are no part of it.
	seed, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer seed.Rollback(context.Background())
	if _, err := seed.Exec(ctx, `set local session_replication_role = replica`); err != nil {
		t.Fatalf("seed without triggers: %v", err)
	}
	if _, err := seed.Exec(ctx, `insert into embeddings
		(kind, id, project_key, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		select 'document_block',
		       case when m = 0 then $1 || '#w' || lpad(n::text, 3, '0')
		            else case when m % 2 = 0 then '1' else '9' end
		                 || lpad(((n - 1) * $3 + m)::text, 7, '0') || '-0000-4000-8000-000000000000#w001' end,
		       'LABL', 'test', 'v1', case when held then 'v1' end,
		       case when held then v.vector end,
		       case when held then 'first' end, case when held then now() end
		  from generate_series(1, $2) n, generate_series(0, $3) m, lateral (select m % $4 = 0 as held) h,
		       (select `+seekVector+`::vector as vector) v
		 order by n, m`, windowedOwner, windows, othersEach, embeddedEvery); err != nil {
		t.Fatalf("seed the document's windows among the other documents': %v", err)
	}
	if _, err := seed.Exec(ctx, `insert into embeddings
		(kind, id, project_key, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		select 'document_block', $1 || '#w' || lpad(n::text, 5, '0'), 'LABL', 'test', 'v1', 'v1', v.vector, 'first', now()
		  from generate_series(1, $2) n, (select `+seekVector+`::vector as vector) v`, larger, largerWindows); err != nil {
		t.Fatalf("seed the larger document's windows: %v", err)
	}
	if err := seed.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, "the planner's statistics", `analyze embeddings`)
	worker := workerStore(t, db)
	for _, owner := range []string{windowedOwner, larger} {
		id := queueRepair(t, db, "document_block", owner, "insert")
		requireFirstMiddleAndLastBatches(t, db, worker, id, "document_block", owner, "insert",
			`select e.id from embeddings e where e.kind = 'document_block' and split_part(e.id, '#', 1) = $1`)
	}

	// The cold build of the window seek index over this embeddings, as the search index pass builds
	// it after boot, for the estimate of its build on a larger heap.
	execFixture(t, ctx, db, "no window seek index", `drop index `+EmbeddingsWindowOwnerSeekIndex)
	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	var heap int64
	if err := conn.QueryRow(ctx, `select pg_relation_size('embeddings')`).Scan(&heap); err != nil {
		t.Fatal(err)
	}
	var built []string
	elapsed, _ := coldTime(t, db, conn.Conn(), func() error {
		var err error
		built, err = db.BuildSearchIndexes(ctx)
		return err
	})
	if len(built) != 1 || built[0] != EmbeddingsWindowOwnerSeekIndex {
		t.Fatalf("the search index pass built %v, want %s alone", built, EmbeddingsWindowOwnerSeekIndex)
	}
	t.Logf("%s built cold in %s over an embeddings heap of %d bytes", EmbeddingsWindowOwnerSeekIndex, elapsed, heap)
}

// An owner repair's delete batch reads at most its batch of copies and stays within its statement
// bound cold, with every page it read from storage charged at pageCharge: the first batch, the
// middle one and the one past the owner's last copy, of a document of 814 copies, the most windows
// of one owner on the recipe's fixture, of a document of 5,000 copies, and of a document that is
// gone, whose batches read every partition, among 300,000 copies of other documents whose ids sort
// before and after theirs. The read of 20261218025452 walked each partition's (kind, id) index from
// the batch's start and tested the owner on each row: on the recipe's fixture the first batch of the
// document of 814 windows walked 204,915 copies of other documents, and its last 244,316.
func TestAnOwnerRepairDeleteBatchReadsAtMostItsBatch(t *testing.T) {
	// Not parallel: it times batches and empties the server's shared buffers before each
	// (pg_buffercache_evict_all), and the package's tests beside it would move both.
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	const others = 300_000
	owners := []struct {
		owner  string
		copies int
		known  bool
	}{
		{"7437c2db-0fe4-48cb-a34f-7fd03dc29bd5", 814, true},
		{"3c000000-0000-4000-8000-000000005000", 5000, true},
		{"b0000000-0000-4000-8000-00000000901e", 50, false},
	}
	for _, owner := range owners {
		if owner.known {
			seedDocuments(t, db, owner.owner)
		}
	}
	// The copies hold one constant vector, which compresses to a few bytes once the partition may
	// compress it, so 300,000 copies take tens of megabytes rather than the 1.5 GB of their vectors
	// stored apart; each copy's row keeps about the width a production copy's row has, whose
	// vectors are stored apart.
	execFixture(t, ctx, db, "compressible copies", `alter table meaning_vectors_p_labl
		alter column embedding set storage extended, alter column embedding_prefix set storage extended`)
	seed, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer seed.Rollback(context.Background())
	if _, err := seed.Exec(ctx, `set local session_replication_role = replica`); err != nil {
		t.Fatalf("seed without triggers: %v", err)
	}
	if _, err := seed.Exec(ctx, `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		select 'LABL', 'document_block', o.owner || '#w1', o.owner, 'user', 'first', v.vector
		  from (select lpad(to_hex(n::bigint * 14316), 8, '0') || '-0000-4000-8000-' || lpad(n::text, 12, '0') as owner
		          from generate_series(1, $1) n) o,
		       (select `+seekVector+`::halfvec(1536) as vector) v`, others); err != nil {
		t.Fatalf("seed the other documents' copies: %v", err)
	}
	for _, owner := range owners {
		if _, err := seed.Exec(ctx, `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
			select 'LABL', 'document_block', $1 || '#w' || lpad(n::text, 5, '0'), $1, 'user', 'first', v.vector
			  from generate_series(1, $2) n, (select `+seekVector+`::halfvec(1536) as vector) v`, owner.owner, owner.copies); err != nil {
			t.Fatalf("seed %s's copies: %v", owner.owner, err)
		}
	}
	if err := seed.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, "the planner's statistics", `analyze meaning_vectors_p_labl`)
	worker := workerStore(t, db)
	for _, owner := range owners {
		id := queueRepair(t, db, "document_block", owner.owner, "delete")
		requireFirstMiddleAndLastBatches(t, db, worker, id, "document_block", owner.owner, "delete",
			`select v.id from meaning_vectors v where v.kind = 'document_block' and v.owner_id = $1`)
	}

	// The cold build of the partition's seek index, as the meaning vector index pass builds it on a
	// partition attached before 20261220161500, for the estimate of its build on a larger one.
	execFixture(t, ctx, db, "no seek index on LABL's partition", `drop index meaning_vectors_p_labl`+meaningVectorOwnerSeekSuffix)
	execFixture(t, ctx, db, "a fill that builds no graph", `update meaning_vectors_fill set paused = true`)
	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	var heap int64
	if err := conn.QueryRow(ctx, `select pg_relation_size('meaning_vectors_p_labl')`).Scan(&heap); err != nil {
		t.Fatal(err)
	}
	var built []string
	elapsed, _ := coldTime(t, db, conn.Conn(), func() error {
		var err error
		built, err = db.BuildMeaningVectorIndexes(ctx)
		return err
	})
	if len(built) != 1 || built[0] != "meaning_vectors_p_labl"+meaningVectorOwnerSeekSuffix {
		t.Fatalf("the meaning vector index pass built %v, want LABL's seek index alone", built)
	}
	t.Logf("meaning_vectors_p_labl%s built cold in %s over a partition heap of %d bytes", meaningVectorOwnerSeekSuffix, elapsed, heap)
}

// Until the seek index a batch reads is valid, ready and live, the batch refuses with 55P03 before
// it reads a copy or a window, and the repair leaves its owner queued where it was: a partition's
// seek index missing, or there and not valid; the default partition's missing, for an owner that is
// gone, whose delete phase reads every partition; and the window seek index missing, for the insert
// phase.
func TestAnOwnerRepairBatchWaitsForTheSeekIndexItReads(t *testing.T) {
	t.Parallel()
	const known, gone = "40000000-0000-4000-8000-000000000001", "40000000-0000-4000-8000-000000000002"
	for _, row := range []struct {
		name, owner, phase, index string
		invalid                   bool
	}{
		{"its partition's seek index missing", known, "delete", "meaning_vectors_p_labl" + meaningVectorOwnerSeekSuffix, false},
		{"its partition's seek index not valid", known, "delete", "meaning_vectors_p_labl" + meaningVectorOwnerSeekSuffix, true},
		{"the default partition's seek index missing, for an owner that is gone", gone, "delete", MeaningVectorsDefaultOwnerSeekIndex, false},
		{"the window seek index missing, in the insert phase", known, "insert", EmbeddingsWindowOwnerSeekIndex, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			seedDocuments(t, db, known)
			execFixture(t, ctx, db, "seed "+known+"'s windows", `insert into embeddings
				(kind, id, project_key, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
				select 'document_block', $1 || '#w' || n, 'LABL', 'test', 'v1', 'v1', `+seekVector+`::vector, 'first', now()
				  from generate_series(1, 2) n`, known)
			for _, owner := range []string{known, gone} {
				execFixture(t, ctx, db, "seed "+owner+"'s copies", `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
					select 'LABL', 'document_block', $1 || '#w' || n, $1, 'user', 'first', `+seekVector+`::halfvec(1536)
					  from generate_series(1, 2) n
					on conflict (project_key, kind, id) do nothing`, owner)
			}
			if row.invalid {
				execFixture(t, ctx, db, "a seek index that is not valid", `update pg_catalog.pg_index set indisvalid = false
					where indexrelid = $1::regclass`, row.index)
			} else {
				execFixture(t, ctx, db, "no seek index", `drop index `+row.index)
			}
			var copiesBefore int
			if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where owner_id = $1`, row.owner).Scan(&copiesBefore); err != nil {
				t.Fatal(err)
			}

			plans, err := batchPlans(t, db, "document_block", row.owner, row.phase, "", DefaultMeaningVectorOwnerRepairCopies)
			if !IsLockNotAvailable(err) {
				t.Fatalf("the %s batch of %s with %s: %v, want a 55P03 refusal", row.phase, row.owner, row.index, err)
			}
			for _, read := range sourceReads(t, plans) {
				t.Errorf("the refused %s batch read: %s", row.phase, read)
			}

			id := queueRepair(t, db, "document_block", row.owner, row.phase)
			if n, err := RepairMeaningVectorOwners(ctx, db.Pool, 20, DefaultMeaningVectorOwnerRepairCopies); err != nil || n != 0 {
				t.Fatalf("repair with %s: %d repaired, %v; want none", row.index, n, err)
			}
			var phase string
			var after *string
			if err := db.Pool.QueryRow(ctx, `select repair_phase, repair_after from meaning_vectors_owner_repairs where id = $1`, id).Scan(&phase, &after); err != nil {
				t.Fatalf("the owner's entry after the refused repair: %v", err)
			}
			if phase != row.phase || after != nil {
				t.Errorf("the owner's entry after the refused repair is at %s after %v, want %s from its start", phase, after, row.phase)
			}
			var copiesAfter int
			if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where owner_id = $1`, row.owner).Scan(&copiesAfter); err != nil {
				t.Fatal(err)
			}
			if copiesAfter != copiesBefore {
				t.Errorf("the refused repair left %d copies of %s, want the %d it found", copiesAfter, row.owner, copiesBefore)
			}
		})
	}
}
