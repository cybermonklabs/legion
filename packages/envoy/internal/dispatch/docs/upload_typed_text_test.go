package docs

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

func TestAnUploadKeepsACommentBesideTypedText(t *testing.T) {
	t.Parallel()
	text := func(text string) *pmdoc.Node { return &pmdoc.Node{Type: "text", Text: text} }
	lineBreak := func() *pmdoc.Node {
		return &pmdoc.Node{Type: "hardbreak", Attrs: pmdoc.Attrs{Core: pmdoc.HardbreakAttrs{IsInline: pmdoc.Some(false)}}}
	}
	for _, row := range []struct {
		name       string
		typed      []*pmdoc.Node
		quote      string
		occurrence *int
		stored     string
		upload     string
	}{
		{name: "a word that stands on both sides of a web address", typed: []*pmdoc.Node{text("here see https://example.com/a here")}, quote: "here", occurrence: new(1), upload: "last now"},
		{name: "a word that stands on both sides of a mail address", typed: []*pmdoc.Node{text("here ask a@example.com here")}, quote: "here", occurrence: new(1), upload: "last now"},
		{name: "a web address", typed: []*pmdoc.Node{text("see https://example.com/a here")}, quote: "https://example.com/a", upload: "last now"},
		{name: "a part of a web address", typed: []*pmdoc.Node{text("see https://example.com/a here")}, quote: "example", upload: "last now"},
		{name: "a word before a line break at the end", typed: []*pmdoc.Node{text("here is the page here"), lineBreak()}, quote: "here", occurrence: new(1), upload: "last now"},
		{name: "a word and the line break at the end", typed: []*pmdoc.Node{text("here is the page here"), lineBreak()}, quote: "here", occurrence: new(1), stored: "here\n", upload: "last now"},
		{name: "a word beside an address, and the paragraph below gets it too", typed: []*pmdoc.Node{text("see https://example.com/a here")}, quote: "here", upload: "last here"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newUploadOccurrenceService(t, "first\n\nX\n\nlast\n")
			editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
				tree.Children[1].Children = row.typed
				return tree
			})
			placed := markOccurrence(t, service, artifactID, uploadCommentID(0), row.quote, row.occurrence)
			if row.stored != "" {
				if _, err := service.store.Pool.Exec(t.Context(), `update comments set anchor = jsonb_set(anchor, '{quote}', to_jsonb($2::text)) where id = $1`, placed.id, row.stored); err != nil {
					t.Fatal(err)
				}
			}
			before := liveTree(t, service, artifactID)
			stood, _, _ := pmdoc.FindMark(before, string(MarkComment), placed.id)
			markdown := "first\n\n" + typedAsWritten(t, before) + "\n\n" + row.upload + "\n"
			uploadOver(t, service, artifactID, markdown)

			after := liveTree(t, service, artifactID)
			stands, _, found := pmdoc.FindMark(after, string(MarkComment), placed.id)
			if !found || stands != stood {
				t.Errorf("after the upload of %q the comment stands at %v (found=%t), want %v", markdown, stands, found, stood)
			}
			if got, want := after.Children[1].ID(), before.Children[1].ID(); got != want {
				t.Errorf("after the upload of %q the typed paragraph has the id %q, want %q", markdown, got, want)
			}
			if stored := loadAnchor(t, service, "comments", placed.id); stored.Orphaned || stored.Quote != row.quote {
				t.Errorf("the comment's row holds %q, orphaned %t; want %q and false", stored.Quote, stored.Orphaned, row.quote)
			}
			if named := anchorBlockID(t, service, "comments", placed.id); named != placed.held {
				t.Errorf("the comment's row names the block %q, want %q", named, placed.held)
			}
		})
	}
}

func typedAsWritten(t *testing.T, tree *pmdoc.Node) string {
	t.Helper()
	markdown, err := pmdoc.Render(&pmdoc.Node{Type: "doc", Children: tree.Children[1:2]})
	if err != nil {
		t.Fatal(err)
	}
	return markdown[:len(markdown)-1]
}
