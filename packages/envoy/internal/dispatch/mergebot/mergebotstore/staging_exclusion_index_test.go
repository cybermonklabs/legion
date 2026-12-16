package mergebotstore

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestCandidateExclusionLookupUsesItsHeadIndex(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	id := uuid.Must(uuid.NewV7())
	if _, err := pool.Exec(t.Context(), `insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits) values('acme/widgets',$1,$1,'base','[]','[]')`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `insert into merge_bot_staging_left(repo,staging,number,head,issue_key,reason,run,test) select 'acme/widgets',$1,n,'head-'||n,'','own_failure',1,'//pkg:test' from generate_series(1,1000)n`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `analyze merge_bot_staging_left`); err != nil {
		t.Fatal(err)
	}
	got, err := New(pool).ExcludedHeads(t.Context(), "acme/widgets", []mergebot.Member{{Number: 1, Head: "head-1"}})
	if err != nil || len(got) != 1 {
		t.Fatal(got, err)
	}
	explain := func(q stagingQuerier) string {
		rows, err := q.Query(t.Context(), "explain "+excludedHeadsQuery, "acme/widgets", []int{1}, []string{"head-1"})
		if err != nil {
			t.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || len(lines) == 0 {
			t.Fatalf("no exclusion query plan: %v", err)
		}
		return strings.Join(lines, "\n")
	}
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `drop index merge_bot_staging_left_excluded`); err != nil {
		_ = tx.Rollback(t.Context())
		t.Fatal(err)
	}
	if plan := explain(tx); strings.Contains(plan, "merge_bot_staging_left_excluded") {
		_ = tx.Rollback(t.Context())
		t.Fatal("missing-index control still saw the head index")
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	plan := explain(pool)
	if !strings.Contains(plan, "merge_bot_staging_left_excluded") {
		t.Fatalf("candidate lookup did not use the head index: %s", plan)
	}
	t.Logf("actual candidate lookup plan:\n%s", plan)
}
