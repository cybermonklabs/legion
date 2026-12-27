package refs

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type removedBlockCut struct {
	document, blockID, text string
	reserved                bool
}

type removedBlockCutRead struct {
	name  string
	edges []Edge
}

type removedBlockCutPlaces struct {
	name      string
	documents []string
}

func requireRemovedBlockCuts(t *testing.T, database *store.Store, issue string, cuts ...removedBlockCut) {
	t.Helper()
	ctx := context.Background()
	for _, reader := range []referencedByReader{referencedByAlice, referencedByBob} {
		t.Run("the stored cuts of removed blocks/"+reader.name, func(t *testing.T) {
			who := reader.who
			who.Viewer = &reader.viewer
			whole := Query{Origins: referencedByOrigins, Direction: "in", Kind: "issue", ID: issue}
			edges, err := Edges(ctx, database.Pool, who, whole)
			if err != nil {
				t.Fatalf("read the whole list of %s: %v", issue, err)
			}
			if err := SetDocumentMentionExcerpts(ctx, database.Pool, who, whole, edges); err != nil {
				t.Fatalf("read the stored excerpts of the whole list of %s: %v", issue, err)
			}
			reads := []removedBlockCutRead{{"the whole read", edges}}
			for _, surface := range referencedBySurfaces {
				query := referencedByQueryFor(issue, surface, reader)
				joined, _ := joinPages(t, ctx, database.Pool, who, query, 20)
				if err := SetPageMentionExcerpts(ctx, database.Pool, who, query, joined); err != nil {
					t.Fatalf("read the stored excerpts of the %s pages of %s: %v", surface, issue, err)
				}
				reads = append(reads, removedBlockCutRead{"the " + string(surface) + " pages", joined})
			}
			paged, err := ReferencedByFootnoteDocuments(ctx, database.Pool, who, referencedByQueryFor(issue, ReferencedByDetails, reader), 16)
			if err != nil {
				t.Fatalf("read the footnote documents of %s: %v", issue, err)
			}
			places := []removedBlockCutPlaces{
				{"the whole read", oracleFootnoteDocuments(t, database.Pool, who, issue, 16)},
				{"the pages", paged},
			}
			for _, cut := range cuts {
				hidden := cut.reserved && reservedForAlice(reader)
				for _, read := range reads {
					excerpt, listed := documentMentionExcerpt(read.edges, cut.document)
					switch {
					case !listed:
						t.Errorf("%s lists no mention of %s by %s for %s", read.name, issue, cut.document, reader.name)
					case hidden && excerpt != nil && (excerpt.BlockID != "" || excerpt.Text == cut.text):
						t.Errorf("%s answers %s the mention by %s with the stored cut %+v of block %s, which the document removed and which is reserved for alice",
							read.name, reader.name, cut.document, *excerpt, cut.blockID)
					case !hidden && (excerpt == nil || excerpt.BlockID != cut.blockID || excerpt.Text != cut.text):
						t.Errorf("%s answers %s the mention by %s with the excerpt %v; want the stored cut of block %s, %q",
							read.name, reader.name, cut.document, excerpt, cut.blockID, cut.text)
					}
				}
				for _, place := range places {
					if slices.Contains(place.documents, cut.document) == hidden {
						t.Errorf("%s gives %s the footnote documents %v: a place for %s is %t, want %t",
							place.name, reader.name, place.documents, cut.document, hidden, !hidden)
					}
				}
			}
		})
	}
}

func documentMentionExcerpt(edges []Edge, document string) (*model.GraphExcerpt, bool) {
	for _, edge := range edges {
		if isDocumentMention(edge.GraphEdge) && edge.Node.ID == document {
			return edge.Excerpt, true
		}
	}
	return nil, false
}
