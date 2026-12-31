//go:build testhooks

package rest_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/connwait"
)

func TestCoverageFlagsARequirementWithNoCheckUntilACheckServesIt(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "COV", "Coverage", apitest.TwoRequirements)

	before := apitest.ReadCoverage(t, handler, issue.Key)
	if before.SpecArtifactID != issue.PrimaryArtifactID || before.HasPlan {
		t.Fatalf("coverage = %+v, want the spec's id %s and no plan", before, issue.PrimaryArtifactID)
	}
	if len(before.Requirements) != 2 || before.Requirements[0].BlockID != "r1" || before.Requirements[1].BlockID != "r2" {
		t.Fatalf("requirements = %+v, want r1 then r2 in document order", before.Requirements)
	}
	if got := before.Requirements[0]; got.Ref != "dispatch://"+issue.Key+"/spec#b-r1" || got.Text != "The issue page lists every open ask." {
		t.Fatalf("r1 = %+v, want its spec block reference and its words", got)
	}
	wantGaps := []string{"r1 has no check", "r2 has no check"}
	if !slices.Equal(before.Gaps, wantGaps) {
		t.Fatalf("gaps = %q, want %q", before.Gaps, wantGaps)
	}

	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		apitest.CheckServing("k1", "dispatch://"+issue.Key+"/spec#b-r1"))

	after := apitest.ReadCoverage(t, handler, issue.Key)
	if got := apitest.RequirementOf(t, after, "r1"); got.Checks != 1 || got.PlanTasks != 0 {
		t.Fatalf("r1 after the check = %+v, want one check and no plan task", got)
	}
	if !slices.Equal(after.Gaps, []string{"r2 has no check"}) {
		t.Fatalf("gaps after the check = %q, want r2's alone", after.Gaps)
	}
}

func TestCoverageCountsADescendantsCheckAndFlagsAgainWhenItIsDeleted(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	root := apitest.CreateInteractionIssue(t, handler, "COV", "Root", apitest.TwoRequirements)
	child := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "COV", "title": "Child", "parent": root.Key, "force": true}, "alice"))
	grandchild := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "COV", "title": "Grandchild", "parent": child.Key, "force": true}, "alice"))

	apitest.UploadDocument(t, handler, "/api/v1/issues/"+child.Key, "verification.md",
		apitest.CheckServing("k1", "dispatch://"+root.Key+"/spec#b-r1"))
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+grandchild.Key, "verification.md",
		apitest.CheckServing("k2", "dispatch://"+root.Key+"/spec#b-r2"))
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+grandchild.Key,
		map[string]any{"status": "done"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("close the grandchild: status=%d body=%s", response.Code, response.Body.String())
	}

	covered := apitest.ReadCoverage(t, handler, root.Key)
	if len(covered.Gaps) != 0 {
		t.Fatalf("gaps with a child's and a closed grandchild's check = %q, want none", covered.Gaps)
	}
	if got := apitest.RequirementOf(t, covered, "r1"); got.Checks != 1 {
		t.Fatalf("r1 = %+v, want the child's one check", got)
	}

	apitest.UploadDocument(t, handler, "/api/v1/issues/"+child.Key, "verification.md", "No check here any more.\n")
	after := apitest.ReadCoverage(t, handler, root.Key)
	if !slices.Equal(after.Gaps, []string{"r1 has no check"}) {
		t.Fatalf("gaps after the child's check was deleted = %q, want r1's alone", after.Gaps)
	}
	if got := apitest.RequirementOf(t, after, "r2"); got.Checks != 1 {
		t.Fatalf("r2 = %+v, want the grandchild's check still counted", got)
	}
}

func TestCoverageSaysWhenTheSpecMarksNoRequirements(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "COV", "Unmarked", "A spec with prose and no requirement block.\n")

	coverage := apitest.ReadCoverage(t, handler, issue.Key)
	if len(coverage.Requirements) != 0 || !slices.Equal(coverage.Gaps, []string{documentkit.NoRequirementsGapForTest}) {
		t.Fatalf("coverage of an unmarked spec = %+v, want no requirements and %q", coverage, documentkit.NoRequirementsGapForTest)
	}

	if response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/NOPE-1/coverage", nil, "alice"); response.Code != http.StatusNotFound {
		t.Fatalf("coverage of an issue nobody has: status=%d body=%s, want 404", response.Code, response.Body.String())
	}
}

func TestCoverageFlagsAMissingPlanTaskOnlyOnceTheIssueHasAPlan(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "COV", "Planned", apitest.TwoRequirements)
	spec := "dispatch://" + issue.Key + "/spec"
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		apitest.CheckServing("k1", spec+"#b-r1")+"\n"+apitest.CheckServing("k2", spec+"#b-r2"))

	before := apitest.ReadCoverage(t, handler, issue.Key)
	if before.HasPlan || len(before.Gaps) != 0 {
		t.Fatalf("coverage before the plan = %+v, want no plan and no gap", before)
	}

	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "plan.md", apitest.PlanTaskServing("t1", spec+"#b-r1"))

	after := apitest.ReadCoverage(t, handler, issue.Key)
	if !after.HasPlan {
		t.Fatalf("coverage after plan.md = %+v, want has_plan", after)
	}
	if got := apitest.RequirementOf(t, after, "r1"); got.PlanTasks != 1 {
		t.Fatalf("r1 = %+v, want the plan task counted", got)
	}
	if !slices.Equal(after.Gaps, []string{"r2 has no plan task"}) {
		t.Fatalf("gaps with a plan = %q, want r2's missing plan task alone", after.Gaps)
	}
}

func TestApprovalRequestNamesEachRequirementWithNoCheck(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "COV", "Approving", apitest.TwoRequirements)
	spec := "dispatch://" + issue.Key + "/spec"
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "plan.md", apitest.PlanTaskServing("t1", spec+"#b-r1"))
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.CheckServing("k1", spec+"#b-r1"))

	answer := apitest.RequestSpecApproval(t, handler, issue.PrimaryArtifactID)
	if answer.Ask == nil {
		t.Fatalf("the request opened no ask: %+v", answer)
	}
	if !slices.Equal(answer.Coverage, []string{"r2 has no check"}) {
		t.Fatalf("coverage = %q, want r2's missing check alone and no plan-task line", answer.Coverage)
	}
	if gaps := apitest.ReadCoverage(t, handler, issue.Key).Gaps; !slices.Equal(gaps, []string{"r2 has no check", "r2 has no plan task"}) {
		t.Fatalf("the route's gaps = %q, want the missing check and the missing plan task", gaps)
	}

	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		apitest.CheckServing("k1", spec+"#b-r1")+"\n"+apitest.CheckServing("k2", spec+"#b-r2"))
	covered := apitest.RequestSpecApproval(t, handler, issue.PrimaryArtifactID)
	if len(covered.Coverage) != 0 {
		t.Fatalf("coverage of a covered spec = %q, want none", covered.Coverage)
	}
}

func TestApprovalRequestSaysWhenTheSpecMarksNoRequirements(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "COV", "Unmarked", "A spec with prose and no requirement block.\n")

	answer := apitest.RequestSpecApproval(t, handler, issue.PrimaryArtifactID)
	if answer.Ask == nil {
		t.Fatalf("the request opened no ask: %+v", answer)
	}
	if !slices.Equal(answer.Coverage, []string{documentkit.NoRequirementsGapForTest}) {
		t.Fatalf("coverage = %q, want %q", answer.Coverage, documentkit.NoRequirementsGapForTest)
	}
}

type unreadableSpecDocs struct {
	docs.API
	mu     sync.Mutex
	broken string
	err    error
	failed int
}

func (d *unreadableSpecDocs) failReads(artifactID string, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.broken, d.err = artifactID, err
}

func (d *unreadableSpecDocs) restoreReads() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.broken = ""
	return d.failed
}

func (d *unreadableSpecDocs) Text(ctx context.Context, artifactID string) (string, error) {
	d.mu.Lock()
	broken := d.broken != "" && artifactID == d.broken
	if broken {
		d.failed++
	}
	err := d.err
	d.mu.Unlock()
	if broken {
		return "", err
	}
	return d.API.Text(ctx, artifactID)
}

func TestApprovalRequestWhoseCoverageReadIsRefusedAConnectionOpensNoAsk(t *testing.T) {
	t.Parallel()
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	busy := &unreadableSpecDocs{API: api.ServerDepsForTest(served).Docs}
	api.ServerDepsForTest(served).Docs = busy
	issue := apitest.CreateInteractionIssue(t, handler, "COVB", "Coverage behind a busy pool", apitest.TwoRequirements)

	busy.failReads(issue.PrimaryArtifactID, fmt.Errorf("read the document: %w", &connwait.RefusedError{Later: true}))
	refused := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/approval-requests", map[string]any{"actor": apitest.SessionActor()})
	apitest.RequireTryAgain(t, "the approval request whose coverage read was refused", refused.Result(), apicode.DatabaseBusy)
	if read := apitest.ReadApproval(t, handler, issue.PrimaryArtifactID); read.Approval != nil && read.Approval.State == "awaiting" {
		t.Errorf("the refused request left the spec's approval %q, want no request", read.Approval.State)
	}
}

func TestApprovalRequestGoesThroughWhenTheCoverageReadFails(t *testing.T) {
	t.Parallel()
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	broken := &unreadableSpecDocs{API: api.ServerDepsForTest(served).Docs}
	api.ServerDepsForTest(served).Docs = broken
	issue := apitest.CreateInteractionIssue(t, handler, "COVF", "Unread coverage", apitest.TwoRequirements)

	broken.failReads(issue.PrimaryArtifactID, errors.New("the document this test stands on is unreadable"))
	answer := apitest.RequestSpecApproval(t, handler, issue.PrimaryArtifactID)
	onV2 := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/approval-requests", map[string]any{"actor": apitest.SessionActor()})
	if failed := broken.restoreReads(); failed == 0 {
		t.Fatalf("the request never read the spec's rendering, so no coverage read failed: %+v", answer)
	}
	if answer.Ask == nil {
		t.Fatalf("the request opened no ask when the coverage read failed: %+v", answer)
	}
	if !answer.CoverageUnread || len(answer.Coverage) != 0 {
		t.Fatalf("answer = %+v, want coverage_unread with no gap lines", answer)
	}
	if read := apitest.DecodeBody[apitest.OutsideApprovalAnswer](t, onV2); onV2.Code != http.StatusOK || !read.CoverageUnread || len(read.Coverage) != 0 {
		t.Errorf("the v2 request answers %d %s, want coverage_unread with no gap lines", onV2.Code, onV2.Body.String())
	}
	if read := apitest.ReadApproval(t, handler, issue.PrimaryArtifactID); read.Approval == nil || read.Approval.State != "awaiting" {
		t.Fatalf("spec approval after the request = %#v, want awaiting", read.Approval)
	}

	again := apitest.RequestSpecApproval(t, handler, issue.PrimaryArtifactID)
	if again.CoverageUnread || !slices.Equal(again.Coverage, []string{"r1 has no check", "r2 has no check"}) {
		t.Fatalf("answer after the read recovered = %+v, want both requirements' missing checks", again)
	}
}
