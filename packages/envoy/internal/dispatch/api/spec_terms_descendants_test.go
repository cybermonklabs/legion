package api

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func TestSpecTermsKeepsHiddenSubtreesExcludedAfterDescendantWalkRepair(t *testing.T) {
	t.Parallel()
	tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1"})
	child := createFormIssue(t, tree.handler, tree.root, "Hidden intermediate", "# Spec\n\nThe child account.\n")
	grandchild := createFormIssue(t, tree.handler, child.Key, "Visible grandchild", "# Spec\n\n## Terms\n\n- **descendant term**: The term below the hidden issue.\n")
	awaitSettled(t, tree.database, grandchild.PrimaryArtifactID)
	approveFormDocument(t, tree.handler, grandchild.PrimaryArtifactID)
	form := SpecForm{roots: []string{tree.root}}
	before, err := form.approvedSpecTexts(context.Background(), tree.database.Pool, tree.root)
	if err != nil {
		t.Fatal(err)
	}
	if len(before.definitions) != 1 {
		t.Fatalf("fixture must supply one approved descendant definition, got %d", len(before.definitions))
	}
	apitest.TreeHideNode(t, tree.database.Pool, "issue", child.Key)
	after, err := form.approvedSpecTexts(context.Background(), tree.database.Pool, tree.root)
	if err != nil {
		t.Fatal(err)
	}
	if len(after.definitions) != 0 {
		t.Errorf("hidden intermediate explicitly prunes its entire terms subtree: %+v", after.definitions)
	}
}
