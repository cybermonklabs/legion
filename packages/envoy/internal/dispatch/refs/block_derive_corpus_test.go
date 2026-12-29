package refs

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestADerivedIndexMatchesTheWholeIndexOverTheCorpus(t *testing.T) {
	t.Parallel()
	paths, err := filepath.Glob("../pmdoc/testdata/corpus/*.md")
	if err != nil || len(paths) == 0 {
		t.Fatalf("corpus: %d shapes, %v", len(paths), err)
	}
	database := parentDatabase(t)
	for at, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			body, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			tree, err := pmdoc.Parse(string(body))
			if err != nil {
				t.Fatal(err)
			}
			pmdoc.EnsureBlockIDs(tree)
			markdown, blocks, err := pmdoc.RenderWithBlockOffsets(tree)
			if err != nil {
				t.Fatal(err)
			}
			d := newParentDocument(t, database, fmt.Sprintf("C%d", at), "corpus-md")
			first := blockDoc{markdown: markdown, blocks: blocks}
			writer := model.Actor{Kind: "user", ID: "alice"}
			record := d.writeVersion(t, 1, first.markdown, writer)
			if won, _ := d.indexVersion(t, 1, first, record); !won {
				t.Fatal("initial corpus index lost its fence")
			}
			paragraph, err := pmdoc.Parse("A corpus change.")
			if err != nil {
				t.Fatal(err)
			}
			pmdoc.EnsureBlockIDs(paragraph)
			tree.Children = append(paragraph.Children, tree.Children...)
			markdown, blocks, err = pmdoc.RenderWithBlockOffsets(tree)
			if err != nil {
				t.Fatal(err)
			}
			next := blockDoc{markdown: markdown, blocks: blocks}
			record = d.writeVersion(t, 2, next.markdown, writer)
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(t.Context()) }()
			plan := deriveComparedPlan(t, d, tx, 2, next, record, BlockIndex{})
			writeDerivedPlans(t, tx, []BlockIndexing{plan}, []versionRecord{record})
			d.requireParentsProjected(t, "corpus insertion")
		})
	}
	t.Logf("corpus_shapes=%d", len(paths))
}
