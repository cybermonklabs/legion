package pmdoc

import (
	"github.com/reearth/ygo/crdt"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
)

func currentParseMarkdown(reader markdownReader, markdown string, at origin, leading leadingMark, readFrontmatter bool, within string, budget *WriteBudget, read func(doc *Node, root ast.Node, source []byte, rest int, offsets markdownOffsets)) (*Node, error) {
	return active.Load().parseMarkdown(reader, markdown, at, leading, readFrontmatter, within, budget, read)
}

func currentReadMarkdown(reader markdownReader, source []byte, unclosedFrontmatter bool, budget *WriteBudget, server int) (ast.Node, *parseCount, parser.Context, error) {
	return reader.readWithManifest(active.Load(), source, unclosedFrontmatter, budget, server)
}

func currentParseSource(reader markdownReader, source []byte, unclosedFrontmatter bool, budget *WriteBudget, at origin) (ast.Node, error) {
	return reader.parseWithManifest(active.Load(), source, unclosedFrontmatter, budget, at)
}

func currentReadElement(e *crdt.YXmlElement, readText textReader, depth int, copyAttrs bool) (*Node, error) {
	return active.Load().readElement(e, readText, depth, copyAttrs)
}

func currentRender(doc *Node, spanCells int) (*renderer, error) {
	return active.Load().render(doc, spanCells)
}

func currentAgreeWithReadBack(before, doc *Node, first, last int, halves bool) *Node {
	return CurrentSchemaContext().AgreeWithReadBack(before, doc, first, last, halves)
}

func currentStaleSpreads(before *Node) (map[string]bool, bool) {
	return active.Load().staleSpreads(before, nil)
}

func currentDecodeNodeAttrs(nodeType string, raw map[string]any, live, own bool) Attrs {
	return active.Load().decodeNodeAttrs(nodeType, raw, live, own)
}

func currentTypedBlock(name string) (BlockTypeSchema, bool) {
	return active.Load().typedBlock(name)
}

func currentTypedBlockNames() []string {
	return active.Load().typedBlockNames()
}

func currentDefaultAttributes(typ BlockTypeSchema) BlockValues {
	return active.Load().defaultAttributes(typ)
}

func currentWithWrittenDefaults(typ BlockTypeSchema, attrs BlockValues) BlockValues {
	return active.Load().withWrittenDefaults(typ, attrs)
}

func currentValidDocument(tree *Node) ValidDocument {
	return ValidDocument{doc: tree, schema: CurrentSchemaContext()}
}

func validDocumentLike(like ValidDocument, tree *Node) ValidDocument {
	return ValidDocument{doc: tree, schema: like.schema}
}
