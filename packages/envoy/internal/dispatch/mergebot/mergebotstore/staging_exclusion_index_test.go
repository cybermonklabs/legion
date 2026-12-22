package mergebotstore

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Each departure reason that keeps a head out of later groups is found through its own partial
// index, and the lookup finds a head of each: dropping one index makes the plan lose it, the
// failing control.
func TestCandidateExclusionLookupUsesItsHeadIndex(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	// Each departure is a staging of its own, ended, as a group of one member that left is: a
	// failed_alone departure excludes its head only while its whole staging's departures match.
	if _, err := pool.Exec(t.Context(), `insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits,verdict,ended_at)
		select 'acme/widgets',md5('staging-'||n)::uuid,md5('staging-'||n)::uuid,'base','[]','[]','leaves',now() from generate_series(1,3000)n`); err != nil {
		t.Fatal(err)
	}
	reasons := []struct{ reason, index string }{
		{mergebot.LeftOwnFailure, "merge_bot_staging_left_excluded"},
		{mergebot.LeftStaleStack, "merge_bot_staging_left_stale_stack"},
		{mergebot.LeftFailedAlone, "merge_bot_staging_left_failed_alone"},
	}
	var candidates []mergebot.Member
	for i, r := range reasons {
		first := i*1000 + 1
		if _, err := pool.Exec(t.Context(), `insert into merge_bot_staging_left(repo,staging,number,head,issue_key,reason,run,test) select 'acme/widgets',md5('staging-'||n)::uuid,n,'head-'||n,'',$1,1,'//pkg:test' from generate_series($2::int,$2::int+999)n`, r.reason, first); err != nil {
			t.Fatal(err)
		}
		candidates = append(candidates, mergebot.Member{Number: first, Head: fmt.Sprintf("head-%d", first)})
	}
	if _, err := pool.Exec(t.Context(), `analyze merge_bot_staging_left`); err != nil {
		t.Fatal(err)
	}
	got, err := New(pool).ExcludedHeads(t.Context(), "acme/widgets", candidates)
	if err != nil || len(got) != len(reasons) {
		t.Fatalf("excluded %v, %v; want a head of each of %d reasons", got, err, len(reasons))
	}
	numbers, heads := stagingHeadKeys(candidates)
	explain := func(q stagingQuerier) string {
		rows, err := q.Query(t.Context(), "explain "+excludedHeadsQuery, "acme/widgets", numbers, heads)
		if err != nil {
			t.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || len(lines) == 0 {
			t.Fatalf("no exclusion query plan: %v", err)
		}
		return strings.Join(lines, "\n")
	}
	for _, r := range reasons {
		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), `drop index `+r.index); err != nil {
			_ = tx.Rollback(t.Context())
			t.Fatal(err)
		}
		if plan := explain(tx); strings.Contains(plan, r.index) {
			_ = tx.Rollback(t.Context())
			t.Fatalf("missing-index control still saw %s", r.index)
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	plan := explain(pool)
	for _, r := range reasons {
		if !strings.Contains(plan, r.index) {
			t.Fatalf("the %s lookup did not use %s: %s", r.reason, r.index, plan)
		}
	}
	t.Logf("actual candidate lookup plan:\n%s", plan)
}
