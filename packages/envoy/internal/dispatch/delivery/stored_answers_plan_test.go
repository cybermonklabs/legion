package delivery

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestOneAskedRowIsReadThroughItsIndex(t *testing.T) {
	t.Parallel()
	pool, ctx, answers := foldSetup(t, foldHistories()[2].steps)
	if answers.empty() {
		t.Fatal("the history holds no answer of the request, so the read with answers is not planned")
	}
	for _, seed := range []string{
		`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, attribution_complete, attribution_source)
			select 'acme/planned', n, md5(n::text), 'work-' || n, 'main', 'open', true, 'branch' from generate_series(1, 5000) n`,
		`insert into branch_commits (repo, branch, sha, on_branch)
			select 'acme/planned', 'main', md5(n::text), true from generate_series(1, 5000) n`,
		`insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at)
			select 'acme/planned', md5(n::text), md5('merge ' || n), true, now() from generate_series(1, 5000) n`,
	} {
		if _, err := pool.Exec(ctx, seed); err != nil {
			t.Fatalf("%s: %v", seed, err)
		}
	}
	if err := testdb.ExecSetupMaintenance(ctx, pool, `analyze pull_request_heads, branch_commits, commit_holds`); err != nil {
		t.Fatal(err)
	}
	var commit, merge string
	if err := pool.QueryRow(ctx, `select md5('17'), md5('merge 17')`).Scan(&commit, &merge); err != nil {
		t.Fatal(err)
	}
	asked := func(first, second, third string, more ...any) []any {
		return append([]any{[]string{first}, []string{second}, []string{third}}, more...)
	}
	for _, read := range []struct {
		name, relation, statement string
		arguments                 []any
	}{
		{"the stored heads of a commit", "pull_request_heads", headStoredAtWriterRead, asked("Acme/Planned", commit, "")},
		{"the stored heads of a commit under a request's answers", "pull_request_heads", headStoredAtAnsweredRead, asked("Acme/Planned", commit, "", answers.args()...)},
		{"whether a commit is on a branch", "branch_commits", branchCommitsQuery, asked("Acme/Planned", "main", commit)},
		{"whether a commit holds a merge", "commit_holds", commitHoldsQuery, asked("Acme/Planned", commit, merge)},
	} {
		byIndex := func(t testing.TB, plan json.RawMessage, subject string) {
			t.Helper()
			scans := 0
			for _, scan := range explaintest.Scans(t, plan) {
				if scan.Relation == read.relation {
					scans++
				}
			}
			if unkeyed := explaintest.ScansWithoutIndexCondOf(t, plan, read.relation); scans == 0 || len(unkeyed) != 0 {
				t.Errorf("%s reads %s %d times, %v without a key; want each read through an index:\n%s", subject, read.relation, scans, unkeyed, explaintest.Outline(t, plan))
			}
		}
		for _, mode := range explaintest.PlanCacheModes {
			byIndex(t, explaintest.ExplainBuffered(t, ctx, pool, explaintest.Statement{SQL: read.statement, Args: read.arguments}, mode, "json"), read.name+" under "+mode)
		}
		plan := explaintest.AnalyzedPlanUnder(t, ctx, pool, read.statement,
			[]string{"set local enable_indexscan = off", "set local enable_indexonlyscan = off", "set local enable_bitmapscan = off"}, read.arguments...)
		explaintest.RequireControlFails(t, read.name, "with no index scan", "a read of the whole table", plan, func(t testing.TB) { byIndex(t, plan, read.name) })
	}
}
