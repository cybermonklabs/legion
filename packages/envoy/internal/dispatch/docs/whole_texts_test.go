package docs

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func writtenInGo(tree *pmdoc.Node) error {
	_, err := renderTree(tree)
	return err
}

func renderDocumentTree(tree *pmdoc.Node) (renderedDocument, error) {
	rendered, err := layoutRenderingOf(pmdoc.ServedSchema(), tree)
	if err != nil {
		return renderedDocument{}, err
	}
	return listDocument(rendered.of(tree))
}

func documentBlocks(tree *pmdoc.Node) (string, []model.ArtifactBlock, error) {
	listed, err := renderDocumentTree(tree)
	return listed.markdown, listed.blocks, err
}

func renderedDocumentOf(schema pmdoc.Schema, tree pmdoc.ValidDocument) (*pmdoc.RenderedDocument, error) {
	rendered, err := layoutRenderingOf(schema, tree.Node())
	if err != nil {
		return nil, err
	}
	return rendered.of(tree.Node()), nil
}

func documentMarkdown(tree *pmdoc.Node) (string, error) {
	markdown, _, err := documentMarkdownWithOffsets(tree)
	return markdown, err
}
