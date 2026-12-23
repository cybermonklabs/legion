package docs

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestStampingBlockIDsChangesNoDocumentToken(t *testing.T) {
	t.Parallel()
	for _, markdown := range []string{
		"Intro.\n\nBody.\n",
		"# Heading\n\n- one\n- two\n\n| h |\n| --- |\n| cell |\n",
		"```go\nfmt.Println(1)\n```\n\nAfter the code.\n",
	} {
		t.Run(markdown, func(t *testing.T) {
			tree, err := parseInput(markdown)
			if err != nil {
				t.Fatal(err)
			}
			pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
				node.Attrs.BlockID = pmdoc.Attr[string]{}
				return true
			})
			before, err := nodeToken(tree)
			if err != nil {
				t.Fatal(err)
			}
			if repairs := pmdoc.BlockIDRepairCount(tree); repairs == 0 {
				t.Fatal("the document carries every block id, so the stamp would change nothing by itself")
			}
			pmdoc.EnsureBlockIDs(tree)
			after, err := nodeToken(tree)
			if err != nil {
				t.Fatal(err)
			}
			if before != after {
				t.Fatalf("the stamp changed the document token: %s before, %s after", before, after)
			}
		})
	}
}

// The token a document precondition's check answers is the batch's own `before`: the verdict an
// edit reports for an unchanged document is that same token, so a check answering another one
// would change every outcome the route serves.
// If this test fails because it is brittle, delete it.
func TestCheckEditPreconditionAnswersTheBatchToken(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("Intro.\n\nBody.\n")
	if err != nil {
		t.Fatal(err)
	}
	pmdoc.EnsureBlockIDs(tree)
	token, err := nodeToken(tree)
	if err != nil {
		t.Fatal(err)
	}
	blockID := tree.Children[1].ID()
	blockToken, err := nodeToken(tree.Children[1])
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name         string
		precondition model.EditPrecondition
	}{
		{"document", model.EditPrecondition{Document: token}},
		{"blocks", model.EditPrecondition{Blocks: []model.EditBlockPrecondition{{ID: blockID, Token: blockToken}}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			answered, err := checkEditPrecondition(tree, test.precondition)
			if err != nil {
				t.Fatalf("checkEditPrecondition: %v", err)
			}
			if answered != token {
				t.Fatalf("checkEditPrecondition answered %s, want the document token %s", answered, token)
			}
			batch, err := applyBatch(testSearches(), newBatchTree(tree), []model.EditOp{{Op: "replace", Find: "Body.", With: "Body."}}, nil, answered)
			if err != nil {
				t.Fatal(err)
			}
			outcome, _, err := batch.outcome(1)
			if err != nil {
				t.Fatal(err)
			}
			if outcome.Changed || outcome.Token != token {
				t.Fatalf("outcome = {changed %t, token %s}, want {false, %s}", outcome.Changed, outcome.Token, token)
			}
		})
	}
}
