package embedqueue

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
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

// rowVersions is the version, ctid and xmin, of each row of embeddings whose id starts with
// prefix, by id: a row whose version is unchanged was written nothing, so PostgreSQL inserted it
// into no index, HNSW or other.
func rowVersions(t *testing.T, database *store.Store, prefix string) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select id, ctid::text || ' ' || xmin::text from embeddings where starts_with(id, $1)`, prefix)
	if err != nil {
		t.Fatal(err)
	}
	versions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([2]string, error) {
		var pair [2]string
		return pair, row.Scan(&pair[0], &pair[1])
	})
	if err != nil {
		t.Fatal(err)
	}
	byID := make(map[string]string, len(versions))
	for _, pair := range versions {
		byID[pair[0]] = pair[1]
	}
	return byID
}

// requireNoRowOfEmbeddingsWritten fails the test unless what wrote nothing to embeddings: no
// statement updated a row of the table (recordQueueWrites; the claim statement's settle is an
// update of embeddings that writes no row where nothing is to settle), and every row of before, a
// rowVersions of prefix, keeps its version.
func requireNoRowOfEmbeddingsWritten(t *testing.T, database *store.Store, what, prefix string, before map[string]string) {
	t.Helper()
	var statements, rows, vectors int
	if err := database.Pool.QueryRow(context.Background(), `select count(*), coalesce(sum(rows), 0), coalesce(sum(vectors), 0) from queue_writes`).
		Scan(&statements, &rows, &vectors); err != nil {
		t.Fatal(err)
	}
	after := rowVersions(t, database, prefix)
	var rewritten []string
	for id, version := range before {
		if after[id] != version {
			rewritten = append(rewritten, id)
		}
	}
	slices.Sort(rewritten)
	if rows != 0 || len(rewritten) != 0 {
		t.Fatalf("%s updated embeddings in %d statements, %d rows, %d of them holding a vector, and gave %d rows a new version (%v); want no row of embeddings written",
			what, statements, rows, vectors, len(rewritten), rewritten)
	}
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
		// A database this release serves holds embeddings_cosine, the graph of every kind's
		// vectors, until a process of the release retires it (store.RetireIndexes), which the
		// template has done already: a vector enters it until then.
		if store.IndexRetired("public.embeddings_cosine") {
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
// statement goes in a batch of its own after its bound (runBounded), so its end is the batch's.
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

// A claim of rows that hold the vector of an earlier text, the claim's renewal and a retry of them
// write no row of embeddings: no statement updates the table, and each row keeps its version, so
// PostgreSQL inserts nothing into its HNSW indexes, where a claim, a renewal or a retry that moved
// next_attempt_at, a key of embeddings_pending, gave the row a new version and inserted its
// unchanged vector into embeddings_cosine and its kind's own graph again. Each writes the rows'
// claims alone (embeddings_claims): the claim holds every row claimWindow on, the renewal moves
// that on again, and the retry holds each row until its due time with the retry's attempt.
func TestAClaimARenewalAndARetryOfRowsHoldingAVectorWriteNoRowOfEmbeddings(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	rows := seedPendingVectors(t, database, "claim-", 20, "2020-01-01")
	before := rowVersions(t, database, "claim-")
	recordQueueWrites(t, database)
	queueClock := newQueueClock(t, database)
	deps := Deps{Store: database, Embedder: &fakeEmbedder{}, Clock: queueClock}
	claimedFrom := databaseNow(t, database)
	claimed, settled, err := scanPending(ctx, deps)
	if err != nil || settled != 0 || len(claimed) != len(rows) {
		t.Fatalf("claim = %d rows, %d settled, %v; want all %d", len(claimed), settled, err, len(rows))
	}
	requireNoRowOfEmbeddingsWritten(t, database, "the claim", "claim-", before)
	for _, row := range claimed {
		if claim, found := claimOf(t, database, row.kind, row.id); !found || !claim.live || claim.until.Before(claimedFrom.Add(claimWindow)) {
			t.Errorf("after the claim %s is held %+v (found %t), want a live claim at least claimWindow past %v", row.id, claim, found, claimedFrom)
		}
	}
	renewal := newClaimRenewal(deps, claimed, queueClock.Now())
	queueClock.Advance(renewClaimInterval)
	renewedFrom := databaseNow(t, database)
	renewal.renew(ctx, 0)
	requireNoRowOfEmbeddingsWritten(t, database, "the renewal", "claim-", before)
	for _, row := range claimed {
		if claim, _ := claimOf(t, database, row.kind, row.id); claim.until.Before(renewedFrom.Add(claimWindow)) {
			t.Errorf("after the renewal %s is held until %v, want at least claimWindow past %v", row.id, claim.until, renewedFrom)
		}
	}
	if retryRows(ctx, deps, claimed, false) {
		t.Fatal("retry is blocked")
	}
	requireNoRowOfEmbeddingsWritten(t, database, "the retry", "claim-", before)
	for _, row := range claimed {
		attempt, delay := nextAttempt(row)
		if claim, _ := claimOf(t, database, row.kind, row.id); claim.attempts != attempt || !claim.until.Equal(queueClock.Now().Add(delay)) {
			t.Errorf("after the retry %s is held %+v, want attempt %d until %v", row.id, claim, attempt, queueClock.Now().Add(delay))
		}
	}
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
	var pending, vector bool
	if err := database.Pool.QueryRow(ctx, `select embedded_hash is distinct from content_hash, embedding is not null
		from embeddings where kind = 'issue' and id = 'BOND-1'`).Scan(&pending, &vector); err != nil {
		t.Fatal(err)
	}
	claim, _ := claimOf(t, database, issueKind, "BOND-1")
	if writes := vectorWrites(t, database, issueKind, "BOND-1"); !pending || vector || !claim.live || claim.attempts != 0 || writes != 0 {
		t.Fatalf("after the rollback BOND-1 is pending %t, holds a vector %t, is claimed %t, is at attempt %d and was written %d times; "+
			"want it pending under its claim with no vector, no retry written and no write committed", pending, vector, claim.live, claim.attempts, writes)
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
// server, never commits: it runs in a transaction of its own whose COMMIT the client never sends
// (runBoundTransaction), so once the statement ends the server finds the client gone and rolls the
// transaction back. The guard stays that a write whose client gave up is never written twice: the
// given-up write's transaction ends, rolled back, within the write's deadline, and no transaction
// of the store's backends is left open; it wrote nothing; and the next attempt, once the row's
// claim lapses, writes the row exactly once, and the pass after it nothing more. The queue takes
// the client's error as it takes a rollback: it writes no retry and no rollback warning, since the
// server's bound ended nothing. The store the commit runs on opens two connections and then refuses
// every dial: a CancelRequest goes on a connection of its own, so none reaches the server.
func TestACommitWhoseClientGaveUpRollsBackAndTheNextAttemptWritesItOnce(t *testing.T) {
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
	backends := []int32{int32(first.Conn().PgConn().PID()), int32(second.Conn().PgConn().PID())}
	first.Release()
	second.Release()
	holdFirstVectorWrite(t, database, 2*time.Second)
	refuse.Store(true)
	started := time.Now()
	gaveUp, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if succeeded, _, _, _, err := ProcessBatch(gaveUp, Deps{Store: cut, Embedder: &fakeEmbedder{}}); err == nil || succeeded != 0 {
		t.Fatalf("the commit past its client's deadline = %d committed, %v; want none committed as its client saw it, and an error", succeeded, err)
	}
	testwait.Until(t, "no transaction of the store's backends to be open", func() (int, bool) {
		var open int
		if err := database.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity where pid = any($1) and xact_start is not null`, backends).Scan(&open); err != nil {
			t.Fatal(err)
		}
		return open, open == 0
	})
	if ended := time.Since(started); ended >= statementDeadline {
		t.Errorf("the given-up write's transaction ended %v after the pass began, want within its %v deadline", ended, statementDeadline)
	}
	type rowState struct {
		committed bool
		attempts  int
	}
	read := func() rowState {
		var row rowState
		if err := database.Pool.QueryRow(ctx, `select embedded_hash is not distinct from content_hash and embedding is not null,
			attempt_count from embeddings where kind = 'issue' and id = 'LATE-1'`).Scan(&row.committed, &row.attempts); err != nil {
			t.Fatal(err)
		}
		return row
	}
	if row, writes := read(), vectorWrites(t, database, issueKind, "LATE-1"); row.committed || row.attempts != 0 || writes != 0 {
		t.Errorf("once its transaction ended LATE-1 is %+v and was written its vector %d times, want uncommitted, no retry written and no write: the given-up write rolled back", row, writes)
	}
	forceEligible(t, database, issueKind, "LATE-1")
	if succeeded, failed, _, _, err := ProcessBatch(ctx, Deps{Store: database, Embedder: &fakeEmbedder{}}); err != nil || succeeded != 1 || failed != 0 {
		t.Errorf("the next attempt = %d committed, %d failed, %v; want LATE-1 committed", succeeded, failed, err)
	}
	if row, writes := read(), vectorWrites(t, database, issueKind, "LATE-1"); !row.committed || writes != 1 {
		t.Errorf("after the next attempt LATE-1 is %+v and was written its vector %d times, want committed and written exactly once", row, writes)
	}
	embedder := &fakeEmbedder{}
	if succeeded, failed, _, _, err := ProcessBatch(ctx, Deps{Store: database, Embedder: embedder}); err != nil || succeeded+failed != 0 || len(embedder.calls) != 0 {
		t.Errorf("the pass after the next attempt = %d committed, %d failed, %d embed calls, %v; want nothing owed", succeeded, failed, len(embedder.calls), err)
	}
	if writes := vectorWrites(t, database, issueKind, "LATE-1"); writes != 1 {
		t.Errorf("LATE-1 was written its vector %d times in all, want once: a write whose client gave up was written twice", writes)
	}
	if lines := passRecords(records, slog.LevelWarn, serverBoundRollback); len(lines) != 0 {
		t.Errorf("%d rollback warnings for a commit its client gave up on, want none: the server's bound ended nothing", len(lines))
	}
}

// sessionDefaultStore is a store on database's own database whose sessions default
// transaction_timeout to 5 s, as a role, a database or a connection's options can set.
func sessionDefaultStore(t *testing.T, database *store.Store) *store.Store {
	t.Helper()
	timed := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		if config.ConnConfig.RuntimeParams == nil {
			config.ConnConfig.RuntimeParams = map[string]string{}
		}
		config.ConnConfig.RuntimeParams["transaction_timeout"] = "5000"
	})
	var setting string
	if err := timed.Pool.QueryRow(context.Background(), `show transaction_timeout`).Scan(&setting); err != nil || setting != "5s" {
		t.Fatalf("the store's sessions default transaction_timeout to %q (%v), want 5s", setting, err)
	}
	return timed
}

// sleepAtCommit makes each write of table of the given trigger event sleep at its transaction's
// commit, in a deferred trigger's pg_sleep, which checks for interrupts: work past the statement's
// own timer, which a transaction_timeout reaches.
func sleepAtCommit(t *testing.T, database *store.Store, table, event string) {
	t.Helper()
	mustExec(t, database.Pool, `create function sleep_at_commit() returns trigger language plpgsql as $$
		begin perform pg_sleep(8); return null; end $$`)
	mustExec(t, database.Pool, `create constraint trigger sleep_at_commit after `+event+` on `+table+`
		deferrable initially deferred for each row execute function sleep_at_commit()`)
}

// requireBoundWarning fails unless records hold one rollback warning, of path, naming the
// transaction timeout's SQLSTATE 25P04.
func requireBoundWarning(t *testing.T, records *logtest.Recorder, path string) {
	t.Helper()
	lines := passRecords(records, slog.LevelWarn, serverBoundRollback)
	if len(lines) != 1 {
		t.Fatalf("%d rollback warnings, want one", len(lines))
	}
	if attrs := attrsOf(lines[0]); attrs["path"].String() != path || attrs["code"].String() != "25P04" {
		t.Errorf("the rollback warning names %v, want path %s and code 25P04", attrs, path)
	}
}

// A claim statement's transaction ends at the server's own bound on it (transactionBound), before
// the client's deadline (statementDeadline), under a session default of transaction_timeout of 5 s,
// whose timer, armed at the begin and left running by a positive value, would end it no sooner than
// the client gives up. A deferred trigger sleeps at the commit of the row's claim. PostgreSQL ends
// the transaction with SQLSTATE 25P04, the claim reports it as past its server bound and writes the
// rollback warning with that code, and the row is left due, unclaimed.
func TestAClaimEndsAtItsOwnTransactionBoundUnderASessionDefault(t *testing.T) {
	// Not parallel: it reads the rollback's warning through the default logger (logtest.SetDefault).
	database := storetest.Open(t)
	ctx := context.Background()
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	staged := seedCommitRows(t, database, "slow-claim-commit-", 1)
	sleepAtCommit(t, database, "embeddings_claims", "insert")
	timed := sessionDefaultStore(t, database)
	started := time.Now()
	_, _, err := claimSome(ctx, Deps{Store: timed, Embedder: &fakeEmbedder{}}, 1, claimEnd{pendingAt: claimFarEnd, pendingRows: 1})
	elapsed := time.Since(started)
	var pgErr *pgconn.PgError
	code := ""
	if errors.As(err, &pgErr) {
		code = pgErr.Code
	}
	if !errors.Is(err, errPassedBound) || code != "25P04" || elapsed >= statementDeadline {
		t.Fatalf("the claim whose commit sleeps answered after %s with code %q: %v; want PostgreSQL to end its transaction at its own bound with 25P04, before the client's %s deadline",
			elapsed, code, err, statementDeadline)
	}
	requireBoundWarning(t, records, "claim")
	var due bool
	if err := database.Pool.QueryRow(ctx, `select next_attempt_at <= now() from embeddings where kind = $1 and id = $2`,
		staged[0].kind, staged[0].id).Scan(&due); err != nil || !due {
		t.Fatalf("after the claim ended at its bound the row is due %t (%v), want it due, its claim rolled back", due, err)
	}
	if claim, found := claimOf(t, database, staged[0].kind, staged[0].id); found {
		t.Fatalf("after the claim ended at its bound the row is held %+v, want no claim: the claim rolled back", claim)
	}
	t.Logf("the claim's transaction ended after %s with %v", elapsed, err)
}

// A renewal extends the claim of every claimed row, the rows that hold the vector of an earlier
// text as the rows that hold none, at least claimWindow past the moment it runs, and writes no row
// of embeddings: each keeps its version, so PostgreSQL inserts nothing into its HNSW indexes. It
// ends within its client's deadline (statementDeadline).
func TestARenewalExtendsEveryClaimAndWritesNoRowOfEmbeddings(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	deps := Deps{Store: database, Embedder: &fakeEmbedder{}}
	seedPendingVectors(t, database, "renewed-held-", 5, "2020-01-01")
	seedCommitRows(t, database, "renewed-plain-", 5)
	claimed, settled, err := scanPending(ctx, deps)
	if err != nil || settled != 0 || len(claimed) != 10 {
		t.Fatalf("claim = %d rows, %d settled, %v; want the ten", len(claimed), settled, err)
	}
	before := rowVersions(t, database, "renewed-")
	recordQueueWrites(t, database)
	renewedFrom := databaseNow(t, database)
	started := time.Now()
	if err := extendClaim(ctx, deps, claimed); err != nil {
		t.Fatalf("the renewal: %v", err)
	}
	elapsed := time.Since(started)
	requireNoRowOfEmbeddingsWritten(t, database, "the renewal", "renewed-", before)
	for _, row := range claimed {
		if claim, _ := claimOf(t, database, row.kind, row.id); claim.until.Before(renewedFrom.Add(claimWindow)) {
			t.Errorf("the renewal left %s held until %v, want at least claimWindow past %v", row.id, claim.until, renewedFrom)
		}
	}
	if elapsed >= statementDeadline {
		t.Errorf("the renewal took %s, want under its client's %s deadline", elapsed, statementDeadline)
	}
}

// A renewal's transaction ends at the server's own bound on it (transactionWriteBound), before
// the client's deadline, as a claim statement's does, under a session default of
// transaction_timeout of 5 s: a deferred trigger sleeps at the commit of the renewed claim.
// PostgreSQL ends the transaction with SQLSTATE 25P04, the renewal reports it as past its server
// bound and writes the rollback warning of path renewal with that code, and the row keeps the claim
// it had.
func TestARenewalEndsAtItsOwnTransactionBoundUnderASessionDefault(t *testing.T) {
	// Not parallel: it reads the rollback's warning through the default logger (logtest.SetDefault).
	database := storetest.Open(t)
	ctx := context.Background()
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	seedCommitRows(t, database, "slow-renewal-", 1)
	staged, _, err := scanPending(ctx, Deps{Store: database, Embedder: &fakeEmbedder{}})
	if err != nil || len(staged) != 1 {
		t.Fatalf("the claim = %v, %v; want the one row", staged, err)
	}
	before, _ := claimOf(t, database, staged[0].kind, staged[0].id)
	sleepAtCommit(t, database, "embeddings_claims", "update")
	timed := sessionDefaultStore(t, database)
	started := time.Now()
	err = extendClaim(ctx, Deps{Store: timed}, staged)
	elapsed := time.Since(started)
	if code := store.ReadSQLState(err).Code(); !errors.Is(err, errPassedBound) || code != "25P04" || elapsed >= statementDeadline {
		t.Fatalf("the renewal whose commit sleeps answered after %s with code %q: %v; want PostgreSQL to end its transaction at its own bound with 25P04, before the client's %s deadline",
			elapsed, code, err, statementDeadline)
	}
	requireBoundWarning(t, records, "renewal")
	if after, _ := claimOf(t, database, staged[0].kind, staged[0].id); !after.until.Equal(before.until) {
		t.Fatalf("after the renewal ended at its bound the row is held until %v, want %v, the claim it had", after.until, before.until)
	}
	t.Logf("the renewal's transaction ended after %s with %v", elapsed, err)
}

// A claim whose claimer stalls past it unrenewed lapses (claimWindow), and another process's scan
// can then claim the row: both embed it, and the later commit writes the same text's vector over
// the earlier one, matched by content_hash, so the row is left embedded at its text with a
// committed row's retry state. That commit writes one line of each count a run reads: a row written
// after its claim lapsed (lapsedClaimMessage), and a row another claim had already embedded
// (embeddedAgainMessage). The other row, whose claim the first claimer renewed, is claimed by
// neither scan again and writes neither line. The row whose claim lapses holds the vector of an
// earlier text.
func TestARowWhoseClaimLapsesIsEmbeddedTwiceAndLeftWhole(t *testing.T) {
	// Not parallel: it reads the commits' lines through the default logger (logtest.SetDefault).
	database := storetest.Open(t)
	ctx := context.Background()
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	rows := seedCommitRows(t, database, "twice-", 2)
	vectorRow := rows[0]
	if _, _, err := commitEmbeddings(ctx, Deps{Store: database, Embedder: &fakeEmbedder{}}, rows[:1], fakeVectors(1), nil); err != nil {
		t.Fatal(err)
	}
	mustExec(t, database.Pool, `update embeddings set content_hash = content_hash || '-new', next_attempt_at = now() where kind = $1 and id = $2`,
		vectorRow.kind, vectorRow.id)
	firstClock := clocktest.Held()
	first := Deps{Store: database, Embedder: &fakeEmbedder{}, Clock: firstClock}
	firstClaim, _, err := scanPending(ctx, first)
	if err != nil || len(firstClaim) != 2 {
		t.Fatalf("the first claim = %d rows, %v; want both", len(firstClaim), err)
	}
	renewal := newClaimRenewal(first, firstClaim, firstClock.Now())
	firstClock.Advance(claimWindow + time.Second)
	renewal.renew(ctx, 0)
	// The database's clock is moved past the vector row's renewed claim rather than waited out.
	forceEligible(t, database, vectorRow.kind, vectorRow.id)
	second := Deps{Store: database, Embedder: &fakeEmbedder{}}
	secondClaim, _, err := scanPending(ctx, second)
	if err != nil || len(secondClaim) != 1 || secondClaim[0].id != vectorRow.id {
		t.Fatalf("the second claim = %v, %v; want only %s, whose claim lapsed", secondClaim, err, vectorRow.id)
	}
	if written, _, err := commitEmbeddings(ctx, second, secondClaim, fakeVectors(1), nil); err != nil || written != 1 {
		t.Fatalf("the second claim's commit = %d written, %v; want its row", written, err)
	}
	if lines := passRecords(records, slog.LevelInfo, embeddedAgainMessage); len(lines) != 0 {
		t.Fatalf("the first commit of the row wrote %d lines of a row embedded again, want none", len(lines))
	}
	if written, _, err := commitEmbeddings(ctx, first, firstClaim, fakeVectors(2), renewal); err != nil || written != 2 {
		t.Fatalf("the first claim's commit = %d written, %v; want both rows", written, err)
	}
	var embedded bool
	var attempts int
	var model string
	if err := database.Pool.QueryRow(ctx, `select embedding is not null and coalesce(embedded_hash = content_hash, false), attempt_count, model
		from embeddings where kind = $1 and id = $2`, vectorRow.kind, vectorRow.id).Scan(&embedded, &attempts, &model); err != nil {
		t.Fatal(err)
	}
	if !embedded || attempts != 0 || model != embed.BedrockModel {
		t.Errorf("after both commits %s is embedded at its text %t, at attempt %d, by %q; want embedded, at attempt 0, by %q",
			vectorRow.id, embedded, attempts, model, embed.BedrockModel)
	}
	if pending := pendingCount(t, database); pending != 0 {
		t.Errorf("%d rows are still pending after both commits, want none", pending)
	}
	for _, message := range []string{lapsedClaimMessage, embeddedAgainMessage} {
		lines := passRecords(records, slog.LevelInfo, message)
		if len(lines) != 1 || attrsOf(lines[0])["id"].String() != vectorRow.id {
			t.Errorf("%d lines %q, want one naming %s", len(lines), message, vectorRow.id)
		}
	}
}

// An owed write's transaction ends at the server's own bound on it, as a claim statement's does:
// under the same session default a deferred trigger sleeps at the commit of the issue's new row,
// and PostgreSQL ends the transaction with 25P04 before the client's deadline. The commit reports
// no row written and no error, leaves the issue owed with no row, and writes the rollback warning
// of path owed with that code.
func TestAnOwedWriteEndsAtItsOwnTransactionBoundUnderASessionDefault(t *testing.T) {
	// Not parallel: it reads the rollback's warning through the default logger (logtest.SetDefault).
	database := storetest.Open(t)
	ctx := context.Background()
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	const key = "SLOW-1"
	seedIssue(t, database, "SLOW", key, "An issue whose owed write sleeps at its commit")
	mustExec(t, database.Pool, `delete from embeddings where kind = 'issue' and id = $1`, key)
	var document string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1, 'SLOW', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')
		returning id::text`, key).Scan(&document); err != nil {
		t.Fatalf("seed the primary document of %s: %v", key, err)
	}
	addVersion(t, database.Pool, document, 1, "## Summary\n\nIts spec.\n")
	owed, _, _, err := claimOwed(ctx, Deps{Store: database, Embedder: &fakeEmbedder{}}, 1, claimEnd{owedAt: claimFarEnd})
	if err != nil || len(owed) != 1 {
		t.Fatalf("the claim of the owed issue = %d rows, %v; want %s", len(owed), err, key)
	}
	sleepAtCommit(t, database, "embeddings", "insert or update")
	timed := sessionDefaultStore(t, database)
	started := time.Now()
	written, permanent, err := commitEmbeddings(ctx, Deps{Store: timed, Embedder: &fakeEmbedder{}}, owed, fakeVectors(1), nil)
	elapsed := time.Since(started)
	if err != nil || written != 0 || len(permanent) != 0 {
		t.Fatalf("the owed write whose commit sleeps = %d written, %d permanent, %v; want nothing written and no error", written, len(permanent), err)
	}
	if elapsed >= statementDeadline {
		t.Fatalf("the owed write answered after %s, want before the client's %s deadline", elapsed, statementDeadline)
	}
	requireBoundWarning(t, records, "owed")
	var rows int
	if err := database.Pool.QueryRow(ctx, `select count(*) from embeddings where kind = 'issue' and id = $1`, key).Scan(&rows); err != nil || rows != 0 || !issueOwed(t, database, key) {
		t.Fatalf("after the write ended at its bound %s has %d rows (%v) and is owed %t, want no row and owed", key, rows, err, issueOwed(t, database, key))
	}
	t.Logf("the owed write's transaction ended after %s", elapsed)
}

// The read of the batch to claim ends at its own bound (claimBoundRead): while another transaction
// holds embeddings ACCESS EXCLUSIVE, the read waits for the table, and PostgreSQL ends it at its
// statement_timeout before the client's deadline; the read answers an empty batch and no error, so
// the pass claims nothing. It runs on a connection that has read the batch before, so its
// statement is prepared there and waits as it binds, and on one that has never read, so it waits
// as PostgreSQL parses it, in the round trip pgx sends before the one that runs it; the caller
// gives up at 6 s, past both, so a read with no server bound in force at its wait answers its
// client's end instead.
func TestTheBatchReadEndsAtItsBound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedCommitRows(t, database, "bound-read-", 1)
	prepared := Deps{Store: storetest.SingleConnection(t, database), Embedder: &fakeEmbedder{}}
	unprepared := Deps{Store: storetest.SingleConnection(t, database), Embedder: &fakeEmbedder{}}
	if end, err := claimBound(ctx, prepared, 1); err != nil || end.pendingRows != 1 {
		t.Fatalf("the batch before the table is held = %+v, %v; want one row", end, err)
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	mustExec(t, holder, `lock table embeddings in access exclusive mode`)
	for _, connection := range []struct {
		name string
		deps Deps
	}{
		{"on a connection that prepared it", prepared},
		{"on a connection that never read it", unprepared},
	} {
		caller, cancel := context.WithTimeout(ctx, 6*time.Second)
		started := time.Now()
		end, err := claimBound(caller, connection.deps, 1)
		elapsed := time.Since(started)
		cancel()
		if err != nil || end != (claimEnd{}) || elapsed >= claimBoundRead.deadline {
			t.Fatalf("the read %s beside the held table answered %+v, %v after %s; want an empty batch and no error, PostgreSQL ending it at its %s bound before the client's %s deadline",
				connection.name, end, err, elapsed, statementBound, claimBoundRead.deadline)
		}
		t.Logf("the read %s ended after %s", connection.name, elapsed)
	}
}

// A coverage repair's change ends at the server's own bound on its transaction
// (transactionWriteBound), as a claim statement's does, under a session default of
// transaction_timeout of 5 s: a deferred trigger sleeps at the commit of the repaired row, and
// PostgreSQL ends the transaction with SQLSTATE 25P04 before the client's deadline. The change
// warns of its key with that code, and the row stays stale for the next pass.
func TestACoverageRepairEndsAtItsOwnTransactionBoundUnderASessionDefault(t *testing.T) {
	// Not parallel: it reads the rollback's warning through the default logger (logtest.SetDefault).
	database := storetest.Open(t)
	ctx := context.Background()
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	seedIssue(t, database, "SLOWR", "SLOWR-1", "First title")
	withTriggersOff(t, database, func(q querier) {
		mustExec(t, q, `update issues set title = 'Restored title' where key = 'SLOWR-1'`)
	})
	timed := sessionDefaultStore(t, database)
	window, err := repairStaleIssues.read(ctx, timed.Pool, []any{issueKind}, coverageStatementRows, nil)
	if err != nil || !slices.Equal(window.keys, []string{"SLOWR-1"}) {
		t.Fatalf("the stale window = %+v, %v; want SLOWR-1", window, err)
	}
	sleepAtCommit(t, database, "embeddings", "update of content_hash")
	started := time.Now()
	_, _, err = repairStaleIssues.apply(ctx, timed.Pool, []any{issueKind}, issueKind, window, 0, 1)
	elapsed := time.Since(started)
	var pgErr *pgconn.PgError
	code := ""
	if errors.As(err, &pgErr) {
		code = pgErr.Code
	}
	if !errors.Is(err, errPassedBound) || code != "25P04" || elapsed >= statementDeadline {
		t.Fatalf("the repair whose commit sleeps answered after %s with code %q: %v; want PostgreSQL to end its transaction at its own bound with 25P04, before the client's %s deadline",
			elapsed, code, err, statementDeadline)
	}
	requireBoundWarning(t, records, "coverage")
	after, readErr := repairStaleIssues.read(ctx, database.Pool, []any{issueKind}, coverageStatementRows, nil)
	if readErr != nil || !slices.Equal(after.keys, []string{"SLOWR-1"}) {
		t.Fatalf("after the repair ended at its bound the stale window = %+v, %v; want SLOWR-1 still stale", after, readErr)
	}
	t.Logf("the repair's transaction ended after %s with %v", elapsed, err)
}

// A change of rows holding no vector carries at most coverChangeKeys keys (changeEnd), whose texts
// it builds, and a row holding a vector is a change of its own, so its HNSW inserts, which no timer
// ends, have the whole transaction bound and no other text is built beside them.
func TestACoverageChangeCarriesAVectorRowAloneAndAtMostCoverChangeKeysKeys(t *testing.T) {
	t.Parallel()
	window := coverWindow{}
	for i := range coverageStatementRows {
		window.keys = append(window.keys, fmt.Sprintf("CAP-%04d", i))
		window.seen = append(window.seen, nil)
		window.vectors = append(window.vectors, i == 40)
	}
	var sizes []int
	for start := 0; start < len(window.keys); {
		end := window.changeEnd(start)
		if window.vectors[start] != (start == 40) || (start == 40 && end != 41) {
			t.Fatalf("a change from key %d ends at %d; want the row holding a vector, key 40, a change of its own", start, end)
		}
		sizes = append(sizes, end-start)
		start = end
	}
	if !slices.Equal(sizes[:3], []int{coverChangeKeys, 40 - coverChangeKeys, 1}) || slices.Max(sizes) != coverChangeKeys {
		t.Fatalf("a window of %d keys, key 40 holding a vector, changed in statements of %v keys; want at most %d keys each and key 40 alone",
			coverageStatementRows, sizes, coverChangeKeys)
	}
}

// A claim statement reads embeddings_pending from the batch's first pending row
// (claimEnd.pendingFrom), not from the index's head, where the entries of the rows the queue
// committed stay until a vacuum removes them. 3,000 rows staged due before the batch and then
// settled leave their entries below it, and a transaction open since before the settle keeps each
// from being marked dead, so a read from the head visits every page the versions they point to are
// on, about 70. The claim statement's read and lock of its rows (picked) touches fewer than 20
// pages, and the scan claims the batch's three rows.
func TestAClaimStatementReadsFromTheBatchsFirstRow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	mustExec(t, database.Pool, `insert into embeddings (kind, id, text_snapshot, content_hash, next_attempt_at)
		select 'comment_block', 'settled-' || lpad(n::text, 4, '0'), 'Settled text', 'settled',
		       '2020-01-01'::timestamptz + n * interval '1 millisecond'
		from generate_series(1, 3000) n`)
	live := seedCommitRows(t, database, "live-", 3)
	mustExec(t, database.Pool, `update embeddings set next_attempt_at = '2021-01-01'::timestamptz + make_interval(secs => right(id, 3)::int)
		where starts_with(id, 'live-')`)
	snapshot, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = snapshot.Rollback(ctx) }()
	mustExec(t, snapshot, `select 1`)
	mustExec(t, database.Pool, `update embeddings set embedded_hash = content_hash where starts_with(id, 'settled-')`)
	mustExec(t, database.Pool, `analyze embeddings`)
	deps := Deps{Store: database, Embedder: &fakeEmbedder{}}
	end, err := claimBound(ctx, deps, embed.BedrockMaxBatchTexts)
	if err != nil || end.pendingRows != len(live) || end.pendingFromKind != live[0].kind || end.pendingFromID != live[0].id {
		t.Fatalf("the batch = %+v, %v; want the three live rows, from %s", end, err, live[0].id)
	}
	explained, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var plan []byte
	err = explained.QueryRow(ctx, `explain (analyze, buffers, format json) `+claimStatement,
		claimArgs(deps, end.pendingRows, end, newClaimer())...).Scan(&plan)
	_ = explained.Rollback(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var parsed []struct {
		Plan map[string]any `json:"Plan"`
	}
	if err := json.Unmarshal(plan, &parsed); err != nil || len(parsed) != 1 {
		t.Fatalf("decode the claim's plan: %v", err)
	}
	var picked map[string]any
	var walk func(node map[string]any)
	walk = func(node map[string]any) {
		if node["Subplan Name"] == "CTE picked" {
			picked = node
		}
		children, _ := node["Plans"].([]any)
		for _, child := range children {
			if c, ok := child.(map[string]any); ok {
				walk(c)
			}
		}
	}
	walk(parsed[0].Plan)
	if picked == nil {
		t.Fatalf("the claim's plan has no CTE picked: %s", plan)
	}
	hit, _ := picked["Shared Hit Blocks"].(float64)
	read, _ := picked["Shared Read Blocks"].(float64)
	if hit+read >= 20 {
		t.Fatalf("the claim statement's read of its rows touched %.0f pages, want under 20: it read embeddings_pending from below the batch's first row", hit+read)
	}
	claimed, settled, err := claimUpTo(ctx, deps, end)
	if err != nil || settled != 0 || len(claimed) != len(live) {
		t.Fatalf("the scan = %d claimed, %d settled, %v; want the three live rows claimed", len(claimed), settled, err)
	}
	t.Logf("the claim statement's read of its rows touched %.0f pages", hit+read)
}

// seedPendingVectors stages count rows (seedCommitRows) that hold the vector of an earlier text and
// are pending at a new one, as embeddings_enqueue leaves a row whose text changed, due at due.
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

// No row is lost or claimed twice when claims skip held rows. A claim statement over four rows
// pauses as it reads the first of them, before its lock; meanwhile another process's scan claims
// the three rows no transaction holds and skips the third, which a holder holds. The paused
// statement then claims nothing: it locks the three the other scan claimed, whose claims its
// snapshot does not hold, and its insert of each claim finds the other scan's, and it skips the
// held one. Once the holder ends, a scan claims the held row, and each row was claimed once.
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
	mustExec(t, database.Pool, `create trigger record_claimed_row after insert or update on embeddings_claims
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
	if got.err != nil || len(got.claimed) != 0 || len(got.settled) != 0 || len(got.refused) != 0 {
		t.Fatalf("the paused claim = %+v, want nothing claimed, settled or refused", got)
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
		if err := database.Pool.QueryRow(ctx, `select embedded_hash is distinct from content_hash, embedding is not null, xmin::text
			from embeddings where kind = $1 and id = $2`, staged[0].kind, staged[0].id).
			Scan(&row.pending, &row.vector, &row.version); err != nil {
			t.Fatal(err)
		}
		claim, _ := claimOf(t, database, staged[0].kind, staged[0].id)
		row.claimed, row.attempts, row.until = claim.live, claim.attempts, claim.until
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
// claimed, settled and refused, each in key order, and its error.
type pausedClaim struct {
	claimed, settled, refused []string
	err                       error
}

// startPausedClaim sends one claim statement (claimStatement) over at most limit rows of any due
// time from the least key, on a connection of its own and with no statement_timeout, whose picked
// pauses as it reads the row pausedID, before it locks it: its test of that row's text calls
// pause_claim_read, which waits for an advisory lock the test holds. It returns once the statement
// waits there, so the test can change rows between the statement's read and its lock; letGo
// releases the statement, and answered gives what it answered. Every row picked reads is read from
// the statement's snapshot, whenever the pause ends. pausedID is the first row picked reads:
// PostgreSQL locks each row as picked reads it, so a pause on a later row finds earlier rows
// locked.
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
	sql := strings.Replace(claimStatement, nothingToEmbed("e.text_snapshot"), nothingToEmbed("pause_claim_read(e.text_snapshot, e.id)"), 1)
	done := make(chan pausedClaim, 1)
	go func() {
		var answer pausedClaim
		answer.err = func() error {
			rows, err := claiming.Pool.Query(ctx, sql, limit, claimWindow, configuredIdentity, newClaimer(),
				claimFarEnd, "", "", time.Time{}, "", "")
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var outcome, kind, id, text, hash string
				var attempts, failures int
				if err := rows.Scan(&outcome, &kind, &id, &text, &hash, &attempts, &failures); err != nil {
					return err
				}
				switch outcome {
				case claimClaimed:
					answer.claimed = append(answer.claimed, id)
				case claimSettled:
					answer.settled = append(answer.settled, id)
				default:
					answer.refused = append(answer.refused, id)
				}
			}
			return rows.Err()
		}()
		slices.Sort(answer.claimed)
		slices.Sort(answer.settled)
		slices.Sort(answer.refused)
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

// A claimer that crashes leaves its claims, which keep every other scan off its rows until they
// lapse (claimWindow): while they hold, another process's scan claims none of the rows; once they
// lapse, that scan claims every one of them, the rows holding the vector of an earlier text among
// them, and its commit writes them. The crashed claimer's late renewal and late retry, matched by
// its claimer, change none of the claims the other scan made.
func TestACrashedClaimersRowsComeBackOnceItsClaimsLapse(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedPendingVectors(t, database, "crashed-held-", 3, "2020-01-01")
	seedCommitRows(t, database, "crashed-plain-", 3)
	crashed := Deps{Store: storetest.SecondProcess(t, database), Embedder: &fakeEmbedder{}}
	abandoned, _, err := scanPending(ctx, crashed)
	if err != nil || len(abandoned) != 6 {
		t.Fatalf("the crashed claimer's claim = %d rows, %v; want the six", len(abandoned), err)
	}
	other := Deps{Store: database, Embedder: &fakeEmbedder{}}
	if early, _, err := scanPending(ctx, other); err != nil || len(early) != 0 {
		t.Fatalf("while the crashed claimer's claims hold, another scan claimed %v, %v; want none", early, err)
	}
	mustExec(t, database.Pool, `update embeddings_claims set claimed_until = now() - interval '1 second' where starts_with(id, 'crashed-')`)
	taken, _, err := scanPending(ctx, other)
	if err != nil || len(taken) != 6 {
		t.Fatalf("once the crashed claimer's claims lapsed another scan claimed %d rows, %v; want all six", len(taken), err)
	}
	claims := func() map[string]heldClaim {
		held := map[string]heldClaim{}
		for _, row := range taken {
			held[row.id], _ = claimOf(t, database, row.kind, row.id)
		}
		return held
	}
	before := claims()
	if err := extendClaim(ctx, crashed, abandoned); err != nil {
		t.Fatalf("the crashed claimer's late renewal: %v", err)
	}
	if retryRows(ctx, crashed, abandoned, false) {
		t.Fatal("the crashed claimer's late retry is blocked")
	}
	if after := claims(); !maps.Equal(after, before) {
		t.Errorf("the crashed claimer's late renewal and retry changed the other scan's claims from %v to %v, want them as they were", before, after)
	}
	if written, _, err := commitEmbeddings(ctx, other, taken, fakeVectors(len(taken)), nil); err != nil || written != 6 {
		t.Fatalf("the other scan's commit = %d written, %v; want the six", written, err)
	}
	if pending := pendingCount(t, database); pending != 0 {
		t.Errorf("%d rows are still pending after the other scan's commit, want none", pending)
	}
}

// stalePendingIssue seeds the issue key of project, gives the project its partition of
// meaning_vectors, and embeds the issue under deps' embedder, so its row holds a vector and the
// partition a copy of it; then it changes the issue's title with the issues table's triggers off and
// writes the new text through embeddings_enqueue, which leaves the row pending at the new text and
// holding the vector of the old one (a title write with its triggers on owes the issue instead and
// leaves the row as it was), and fills the coverage counts.
func stalePendingIssue(t *testing.T, database *store.Store, deps Deps, project, key string) {
	t.Helper()
	seedIssue(t, database, project, key, "The text its vector was made of")
	if err := database.EnsureMeaningVectorPartitions(context.Background()); err != nil {
		t.Fatal(err)
	}
	drain(t, deps)
	withTableTriggersOff(t, database, "issues", func(q querier) {
		mustExec(t, q, `update issues set title = 'A text no vector was made of' where key = $1`, key)
	})
	mustExec(t, database.Pool, `select embeddings_enqueue('issue', key, issue_embedding_text(title, issue_embedding_spec(key))) from issues where key = $1`, key)
	fillCounts(t, database)
	if copies := meaningCopies(t, database, key); copies != 1 {
		t.Fatalf("%s has %d meaning copies before it dies, want its one", key, copies)
	}
}

// meaningCopies is how many copies of the issue key's vector meaning_vectors holds, in any
// partition.
func meaningCopies(t *testing.T, database *store.Store, key string) int {
	t.Helper()
	var copies int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from meaning_vectors where kind = 'issue' and id = $1`, key).Scan(&copies); err != nil {
		t.Fatal(err)
	}
	return copies
}

// issueVector is what the issue's row of embeddings holds: whether it is dead, whether it holds a
// vector, whether that vector is of its current text, and its model, "" where it names none.
type issueVector struct {
	dead, holdsVector, atItsText bool
	model                        string
}

func issueVectorOf(t *testing.T, database *store.Store, key string) issueVector {
	t.Helper()
	var row issueVector
	if err := database.Pool.QueryRow(context.Background(), `
		select dead, embedding is not null, coalesce(embedded_hash = content_hash, false), coalesce(model, '')
		from embeddings where kind = 'issue' and id = $1`, key).Scan(&row.dead, &row.holdsVector, &row.atItsText, &row.model); err != nil {
		t.Fatal(err)
	}
	return row
}

// requireIssueCoverage fails t unless the coverage report for identity counts one issue, current of
// it current and failed of it failed.
func requireIssueCoverage(t *testing.T, database *store.Store, identity string, current, failed int64) {
	t.Helper()
	report, err := Coverage(context.Background(), database, identity)
	if err != nil {
		t.Fatalf("Coverage: %v", err)
	}
	if issues := report.Kinds.Issue; issues.Items != 1 || issues.Current != current || issues.Failed != failed {
		t.Errorf("issue coverage %+v, want 1 item, %d current, %d failed", issues, current, failed)
	}
}

// requireEveryHNSWIndexHoldsOnlyVectors fails t unless embeddings has HNSW indexes and each is
// partial on embedding is not null, so a row version that holds no vector enters none of them.
func requireEveryHNSWIndexHoldsOnlyVectors(t *testing.T, database *store.Store) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select c.relname, coalesce(pg_get_expr(i.indpred, i.indrelid), '')
		from pg_index i join pg_class c on c.oid = i.indexrelid join pg_am a on a.oid = c.relam
		where i.indrelid = 'public.embeddings'::regclass and a.amname = 'hnsw'`)
	if err != nil {
		t.Fatal(err)
	}
	predicates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([2]string, error) {
		var pair [2]string
		return pair, row.Scan(&pair[0], &pair[1])
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(predicates) == 0 {
		t.Fatal("embeddings has no HNSW index")
	}
	for _, index := range predicates {
		if !strings.Contains(index[1], "embedding IS NOT NULL") {
			t.Errorf("the HNSW index %s of embeddings holds rows where %q, want only rows with a vector", index[0], index[1])
		}
	}
}

// A row that dies while pending holds no vector but that of an earlier text, which ranks its item
// by a text it no longer has. The death clears it: the row ends dead with no vector and no model,
// and the death's one row version holds no vector, so it enters none of the HNSW indexes of
// embeddings, each of which holds only rows with a vector. The row's copy in meaning_vectors goes
// with its vector, its claim is deleted, and the coverage report counts the issue failed, as main's
// statement does.
func TestADyingRowLosesTheVectorOfAnEarlierTextAndEntersNoHNSWIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const key = "DVEC-1"
	deps := Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity)}
	stalePendingIssue(t, database, deps, "DVEC", key)
	dying, _, err := scanPending(ctx, deps)
	if err != nil || len(dying) != 1 || dying[0].id != key {
		t.Fatalf("scanPending = %v, %v; want %s", dying, err, key)
	}
	dying[0].confirmedFailures = retry.DeadLetterAttempts - 1
	recordQueueWrites(t, database)
	if retryRows(ctx, deps, dying, true) {
		t.Fatal("the death is blocked")
	}
	if row := issueVectorOf(t, database, key); !row.dead || row.holdsVector || row.model != "" {
		t.Fatalf("after its death %s is %+v, want dead with no vector and no model: its vector was of a text the issue no longer has", key, row)
	}
	var rows, vectors int
	if err := database.Pool.QueryRow(ctx, `select coalesce(sum(rows), 0), coalesce(sum(vectors), 0) from queue_writes`).Scan(&rows, &vectors); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || vectors != 0 {
		t.Errorf("the death wrote %d row versions, %d of them holding a vector; want its one row's, holding none", rows, vectors)
	}
	requireEveryHNSWIndexHoldsOnlyVectors(t, database)
	if copies := meaningCopies(t, database, key); copies != 0 {
		t.Errorf("after its death %s has %d meaning copies, want none", key, copies)
	}
	var claims int
	if err := database.Pool.QueryRow(ctx, `select count(*) from embeddings_claims where kind = 'issue' and id = $1`, key).Scan(&claims); err != nil || claims != 0 {
		t.Errorf("after its death %s has %d claims (%v), want none", key, claims, err)
	}
	requireIssueCoverage(t, database, configuredIdentity, 0, 1)
	requireMainsAnswer(t, database, "after the death")
}

// A claim that lapses while its batch runs lets another scan claim the row and embed it at its
// text. A death its first claimer decides after that finds the row no longer pending and writes
// nothing to it: the row keeps its version, so no update inserts its vector into an HNSW index
// again, and it stays alive with the vector of its current text and its meaning copy, which the
// coverage report counts current.
func TestADeathOfARowAnotherClaimEmbeddedAtItsTextWritesNothing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const key = "DSAM-1"
	deps := Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity)}
	stalePendingIssue(t, database, deps, "DSAM", key)
	dying, _, err := scanPending(ctx, deps)
	if err != nil || len(dying) != 1 || dying[0].id != key {
		t.Fatalf("scanPending = %v, %v; want %s", dying, err, key)
	}
	mustExec(t, database.Pool, `update embeddings_claims set claimed_until = now() - interval '1 second' where kind = 'issue' and id = $1`, key)
	other := Deps{Store: storetest.SecondProcess(t, database), Embedder: newPlaceEmbedder(configuredIdentity)}
	taken, _, err := scanPending(ctx, other)
	if err != nil || len(taken) != 1 {
		t.Fatalf("once the first claim lapsed another scan claimed %v, %v; want %s", taken, err, key)
	}
	if written, _, err := commitEmbeddings(ctx, other, taken, fakeVectors(1), nil); err != nil || written != 1 {
		t.Fatalf("the other scan's commit = %d written, %v; want %s", written, err, key)
	}
	before := rowVersions(t, database, key)
	recordQueueWrites(t, database)
	dying[0].confirmedFailures = retry.DeadLetterAttempts - 1
	if retryRows(ctx, deps, dying, true) {
		t.Fatal("the death is blocked")
	}
	requireNoRowOfEmbeddingsWritten(t, database, "the death of a row another claim embedded at its text", key, before)
	if row := issueVectorOf(t, database, key); row.dead || !row.holdsVector || !row.atItsText || row.model != configuredIdentity {
		t.Errorf("after the death %s is %+v, want alive with the vector of its text under %s", key, row, configuredIdentity)
	}
	if copies := meaningCopies(t, database, key); copies != 1 {
		t.Errorf("after the death %s has %d meaning copies, want its one", key, copies)
	}
	requireIssueCoverage(t, database, configuredIdentity, 1, 0)
}

// planBuffers runs sql under EXPLAIN (ANALYZE, BUFFERS) in a transaction it rolls back and answers
// the pages, shared hits and reads, the node named node touched, or where node is "" the most any
// node of the plan touched, and the plan, which a failure names.
func planBuffers(t *testing.T, database *store.Store, node, sql string, args ...any) (float64, string) {
	t.Helper()
	ctx := context.Background()
	explained, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = explained.Rollback(ctx) }()
	var plan []byte
	if err := explained.QueryRow(ctx, `explain (analyze, buffers, format json) `+sql, args...).Scan(&plan); err != nil {
		t.Fatal(err)
	}
	var parsed []struct {
		Plan map[string]any `json:"Plan"`
	}
	if err := json.Unmarshal(plan, &parsed); err != nil || len(parsed) != 1 {
		t.Fatalf("decode the plan: %v", err)
	}
	pages := func(n map[string]any) float64 {
		hit, _ := n["Shared Hit Blocks"].(float64)
		read, _ := n["Shared Read Blocks"].(float64)
		return hit + read
	}
	var found map[string]any
	most := 0.0
	var walk func(map[string]any)
	walk = func(n map[string]any) {
		if node != "" && n["Subplan Name"] == node {
			found = n
		}
		most = max(most, pages(n))
		children, _ := n["Plans"].([]any)
		for _, child := range children {
			if c, ok := child.(map[string]any); ok {
				walk(c)
			}
		}
	}
	walk(parsed[0].Plan)
	if node == "" {
		return most, string(plan)
	}
	if found == nil {
		t.Fatalf("the plan has no %s: %s", node, plan)
	}
	return pages(found), string(plan)
}

// moveHead runs two batch reads (claimBound): the first stores the oldest start of the open
// transactions that can write embeddings (claimBoundStatement's writers_since), and the second
// moves the pending head no further than it.
func moveHead(t *testing.T, deps Deps) {
	t.Helper()
	for range 2 {
		if _, err := claimBound(context.Background(), deps, embed.BedrockMaxBatchTexts); err != nil {
			t.Fatal(err)
		}
	}
}

// pendingHead is the moment embeddings_pending_head holds (pendingHeadBound).
func pendingHead(t *testing.T, database *store.Store) time.Time {
	t.Helper()
	var head time.Time
	if err := database.Pool.QueryRow(context.Background(), `select next_attempt_at from embeddings_pending_head`).Scan(&head); err != nil {
		t.Fatal(err)
	}
	return head
}

// The queue's batch read and its due read start at the pending head (pendingHeadBound), not at
// embeddings_pending's head, where the entries of the rows the queue embedded stay until a vacuum
// removes them. 3,000 rows staged due before three live ones and then settled leave their entries
// below them, and a transaction open since before the settle keeps each from being marked dead, so
// a walk from the index's head visits every page the versions they point to are on, about 70. Both
// tables are analyzed, as autovacuum keeps them where claims come and go each pass: a never
// analyzed embeddings_claims, estimated at ten pages, makes the planner drive the due read's claims
// from a scan of the whole of this small embeddings. The first two batch reads walk the settled
// entries, from the head the migration left at -infinity, and the second moves the head to the
// first live row less pendingHeadSlack (moveHead). Then the batch read's pending rows, and the
// whole due read, touch fewer than 20 pages, and the batch is the three live rows.
func TestTheQueuesReadsStartAtThePendingHead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	mustExec(t, database.Pool, `insert into embeddings (kind, id, text_snapshot, content_hash, next_attempt_at)
		select 'comment_block', 'settled-' || lpad(n::text, 4, '0'), 'Settled text', 'settled',
		       '2020-01-01'::timestamptz + n * interval '1 millisecond'
		from generate_series(1, 3000) n`)
	live := seedCommitRows(t, database, "live-", 3)
	mustExec(t, database.Pool, `update embeddings set next_attempt_at = '2021-01-01'::timestamptz + make_interval(secs => right(id, 3)::int)
		where starts_with(id, 'live-')`)
	snapshot, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = snapshot.Rollback(ctx) }()
	mustExec(t, snapshot, `select 1`)
	mustExec(t, database.Pool, `update embeddings set embedded_hash = content_hash where starts_with(id, 'settled-')`)
	mustExec(t, database.Pool, `analyze embeddings, embeddings_claims`)
	deps := Deps{Store: database, Embedder: &fakeEmbedder{}}
	moveHead(t, deps)
	if head, want := pendingHead(t, database), time.Date(2021, time.January, 1, 0, 0, 1, 0, time.UTC).Add(-pendingHeadSlack); !head.Equal(want) {
		t.Fatalf("after two batch reads the pending head is %v, want %v: the first live row less pendingHeadSlack", head, want)
	}
	if pages, plan := planBuffers(t, database, "CTE pending", claimBoundStatement, embed.BedrockMaxBatchTexts, pendingHeadSlack); pages >= 20 {
		t.Fatalf("the batch read's pending rows touched %.0f pages, want under 20: it read embeddings_pending from below the pending head: %s", pages, plan)
	}
	if pages, plan := planBuffers(t, database, "", nextPendingDue); pages >= 20 {
		t.Fatalf("the due read touched %.0f pages, want under 20: it read embeddings_pending from below the pending head: %s", pages, plan)
	}
	end, err := claimBound(ctx, deps, embed.BedrockMaxBatchTexts)
	if err != nil || end.pendingRows != len(live) || end.pendingFromID != live[0].id {
		t.Fatalf("the batch = %+v, %v; want the three live rows, from %s", end, err, live[0].id)
	}
}

// A row a retry holds keeps its next_attempt_at, below the rows staged after it, and the pending
// head stays at or below it while its claim holds it: once the rows after it are embedded and two
// batch reads have moved the head, the head is still at or below the held row, and once its retry
// falls due the next scan claims it.
func TestARowARetryHoldsIsClaimedPastAMovedPendingHead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	deps := Deps{Store: database, Embedder: &fakeEmbedder{}}
	seedCommitRows(t, database, "held-", 1)
	mustExec(t, database.Pool, `update embeddings set next_attempt_at = '2020-01-01' where starts_with(id, 'held-')`)
	held, _, err := scanPending(ctx, deps)
	if err != nil || len(held) != 1 {
		t.Fatalf("scanPending = %v, %v; want the held row", held, err)
	}
	if retryRows(ctx, deps, held, false) {
		t.Fatal("the held row's retry is blocked")
	}
	seedCommitRows(t, database, "later-", 3)
	mustExec(t, database.Pool, `update embeddings set next_attempt_at = '2021-01-01'::timestamptz + make_interval(secs => right(id, 3)::int)
		where starts_with(id, 'later-')`)
	later, _, err := scanPending(ctx, deps)
	if err != nil || len(later) != 3 {
		t.Fatalf("scanPending beside the retry = %v, %v; want the three later rows", later, err)
	}
	if written, _, err := commitEmbeddings(ctx, deps, later, fakeVectors(len(later)), nil); err != nil || written != len(later) {
		t.Fatalf("the later rows' commit = %d written, %v", written, err)
	}
	moveHead(t, deps)
	if head := pendingHead(t, database); head.After(time.Date(2020, time.January, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("with the held row's retry holding it, a batch read moved the pending head to %v, past the held row's next_attempt_at", head)
	}
	mustExec(t, database.Pool, `update embeddings_claims set claimed_until = now() - interval '1 second' where starts_with(id, 'held-')`)
	again, _, err := scanPending(ctx, deps)
	if err != nil || len(again) != 1 || again[0].id != held[0].id {
		t.Fatalf("once its retry fell due the scan claimed %v, %v; want the held row", again, err)
	}
}

// A transaction open as a batch read moves the pending head holds the head at its start less
// pendingHeadSlack, though every pending row the read sees lies later: a pending row it writes
// after the read, stamped with its own now(), lies past the head, and the next scan claims it.
func TestARowAWriteInFlightWritesIsClaimedPastAMovedPendingHead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	deps := Deps{Store: database, Embedder: &fakeEmbedder{}}
	writer, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(ctx) }()
	var started time.Time
	if err := writer.QueryRow(ctx, `select now()`).Scan(&started); err != nil {
		t.Fatal(err)
	}
	seedCommitRows(t, database, "later-", 3)
	moveHead(t, deps)
	if head := pendingHead(t, database); head.After(started.Add(-pendingHeadSlack)) {
		t.Fatalf("with a transaction open since %v the batch read moved the pending head to %v, past its start less pendingHeadSlack", started, head)
	}
	mustExec(t, writer, `insert into embeddings (kind, id, text_snapshot, content_hash) values ('comment_block', 'inflight-1', 'Text in flight', 'in-flight')`)
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	claimed, _, err := scanPending(ctx, deps)
	if err != nil || !slices.ContainsFunc(claimed, func(row pendingRow) bool { return row.id == "inflight-1" }) {
		t.Fatalf("the scan after the write in flight committed claimed %v, %v; want inflight-1 among them", claimed, err)
	}
}

// queueLogin is a store on database's own database that logs in as a login of the test's own, no
// superuser and no member of pg_read_all_stats, granted what the batch read (claimBound) reads and
// writes, so that in pg_stat_activity it reads the transaction starts of its own sessions alone.
// The login and its grants are dropped when the test ends.
func queueLogin(t *testing.T, database *store.Store) *store.Store {
	t.Helper()
	var suffix [6]byte
	_, _ = rand.Read(suffix[:])
	role := "queue_login_" + hex.EncodeToString(suffix[:])
	password := hex.EncodeToString(suffix[:]) + "-pw"
	mustExec(t, database.Pool, `create role `+role+` login password '`+password+`'`)
	mustExec(t, database.Pool, `grant select, update on embeddings, embeddings_issue_owed, embeddings_pending_head to `+role)
	mustExec(t, database.Pool, `grant select on embeddings_claims to `+role)
	config := database.Pool.Config()
	config.ConnConfig.User = role
	config.ConnConfig.Password = password
	opened, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		opened.Close()
		if _, err := database.Pool.Exec(context.Background(), `drop owned by `+role); err != nil {
			t.Errorf("drop the grants of %s: %v", role, err)
		}
		if _, err := database.Pool.Exec(context.Background(), `drop role `+role); err != nil {
			t.Errorf("drop role %s: %v", role, err)
		}
	})
	queue := &store.Store{Pool: store.NewPool(opened)}
	var superuser, stats bool
	if err := queue.Pool.QueryRow(context.Background(),
		`select rolsuper, pg_has_role(current_user, 'pg_read_all_stats', 'member') from pg_roles where rolname = current_user`).Scan(&superuser, &stats); err != nil || superuser || stats {
		t.Fatalf("role %s: superuser %t, pg_read_all_stats %t, %v; want neither", role, superuser, stats, err)
	}
	return queue
}

// A row that a transaction of another login writes is embedded once it commits, however long that
// transaction ran, though the queue's login cannot read its start. The queue's login, no member of
// pg_read_all_stats, finds the other login's session in a transaction with no start it can read, so
// its batch reads store no writers_since and leave the pending head where it is, though every row
// they see was written more than pendingHeadSlack after the transaction began. The row the
// transaction then commits, stamped with that start, lies past the head, and a drain embeds it.
func TestARowAHiddenTransactionWritesIsEmbeddedPastAMovedPendingHead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writer, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(ctx) }()
	var started time.Time
	if err := writer.QueryRow(ctx, `select now()`).Scan(&started); err != nil {
		t.Fatal(err)
	}
	testwait.Span(t, 2*pendingHeadSlack, "the later rows must be written more than pendingHeadSlack after the hidden transaction began, which only the clock measures")
	mustExec(t, database.Pool, `insert into embeddings (kind, id, text_snapshot, content_hash)
		select 'comment_block', 'comment/later-' || n || '#b1', 'A later text ' || n, 'later-' || n from generate_series(1, 3) n`)
	moveHead(t, Deps{Store: queueLogin(t, database), Embedder: &fakeEmbedder{}})
	mustExec(t, writer, `insert into embeddings (kind, id, text_snapshot, content_hash)
		values ('comment_block', 'comment/hidden#b1', 'The text of a long transaction', 'hidden')`)
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	drain(t, Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity)})
	var embedded bool
	var head string
	if err := database.Pool.QueryRow(ctx, `select e.embedded_hash is not distinct from e.content_hash, h.next_attempt_at::text
		from embeddings e, embeddings_pending_head h where e.kind = 'comment_block' and e.id = 'comment/hidden#b1'`).Scan(&embedded, &head); err != nil {
		t.Fatal(err)
	}
	if !embedded {
		t.Fatalf("the row a transaction open since %v committed is not embedded after a drain: the pending head is %s, past its next_attempt_at", started, head)
	}
}

// A batch read moves the pending head no further than writers_since, the oldest start of a writer
// that the batch read before it found, read after that read's snapshot and so before its own: a
// writer that commits between a read's snapshot and its look at pg_stat_activity is in neither, and
// only the look before the snapshot holds the head behind it. A writer opens, a batch read finds
// it, and it ends; the next batch read, which finds no writer open, moves the head no further than
// the writer's start less pendingHeadSlack.
func TestABatchReadMovesTheHeadNoFurtherThanTheWritersTheReadBeforeItFound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	deps := Deps{Store: database, Embedder: &fakeEmbedder{}}
	writer, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(ctx) }()
	var started time.Time
	if err := writer.QueryRow(ctx, `select now()`).Scan(&started); err != nil {
		t.Fatal(err)
	}
	testwait.Span(t, 2*pendingHeadSlack, "the later rows must be written more than pendingHeadSlack after the hidden transaction began, which only the clock measures")
	mustExec(t, database.Pool, `insert into embeddings (kind, id, text_snapshot, content_hash)
		select 'comment_block', 'comment/later-' || n || '#b1', 'A later text ' || n, 'later-' || n from generate_series(1, 3) n`)
	if _, err := claimBound(ctx, deps, embed.BedrockMaxBatchTexts); err != nil {
		t.Fatal(err)
	}
	if err := writer.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := claimBound(ctx, deps, embed.BedrockMaxBatchTexts); err != nil {
		t.Fatal(err)
	}
	if head := pendingHead(t, database); head.After(started.Add(-pendingHeadSlack)) {
		t.Fatalf("after a batch read found a writer open since %v, the next batch read moved the pending head to %v, past its start less pendingHeadSlack", started, head)
	}
}

// A write under the server's bound (runBounded) sets its 1 ms lock_timeout before its statement is
// parsed (runBoundTransaction). While a migration holds embeddings in access exclusive mode, a
// write the pool's connection has never prepared is refused (errLockRefused) far under a second,
// not after waiting at its parse until the client's statementDeadline.
func TestABoundWriteIsRefusedAtItsStatementsParse(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `lock table embeddings in access exclusive mode`); err != nil {
		t.Fatalf("hold embeddings: %v", err)
	}
	started := time.Now()
	err = runBounded(ctx, database.Pool, execResult, fmt.Sprintf(`update embeddings set content_hash = content_hash where false /* fresh %d */`, started.UnixNano()))
	if took := time.Since(started); took >= store.SessionLockTry/4 {
		t.Errorf("the write took %s beside the table's holder, want far under its %s deadline: it waited at its statement's parse outside its bound", took, statementDeadline)
	}
	if !errors.Is(err, errLockRefused) {
		t.Errorf("the write beside the table's holder answered %v, want errLockRefused", err)
	}
}
