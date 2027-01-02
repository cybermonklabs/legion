package docs

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type residentRendering struct {
	mu         sync.Mutex
	generation uint64
	entry      *documentRead
	flight     *residentReadFlight
	blockBytes int64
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

func (r *roomRendering) residentRead(ctx context.Context, live *crdt.Doc, wantAskTree bool) (*documentRead, *pmdoc.Node, error) {
	answer, err := underOneSchema(ctx, func(ctx context.Context, schema pmdoc.Schema) (residentAnswer, error) {
		read, tree, err := r.residentReadUnder(ctx, live, wantAskTree, schema)
		return residentAnswer{read: read, tree: tree}, err
	})
	return answer.read, answer.tree, err
}

func (r *roomRendering) residentReadUnder(ctx context.Context, live *crdt.Doc, wantAskTree bool, schema pmdoc.Schema) (*documentRead, *pmdoc.Node, error) {
	cache := &r.resident
	cache.mu.Lock()
	read := cache.entry
	cache.mu.Unlock()
	if read != nil && read.schema == schema && (!wantAskTree || !read.holdsAsk) {
		return read, nil, nil
	}

	var flight *residentReadFlight
	var snapshot *pmdoc.Node
	var at textPoint
	var readErr, moved error
	lead := false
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
				snapshot, readErr = pmdoc.ReadOwnedInView(view, r.fragment)
			}
			return
		}
		if flight != nil && flight.schema == schema {
			cache.mu.Unlock()
			return
		}
		flight = &residentReadFlight{schema: schema, done: make(chan struct{})}
		cache.flight, lead = flight, true
		cache.mu.Unlock()
		r.paths.residentReadBuilds.Add(1)
		at = r.textPoint()
		snapshot, readErr = pmdoc.ReadOwnedInView(view, r.fragment)
	})
	switch {
	case moved != nil:
		return nil, nil, moved
	case read != nil && (!wantAskTree || !read.holdsAsk):
		return read, nil, nil
	case read != nil:
		valid, err := validOwnedTree(snapshot, readErr)
		if err != nil {
			return nil, nil, err
		}
		return read, valid.Node(), nil
	case lead:
		go r.buildResidentRead(flight, at, snapshot, readErr)
	default:
		r.paths.residentReadJoins.Add(1)
	}
	select {
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	case <-flight.done:
	}
	if flight.panicValue != nil {
		panic(flight.panicValue)
	}
	if flight.read != nil && !wantAskTree {
		return flight.read, nil, flight.err
	}
	return flight.read, flight.tree, flight.err
}

func (r *roomRendering) buildResidentRead(flight *residentReadFlight, at textPoint, snapshot *pmdoc.Node, readErr error) {
	cache := &r.resident
	defer func() {
		flight.panicValue = recover()
		cache.mu.Lock()
		defer cache.mu.Unlock()
		if cache.flight == flight {
			cache.entry, cache.flight = flight.read, nil
			r.chargeKeptLocked()
		}
		close(flight.done)
	}()
	flight.read, flight.tree, flight.err = r.residentReadOf(flight.schema, at, snapshot, readErr)
	if moved := schemaMovedFrom(flight.schema); moved != nil {
		flight.read, flight.tree, flight.err = nil, nil, moved
	}
}

func (r *roomRendering) residentReadOf(schema pmdoc.Schema, at textPoint, snapshot *pmdoc.Node, readErr error) (*documentRead, *pmdoc.Node, error) {
	valid, err := validOwnedTree(snapshot, readErr)
	if err != nil {
		return nil, nil, err
	}
	text, err := at.text(r.serving, valid.Node())
	var read *documentRead
	if err == nil {
		read, err = assembleDocumentRead(valid, text.Document)
	}
	switch {
	case errors.Is(err, ErrServiceUnavailable):
		return nil, nil, err
	case err != nil && r.serving.Err() != nil:
		return nil, nil, fmt.Errorf("%w: %w", ErrServiceUnavailable, err)
	case err != nil:
		return nil, valid.Node(), nil
	}
	r.hooks.residentBuildPublish(r.room)
	read.schema = schema
	read.weight = read.measure()
	if !read.holdsAsk {
		return read, nil, nil
	}
	return read, valid.Node(), nil
}
