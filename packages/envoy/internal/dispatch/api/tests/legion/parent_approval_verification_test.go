//go:build testhooks

package legion_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestUngatedChildResultsUseNewestApprovedVerification(t *testing.T) {
	t.Parallel()
	const (
		ownCheck       = "archive-title"
		ownWords       = "The response includes the archive title."
		ownDraftWords  = "The response includes the archive identifier."
		carriedCheck   = "carried"
		laterDraftText = "The read returns 206."
	)
	f := testserver.NewParentApprovalFixture(t)
	handler := f.Rig.Handler
	apitest.PublishGatedSteps(t, handler, f.Parent.Project, []string{})
	if steps := apitest.ListedGatedSteps(t, handler, f.Parent.Project); len(steps) != 0 {
		t.Fatalf("project %s gates %v, want no gated steps", f.Parent.Project, steps)
	}
	child := f.Child(t, f.ParentRequirementRef())

	checkResults := func(stage, issue, artifactID, blockID string, version int, words string) {
		t.Run(stage, func(t *testing.T) {
			results := apitest.ReadResults(t, handler, issue)
			if results.Issue != issue || results.VerificationArtifactID != artifactID {
				t.Fatalf("results are for %s document %s, want %s document %s", results.Issue, results.VerificationArtifactID, issue, artifactID)
			}
			check := apitest.CheckOf(t, results, blockID)
			if check.Version != version || check.Text != words {
				t.Errorf("check %s at v%d says %q, want v%d saying %q", blockID, check.Version, check.Text, version, words)
			}
		})
	}

	// The ungated root reads live, but its architect may only carry a check from its approved version.
	parentDraft := f.Verification(t, f.Parent.Key, f.Check(carriedCheck, parentApprovalDraftCheck))
	checkResults("ungated-root-reads-live", f.Parent.Key, parentDraft.Artifact.ID, carriedCheck, 2, parentApprovalDraftCheck)

	ownBlock := f.Check(ownCheck, ownWords)
	verification := f.Verification(t, child.Key, ownBlock)
	artifactID := verification.Artifact.ID
	upload := func(version int, markdown string) {
		t.Helper()
		got := f.Verification(t, child.Key, markdown)
		if got.Artifact.ID != artifactID || got.Version.Number != version {
			t.Fatalf("uploaded %s v%d, want %s v%d", got.Artifact.ID, got.Version.Number, artifactID, version)
		}
	}

	checkResults("unapproved-child-reads-live", child.Key, artifactID, ownCheck, 1, ownWords)
	apitest.ApproveVersion(t, handler, artifactID, "alice", 1)
	upload(2, f.Check(ownCheck, ownDraftWords))
	checkResults("person-v1-beats-draft-v2", child.Key, artifactID, ownCheck, 1, ownWords)

	upload(3, ownBlock+"\n"+f.Check(carriedCheck, apitest.ParentApprovalReadCheck))
	response := f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, map[string]any{
		"verification_version": 3,
		"carries":              map[string]string{carriedCheck: f.ParentCheckRef()},
	})
	apitest.RequireTaken(t, "approve the child against the root's approved check, not its draft", response, http.StatusCreated)
	reviews := apitest.ListReviews(t, handler, artifactID)
	if len(reviews) != 2 || reviews[0].Version != 3 || reviews[0].State != "approved" || reviews[0].Kind != "parent_owner" ||
		reviews[0].ParentIssueKey == nil || *reviews[0].ParentIssueKey != f.Parent.Key {
		t.Fatalf("child reviews = %+v, want the parent architect's approval of v3 over Alice's approval of v1", reviews)
	}
	upload(4, ownBlock+"\n"+f.Check(carriedCheck, parentApprovalDraftCheck))
	checkResults("parent-v3-beats-person-v1-and-draft-v4", child.Key, artifactID, carriedCheck, 3, apitest.ParentApprovalReadCheck)

	apitest.ApproveVersion(t, handler, artifactID, "alice", 4)
	upload(5, ownBlock+"\n"+f.Check(carriedCheck, laterDraftText))
	checkResults("person-v4-beats-parent-v3-and-draft-v5", child.Key, artifactID, carriedCheck, 4, parentApprovalDraftCheck)
}
