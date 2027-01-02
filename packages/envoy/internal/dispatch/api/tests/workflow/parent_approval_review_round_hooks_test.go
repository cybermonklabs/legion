//go:build testhooks

package workflow_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestParentApprovalTakesNewChecksWithoutReadingUnlinkedParentVerification(t *testing.T) {
	t.Parallel()
	f := testserver.NewParentApprovalFixture(t)
	read := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet,
		"/api/v1/issues/"+f.Parent.Key+"/artifacts/verification-md", nil, "alice")
	apitest.RequireTaken(t, "read the parent's existing Verification document", read, http.StatusOK)
	parent := apitest.DecodeBody[model.Artifact](t, read)
	apitest.StoreDeclaredVersion(t, f.Rig.Database, parent.ID, 1, apitest.DeclaredVariant{
		Name: "stored Verification from a newer build", Unknown: true,
	})

	newCheck := f.Check("new-check", "The read gives the entry's title.")
	for _, test := range []struct {
		name, check string
		carries     map[string]string
	}{
		{name: "linked", check: f.Check("carried", apitest.ParentApprovalReadCheck), carries: map[string]string{"carried": f.ParentCheckRef()}},
		{name: "omitted map", check: newCheck},
		{name: "empty map", check: newCheck, carries: map[string]string{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			child := f.Child(t, f.ParentRequirementRef())
			verification := f.Verification(t, child.Key, test.check)
			input := map[string]any{"verification_version": 1}
			if test.carries != nil {
				input["carries"] = test.carries
			}
			response := f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, input)
			if len(test.carries) != 0 {
				requireUnrecordedParentApproval(t, response, apicode.DocNewerContent, parent.ID, "version 1", "cannot check")
				if reviews := apitest.ListReviews(t, f.Rig.Handler, verification.Artifact.ID); len(reviews) != 0 {
					t.Errorf("the unreadable linked document left reviews: %+v", reviews)
				}
			} else {
				apitest.RequireTaken(t, "approve a new check with no link to parent Verification", response, http.StatusCreated)
				f.RequireReview(t, verification.Artifact.ID, 1)
			}
			f.RequireNoAsk(t, child.Key)
		})
	}
}
