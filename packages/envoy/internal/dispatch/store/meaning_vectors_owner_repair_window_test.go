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

// windowedOwner is the document whose windows the window read test repairs. Its id sorts before
// every other document's of the test, so a read that walks embeddings_pkey in id order from past
// its last window walks every other document's window.
const windowedOwner = "00000000-0000-4000-8000-000000000001"

// meaningRepairStatementBound is the statement_timeout of an owner repair's batch
// (meaningVectorOwnerRepairBatchBounds): the batch is one statement, so on production's storage it
// must end within it.
const meaningRepairStatementBound = 3500 * time.Millisecond

// windowReadPlans runs the insert phase's batch of windowedOwner after after, as the function the
// repair calls, on a connection of its own that holds the owner's key, on which auto_explain sends
// the client, as a notice, the analyzed plan of every statement the function runs; it answers the
// plans of the batch's window read, the statement that picks the owner's next windows.
func windowReadPlans(t *testing.T, db *Store, after string, copies int) []json.RawMessage {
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
	if _, err := connection.Exec(ctx, `select pg_advisory_lock(`+meaningVectorOwnerHash(`$1::text`, `$2::text`)+`)`, "document_block", windowedOwner); err != nil {
		t.Fatalf("hold the owner's key: %v", err)
	}
	logged = nil
	if _, err := connection.Exec(ctx, `select last_id, changed from public.meaning_vectors_repair_owner_batch('document_block', $1, 'insert', $2, $3)`,
		windowedOwner, after, copies); err != nil {
		t.Fatalf("run the batch: %v", err)
	}
	var plans []json.RawMessage
	for _, message := range logged {
		start := strings.Index(message, "{")
		if start < 0 {
			continue
		}
		var entry struct {
			Query string          `json:"Query Text"`
			Plan  json.RawMessage `json:"Plan"`
		}
		if err := json.Unmarshal([]byte(message[start:]), &entry); err != nil {
			t.Fatalf("read the plan auto_explain sent: %v\n%s", err, message)
		}
		if strings.Contains(entry.Query, "split_part(e.id, '#', 1) = p_owner") {
			plans = append(plans, entry.Plan)
		}
	}
	return plans
}

// chargedRepairBatch runs one batch of the repair of queue entry id on worker (workerStore), whose
// connection holds windowedOwner's key, once the server's shared buffers are emptied
// (pg_buffercache_evict_all), so every page the batch needs is read again. It answers the batch's
// elapsed time and the pages worker's backend read over it, from that backend's I/O statistics,
// which a forced flush makes current before each read of them.
func chargedRepairBatch(t *testing.T, db, worker *Store, id int64, after string, copies int) (time.Duration, int64) {
	t.Helper()
	ctx := context.Background()
	conn, err := worker.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `select pg_advisory_lock(`+meaningVectorOwnerHash(`$1::text`, `$2::text`)+`)`, "document_block", windowedOwner); err != nil {
		t.Fatalf("hold the owner's key: %v", err)
	}
	defer func() {
		if _, err := conn.Exec(ctx, `select pg_advisory_unlock_all()`); err != nil {
			t.Errorf("give the owner's key back: %v", err)
		}
	}()
	backendReads := func() (int32, int64) {
		t.Helper()
		if _, err := conn.Exec(ctx, `select pg_stat_force_next_flush()`); err != nil {
			t.Fatalf("flush the batch backend's statistics: %v", err)
		}
		var pid int32
		var pages int64
		if err := conn.QueryRow(ctx, `select pg_backend_pid(), coalesce(sum(read_bytes), 0)::bigint / current_setting('block_size')::bigint
			from pg_stat_get_backend_io(pg_backend_pid()) where object = 'relation'`).Scan(&pid, &pages); err != nil {
			t.Fatalf("read the batch backend's pages read: %v", err)
		}
		return pid, pages
	}
	execFixture(t, ctx, db, "pg_buffercache", `create extension if not exists pg_buffercache`)
	pidBefore, readBefore := backendReads()
	execFixture(t, ctx, db, "an emptied shared buffer cache", `select pg_buffercache_evict_all()`)
	started := time.Now()
	last, changed, err := repairMeaningVectorOwnerBatch(ctx, conn, id, "document_block", windowedOwner, "insert", after, copies)
	elapsed := time.Since(started)
	if err != nil || last != "" || changed != 0 {
		t.Fatalf("the batch past the owner's last window walked through %q and wrote %d, %v; want nothing", last, changed, err)
	}
	pidAfter, readAfter := backendReads()
	if pidAfter != pidBefore {
		t.Fatalf("the batch's backend changed from %d to %d, so its pages read are not counted", pidBefore, pidAfter)
	}
	return elapsed, readAfter - readBefore
}

// The insert phase's batch past the last window of a document of 814 windows, the most windows of
// one owner on the recipe's fixture, among 300,366 windows of other documents whose ids follow its
// own, one in ten of them holding a vector, and each of its own windows on a heap page of its own as
// the queue's writes of vectors leave them, reads the document's own windows and no other
// document's, and stays within the batch's statement bound with every page it read from storage
// charged at pageCharge. The window read of 20261216010614 asked for the owner's next window in id
// order and tested the owner on each row: on the fixture PostgreSQL walked embeddings_pkey from the
// batch's start through every window after that document's last, 153,531 pages.
func TestAnOwnerRepairBatchReadsOnlyItsOwnersWindows(t *testing.T) {
	// Not parallel: it times a batch and empties the server's shared buffers before it
	// (pg_buffercache_evict_all), and the package's tests beside it would move both.
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	const windows, othersEach, embeddedEvery = 814, 369, 10
	copies := DefaultMeaningVectorOwnerRepairCopies
	execFixture(t, ctx, db, "seed the document", `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1::uuid, 'LABL', 'windowed', 'Windowed', 'doc', '{"kind":"user","id":"alice"}')`, windowedOwner)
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
		            else '9' || lpad(((n - 1) * $3 + m)::text, 7, '0') || '-0000-4000-8000-000000000000#w001' end,
		       'LABL', 'test', 'v1', case when held then 'v1' end,
		       case when held then v.vector end,
		       case when held then 'first' end, case when held then now() end
		  from generate_series(1, $2) n, generate_series(0, $3) m, lateral (select m % $4 = 0 as held) h,
		       (select ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector as vector) v
		 order by n, m`, windowedOwner, windows, othersEach, embeddedEvery); err != nil {
		t.Fatalf("seed the document's windows among the other documents': %v", err)
	}
	if err := seed.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, "the planner's statistics", `analyze embeddings`)
	var id int64
	if err := db.Pool.QueryRow(ctx, `insert into meaning_vectors_owner_repairs (kind, owner_id, repair_phase)
		values ('document_block', $1, 'insert') returning id`, windowedOwner).Scan(&id); err != nil {
		t.Fatalf("queue the document's repair: %v", err)
	}
	last := windowedOwner + "#w814"

	plans := windowReadPlans(t, db, last, copies)
	worker := workerStore(t, db)
	elapsed, pages := chargedRepairBatch(t, db, worker, id, last, copies)
	charged := elapsed + time.Duration(pages)*pageCharge
	t.Logf("the batch past the owner's last window, cold: %s elapsed, %d pages read, %s charged at %s a page",
		elapsed, pages, charged, pageCharge)
	if len(plans) == 0 {
		t.Fatal("auto_explain sent no plan of the batch's window read, so its reads are not known")
	}
	for _, plan := range plans {
		explaintest.LogPlan(t, "the window read", plan)
		for _, read := range explaintest.ScanReads(t, plan) {
			if read.Relation == "embeddings" && read.RowsRead > windows {
				t.Errorf("the batch past the owner's last window: %s, want at most the owner's %d windows", read, windows)
			}
		}
	}
	if charged >= meaningRepairStatementBound {
		t.Errorf("the batch past the owner's last window took %s charged (%s elapsed, %d pages read), want under its %s statement bound",
			charged, elapsed, pages, meaningRepairStatementBound)
	}
}
