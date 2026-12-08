package docs

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/searchtest"
)

// A browser edit that grows a document past Postgres's limit on one search vector settles into a
// version, and the version is found by the words that open it. 100,000 distinct words
// (searchtest.DistinctWords) are 800 KB of text in 100 paragraphs, inside every bound a document
// has, and pass that limit: the version's vector, which 0087 cuts to the longest opening of the
// text that fits, holds fewer lexemes than the document has words.
//
// The edit is the tree a browser sends, its paragraphs built rather than parsed from markdown, and
// each holds wordsPerParagraph words, a thousand. The limit is on the vector's bytes, which the
// words make whatever paragraphs hold them, while a settlement works for each block it versions, so
// 100 paragraphs of a thousand words pass the limit with a tenth of the blocks 1,000 paragraphs of
// a hundred would.
func TestSettlementVersionsADocumentPastTheSearchVectorLimit(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	before := latestVersionNumber(t, service, artifactID)

	const words, wordsPerParagraph = 100_000, 1_000
	appended := &pmdoc.Node{Type: "doc"}
	for paragraph := range slices.Chunk(strings.Fields(searchtest.DistinctWords(words, " ")), wordsPerParagraph) {
		appended.Children = append(appended.Children, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{
			{Type: "text", Text: strings.Join(paragraph, " ")},
		}})
	}
	pmdoc.EnsureBlockIDs(appended)
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = append(tree.Children, appended.Children...)
		return tree
	})
	settleCurrentGeneration(t, service, artifactID)
	waitForDocumentVersion(t, service.store, artifactID, before+1)

	var opening bool
	var lexemes int
	if err := service.store.Pool.QueryRow(context.Background(), `
		select search @@ to_tsquery('english', 'w000001'), length(search) from artifact_versions where artifact_id = $1 and number = $2
	`, artifactID, before+1).Scan(&opening, &lexemes); err != nil {
		t.Fatalf("read the settled version's search vector: %v", err)
	}
	if lexemes >= words {
		t.Fatalf("the settled version's search vector holds %d lexemes, every word of the document: the document fits in one search vector and this test proves nothing", lexemes)
	}
	if !opening {
		t.Error("the settled version's search vector does not hold w000001, the document's first word")
	}
}
