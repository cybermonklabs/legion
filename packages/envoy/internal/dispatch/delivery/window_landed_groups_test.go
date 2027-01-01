//go:build testhooks

package delivery

import (
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/explaintest"
)

// TestTheMergeWindowRecordsEachCommitThatTheDefaultBranchEndsAt: the merge groups that stand on a commit learn from
// branch_commits that it has landed, by a push as by a pass that missed the push. The push of another branch, or the delete
// of this one, says nothing of the sort.
func TestTheMergeWindowRecordsEachCommitThatTheDefaultBranchEndsAt(t *testing.T) {
	t.Parallel()
	r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
	requireRecorded := func(when string, want ...string) {
		t.Helper()
		var got []string
		if err := r.pool.QueryRow(t.Context(), `select array(select branch || ' ' || sha from branch_commits where repo = 'acme/widgets' and on_branch order by 1)`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s branch_commits holds %q, want %q", when, got, want)
		}
	}
	requireRecorded("before the first pass")
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	requireRecorded("after a pass that read the tip", "main base")
	for _, push := range []struct{ ref, before, after string }{
		{"main", "base", "b2"},
		{"main", "b2", "b3"},
		{"main", "b0", "late"},
		{"work", "w1", "w2"},
		{"main", "b3", "0000000000000000000000000000000000000000"},
	} {
		if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"},
			fmt.Sprintf(`{"kind":"push","repo":"acme/widgets","ref":"refs/heads/%s","before":%q,"after":%q}`, push.ref, push.before, push.after)); err != nil {
			t.Fatal(err)
		}
	}
	requireRecorded("after two pushes, a late one, one of another branch and a delete", "main b2", "main b3", "main base", "main late")
}

// TestEndedMergeGroupsStayAndNeitherWaitNorSlowTheRead: the rows behind an ended group take their pull requests from it for
// good, so it stays, and the merge window reads the groups that wait past thousands of such.
func TestEndedMergeGroupsStayAndNeitherWaitNorSlowTheRead(t *testing.T) {
	t.Parallel()
	const ended = 5000
	r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
	if err := pgx.BeginFunc(t.Context(), r.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `
			insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha, received_at, destroyed_at)
			select 'acme/widgets', 'ended-' || n, 'queue', 'ended-' || n - 1, now() - interval '100 days', now() - interval '99 days' from generate_series(1, $1::integer) n`, ended)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	waiting := []string{"waiting-1", "waiting-2"}
	for _, head := range waiting {
		if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"},
			fmt.Sprintf(`{"kind":"merge_group","action":"checks_requested","repo":"acme/widgets","head_sha":%q,"head_ref":"queue","base_sha":"base"}`, head)); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	var stored int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from merge_window_merge_groups`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != ended+len(waiting) {
		t.Errorf("a pass leaves %d merge groups, want the %d ended ones and the %d that wait", stored, ended, len(waiting))
	}
	if _, err := r.pool.Exec(t.Context(), `analyze merge_window_merge_groups`); err != nil {
		t.Fatal(err)
	}
	tx, err := r.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOnItsOwnContext(t.Context(), tx)
	recorded := &explaintest.RecordedTx{Tx: tx}
	read, err := ReadWindow(t.Context(), recorded, "acme/widgets")
	if err != nil {
		t.Fatalf("ReadWindow: %v", err)
	}
	if !slices.Equal(read.MergeGroups, waiting) {
		t.Errorf("the merge groups that wait past %d ended ones = %q, want %q", ended, read.MergeGroups, waiting)
	}
	statement := recorded.Holding(t, "merge_window_merge_groups")
	groupsRead := func() (rows float64, plan string) {
		t.Helper()
		analyzed, raw := explaintest.AnalyzedPlan(t, t.Context(), tx, statement.SQL, statement.Args...)
		for _, scan := range explaintest.ScanReads(t, analyzed) {
			if scan.Relation == "merge_window_merge_groups" {
				rows += scan.RowsRead
			}
		}
		return rows, raw
	}
	if rows, plan := groupsRead(); rows != float64(len(waiting)) {
		t.Errorf("the read of the groups that wait reads %.0f rows, want %d:\n%s", rows, len(waiting), plan)
	}
	if _, err := tx.Exec(t.Context(), `drop index merge_window_merge_groups_open`); err != nil {
		t.Fatal(err)
	}
	if rows, plan := groupsRead(); rows < ended {
		t.Errorf("control: without the index of the open groups the read takes %.0f rows, so the count does not tell a read of them all:\n%s", rows, plan)
	}
}
