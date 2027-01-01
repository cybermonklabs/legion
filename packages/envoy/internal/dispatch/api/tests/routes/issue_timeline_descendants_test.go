//go:build testhooks

package routes_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestIssueTimelineDescendantsHaveIssueStatusAndViewerBoundNeeds(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	parent := tour.Issue(t)
	project, private := tour.ProjectOf(t, parent), tour.Project(t)
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, private)
	child := func(project, label string) string {
		t.Helper()
		issue := apitest.CreateIssue(t, tour.Handler, map[string]string{"project": project, "parent": parent.Key, "title": label}, "alice")
		tour.IssueDocument(t, issue.Key, "plan.md", fmt.Sprintf(":::plan_task{#child-work size=\"90\"}\n%s\n:::\n", label))
		return issue.Key
	}
	done := child(project, "Finished child work")
	open := child(project, "Open child work")
	hidden := child(private, "Private child work")
	testserver.UploadIssueDocument(t, tour.Handler, open, "plan.md", `:::plan_task{#child-work size="90"}
Open child work
:::

:::plan_task{#private-piece}
Author-only work
:::
`)
	closedAt := apitest.DatabaseClock(t, tour.Database).Add(-time.Minute)
	apitest.SeedExec(t, tour.Database, "date the successful child close", `update issues set status = 'done', closed_at = $2 where key = $1`, done, closedAt)
	var refs []string
	for _, key := range []string{open, done, hidden} {
		refs = append(refs, "dispatch://"+key+"/artifact/plan-md#b-child-work")
	}
	refs = append(refs, "dispatch://"+open+"/artifact/plan-md#b-private-piece")
	tour.IssueDocument(t, parent.Key, "plan.md", fmt.Sprintf(":::plan_task{#root-work size=\"120\" needs=\"%s\"}\nDo the parent work\n:::\n", strings.Join(refs, " ")))
	apitest.SeedExec(t, tour.Database, "set one child task's sight to its author",
		`update graph_nodes set visibility = 'author' where kind = 'block' and id = $1`, open+"/plan-md#private-piece")

	outside := timelineAnswer(t, tour, parent.Key, "bob")
	if len(outside.Tasks) != 3 || outside.Tasks[1].IssueKey != open || outside.Tasks[2].IssueKey != done || outside.OmittedTasks != 0 {
		t.Fatalf("want own work, open child and done child, with no hidden row or count: %+v", outside)
	}
	if !slices.Equal(outside.Tasks[0].Needs, []string{open + "/child-work", done + "/child-work"}) {
		t.Errorf("outside dependencies = %v", outside.Tasks[0].Needs)
	}
	for i, child := range outside.Tasks[1:] {
		if child.TaskStateKnown == nil || *child.TaskStateKnown || child.Estimate == nil || *child.Estimate != 90 ||
			!child.InPlan || string(child.DoneAt) != "null" || len(child.Runs) != 0 || len(child.Outputs) != 0 {
			t.Errorf("child must carry plan facts only: %+v", child)
		}
		if i == 0 && (child.IssueStatus != "triage" || child.IssueClosedAt != nil) ||
			i == 1 && (child.IssueStatus != "done" || child.IssueClosedAt == nil || !child.IssueClosedAt.Equal(closedAt)) {
			t.Errorf("child %d has the wrong issue status or close date: %+v", i, child)
		}
	}
	owner := timelineAnswer(t, tour, parent.Key, "alice")
	if len(owner.Tasks) != 5 || !slices.Contains(owner.Tasks[0].Needs, hidden+"/child-work") ||
		!slices.Contains(owner.Tasks[0].Needs, open+"/private-piece") {
		t.Fatalf("positive control: the owner can see the private child and need, got %+v", owner)
	}
}

func TestIssueTimelineDescendantQueryBudgetAndCap(t *testing.T) {
	t.Parallel()
	trace := &apitest.PoolStatements{}
	tour := testserver.NewRouteTourTracing(t, trace)
	parent := tour.Issue(t)
	project := tour.ProjectOf(t, parent)
	tour.IssueDocument(t, parent.Key, "plan.md", ":::plan_task{#own size=\"30\"}\nParent work\n:::\n")
	var plan strings.Builder
	for task := 1; task <= 10; task++ {
		fmt.Fprintf(&plan, ":::plan_task{#part-%d size=\"30\"}\nBuild part %d\n:::\n\n", task, task)
	}
	seed := func(first, last int) {
		t.Helper()
		apitest.SeedExec(t, tour.Database, "seed ten plan tasks per visible descendant", `with children as (
			insert into issues (key, project_key, number, title, status, parent_key, created_by, rank)
			select $1 || '-' || n, $1, n, 'Widget subassembly ' || n, 'todo', $2,
			       '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
			from generate_series($3::int, $4::int) n returning key
		), plans as (
			insert into artifacts (issue_key, project_key, slug, name, kind, role, created_by)
			select key, $1, 'plan-md', 'plan.md', 'doc', 'plan', '{"kind":"user","id":"alice"}'
			from children returning id
		)
		insert into artifact_versions (artifact_id, number, markdown) select id, 1, $5 from plans`, project, parent.Key, first, last, plan.String())
	}
	measure := func(want, omitted int) (int, time.Duration) {
		t.Helper()
		var clocks []time.Duration
		var statements int
		for trial := range 6 {
			request := timelineRequest(t, parent.Key, "alice")
			before := trace.Count()
			start := time.Now()
			response := tour.Serve(request.WithContext(context.WithValue(request.Context(), apitest.CountedRead{}, true)))
			elapsed := time.Since(start)
			answer := apitest.DecodeBody[timelineTestAnswer](t, apitest.WantStatus(t, "read timeline descendant budget", response, 200))
			if len(answer.Tasks) != want || answer.OmittedTasks != omitted || answer.Tasks[0].Key != "own" {
				t.Fatalf("tasks = %d, omitted = %d, want %d and %d with parent first", len(answer.Tasks), answer.OmittedTasks, want, omitted)
			}
			if trial == 0 {
				continue
			}
			clocks = append(clocks, elapsed)
			statements = len(slices.DeleteFunc(trace.Since(before), func(statement apitest.DrivenStatement) bool { return !statement.Marked }))
		}
		slices.Sort(clocks)
		t.Logf("%d visible tasks in response, %d omitted: %d SQL statements, median %v", want, omitted, statements, clocks[len(clocks)/2])
		return statements, clocks[len(clocks)/2]
	}
	_, baseline := measure(1, 0)
	seed(2, 2)
	one, _ := measure(11, 0)
	seed(3, 61)
	sixty, total := measure(601, 0)
	if one == 0 || one != sixty {
		t.Errorf("statements for 1 and 60 descendants = %d and %d, want the same nonzero count", one, sixty)
	}
	t.Logf("60 descendants added %v over no descendants", total-baseline)
	seed(62, 102)
	apitest.SeedExec(t, tour.Database, "move the first child to the closed bucket", `update issues set status = 'done', closed_at = now() where key = $1 || '-2'`, project)
	measure(1000, 11)
	full := timelineAnswer(t, tour, parent.Key, "alice")
	if slices.ContainsFunc(full.Tasks, func(task timelineTestTask) bool { return task.IssueKey == project+"-2" }) {
		t.Error("the closed child's tasks displaced tasks of open descendants")
	}
	private := tour.Project(t)
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, private)
	hidden := apitest.CreateIssue(t, tour.Handler, map[string]string{"project": private, "parent": parent.Key, "title": "Private subassembly"}, "alice")
	tour.IssueDocument(t, hidden.Key, "plan.md", plan.String())
	owner, outsider := timelineAnswer(t, tour, parent.Key, "alice"), timelineAnswer(t, tour, parent.Key, "bob")
	if owner.OmittedTasks != 21 || outsider.OmittedTasks != 11 ||
		slices.ContainsFunc(outsider.Tasks, func(task timelineTestTask) bool { return task.IssueKey == hidden.Key }) {
		t.Errorf("private child's ten tasks should affect only its owner's count, got owner %d and outsider %d", owner.OmittedTasks, outsider.OmittedTasks)
	}
}
