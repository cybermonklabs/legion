package docs

import (
	"context"
	"errors"
	"fmt"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const wholeCauseSchemaInstall = "schema install"

var errSchemaUnpinned = errors.New("the operation took no schema context")

type schemaContextKey struct{}

func withSchemaContext(ctx context.Context, schema pmdoc.SchemaContext) context.Context {
	return context.WithValue(ctx, schemaContextKey{}, schema)
}

func schemaContextOf(ctx context.Context) (pmdoc.SchemaContext, error) {
	if schema, ok := ctx.Value(schemaContextKey{}).(pmdoc.SchemaContext); ok {
		return schema, nil
	}
	return pmdoc.SchemaContext{}, errSchemaUnpinned
}

func readerSchema(ctx context.Context) pmdoc.SchemaContext {
	if schema, ok := ctx.Value(schemaContextKey{}).(pmdoc.SchemaContext); ok {
		return schema
	}
	return pmdoc.CurrentSchemaContext()
}

type storedTaskSchemaKey struct{}

func withStoredTaskSchema(ctx context.Context, schema pmdoc.SchemaContext) context.Context {
	return context.WithValue(ctx, storedTaskSchemaKey{}, schema)
}

func storedTaskSchema(ctx context.Context) (pmdoc.SchemaContext, error) {
	if schema, ok := ctx.Value(storedTaskSchemaKey{}).(pmdoc.SchemaContext); ok {
		return schema, nil
	}
	return pmdoc.SchemaContext{}, errSchemaUnpinned
}

func schemaTreeReader(tree *pmdoc.Node) func(int) (*pmdoc.Node, error) {
	return func(index int) (*pmdoc.Node, error) {
		if tree == nil || index < 0 || index >= len(tree.Children) {
			return nil, fmt.Errorf("%w: block %d is absent", pmdoc.ErrSchema, index)
		}
		return tree.Children[index], nil
	}
}

func validOwnedTreeForSchema(schema pmdoc.SchemaContext, snapshot *pmdoc.Node, readErr error) (pmdoc.ValidDocument, error) {
	if readErr != nil {
		return pmdoc.ValidDocument{}, documentSchemaError(readErr)
	}
	valid, err := schema.ValidateReadDocument(snapshot)
	return valid, documentSchemaError(err)
}

func layoutRenderingForSchema(schema pmdoc.SchemaContext, tree *pmdoc.Node) (*layoutRendering, error) {
	markdown, offsets, layout, err := schema.RenderWithLayout(tree)
	countDocumentRender(markdown)
	if err != nil {
		return nil, documentSchemaError(err)
	}
	return layoutRenderingWith(schema, markdown, offsets, layout), nil
}

func rebuildRendering(schema pmdoc.SchemaContext, tree *pmdoc.Node) (*layoutRendering, error) {
	rendering, err := layoutRenderingForSchema(schema, tree)
	if err != nil {
		return nil, err
	}
	if measured, err := schema.MeasureOwnedTotals(rendering.layout, rendering.markdown, schemaTreeReader(tree)); err == nil {
		rendering.layout = measured
	}
	return rendering, nil
}

func renderDroppedRendering(txn *crdt.Transaction, write *liveWrite) {
	held, _ := write.heldRendering()
	if held == nil || held.madeUnder(write.schema) {
		return
	}
	defer write.wholeRenderAt("schema install", wholeCauseSchemaInstall)()
	fragment := txn.GetXmlFragment(fragmentName)
	write.countWholeRead("ReadUnshared")
	valid, err := write.schema.ReadUnsharedInTransaction(txn, fragment)
	if err != nil {
		return
	}
	write.countWholeRender()
	rendering, err := rebuildRendering(write.schema, valid.Node())
	if err != nil {
		return
	}
	var refused []int
	var failures []error
	fragment.EachChild(func(index int, child crdt.XMLNode) bool {
		if refusal := transactionRefused(child); refusal != nil {
			refused = append(refused, index)
			failures = append(failures, refusal.err)
		}
		return true
	})
	rendering.layout = rendering.layout.WithTransactionReaderRefusals(refused, failures)
	write.keepRendering(rendering, valid.Node())
}

func documentMarkdownForSchema(schema pmdoc.SchemaContext, tree *pmdoc.Node) (string, []pmdoc.BlockOffset, error) {
	markdown, offsets, err := schema.RenderWithBlockOffsets(tree)
	countDocumentRender(markdown)
	return markdown, offsets, documentSchemaError(err)
}

func treeOfSchema(doc *crdt.Doc, schema pmdoc.SchemaContext) (*pmdoc.Node, error) {
	if doc == nil {
		return nil, errDocUnloaded
	}
	tree, err := schema.Read(doc.GetXmlFragment(fragmentName))
	return tree, documentSchemaError(err)
}

func renderTreeForSchema(schema pmdoc.SchemaContext, tree *pmdoc.Node) (string, []pmdoc.BlockOffset, error) {
	markdown, offsets, err := schema.RenderWithBlockOffsets(tree)
	countDocumentRender(markdown)
	if err != nil {
		return "", nil, renderTreeError(err)
	}
	return markdown, offsets, nil
}
