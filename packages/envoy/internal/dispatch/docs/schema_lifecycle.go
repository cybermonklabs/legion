package docs

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"weak"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var errSchemaSourceMoved = errors.New("the schema preparation's original rendering changed")

type weakSchemaParticipant struct {
	service weak.Pointer[Service]
}

func (p weakSchemaParticipant) PrepareSchema(ctx context.Context, transition *pmdoc.SchemaTransition) error {
	if service := p.service.Value(); service != nil {
		return service.PrepareSchema(ctx, transition)
	}
	return nil
}

// RegisterSchemaLifecycle registers this service's live rendering owners with pmdoc.
func (s *Service) RegisterSchemaLifecycle() func() {
	if s.schemaRegistration.Load() == nil {
		registration := pmdoc.RegisterSchemaParticipant(weakSchemaParticipant{service: weak.Make(s)})
		if s.schemaRegistration.CompareAndSwap(nil, registration) {
			runtime.AddCleanup(s, func(held *pmdoc.SchemaRegistration) { held.Close() }, registration)
		} else {
			registration.Close()
		}
	}
	s.schemaEnabled.Store(true)
	return func() {
		s.schemaEnabled.Store(false)
		if registration := s.schemaRegistration.Swap(nil); registration != nil {
			registration.Close()
		}
	}
}

// PrepareSchema prepares candidate facts from the exact live owners of this service.
func (s *Service) PrepareSchema(ctx context.Context, transition *pmdoc.SchemaTransition) error {
	var preparationErr error
	s.renderings.Range(func(key, value any) bool {
		if err := ctx.Err(); err != nil {
			preparationErr = err
			return false
		}
		live := key.(weak.Pointer[crdt.Doc]).Value()
		room := value.(weak.Pointer[roomRendering]).Value()
		if live == nil || room == nil {
			return true
		}
		room.reread.mu.Lock()
		latest, approved := room.reread.latest, room.reread.approved
		room.reread.mu.Unlock()
		for index, entry := range []*rereadEntry{latest, approved} {
			if entry == nil || index == 1 && entry == latest {
				continue
			}
			if err := entry.prepareSchema(ctx, transition); err != nil {
				preparationErr = err
				return false
			}
		}
		var rendering *layoutRendering
		var revision uint64
		live.View(func(*crdt.ApplyView) { rendering, revision = room.rendering, room.seq })
		if rendering == nil {
			return true
		}
		read := func(index int) (*pmdoc.Node, error) {
			var block *pmdoc.Node
			var err error
			live.View(func(view *crdt.ApplyView) {
				if room.rendering != rendering || room.seq != revision {
					err = errSchemaSourceMoved
					return
				}
				if index < 0 || index >= len(room.blocks) {
					err = fmt.Errorf("%w: original holder %d is absent", pmdoc.ErrSchema, index)
					return
				}
				element, ok := room.blocks[index].node.(*crdt.YXmlElement)
				if !ok {
					err = fmt.Errorf("%w: original holder %d is not an element", pmdoc.ErrSchema, index)
					return
				}
				block, err = rendering.schema.SourceContext().ReadBlockForRenderingInView(view, element)
			})
			return block, err
		}
		preparationErr = transition.PrepareRendering(ctx, rendering.schema, read)
		if errors.Is(preparationErr, errSchemaSourceMoved) {
			preparationErr = nil
		}
		return preparationErr == nil
	})
	if preparationErr != nil {
		return preparationErr
	}
	s.preloads.Range(func(_, value any) bool {
		preload := value.(*preloadedDocument)
		preload.mu.Lock()
		rendered := preload.rendered
		preload.mu.Unlock()
		if rendered.rendering != nil && rendered.tree != nil {
			preparationErr = transition.PrepareRendering(ctx, rendered.rendering.schema, schemaTreeReader(rendered.tree))
		}
		return preparationErr == nil
	})
	if preparationErr != nil {
		return preparationErr
	}
	s.roomLoads.Range(func(_, value any) bool {
		load := value.(*roomLoad)
		load.mu.Lock()
		rendered := load.rendered
		load.mu.Unlock()
		if rendered.rendering != nil && rendered.tree != nil {
			preparationErr = transition.PrepareRendering(ctx, rendered.rendering.schema, schemaTreeReader(rendered.tree))
		}
		return preparationErr == nil
	})
	return preparationErr
}

func schemaTreeReader(tree *pmdoc.Node) func(int) (*pmdoc.Node, error) {
	return func(index int) (*pmdoc.Node, error) {
		if tree == nil || index < 0 || index >= len(tree.Children) {
			return nil, fmt.Errorf("%w: original holder %d is absent", pmdoc.ErrSchema, index)
		}
		return tree.Children[index], nil
	}
}

func prepareRenderedSchema(ctx context.Context, rendered *renderedTree, production *pmdoc.SchemaProduction) error {
	if rendered.schema == nil {
		rendered.schema = pmdoc.NewSchemaRendering(rendered.markdown, rendered.layout, rendered.tasks)
	}
	if production == nil {
		return nil
	}
	return production.PrepareRendering(ctx, rendered.schema, schemaTreeReader(rendered.tree))
}

func (r renderedTree) capturedSchema() renderedTree {
	if r.schema != nil {
		facts := r.schema.Facts()
		r.layout, r.tasks = facts.Layout, facts.Tasks
	}
	return r
}

func (w *liveWrite) currentLayout() *pmdoc.Layout {
	if w.schema != nil {
		return w.schema.Facts().Layout
	}
	return w.layout
}

func (l *Ledger) holdSchemaUse() {
	if l != nil && l.schemaUse == nil && l.service != nil && l.service.schemaEnabled.Load() {
		l.schemaUse = pmdoc.BeginSchemaUse()
	}
}

func (s *Service) prepareWholeTextSchema(ctx context.Context, markdown string, tasks pmdoc.StoredTaskIDs, production *pmdoc.SchemaProduction) (*pmdoc.SchemaRendering, error) {
	cell := pmdoc.NewSchemaRendering(markdown, nil, tasks)
	if err := production.PrepareRendering(ctx, cell, nil); err != nil {
		cell.Discard()
		return nil, err
	}
	return cell, nil
}

type storedTaskSchemaKey struct{}

func withStoredTaskSchema(ctx context.Context, schema pmdoc.SchemaContext) context.Context {
	return context.WithValue(ctx, storedTaskSchemaKey{}, schema)
}

func storedTaskSchema(ctx context.Context) (pmdoc.SchemaContext, bool) {
	schema, held := ctx.Value(storedTaskSchemaKey{}).(pmdoc.SchemaContext)
	return schema, held
}

func (s *Service) prepareWriteSchema(ctx context.Context, write *liveWrite, rendered renderedTree, production *pmdoc.SchemaProduction) error {
	if !production.NeedsPreparation(rendered.schema) {
		return nil
	}
	if !holdsUnreadBlock(rendered.tree) {
		return production.PrepareRendering(ctx, rendered.schema, schemaTreeReader(rendered.tree))
	}
	doc, err := s.operationDocument(ctx, write)
	if err != nil {
		return err
	}
	_, _, _, err = s.speculateWrite(ctx, write, doc, func(txn *crdt.Transaction) error {
		var elements []*crdt.YXmlElement
		txn.GetXmlFragment(fragmentName).EachChild(func(_ int, child crdt.XMLNode) bool {
			element, _ := child.(*crdt.YXmlElement)
			elements = append(elements, element)
			return true
		})
		read := func(index int) (*pmdoc.Node, error) {
			if index < 0 || index >= len(rendered.tree.Children) {
				return nil, errSchemaSourceMoved
			}
			block := rendered.tree.Children[index]
			if !block.Unfilled() {
				return block, nil
			}
			live, stands := block.LiveIndex()
			if !stands || live < 0 || live >= len(elements) || elements[live] == nil {
				return nil, errSchemaSourceMoved
			}
			original, _, err := rendered.schema.SourceContext().ReadBlockInTransaction(txn, elements[live])
			return original, err
		}
		return production.PrepareRendering(ctx, rendered.schema, read)
	})
	return err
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
	return layoutRenderingWith(markdown, offsets, layout), nil
}

func documentMarkdownForSchema(schema pmdoc.SchemaContext, tree *pmdoc.Node) (string, []pmdoc.BlockOffset, error) {
	markdown, offsets, err := schema.RenderWithBlockOffsets(tree)
	countDocumentRender(markdown)
	return markdown, offsets, documentSchemaError(err)
}

type schemaContextKey struct{}

func schemaContextOf(ctx context.Context) pmdoc.SchemaContext {
	if schema, ok := ctx.Value(schemaContextKey{}).(pmdoc.SchemaContext); ok {
		return schema
	}
	return pmdoc.CurrentSchemaContext()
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

func (s *Service) releaseSchemaLoads() {
	s.preloads.Range(func(key, value any) bool {
		if s.preloads.CompareAndDelete(key, value) {
			_, rendered, _ := value.(*preloadedDocument).release()
			if rendered.rendering != nil {
				rendered.rendering.schema.Discard()
			}
		}
		return true
	})
	s.roomLoads.Range(func(key, value any) bool {
		if s.roomLoads.CompareAndDelete(key, value) {
			load := value.(*roomLoad)
			load.mu.Lock()
			rendered := load.rendered
			load.rendered = admissionRendering{}
			load.state, load.guarded, load.appended = nil, nil, nil
			load.mu.Unlock()
			if rendered.rendering != nil {
				rendered.rendering.schema.Discard()
			}
		}
		return true
	})
}
