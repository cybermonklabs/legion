package embedqueue

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// commitEmbeddings writes a batch commitChunkRows rows per statement, so no statement holds more
// rows' locks than that while each row's meaning-vector copy enters its project's graph. A
// statement-level trigger records how many rows each update of embeddings changed: a batch of two
// chunks and one row commits in three statements, of a chunk, a chunk and one row, and every row
// is committed.
func TestCommitEmbeddingsWritesAtMostAChunkPerStatement(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	rows := 2*commitChunkRows + 1
	seedManyIssues(t, database, "CHNK", rows, func(i int) string { return fmt.Sprintf("A chunked issue %d", i) })
	deps := Deps{Store: database, Embedder: &fakeEmbedder{}}
	pending, settled, err := scanPending(ctx, deps)
	if err != nil || len(pending) != rows || settled != 0 {
		t.Fatalf("scanPending = %d rows, %d settled, %v; want %d rows", len(pending), settled, err, rows)
	}
	mustExec(t, database.Pool, `create table commit_statement_rows (at bigint generated always as identity, changed bigint)`)
	mustExec(t, database.Pool, `create function record_commit_statement() returns trigger language plpgsql as $$
		begin
		  insert into commit_statement_rows (changed) select count(*) from changed;
		  return null;
		end $$`)
	mustExec(t, database.Pool, `create trigger record_commit_statement after update on embeddings
		referencing new table as changed for each statement execute function record_commit_statement()`)
	succeeded, permanent, err := commitEmbeddings(ctx, deps, pending, fakeVectors(len(pending)))
	if err != nil || len(permanent) != 0 || succeeded != rows {
		t.Fatalf("commitEmbeddings = %d, %d permanent, %v; want all %d committed", succeeded, len(permanent), err, rows)
	}
	statements, err := database.Pool.Query(ctx, `select changed from commit_statement_rows order by at`)
	if err != nil {
		t.Fatal(err)
	}
	var changed []int
	for statements.Next() {
		var n int
		if err := statements.Scan(&n); err != nil {
			t.Fatal(err)
		}
		changed = append(changed, n)
	}
	if err := statements.Err(); err != nil {
		t.Fatal(err)
	}
	if want := []int{commitChunkRows, commitChunkRows, 1}; !slices.Equal(changed, want) {
		t.Fatalf("the commit's statements changed %v rows each, want %v", changed, want)
	}
}

// commitEmbeddings writes a chunk's rows in the order of their kind, owner and id, whatever order
// the batch holds them in, so each row's meaning-vector trigger takes the owners' keys in one
// order in every process. The order holds under the statement's plan for a table of embeddings'
// size, a nested loop from the arrays into its primary key, which the test reads first: 5,000 rows
// already embedded give the table that size. A row-level trigger records the order the rows are
// written in: three issues handed over in reverse order are written in order.
func TestCommitEmbeddingsWritesAChunkInOwnerOrder(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedManyIssues(t, database, "ORDR", commitChunkRows, func(i int) string { return fmt.Sprintf("An ordered issue %d", i) })
	mustExec(t, database.Pool, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash)
		select 'document_block', 'size-' || (g % 50) || '#b' || g, 'sized', 'h' || g, 'h' || g from generate_series(1, 5000) g`)
	mustExec(t, database.Pool, `analyze embeddings`)
	deps := Deps{Store: database, Embedder: &fakeEmbedder{}}
	pending, _, err := scanPending(ctx, deps)
	if err != nil || len(pending) != commitChunkRows {
		t.Fatalf("scanPending = %d rows, %v; want %d", len(pending), err, commitChunkRows)
	}
	slices.SortFunc(pending, func(a, b pendingRow) int { return -byOwner(a, b) })
	handed := make([]string, len(pending))
	for i, row := range pending {
		handed[i] = row.id
	}
	kinds, ids, hashes := make([]string, len(pending)), make([]string, len(pending)), make([]string, len(pending))
	for i, row := range pending {
		kinds[i], ids[i], hashes[i] = row.kind, row.id, row.contentHash
	}
	planRows, err := database.Pool.Query(ctx, `explain (costs off) `+commitEmbeddingsStatement,
		kinds, ids, hashes, make([]string, len(pending)), deps.Embedder.Identity())
	if err != nil {
		t.Fatal(err)
	}
	var plan []string
	for planRows.Next() {
		var line string
		if err := planRows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, strings.TrimSpace(line))
	}
	if err := planRows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(plan) < 3 || plan[1] != "->  Nested Loop" || !strings.HasPrefix(plan[2], "->  Function Scan") {
		t.Fatalf("the commit statement's plan is not a nested loop from the arrays, so the test reads no order:\n%s", strings.Join(plan, "\n"))
	}
	mustExec(t, database.Pool, `create table commit_row_order (at bigint generated always as identity, id text)`)
	mustExec(t, database.Pool, `create function record_commit_row() returns trigger language plpgsql as $$
		begin
		  insert into commit_row_order (id) values (new.id);
		  return null;
		end $$`)
	mustExec(t, database.Pool, `create trigger record_commit_row after update on embeddings
		for each row execute function record_commit_row()`)
	if succeeded, _, err := commitEmbeddings(ctx, deps, pending, fakeVectors(len(pending))); err != nil || succeeded != len(pending) {
		t.Fatalf("commitEmbeddings = %d, %v; want all %d committed", succeeded, err, len(pending))
	}
	written, err := database.Pool.Query(ctx, `select id from commit_row_order order by at`)
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for written.Next() {
		var id string
		if err := written.Scan(&id); err != nil {
			t.Fatal(err)
		}
		order = append(order, id)
	}
	if err := written.Err(); err != nil {
		t.Fatal(err)
	}
	want := slices.Clone(handed)
	slices.Reverse(want)
	if !slices.Equal(order, want) {
		t.Fatalf("handed %v, the rows were written as %v, want %v", handed, order, want)
	}
}
