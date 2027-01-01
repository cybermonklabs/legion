//go:build testhooks

package legion_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

func TestVerifiedCloseUsesTheProtectedDeliveryForAfterMergeChecks(t *testing.T) {
	const joiner = apitest.SettlementPull + 100
	own, intermediate, joined := strings.Repeat("a", 40), strings.Repeat("c", 40), strings.Repeat("d", 40)
	for _, tc := range []struct {
		name                  string
		joins, joinerMerged   bool
		subject, refusedMerge string
		offDefault, renamed   bool
		newerIncomplete       bool
	}{
		{name: "a direct delivery checks its own protected merge", subject: own},
		{name: "the original repository was renamed", subject: own, renamed: true},
		{name: "a newer incomplete original holds the close across rename", renamed: true, newerIncomplete: true},
		{name: "a merged-through input checks the joiner's delivered merge", joins: true, joinerMerged: true, subject: joined},
		{name: "an intermediate merge is refused", joins: true, joinerMerged: true, subject: joined, refusedMerge: intermediate},
		{name: "an unproven delivery holds the close", joins: true},
		{name: "a merge outside the recorded default branch holds the close", offDefault: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := testserver.NewTaskWorkflowRig(t)
			f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
			rig.HoldSettlementRepository(t)
			apitest.WantStatus(t, "register the merging task",
				f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, map[string]any{
					"source": "default", "generation": 1,
					"tasks": []map[string]any{{"id": "input", "role": "implementer", "merges": true}},
				}), http.StatusOK)
			if _, err := f.Database.Pool.Exec(t.Context(), `
				insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, strings.Repeat("b", 40)); err != nil {
				t.Fatal(err)
			}
			apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, "open", f.Issue.Key)
			apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
			if _, err := f.Database.Pool.Exec(t.Context(), `update pull_request_heads set attribution_complete = true
				where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull); err != nil {
				t.Fatal(err)
			}
			implementer := f.Worker(t, "session-production-input")
			input := f.Take(t, "input", f.Team)
			f.ReportFor(t, input, f.Confirm(t, input, f.Team, implementer), implementer, report.Facts{
				Summary: "Work published", Body: "{}", Commit: apitest.TaskWorkflowHead,
				PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull},
			})

			// GitHub's facts: the input lands on main, at its own merge or at a commit that is the
			// head of the joiner it merged through; the joiner is merged into main or still open.
			if tc.offDefault {
				apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, "release", own)
			} else if !tc.joins {
				apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, "main", own)
			} else {
				apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, "main", intermediate)
				if tc.joinerMerged {
					apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, joiner, intermediate, "", "main", joined)
				} else {
					apitest.WriteHead(t, f.Database, apitest.SettlementRepo, joiner, intermediate, "open", "")
				}
			}
			repository := apitest.SettlementRepo
			if tc.renamed {
				repository = "acme/widgets-renamed"
				apitest.SeedExec(t, f.Database, "record the original pull at the provider's renamed repository", `update pull_request_heads
					set repo = $3 where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull, repository)
				apitest.SeedExec(t, f.Database, "read the default branch of the renamed original repository", `insert into merge_window_repositories
					(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', $2, '{}', now())`, repository, strings.Repeat("b", 40))
			}
			apitest.VerifyFixturePullRepository(t, f.Database, repository, apitest.SettlementPull)
			if tc.newerIncomplete {
				apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, "main", own)
				apitest.SeedExec(t, f.Database, "record a newer original-name read without a pull ID", `
					update pull_request_heads original
					set pull_repository_id = renamed.pull_repository_id, pull_request_id = null,
						event_at = renamed.event_at + interval '1 second',
						checked_at = renamed.event_at + interval '1 second'
					from pull_request_heads renamed
					where original.repo = $1 and renamed.repo = $2 and original.number = $3 and renamed.number = $3`,
					apitest.SettlementRepo, repository, apitest.SettlementPull)
			}
			apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "verification.md", ownCheckAfterMerge)

			productionSlots := func() []workflowstore.TaskSlot {
				var slots []workflowstore.TaskSlot
				for _, slot := range f.Workflow(t).Tasks {
					if strings.HasPrefix(slot.Key, "generated/production/") {
						slots = append(slots, slot)
					}
				}
				return slots
			}
			close := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
			if tc.subject == "" {
				if slots := productionSlots(); len(slots) != 0 {
					t.Fatalf("an undelivered input exposed an automatic tester: %+v", slots)
				}
				if row := apitest.TaskAttemptIn(t, f.Workflow(t), input); row.Delivered {
					t.Fatalf("an input whose joiner is still open counts as delivered: %+v", row)
				}
				reason := "waiting for the protected merge"
				if tc.offDefault || tc.newerIncomplete {
					reason = "default branch with a merge commit"
				}
				testserver.WantCloseRefused(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)),
					apicode.CloseDeliveryMissing, "input", reason)
				if state := close.CloseState(t, close.Daemon); state.State != "open" || close.Events(t, "issue.closed") != 0 {
					t.Fatalf("an unproven delivery let the issue close: %+v", state)
				}
				return
			}
			if row := apitest.TaskAttemptIn(t, f.Workflow(t), input); !row.Delivered {
				t.Fatalf("the protected merge did not deliver the input: %+v", row)
			}
			if slots := productionSlots(); len(slots) != 0 {
				t.Fatalf("a delivered input exposed an automatic tester: %+v", slots)
			}
			testserver.WantCloseRefused(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)), apicode.CloseCheckPending, "k1")
			if tc.renamed {
				state := close.CloseState(t, close.Daemon)
				if len(state.Blockers) != 1 || state.Blockers[0].Rule != apicode.CloseCheckPending.Name() ||
					!slices.Equal(state.Blockers[0].Keys, []string{"k1"}) {
					t.Fatalf("the renamed repository's verified delivery has blockers %+v, want only k1 pending", state.Blockers)
				}
				return
			}
			if tc.refusedMerge != "" {
				apitest.SeedExec(t, f.Database, "confirm the intermediate merge does not contain the terminal merge", `insert into commit_holds
					(repo, commit_sha, merge_sha, holds, checked_at) values ($1, $2, $3, false, now())`,
					repository, tc.refusedMerge, tc.subject)
				recordPassAt(t, f, "k1", tc.refusedMerge, func(w http.ResponseWriter, _ *http.Request) {
					core.WriteJSON(w, http.StatusOK, map[string]any{"status": "behind"})
				})
				testserver.WantCloseRefused(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)), apicode.CloseCheckPending, "k1")
			}
			recordPassAt(t, f, "k1", apitest.TaskWorkflowHead, func(w http.ResponseWriter, _ *http.Request) {
				core.WriteJSON(w, http.StatusOK, map[string]any{"status": "diverged"})
			})
			testserver.WantCloseRefused(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)), apicode.CloseCheckPending, "k1")
			passAfterMerge(t, f, "k1", tc.subject)
			requireVerifiedCloseOnce(t, close)
		})
	}
}
