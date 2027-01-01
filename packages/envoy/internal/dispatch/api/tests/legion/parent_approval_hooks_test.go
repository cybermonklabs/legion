//go:build testhooks

package legion_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
)

func TestParentApprovalNamesAnUnreadableStoredVersion(t *testing.T) {
	t.Parallel()
	f := testserver.NewParentApprovalFixture(t)
	child := f.Child(t, f.ParentRequirementRef())
	input := map[string]any{"spec_version": 1, "divides": map[string]string{"read-title": f.ParentRequirementRef()}}
	apitest.StoreDeclaredVersion(t, f.Rig.Database, f.Parent.PrimaryArtifactID, 1, apitest.DeclaredVariant{
		Name: "stored spec from a newer build", Unknown: true,
	})
	response := f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, input)
	requireParentApprovalNotice(t, response, f.Parent.PrimaryArtifactID, "version 1")
	if reviews := apitest.ListReviews(t, f.Rig.Handler, child.PrimaryArtifactID); len(reviews) != 0 {
		t.Fatalf("the unreadable parent document left a review: %+v", reviews)
	}
}

// Where an issue's published design gate is its spec alone, an approval of its Verification
// document, a request for one and a parent's approval each read the requirements that the tasks of
// its selected plan name. A stored plan this build cannot read (unreadablePlans) refuses each as a
// problem, and none leaves a review.
func TestAnApprovalOverAnUnreadableSelectedPlanIsRefused(t *testing.T) {
	t.Parallel()
	f := testserver.NewParentApprovalFixture(t)
	child := f.Child(t, f.ParentRequirementRef())
	verification := f.Verification(t, child.Key, f.Check("carried", apitest.ParentApprovalReadCheck)).Artifact.ID
	plan := testserver.CreateIssueDocument(t, f.Rig.Handler, child.Key, "plan.md",
		fmt.Sprintf(":::plan_task{#work role=\"implementer\" serves=\"dispatch://%s/spec#b-read-title\"}\nRead the title.\n:::\n", child.Key))
	f.SelectPlan(t, child.Key, plan.ID, "work")
	apitest.SeedExec(t, f.Rig.Database, "the child's published design gate is its spec", `
		insert into design_gates (issue, step, artifact_id) values ($1, 'spec', $2)`, child.Key, child.PrimaryArtifactID)
	document := "/api/v2/artifacts/" + verification
	approvals := []struct {
		name string
		send func() *httptest.ResponseRecorder
	}{
		{"a person's approval", func() *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, f.Rig.Handler, http.MethodPost, document+"/reviews", map[string]any{"state": "approved"}, "alice")
		}},
		{"a request for approval", func() *httptest.ResponseRecorder {
			return apitest.SessionRequest(t, f.Rig.Handler, http.MethodPost, document+"/approval-requests", map[string]any{"actor": apitest.SessionActor()})
		}},
		{"a parent's approval", func() *httptest.ResponseRecorder {
			return f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, map[string]any{
				"spec_version": 1, "verification_version": 1,
				"divides": map[string]string{"read-title": f.ParentRequirementRef()},
				"carries": map[string]string{"carried": f.ParentCheckRef()},
			})
		}},
	}
	for _, unreadable := range unreadablePlans {
		apitest.SeedExec(t, f.Rig.Database, "the stored plan "+unreadable.detail, `
			update artifact_versions set markdown = $2 where artifact_id = $1::uuid and number = 1`, plan.ID, unreadable.text)
		for _, approval := range approvals {
			response := approval.send()
			if code, _ := testserver.RefusalOf(t, response); response.Code != unreadable.status || code != unreadable.code.Name() ||
				response.Header().Get("Content-Type") != apirefusal.ProblemContentType {
				t.Errorf("%s over a plan that %s: %d %s %s, want a %d %s problem", approval.name, unreadable.detail,
					response.Code, response.Header().Get("Content-Type"), response.Body, unreadable.status, unreadable.code.Name())
			}
		}
	}
	for _, artifactID := range []string{child.PrimaryArtifactID, verification} {
		if reviews := apitest.ListReviews(t, f.Rig.Handler, artifactID); len(reviews) != 0 {
			t.Errorf("a refused approval left a review of %s: %+v", artifactID, reviews)
		}
	}
}
