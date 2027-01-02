//go:build testhooks

package closes_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// TestASharedCheckIdentifierPreservesTheCoverageOfEachDelivery closes an issue whose two tasks each delivered a
// merge, under one required check. Each pass of the check tested a build that contains one of the two merges and
// not the other. While the only pass misses a delivery, the close stays refused for that delivery; once each
// delivery has a pass of its own, the close counts both covered, whichever pass came last.
func TestASharedCheckIdentifierPreservesTheCoverageOfEachDelivery(t *testing.T) {
	t.Parallel()
	for _, when := range []string{"after_merge", "default_branch"} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name, project string
				laterFirst    bool
			}{
				{name: "the earlier delivery's pass first", project: "VCLSE"},
				{name: "the later delivery's pass first", project: "VCLSL", laterFirst: true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					type delivered struct {
						task, build string
						subject     issuekit.IssueCloseCheckDelivery
					}
					earlier := delivered{task: "earlier", build: strings.Repeat("b1", 20), subject: issuekit.IssueCloseCheckDelivery{
						Check: "k1", Repository: apitest.CloseRepo, PullRequest: 70, MergeCommit: strings.Repeat("c", 40),
					}}
					later := delivered{task: "later", build: strings.Repeat("b2", 20), subject: issuekit.IssueCloseCheckDelivery{
						Check: "k1", Repository: apitest.CloseRepo, PullRequest: 71, MergeCommit: apitest.MergeCommit,
					}}
					rig := testserver.NewCloseRigWithComparison(t, tc.project, func(base, head string) (int, string) {
						if base == "main" {
							return http.StatusOK, "behind"
						}
						return http.StatusOK, "diverged"
					})
					rig.ApproveVerification(t, ":::check{#k1 when=\""+when+"\"}\nExercise the delivered work.\n:::\n")
					apitest.WantStatus(t, "select two separately delivered tasks", rig.PutPlan(t, uuid.NewString(), map[string]any{"tasks": []any{
						apitest.CloseTask(earlier.task, map[string]any{"merges": true}),
						apitest.CloseTask(later.task, map[string]any{"merges": true}),
					}}), http.StatusOK)
					for _, d := range []delivered{earlier, later} {
						rig.SeedAttempt(t, d.task, uuid.NewString(), uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":%d}`, d.subject.Repository, d.subject.PullRequest))
						apitest.WriteKnownMergeOnBase(t, rig.Database, d.subject.Repository, d.subject.PullRequest, apitest.HeadCommit, rig.Issue, "main", d.subject.MergeCommit)
						apitest.VerifyFixturePullRepository(t, rig.Database, d.subject.Repository, d.subject.PullRequest)
					}
					apitest.SeedExec(t, rig.Database, "order the two protected merges", `update pull_request_heads set merged_at = merged_at - interval '1 hour'
						where repo = $1 and number = $2`, earlier.subject.Repository, earlier.subject.PullRequest)
					apitest.SeedExec(t, rig.Database, "record that each build contains one merge alone", `insert into commit_holds
						(repo, commit_sha, merge_sha, holds, checked_at) values ($1, $2, $3, true, now()), ($1, $2, $5, false, now()),
						($1, $4, $5, true, now()), ($1, $4, $3, false, now())`,
						apitest.CloseRepo, earlier.build, earlier.subject.MergeCommit, later.build, later.subject.MergeCommit)
					workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.Database.Pool, rig.Issue)
					if err != nil || workflow == nil {
						t.Fatalf("read both delivered attempts: %v", err)
					}
					for _, d := range []delivered{earlier, later} {
						if slot := workflow.Slot("default/" + d.task); slot == nil || workflow.TaskCloseMerge(slot) != d.subject.MergeCommit {
							t.Fatalf("fixture did not deliver %s at %s: %+v", d.task, d.subject.MergeCommit, slot)
						}
					}
					first, second := earlier, later
					if tc.laterFirst {
						first, second = later, earlier
					}
					rig.Record(t, "k1", "pass", first.build)
					testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.CloseCheckPending, "k1")
					only := rig.CloseState(t, rig.Daemon)
					if only.State != "open" || rig.Events(t, "issue.closed") != 0 || len(only.Blockers) != 1 ||
						only.Blockers[0].Rule != apicode.CloseCheckPending.Name() || !slices.Equal(only.Blockers[0].Checks, []issuekit.IssueCloseCheckDelivery{second.subject}) {
						t.Fatalf("with the only pass of k1 at %s, which lacks merge %s of pull request %d: close state %+v, want k1 pending for that delivery alone",
							first.build, second.subject.MergeCommit, second.subject.PullRequest, only)
					}
					rig.Record(t, "k1", "pass", second.build)
					both := rig.CloseState(t, rig.Daemon)
					builds := map[int]string{earlier.subject.PullRequest: earlier.build, later.subject.PullRequest: later.build}
					var held []string
					for _, blocker := range both.Blockers {
						for _, subject := range blocker.Checks {
							held = append(held, fmt.Sprintf("pull request %d (merge %s) by %s although its own pass at %s stands",
								subject.PullRequest, subject.MergeCommit, blocker.Rule, builds[subject.PullRequest]))
						}
					}
					if len(held) != 0 {
						t.Fatalf("with a pass of k1 at a build of each delivery, the close still holds %s", strings.Join(held, "; "))
					}
					if both.State != "open" || len(both.Blockers) != 0 {
						t.Fatalf("with a pass of k1 at a build of each delivery: close state %+v, want open with no blockers", both)
					}
					request, revision := uuid.NewString(), rig.Revision(t)
					closed := rig.Close(t, rig.Daemon, request, revision)
					testserver.WantClosed(t, closed, core.CloseOutcomeClosedForTest)
					replayed := rig.Close(t, rig.Daemon, request, revision)
					if replayed.Code != closed.Code || replayed.Body.String() != closed.Body.String() || rig.Events(t, "issue.closed") != 1 {
						t.Fatalf("the verified close did not replay its single transition: close %d %s, replay %d %s", closed.Code, closed.Body, replayed.Code, replayed.Body)
					}
				})
			}
		})
	}
}
