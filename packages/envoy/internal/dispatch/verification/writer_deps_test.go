package verification

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

const launchOf = `insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
	values ($1, gen_random_uuid(), 1, 'build', 'implementer', 0, 1, 'session-1', gen_random_uuid())`

const (
	mergeOf22 = "4444444444444444444444444444444444444444"
	mergeOf21 = "5555555555555555555555555555555555555555"
	mergeOf20 = "6666666666666666666666666666666666666666"
)

func (r *writerRig) launch(issue string) {
	r.t.Helper()
	r.exec(launchOf, issue)
}

func (r *writerRig) block(issue, blocker string) {
	r.t.Helper()
	r.exec(`insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, issue, blocker)
}

func (r *writerRig) plan(id, issue, generation, tasks string) {
	r.t.Helper()
	r.exec(`insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('plan', $1, 'plan', 'public', 'active', jsonb_build_object('issue', $2::text, 'generation', $3::jsonb, 'tasks', $4::jsonb),
			now(), '{"kind":"system","id":"test"}', 0)`, id, issue, generation, tasks)
	r.exec(`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('plan', $1, 'part_of', 'issue', $2, now(), '{"kind":"system","id":"test"}', 0)`, id, issue)
}

func (r *writerRig) merged(number int, head, merge, issue string) {
	r.t.Helper()
	var key *string
	if issue != "" {
		key = &issue
	}
	r.exec(`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, merge_commit_sha, issue_key)
		values ($1, $2, $3, $4, 'main', 'merged', $5, $6)`, wRepo, number, head, "feature/merged", merge, key)
}

func (r *writerRig) landThrough(source string) {
	r.t.Helper()
	r.merged(22, head1, mergeOf22, source)
	r.merged(21, mergeOf22, mergeOf21, "")
	r.merged(20, mergeOf21, mergeOf20, issue2)
}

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

// TestAMarkOfAnIssueAlreadyOwedMarksItsDependents: ACME-1 is blocked by ACME-2. ACME-2 is owed, and
// so is ACME-1, with failed rounds and a due time an hour away. A launch of ACME-2's task run moves
// each row to its next generation rather than adding one, and ACME-1's row comes due at once with
// no failure, as any mark leaves it.
func TestAMarkOfAnIssueAlreadyOwedMarksItsDependents(t *testing.T) {
	r := newWriterRig(t)
	r.block(issue1, issue2)
	r.clearMarks()
	r.owe(issue2)
	r.owe(issue1)
	r.exec(`update verification_owed set failures = 3, due_at = now() + interval '1 hour' where issue_key = $1`, issue1)
	owed, dependent := r.markOf(issue2), r.markOf(issue1)
	r.launch(issue2)
	if got := r.markOf(issue2); got.rows != 1 || got.id != owed.id || got.gen != owed.gen+1 {
		t.Fatalf("a launch of the owed %s left its mark %+v, want its row %d at generation %d", issue2, got, owed.id, owed.gen+1)
	}
	if got := r.markOf(issue1); got.rows != 1 || got.id != dependent.id || got.gen != dependent.gen+1 || got.failures != 0 || !got.due {
		t.Fatalf("a launch of %s left the mark of %s %+v, want its row %d at generation %d, due, with no failure",
			issue2, issue1, got, dependent.id, dependent.gen+1)
	}
}

// TestAFailedMarkOfADependentRefusesTheInput: ACME-1 is blocked by ACME-2, and a write of ACME-1's
// mark fails. A launch of ACME-2's task run fails with it, and leaves neither the launch nor any
// mark: the input and every mark it owes are one transaction.
func TestAFailedMarkOfADependentRefusesTheInput(t *testing.T) {
	r := newWriterRig(t)
	r.block(issue1, issue2)
	r.clearMarks()
	r.exec(`create function deps_refuse_mark() returns trigger language plpgsql as $$
		begin
			if new.issue_key = '` + issue1 + `' then
				raise exception 'the test refuses the mark of %', new.issue_key;
			end if;
			return new;
		end $$`)
	r.exec(`create trigger deps_refuse_mark before insert or update on verification_owed
		for each row execute function deps_refuse_mark()`)
	if _, err := r.db.Pool.Exec(t.Context(), launchOf, issue2); err == nil {
		t.Fatalf("a launch of %s, whose dependent %s's mark fails, succeeded", issue2, issue1)
	}
	if n := r.count(`select count(*) from workflow_run_launches where issue_key = $1`, issue2); n != 0 {
		t.Fatalf("the refused launch of %s left %d launches, want none", issue2, n)
	}
	if n := r.count(`select count(*) from verification_owed`); n != 0 {
		t.Fatalf("the refused launch of %s left %d marks, want none", issue2, n)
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
// child issue, or in a task's qualified need behind a reference of its own; a launch of ACME-2's
// task run marks ACME-1. A plan that ACME-1 replaced names ACME-2 for nothing: the decision reads the
// newest plan alone, by its generation as a number, then its time made, then its greatest id. A
// generation that is no number sorts as 0 and refuses no write.
func TestAChangeToAnIssueAPlanNamesMarksThePlansIssue(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		plans func(r *writerRig)
		want  int
	}{
		{name: "a child issue", want: 1, plans: func(r *writerRig) {
			r.plan("plan-child", issue1, "1", `[{"id": "deliver", "child_issue": "`+issue2+`"}]`)
		}},
		{name: "a qualified need", want: 1, plans: func(r *writerRig) {
			r.plan("plan-need", issue1, "1", `[{"id": "review", "qualified_needs": [{"reference": "dispatch://`+issue3+`/spec#b-build", "issue": "`+issue3+`"}]},
				{"id": "build", "qualified_needs": [{"reference": "dispatch://`+issue2+`/spec#b-build", "issue": "`+issue2+`"}]}]`)
		}},
		{name: "a replaced plan", want: 0, plans: func(r *writerRig) {
			r.plan("plan-new", issue1, "10", `[{"id": "deliver", "child_issue": "`+issue3+`"}]`)
			r.plan("plan-old", issue1, "9", `[{"id": "deliver", "child_issue": "`+issue2+`"}]`)
		}},
		{name: "a generation that is no number", want: 1, plans: func(r *writerRig) {
			r.plan("plan-odd", issue1, `"x"`, `[{"id": "deliver", "child_issue": "`+issue2+`"}]`)
		}},
		{name: "one generation, the newest made", want: 1, plans: func(r *writerRig) {
			r.plan("plan-z", issue1, "1", `[]`)
			r.plan("plan-a", issue1, "1", `[{"id": "deliver", "child_issue": "`+issue2+`"}]`)
			r.exec(`update workflow_nodes set made_at = '2000-01-01' where id = 'plan-z'`)
		}},
		{name: "one generation and time made, the greatest id", want: 0, plans: func(r *writerRig) {
			r.plan("plan-z", issue1, "1", `[]`)
			r.plan("plan-a", issue1, "1", `[{"id": "deliver", "child_issue": "`+issue2+`"}]`)
			r.exec(`update workflow_nodes set made_at = '2000-01-01' where id in ('plan-a', 'plan-z')`)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newWriterRig(t)
			c.plans(r)
			r.clearMarks()
			r.launch(issue2)
			if n := r.marks(issue2); n != 1 {
				t.Fatalf("a launch of %s left %d marks of it, want one", issue2, n)
			}
			if n := r.marks(issue1); n != c.want {
				t.Fatalf("a launch of %s left %d marks of %s, want %d", issue2, n, issue1, c.want)
			}
		})
	}
}

// TestAChangeToTheOwnerOfAMergeTargetMarksThePullRequestsThatLandedThroughIt: ACME-1's merged pull
// request #22 landed through #21, which no issue owns, and then ACME-2's #20, and ACME-3's #23
// landed through #22. A launch of ACME-2's task run marks ACME-1 and ACME-3, whose delivery reads
// #20. PRIV-1's #24 merged at #20's head into another base, which no chain of #20 steps to, and
// stays unmarked.
func TestAChangeToTheOwnerOfAMergeTargetMarksThePullRequestsThatLandedThroughIt(t *testing.T) {
	r := newWriterRig(t)
	r.landThrough(issue1)
	r.merged(23, head3, head1, issue3)
	r.merged(24, head2, mergeOf21, hidden)
	r.exec(`update pull_request_heads set base_ref = 'release' where repo = $1 and number = 24`, wRepo)
	r.clearMarks()
	r.logMarkWrites()
	r.launch(issue2)
	if got, want := r.markWrites(), map[string]int{issue2: 1, issue1: 1, issue3: 1}; !maps.Equal(got, want) {
		t.Fatalf("a launch of %s, whose #20 #22 and #23 landed through, wrote the marks %v, want %v", issue2, got, want)
	}
}

var pullOwnerForms = []struct {
	name string
	owns string
}{
	{name: "bound to its task", owns: `insert into workflow_task_pull_requests (repo, number, issue_key, task_key) values (lower($1), $3, $2, 'build')`},
	{name: "a launch placed on it", owns: `insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, placement)
		values ($2, gen_random_uuid(), 1, 'build', 'implementer', 0, 1, 'session-1', gen_random_uuid(),
			jsonb_build_object('repository', upper($1), 'pull_request', $3::int))`},
	{name: "a report whose result it is", owns: `insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
			values ($2, md5($1::text || $3::int)::uuid, 1, 'build', 'implementer', 0, 1, 'session-1', gen_random_uuid());
		insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, result_pull_request)
			values ($2, md5($1::text || $3::int)::uuid, 1, 'done', 'pass', '` + head1 + `', '{}', jsonb_build_object('repository', upper($1), 'number', $3::int))`},
	{name: "a link to it", owns: `insert into issue_external_links (issue_key, url, kind) values ($2, 'https://github.com/' || upper($1) || '/pull/' || $3::int, 'github_pr')`},
}

func (r *writerRig) own(form string, issue string, number int) {
	r.t.Helper()
	for statement := range strings.SplitSeq(form, ";") {
		r.exec(statement, wRepo, issue, number)
	}
}

// TestEachIssueThatReadsAPullRequestAsItsOwnOwnsIt: ACME-1's #22, whose head row names no issue,
// landed through #21 and ACME-2's #20. ACME-1 reads #22 as its own where #22 is bound to its task,
// a launch of its task run is placed on it, a report of its task run names it as its result, or
// ACME-1 links it; in each, a launch of ACME-2's task run marks ACME-1.
func TestEachIssueThatReadsAPullRequestAsItsOwnOwnsIt(t *testing.T) {
	t.Parallel()
	for _, c := range pullOwnerForms {
		t.Run(c.name, func(t *testing.T) {
			r := newWriterRig(t)
			r.landThrough("")
			r.own(c.owns, issue1, 22)
			r.clearMarks()
			r.launch(issue2)
			if n := r.marks(issue1); n != 1 {
				t.Fatalf("a launch of %s, whose #20 the pull request %s reads landed through, left %d marks of %s, want one",
					issue2, issue1, n, issue1)
			}
		})
	}
}

// TestAHeadChangeOfABoundPullRequestMarksItsTasksIssue: ACME-1 reads the open pull request #5,
// whose head row names no issue, as its own: #5 is bound to its task, a launch of its task run is
// placed on it, a report of its task run names it as its result, or ACME-1 links it. Each change
// to #5's head row that the row's own trigger reads marks ACME-1: the row comes or goes, or its
// head, state, head branch or check time moves.
func TestAHeadChangeOfABoundPullRequestMarksItsTasksIssue(t *testing.T) {
	t.Parallel()
	changes := []struct {
		name, given, change string
	}{
		{name: "its head moves", change: `update pull_request_heads set head_sha = '` + head3 + `' where repo = $1 and number = 5`},
		{name: "it closes", change: `update pull_request_heads set state = 'closed' where repo = $1 and number = 5`},
		{name: "its head branch moves", change: `update pull_request_heads set head_ref = 'feature/moved' where repo = $1 and number = 5`},
		{name: "its check time moves", change: `update pull_request_heads set checked_at = now() where repo = $1 and number = 5`},
		{name: "it goes", change: `delete from pull_request_heads where repo = $1 and number = 5`},
		{name: "it comes", given: `delete from pull_request_heads where repo = $1 and number = 5`,
			change: `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state) values ($1, 5, '` + head3 + `', 'feature/5', 'main', 'open')`},
	}
	for _, owner := range pullOwnerForms {
		for _, c := range changes {
			t.Run(owner.name+"/"+c.name, func(t *testing.T) {
				r := newWriterRig(t)
				r.pull(5, head1, "")
				r.own(owner.owns, issue1, 5)
				if c.given != "" {
					r.exec(c.given, wRepo)
				}
				r.clearMarks()
				r.exec(c.change, wRepo)
				if n := r.marks(issue1); n != 1 {
					t.Fatalf("after %q of #5, which %s reads as its own, %s has %d marks, want one", c.name, issue1, issue1, n)
				}
			})
		}
	}
}

// TestAChangeToAPullRequestOthersLandedThroughMarksTheirOwners: ACME-1's merged pull request #22
// landed through #21, which no issue owns, and then ACME-2's #20. A change to a head row that the
// chain reads, before or after, marks ACME-1, whichever issue owns the row, or none: the row comes
// or goes, its head, merge commit, merge time or GitHub ids move, a pull request comes at #20's
// merge commit, or a row of #20 under another repository name stops naming an issue.
func TestAChangeToAPullRequestOthersLandedThroughMarksTheirOwners(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name          string
		given, change string
	}{
		{name: "the pull request no issue owns goes", change: `delete from pull_request_heads where repo = $1 and number = 21`},
		{name: "its head moves", change: `update pull_request_heads set head_sha = '` + head3 + `' where repo = $1 and number = 21`},
		{name: "its merge commit moves", change: `update pull_request_heads set merge_commit_sha = '` + head3 + `' where repo = $1 and number = 21`},
		{name: "the source's merge commit moves", change: `update pull_request_heads set merge_commit_sha = '` + head3 + `' where repo = $1 and number = 22`},
		{name: "the target goes", change: `delete from pull_request_heads where repo = $1 and number = 20`},
		{name: "the target's merge time moves", change: `update pull_request_heads set merged_at = now() where repo = $1 and number = 20`},
		{name: "the target's GitHub ids come", change: `update pull_request_heads set pull_repository_id = 5, pull_request_id = 50 where repo = $1 and number = 20`},
		{name: "a pull request comes at the target's merge commit",
			change: `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state) values ($1, 19, '` + mergeOf20 + `', 'feature/next', 'main', 'open')`},
		{name: "a row of the target under another name stops naming an issue",
			given: `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, pull_repository_id, pull_request_id)
				values ($1::text || '-renamed', 20, '` + head2 + `', 'feature/renamed', 'main', 'open', '` + hidden + `', 5, 50);
				update pull_request_heads set pull_repository_id = 5, pull_request_id = 50 where repo = $1 and number = 20`,
			change: `update pull_request_heads set issue_key = null where repo = $1::text || '-renamed'`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newWriterRig(t)
			r.landThrough(issue1)
			for statement := range strings.SplitSeq(c.given, ";") {
				if strings.TrimSpace(statement) != "" {
					r.exec(statement, wRepo)
				}
			}
			r.clearMarks()
			r.exec(c.change, wRepo)
			if n := r.marks(issue1); n != 1 {
				t.Fatalf("after %q %s has %d marks, want one", c.name, issue1, n)
			}
		})
	}
}

// TestTheWalkReadsAsFarAsTheStoresJoins: ACME-2's #1 is the last of a chain of merged pull
// requests, each merged at the next one's head. ACME-1's #10 is nine merges from #1: the store's
// join steps eight times, to #2, and then asks whether #2 merged into a pull request, #1. ACME-3's
// #11, ten merges away, reads no row of #1. So the owners whose chains read #1 are ACME-1 alone,
// and #1 going marks ACME-1.
func TestTheWalkReadsAsFarAsTheStoresJoins(t *testing.T) {
	r := newWriterRig(t)
	r.exec(`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, merge_commit_sha, issue_key)
		select $1, g + 1, md5(g::text) || '00000000', 'feature/chain', 'main', 'merged', md5((g - 1)::text) || '00000000',
			case g when 0 then $2::text when 9 then $3::text when 10 then $4::text end
		from generate_series(0, 10) g`, wRepo, issue2, issue1, issue3)
	var owners []string
	if err := r.db.Pool.QueryRow(t.Context(), `select array(select verification_landed_owners(h.repo, h.number, h.head_sha, h.base_ref,
		h.pull_repository_id, h.pull_request_id) order by 1) from pull_request_heads h where h.repo = $1 and h.number = 1`, wRepo).Scan(&owners); err != nil {
		t.Fatal(err)
	}
	if want := []string{issue1}; !slices.Equal(owners, want) {
		t.Fatalf("the owners whose chains read #1 are %q, want %q", owners, want)
	}
	r.clearMarks()
	r.exec(`delete from pull_request_heads where repo = $1 and number = 1`, wRepo)
	if n := r.marks(issue1); n != 1 {
		t.Fatalf("#1 going left %d marks of %s, nine merges away, want one", n, issue1)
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
// One transaction launches ACME-2's task run and then ACME-3's. At its commit each of ACME-1,
// ACME-2 and ACME-3 gets one mark write: the marks the fan-out writes fan out no further, and the
// transaction's marks and their dependents are written once.
func TestTheFanOutWritesNoSecondLevelOfMarks(t *testing.T) {
	r := newWriterRig(t)
	r.block(issue1, issue2)
	r.block(issue2, issue3)
	r.clearMarks()
	r.logMarkWrites()
	if err := pgx.BeginFunc(t.Context(), r.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), launchOf, issue2); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), launchOf, issue3)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got, want := r.markWrites(), map[string]int{issue1: 1, issue2: 1, issue3: 1}; !maps.Equal(got, want) {
		t.Fatalf("launches of %s then %s wrote the marks %v, want %v", issue2, issue3, got, want)
	}
}

// TestTwoInputsThatMarkTheSameIssuesInOppositeOrdersBothCommit: ACME-1 is blocked by ACME-2, and
// ACME-2 by ACME-3. One transaction launches ACME-1's task run, which marks ACME-1. Before it goes
// on, a launch of ACME-2's task run, which marks ACME-2 and then its dependent ACME-1, runs on its
// own. Then the first transaction launches ACME-3's task run, which marks ACME-3 and then ACME-2,
// and commits. Where each mark took its row lock as it was made, the two would wait for each other
// in a cycle. Each takes its marks' row locks at commit in one order, so both commit.
func TestTwoInputsThatMarkTheSameIssuesInOppositeOrdersBothCommit(t *testing.T) {
	r := newWriterRig(t)
	r.block(issue1, issue2)
	r.block(issue2, issue3)
	r.clearMarks()
	tx, err := r.db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	if _, err := tx.Exec(t.Context(), launchOf, issue1); err != nil {
		t.Fatal(err)
	}
	other := make(chan error, 1)
	go func() {
		_, err := r.db.Pool.Exec(t.Context(), launchOf, issue2)
		other <- err
	}()
	var otherErr error
	settled := false
	for deadline := time.Now().Add(10 * time.Second); !settled && time.Now().Before(deadline); {
		select {
		case otherErr = <-other:
			settled = true
		case <-time.After(20 * time.Millisecond):
			if r.count(`select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'`) > 0 {
				deadline = time.Now()
			}
		}
	}
	if _, err := tx.Exec(t.Context(), launchOf, issue3); err != nil {
		t.Fatalf("the launch of %s after the launch of %s: %v", issue3, issue2, err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("the commit of the launches of %s and %s: %v", issue1, issue3, err)
	}
	if !settled {
		select {
		case otherErr = <-other:
		case <-time.After(10 * time.Second):
			t.Fatalf("the launch of %s did not end", issue2)
		}
	}
	if otherErr != nil {
		t.Fatalf("the launch of %s: %v", issue2, otherErr)
	}
	for _, issue := range []string{issue1, issue2, issue3} {
		if n := r.marks(issue); n != 1 {
			t.Fatalf("the two inputs left %d marks of %s, want one", n, issue)
		}
	}
}

// TestTheDependentsLookupReadsByIndex: beside 400 links, 1000 plans, 1000 merged pull requests that
// none of its issues reach, and 1000 bindings, issue links, launches and reports of those pull
// requests, verification_dependents answers ACME-2's dependents (ACME-1 by a link and a merge
// chain, ACME-3 by its plan) and reads at most 50 rows of each table, by its indexes: the links into
// an issue by issue_links_target, the plans that name it by workflow_nodes_plan_dependencies, its
// pull requests by pull_request_heads_issue_head, those that merged into them by
// pull_request_heads_merged_into, and the issues that read each of those as their own by the
// bindings' key, issue_external_links_url_lower, workflow_run_launches_placement_pull_request and
// workflow_run_reports_result_pull_request. A lookup that reads every row of a table reads more.
// The bulk load drops the marks it queued before it commits, so no fan-out runs on tables with no
// statistics yet.
func TestTheDependentsLookupReadsByIndex(t *testing.T) {
	r := newWriterRig(t)
	r.block(issue1, issue2)
	r.plan("plan-three", issue3, "1", `[{"id": "deliver", "child_issue": "`+issue2+`"}]`)
	r.landThrough(issue1)
	if err := pgx.BeginFunc(t.Context(), r.db.Pool, func(tx pgx.Tx) error {
		for _, statement := range []string{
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
			`insert into workflow_task_pull_requests (repo, number, issue_key, task_key)
				select lower('` + wRepo + `'), 1000 + g, 'ACME-' || (121 + g % 20), 'build' from generate_series(1, 1000) g`,
			`insert into issue_external_links (issue_key, url, kind)
				select 'ACME-' || (121 + g % 20), 'https://github.com/` + wRepo + `/pull/' || (1000 + g), 'github_pr' from generate_series(1, 1000) g`,
			`insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, placement)
				select 'ACME-' || (121 + g % 20), gen_random_uuid(), 1, 'build', 'implementer', 0, g, 'session-1', gen_random_uuid(),
					jsonb_build_object('repository', '` + wRepo + `', 'pull_request', 1000 + g)
				from generate_series(1, 1000) g`,
			`insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, result_pull_request)
				select issue_key, run_id, launch, 'done', 'pass', '` + head1 + `', '{}',
					jsonb_build_object('repository', placement ->> 'repository', 'number', placement -> 'pull_request')
				from workflow_run_launches where placement is not null`,
			`delete from verification_owed_pending`,
		} {
			if _, err := tx.Exec(t.Context(), statement); err != nil {
				return fmt.Errorf("%s: %w", strings.Join(strings.Fields(statement), " "), err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r.exec(`analyze issue_links, workflow_nodes, workflow_tuples, pull_request_heads, workflow_task_pull_requests,
		issue_external_links, workflow_run_launches, workflow_run_reports`)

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
	if err := walkPlan(explained[0].Plan, read, indexes); err != nil {
		t.Fatalf("%v:\n%s", err, raw)
	}
	for _, index := range []string{"issue_links_target", "workflow_nodes_plan_dependencies", "pull_request_heads_issue_head",
		"pull_request_heads_merged_into", "workflow_task_pull_requests_pkey", "issue_external_links_url_lower",
		"workflow_run_launches_placement_pull_request", "workflow_run_reports_result_pull_request"} {
		if !indexes[index] {
			t.Errorf("the lookup reads no index %s; it reads %v:\n%s", index, slices.Sorted(maps.Keys(indexes)), raw)
		}
	}
	for _, table := range []string{"issue_links", "workflow_nodes", "workflow_tuples", "pull_request_heads", "workflow_task_pull_requests",
		"issue_external_links", "workflow_run_launches", "workflow_run_reports"} {
		n, ok := read[table]
		if !ok {
			t.Errorf("the plan shows no read of %s:\n%s", table, raw)
		} else if n > 50 {
			t.Errorf("the lookup reads %.0f rows of %s, want at most 50, beside the rows it cannot reach:\n%s", n, table, raw)
		}
	}
}

func walkPlan(node map[string]any, read map[string]float64, indexes map[string]bool) error {
	if table, ok := node["Relation Name"].(string); ok {
		loops, ok := node["Actual Loops"].(float64)
		if !ok {
			return fmt.Errorf("the scan of %s shows no number of loops", table)
		}
		rows, ok := node["Actual Rows"].(float64)
		if !ok {
			return fmt.Errorf("the scan of %s shows no number of rows", table)
		}
		for _, key := range []string{"Rows Removed by Filter", "Rows Removed by Index Recheck"} {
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
			if err := walkPlan(child, read, indexes); err != nil {
				return err
			}
		}
	}
	return nil
}
