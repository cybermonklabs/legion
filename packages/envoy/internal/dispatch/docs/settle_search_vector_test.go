package docs

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/searchtest"
)

// A browser edit that grows a document past Postgres's limit on one search vector settles into a
// version, and the version is found by the words that open it (LEGION-505). 100,000 distinct words
// (searchtest.DistinctWords) are 800 KB of text in 100 paragraphs, inside every bound a document
// has, and pass that limit: the version's vector, which 0087 cuts to the longest opening of the
// text that fits, holds fewer lexemes than the document has words. Before 0087 the settlement's
// version write failed with `string is too long for tsvector`, and so did every settlement of the
// document.
//
// The edit is the tree a browser sends, its paragraphs built rather than parsed from markdown, and
// each holds a thousand words, ten of DistinctWords's paragraphs of a hundred. The limit is on the
// vector's bytes, which the words make whatever paragraphs hold them, while a settlement works for
// each block it versions: in the race binary the settlement took 4.4-5.3 s over 1,000 paragraphs of
// a hundred words and 3.0-3.4 s over 100 of a thousand, and parsing the markdown took 0.6 s more.
func TestSettlementVersionsADocumentPastTheSearchVectorLimit(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	before := latestVersionNumber(t, service, artifactID)

	hundreds := strings.Split(strings.TrimSuffix(searchtest.DistinctWords(100_000, "\n\n"), "\n\n"), "\n\n")
	appended := &pmdoc.Node{Type: "doc"}
	for first := 0; first < len(hundreds); first += 10 {
		appended.Children = append(appended.Children, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{
			{Type: "text", Text: strings.Join(hundreds[first:first+10], " ")},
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
	if lexemes >= 100_000 {
		t.Fatalf("the settled version's search vector holds %d lexemes, every word of the document: the document fits in one search vector and this test proves nothing", lexemes)
	}
	if !opening {
		t.Error("the settled version's search vector does not hold w000001, the document's first word")
	}
}
