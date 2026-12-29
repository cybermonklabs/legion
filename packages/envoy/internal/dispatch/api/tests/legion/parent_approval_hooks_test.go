//go:build testhooks

package legion_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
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
