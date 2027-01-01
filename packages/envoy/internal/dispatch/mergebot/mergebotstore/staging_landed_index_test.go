package mergebotstore

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestStartStagingReadsOfTheMergeJournalUseTheirIndexes: on a journal of 5000 merges, the read of
// landed heads finds its rows through merge_bot_merges_pull_requests, and the start's hold finds
// the candidates' rows through that index and a merge call that may still land through
// merge_bot_merges_open.
//
// It fails where a read scans the repository's journal: where its index is gone, or where the read
// no longer matches the index's expression or predicate.
func TestStartStagingReadsOfTheMergeJournalUseTheirIndexes(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	if _, err := pool.Exec(t.Context(), `insert into merge_bot_merges(repo,action,main_before,layers,confirmed_at)
		select 'acme/widgets','success_posted','main-'||n,jsonb_build_array(jsonb_build_object('number',n,'head','head-'||n,'commit','main-'||(n+1))),now()
		from generate_series(1,5000)n`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `analyze merge_bot_merges`); err != nil {
		t.Fatal(err)
	}
	candidates := []mergebot.Member{{Number: 2500, Head: "head-2500"}, {Number: 2501, Head: "head-other"}}
	got, err := New(pool).LandedHeads(t.Context(), "acme/widgets", candidates)
	if err != nil || len(got) != 1 || len(got[2500]) != 1 {
		t.Fatalf("landed heads %v, %v; want head-2500 alone", got, err)
	}
	numbers, heads := stagingHeadKeys(candidates)
	reads := []struct {
		name, query string
		args        []any
		indexes     []string
	}{
		{"landed heads", landedHeadsQuery, []any{"acme/widgets", numbers, heads}, []string{"merge_bot_merges_pull_requests"}},
		{"start hold", startHeldQuery, []any{"acme/widgets", numbers, heads, true}, []string{"merge_bot_merges_pull_requests", "merge_bot_merges_open"}},
	}
	explain := func(q stagingQuerier, query string, args []any) string {
		rows, err := q.Query(t.Context(), "explain "+query, args...)
		if err != nil {
			t.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || len(lines) == 0 {
			t.Fatalf("no query plan: %v", err)
		}
		return strings.Join(lines, "\n")
	}
	for _, r := range reads {
		for _, index := range r.indexes {
			tx, err := pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(t.Context(), `drop index `+index); err != nil {
				_ = tx.Rollback(t.Context())
				t.Fatal(err)
			}
			if plan := explain(tx, r.query, r.args); strings.Contains(plan, index) {
				_ = tx.Rollback(t.Context())
				t.Fatalf("missing-index control of the %s read still saw %s", r.name, index)
			}
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, r := range reads {
		plan := explain(pool, r.query, r.args)
		for _, index := range r.indexes {
			if !strings.Contains(plan, index) {
				t.Fatalf("the %s read did not use %s: %s", r.name, index, plan)
			}
		}
		t.Logf("%s plan:\n%s", r.name, plan)
	}
}
