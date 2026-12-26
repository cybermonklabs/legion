package docs

import (
	"context"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// The renders and parses below build a test's expected text and its fixtures' trees as a write
// renders and parses them (writeSearches), with no place: a test's own render is no server's.

func renderTree(tree *pmdoc.Node) (string, error) {
	markdown, _, err := renderTreeWithOffsets(tree)
	return markdown, err
}

func renderTreeWithOffsets(tree *pmdoc.Node) (string, []pmdoc.BlockOffset, error) {
	markdown, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	countDocumentRender(markdown)
	if err != nil {
		return "", nil, renderTreeError(err)
	}
	return markdown, offsets, nil
}

func documentMarkdown(tree *pmdoc.Node) (string, error) {
	markdown, _, err := documentMarkdownWithOffsets(tree)
	return markdown, err
}

func documentMarkdownWithOffsets(tree *pmdoc.Node) (string, []pmdoc.BlockOffset, error) {
	markdown, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	countDocumentRender(markdown)
	return markdown, offsets, documentSchemaError(err)
}

// renderDocument is what doc renders now, or the error that stopped it being read or rendered.
func renderDocument(doc *crdt.Doc) (string, error) {
	tree, err := treeOf(doc)
	if err != nil {
		return "", err
	}
	return documentMarkdown(tree)
}

func parseReplacing(live *pmdoc.Node, markdown string) (*pmdoc.Node, error) {
	parsed, _, err := pmdoc.ParseWritten(markdown, live)
	return writtenInput(markdown, parsed, err)
}

func parseInput(markdown string) (*pmdoc.Node, error) {
	return parseReplacing(nil, markdown)
}

// testSearches is a write's memo access (writeSearches) for a test that drives a write's pure
// steps with no service: each search runs within a place of a set of its own.
func testSearches() writeSearches {
	return writeSearches{service: &Service{places: newSpellPlaces(1, holdBound, time.Now)}, ctx: context.Background()}
}
