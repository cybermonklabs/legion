//go:build testhooks

package issues_test

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

const nextChangeVerification = ":::check{#k0 when=\"before_merge\"}\nThe change passes its tests.\n:::\n\n" +
	":::check{#k1 when=\"after_merge\"}\nThe merged code answers on the default branch.\n:::\n"

// TestAnIssueClosesOnlyAfterItsNextChangeMergesAndItsChecksPassAtThatMerge runs one issue through
// two merges. After the first merge the after-merge check has no pass, so the issue stays open and
// its close state names that check. A fail of that check holds the close and stands as a defect of
// the open issue. The architect plans the next change of the same issue to fix that defect, while
// the merged work stays delivered. While the next change is open, a standing pass of each check
// closes nothing: the open change and the defect it fixes are the holds. Its merge settles the
// defect and makes the after-merge pass at a commit before it count no more, and the issue closes
// once that check passes at a commit that holds the second merge. A fail after the close reopens
// nothing and stays on the closed issue as a defect, which a person's reopen then shows in the
// close state.
func TestAnIssueClosesOnlyAfterItsNextChangeMergesAndItsChecksPassAtThatMerge(t *testing.T) {
	t.Parallel()
	const (
		h1 = apitest.HeadCommit
		h2 = apitest.NewHeadCommit
		m1 = apitest.AfterMergeM
		c0 = apitest.AfterMergeC0
		c1 = apitest.AfterMergeC1
		c2 = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"
		m2 = "b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0"
		c3 = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
		c4 = "c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4"
	)
	rig, github := testserver.NewAfterMergeCloseRig(t, "VDONE")
	rig.ApproveVerification(t, nextChangeVerification)
	github.Carry("main", c0, m1, c1, c2)
	github.Hold(m1, c1, c2)
	pull := func(number int) string {
		return fmt.Sprintf(`{"repository":%q,"number":%d}`, apitest.CloseRepo, number)
	}
	record := func(check, verdict, commit string) string {
		t.Helper()
		return testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, check, "tester", verdict, commit)
	}
	type blocked struct {
		code apicode.Code
		keys []string
	}
	wantOpen := func(stage string, want ...blocked) {
		t.Helper()
		response := rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t))
		if response.Code == http.StatusOK {
			t.Fatalf("%s: the close was taken (%s), want it refused for %+v", stage, response.Body.String(), want)
		}
		testserver.WantCloseRefused(t, response, want[0].code, want[0].keys...)
		state := rig.CloseState(t, rig.Daemon)
		matches := len(state.Blockers) == len(want)
		for i := 0; matches && i < len(want); i++ {
			matches = state.Blockers[i].Rule == want[i].code.Name() && slices.Equal(state.Blockers[i].Keys, want[i].keys)
		}
		if !matches {
			t.Fatalf("%s: the close state has blockers %+v, want exactly %+v", stage, state.Blockers, want)
		}
		if status := rig.Status(t); status == "done" {
			t.Fatalf("%s: the refused issue is %s", stage, status)
		}
	}

	apitest.WantStatus(t, "plan the work", rig.PutPlan(t, uuid.NewString(), map[string]any{"tasks": []any{
		apitest.CloseTask("work", map[string]any{"merges": true})}}), http.StatusOK)
	rig.SeedAttemptAt(t, "work", uuid.NewString(), uuid.NewString(), pull(70), h1)
	record("k0", "pass", h1)
	rig.ProtectedMergeAt(t, 70, h1, m1)
	wantOpen("after the first merge", blocked{apicode.CloseCheckPending, []string{"k1"}})

	failed := record("k1", "fail", c1)
	wantOpen("after a fail of the after-merge check at a commit that holds the merge", blocked{apicode.CloseCheckFailed, []string{"k1"}},
		blocked{apicode.CloseDefectOpen, []string{failed}})

	apitest.WantStatus(t, "plan the next change of the same issue", rig.PutPlan(t, uuid.NewString(), map[string]any{"tasks": []any{
		apitest.CloseTask("work", map[string]any{"merges": true}), apitest.CloseTask("next", map[string]any{"merges": true, "fixes_defect": failed})}}), http.StatusOK)
	workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.Database.Pool, rig.Issue)
	if err != nil {
		t.Fatalf("read the workflow of %s: %v", rig.Issue, err)
	}
	if work := workflow.Slot("default/work"); work == nil || work.Ready || workflow.TaskCloseMerge(work) != m1 {
		t.Fatalf("the merged work came back with the next change: %+v", work)
	}
	apitest.WriteHead(t, rig.Database, apitest.CloseRepo, 71, h2, "open", rig.Issue)
	apitest.VerifyFixturePullRepository(t, rig.Database, apitest.CloseRepo, 71)
	rig.SeedAttemptAt(t, "next", uuid.NewString(), uuid.NewString(), pull(71), h2)
	record("k0", "pass", h2)
	record("k1", "pass", c2)
	rig.PassStands(t, "k0", model.PassStandsYes)
	rig.PassStands(t, "k1", model.PassStandsYes)
	open := fmt.Sprintf("%s#%d", apitest.CloseRepo, 71)
	wantOpen("while the next change is open", blocked{apicode.ClosePullRequestOpen, []string{open}},
		blocked{apicode.CloseDeliveryMissing, []string{"next"}}, blocked{apicode.CloseDefectOpen, []string{failed}})

	github.Carry("main", m2, c3, c4)
	github.Hold(m2, c3, c4)
	rig.ProtectedMergeAt(t, 71, h2, m2)
	wantOpen("after the second merge, with the after-merge pass at a commit before it", blocked{apicode.CloseCheckPending, []string{"k1"}})

	record("k1", "pass", c3)
	testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
	if closed, status := rig.Events(t, "issue.closed"), rig.Status(t); closed != 1 || status != "done" {
		t.Fatalf("the verified close wrote %d issue.closed events and left the issue %s, want one and done", closed, status)
	}

	late := record("k1", "fail", c4)
	if reopened, closed, status := rig.Events(t, "issue.reopened"), rig.Events(t, "issue.closed"), rig.Status(t); reopened != 0 || closed != 1 || status != "done" {
		t.Fatalf("the fail after the close left %d reopens, %d closes and status %s, want none, one and done", reopened, closed, status)
	}
	retained, err := core.RetainedCheckDefects(t.Context(), rig.Database.Pool, rig.Issue, nil, false)
	if err != nil || len(retained) != 1 || retained[0].Key != late {
		t.Fatalf("the closed issue retains defects %+v (%v), want the late fail %s", retained, err, late)
	}
	apitest.WantStatus(t, "a person reopens the issue", apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v1/issues/"+rig.Issue,
		map[string]any{"status": "in_progress"}, "alice"), http.StatusOK)
	if state := rig.CloseState(t, rig.Daemon); !slices.ContainsFunc(state.Blockers, func(blocker issuekit.IssueCloseBlockerForTest) bool {
		return blocker.Rule == apicode.CloseDefectOpen.Name() && slices.Equal(blocker.Keys, []string{late})
	}) {
		t.Fatalf("the reopened issue's close state has blockers %+v, want the late fail %s as an open defect", state.Blockers, late)
	}
}
