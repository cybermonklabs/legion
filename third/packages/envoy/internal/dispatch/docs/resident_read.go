package docs

import (
	"context"
	"errors"
	"sync"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type residentRendering struct {
	mu         sync.Mutex
	generation uint64
	entry      *documentRead
	rendering  *layoutRendering
	asks       [][]string
	flight     *residentReadFlight
}

type residentReadFlight struct {
	schema     pmdoc.Schema
	done       chan struct{}
	read       *documentRead
	tree       *pmdoc.Node
	err        error
	panicValue any
}

type residentAnswer struct {
	read *documentRead
	tree *pmdoc.Node
}

func (r *roomRendering) residentRead(ctx context.Context, live *crdt.Doc, wantAskTree bool) (*documentRead, *pmdoc.Node, error) {
	answer, err := underOneSchema(ctx, func(ctx context.Context, schema pmdoc.Schema) (residentAnswer, error) {
		read, tree, err := r.residentReadUnder(ctx, live, wantAskTree, schema)
		return residentAnswer{read: read, tree: tree}, err
	})
	return answer.read, answer.tree, err
}

func (r *roomRendering) residentReadUnder(ctx context.Context, live *crdt.Doc, wantAskTree bool, schema pmdoc.Schema) (read *documentRead, tree *pmdoc.Node, err error) {
	cache := &r.resident
	cache.mu.Lock()
	read = cache.entry
	cache.mu.Unlock()
	if read != nil && read.schema == schema && (!wantAskTree || !read.holdsAsk) {
		return read, nil, nil
	}

	var flight *residentReadFlight
	var flightTree *pmdoc.Node
	var lead bool
	defer func() {
		if !lead {
			return
		}
		flight.read, flight.tree, flight.err = read, flightTree, err
		flight.panicValue = recover()
		cache.mu.Lock()
		if cache.flight == flight {
			cache.entry, cache.flight = read, nil
		}
		close(flight.done)
		cache.mu.Unlock()
		if flight.panicValue != nil {
			panic(flight.panicValue)
		}
	}()

	var snapshot *pmdoc.Node
	var rendered *layoutRendering
	var moved error
	live.View(func(view *crdt.ApplyView) {
		cache.mu.Lock()
		if moved = schemaMovedFrom(schema); moved != nil {
			cache.mu.Unlock()
			return
		}
		read, flight = cache.entry, cache.flight
		if read != nil && read.schema != schema {
			read = nil
		}
		if read != nil {
			cache.mu.Unlock()
			if wantAskTree && read.holdsAsk {
				snapshot, err = pmdoc.ReadOwnedInView(view, r.fragment)
			}
			return
		}
		if flight != nil && flight.schema == schema {
			cache.mu.Unlock()
			return
		}
		flight = &residentReadFlight{schema: schema, done: make(chan struct{})}
		cache.flight, lead = flight, true
		rendered = cache.rendering
		cache.mu.Unlock()
		r.paths.residentReadBuilds.Add(1)
		snapshot, err = pmdoc.ReadOwnedInView(view, r.fragment)
	})
	if moved != nil {
		return nil, nil, moved
	}
	if read != nil {
		if !wantAskTree || !read.holdsAsk {
			return read, nil, nil
		}
		valid, validErr := validOwnedTree(snapshot, err)
		if validErr != nil {
			return nil, nil, validErr
		}
		return read, valid.Node(), nil
	}
	if !lead {
		r.paths.residentReadJoins.Add(1)
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-flight.done:
			if flight.panicValue != nil {
				panic(flight.panicValue)
			}
			if flight.read != nil && !wantAskTree {
				return flight.read, nil, flight.err
			}
			return flight.read, flight.tree, flight.err
		}
	}
	valid, validErr := validOwnedTree(snapshot, err)
	if validErr != nil {
		if moved := schemaMovedFrom(schema); moved != nil {
			return nil, nil, moved
		}
		if errors.Is(validErr, ErrDocOutsideSchema) {
			r.keepRead(flight, schema, nil, nil)
		}
		return nil, nil, validErr
	}
	rebuilt := !rendered.madeUnder(schema)
	if rebuilt {
		r.work().wholeDocument("residentRead", r.wholeReadCause(rendered, schema))
		rendered, err = measuredRenderingOf(schema, valid.Node())
	}
	if err == nil {
		read, err = assembleDocumentRead(valid, rendered)
	}
	if moved := schemaMovedFrom(schema); moved != nil {
		return nil, nil, moved
	}
	if err != nil {
		flightTree = valid.Node()
		return nil, flightTree, nil
	}
	r.hooks.residentBuildPublish(r.room)
	if rebuilt {
		r.keepRead(flight, schema, rendered, valid.Node())
	}
	read.schema = schema
	if read.holdsAsk {
		flightTree = valid.Node()
		if wantAskTree {
			tree = flightTree
		}
	}
	return read, tree, nil
}

func (r *roomRendering) wholeReadCause(rendered *layoutRendering, schema pmdoc.Schema) string {
	if rendered == nil && r.verdictUnder(schema) != verdictUnknown {
		return wholeCauseNoRendering
	}
	return wholeCauseSchemaInstall
}

func measuredRenderingOf(schema pmdoc.Schema, tree *pmdoc.Node) (*layoutRendering, error) {
	rendering, err := layoutRenderingOf(schema, tree)
	if err != nil {
		return nil, err
	}
	measured, err := schema.MeasureOwnedTotals(rendering.layout, rendering.markdown, func(index int) (*pmdoc.Node, error) {
		return tree.Children[index], nil
	})
	if err == nil {
		rendering.layout = measured
	}
	return rendering, nil
}

func (r *roomRendering) keepRead(flight *residentReadFlight, schema pmdoc.Schema, rendering *layoutRendering, tree *pmdoc.Node) {
	verdict, asks := verdictOutsideSchema, [][]string(nil)
	if rendering != nil {
		verdict, asks = verdictInsideSchema, make([][]string, len(tree.Children))
		for index, block := range tree.Children {
			asks[index] = askIDsOf(block)
		}
	}
	cache := &r.resident
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.flight != flight || schemaMovedFrom(schema) != nil {
		return
	}
	cache.rendering, cache.asks = rendering, asks
	r.measureVerdict(verdict, schema)
}

func (r *roomRendering) takeRead(served pmdoc.Schema) {
	r.resident.mu.Lock()
	rendering, asks := r.resident.rendering, r.resident.asks
	r.resident.asks = nil
	r.resident.mu.Unlock()
	if asks == nil || len(asks) != len(r.blocks) || !rendering.madeUnder(served) {
		return
	}
	for index := range r.blocks {
		r.blocks[index].setAsks(asks[index])
	}
	r.rendering, r.asks = rendering, askUnion(r.blocks)
}
