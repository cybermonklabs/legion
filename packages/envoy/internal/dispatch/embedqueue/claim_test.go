package embedqueue

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// recordQueueWrites records the rows each UPDATE actually wrote, not just its input arrays, and
// how many of them hold a vector. Each log row shares the UPDATE's transaction, so distinct xids
// prove separate transactions.
func recordQueueWrites(t *testing.T, database *store.Store) {
	t.Helper()
	mustExec(t, database.Pool, `create table queue_writes (xid xid8, rows integer, vectors integer)`)
	mustExec(t, database.Pool, `create function record_queue_write() returns trigger language plpgsql as $$
		begin
			insert into queue_writes
			select pg_current_xact_id(), count(*), count(*) filter (where embedding is not null)
			from written;
			return null;
		end $$`)
	mustExec(t, database.Pool, `create trigger record_queue_write after update on embeddings
		referencing new table as written for each statement execute function record_queue_write()`)
}

// requireBoundedQueueWrites holds the writes recordQueueWrites recorded to one row holding a vector
// a statement, each statement its own transaction, wantRows rows in all.
func requireBoundedQueueWrites(t *testing.T, database *store.Store, wantRows int) int {
	t.Helper()
	var statements, transactions, rows, largest int
	if err := database.Pool.QueryRow(context.Background(), `select count(*), count(distinct xid),
		coalesce(sum(rows), 0), coalesce(max(vectors), 0) from queue_writes`).Scan(&statements, &transactions, &rows, &largest); err != nil {
		t.Fatal(err)
	}
	if statements == 0 || transactions != statements || rows != wantRows || largest > 1 {
		t.Fatalf("queue writes: %d statements in %d transactions, %d rows, at most %d holding a vector; want separate transactions, %d rows, at most one holding a vector",
			statements, transactions, rows, largest, wantRows)
	}
	mustExec(t, database.Pool, `truncate queue_writes`)
	return statements
}

// seedCommitRows includes all five live kinds, including both one-index and two-index rows.
// The owners need not exist: these tests exercise the queue's per-row hash-matched writes.
func seedCommitRows(t *testing.T, database *store.Store, prefix string, count int) []pendingRow {
	t.Helper()
	mustExec(t, database.Pool, `insert into embeddings (kind, id, text_snapshot, content_hash, attempt_count, confirmed_failures)
		select (array['issue', 'document_block', 'ask_part', 'comment_block', 'message_block'])[(n-1)%5+1],
		       $1 || lpad(n::text, 3, '0'), 'Text ' || n, 'hash-' || n, 3, 1
		from generate_series(1, $2::int) n`, prefix, count)
	query, err := database.Pool.Query(context.Background(), `select kind, id, text_snapshot, content_hash, attempt_count, confirmed_failures
		from embeddings where starts_with(id, $1) order by id`, prefix)
	if err != nil {
		t.Fatal(err)
	}
	defer query.Close()
	var rows []pendingRow
	for query.Next() {
		var row pendingRow
		if err := query.Scan(&row.kind, &row.id, &row.text, &row.contentHash, &row.attempts, &row.confirmedFailures); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, row)
	}
	if err := query.Err(); err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestCommitEmbeddingsWritesABatchInStatementsOfBoundedHNSWInserts(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	rows := seedCommitRows(t, database, "split-", embed.BedrockMaxBatchTexts)
	control := seedCommitRows(t, database, "control-", len(rows))
	vectors := fakeVectors(len(rows))
	for i := range vectors {
		vectors[i][i%embed.Dimension] = float32(i + 2)
	}
	vectors[len(rows)-1][0] = float32(math.NaN())
	// A concurrent enqueue changed one row after the queue read its hash.
	mustExec(t, database.Pool, `update embeddings set content_hash = 'changed', text_snapshot = 'New text'
		where id in ($1, $2)`, rows[1].id, control[1].id)
	recordQueueWrites(t, database)
	deps := Deps{Store: database, Embedder: &fakeEmbedder{}}
	succeeded, permanent, err := commitEmbeddings(ctx, deps, rows, vectors, nil)
	if err != nil || succeeded != len(rows)-2 || len(permanent) != 1 || permanent[0].id != rows[len(rows)-1].id {
		t.Fatalf("commit = %d succeeded, %v permanent, %v", succeeded, permanent, err)
	}
	if statements := requireBoundedQueueWrites(t, database, succeeded); statements < 2 {
		t.Fatalf("a full batch used %d statements, want more than one", statements)
	}
	// The old single-statement write is the reference, over the same finite vectors and hashes.
	var kinds, ids, hashes, literals []string
	for i, row := range control[:len(control)-1] {
		kinds = append(kinds, row.kind)
		ids = append(ids, row.id)
		hashes = append(hashes, row.contentHash)
		literals = append(literals, embed.Literal(vectors[i]))
	}
	mustExec(t, database.Pool, `update embeddings e
		set embedding = v.embedding::vector, embedded_hash = e.content_hash, model = $5,
		    embedded_at = now(), attempt_count = 0, confirmed_failures = 0, next_attempt_at = now()
		from unnest($1::text[], $2::text[], $3::text[], $4::text[]) v(kind, id, content_hash, embedding)
		where e.kind = v.kind and e.id = v.id and e.content_hash = v.content_hash`, kinds, ids, hashes, literals, deps.Embedder.Identity())
	var different int
	if err := database.Pool.QueryRow(ctx, `select count(*) from embeddings a join embeddings b
		on b.id = replace(a.id, 'split-', 'control-') and a.kind = b.kind
		where starts_with(a.id, 'split-') and (
			(to_jsonb(a) - array['id','created_at','pending_since','embedded_at','next_attempt_at']) is distinct from
			(to_jsonb(b) - array['id','created_at','pending_since','embedded_at','next_attempt_at'])
			or (a.embedded_at is null) <> (b.embedded_at is null)
			or (a.next_attempt_at = a.embedded_at) <> (b.next_attempt_at = b.embedded_at))`).Scan(&different); err != nil || different != 0 {
		t.Fatalf("split versus single statement: %d different rows, %v", different, err)
	}
	// Keep the Go and SQL weights tied to the deployed schema, including future HNSW indexes.
	for _, kind := range coverageKinds {
		var indexes int
		if err := database.Pool.QueryRow(ctx, `select count(*) from pg_index i join pg_class c on c.oid = i.indexrelid
			join pg_am am on am.oid = c.relam where i.indrelid = 'embeddings'::regclass and am.amname = 'hnsw'
			and (pg_get_expr(i.indpred, i.indrelid) not like '%kind%'
			     or position(quote_literal($1::text) in pg_get_expr(i.indpred, i.indrelid)) > 0)`, kind).Scan(&indexes); err != nil {
			t.Fatal(err)
		}
		var copied bool
		if err := database.Pool.QueryRow(ctx, `select position(quote_literal($1::text) in pg_get_triggerdef(oid)) > 0
			from pg_trigger where tgname = 'meaning_vectors_insert'`, kind).Scan(&copied); err != nil {
			t.Fatal(err)
		}
		if copied {
			indexes++
		}
		if indexes != hnswInserts(kind) {
			t.Errorf("%s has %d HNSW indexes, queue weighs it as %d", kind, indexes, hnswInserts(kind))
		}
	}
}

func TestACommitChunkFailureKeepsEarlierChunksAndRetriesTheRest(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	rows := seedCommitRows(t, database, "failure-", 12)
	deps := Deps{Store: database, Embedder: &fakeEmbedder{}}
	if claimed, settled, err := scanPending(ctx, deps); err != nil || settled != 0 || len(claimed) != len(rows) {
		t.Fatalf("claim = %d rows, %d settled, %v", len(claimed), settled, err)
	}
	firstEnd := statementEnd(rows, 0)
	vectors := fakeVectors(len(rows))
	vectors[firstEnd] = []float32{1, 2, 3} // The second statement fails pgvector's dimension check.
	renewal := newClaimRenewal(deps, rows, deps.clock().Now())
	succeeded, _, err := commitEmbeddings(ctx, deps, rows, vectors, renewal)
	if err == nil || !strings.Contains(err.Error(), "dimensions") || succeeded != firstEnd {
		t.Fatalf("commit = %d, %v; want %d committed before a dimension error", succeeded, err, firstEnd)
	}
	if got := pendingCount(t, database); got != len(rows)-firstEnd {
		t.Fatalf("pending after failure = %d, want %d", got, len(rows)-firstEnd)
	}
	if !slices.EqualFunc(renewal.rows, rows[firstEnd:], func(a, b pendingRow) bool { return a.kind == b.kind && a.id == b.id }) {
		t.Fatalf("renewal rows = %v, want only failed and unattempted chunks", renewal.rows)
	}
	if claimed, _, err := scanPending(ctx, deps); err != nil || len(claimed) != 0 {
		t.Fatalf("failed chunks lost their claim: %v, %v", claimed, err)
	}
	// Bring the remaining claims to their lapse without waiting two real minutes.
	for _, row := range rows[firstEnd:] {
		forceEligible(t, database, row.kind, row.id)
	}
	embedder := &fakeEmbedder{}
	deps.Embedder = embedder
	succeeded, failed, blocked, throttled, err := ProcessBatch(ctx, deps)
	if err != nil || succeeded != len(rows)-firstEnd || failed != 0 || blocked || throttled {
		t.Fatalf("retry = %d, %d, %t, %t, %v", succeeded, failed, blocked, throttled, err)
	}
	if len(embedder.calls) != 1 || len(embedder.calls[0]) != len(rows)-firstEnd {
		t.Fatalf("retry embed calls = %v; want just the rows not committed", embedder.calls)
	}
	for _, row := range rows[:firstEnd] {
		if slices.Contains(embedder.calls[0], row.text) {
			t.Errorf("retry re-embedded committed row %s", row.id)
		}
	}
	if got := pendingCount(t, database); got != 0 {
		t.Fatalf("pending after retry = %d", got)
	}
}

// commitClock advances only after a commit statement ends, before its rows are resolved. That
// makes the next renewal due without a wall-clock wait or a timer racing the database. A commit
// statement goes in a batch with its bound (runBounded), so its end is the batch's.
type commitClock struct{ after func() }

func (*commitClock) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (*commitClock) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (*commitClock) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (*commitClock) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (c *commitClock) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {
	c.after()
}

func TestACommitResolvesEachChunkBeforeTheClaimIsRenewed(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	rows := seedCommitRows(t, database, "renew-", 18)
	fake := clocktest.Held()
	commits := 0
	tracer := &commitClock{after: func() {
		commits++
		fake.Advance(renewClaimInterval)
	}}
	deps := Deps{Store: storetest.TracedStore(t, database, tracer), Embedder: &fakeEmbedder{}, Clock: fake}
	renewal := newClaimRenewal(deps, rows, fake.Now())
	renewals := 0
	renewal.extend = func(ctx context.Context, protected []pendingRow) error {
		renewals++
		var pending int
		if err := database.Pool.QueryRow(ctx, `select count(*) from embeddings where embedded_hash is distinct from content_hash`).Scan(&pending); err != nil {
			t.Fatalf("read pending rows before renewal: %v", err)
		}
		if pending != len(protected) {
			t.Fatalf("renewal protects %d rows, but only %d are pending", len(protected), pending)
		}
		for _, row := range protected {
			var committed bool
			if err := database.Pool.QueryRow(ctx, `select coalesce(embedded_hash = content_hash and embedding is not null, false)
				from embeddings where kind = $1 and id = $2`, row.kind, row.id).Scan(&committed); err != nil {
				t.Fatalf("read protected row %s: %v", row.id, err)
			}
			if committed {
				t.Errorf("renewal re-touches committed row %s", row.id)
			}
		}
		return extendClaim(ctx, Deps{Store: database}, protected)
	}
	succeeded, permanent, err := commitEmbeddings(ctx, deps, rows, fakeVectors(len(rows)), renewal)
	if err != nil || succeeded != len(rows) || len(permanent) != 0 {
		t.Fatalf("commit = %d, %v, %v", succeeded, permanent, err)
	}
	if commits < 3 || renewals != commits-1 || len(renewal.rows) != 0 {
		t.Fatalf("%d commits, %d renewals, %d unresolved rows; want renewal between every chunk and none unresolved", commits, renewals, len(renewal.rows))
	}
	if len(rows) != 18 || rows[0].id != "renew-001" {
		t.Fatal("resolving chunks changed the original batch's backing array")
	}
}

// A commit writes one row holding a vector a statement, of a kind with one HNSW index as of a kind
// with two, and commits every row. The rows come grouped by kind, as a claim takes them (in the
// order of embeddings_pending, kind after next_attempt_at), so a bound of two inserts would put two
// rows of a one-index kind in one statement.
func TestACommitWritesOneRowHoldingAVectorAStatementOfEveryKind(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	rows := seedCommitRows(t, database, "one-", 20)
	slices.SortStableFunc(rows, func(a, b pendingRow) int { return strings.Compare(a.kind, b.kind) })
	recordQueueWrites(t, database)
	succeeded, permanent, err := commitEmbeddings(ctx, Deps{Store: database, Embedder: &fakeEmbedder{}}, rows, fakeVectors(len(rows)), nil)
	if err != nil || succeeded != len(rows) || len(permanent) != 0 {
		t.Fatalf("commit = %d succeeded, %d permanent, %v; want all %d committed", succeeded, len(permanent), err, len(rows))
	}
	if statements := requireBoundedQueueWrites(t, database, len(rows)); statements != len(rows) {
		t.Errorf("the commit of %d rows took %d statements, want one a row", len(rows), statements)
	}
	if pending := pendingCount(t, database); pending != 0 {
		t.Errorf("%d rows are still pending after the commit, want none", pending)
	}
}

func TestClaimsRenewalsAndRetriesBoundTheirHNSWInserts(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	rows := seedCommitRows(t, database, "claim-", 20)
	deps := Deps{Store: database, Embedder: &fakeEmbedder{}}
	if _, _, err := commitEmbeddings(ctx, deps, rows, fakeVectors(len(rows)), nil); err != nil {
		t.Fatal(err)
	}
	// Like embeddings_enqueue, leave the old vector in place when the text changes.
	mustExec(t, database.Pool, `update embeddings set content_hash = content_hash || '-new', next_attempt_at = now()`)
	recordQueueWrites(t, database)
	claimed, settled, err := scanPending(ctx, deps)
	if err != nil || settled != 0 || len(claimed) != len(rows) {
		t.Fatalf("claim = %d rows, %d settled, %v", len(claimed), settled, err)
	}
	requireBoundedQueueWrites(t, database, len(rows))
	if err := extendClaim(ctx, deps, claimed); err != nil {
		t.Fatal(err)
	}
	requireBoundedQueueWrites(t, database, len(rows))
	if retryRows(ctx, deps, claimed, false) {
		t.Fatal("retry is blocked")
	}
	requireBoundedQueueWrites(t, database, len(rows))
}

// serverBoundRollback is the message of the warning a statement the server's bound ended writes,
// once for each row the statement carried.
const serverBoundRollback = "dispatch embedqueue: a statement passed its server bound and rolled back"

// holdFirstVectorWrite makes the first statement that gives a row of embeddings a vector at its
// text sleep for sleep at the server, in pg_sleep, which checks for interrupts where an HNSW insert
// does not, so the server's statement_timeout, or a CancelRequest, ends it there. A sequence counts
// the tries, since a row the try that sleeps wrote would roll back with it. vector_writes records
// each row whose vector write committed.
func holdFirstVectorWrite(t *testing.T, database *store.Store, sleep time.Duration) {
	t.Helper()
	mustExec(t, database.Pool, `create sequence vector_write_tries`)
	mustExec(t, database.Pool, `create table vector_writes (kind text, id text)`)
	mustExec(t, database.Pool, fmt.Sprintf(`create function hold_first_vector_write() returns trigger language plpgsql as $$
		begin
			if nextval('vector_write_tries') = 1 then
				perform pg_sleep(%g);
			end if;
			insert into vector_writes values (new.kind, new.id);
			return new;
		end $$`, sleep.Seconds()))
	mustExec(t, database.Pool, `create trigger hold_first_vector_write before update on embeddings for each row
		when (new.embedding is not null and new.embedded_hash is not distinct from new.content_hash
		      and old.embedded_hash is distinct from old.content_hash)
		execute function hold_first_vector_write()`)
}

// vectorWrites is how many vector writes of the row of kind and id committed (holdFirstVectorWrite).
func vectorWrites(t *testing.T, database *store.Store, kind, id string) int {
	t.Helper()
	var writes int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from vector_writes where kind = $1 and id = $2`,
		kind, id).Scan(&writes); err != nil {
		t.Fatal(err)
	}
	return writes
}

// A commit statement past the server's bound (statementBound) is ended by PostgreSQL before the
// client's deadline: it rolls back, its row stays pending under its claim with no retry written to
// it, and one warning names the path, the row's kind and its id. The rest of the batch commits in
// the same pass, and the pass reports no error, so the scan goes on. No pass takes the rolled-back
// row while the claim holds, and the first pass after the claim lapses commits it, once.
func TestACommitPastTheServerBoundRollsBackAndItsRowIsCommittedOnceItsClaimLapses(t *testing.T) {
	// Not parallel: it reads the rollback's warning through the default logger (logtest.SetDefault).
	database := storetest.Open(t)
	ctx := context.Background()
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	seedIssue(t, database, "BOND", "BOND-1", "An issue whose first commit passes the server bound")
	seedIssue(t, database, "BOND", "BOND-2", "An issue claimed in the same batch after it")
	holdFirstVectorWrite(t, database, 6*time.Second)
	embedder := &fakeEmbedder{}
	deps := Deps{Store: database, Embedder: embedder}
	succeeded, failed, _, _, err := ProcessBatch(ctx, deps)
	if err != nil || succeeded != 1 || failed != 1 {
		t.Fatalf("the pass with BOND-1's commit held = %d committed, %d failed, %v; want BOND-2 committed, BOND-1 left and no error", succeeded, failed, err)
	}
	if writes := vectorWrites(t, database, issueKind, "BOND-2"); writes != 1 {
		t.Fatalf("BOND-2 was written its vector %d times in the pass, want once", writes)
	}
	lines := passRecords(records, slog.LevelWarn, serverBoundRollback)
	if len(lines) != 1 {
		t.Fatalf("%d rollback warnings, want one", len(lines))
	}
	if attrs := attrsOf(lines[0]); attrs["path"].String() != "commit" || attrs["kind"].String() != issueKind || attrs["id"].String() != "BOND-1" {
		t.Errorf("the rollback warning names %v, want path commit, kind issue and id BOND-1", attrs)
	}
	var pending, vector, claimed bool
	var attempts int
	if err := database.Pool.QueryRow(ctx, `select embedded_hash is distinct from content_hash, embedding is not null,
		next_attempt_at > now(), attempt_count from embeddings where kind = 'issue' and id = 'BOND-1'`).Scan(&pending, &vector, &claimed, &attempts); err != nil {
		t.Fatal(err)
	}
	if writes := vectorWrites(t, database, issueKind, "BOND-1"); !pending || vector || !claimed || attempts != 0 || writes != 0 {
		t.Fatalf("after the rollback BOND-1 is pending %t, holds a vector %t, is claimed %t, is at attempt %d and was written %d times; "+
			"want it pending under its claim with no vector, no retry written and no write committed", pending, vector, claimed, attempts, writes)
	}
	if succeeded, failed, _, _, err := ProcessBatch(ctx, deps); err != nil || succeeded+failed != 0 || len(embedder.calls) != 1 {
		t.Fatalf("a pass while the claim holds = %d committed, %d failed, %d embed calls in all, %v; want BOND-1 left to its claim",
			succeeded, failed, len(embedder.calls), err)
	}
	forceEligible(t, database, issueKind, "BOND-1")
	if succeeded, failed, _, _, err := ProcessBatch(ctx, deps); err != nil || succeeded != 1 || failed != 0 {
		t.Fatalf("the pass after the claim lapsed = %d committed, %d failed, %v; want BOND-1 committed", succeeded, failed, err)
	}
	if writes, pending := vectorWrites(t, database, issueKind, "BOND-1"), pendingCount(t, database); writes != 1 || pending != 0 {
		t.Errorf("BOND-1 was written its vector %d times and %d rows are pending, want once and none", writes, pending)
	}
	if lines := passRecords(records, slog.LevelWarn, serverBoundRollback); len(lines) != 1 {
		t.Errorf("%d rollback warnings once BOND-1 is committed, want the one", len(lines))
	}
}

// A commit statement whose client gives up before it ends, with no CancelRequest reaching the
// server, still commits there, as an HNSW insert that outlasts the client's deadline does. The
// queue takes the client's error as it takes a rollback: it writes no retry and does not commit the
// row again, and it writes no rollback warning, since the server's bound ended nothing. The row's
// own state decides what a later pass owes it, and the commit landed, so the pass writes nothing to
// it. The store the commit runs on opens two connections and then refuses every dial: a
// CancelRequest goes on a connection of its own, so none reaches the server, while the queue's own
// statements still have the store's other connection to write a retry or a second commit on.
func TestACommitThatEndsAfterItsClientGaveUpIsNotWrittenAgain(t *testing.T) {
	// Not parallel: it reads that no rollback warning is written through the default logger (logtest.SetDefault).
	database := storetest.Open(t)
	ctx := context.Background()
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	seedIssue(t, database, "LATE", "LATE-1", "An issue whose commit ends after its client gave up")
	var refuse atomic.Bool
	cut := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 2, 0, 0
		dial := config.ConnConfig.DialFunc
		config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
			if refuse.Load() {
				return nil, errors.New("the test refuses every dial once the store's connections are open")
			}
			return dial(ctx, network, address)
		}
	})
	first, err := cut.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	second, err := cut.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	first.Release()
	second.Release()
	holdFirstVectorWrite(t, database, 2*time.Second)
	refuse.Store(true)
	gaveUp, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if succeeded, _, _, _, err := ProcessBatch(gaveUp, Deps{Store: cut, Embedder: &fakeEmbedder{}}); err == nil || succeeded != 0 {
		t.Fatalf("the commit past its client's deadline = %d committed, %v; want none committed as its client saw it, and an error", succeeded, err)
	}
	type rowState struct {
		committed bool
		attempts  int
		version   string
	}
	read := func() rowState {
		var row rowState
		if err := database.Pool.QueryRow(ctx, `select embedded_hash is not distinct from content_hash and embedding is not null,
			attempt_count, xmin::text from embeddings where kind = 'issue' and id = 'LATE-1'`).Scan(&row.committed, &row.attempts, &row.version); err != nil {
			t.Fatal(err)
		}
		return row
	}
	landed := testwait.Until(t, "the commit its client gave up on to commit at the server", func() (rowState, bool) {
		row := read()
		return row, row.committed
	})
	if writes := vectorWrites(t, database, issueKind, "LATE-1"); writes != 1 || landed.attempts != 0 {
		t.Fatalf("LATE-1 was written its vector %d times and is at attempt %d once the commit landed, want once and no retry written", writes, landed.attempts)
	}
	embedder := &fakeEmbedder{}
	if succeeded, failed, _, _, err := ProcessBatch(ctx, Deps{Store: database, Embedder: embedder}); err != nil || succeeded+failed != 0 || len(embedder.calls) != 0 {
		t.Fatalf("the pass after the late commit = %d committed, %d failed, %d embed calls, %v; want nothing owed", succeeded, failed, len(embedder.calls), err)
	}
	if row, writes := read(), vectorWrites(t, database, issueKind, "LATE-1"); row != landed || writes != 1 {
		t.Errorf("after the next pass LATE-1 is %+v and was written its vector %d times, want it as the late commit left it, %+v, written once", row, writes, landed)
	}
	if lines := passRecords(records, slog.LevelWarn, serverBoundRollback); len(lines) != 0 {
		t.Errorf("%d rollback warnings for a commit its client gave up on, want none: the server's bound ended nothing", len(lines))
	}
}

// seedPendingVectors stages count rows (seedCommitRows) that hold the vector of an earlier text and
// are pending at a new one, as embeddings_enqueue leaves a row whose text changed, due at due: each
// weighs its HNSW inserts in a claim, so a claim statement takes one of them.
func seedPendingVectors(t *testing.T, database *store.Store, prefix string, count int, due string) []pendingRow {
	t.Helper()
	rows := seedCommitRows(t, database, prefix, count)
	if _, _, err := commitEmbeddings(context.Background(), Deps{Store: database, Embedder: &fakeEmbedder{}}, rows, fakeVectors(count), nil); err != nil {
		t.Fatal(err)
	}
	mustExec(t, database.Pool, `update embeddings set content_hash = content_hash || '-new', next_attempt_at = $2::timestamptz
		where starts_with(id, $1)`, prefix, due)
	return rows
}

// A claim statement locks only the rows it settles or claims. Two issues' rows hold vectors and
// are pending, so the first statement of a claim of both picks both and takes the older alone,
// three HNSW inserts. While that statement's write of the taken row is held (a test trigger on its
// update waits for an advisory lock the test holds, as a cold HNSW insert holds the statement),
// another session locks the row the statement picked and did not take, FOR UPDATE NOWAIT. Once let
// go, the claim's next statement claims that row too. The trigger's function waits with no
// lock_timeout of its own: it stands for the time a cold HNSW insert spends reading the graph's
// pages, which no lock_timeout ends, where the statement's 1 ms lock try (writeBoundSetting) ends
// every heavyweight lock wait, pgvector's HNSW update page lock included, and would refuse it.
func TestAClaimLocksNoRowPastItsHNSWInsertCut(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedPendingVectors(t, database, "narrow-a-", 1, "2020-01-01")
	notTaken := seedPendingVectors(t, database, "narrow-b-", 1, "2020-01-02")[0]
	mustExec(t, database.Pool, `create function hold_taken_claim() returns trigger language plpgsql set lock_timeout = 0 as $$
		begin perform pg_advisory_xact_lock(712878); return new; end $$`)
	mustExec(t, database.Pool, `create trigger hold_taken_claim after update of next_attempt_at on embeddings
		for each row execute function hold_taken_claim()`)
	t.Cleanup(func() {
		mustExec(t, database.Pool, `drop trigger hold_taken_claim on embeddings; drop function hold_taken_claim()`)
	})
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	mustExec(t, holder, `select pg_advisory_xact_lock(712878)`)
	claiming, pid := oneConnectionCounts(t, database)
	type answer struct {
		rows    []pendingRow
		settled int
		err     error
	}
	done := make(chan answer, 1)
	go func() {
		rows, settled, err := claimUpTo(ctx, Deps{Store: claiming, Embedder: &fakeEmbedder{}}, claimEnd{pendingRows: 2, pendingAt: claimFarEnd})
		done <- answer{rows, settled, err}
	}()
	if early, answered := storetest.WaitForQueuedBehind(t, holder, pid, done); answered {
		t.Fatalf("the claim answered before its taken row's write reached the held trigger: %+v", early)
	}
	_, probeErr := database.Pool.Exec(ctx, `select 1 from embeddings where kind = $1 and id = $2 for update nowait`, notTaken.kind, notTaken.id)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	got := testwait.Receive(t, "the claim once its taken row's write was let go", done)
	if probeErr != nil {
		t.Errorf("locking %s, picked and not taken, while the claim statement ran: %v; want the lock taken at once", notTaken.id, probeErr)
	}
	if got.err != nil || got.settled != 0 || len(got.rows) != 2 {
		t.Fatalf("claim = %+v, want both rows claimed, one a statement", got)
	}
}

// No row is lost or written twice when claims skip held rows. Four rows hold no vector, so one
// statement takes them all. A claim statement pauses as it reads the first of them, before its
// lock; meanwhile another process's scan claims the three rows no transaction holds and skips the
// third, which a holder holds. The paused statement then claims nothing: it passes the three the
// other scan claimed, whose locked versions are no longer due, and the held one. Once the holder
// ends, a scan claims the held row, and each row was claimed once.
func TestClaimsThatSkipHeldRowsLoseNoRowAndWriteNoneTwice(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	staged := seedCommitRows(t, database, "held-claims-", 4)
	mustExec(t, database.Pool, `update embeddings set next_attempt_at = '2020-01-01'::timestamptz + make_interval(secs => right(id, 3)::int)
		where starts_with(id, 'held-claims-')`)
	mustExec(t, database.Pool, `create table claimed_rows (kind text, id text)`)
	mustExec(t, database.Pool, `create function record_claimed_row() returns trigger language plpgsql as $$
		begin insert into claimed_rows values (new.kind, new.id); return new; end $$`)
	mustExec(t, database.Pool, `create trigger record_claimed_row after update of next_attempt_at on embeddings
		for each row execute function record_claimed_row()`)
	held := staged[2]
	release := holdRows(t, database, `select 1 from embeddings where kind = $1 and id = $2`, held.kind, held.id)
	letGo, answered := startPausedClaim(t, database, staged[0].id, 4)
	other := Deps{Store: storetest.SecondProcess(t, database), Embedder: &fakeEmbedder{}}
	if first, settled, err := scanPending(ctx, other); err != nil || settled != 0 || len(first) != 3 || slices.ContainsFunc(first, func(row pendingRow) bool { return row.id == held.id }) {
		t.Fatalf("the other process's scan = %v, %d settled, %v; want the three rows no transaction holds", first, settled, err)
	}
	letGo()
	got := testwait.Receive(t, "the paused claim once let go", answered)
	ids := make([]string, len(staged))
	for i, row := range staged {
		ids[i] = row.id
	}
	if got.err != nil || len(got.claimed) != 0 || len(got.settled) != 0 || !slices.Equal(got.passed, ids) {
		t.Fatalf("the paused claim = %+v, want nothing claimed or settled and all four rows passed", got)
	}
	release()
	deps := Deps{Store: database, Embedder: &fakeEmbedder{}}
	if last, settled, err := scanPending(ctx, deps); err != nil || settled != 0 || len(last) != 1 || last[0].id != held.id {
		t.Fatalf("the scan once the holder ended = %v, %d settled, %v; want %s", last, settled, err, held.id)
	}
	var written, different int
	if err := database.Pool.QueryRow(ctx, `select count(*), count(distinct (kind, id)) from claimed_rows`).Scan(&written, &different); err != nil {
		t.Fatal(err)
	}
	if written != 4 || different != 4 {
		t.Fatalf("%d claim writes of %d different rows, want each of the four rows claimed once", written, different)
	}
}

// A held row neither stops a scan nor loses its place. The oldest due row, holding a vector, is
// held through three scans; each claims the two newer rows staged before it, which a claim
// statement reads after the held one, and not the held row. Once the holder ends, a claim of one
// row takes the held row ahead of rows staged later.
func TestAHeldRowNeitherStopsAScanNorLosesItsPlace(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	held := seedPendingVectors(t, database, "oldest-held-", 1, "2020-01-01")[0]
	release := holdRows(t, database, `select 1 from embeddings where kind = $1 and id = $2`, held.kind, held.id)
	deps := Deps{Store: database, Embedder: &fakeEmbedder{}}
	for pass := range 3 {
		newer := seedPendingVectors(t, database, fmt.Sprintf("newer-%d-", pass), 2, fmt.Sprintf("2021-01-0%d", pass+1))
		claimed, settled, err := scanPending(ctx, deps)
		want := []string{newer[0].id, newer[1].id}
		got := make([]string, len(claimed))
		for i, row := range claimed {
			got[i] = row.id
		}
		slices.Sort(got)
		if err != nil || settled != 0 || !slices.Equal(got, want) {
			t.Fatalf("scan %d with the oldest row held = %v, %d settled, %v; want %v", pass, got, settled, err, want)
		}
	}
	seedPendingVectors(t, database, "newest-", 3, "2022-01-01")
	release()
	end, err := claimBound(ctx, deps, 1)
	if err != nil {
		t.Fatal(err)
	}
	claimed, settled, err := claimUpTo(ctx, deps, end)
	if err != nil || settled != 0 || len(claimed) != 1 || claimed[0].id != held.id {
		t.Fatalf("the first claim of one row once the holder ended = %v, %d settled, %v; want %s", claimed, settled, err, held.id)
	}
}

// A commit statement never waits for another transaction's lock of its row. While another session
// holds a claimed row, the commit answers without making a lock request that is not granted and
// writes nothing: the row stays pending under the claim it had, its version unchanged, and one
// warning names the path, the row's kind and its id, with no line counting it as stale. Once the
// holder ends, a later commit writes the row, once, and no claim finds it pending.
func TestACommitSkipsAHeldRowWithoutWaitingAndCommitsItOnceFree(t *testing.T) {
	// Not parallel: the skipped row's warning is read through the default logger.
	database := storetest.Open(t)
	ctx := context.Background()
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	staged := seedCommitRows(t, database, "held-commit-", 1)
	deps := Deps{Store: database, Embedder: &fakeEmbedder{}}
	claimed, settled, err := scanPending(ctx, deps)
	if err != nil || settled != 0 || len(claimed) != 1 {
		t.Fatalf("initial claim = %v, %d settled, %v", claimed, settled, err)
	}
	holdFirstVectorWrite(t, database, 0)
	type state struct {
		pending, vector, claimed bool
		attempts                 int
		until                    time.Time
		version                  string
	}
	read := func() state {
		t.Helper()
		var row state
		if err := database.Pool.QueryRow(ctx, `select embedded_hash is distinct from content_hash,
			embedding is not null, next_attempt_at > now(), attempt_count, next_attempt_at, xmin::text
			from embeddings where kind = $1 and id = $2`, staged[0].kind, staged[0].id).
			Scan(&row.pending, &row.vector, &row.claimed, &row.attempts, &row.until, &row.version); err != nil {
			t.Fatal(err)
		}
		return row
	}
	before := read()
	if !before.pending || before.vector || !before.claimed {
		t.Fatalf("before the held commit: %+v; want pending under a claim with no vector", before)
	}
	release := holdRows(t, database, `select 1 from embeddings where kind = $1 and id = $2`, staged[0].kind, staged[0].id)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	committing, pid := oneConnectionCounts(t, database)
	deps.Store = committing
	commitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	type answer struct {
		written   int
		permanent []pendingRow
		err       error
	}
	done := make(chan answer, 1)
	go func() {
		written, permanent, err := commitEmbeddings(commitCtx, deps, claimed, fakeVectors(1), nil)
		done <- answer{written, permanent, err}
	}()
	observed := testwait.Until(t, "the held-row commit to answer without an ungranted lock request", func() (string, bool) {
		select {
		case got := <-done:
			done <- got
			return "answered", true
		default:
		}
		waits, err := storetest.LockWaitsOf(ctx, holder, pid)
		if err != nil {
			t.Fatal(err)
		}
		return waits, waits != "no lock"
	})
	if observed != "answered" {
		cancel()
		_ = testwait.Receive(t, "the waiting control to end on cancellation", done)
		t.Fatalf("the commit made an ungranted lock request: %s", observed)
	}
	got := testwait.Receive(t, "the held-row commit's result", done)
	if got.err != nil || got.written != 0 || len(got.permanent) != 0 {
		t.Fatalf("held-row commit = %+v, want no write, no permanent row and no error", got)
	}
	if after := read(); after != before || vectorWrites(t, database, staged[0].kind, staged[0].id) != 0 {
		t.Fatalf("held-row commit changed %+v to %+v, want no write or lease change", before, after)
	}
	const skipped = "dispatch embedqueue: a commit found its row held and left it under its claim"
	lines := passRecords(records, slog.LevelWarn, skipped)
	if len(lines) != 1 {
		t.Fatalf("%d held-row warnings, want one", len(lines))
	}
	if attrs := attrsOf(lines[0]); attrs["path"].String() != "commit" || attrs["kind"].String() != staged[0].kind || attrs["id"].String() != staged[0].id {
		t.Errorf("held-row warning names %v, want path commit, kind %s, id %s", attrs, staged[0].kind, staged[0].id)
	}
	if stale := passRecords(records, slog.LevelInfo, "dispatch embedqueue: skipped committing a stale embedding (a write changed the row's text first)"); len(stale) != 0 {
		t.Errorf("%d stale-embedding lines for a held row, want none", len(stale))
	}
	release()
	if written, permanent, err := commitEmbeddings(ctx, deps, claimed, fakeVectors(1), nil); err != nil || written != 1 || len(permanent) != 0 {
		t.Fatalf("commit once free = %d written, %v permanent, %v; want one", written, permanent, err)
	}
	if rows, settled, err := scanPending(ctx, deps); err != nil || settled != 0 || len(rows) != 0 {
		t.Fatalf("claim after the later commit = %v, %d settled, %v; want none", rows, settled, err)
	}
	if writes := vectorWrites(t, database, staged[0].kind, staged[0].id); writes != 1 {
		t.Fatalf("later commit wrote the row %d times, want once", writes)
	}
}

// pausedClaim is what one claim statement startPausedClaim sent answered: the ids of the rows it
// claimed, settled and passed, each in key order, and its error.
type pausedClaim struct {
	claimed, settled, passed []string
	err                      error
}

// startPausedClaim sends one claim statement (claimStatement) over at most limit rows of any due
// time, passing none, on a connection of its own and with no statement_timeout, whose head pauses
// as it reads the row pausedID: its test of that row's text calls pause_claim_read, which waits
// for an advisory lock the test holds. It returns once the statement waits there, so the test can
// change rows between the statement's read and its lock; letGo releases the statement, and
// answered gives what it answered. Every row head reads is read from the statement's snapshot,
// whenever the pause ends. pausedID is the first row head reads: PostgreSQL hands head's rows on
// to the lock while head still reads, so a pause on a later row finds earlier rows locked.
func startPausedClaim(t *testing.T, database *store.Store, pausedID string, limit int) (letGo func(), answered <-chan pausedClaim) {
	t.Helper()
	ctx := context.Background()
	mustExec(t, database.Pool, `create table paused_claim_reads (id text)`)
	mustExec(t, database.Pool, `insert into paused_claim_reads values ($1)`, pausedID)
	mustExec(t, database.Pool, `create function pause_claim_read(body text, key text) returns text language plpgsql as $$
		begin
			if exists (select from paused_claim_reads where id = key) then
				perform pg_advisory_xact_lock(712879);
			end if;
			return body;
		end $$`)
	claiming, pid := oneConnectionCounts(t, database)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Registered after the claiming pool's close, so it runs first: that close waits for the paused
	// statement, which waits for this holder.
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	mustExec(t, holder, `select pg_advisory_xact_lock(712879)`)
	sql := strings.Replace(claimStatement, nothingToEmbed("text_snapshot"), nothingToEmbed("pause_claim_read(text_snapshot, id)"), 1)
	done := make(chan pausedClaim, 1)
	go func() {
		var answer pausedClaim
		answer.err = func() error {
			rows, err := claiming.Pool.Query(ctx, sql, limit, claimWindow, configuredIdentity, statementInserts, ownIndexKinds,
				claimFarEnd, "", "", []string(nil), []string(nil))
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var outcome, kind, id, text, hash string
				var attempts, failures int
				var cut bool
				if err := rows.Scan(&outcome, &kind, &id, &text, &hash, &attempts, &failures, &cut); err != nil {
					return err
				}
				switch outcome {
				case "claimed":
					answer.claimed = append(answer.claimed, id)
				case "settled":
					answer.settled = append(answer.settled, id)
				default:
					answer.passed = append(answer.passed, id)
				}
			}
			return rows.Err()
		}()
		slices.Sort(answer.claimed)
		slices.Sort(answer.settled)
		slices.Sort(answer.passed)
		done <- answer
	}()
	if early, answered := storetest.WaitForQueuedBehind(t, holder, pid, done); answered {
		t.Fatalf("the claim answered before its read of %s reached the pause: %+v", pausedID, early)
	}
	return func() {
		t.Helper()
		if err := holder.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}, done
}

// A claim statement never writes a second row holding a vector: a row whose locked version weighs
// more than its read did is passed, written nothing. weight-b, the older, holds no vector and
// weight-a holds one, so the statement's read takes both, weight-a's two inserts in all; a row
// holding a vector weighs past statementInserts, so the read takes no row after one. weight-b is
// given a vector between that read and the lock, and the statement claims weight-a alone, one row
// written. A later claim takes weight-b.
func TestAClaimRechecksItsInsertWeightAfterTheUnlockedRead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	mustExec(t, database.Pool, `insert into embeddings (kind, id, text_snapshot, content_hash, next_attempt_at, embedding)
		values ('comment_block', 'weight-b', 'First text', 'b', '2020-01-01', null),
		       ('comment_block', 'weight-a', 'Second text', 'a', '2020-01-02', $1::vector)`, embed.Literal(oneVector()))
	recordQueueWrites(t, database)
	letGo, answered := startPausedClaim(t, database, "weight-b", 2)
	mustExec(t, database.Pool, `update embeddings set embedding = $1::vector where id = 'weight-b'`, embed.Literal(oneVector()))
	mustExec(t, database.Pool, `truncate queue_writes`)
	letGo()
	got := testwait.Receive(t, "the claim whose vectorless row gained a vector", answered)
	if got.err != nil || !slices.Equal(got.claimed, []string{"weight-a"}) || len(got.settled) != 0 || !slices.Equal(got.passed, []string{"weight-b"}) {
		t.Fatalf("claim = %+v, want weight-a claimed and weight-b passed, not a second row holding a vector written", got)
	}
	var writes int
	if err := database.Pool.QueryRow(ctx, `select coalesce(sum(rows), 0) from queue_writes`).Scan(&writes); err != nil || writes != 1 {
		t.Fatalf("the claim wrote %d rows, %v; want one", writes, err)
	}
	later, settled, err := scanPending(ctx, Deps{Store: database, Embedder: &fakeEmbedder{}})
	if err != nil || settled != 0 || len(later) != 1 || later[0].id != "weight-b" {
		t.Fatalf("later claim = %v, %d settled, %v; want the row whose weight grew", later, settled, err)
	}
}
