package docs

import (
	"context"
	"sync"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type residentRendering struct {
	mu         sync.Mutex
	generation uint64
	entry      *documentRead
	rendering  *layoutRendering
	flight     *residentReadFlight
	blocks     int
	tree       int64
	charged    int64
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

func (r *roomRendering) residentRead(ctx context.Context, live *crdt.Doc) (*documentRead, *pmdoc.Node, error) {
	answer, err := underOneSchema(ctx, func(ctx context.Context, schema pmdoc.Schema) (residentAnswer, error) {
		read, tree, err := r.residentReadUnder(ctx, live, schema)
		return residentAnswer{read: read, tree: tree}, err
	})
	return answer.read, answer.tree, err
}

func (r *roomRendering) residentReadUnder(ctx context.Context, live *crdt.Doc, schema pmdoc.Schema) (read *documentRead, tree *pmdoc.Node, err error) {
	cache := &r.resident
	cache.mu.Lock()
	read = cache.entry
	cache.mu.Unlock()
	if read != nil && read.schema == schema {
		r.renewTree()
		return read, nil, nil
	}

	var flight *residentReadFlight
	var lead bool
	defer func() {
		if !lead {
			return
		}
		flight.read, flight.tree, flight.err = read, tree, err
		flight.panicValue = recover()
		cache.mu.Lock()
		if cache.flight == flight {
			cache.entry, cache.flight = read, nil
			r.chargeKeptLocked()
		}
		close(flight.done)
		cache.mu.Unlock()
		if flight.panicValue != nil {
			panic(flight.panicValue)
		}
	}()

	var snapshot *pmdoc.Node
	var besideTree bool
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
		if snapshot = r.documentOfTree(schema); snapshot == nil {
			besideTree = true
			snapshot, err = pmdoc.ReadOwnedInView(view, r.fragment)
		}
	})
	if moved != nil {
		return nil, nil, moved
	}
	if read != nil {
		return read, nil, nil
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
			return flight.read, flight.tree, flight.err
		}
	}
	valid, validErr := validOwnedTree(snapshot, err)
	if validErr != nil {
		if moved := schemaMovedFrom(schema); moved != nil {
			return nil, nil, moved
		}
		return nil, nil, validErr
	}
	rebuilt := rendered != nil && !rendered.madeUnder(schema)
	if rebuilt {
		rendered, err = layoutRenderingOf(schema, valid.Node())
	}
	if err == nil {
		read, err = assembleResidentRead(valid, rendered)
	}
	if moved := schemaMovedFrom(schema); moved != nil {
		return nil, nil, moved
	}
	if err != nil {
		return nil, valid.Node(), nil
	}
	r.hooks.residentBuildPublish(r.room)
	read.schema = schema
	read.weight = read.measure()
	read.tree = valid.Node()
	if besideTree {
		read.weight += treeWeight(read.tree)
	}
	return read, nil, nil
}

func assembleResidentRead(tree pmdoc.ValidDocument, rendered *layoutRendering) (*documentRead, error) {
	index, rows, err := tree.BlockIndexAndTableRows()
	if err != nil {
		return nil, err
	}
	read, err := assembleDocumentRead(tree, rows, rendered)
	if err != nil {
		return nil, err
	}
	read.index = index
	return read, nil
}
