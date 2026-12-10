package docs

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// windowCommitTrace reads committed row versions through a separate, untraced pool. A changed
// xmin on a row retaining a vector is an HNSW insert into each index holding its kind. Recording
// at every commit catches a writer that sends several bounded statements in one transaction.
// Hooks run with no transaction held, so races are ordered by commits, not by sleeps.
type windowCommitTrace struct {
	t         *testing.T
	database  *store.Store
	kind      string
	owner     string
	mu        sync.Mutex
	writing   map[uint32]bool
	before    map[string]string
	inserts   []int
	prepared  func()
	committed func(int)
}

type windowTraceEnd struct {
	commit, prepared, ended bool
}

func (r *windowCommitTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	pid := conn.PgConn().PID()
	sql := strings.TrimSpace(strings.ToLower(data.SQL))
	if strings.HasPrefix(sql, "begin") {
		r.writing[pid] = false
	}
	if strings.Contains(sql, "select embeddings_enqueue_window(") {
		r.writing[pid] = true
	}
	_, inTransaction := r.writing[pid]
	return context.WithValue(ctx, windowTraceEnd{}, windowTraceEnd{
		ended:    sql == "commit" || sql == "rollback",
		commit:   sql == "commit" && r.writing[pid],
		prepared: !inTransaction && strings.Contains(sql, "select w.position"),
	})
}

func (r *windowCommitTrace) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	end, _ := ctx.Value(windowTraceEnd{}).(windowTraceEnd)
	if data.Err != nil {
		return
	}
	r.mu.Lock()
	var prepared func()
	if end.prepared {
		prepared, r.prepared = r.prepared, nil
	}
	if end.ended {
		delete(r.writing, conn.PgConn().PID())
	}
	r.mu.Unlock()
	if prepared != nil {
		prepared()
	}
	if !end.commit {
		return
	}
	after := embeddedWindowVersions(r.t, r.database, r.kind, r.owner)
	inserts := 0
	for id, xmin := range after {
		if r.before[id] != xmin {
			inserts += refs.WindowHNSWInserts(r.kind)
		}
	}
	r.before = after
	r.inserts = append(r.inserts, inserts)
	if r.committed != nil {
		r.committed(len(r.inserts))
	}
}

func embeddedWindowVersions(t *testing.T, database *store.Store, kind, owner string) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select id, xmin::text from embeddings where kind = $1 and split_part(id, '#', 1) = $2 and embedding is not null
	`, kind, owner)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	versions := map[string]string{}
	for rows.Next() {
		var id, xmin string
		if err := rows.Scan(&id, &xmin); err != nil {
			t.Fatal(err)
		}
		versions[id] = xmin
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return versions
}

func traceWindowCommits(t *testing.T, database *store.Store, kind, owner string) (*Service, *windowCommitTrace) {
	t.Helper()
	trace := &windowCommitTrace{t: t, database: database, kind: kind, owner: owner,
		writing: map[uint32]bool{}, before: embeddedWindowVersions(t, database, kind, owner)}
	return blockIndexProcess(t, storetest.TracedStore(t, database, trace), ""), trace
}

func (r *windowCommitTrace) requireBounded(t *testing.T, total int) {
	t.Helper()
	got := 0
	for i, inserts := range r.inserts {
		if inserts > refs.WindowStatementInserts {
			t.Errorf("transaction %d made %d HNSW inserts, want at most %d: %v", i+1, inserts, refs.WindowStatementInserts, r.inserts)
		}
		got += inserts
	}
	if got != total {
		t.Errorf("transactions made %d HNSW inserts, want %d: %v", got, total, r.inserts)
	}
}

func embedWindowRows(t *testing.T, database *store.Store, kind, owner string) {
	t.Helper()
	vector := "[" + strings.Repeat("0,", 1535) + "1]"
	if _, err := database.Pool.Exec(context.Background(), `
		update embeddings set embedding = $3::vector, embedded_hash = content_hash, model = 'window-test',
		    embedded_at = now(), attempt_count = 3, confirmed_failures = 2, dead = true, dead_model = 'window-test'
		where kind = $1 and split_part(id, '#', 1) = $2
	`, kind, owner, vector); err != nil {
		t.Fatal(err)
	}
}

// windowResult includes every embeddings field except the times enqueue sets to now() and a
// new row's created_at, and includes the final stamp and owedness. Reset times are checked below.
type windowResult struct {
	rows  []string
	stamp string
	owed  bool
}

func readWindowResult(t *testing.T, q store.Queryer, kind, owner, stateTable, stateKey, id string) windowResult {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		select (to_jsonb(e) - array['pending_since', 'next_attempt_at', 'created_at'])::text from embeddings e
		where kind = $1 and split_part(id, '#', 1) = $2 order by id
	`, kind, owner)
	if err != nil {
		t.Fatal(err)
	}
	result := windowResult{}
	result.rows, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if err := q.QueryRow(context.Background(), `
		select coalesce((select block_state from embedding_window_states where kind = $1 and owner_key = $2), ''),
		       (select windows_owed_at is not null from `+stateTable+` where `+stateKey+` = $3::uuid)
	`, kind, owner, id).Scan(&result.stamp, &result.owed); err != nil {
		t.Fatal(err)
	}
	return result
}

func requireWindowRetryTimes(t *testing.T, database *store.Store, kind, owner string, started time.Time) {
	t.Helper()
	var old int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from embeddings
		where kind = $1 and split_part(id, '#', 1) = $2 and embedded_hash is distinct from content_hash
		  and (pending_since < $3 or next_attempt_at < $3)`, kind, owner, started).Scan(&old); err != nil || old != 0 {
		t.Errorf("%d rewritten windows kept an old pending or retry time (%v), want none", old, err)
	}
}

func indexWithoutWindows(t *testing.T, service *Service) {
	t.Helper()
	last := "ffffffff-ffff-ffff-ffff-ffffffffffff"
	_, err := service.ReconcileBlockIndex(context.Background(), BlockIndexCursors{
		Windows: map[string]string{"document": last, "comment": last, "message": last, "ask": last},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
}

func windowSections(n int, word string) string {
	var text strings.Builder
	for i := range n {
		fmt.Fprintf(&text, "# Section %d\n\n%s paragraph %d.\n\n", i, word, i)
	}
	return text.String()
}

// changedWindowDocument leaves twelve indexed windows, eleven changed and one new, beside a
// thirteenth obsolete embedded window. The last statement must insert, drop and stamp too.
func changedWindowDocument(t *testing.T) (*store.Store, *Service, string) {
	t.Helper()
	database, service := blockIndexService(t)
	document := createOwedDocument(t, database, service, "CORE-1", "", "windows", windowSections(12, "Before"), "")
	settle(t, database, document)
	reconcileBlockIndex(t, service, "")
	embedWindowRows(t, database, refs.DocumentWindowKind, document)
	next := windowSections(11, "After") + "# New section\n\nA new window.\n"
	if _, err := joinedReplaceText(service, document, next, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatal(err)
	}
	markdown, _, err := service.TextWithBlocks(context.Background(), document)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 2, $2, '[{"kind":"user","id":"alice"}]')
	`, document, markdown); err != nil {
		t.Fatal(err)
	}
	settle(t, database, document)
	indexWithoutWindows(t, service)
	return database, service, document
}

func singleDocumentWindowResult(t *testing.T, database *store.Store, service *Service, id string) windowResult {
	t.Helper()
	ctx := context.Background()
	markdown, blocks, err := service.TextWithBlocks(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, _, err := lockArtifactOwner(ctx, tx, id); err != nil {
		t.Fatal(err)
	}
	if err := refs.WriteDocumentWindows(ctx, tx, id, markdown, blocks); err != nil {
		t.Fatal(err)
	}
	return readWindowResult(t, tx, refs.DocumentWindowKind, id, "document_block_versions", "artifact_id", id)
}

func TestAWindowWriteOfManyChangedEmbeddedWindowsCommitsInBoundedTransactions(t *testing.T) {
	t.Parallel()
	database, original, id := changedWindowDocument(t)
	want := singleDocumentWindowResult(t, database, original, id)
	service, trace := traceWindowCommits(t, database, refs.DocumentWindowKind, id)
	budget := windowPrewriteBudget{left: windowPrewriteChunksPerTick}
	started := time.Now()
	written, err := service.windowDocument(context.Background(), id, &budget)
	if err != nil || !written {
		t.Fatalf("windowDocument = %t, %v", written, err)
	}
	got := readWindowResult(t, database.Pool, refs.DocumentWindowKind, id, "document_block_versions", "artifact_id", id)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("split write = %+v, single statement = %+v", got, want)
	}
	trace.requireBounded(t, 11)
	if len(trace.inserts) != 7 {
		t.Errorf("window transactions = %v, want six prewrites and the last statement", trace.inserts)
	}
	requireWindowRetryTimes(t, database, refs.DocumentWindowKind, id, started)
}

func landWindowVersion(t *testing.T, database *store.Store, id string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 3, '# A newer version', '[{"kind":"user","id":"alice"}]')
	`, id); err != nil {
		t.Fatal(err)
	}
}

func TestAWindowWriteStopsWhenAVersionLandsBetweenChunks(t *testing.T) {
	t.Parallel()
	for _, when := range []string{"before the first chunk", "between chunks"} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			database, _, id := changedWindowDocument(t)
			service, trace := traceWindowCommits(t, database, refs.DocumentWindowKind, id)
			before := readWindowResult(t, database.Pool, refs.DocumentWindowKind, id, "document_block_versions", "artifact_id", id)
			wantInserts := 0
			if when == "before the first chunk" {
				trace.prepared = func() { landWindowVersion(t, database, id) }
			} else {
				wantInserts = 2
				trace.committed = func(n int) {
					if n == 1 {
						landWindowVersion(t, database, id)
					}
				}
			}
			budget := windowPrewriteBudget{left: windowPrewriteChunksPerTick}
			written, err := service.windowDocument(context.Background(), id, &budget)
			if err != nil || written {
				t.Fatalf("windowDocument after version landed = %t, %v; want false, nil", written, err)
			}
			trace.requireBounded(t, wantInserts)
			after := readWindowResult(t, database.Pool, refs.DocumentWindowKind, id, "document_block_versions", "artifact_id", id)
			if !after.owed || after.stamp != before.stamp || len(after.rows) != len(before.rows) {
				t.Errorf("stopped write changed the stamp, cleared the debt or dropped windows: before=%+v after=%+v", before, after)
			}
		})
	}
}

func TestAWindowWriteWritesNoWindowForADocumentRemovedBetweenChunks(t *testing.T) {
	t.Parallel()
	database, _, id := changedWindowDocument(t)
	service, trace := traceWindowCommits(t, database, refs.DocumentWindowKind, id)
	var atRemoval map[string]string
	trace.committed = func(n int) {
		if n != 1 {
			return
		}
		ctx := context.Background()
		for _, table := range []string{"doc_snapshots", "doc_updates", "doc_checkpoints", "artifact_versions", "events"} {
			if _, err := database.Pool.Exec(ctx, "delete from "+table+" where artifact_id = $1", id); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := database.Pool.Exec(ctx, `delete from artifacts where id = $1`, id); err != nil {
			t.Fatal(err)
		}
		atRemoval = windowTextsOf(t, database, refs.DocumentWindowKind, id)
	}
	budget := windowPrewriteBudget{left: windowPrewriteChunksPerTick}
	written, err := service.windowDocument(context.Background(), id, &budget)
	if err != nil || written {
		t.Fatalf("windowDocument after removal = %t, %v; want false, nil", written, err)
	}
	if atRemoval == nil {
		t.Fatal("no chunk committed before the removal")
	}
	if got := windowTextsOf(t, database, refs.DocumentWindowKind, id); !reflect.DeepEqual(got, atRemoval) {
		t.Errorf("windows changed after removal: %v -> %v", atRemoval, got)
	}
	trace.requireBounded(t, 2)
}

func TestAHugeWindowWriteResumesAfterTheTicksChunkBudget(t *testing.T) {
	t.Parallel()
	database, _, id := changedWindowDocument(t)
	service, trace := traceWindowCommits(t, database, refs.DocumentWindowKind, id)
	budget := windowPrewriteBudget{left: 1}
	if written, err := service.windowDocument(context.Background(), id, &budget); err != nil || written || !budget.cut {
		t.Fatalf("capped windowDocument = %t, %v, cut=%t; want false, nil, true", written, err, budget.cut)
	}
	result := readWindowResult(t, database.Pool, refs.DocumentWindowKind, id, "document_block_versions", "artifact_id", id)
	if !result.owed || result.stamp != "1" {
		t.Fatalf("capped write settled its state: %+v", result)
	}
	budget = windowPrewriteBudget{left: windowPrewriteChunksPerTick}
	if written, err := service.windowDocument(context.Background(), id, &budget); err != nil || !written {
		t.Fatalf("resumed windowDocument = %t, %v", written, err)
	}
	trace.requireBounded(t, 11)
}

func itemWindowParagraphs(word string) string {
	var body strings.Builder
	for i := range 7 {
		fmt.Fprintf(&body, "%s paragraph %d %s.\n\n", word, i, strings.Repeat("a word ", 100))
	}
	return body.String()
}

func changedWindowItem(t *testing.T, kind refs.ItemKind) (*store.Store, *Service, string) {
	t.Helper()
	database, service := blockIndexService(t)
	table, _, err := kind.ItemTable()
	if err != nil {
		t.Fatal(err)
	}
	var id string
	if err := database.Pool.QueryRow(context.Background(), `insert into `+table+` (issue_key, author, body)
		values ('CORE-1', '{"kind":"user","id":"alice"}', $1) returning id::text`, itemWindowParagraphs("Before")).Scan(&id); err != nil {
		t.Fatal(err)
	}
	reconcileBlockIndex(t, service, "")
	embedWindowRows(t, database, kind.WindowKind(), kind.WindowOwnerKey(id))
	// A context edit changes every window but keeps every block id, including messages', whose
	// paragraph edits allocate new ids instead of keeping revision history.
	if _, err := database.Pool.Exec(context.Background(), `update issues set title = 'A new window context' where key = 'CORE-1'`); err != nil {
		t.Fatal(err)
	}
	_, stateKey, _ := kind.ItemTable()
	state := string(kind) + "_block_state"
	if _, err := database.Pool.Exec(context.Background(), `update `+state+` set windows_owed_at = now() where `+stateKey+` = $1`, id); err != nil {
		t.Fatal(err)
	}
	return database, service, id
}

func TestAnItemWindowWriteOfManyChangedEmbeddedWindowsCommitsInBoundedTransactions(t *testing.T) {
	t.Parallel()
	for _, kind := range []refs.ItemKind{refs.ItemComment, refs.ItemMessage} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			database, _, id := changedWindowItem(t, kind)
			ctx := context.Background()
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if written, err := refs.WriteItemWindows(ctx, tx, kind, id); err != nil || !written {
				t.Fatalf("single-statement item write = %t, %v", written, err)
			}
			_, stateKey, _ := kind.ItemTable()
			state := string(kind) + "_block_state"
			want := readWindowResult(t, tx, kind.WindowKind(), kind.WindowOwnerKey(id), state, stateKey, id)
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			service, trace := traceWindowCommits(t, database, kind.WindowKind(), kind.WindowOwnerKey(id))
			budget := windowPrewriteBudget{left: windowPrewriteChunksPerTick}
			started := time.Now()
			if written, err := service.windowItem(ctx, kind, id, &budget); err != nil || !written {
				t.Fatalf("windowItem = %t, %v", written, err)
			}
			got := readWindowResult(t, database.Pool, kind.WindowKind(), kind.WindowOwnerKey(id), state, stateKey, id)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("split item write = %+v, single statement = %+v", got, want)
			}
			trace.requireBounded(t, 7*refs.WindowHNSWInserts(kind.WindowKind()))
			if len(trace.inserts) < 3 {
				t.Errorf("item transactions = %v, want multiple prewrites and a final statement", trace.inserts)
			}
			requireWindowRetryTimes(t, database, kind.WindowKind(), kind.WindowOwnerKey(id), started)
		})
	}
}

func TestAnItemWindowWriteStopsWhenItsTextMovesBetweenChunks(t *testing.T) {
	t.Parallel()
	database, _, id := changedWindowItem(t, refs.ItemMessage)
	service, trace := traceWindowCommits(t, database, refs.ItemMessage.WindowKind(), refs.ItemMessage.WindowOwnerKey(id))
	trace.committed = func(n int) {
		if n == 1 {
			if _, err := database.Pool.Exec(context.Background(), `update messages set body = 'A later body' where id = $1`, id); err != nil {
				t.Fatal(err)
			}
		}
	}
	budget := windowPrewriteBudget{left: windowPrewriteChunksPerTick}
	if written, err := service.windowItem(context.Background(), refs.ItemMessage, id, &budget); err != nil || written {
		t.Fatalf("windowItem after edit = %t, %v; want false, nil", written, err)
	}
	trace.requireBounded(t, 2)
	var owed, blocksOwed bool
	if err := database.Pool.QueryRow(context.Background(), `select windows_owed_at is not null, owed_at is not null
		from message_block_state where message_id = $1`, id).Scan(&owed, &blocksOwed); err != nil || !owed || !blocksOwed {
		t.Fatalf("edited item owes windows=%t blocks=%t (%v), want both", owed, blocksOwed, err)
	}
}

func TestAnItemWindowWriteWritesNoWindowForAnItemRemovedBetweenChunks(t *testing.T) {
	t.Parallel()
	database, _, id := changedWindowItem(t, refs.ItemMessage)
	kind := refs.ItemMessage
	service, trace := traceWindowCommits(t, database, kind.WindowKind(), kind.WindowOwnerKey(id))
	var atRemoval map[string]string
	trace.committed = func(n int) {
		if n == 1 {
			if _, err := database.Pool.Exec(context.Background(), `delete from messages where id = $1`, id); err != nil {
				t.Fatal(err)
			}
			atRemoval = windowTextsOf(t, database, kind.WindowKind(), kind.WindowOwnerKey(id))
		}
	}
	budget := windowPrewriteBudget{left: windowPrewriteChunksPerTick}
	if written, err := service.windowItem(context.Background(), kind, id, &budget); err != nil || written {
		t.Fatalf("windowItem after removal = %t, %v; want false, nil", written, err)
	}
	if atRemoval == nil {
		t.Fatal("no chunk committed before the removal")
	}
	if got := windowTextsOf(t, database, kind.WindowKind(), kind.WindowOwnerKey(id)); !reflect.DeepEqual(got, atRemoval) {
		t.Errorf("windows changed after item removal: %v -> %v", atRemoval, got)
	}
	trace.requireBounded(t, 2)
}

func TestAWindowWriteSplitsVectorsThatLandAfterThePreparatoryRead(t *testing.T) {
	t.Parallel()
	database, _, id := changedWindowDocument(t)
	if _, err := database.Pool.Exec(context.Background(), `update embeddings set embedding = null
		where kind = 'document_block' and split_part(id, '#', 1) = $1`, id); err != nil {
		t.Fatal(err)
	}
	service, trace := traceWindowCommits(t, database, refs.DocumentWindowKind, id)
	var landed windowResult
	trace.prepared = func() {
		embedWindowRows(t, database, refs.DocumentWindowKind, id)
		trace.before = embeddedWindowVersions(t, database, refs.DocumentWindowKind, id)
		landed = readWindowResult(t, database.Pool, refs.DocumentWindowKind, id, "document_block_versions", "artifact_id", id)
	}
	budget := windowPrewriteBudget{left: windowPrewriteChunksPerTick}
	if written, err := service.windowDocument(context.Background(), id, &budget); err != nil || written || !budget.cut {
		t.Fatalf("windowDocument after vectors committed = %t, %v, cut=%t; want false, nil, true", written, err, budget.cut)
	}
	// The last statement counted the landed vectors under its own row locks and wrote nothing:
	// no window, no drop, no stamp and no clear of the debt.
	trace.requireBounded(t, 0)
	if got := readWindowResult(t, database.Pool, refs.DocumentWindowKind, id, "document_block_versions", "artifact_id", id); !reflect.DeepEqual(got, landed) {
		t.Fatalf("the refused statement wrote: %+v, was %+v", got, landed)
	}
	if !landed.owed {
		t.Fatal("the document was not owed its windows when the vectors landed")
	}
	trace.before = embeddedWindowVersions(t, database, refs.DocumentWindowKind, id)
	budget = windowPrewriteBudget{left: windowPrewriteChunksPerTick}
	if written, err := service.windowDocument(context.Background(), id, &budget); err != nil || !written {
		t.Fatalf("windowDocument on the next tick = %t, %v", written, err)
	}
	trace.requireBounded(t, 11)
}
