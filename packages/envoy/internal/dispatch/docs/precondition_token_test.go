package docs

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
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
