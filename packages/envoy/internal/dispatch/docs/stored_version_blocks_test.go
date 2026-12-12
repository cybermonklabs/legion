package docs

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A version whose live text holds a `$` in another grammar than its stamp reads, in other bytes
// than the version's, keeps the live blocks' ids where its tree is the live one: read by its stamp
// and rendered in that stamp's grammar it gives its stored bytes, and rendered in the live render's
// grammar it gives the live text and blocks. Its blocks are then cut from the stored bytes, in the
// stamp's grammar, under the live ids. On a build that creates math, a version stamped in the base
// grammar holds `$x$` bare where the live render writes `\$x\$`; on a build that does not, a
// version stamped in the math grammar holds `\$y\$` where the live render writes `$y$` bare. A
// version whose tree is not the live one, `$x$` where the live paragraph holds `$z$`, gives no
// block. Live text in the version's own bytes is the case of
// TestBlockIndexReadsAnOwedVersionsGrammarWhenItsLiveBytesMatch.
func TestStoredVersionBlocksKeepsTheLiveIDsOfAVersionInTheOtherGrammar(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process's creation policy.
	base, math := pmdoc.RendererVersion, pmdoc.MathRendererVersion
	for _, row := range []struct {
		name     string
		creating bool
		literal  string
		stored   string
		stamp    *int
		ids      []string
		texts    []string
	}{
		{"a base-grammar version on a build that creates math", true, "$x$", "$x$\n\nPlain.\n", &base,
			[]string{"literal", "plain"}, []string{"$x$", "Plain."}},
		{"a math-grammar version on a build that does not create math", false, "$y$", "\\$y\\$\n\nPlain.\n", &math,
			[]string{"literal", "plain"}, []string{"\\$y\\$", "Plain."}},
		{"another tree in the base grammar on a build that creates math", true, "$z$", "$x$\n\nPlain.\n", &base,
			nil, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			onMathBuild(t, row.creating)
			live, err := renderDocumentTree(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
				paragraphNode("literal", row.literal), paragraphNode("plain", "Plain."),
			}})
			if err != nil {
				t.Fatalf("render the live document: %v", err)
			}
			if !pmdoc.ReadsApart(live.markdown, live.math, pmdoc.StampReadsMath(row.stamp)) {
				t.Fatalf("the live text %q in grammar math %t reads as the version's stamp does; the row needs another grammar", live.markdown, live.math)
			}
			blocks, tree := (&Service{}).storedVersionBlocks("artifact", row.stored, row.stamp, live.markdown, live.math, live.blocks)
			var ids, texts []string
			for _, block := range blocks {
				ids, texts = append(ids, block.ID), append(texts, row.stored[block.From:block.To])
			}
			if !slices.Equal(ids, row.ids) || !slices.Equal(texts, row.texts) {
				t.Fatalf("the version's blocks are %v holding %q of %q, want %v holding %q", ids, texts, row.stored, row.ids, row.texts)
			}
			if got, want := tree != nil, row.ids != nil; got != want {
				t.Fatalf("the version's tree is answered %t, want %t: a tree exactly where the version has blocks", got, want)
			}
		})
	}
}
