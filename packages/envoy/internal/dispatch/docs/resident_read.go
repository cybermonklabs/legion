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
}

// residentReadFlight is no singleflight call, since a reader finds that no read runs and takes its
// snapshot in one view of the document, and builds from it after that view. singleflight's Do would
// hold the view for the whole build, and its DoChan would take the snapshot in a later view.
type residentReadFlight struct {
	done       chan struct{}
	read       *documentRead
	tree       *pmdoc.Node
	err        error
	panicValue any
}

func (r *roomRendering) residentRead(ctx context.Context, live *crdt.Doc, wantAskTree bool) (read *documentRead, tree *pmdoc.Node, err error) {
	cache := &r.resident
	cache.mu.Lock()
	read = cache.entry
	cache.mu.Unlock()
	if read != nil && (!wantAskTree || !read.holdsAsk) {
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
	live.View(func(view *crdt.ApplyView) {
		cache.mu.Lock()
		read, flight = cache.entry, cache.flight
		if read != nil {
			cache.mu.Unlock()
			if wantAskTree && read.holdsAsk {
				snapshot, err = pmdoc.ReadOwnedInView(view, r.fragment)
			}
			return
		}
		if flight != nil {
			cache.mu.Unlock()
			return
		}
		flight = &residentReadFlight{done: make(chan struct{})}
		cache.flight, lead = flight, true
		rendered = cache.rendering
		cache.mu.Unlock()
		r.paths.residentReadBuilds.Add(1)
		snapshot, err = pmdoc.ReadOwnedInView(view, r.fragment)
	})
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
	if r.hooks != nil {
		if hook := r.hooks.beforeResidentBuildPublish.Load(); hook != nil {
			(*hook)(r.room)
		}
	}
	valid, validErr := validOwnedTree(snapshot, err)
	if validErr != nil {
		return nil, nil, validErr
	}
	read, err = assembleDocumentRead(valid, rendered)
	if err != nil {
		flightTree = valid.Node()
		return nil, flightTree, nil
	}
	if read.holdsAsk {
		flightTree = valid.Node()
		if wantAskTree {
			tree = flightTree
		}
	}
	return read, tree, nil
}
