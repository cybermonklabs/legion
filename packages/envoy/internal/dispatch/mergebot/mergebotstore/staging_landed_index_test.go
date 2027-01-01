package mergebotstore

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestLandingReadsOfStartStagingUseTheirIndexes: on a journal of 5000 merges, the read of a base
// before a landing finds its rows through merge_bot_merges_main_before, and the reads of landed
// heads and of heads in doubt find theirs through merge_bot_merges_pull_requests.
//
// It fails where a read scans the repository's journal: where its index is gone, or where the read
// no longer matches the index's key or expression.
func TestLandingReadsOfStartStagingUseTheirIndexes(t *testing.T) {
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
	if stale, err := New(pool).BaseBeforeLanding(t.Context(), "acme/widgets", "main-2500"); err != nil || !stale {
		t.Fatalf("main-2500 before a landing = %t, %v; want true", stale, err)
	}
	numbers, heads := stagingHeadKeys(candidates)
	reads := []struct {
		name, query, index string
		args               []any
	}{
		{"base before a landing", baseBeforeLandingQuery, "merge_bot_merges_main_before", []any{"acme/widgets", "main-2500"}},
		{"landed heads", landedHeadsQuery, "merge_bot_merges_pull_requests", []any{"acme/widgets", numbers, heads}},
		{"heads landed or in doubt", landedOrInDoubtQuery, "merge_bot_merges_pull_requests", []any{"acme/widgets", numbers, heads}},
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
		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), `drop index `+r.index); err != nil {
			_ = tx.Rollback(t.Context())
			t.Fatal(err)
		}
		if plan := explain(tx, r.query, r.args); strings.Contains(plan, r.index) {
			_ = tx.Rollback(t.Context())
			t.Fatalf("missing-index control of the %s read still saw %s", r.name, r.index)
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range reads {
		plan := explain(pool, r.query, r.args)
		if !strings.Contains(plan, r.index) {
			t.Fatalf("the %s read did not use %s: %s", r.name, r.index, plan)
		}
		t.Logf("%s plan:\n%s", r.name, plan)
	}
}
