package docs

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

func uncachedDocumentMarkdownWithOffsets(tree *pmdoc.Node) (string, []pmdoc.BlockOffset, error) {
	markdown, offsets, err := pmdoc.RenderWithBlockOffsetsUncached(tree)
	countDocumentRender(markdown)
	return markdown, offsets, documentSchemaError(err)
}

func uncachedDocumentMarkdown(tree *pmdoc.Node) (string, error) {
	markdown, _, err := uncachedDocumentMarkdownWithOffsets(tree)
	return markdown, err
}

func uncachedTreeMarkdown(tree *pmdoc.Node) (string, error) {
	markdown, _, err := pmdoc.RenderWithBlockOffsetsUncached(tree)
	countDocumentRender(markdown)
	if err != nil {
		return "", renderTreeError(err)
	}
	return markdown, nil
}
