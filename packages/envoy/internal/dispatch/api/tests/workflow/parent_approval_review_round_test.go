//go:build testhooks

package workflow_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestParentApprovalSpecRefusalTakesPrecedenceOverAnUnrecordedVerification(t *testing.T) {
	t.Parallel()
	f := testserver.NewParentApprovalFixture(t)
	for _, name := range []string{"missing Verification", "stale Verification"} {
		t.Run(name, func(t *testing.T) {
			child := f.Child(t, f.ParentRequirementRef())
			var verificationID string
			code, says := apicode.NoVerificationDocument, []string{child.Key, "Verification"}
			if name == "stale Verification" {
				first := f.Verification(t, child.Key, f.Check("new-check", apitest.ParentApprovalReadCheck))
				current := f.Verification(t, child.Key, f.Check("new-check", parentApprovalDraftCheck))
				if first.Version.Number != 1 || current.Artifact.ID != first.Artifact.ID || current.Version.Number != 2 {
					t.Fatalf("Verification uploads = %s v%d then %s v%d, want v1 then v2 of one document",
						first.Artifact.ID, first.Version.Number, current.Artifact.ID, current.Version.Number)
				}
				verificationID = first.Artifact.ID
				code, says = apicode.ReviewVersionMoved, []string{verificationID, "version 2"}
			}
			input := map[string]any{"verification_version": 1}
			requireUnrecordedParentApproval(t, f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, input), code, says...)

			input["spec_version"] = 1
			response := f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, input)
			if response.Code != http.StatusConflict {
				t.Errorf("parent approval with %s: status=%d body=%s, want 409", name, response.Code, response.Body)
			} else if code, reason := testserver.RefusalOf(t, response); code != "PARENT_APPROVAL_NEEDS_PERSON" ||
				!strings.Contains(reason, child.PrimaryArtifactID) || !strings.Contains(reason, "read-title") {
				t.Errorf("refusal = %s: %s, want the unlinked requirement read-title of %s", code, reason, child.PrimaryArtifactID)
			}
			if reviews := apitest.ListReviews(t, f.Rig.Handler, child.PrimaryArtifactID); len(reviews) != 0 {
				t.Errorf("spec refusal left spec reviews: %+v", reviews)
			}
			if verificationID != "" {
				if reviews := apitest.ListReviews(t, f.Rig.Handler, verificationID); len(reviews) != 0 {
					t.Errorf("spec refusal left Verification reviews: %+v", reviews)
				}
			}
			f.RequireNoAsk(t, child.Key)
		})
	}
}
