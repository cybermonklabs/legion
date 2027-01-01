//go:build testhooks

package legion_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const (
	parentTermsRequirement = "\n## Requirements\n\n:::requirement{#read-title}\nRead the title of an archive entry.\n:::\n"
	parentTermsContext     = "\n## Context\n\nThe title is read once.\n"
)

func TestParentApprovalRequiresAPersonToChangeTermDefinitions(t *testing.T) {
	t.Parallel()
	f := testserver.NewParentApprovalFixture(t)
	lease := apitest.TermLine("lease", apitest.LeaseDefinition)
	checks := "\n## Checks\n\n" + f.Check("read-speed", "The read is fast.")
	verification := func(definition string) string {
		return "# Verification\n\n## Terms\n\n- " + apitest.TermLine("fast", definition) + "\n" + checks
	}
	for _, test := range []struct {
		name, next   string
		verification bool
		allowed      bool
	}{
		{name: "changed", next: apitest.SpecWithTerms(apitest.TermLine("lease", apitest.OtherLease)) + parentTermsRequirement},
		{name: "added", next: apitest.SpecWithTerms(lease, apitest.TermLine("session", apitest.SessionDefinition)) + parentTermsRequirement},
		{name: "removed", next: "# Spec\n" + parentTermsRequirement},
		{name: "unchanged", next: apitest.SpecWithTerms(lease) + parentTermsRequirement + parentTermsContext, allowed: true},
		{name: "Verification changed", verification: true, next: verification("Under 10 s.") + parentTermsContext},
		{name: "Verification unchanged", verification: true, next: verification("Under 100 ms.") + parentTermsContext, allowed: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			child := apitest.AsOfIssue(t, f.Rig.Handler, map[string]any{
				"project": apitest.BrokerTestProject, "parent": f.Parent.Key, "assignee": "alice",
				"title": "Read the archive title", "spec": apitest.SpecWithTerms(lease) + parentTermsRequirement,
			})
			name, field, artifactID := "spec.md", "spec_version", child.PrimaryArtifactID
			if test.verification {
				name, field = "verification.md", "verification_version"
				artifactID = f.Verification(t, child.Key, verification("Under 100 ms.")).Artifact.ID
			}
			person := apitest.ReviewDocument(t, f.Rig.Handler, artifactID, "alice", "approved", "")
			if person.Kind != "person" || person.State != "approved" || person.Version != 1 || person.Actor.Kind != "user" || person.Actor.ID != "alice" {
				t.Fatalf("initial %s review = %+v, want Alice's approval of v1", name, person)
			}
			next := apitest.UploadDocument(t, f.Rig.Handler, "/api/v1/issues/"+child.Key, name, test.next)
			if next.Artifact.ID != artifactID || next.Version.Number != 2 {
				t.Fatalf("child %s upload = %s v%d, want %s v2", name, next.Artifact.ID, next.Version.Number, artifactID)
			}

			response := f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, map[string]any{field: 2})
			reviews := apitest.ListReviews(t, f.Rig.Handler, artifactID)
			f.RequireNoAsk(t, child.Key)
			if test.allowed {
				apitest.RequireTaken(t, "approve v2 with the same definition", response, http.StatusCreated)
				if len(reviews) != 2 || reviews[0].Version != 2 || reviews[0].Kind != "parent_owner" || reviews[0].State != "approved" || reviews[1].ID != person.ID {
					t.Fatalf("reviews = %+v, want Alice's v1 and a parent approval of v2", reviews)
				}
				return
			}
			if response.Code != http.StatusConflict {
				t.Errorf("parent approval (%s): status=%d body=%s, want 409", test.name, response.Code, response.Body)
			} else if code, _ := testserver.RefusalOf(t, response); code != "PARENT_APPROVAL_NEEDS_PERSON" {
				t.Errorf("parent approval refusal = %q, want PARENT_APPROVAL_NEEDS_PERSON", code)
			}
			if len(reviews) != 1 || reviews[0].ID != person.ID {
				t.Errorf("reviews = %+v, want only Alice's review %s", reviews, person.ID)
			}
		})
	}
}

func TestOnlyPersonApprovalsSupplyGoverningSpecTerms(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1"})
	level := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Another parent", "# Work\n")
	text := apitest.SpecWithTerms(apitest.TermLine("lease", apitest.LeaseDefinition)) + parentTermsRequirement
	child := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Defines lease", text)
	seedLegacyParentTermReview(t, tree, child, tree.Root, 1)

	t.Run("current parent only", func(t *testing.T) {
		testserver.RequireTerms(t, tree.Handler, child.PrimaryArtifactID)
	})
	apitest.ReparentFormIssue(t, tree.Handler, child.Key, level.Key)
	t.Run("former parent only", func(t *testing.T) {
		testserver.RequireTerms(t, tree.Handler, child.PrimaryArtifactID)
	})

	apitest.ApproveFormDocument(t, tree.Handler, child.PrimaryArtifactID)
	want := core.SpecFormTermForTest{Term: "lease", Definition: apitest.LeaseDefinition, Document: "spec.md", Version: 1, Issue: child.Key}
	testserver.RequireTerms(t, tree.Handler, child.PrimaryArtifactID, want)
	next := apitest.UploadDocument(t, tree.Handler, "/api/v1/issues/"+child.Key, "spec.md", text+parentTermsContext)
	if next.Artifact.ID != child.PrimaryArtifactID || next.Version.Number != 2 {
		t.Fatalf("child spec upload = %s v%d, want %s v2", next.Artifact.ID, next.Version.Number, child.PrimaryArtifactID)
	}
	seedLegacyParentTermReview(t, tree, child, level.Key, 2)
	t.Run("newer parent approval with the same definition", func(t *testing.T) {
		testserver.RequireTerms(t, tree.Handler, child.PrimaryArtifactID, want)
	})
	apitest.ReparentFormIssue(t, tree.Handler, child.Key, tree.Root)
	t.Run("person approval after a move", func(t *testing.T) {
		testserver.RequireTerms(t, tree.Handler, child.PrimaryArtifactID, want)
	})
}

func TestOnlyPersonApprovalsOrderGoverningSpecTerms(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1"})
	group := apitest.CreateFormIssue(t, tree.Handler, tree.Outside, "Archive work", "# Work\n")
	text := apitest.SpecWithTerms(apitest.TermLine("lease", apitest.OtherLease)) + parentTermsRequirement
	child := apitest.CreateFormIssue(t, tree.Handler, group.Key, "Defines lease with an earlier parent review", text)
	seedLegacyParentTermReview(t, tree, child, group.Key, 1)
	first := apitest.CreateFormIssue(t, tree.Handler, group.Key, "First person-approved definition", apitest.SpecWithTerms(apitest.TermLine("lease", apitest.LeaseDefinition)))
	apitest.ApproveFormDocument(t, tree.Handler, first.PrimaryArtifactID)
	next := apitest.UploadDocument(t, tree.Handler, "/api/v1/issues/"+child.Key, "spec.md", text+parentTermsContext)
	if next.Artifact.ID != child.PrimaryArtifactID || next.Version.Number != 2 {
		t.Fatalf("child spec upload = %s v%d, want %s v2", next.Artifact.ID, next.Version.Number, child.PrimaryArtifactID)
	}
	apitest.ApproveFormDocument(t, tree.Handler, child.PrimaryArtifactID)

	// Both definitions enter the root in the same move, so their review order decides which governs.
	apitest.ReparentFormIssue(t, tree.Handler, group.Key, tree.Root)
	t.Run("first person approval governs", func(t *testing.T) {
		testserver.RequireTerms(t, tree.Handler, child.PrimaryArtifactID,
			core.SpecFormTermForTest{Term: "lease", Definition: apitest.LeaseDefinition, Document: "spec.md", Version: 1, Issue: first.Key})
	})
	apitest.ReparentFormIssue(t, tree.Handler, first.Key, tree.Outside)
	testserver.RequireTerms(t, tree.Handler, child.PrimaryArtifactID,
		core.SpecFormTermForTest{Term: "lease", Definition: apitest.OtherLease, Document: "spec.md", Version: 2, Issue: child.Key})
}

// The ledger writes the same review and event as the parent route, including for definitions
// that the route no longer lets a parent approve.
func seedLegacyParentTermReview(t *testing.T, tree testserver.SpecFormTree, child apitest.FormIssue, parent string, version int) {
	t.Helper()
	ctx := t.Context()
	tx, err := tree.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if current, err := issuekit.LockIssueOwnersForTest(ctx, tx, child.Key, parent); err != nil || current == nil || *current != parent {
		t.Fatalf("lock child %s with parent %s: parent=%v err=%v", child.Key, parent, current, err)
	}
	artifact, err := core.LoadArtifactRowByIDForTest(ctx, tx, child.PrimaryArtifactID)
	if err != nil {
		t.Fatal(err)
	}
	ctx, ledger := tree.Deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	actor := model.Actor{Kind: "session", ID: apitest.BrokerTestSession, Proven: true}
	var review model.ArtifactReview
	if err := ledger.PlanParentReview(ctx, tree.Deps.Events, artifact, version, parent, actor,
		"Approved by the parent architect.", func(written model.ArtifactReview, _ model.Event) { review = written }); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if review.EventSeq == nil || review.ContentSHA256 == nil {
		t.Fatalf("seeded review lacks its event sequence or content hash: %+v", review)
	}
}
