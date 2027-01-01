//go:build testhooks

// issue_as_of_hooks_test.go holds the third part (issue_as_of_test.go): the task count, which the
// read at a cut counts again where no stamp of this build's rule vouches for the stored one.
package issuelists_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/issuestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// TestAReadAtACutCountsAgainACountStampedByAnotherRule: the spec's latest version holds a box that
// opens a heading and an ordinary task, and a build that reads task items by another rule, one
// that takes the heading's box for a task, has counted that version 1/2 and stamped the count with
// the version and its own rule. The present read and listing answer the stored count. The read and
// the listing at a cut after that version count the version again by this build's rule
// (docs.TaskProgressRule), 0/1: the count and its stamp name the version, but a stamp vouches for a
// count only where it names this build's rule too (docs.TaskProgressDrift, tasksAtTheCutStatement).
// Version 1 counts 1/3, so a read that counted it again could not answer 0/1.
//
// Control: with the rule left out of the stamp test of the read at a cut, that read trusts the
// stamp, answers the stored 1/2, and this test fails on it.
func TestAReadAtACutCountsAgainACountStampedByAnotherRule(t *testing.T) {
	t.Parallel()
	handler, database, settle := issuestest.NewIssueAtCutServer(t)
	const project, otherRule = "ASTR", "heading-task-markers-v0"
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{"key": project, "name": "A count of another rule"}, "alice")
	issue := apitest.AsOfIssue(t, handler, map[string]any{"project": project, "title": "Counted by another rule", "spec": "- [x] one\n- [ ] two\n- [ ] three\n"})
	settle()
	version := seedStoredVersionThroughHook(t, handler, issue.PrimaryArtifactID, map[string]any{"markdown": "- # [x] words\n- [ ] ordinary task\n"})
	settle()
	tag, err := database.Pool.Exec(t.Context(), `
		with counted as (
			update issues set tasks_done = 1, tasks_total = 2 where key = $1 and tasks_version = $2
			returning key, tasks_version
		)
		update issue_task_progress_rules r set rule = $3
		from counted where r.issue_key = counted.key and r.counted_version = counted.tasks_version
	`, issue.Key, version, otherRule)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("write the count of version %d by rule %s: %v (%d stamps written, want 1)", version, otherRule, err, tag.RowsAffected())
	}
	requireOtherRuleCount := func(when string) {
		t.Helper()
		var done, total, counted, latest, stamped int
		var rule string
		var drifted bool
		if err := database.Pool.QueryRow(t.Context(), `
			select i.tasks_done, i.tasks_total, i.tasks_version,
			       (select max(v.number) from artifacts a join artifact_versions v on v.artifact_id = a.id
			        where a.issue_key = i.key and a.is_primary),
			       r.counted_version, r.rule, `+docs.TaskProgressDrift+`
			from issues i join issue_task_progress_rules r on r.issue_key = i.key
			where i.key = $1
		`, issue.Key).Scan(&done, &total, &counted, &latest, &stamped, &rule, &drifted); err != nil {
			t.Fatalf("read the stored count and its stamp %s: %v", when, err)
		}
		if done != 1 || total != 2 || counted != version || latest != version || stamped != version || rule != otherRule || !drifted {
			t.Fatalf("%s the stored count is %d/%d of version %d (latest %d), stamped %d by rule %q (drift %t); want 1/2 of version %d, the latest, stamped with it by %q, and drift",
				when, done, total, counted, latest, stamped, rule, drifted, version, otherRule)
		}
	}
	requireOtherRuleCount("before the reads,")

	listTarget := "/api/v1/issues?" + url.Values{"project": {project}}.Encode()
	apitest.WantCount(t, "the present read", apitest.ProgressOf(t, handler, issue.Key).Tasks, 1, 2)
	apitest.WantCount(t, "the present list", issuestest.ListedTasks(t, handler, listTarget, issue.Key), 1, 2)
	cut := apitest.DatabaseCut(t, database)
	read, _ := issuestest.ReadAsAlice[struct {
		Progress model.IssueProgress `json:"progress"`
	}](t, handler, testserver.WithAsOf(t, "/api/v1/issues/"+issue.Key, cut))
	apitest.WantCount(t, "the read at the cut", read.Progress.Tasks, 0, 1)
	apitest.WantCount(t, "the list at the cut", issuestest.ListedTasks(t, handler, testserver.WithAsOf(t, listTarget, cut), issue.Key), 0, 1)
	requireOtherRuleCount("after the reads,")
}
