package embedqueue

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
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
