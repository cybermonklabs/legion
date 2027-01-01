//go:build testhooks

package issuestate_test

import (
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// closeInputsChanged is the issue event a write that changes an input of the close check records
// on each issue whose close stands refused, so the daemon's project stream wakes a pass for it.
const closeInputsChanged = "issue.close_inputs_changed"

// inputsCloseRig is a verified-close rig whose GitHub answers that main lacks the merge commit while
// lacksMerge is set, and whose server stores CI records through ci when ci is not nil.
type inputsCloseRig struct {
	testserver.CloseRig
	lacksMerge *atomic.Bool
}

func newInputsCloseRig(t *testing.T, project string, ci *apitest.CiRecordRig) inputsCloseRig {
	t.Helper()
	lacksMerge := &atomic.Bool{}
	options, _ := testserver.ResultsGitHubCountedOptions(t, map[string]bool{apitest.CloseRepo: true}, nil, "main", func(base, head string) (int, string) {
		if base == "main" && head == apitest.MergeCommit && !lacksMerge.Load() {
			return http.StatusOK, "behind"
		}
		return http.StatusOK, "diverged"
	})
	options.CiRecord = ci
	broker := ciphertokentest.NewStubBroker(t)
	options.BrokerTokens = apitest.StubBrokerTokens(t, broker)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	tour := &testserver.RouteTour{Handler: handler, Database: database, Served: served, BrokerTokens: broker}
	issue := testserver.IssueInRepository(t, handler, project, apitest.CloseRepo, "A verified close")
	apitest.SeedExec(t, database, "the default branch of "+apitest.CloseRepo,
		`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', 'base', '{}', now()) on conflict (repo) do nothing`, apitest.CloseRepo)
	caller := testserver.NewBrokerCaller(t)
	token := "a-close-daemon-token-" + project
	tour.BrokerSays(token, testserver.LiveDaemonTokenOf(caller.Jkt, project))
	return inputsCloseRig{
		CloseRig:   testserver.CloseRig{RouteTour: tour, Project: project, Issue: issue.Key, Daemon: testserver.TourCaller{Token: token, Broker: caller}},
		lacksMerge: lacksMerge,
	}
}

// daemonRequest is the request id the daemon sends for a close of the issue at revision: one id
// per revision (requestSettledTaskClose), so it sends a new request only at a new revision.
func (rig inputsCloseRig) daemonRequest(revision int) string {
	return uuid.NewSHA1(uuid.NameSpaceURL, fmt.Appendf(nil, "task/%s/%d", rig.Issue, revision)).String()
}

// refusedPending closes the issue as the daemon does at its revision and wants the close refused
// CLOSE_CHECK_PENDING for check. It returns the revision of the refusal.
func (rig inputsCloseRig) refusedPending(t *testing.T, check string) int {
	t.Helper()
	revision := rig.Revision(t)
	testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, rig.daemonRequest(revision), revision), apicode.CloseCheckPending, check)
	if events := rig.Events(t, closeInputsChanged); events != 0 {
		t.Fatalf("premise: the refused close recorded %d %s events on %s, want none", events, closeInputsChanged, rig.Issue)
	}
	return revision
}

// wantWoken wants the write after the refusal at revision to have recorded one close-inputs event
// on the issue, which moves its revision, so the daemon's project stream wakes a pass that sends a
// new request. That new request closes the issue, so the write did remove the last hold.
func (rig inputsCloseRig) wantWoken(t *testing.T, revision int, input string) {
	t.Helper()
	rig.settles(t)
	moved, events := rig.Revision(t), rig.Events(t, closeInputsChanged)
	if moved == revision {
		t.Errorf("after the %s write and the check-states settler, %s stays at revision %d, where its close was refused: no issue event wakes the daemon's pass", input, rig.Issue, revision)
	}
	if events != 1 {
		t.Errorf("the %s write left %d %s events on %s, want one", input, events, closeInputsChanged, rig.Issue)
	}
	testserver.WantClosed(t, rig.Close(t, rig.Daemon, rig.daemonRequest(moved), moved), core.CloseOutcomeClosedForTest)
}

func (rig inputsCloseRig) patchProject(t *testing.T, body map[string]any, bearer string) {
	t.Helper()
	if response := apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v2/projects/"+rig.Project, body, bearer); response.Code != http.StatusOK {
		t.Fatalf("PATCH project %s with %v: %d %s", rig.Project, body, response.Code, response.Body.String())
	}
}

// A live after_merge check with no result holds the close while the criteria gate is off. Turning
// the gate on with no approved Verification lifts it: no check counts.
func TestAGatedStepsWriteWakesTheIssueWhoseCloseItLifts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, project string
		lift          func(t *testing.T, rig inputsCloseRig)
	}{
		{name: "v1 PUT by the daemon", project: "VCIWA", lift: func(t *testing.T, rig inputsCloseRig) {
			apitest.PublishGatedSteps(t, rig.Handler, rig.Project, []string{model.GatedStepCriteria})
		}},
		{name: "v2 PATCH by the daemon", project: "VCIWB", lift: func(t *testing.T, rig inputsCloseRig) {
			rig.patchProject(t, map[string]any{"gated_steps": []string{model.GatedStepCriteria},
				"actor": map[string]any{"kind": "session", "id": apitest.TourSession}}, "agent-token")
		}},
		{name: "v2 PATCH by a person", project: "VCIWC", lift: func(t *testing.T, rig inputsCloseRig) {
			rig.patchProject(t, map[string]any{"gated_steps": []string{model.GatedStepCriteria}}, "alice")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newInputsCloseRig(t, tc.project, nil)
			apitest.PublishGatedSteps(t, rig.Handler, rig.Project, []string{})
			rig.Verification(t, gatedAfterMergeCheck)
			rig.ProtectedMerge(t, 70)
			revision := rig.refusedPending(t, "k1")
			tc.lift(t, rig)
			rig.wantWoken(t, revision, "gated steps")
		})
	}
}

// An issue with no repository of its own takes its project's default repository. A default_branch
// check whose pass is at a merge commit of another repository holds the close; naming that
// repository as the default lifts it.
func TestADefaultRepositoryWriteWakesTheIssueWhoseCloseItLifts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, project string
		before        any
	}{
		{name: "from none", project: "VCIWE", before: nil},
		{name: "from another repository", project: "VCIWI", before: "acme/elsewhere"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newInputsCloseRig(t, tc.project, nil)
			apitest.PublishGatedSteps(t, rig.Handler, rig.Project, []string{model.GatedStepCriteria})
			rig.ApproveVerification(t, apitest.CloseDocumentCheck)
			rig.ProtectedMerge(t, 70)
			rig.Record(t, "d1", "pass", apitest.MergeCommit)
			apitest.SeedExec(t, rig.Database, "the issue has no repository of its own", `update issues set repo = null where key = $1`, rig.Issue)
			testserver.SetDefaultRepository(t, rig.Handler, rig.Project, tc.before)
			revision := rig.refusedForChecks(t)
			testserver.SetDefaultRepository(t, rig.Handler, rig.Project, apitest.CloseRepo)
			rig.wantWoken(t, revision, "default repository")
		})
	}
}

// A CI check whose head has no CI evidence holds the close of a merged issue. Its evidence at the
// merged pull request's head lifts it.
func TestCIEvidenceOnAMergedHeadWakesTheIssueWhoseCloseItLifts(t *testing.T) {
	t.Parallel()
	ci := apitest.NewCIRecordRig(t)
	rig := newInputsCloseRig(t, "VCIWF", ci)
	apitest.PublishGatedSteps(t, rig.Handler, rig.Project, []string{})
	rig.Verification(t, apitest.CiCheckBlock("k1", apitest.CiCheckKept))
	rig.ProtectedMerge(t, 70)
	revision := rig.refusedPending(t, "k1")
	apitest.DeliverCIRuns(t, ci, apitest.CloseRepo, apitest.HeadCommit, []map[string]any{apitest.CompletedRun(20, apitest.CiCheckRun, "success")})
	rig.wantWoken(t, revision, "CI evidence")
}

// A stored no for the merge commit on main, stored as a writer's read stores it, holds the close.
// Once it is older than BranchCommitStaleAfter, another read asks GitHub again and stores its yes,
// which lifts it.
func TestAStoredBranchAnswerWakesTheIssueWhoseCloseItLifts(t *testing.T) {
	t.Parallel()
	rig := newInputsCloseRig(t, "VCIWG", nil)
	apitest.PublishGatedSteps(t, rig.Handler, rig.Project, []string{model.GatedStepCriteria})
	rig.ApproveVerification(t, apitest.CloseDocumentCheck)
	rig.ProtectedMerge(t, 70)
	rig.Record(t, "d1", "pass", apitest.MergeCommit)
	rig.lacksMerge.Store(true)
	rig.storesBranchAnswer(t, false)
	revision := rig.refusedPending(t, "d1")
	rig.lacksMerge.Store(false)
	rig.agesBranchAnswers(t)
	apitest.ReadResults(t, rig.Handler, rig.Issue)
	if yes := apitest.CountRows(t, rig.Database, `select count(*) from branch_commits where sha = $1 and on_branch`, apitest.MergeCommit); yes != 1 {
		t.Fatalf("premise: the read stored %d yes answers for the merge commit, want one", yes)
	}
	rig.wantWoken(t, revision, "branch answer")
}

// A branch answer that stays as it was changes no close input: a writer's read that stores the same
// no again owes no mark, so the refused close records no event.
func TestTheSameBranchAnswerAgainWakesNoIssue(t *testing.T) {
	t.Parallel()
	rig := newInputsCloseRig(t, "VCIWH", nil)
	apitest.PublishGatedSteps(t, rig.Handler, rig.Project, []string{model.GatedStepCriteria})
	rig.ApproveVerification(t, apitest.CloseDocumentCheck)
	rig.ProtectedMerge(t, 70)
	rig.Record(t, "d1", "pass", apitest.MergeCommit)
	rig.lacksMerge.Store(true)
	rig.storesBranchAnswer(t, false)
	revision := rig.refusedPending(t, "d1")
	rig.agesBranchAnswers(t)
	rig.storesBranchAnswer(t, false)
	testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), revision), apicode.CloseCheckPending, "d1")
	rig.settles(t)
	if moved, events := rig.Revision(t), rig.Events(t, closeInputsChanged); moved != revision || events != 0 {
		t.Errorf("the same no again left %s at revision %d (was %d) with %d %s events, want no event", rig.Issue, moved, revision, events, closeInputsChanged)
	}
}

// refusedForChecks closes the issue as the daemon does at its revision and wants a refusal that a
// change of a close check input can lift. It returns the revision of the
// refusal.
func (rig inputsCloseRig) refusedForChecks(t *testing.T) int {
	t.Helper()
	revision := rig.Revision(t)
	response := rig.Close(t, rig.Daemon, rig.daemonRequest(revision), revision)
	body := apitest.DecodeBody[issues.IssueCloseRefusalBodyForTest](t, response)
	liftable := []string{apicode.CloseCheckPending.Name(), apicode.CloseCheckFailed.Name(), apicode.CloseDeliveryMissing.Name()}
	if response.Code != http.StatusConflict || body.Outcome != core.CloseOutcomeRefusedForTest || !slices.Contains(liftable, body.Code) {
		t.Fatalf("premise: the close answered %d %s, want a refusal with one of %v", response.Code, response.Body.String(), liftable)
	}
	if events := rig.Events(t, closeInputsChanged); events != 0 {
		t.Fatalf("premise: the refused close recorded %d %s events on %s, want none", events, closeInputsChanged, rig.Issue)
	}
	return revision
}

// storesBranchAnswer reads the issue's results as a person who may write, which asks GitHub
// whether main of the rig's repository carries the merge commit and stores the answer, as a
// writer's comparison does. It wants one stored row with the answer onBranch.
func (rig inputsCloseRig) storesBranchAnswer(t *testing.T, onBranch bool) {
	t.Helper()
	apitest.ReadResults(t, rig.Handler, rig.Issue)
	testserver.AwaitBackgroundWrites(t, rig.Served)
	if stored := apitest.CountRows(t, rig.Database, `select count(*) from branch_commits where sha = $1 and on_branch = $2`,
		apitest.MergeCommit, onBranch); stored != 1 {
		t.Fatalf("premise: the read stored %d rows that say main carries %s is %v, want one", stored, apitest.MergeCommit, onBranch)
	}
}

// agesBranchAnswers makes every stored branch answer older than BranchCommitStaleAfter and
// forgets the answers the server holds in memory, so the next read asks GitHub again.
func (rig inputsCloseRig) agesBranchAnswers(t *testing.T) {
	t.Helper()
	testserver.AwaitBackgroundWrites(t, rig.Served)
	apitest.SeedExec(t, rig.Database, "the stored branch answers are old", `update branch_commits set checked_at = now() - interval '1 hour'`)
	(*api.ServerBranchesForTest(rig.Served)) = delivery.Branches{}
}

// settles runs the check-states settler of the rig's server until it leaves no mark due, as the
// settler's loop does after a write owes marks.
func (rig inputsCloseRig) settles(t *testing.T) {
	t.Helper()
	testserver.AwaitBackgroundWrites(t, rig.Served)
	leases, err := rig.Database.Pool.Leases()
	if err != nil {
		t.Fatalf("open the lease pool: %v", err)
	}
	callers, err := leases.For("close inputs settler")
	if err != nil {
		t.Fatalf("reserve a lease connection for the settler: %v", err)
	}
	settler := apidelivery.NewCheckStatesSettlerForTest(*api.ServerDepsForTest(rig.Served), callers, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
	testserver.SettleOwedBy(t, rig.Database, settler)
}
