package embedqueue

import (
	"context"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// recordQueueWrites records the rows each UPDATE actually wrote, not just its input arrays.
// Each log row shares the UPDATE's transaction, so distinct xids prove separate transactions.
func recordQueueWrites(t *testing.T, database *store.Store) {
	t.Helper()
	mustExec(t, database.Pool, `create table queue_writes (xid xid8, rows integer, inserts integer)`)
	mustExec(t, database.Pool, `create function record_queue_write() returns trigger language plpgsql as $$
		begin
			insert into queue_writes
			select pg_current_xact_id(), count(*), coalesce(sum(case when embedding is null then 0
				when kind in ('issue', 'ask_part', 'message_block') then 2 else 1 end), 0)
			from written;
			return null;
		end $$`)
	mustExec(t, database.Pool, `create trigger record_queue_write after update on embeddings
		referencing new table as written for each statement execute function record_queue_write()`)
}

func requireBoundedQueueWrites(t *testing.T, database *store.Store, wantRows int) int {
	t.Helper()
	var statements, transactions, rows, largest int
	if err := database.Pool.QueryRow(context.Background(), `select count(*), count(distinct xid),
		coalesce(sum(rows), 0), coalesce(max(inserts), 0) from queue_writes`).Scan(&statements, &transactions, &rows, &largest); err != nil {
		t.Fatal(err)
	}
	if statements == 0 || transactions != statements || rows != wantRows || largest > statementInserts {
		t.Fatalf("queue writes: %d statements in %d transactions, %d rows, at most %d HNSW inserts; want separate transactions, %d rows, at most %d inserts",
			statements, transactions, rows, largest, wantRows, statementInserts)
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
// makes the next renewal due without a wall-clock wait or a timer racing the database.
type commitClock struct{ after func() }

func (*commitClock) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (c *commitClock) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {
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
