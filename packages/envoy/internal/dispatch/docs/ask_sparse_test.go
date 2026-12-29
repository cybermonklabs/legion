package docs

import (
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestSparseAskIDStampKeepsTheFirstHoldersCredit(t *testing.T) {
	t.Parallel()
	block := func(t *testing.T, markdown, id string) *pmdoc.Node {
		t.Helper()
		parsed, err := pmdoc.Parse(markdown)
		if err != nil {
			t.Fatalf("parse %q: %v", markdown, err)
		}
		node := parsed.Children[0]
		node.Attrs.BlockID = pmdoc.Some(id)
		return node
	}
	ask := func(t *testing.T, question string) *pmdoc.Node {
		t.Helper()
		return block(t, ":::ask{#first urgency=\"med\" multiple=\"false\"}\n"+question+"\n:::\n", "first")
	}
	for _, test := range []struct {
		name   string
		blocks func(t *testing.T) []*pmdoc.Node
		holder int
		unread []int
		copied bool
	}{
		{
			name: "an ask holds the id first",
			blocks: func(t *testing.T) []*pmdoc.Node {
				return []*pmdoc.Node{block(t, "Lead.\n", "lead"), ask(t, "First question?"), block(t, "Middle.\n", "middle"), ask(t, "Copied question?")}
			},
			holder: 1, unread: []int{0, 2}, copied: true,
		},
		{
			name: "a paragraph holds the id first",
			blocks: func(t *testing.T) []*pmdoc.Node {
				return []*pmdoc.Node{block(t, "Lead.\n", "first"), block(t, "Middle.\n", "middle"), ask(t, "Copied question?")}
			},
			holder: 0, unread: []int{1}, copied: false,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			blocks := test.blocks(t)
			copyAt := len(blocks) - 1
			doc := newDocumentCopy()
			fragment := doc.GetXmlFragment(fragmentName)
			doc.Transact(func(txn *crdt.Transaction) {
				if err := pmdoc.Update(txn, fragment, &pmdoc.Node{Type: "doc", Children: blocks}); err != nil {
					t.Errorf("write the document: %v", err)
				}
			})
			if err := doc.TransactE(func(txn *crdt.Transaction) error {
				sparse, err := (&Service{}).newSparseBatch(nil, txn, fragment, pmdoc.ServedSchema(), nil, "", false)
				if err != nil {
					return err
				}
				if repairs := sparse.census.RepairBlocks(); len(repairs) != 1 || repairs[0] != copyAt {
					t.Fatalf("the census repairs blocks %v, want only the copy at %d, so the holder of %q starts unread", repairs, copyAt, "first")
				}
				source := sparse.doc
				stamped, repaired, outsideSchema, err := stampSparseAskBlockIDs(sparse)
				if err != nil {
					return err
				}
				if !repaired || outsideSchema || len(stamped) != 1 || stamped[0].previous != "first" ||
					stamped[0].minted == "" || stamped[0].minted == "first" || stamped[0].copied != test.copied {
					t.Fatalf("the stamp answered %+v, repaired %t, outside the schema %t; want one restamp of %q with copied %t, repaired and inside the schema",
						stamped, repaired, outsideSchema, "first", test.copied)
				}
				if holder, read := sparse.doc.Block(test.holder); !read || holder.ID() != "first" {
					t.Fatalf("block %d after the stamp is read %t, want it read and keeping the id %q", test.holder, read, "first")
				}
				if copied, read := sparse.doc.Block(copyAt); !read || copied.ID() != stamped[0].minted {
					t.Fatalf("the copy at block %d after the stamp is read %t, want it read and carrying the minted id %q", copyAt, read, stamped[0].minted)
				}
				if original, read := source.Block(copyAt); !read || original.ID() != "first" {
					t.Fatalf("the document the stamp started from holds the copy read %t, want it read and still carrying %q", read, "first")
				}
				for _, index := range test.unread {
					if _, read := sparse.doc.Block(index); read {
						t.Fatalf("the stamp read block %d, which neither repairs nor keeps the id %q", index, "first")
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
