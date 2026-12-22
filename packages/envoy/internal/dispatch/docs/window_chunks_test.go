package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/envoy/poolguard"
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

// requireBounded holds each traced transaction to one row holding a vector, and all of them to
// total HNSW inserts.
func (r *windowCommitTrace) requireBounded(t *testing.T, total int) {
	t.Helper()
	got := 0
	for i, inserts := range r.inserts {
		if inserts > refs.WindowHNSWInserts(r.kind) {
			t.Errorf("transaction %d made %d HNSW inserts, more than one row holding a vector makes (%d): %v", i+1, inserts, refs.WindowHNSWInserts(r.kind), r.inserts)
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
	trace.requireBounded(t, 11*refs.WindowHNSWInserts(refs.DocumentWindowKind))
	if len(trace.inserts) != 12 {
		t.Errorf("window transactions = %v, want eleven prewrites of a row each and the last statement", trace.inserts)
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
				wantInserts = refs.WindowHNSWInserts(refs.DocumentWindowKind)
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
	trace.requireBounded(t, refs.WindowHNSWInserts(refs.DocumentWindowKind))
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
	trace.requireBounded(t, 11*refs.WindowHNSWInserts(refs.DocumentWindowKind))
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
	trace.requireBounded(t, refs.WindowHNSWInserts(refs.ItemMessage.WindowKind()))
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
	trace.requireBounded(t, refs.WindowHNSWInserts(kind.WindowKind()))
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
	trace.requireBounded(t, 11*refs.WindowHNSWInserts(refs.DocumentWindowKind))
}

// The window arm's last statement rewrites at most one row holding a vector, of a kind with one
// HNSW index or with two. A vector that lands on a row after the arm's preparatory read found it
// holding none comes to the last statement unprewritten: one such row it writes with the whole set;
// two it refuses, leaving the owner owed, and the next pass prewrites them a row a transaction.
func TestTheLastWindowStatementWritesOneRowHoldingAVectorAndRefusesTwo(t *testing.T) {
	t.Parallel()
	vector := "[" + strings.Repeat("0,", 1535) + "1]"
	owners := []struct {
		name  string
		owner func(t *testing.T) (database *store.Store, kind, owner string, window func(*Service, *windowPrewriteBudget) (bool, error))
	}{
		{"a document", func(t *testing.T) (*store.Store, string, string, func(*Service, *windowPrewriteBudget) (bool, error)) {
			database, _, id := changedWindowDocument(t)
			return database, refs.DocumentWindowKind, id, func(service *Service, budget *windowPrewriteBudget) (bool, error) {
				return service.windowDocument(context.Background(), id, budget)
			}
		}},
		{"a message", func(t *testing.T) (*store.Store, string, string, func(*Service, *windowPrewriteBudget) (bool, error)) {
			database, _, id := changedWindowItem(t, refs.ItemMessage)
			kind := refs.ItemMessage
			return database, kind.WindowKind(), kind.WindowOwnerKey(id), func(service *Service, budget *windowPrewriteBudget) (bool, error) {
				return service.windowItem(context.Background(), kind, id, budget)
			}
		}},
	}
	for _, owner := range owners {
		for _, landed := range []int{1, 2} {
			t.Run(fmt.Sprintf("%s with %d rows landed", owner.name, landed), func(t *testing.T) {
				t.Parallel()
				database, kind, key, window := owner.owner(t)
				ctx := context.Background()
				if _, err := database.Pool.Exec(ctx, `update embeddings set embedding = null where kind = $1 and split_part(id, '#', 1) = $2`,
					kind, key); err != nil {
					t.Fatal(err)
				}
				service, trace := traceWindowCommits(t, database, kind, key)
				trace.prepared = func() {
					// Every row of these owners but the document's obsolete last section holds a text the
					// write moves.
					if _, err := database.Pool.Exec(ctx, `update embeddings set embedding = $3::vector, embedded_hash = content_hash, model = 'window-test'
						where id in (select id from embeddings where kind = $1 and split_part(id, '#', 1) = $2
							and text_snapshot not like '%paragraph 11.%' order by id limit $4)`, kind, key, vector, landed); err != nil {
						t.Fatal(err)
					}
					trace.before = embeddedWindowVersions(t, database, kind, key)
				}
				weight := refs.WindowHNSWInserts(kind)
				budget := windowPrewriteBudget{left: windowPrewriteChunksPerTick}
				written, err := window(service, &budget)
				if err != nil {
					t.Fatal(err)
				}
				if landed == 1 {
					if !written || budget.cut {
						t.Fatalf("the pass with one row landed = written %t, cut %t; want the owner's windows written", written, budget.cut)
					}
					trace.requireBounded(t, weight)
					if len(trace.inserts) != 1 {
						t.Errorf("window transactions = %v, want the last statement alone", trace.inserts)
					}
					return
				}
				if written || !budget.cut {
					t.Fatalf("the pass with two rows landed = written %t, cut %t; want the last statement refused and the tick cut", written, budget.cut)
				}
				budget = windowPrewriteBudget{left: windowPrewriteChunksPerTick}
				if written, err := window(service, &budget); err != nil || !written {
					t.Fatalf("the next pass = written %t, %v; want the owner's windows written", written, err)
				}
				trace.requireBounded(t, 2*weight)
				if want := []int{0, weight, weight, 0}; !slices.Equal(trace.inserts, want) {
					t.Errorf("window transactions = %v, want %v: the refused statement, a prewrite of each landed row and the last statement", trace.inserts, want)
				}
			})
		}
	}
}

// windowRollback is the message of the warning a window statement the server's bound ended writes.
const windowRollback = "dispatch: block index: a statement passed its server bound and rolled back"

// A window prewrite whose statement runs past the server's bound (windowStatementTimeout) is ended by
// PostgreSQL before the client's deadline: its transaction rolls back, the owner's windows stand as
// they were and it stays owed, and one warning names the path, the window kind and the row the
// prewrite carried. The next pass writes the owner's windows, that row's text once. A trigger holds
// the first prewrite in pg_sleep, which checks for interrupts where an HNSW insert does not; a
// sequence counts the tries, since a row the try that sleeps wrote would roll back with it, and
// window_rewrites records each rewrite of a row holding a vector that commits.
func TestAWindowPrewritePastTheServerBoundRollsBackAndTheNextPassWritesItsRowOnce(t *testing.T) {
	t.Parallel()
	database, _, id := changedWindowDocument(t)
	ctx := context.Background()
	for _, statement := range []string{
		`create sequence prewrite_tries`,
		`create table window_rewrites (id text)`,
		`create function hold_first_prewrite() returns trigger language plpgsql as $$
			begin
				if nextval('prewrite_tries') = 1 then
					perform pg_sleep(6);
				end if;
				insert into window_rewrites values (new.id);
				return new;
			end $$`,
		`create trigger hold_first_prewrite before update on embeddings for each row
			when (old.embedding is not null and new.content_hash is distinct from old.content_hash)
			execute function hold_first_prewrite()`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	records := &logtest.Recorder{}
	service := New(Deps{Store: database, Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour, Logger: slog.New(records)})
	testcleanup.Add(t, func() {
		stop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = service.Shutdown(stop)
	})
	before := readWindowResult(t, database.Pool, refs.DocumentWindowKind, id, "document_block_versions", "artifact_id", id)
	budget := windowPrewriteBudget{left: windowPrewriteChunksPerTick}
	written, err := service.windowDocument(ctx, id, &budget)
	var timeout *pgconn.PgError
	if written || !errors.As(err, &timeout) || timeout.Code != "57014" {
		t.Fatalf("the held prewrite = written %t, %v; want nothing written and PostgreSQL's statement timeout (57014)", written, err)
	}
	var lines []map[string]string
	for _, record := range records.Records() {
		if record.Level == slog.LevelWarn && record.Message == windowRollback {
			attrs := map[string]string{}
			record.Attrs(func(attr slog.Attr) bool {
				attrs[attr.Key] = attr.Value.String()
				return true
			})
			lines = append(lines, attrs)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("rollback warnings = %v, want one", lines)
	}
	held := lines[0]["id"]
	if lines[0]["path"] != "window-prewrite" || lines[0]["kind"] != refs.DocumentWindowKind || !strings.HasPrefix(held, id+"#") {
		t.Errorf("the rollback warning names %v, want path window-prewrite, kind %s and a window of %s", lines[0], refs.DocumentWindowKind, id)
	}
	if after := readWindowResult(t, database.Pool, refs.DocumentWindowKind, id, "document_block_versions", "artifact_id", id); !reflect.DeepEqual(after, before) || !after.owed {
		t.Fatalf("after the rollback the owner's windows are %+v, want them as they were, %+v, and owed", after, before)
	}
	budget = windowPrewriteBudget{left: windowPrewriteChunksPerTick}
	if written, err := service.windowDocument(ctx, id, &budget); err != nil || !written {
		t.Fatalf("the next pass = written %t, %v; want the owner's windows written", written, err)
	}
	rewrites := map[string]int{}
	rows, err := database.Pool.Query(ctx, `select id, count(*)::int from window_rewrites group by id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var row string
		var count int
		if err := rows.Scan(&row, &count); err != nil {
			t.Fatal(err)
		}
		rewrites[row] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if rewrites[held] != 1 || len(rewrites) != 11 {
		t.Errorf("committed rewrites of rows holding a vector = %v, want %s's once, and each of the eleven changed rows once", rewrites, held)
	}
	for row, count := range rewrites {
		if count != 1 {
			t.Errorf("%s was rewritten %d times, want once", row, count)
		}
	}
}

// A window transaction ends within the 5 s every transaction of the server keeps, on PostgreSQL's
// own timers, whatever timer a session default arms: under a connection default
// transaction_timeout of 5 s, PostgreSQL ends a transaction whose statement sleeps, which checks for
// interrupts, at windowStatementTimeout (57014), and one whose client stalls between two statements at
// windowTransactionTimeout (25P04), each with nothing written, before the client's deadline and
// under 5 s after the transaction began. The stall ends past windowTransactionTimeout and before
// windowClientDeadline and the default's timer, so only the transaction's own timer, armed from 0
// over the session's, ends it there.
func TestAWindowTransactionEndsAtItsOwnBoundUnderFiveSeconds(t *testing.T) {
	// Not parallel: it holds a wall-clock bound, the 5 s a window transaction keeps.
	database, _, id := changedWindowDocument(t)
	ctx := context.Background()
	defaulted := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["transaction_timeout"] = "5s"
	})
	service := New(Deps{Store: defaulted, Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour})
	testcleanup.Add(t, func() {
		stop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = service.Shutdown(stop)
	})
	hold, found, err := service.artifactOwnerHold(ctx, id)
	if err != nil || !found {
		t.Fatalf("the hold of %s = found %t, %v", id, found, err)
	}
	var began time.Time
	var current *testing.T
	for _, row := range []struct {
		name, code string
		write      func(context.Context, pgx.Tx) (bool, error)
	}{
		{"a statement that sleeps", "57014", func(ctx context.Context, tx pgx.Tx) (bool, error) {
			_, err := tx.Exec(ctx, `select pg_sleep(6)`)
			return err == nil, err
		}},
		{"a client stalled between two statements", "25P04", func(ctx context.Context, tx pgx.Tx) (bool, error) {
			if _, err := tx.Exec(ctx, `select 1`); err != nil {
				return false, err
			}
			testwait.Span(current, time.Until(began.Add((windowTransactionTimeout+windowClientDeadline)/2)),
				"the client stalls between two statements past the idle client's bound, the stimulus PostgreSQL's own bound ends; nothing reports a stall that goes on")
			_, err := tx.Exec(ctx, `select 1`)
			return err == nil, err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			began, current = time.Now(), t
			written, err := service.windowTransaction(ctx, hold, row.write)
			elapsed := time.Since(began)
			if written || !errors.Is(err, errWindowPassedBound) || store.ReadSQLState(err).Code() != row.code {
				t.Fatalf("the transaction = written %t, %v after %v; want nothing written and PostgreSQL's own bound (%s)", written, err, elapsed, row.code)
			}
			if elapsed >= 5*time.Second {
				t.Errorf("the transaction answered %v after it began, want under 5 s", elapsed)
			}
		})
	}
}

const heldWindowRowApplication = "dispatch-held-window-row-test"

type heldWindowRow struct {
	database                 *store.Store
	kind, owner              string
	stateTable, stateKey, id string
	held                     string
	want                     windowResult
	rewrites                 int
}

func (r heldWindowRow) result(t *testing.T) windowResult {
	t.Helper()
	return readWindowResult(t, r.database.Pool, r.kind, r.owner, r.stateTable, r.stateKey, r.id)
}

// versions is the row version of each of the owner's window rows, of its stamp and of its state
// row, in one string: a write of any of them changes it.
func (r heldWindowRow) versions(t *testing.T) string {
	t.Helper()
	var versions string
	if err := r.database.Pool.QueryRow(context.Background(), `
		select coalesce((select string_agg(id || '@' || xmin::text, ' ' order by id) from embeddings
		                 where kind = $1 and split_part(id, '#', 1) = $2), '')
		       || ' stamp@' || coalesce((select xmin::text from embedding_window_states where kind = $1 and owner_key = $2), '')
		       || ' state@' || (select xmin::text from `+r.stateTable+` where `+r.stateKey+` = $3::uuid)
	`, r.kind, r.owner, r.id).Scan(&versions); err != nil {
		t.Fatal(err)
	}
	return versions
}

func heldDocumentWindowRow(t *testing.T, held string) heldWindowRow {
	t.Helper()
	database, service, id := changedWindowDocument(t)
	return heldWindowRow{database: database, kind: refs.DocumentWindowKind, owner: id,
		stateTable: "document_block_versions", stateKey: "artifact_id", id: id, held: held,
		want: singleDocumentWindowResult(t, database, service, id), rewrites: 11}
}

func heldItemWindowRow(t *testing.T, database *store.Store, kind refs.ItemKind, id, held string, rewrites int) heldWindowRow {
	t.Helper()
	ctx := context.Background()
	_, stateKey, err := kind.ItemTable()
	if err != nil {
		t.Fatal(err)
	}
	row := heldWindowRow{database: database, kind: kind.WindowKind(), owner: kind.WindowOwnerKey(id),
		stateTable: string(kind) + "_block_state", stateKey: stateKey, id: id, held: held, rewrites: rewrites}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if written, err := refs.WriteItemWindows(ctx, tx, kind, id); err != nil || !written {
		t.Fatalf("single-statement item write = %t, %v", written, err)
	}
	row.want = readWindowResult(t, tx, row.kind, row.owner, row.stateTable, row.stateKey, id)
	return row
}

// unchangedCommentWindows is a comment of CORE-1 whose windows the block index wrote and the
// queue embedded, marked owed its windows again with nothing changed: the whole-set statement
// rewrites none of its rows, and its embeddings_enqueue_window still locks each.
func unchangedCommentWindows(t *testing.T) (*store.Store, string) {
	t.Helper()
	database, service := blockIndexService(t)
	ctx := context.Background()
	kind := refs.ItemComment
	var id string
	if err := database.Pool.QueryRow(ctx, `insert into comments (issue_key, author, body)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'A comment whose windows stand.') returning id::text`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	reconcileBlockIndex(t, service, "")
	embedWindowRows(t, database, kind.WindowKind(), kind.WindowOwnerKey(id))
	if _, err := database.Pool.Exec(ctx, `update comment_block_state set windows_owed_at = now() where comment_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	return database, id
}

// recordWindowRewrites has database record in window_rewrites the id of each row holding a vector
// that an update gives a new text; a rewrite rolled back rolls its record back with it.
func recordWindowRewrites(t *testing.T, database *store.Store) {
	t.Helper()
	for _, statement := range []string{
		`create table window_rewrites (id text)`,
		`create function record_window_rewrite() returns trigger language plpgsql as $$
			begin
				insert into window_rewrites values (new.id);
				return new;
			end $$`,
		`create trigger record_window_rewrite before update on embeddings for each row
			when (old.embedding is not null and new.content_hash is distinct from old.content_hash)
			execute function record_window_rewrite()`,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatal(err)
		}
	}
}

func windowRewrites(t *testing.T, database *store.Store) map[string]int {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select id, count(*)::int from window_rewrites group by id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	rewrites := map[string]int{}
	for rows.Next() {
		var id string
		var count int
		if err := rows.Scan(&id, &count); err != nil {
			t.Fatal(err)
		}
		rewrites[id] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return rewrites
}

// The sampler uses a third session, not the row holder's transaction, so every pg_stat_activity
// read is fresh and the pass's own sessions are the only ones it watches.
func watchLockWaits(database *store.Store, application string) (stop func() []string) {
	done, seen := make(chan struct{}), make(chan []string, 1)
	go func() {
		var waits []string
		read := map[string]bool{}
		for {
			rows, err := database.Pool.Query(context.Background(), `
				select pid::text || ': ' || query from pg_stat_activity
				where datname = current_database() and application_name = $1 and `+lockwaittest.Waiting, application)
			var found []string
			if err == nil {
				found, err = pgx.CollectRows(rows, pgx.RowTo[string])
			}
			if err != nil {
				found = append(found, "a read failed: "+err.Error())
			}
			for _, wait := range found {
				if !read[wait] {
					read[wait] = true
					waits = append(waits, wait)
				}
			}
			select {
			case <-done:
				seen <- waits
				return
			case <-time.After(10 * time.Millisecond):
			}
		}
	}()
	return func() []string {
		close(done)
		return <-seen
	}
}

// The holder outlives the pass, so a waiting write reaches its server bound and logs a failure
// even if the sampler misses the wait. The busy pass may commit no prewrite: every transaction
// tries all of the owner's window rows first. Committed rewrites are counted across the busy and
// later ticks, so a window lost or rewritten twice fails.
func TestAWindowPassBesideAHeldWindowRowWaitsForNoRowAndALaterTickWritesEachWindowOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		ready func(t *testing.T) heldWindowRow
	}{
		{"a document's row a prewrite rewrites", func(t *testing.T) heldWindowRow {
			return heldDocumentWindowRow(t, "%paragraph 5.%")
		}},
		{"a document's obsolete row the whole set deletes", func(t *testing.T) heldWindowRow {
			return heldDocumentWindowRow(t, "%paragraph 11.%")
		}},
		{"a message's row a prewrite rewrites", func(t *testing.T) heldWindowRow {
			database, _, id := changedWindowItem(t, refs.ItemMessage)
			return heldItemWindowRow(t, database, refs.ItemMessage, id, "%paragraph 3 %", 7)
		}},
		{"a comment's unchanged row the whole set writes again", func(t *testing.T) heldWindowRow {
			database, id := unchangedCommentWindows(t)
			return heldItemWindowRow(t, database, refs.ItemComment, id, "%", 0)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireNoWaitBesideAHeldWindowRow(t, row.ready(t))
		})
	}
}

// heldWindowRowService is a document service on a pool whose backends are named
// heldWindowRowApplication, logging to the recorder it answers.
func heldWindowRowService(t *testing.T, database *store.Store) (*Service, *logtest.Recorder) {
	t.Helper()
	records := &logtest.Recorder{}
	service := New(Deps{Store: storetest.NamedHoldConnections(t, database, heldWindowRowApplication),
		Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour, Logger: slog.New(records)})
	testcleanup.Add(t, func() {
		stop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = service.Shutdown(stop)
	})
	return service, records
}

// holdWindowRow begins a transaction on database that holds the owner's row whose text matches
// pattern `for update`, as the embedding queue's claim holds a row it picked, and answers it with
// the held row's id.
func holdWindowRow(t *testing.T, database *store.Store, kind, owner, pattern string) (pgx.Tx, string) {
	t.Helper()
	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	var held string
	if err := holder.QueryRow(ctx, `select id from embeddings where kind = $1 and split_part(id, '#', 1) = $2 and text_snapshot like $3
		order by id limit 1 for update`, kind, owner, pattern).Scan(&held); err != nil {
		t.Fatalf("hold the owner's row whose text matches %q: %v", pattern, err)
	}
	return holder, held
}

// busyWindowPass runs one window arm pass while holder holds held, and fails t where a backend of
// the pass waited on a lock or the pass logged a warning or windowed an owner.
func busyWindowPass(t *testing.T, service *Service, records *logtest.Recorder, database *store.Store, held string) BlockIndexTick {
	t.Helper()
	stop := watchLockWaits(database, heldWindowRowApplication)
	var busy BlockIndexTick
	started := time.Now()
	_, err := service.windowDrift(context.Background(), nil, &busy)
	answered := time.Since(started)
	waits := stop()
	t.Logf("the pass beside held row %s answered after %s", held, answered.Round(time.Millisecond))
	if err != nil {
		t.Fatalf("the pass beside the held row: %v", err)
	}
	if len(waits) > 0 {
		t.Errorf("backends of the pass waited on a lock while another transaction held %s: %v", held, waits)
	}
	for _, record := range records.Records() {
		if record.Level >= slog.LevelWarn {
			t.Errorf("the pass beside the held row logged %s %q, want nothing logged", record.Level, record.Message)
		}
	}
	if busy.Windows != 0 {
		t.Errorf("the pass beside the held row windowed %d owners, want none", busy.Windows)
	}
	return busy
}

func requireNoWaitBesideAHeldWindowRow(t *testing.T, row heldWindowRow) {
	t.Helper()
	ctx := context.Background()
	recordWindowRewrites(t, row.database)
	service, records := heldWindowRowService(t, row.database)
	before := row.result(t)
	if !before.owed || len(before.rows) == 0 {
		t.Fatalf("before the pass the owner is owed %t with %d rows, want owed with rows, or this test proves nothing", before.owed, len(before.rows))
	}

	holder, held := holdWindowRow(t, row.database, row.kind, row.owner, row.held)
	busy := busyWindowPass(t, service, records, row.database, held)
	if after := row.result(t); !reflect.DeepEqual(after, before) {
		t.Errorf("the pass beside the held row wrote: the owner's windows are %+v, were %+v", after, before)
	}
	if rewrites := windowRewrites(t, row.database); len(rewrites) != 0 {
		t.Errorf("the pass beside the held row committed rewrites %v, want none", rewrites)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	var later BlockIndexTick
	if _, err := service.windowDrift(ctx, busy.Cursor.Windows, &later); err != nil {
		t.Fatalf("the tick after the release: %v", err)
	}
	if later.Windows != 1 {
		t.Errorf("the tick after the release windowed %d owners, want the one", later.Windows)
	}
	if got := row.result(t); !reflect.DeepEqual(got, row.want) {
		t.Errorf("after the release the owner's windows are %+v, want them as one statement writes them, %+v", got, row.want)
	}
	rewrites := windowRewrites(t, row.database)
	if len(rewrites) != row.rewrites {
		t.Errorf("committed rewrites of rows holding a vector = %v, want each of the %d changed rows once", rewrites, row.rewrites)
	}
	for id, count := range rewrites {
		if count != 1 {
			t.Errorf("%s was rewritten %d times, want once", id, count)
		}
	}

	versions := row.versions(t)
	var repeat BlockIndexTick
	if _, err := service.windowDrift(ctx, later.Cursor.Windows, &repeat); err != nil {
		t.Fatalf("the tick with nothing new owed: %v", err)
	}
	if repeat.Windows != 0 {
		t.Errorf("the tick with nothing new owed windowed %d owners, want none", repeat.Windows)
	}
	if again := row.versions(t); again != versions {
		t.Errorf("the tick with nothing new owed wrote: row versions %s, were %s", again, versions)
	}
}

// An item whose text no longer pairs with its blocks is marked owed a block index by the window
// arm, a write. With a window row held that write must not happen: the busy try comes first, and a
// later tick, once the row is free, marks it. A pass that marked before the try would mark it while
// the row is held.
func TestAnUnalignedItemBesideAHeldWindowRowIsMarkedOwedOnlyOnceTheRowIsFree(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, id := unchangedCommentWindows(t)
	kind := refs.ItemComment
	if _, err := database.Pool.Exec(ctx, `update comment_blocks set text_sha256 = 'moved' where comment_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if _, found, aligned, err := refs.ReadItemWindows(ctx, database.Pool, kind, id); err != nil || !found || aligned {
		t.Fatalf("the comment reads found %t aligned %t (%v), want found and unaligned, or this test proves nothing", found, aligned, err)
	}
	blocksOwed := func() bool {
		t.Helper()
		var owed bool
		if err := database.Pool.QueryRow(ctx, `select owed_at is not null from comment_block_state where comment_id = $1`, id).Scan(&owed); err != nil {
			t.Fatal(err)
		}
		return owed
	}
	if blocksOwed() {
		t.Fatal("the comment owes a block index before the pass, so this test proves nothing")
	}
	_, stateKey, err := kind.ItemTable()
	if err != nil {
		t.Fatal(err)
	}
	result := func() windowResult {
		return readWindowResult(t, database.Pool, kind.WindowKind(), kind.WindowOwnerKey(id), "comment_block_state", stateKey, id)
	}
	before := result()
	service, records := heldWindowRowService(t, database)
	holder, held := holdWindowRow(t, database, kind.WindowKind(), kind.WindowOwnerKey(id), "%")
	busy := busyWindowPass(t, service, records, database, held)
	if blocksOwed() {
		t.Error("the pass beside the held row marked the comment owed a block index: its source check ran before the window-row try")
	}
	if after := result(); !reflect.DeepEqual(after, before) {
		t.Errorf("the pass beside the held row wrote: the comment's windows are %+v, were %+v", after, before)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var later BlockIndexTick
	if _, err := service.windowDrift(ctx, busy.Cursor.Windows, &later); err != nil {
		t.Fatalf("the tick after the release: %v", err)
	}
	if !blocksOwed() {
		t.Error("the tick after the release left the unaligned comment owing no block index")
	}
	if after := result(); later.Windows != 0 || !reflect.DeepEqual(after, before) {
		t.Errorf("the tick after the release windowed %d owners and left the comment's windows %+v, want none windowed and them as they were, %+v", later.Windows, after, before)
	}
}

// Beside an earlier build, whose writer holds the owner's row and one window row of the owner, the
// window pass meets the owner row first: its owner call only tries that row, rolls the attempt back
// and waits for the row outside any transaction. A pass that tried the window rows first would find
// one held and answer at once without waiting for the owner row. While the pass waits it holds no
// advisory lock, and the earlier writer takes every other window row of the owner without waiting,
// as a writer of that build may under its owner row: the rolled-back attempt reserved none, so no
// cycle can form. Once the writer rolls back the pass writes the windows, each changed row once.
func TestAWindowPassBesideAnEarlierBuildsOwnerRowWaitsOutsideBeforeItTriesTheWindowRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	row := heldDocumentWindowRow(t, "%")
	recordWindowRewrites(t, row.database)
	service, records := heldWindowRowService(t, row.database)
	publishAsAnEarlierBuild(t, row.database)
	owner := store.IssueOwner("CORE-1")
	statement := heldOwnerRowStatement(t, owner)
	holder, err := row.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, statement, []string{owner.Key}); err != nil {
		t.Fatalf("hold the row of %s as an earlier build's writer does: %v", owner.LockKey(), err)
	}
	held := ""
	if err := holder.QueryRow(ctx, `select id from embeddings where kind = $1 and split_part(id, '#', 1) = $2
		order by id limit 1 for update`, row.kind, row.owner).Scan(&held); err != nil {
		t.Fatalf("hold one of the owner's window rows: %v", err)
	}

	type pass struct {
		tick BlockIndexTick
		err  error
	}
	answered := make(chan pass, 1)
	go func() {
		var tick BlockIndexTick
		_, err := service.windowDrift(poolguard.WithTransactionTracking(ctx), nil, &tick)
		answered <- pass{tick, err}
	}()
	waiter := testwait.Until(t, "the window pass to wait for the earlier build's owner row", func() (uint32, bool) {
		select {
		case got := <-answered:
			t.Fatalf("the pass answered (windowed %d, %v) before it waited for the earlier build's owner row: it tried the window rows first",
				got.tick.Windows, got.err)
		default:
		}
		pids, err := storetest.SessionsBehind(ctx, row.database, holder, heldWindowRowApplication, statement)
		if err != nil {
			t.Fatal(err)
		}
		if len(pids) == 0 {
			return 0, false
		}
		return pids[0], true
	})
	var advisory int
	if err := row.database.Pool.QueryRow(ctx, `
		select count(*) from pg_locks l join pg_stat_activity a on a.pid = l.pid
		where a.datname = current_database() and a.application_name = $1 and l.granted and l.locktype = 'advisory'
	`, heldWindowRowApplication).Scan(&advisory); err != nil {
		t.Fatal(err)
	}
	if advisory != 0 {
		t.Errorf("while backend %d waits for the owner row the pass holds %d advisory locks, want none", waiter, advisory)
	}
	var taken int
	if err := holder.QueryRow(ctx, `select count(*) from (select 1 from embeddings where kind = $1 and split_part(id, '#', 1) = $2
		and id <> $3 for update nowait) taken`, row.kind, row.owner, held).Scan(&taken); err != nil {
		t.Fatalf("while backend %d waits for the owner row the earlier writer could not take the owner's other window rows at once: %v", waiter, err)
	}
	if taken == 0 {
		t.Fatal("the owner holds no other window row, so the reservation check proves nothing")
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	got := testwait.Receive(t, "the window pass after the earlier build's writer rolled back", answered)
	if got.err != nil {
		t.Fatalf("the pass after the release: %v", got.err)
	}
	if got.tick.Windows == 0 {
		// The wait is bounded by windowWorkTimeout; a pass that reached it leaves the owner owed for
		// the next tick, as production's arm does.
		t.Log("the pass reached its bound while it waited; the next tick writes the windows")
		var next BlockIndexTick
		if _, err := service.windowDrift(poolguard.WithTransactionTracking(ctx), got.tick.Cursor.Windows, &next); err != nil || next.Windows != 1 {
			t.Fatalf("the tick after the release windowed %d owners (%v), want the one", next.Windows, err)
		}
	}
	if result := row.result(t); !reflect.DeepEqual(result, row.want) {
		t.Errorf("after the release the owner's windows are %+v, want them as one statement writes them, %+v", result, row.want)
	}
	rewrites := windowRewrites(t, row.database)
	if len(rewrites) != row.rewrites {
		t.Errorf("committed rewrites of rows holding a vector = %v, want each of the %d changed rows once", rewrites, row.rewrites)
	}
	for id, count := range rewrites {
		if count != 1 {
			t.Errorf("%s was rewritten %d times, want once", id, count)
		}
	}
	for _, record := range records.Records() {
		record.Attrs(func(attr slog.Attr) bool {
			if strings.Contains(attr.Value.String(), "40P01") {
				t.Errorf("the pass logged a deadlock: %s %s", record.Message, attr.Value)
			}
			return true
		})
	}
}

// A window pass for an owner whose project has no meaning vector partition of its own copies
// nothing into the default partition and takes no lock of it (migration 20261216010614): beside a
// session holding the default partition ACCESS EXCLUSIVE, as a partition attach holds it, the pass
// writes the owner's windows while the session still holds it, no backend of the pass waits for a
// lock, and the default partition holds no copy of the owner.
func TestAWindowPassBesideAHeldDefaultMeaningPartitionTakesNoLockOfIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	row := heldDocumentWindowRow(t, "%")
	service, _ := heldWindowRowService(t, row.database)
	if before := row.result(t); !before.owed || len(before.rows) == 0 {
		t.Fatalf("before the pass the owner is owed %t with %d rows, want owed with rows, or this test proves nothing", before.owed, len(before.rows))
	}
	var attached bool
	if err := row.database.Pool.QueryRow(ctx, `select public.meaning_vectors_partition_attached(o.project_key)
		from public.meaning_vectors_owner($1, $2 || '#') o`, row.kind, row.owner).Scan(&attached); err != nil || attached {
		t.Fatalf("the owner's project has a meaning vector partition attached %t (%v), want none, or this test proves nothing", attached, err)
	}
	holder, err := row.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if _, err := holder.Exec(ctx, `lock table public.meaning_vectors_default in access exclusive mode`); err != nil {
		t.Fatalf("hold the default partition: %v", err)
	}
	stop := watchWindowPassTransactions(row.database, heldWindowRowApplication)
	var tick BlockIndexTick
	_, err = service.windowDrift(ctx, nil, &tick)
	_, waited, _ := stop()
	if err != nil {
		t.Fatalf("the pass beside the held default partition: %v", err)
	}
	if tick.Windows != 1 {
		t.Errorf("the pass beside the held default partition windowed %d owners, want the one", tick.Windows)
	}
	if len(waited) > 0 {
		t.Errorf("backends of the pass waited for locks while the default partition was held: %v", waited)
	}
	if got := row.result(t); !reflect.DeepEqual(got, row.want) {
		t.Errorf("the owner's windows are %+v, want them as one statement writes them, %+v", got, row.want)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var copies int
	if err := row.database.Pool.QueryRow(ctx, `select count(*) from only public.meaning_vectors_default where kind = $1 and owner_id = $2`,
		row.kind, row.owner).Scan(&copies); err != nil || copies != 0 {
		t.Fatalf("the default partition holds %d copies of the owner (%v), want none", copies, err)
	}
}

// watchWindowPassTransactions samples, every 10 ms until stop, the backends of database named
// application, and stop answers the longest any of them had a transaction open, every lock wait of
// theirs, and those of a transaction holding an xid: a wait inside a transaction that has locked or
// written a row. A hold's own waits run in implicit transactions that lock and write no row.
func watchWindowPassTransactions(database *store.Store, application string) (stop func() (oldest time.Duration, waited, inside []string)) {
	done := make(chan struct{})
	type sample struct {
		oldest         time.Duration
		waited, inside []string
	}
	seen := make(chan sample, 1)
	go func() {
		var all sample
		read := map[string]bool{}
		for {
			var seconds float64
			var waited, inside []string
			err := database.Pool.QueryRow(context.Background(), `
				select coalesce(max(extract(epoch from clock_timestamp() - xact_start)) filter (where state <> 'idle'), 0)::float8,
				       coalesce(array_agg(pid::text || ': ' || query) filter (where `+lockwaittest.Waiting+`), '{}'),
				       coalesce(array_agg(pid::text || ': ' || query) filter (where backend_xid is not null and `+lockwaittest.Waiting+`), '{}')
				from pg_stat_activity
				where datname = current_database() and application_name = $1 and xact_start is not null`, application).Scan(&seconds, &waited, &inside)
			if err != nil {
				inside = append(inside, "a read failed: "+err.Error())
			}
			all.oldest = max(all.oldest, time.Duration(seconds*float64(time.Second)))
			for _, wait := range waited {
				if !read["waited "+wait] {
					read["waited "+wait] = true
					all.waited = append(all.waited, wait)
				}
			}
			for _, wait := range inside {
				if !read["inside "+wait] {
					read["inside "+wait] = true
					all.inside = append(all.inside, wait)
				}
			}
			select {
			case <-done:
				seen <- all
				return
			case <-time.After(10 * time.Millisecond):
			}
		}
	}()
	return func() (time.Duration, []string, []string) {
		close(done)
		all := <-seen
		return all.oldest, all.waited, all.inside
	}
}
