package mergebotstore

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestPendingHalfReaderDoesNotReadConsumedHistory(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	pending := uuid.Must(uuid.NewV7())
	if _, err := pool.Exec(t.Context(), `insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits,verdict,halves,consumed_halves,ended_at) select 'acme/widgets',gen_random_uuid(),gen_random_uuid(),'old','[]','[]','splits','[[1],[2]]',array[1,2],now()-interval '2 days' from generate_series(1,1000)`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits,verdict,halves,ended_at) values('acme/widgets',$1,$1,'current','[{"number":3,"head":"head-3"},{"number":4,"head":"head-4"}]','[]','splits','[[3],[4]]',now())`, pending); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `analyze merge_bot_stagings`); err != nil {
		t.Fatal(err)
	}
	count := func() int {
		var n int
		if err := pool.QueryRow(t.Context(), `select count(*) from (`+pendingHalvesQuery+`) q`, "acme/widgets", nil, nil, nil, 9).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if got := count(); got != 2 {
		t.Fatalf("pending reader enumerated consumed history: %d halves", got)
	}
	// Make one old half pending: the same query must see exactly that extra work.
	var old uuid.UUID
	if err := pool.QueryRow(t.Context(), `select id from merge_bot_stagings where id<>$1 limit 1`, pending).Scan(&old); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `update merge_bot_stagings set consumed_halves=array[1] where id=$1`, old); err != nil {
		t.Fatal(err)
	}
	if got := count(); got != 3 {
		t.Fatalf("pending-row control was blind: %d", got)
	}
	if _, err := pool.Exec(t.Context(), `update merge_bot_stagings set consumed_halves=array[1,2] where id=$1`, old); err != nil {
		t.Fatal(err)
	}
	explain := func(q stagingQuerier) string {
		rows, err := q.Query(t.Context(), "explain "+pendingHalvesQuery, "acme/widgets", nil, nil, nil, 9)
		if err != nil {
			t.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || len(lines) == 0 {
			t.Fatalf("no pending-half plan: %v", err)
		}
		return strings.Join(lines, "\n")
	}
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `drop index merge_bot_stagings_pending_halves`); err != nil {
		_ = tx.Rollback(t.Context())
		t.Fatal(err)
	}
	if strings.Contains(explain(tx), "merge_bot_stagings_pending_halves") {
		_ = tx.Rollback(t.Context())
		t.Fatal("missing-index control still saw the pending index")
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	plan := explain(pool)
	if !strings.Contains(plan, "merge_bot_stagings_pending_halves") {
		t.Fatalf("pending reader did not use its sparse index: %s", plan)
	}
	t.Logf("actual pending-half plan:\n%s", plan)
	if _, err := pool.Exec(t.Context(), `update merge_bot_stagings set consumed_halves='{}' where id<>$1`, pending); err != nil {
		t.Fatal(err)
	}
	if got := count(); got != 9 {
		t.Fatalf("retained backlog escaped the page limit: %d rows", got)
	}
}
