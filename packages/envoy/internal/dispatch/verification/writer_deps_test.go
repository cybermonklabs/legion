package verification

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// The dependents tests: the writer decides an issue from its task workflow, and that read also
// reads the facts of the issues it depends on (workflowstore.ResolveDependencies): the issues it is
// blocked by, the issues its newest plan names as a child issue or in a qualified need, and the
// owners of the pull requests its merged pull requests landed through; and theirs in turn. So a
// mark of an issue marks, in the same transaction, every issue that depends on it.

// launchOf is a task run's launch of $1, an input of its decision that marks it owed
// (verification_owe_on_workflow_run_launches).
const launchOf = `insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
	values ($1, gen_random_uuid(), 1, 'build', 'implementer', 0, 1, 'session-1', gen_random_uuid())`

// launch writes a launch of issue's task run.
func (r *writerRig) launch(issue string) {
	r.t.Helper()
	r.exec(launchOf, issue)
}

// block records that issue is blocked by blocker.
func (r *writerRig) block(issue, blocker string) {
	r.t.Helper()
	r.exec(`insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, issue, blocker)
}

// plan writes the plan node id of issue at generation, holding tasks, and the tuple that makes it a
// plan of issue, as workflowstore.PutPlan stores them.
func (r *writerRig) plan(id, issue string, generation int, tasks string) {
	r.t.Helper()
	r.exec(`insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('plan', $1, 'plan', 'public', 'active', jsonb_build_object('issue', $2::text, 'generation', $3::int, 'tasks', $4::jsonb),
			now(), '{"kind":"system","id":"test"}', 0)`, id, issue, generation, tasks)
	r.exec(`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('plan', $1, 'part_of', 'issue', $2, now(), '{"kind":"system","id":"test"}', 0)`, id, issue)
}

// merged writes a merged head row of number at head whose merge commit is merge, for issue ("" for
// none).
func (r *writerRig) merged(number int, head, merge, issue string) {
	r.t.Helper()
	var key *string
	if issue != "" {
		key = &issue
	}
	r.exec(`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, merge_commit_sha, issue_key)
		values ($1, $2, $3, $4, 'main', 'merged', $5, $6)`, wRepo, number, head, "feature/merged", merge, key)
}

// logMarkWrites keeps, from now on, one row in deps_mark_writes for each write of a mark into
// verification_owed: an insert of a new row, or an update where the queue keeps one row of each
// issue and marks it again.
func (r *writerRig) logMarkWrites() {
	r.t.Helper()
	r.exec(`create table deps_mark_writes (issue_key text not null)`)
	r.exec(`create function deps_log_mark_write() returns trigger language plpgsql as $$
		begin
			insert into deps_mark_writes (issue_key) values (new.issue_key);
			return null;
		end $$`)
	r.exec(`create trigger deps_log_mark_write after insert or update on verification_owed
		for each row execute function deps_log_mark_write()`)
}

// markWrites answers how many mark writes deps_mark_writes holds of each issue.
func (r *writerRig) markWrites() map[string]int {
	r.t.Helper()
	rows, err := r.db.Pool.Query(r.t.Context(), `select issue_key, count(*)::int from deps_mark_writes group by issue_key`)
	if err != nil {
		r.t.Fatal(err)
	}
	writes := map[string]int{}
	var issue string
	var n int
	if _, err := pgx.ForEachRow(rows, []any{&issue, &n}, func() error {
		writes[issue] = n
		return nil
	}); err != nil {
		r.t.Fatal(err)
	}
	return writes
}

// TestAChangeToABlockersInputRedecidesTheIssueItBlocks: ACME-1 has a pull request with a posted
// decision and is blocked by ACME-2. A launch of ACME-2's task run, an input of ACME-2 alone, marks
// ACME-1 in the launch's own transaction, and the writer's next round posts ACME-1's new decision.
func TestAChangeToABlockersInputRedecidesTheIssueItBlocks(t *testing.T) {
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.reader.pass(issue1, 1, head1)
	r.clearMarks()
	r.owe(issue1)
	r.round()
	if got := r.conclusion(head1); got != "success" {
		t.Fatalf("before the blocker's change the run at #1's head is %q, want success", got)
	}
	r.block(issue1, issue2)
	r.clearMarks()
	// What the blocker's change does to the decision of the issue it blocks: its basis no longer stands.
	r.reader.failCheck(issue1, 1, head1)
	r.launch(issue2)
	if n := r.marks(issue1); n != 1 {
		t.Fatalf("a launch of %s's blocker %s left %d marks of %s, want one", issue1, issue2, n, issue1)
	}
	r.round()
	if got := r.conclusion(head1); got != "failure" {
		t.Fatalf("after the blocker's change the run at #1's head is %q, want failure", got)
	}
}

// TestAMarkOfAnIssueAlreadyOwedMarksItsDependents: ACME-1 is blocked by ACME-2, and ACME-2 alone is
// owed. A launch of ACME-2's task run marks it again, which moves its row to the next generation
// rather than adding one, and marks ACME-1 in the same transaction.
func TestAMarkOfAnIssueAlreadyOwedMarksItsDependents(t *testing.T) {
	r := newWriterRig(t)
	r.block(issue1, issue2)
	r.owe(issue2)
	r.exec(`delete from verification_owed where issue_key <> $1`, issue2)
	const genOf = `select gen::int from verification_owed where issue_key = $1`
	gen := r.count(genOf, issue2)
	r.launch(issue2)
	if got := r.count(genOf, issue2); got != gen+1 {
		t.Fatalf("a launch of the owed %s left its row at generation %d, want %d", issue2, got, gen+1)
	}
	if n := r.marks(issue1); n != 1 {
		t.Fatalf("a launch of the owed %s left %d marks of %s, want one", issue2, n, issue1)
	}
}

// TestAChangeTwoLevelsDownMarksTheIssueAtTheTop: ACME-1 is blocked by ACME-2, which is blocked by
// ACME-3. A launch of ACME-3's task run marks ACME-2 and ACME-1.
func TestAChangeTwoLevelsDownMarksTheIssueAtTheTop(t *testing.T) {
	r := newWriterRig(t)
	r.block(issue1, issue2)
	r.block(issue2, issue3)
	r.clearMarks()
	r.launch(issue3)
	for _, issue := range []string{issue3, issue2, issue1} {
		if n := r.marks(issue); n != 1 {
			t.Fatalf("a launch of %s left %d marks of %s, want one", issue3, n, issue)
		}
	}
}

// TestAChangeToAnIssueAPlanNamesMarksThePlansIssue: ACME-1's newest plan names ACME-2 as a task's
// child issue, or in a task's qualified need; a launch of ACME-2's task run marks ACME-1. A plan that
// ACME-1 replaced by a newer one names ACME-2 for nothing: the decision reads the newest plan alone.
func TestAChangeToAnIssueAPlanNamesMarksThePlansIssue(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		plans func(r *writerRig)
		want  int
	}{
		{name: "a child issue", want: 1, plans: func(r *writerRig) {
			r.plan("plan-child", issue1, 1, `[{"id": "deliver", "child_issue": "`+issue2+`"}]`)
		}},
		{name: "a qualified need", want: 1, plans: func(r *writerRig) {
			r.plan("plan-need", issue1, 1, `[{"id": "build", "qualified_needs": [{"reference": "`+issue2+`", "issue": "`+issue2+`"}]}]`)
		}},
		{name: "a replaced plan", want: 0, plans: func(r *writerRig) {
			r.plan("plan-old", issue1, 1, `[{"id": "deliver", "child_issue": "`+issue2+`"}]`)
			r.plan("plan-new", issue1, 2, `[{"id": "deliver", "child_issue": "`+issue3+`"}]`)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newWriterRig(t)
			c.plans(r)
			r.clearMarks()
			r.launch(issue2)
			if n := r.marks(issue1); n != c.want {
				t.Fatalf("a launch of %s left %d marks of %s, want %d", issue2, n, issue1, c.want)
			}
		})
	}
}

// landThrough writes ACME-1's merged pull request #22, which landed through #21, which no issue
// owns, and then through ACME-2's #20: each merge commit is the next pull request's head, as
// store.PullRequestMergeTargetJoin follows them.
func (r *writerRig) landThrough() {
	r.t.Helper()
	const (
		mergeOf22 = "4444444444444444444444444444444444444444"
		mergeOf21 = "5555555555555555555555555555555555555555"
		mergeOf20 = "6666666666666666666666666666666666666666"
	)
	r.merged(22, head1, mergeOf22, issue1)
	r.merged(21, mergeOf22, mergeOf21, "")
	r.merged(20, mergeOf21, mergeOf20, issue2)
}

// TestAChangeToTheOwnerOfAMergeTargetMarksThePullRequestsThatLandedThroughIt: ACME-1's merged pull
// request #22 landed through #21 and then ACME-2's #20 (landThrough). A launch of ACME-2's task run
// marks ACME-1, whose delivery reads #20 and ACME-2's finalized outcome.
func TestAChangeToTheOwnerOfAMergeTargetMarksThePullRequestsThatLandedThroughIt(t *testing.T) {
	r := newWriterRig(t)
	r.landThrough()
	r.clearMarks()
	r.launch(issue2)
	if n := r.marks(issue1); n != 1 {
		t.Fatalf("a launch of %s, whose #20 #22 landed through, left %d marks of %s, want one", issue2, n, issue1)
	}
}

// TestACycleOfDependenciesMarksEachIssueOnceAndEnds: ACME-1 is blocked by ACME-2 and ACME-2 by
// ACME-1. A launch of ACME-1's task run writes one mark of each, and returns.
func TestACycleOfDependenciesMarksEachIssueOnceAndEnds(t *testing.T) {
	r := newWriterRig(t)
	r.block(issue1, issue2)
	r.block(issue2, issue1)
	r.clearMarks()
	r.logMarkWrites()
	if err := pgx.BeginFunc(t.Context(), r.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local statement_timeout = '5s'`); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), launchOf, issue1)
		return err
	}); err != nil {
		t.Fatalf("a launch of %s in a cycle of blockers: %v", issue1, err)
	}
	if got, want := r.markWrites(), map[string]int{issue1: 1, issue2: 1}; !maps.Equal(got, want) {
		t.Fatalf("a launch of %s in a cycle of blockers wrote the marks %v, want %v", issue1, got, want)
	}
}

// TestTheFanOutWritesNoSecondLevelOfMarks: ACME-1 is blocked by ACME-2, which is blocked by ACME-3.
// In one transaction a launch of ACME-2 marks it and ACME-1, and a launch of ACME-3 then marks it,
// ACME-2 and ACME-1 again: each mark the fan-out writes fans out no further, and the guard that
// holds it back is off again once the fan-out ends, so the second input fans out in full.
func TestTheFanOutWritesNoSecondLevelOfMarks(t *testing.T) {
	r := newWriterRig(t)
	r.block(issue1, issue2)
	r.block(issue2, issue3)
	r.clearMarks()
	r.logMarkWrites()
	var guard *string
	if err := pgx.BeginFunc(t.Context(), r.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), launchOf, issue2); err != nil {
			return err
		}
		if _, err := tx.Exec(t.Context(), launchOf, issue3); err != nil {
			return err
		}
		return tx.QueryRow(t.Context(), `select current_setting('dispatch.verification_owing_dependents', true)`).Scan(&guard)
	}); err != nil {
		t.Fatal(err)
	}
	if got, want := r.markWrites(), map[string]int{issue1: 2, issue2: 2, issue3: 1}; !maps.Equal(got, want) {
		t.Fatalf("launches of %s then %s wrote the marks %v, want %v", issue2, issue3, got, want)
	}
	if guard != nil && *guard == "on" {
		t.Fatalf("after the fan-out the transaction's guard reads %q, want it off", *guard)
	}
}

// TestTheDependentsLookupReadsByIndex: beside 400 links, 1000 plans and 1000 merged pull requests
// that none of its issues reach, verification_dependents answers ACME-2's dependents (ACME-1 by a
// link and a merge chain, ACME-3 by its plan) and reads at most 50 rows of each table, by its
// indexes: the links into an issue by issue_links_target, the plans that name it by
// workflow_nodes_plan_dependencies, its pull requests by pull_request_heads_issue_head, and those
// that merged into them by pull_request_heads_merged_into. A lookup that reads every plan node,
// tuple, link or head row reads more.
func TestTheDependentsLookupReadsByIndex(t *testing.T) {
	r := newWriterRig(t)
	r.block(issue1, issue2)
	r.plan("plan-three", issue3, 1, `[{"id": "deliver", "child_issue": "`+issue2+`"}]`)
	r.landThrough()
	// Rows none of ACME-2's dependents reach: ACME-101 to ACME-120 each blocked by each of ACME-121
	// to ACME-140 (400 links), 1000 plans of the first twenty that name the last twenty, and 1000
	// merged pull requests of the first twenty, merged at commits no pull request has for its head.
	// Each row's input trigger marks its issue; the guard holds back the fan-out of those marks,
	// which would each run the lookup under the plan it took while the tables were still small.
	if err := pgx.BeginFunc(t.Context(), r.db.Pool, func(tx pgx.Tx) error {
		for _, statement := range []string{
			`set local dispatch.verification_owing_dependents = 'on'`,
			`insert into issues (key, project_key, number, title, status, created_by, rank)
				select 'ACME-' || g, 'ACME', g, 'bulk', 'todo', '{"kind":"system","id":"test"}', 'ACME-' || g from generate_series(101, 140) g`,
			`insert into issue_links (issue_key, kind, target_key)
				select 'ACME-' || a, 'blocked_by', 'ACME-' || b from generate_series(101, 120) a, generate_series(121, 140) b`,
			`insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
				select 'plan', 'bulk-plan-' || g, 'plan', 'public', 'active',
					jsonb_build_object('issue', 'ACME-' || (101 + g % 20), 'generation', g, 'tasks', jsonb_build_array(
						jsonb_build_object('id', 'deliver', 'child_issue', 'ACME-' || (121 + g % 20)),
						jsonb_build_object('id', 'build', 'qualified_needs', jsonb_build_array(jsonb_build_object('issue', 'ACME-' || (121 + (g + 1) % 20)))))),
					now(), '{"kind":"system","id":"test"}', 0
				from generate_series(1, 1000) g`,
			`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
				select 'plan', 'bulk-plan-' || g, 'part_of', 'issue', 'ACME-' || (101 + g % 20), now(), '{"kind":"system","id":"test"}', 0
				from generate_series(1, 1000) g`,
			`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, merge_commit_sha, issue_key)
				select '` + wRepo + `', 1000 + g, md5('head' || g) || '00000000', 'feature/bulk', 'main', 'merged',
					md5('merge' || g) || '00000000', 'ACME-' || (101 + g % 20)
				from generate_series(1, 1000) g`,
		} {
			if _, err := tx.Exec(t.Context(), statement); err != nil {
				return fmt.Errorf("%s: %w", strings.Join(strings.Fields(statement), " "), err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r.exec(`analyze issue_links, workflow_nodes, workflow_tuples, pull_request_heads`)

	rows, err := r.db.Pool.Query(t.Context(), `select * from verification_dependents(array['`+issue2+`']) order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	dependents, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{issue1, issue3}; !slices.Equal(dependents, want) {
		t.Fatalf("%s's dependents are %q, want %q", issue2, dependents, want)
	}

	// Sequential scans are priced out, so a table this small is read by an index wherever the lookup
	// can use one; where it cannot, it reads the whole table (a scan or a full index read), and the
	// count of rows read says so.
	var raw []byte
	if err := pgx.BeginFunc(t.Context(), r.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local enable_seqscan = off`); err != nil {
			return err
		}
		return tx.QueryRow(t.Context(), `explain (analyze, format json) select * from verification_dependents(array['`+issue2+`'])`).Scan(&raw)
	}); err != nil {
		t.Fatal(err)
	}
	var explained []struct {
		Plan map[string]any `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &explained); err != nil || len(explained) != 1 {
		t.Fatalf("read the plan %s: %v", raw, err)
	}
	read, indexes := map[string]float64{}, map[string]bool{}
	walkPlan(explained[0].Plan, read, indexes)
	for _, index := range []string{"issue_links_target", "workflow_nodes_plan_dependencies", "pull_request_heads_issue_head", "pull_request_heads_merged_into"} {
		if !indexes[index] {
			t.Errorf("the lookup reads no index %s; it reads %v:\n%s", index, slices.Sorted(maps.Keys(indexes)), raw)
		}
	}
	for _, table := range []string{"issue_links", "workflow_nodes", "workflow_tuples", "pull_request_heads"} {
		n, ok := read[table]
		if !ok {
			t.Errorf("the plan shows no read of %s:\n%s", table, raw)
		} else if n > 50 {
			t.Errorf("the lookup reads %.0f rows of %s, want at most 50, beside the rows it cannot reach:\n%s", n, table, raw)
		}
	}
}

// walkPlan adds to read, for each table that node and the nodes under it scan, the rows each scan
// read over all its loops (those it answered and those its filter or recheck removed), and to
// indexes each index they read.
func walkPlan(node map[string]any, read map[string]float64, indexes map[string]bool) {
	if table, ok := node["Relation Name"].(string); ok {
		loops, _ := node["Actual Loops"].(float64)
		var rows float64
		for _, key := range []string{"Actual Rows", "Rows Removed by Filter", "Rows Removed by Index Recheck"} {
			n, _ := node[key].(float64)
			rows += n
		}
		read[table] += rows * loops
	}
	if index, ok := node["Index Name"].(string); ok {
		indexes[index] = true
	}
	children, _ := node["Plans"].([]any)
	for _, child := range children {
		if child, ok := child.(map[string]any); ok {
			walkPlan(child, read, indexes)
		}
	}
}
