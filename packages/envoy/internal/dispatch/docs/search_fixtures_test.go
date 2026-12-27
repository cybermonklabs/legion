package docs

import (
	"context"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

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

func testSearches() writeSearches {
	return writeSearches{service: &Service{places: newSpellPlaces(1, holdBound, time.Now)}, ctx: context.Background()}
}
