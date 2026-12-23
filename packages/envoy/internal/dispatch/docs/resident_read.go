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
	flight     *residentReadFlight
	spelled    *layoutRendering
}

type residentReadFlight struct {
	done       chan struct{}
	read       *documentRead
	tree       *pmdoc.Node
	err        error
	panicValue any
}

type roomReadRendering func(ctx context.Context, tree pmdoc.ValidDocument) (*layoutRendering, bool, error)

// A reader whose build's lead ended with its own context's error, while the reader's own context
// goes on, reads again, leading a build of its own.
func (r *roomRendering) residentRead(ctx context.Context, live *crdt.Doc, wantAskTree bool, render roomReadRendering) (read *documentRead, tree *pmdoc.Node, err error) {
	for {
		read, tree, err = r.residentReadOnce(ctx, live, wantAskTree, render)
		if !isContextError(err) || ctx.Err() != nil {
			return read, tree, err
		}
	}
}

func isContextError(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func (r *roomRendering) residentReadOnce(ctx context.Context, live *crdt.Doc, wantAskTree bool, render roomReadRendering) (read *documentRead, tree *pmdoc.Node, err error) {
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
	var rendered, spelled *layoutRendering
	var renderedHere bool
	defer func() {
		if !lead {
			return
		}
		flight.read, flight.tree, flight.err = read, flightTree, err
		flight.panicValue = recover()
		cache.mu.Lock()
		if cache.flight == flight {
			cache.entry, cache.flight = read, nil
			if renderedHere && cache.rendering == nil {
				cache.rendering, cache.spelled = rendered, spelled
			}
		}
		close(flight.done)
		cache.mu.Unlock()
		if flight.panicValue != nil {
			panic(flight.panicValue)
		}
	}()

	var snapshot *pmdoc.Node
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
	if rendered == nil {
		var kept bool
		if rendered, kept, err = render(ctx, valid); err != nil {
			return nil, nil, err
		}
		renderedHere = true
		if kept {
			spelled = rendered
		}
	}
	read, err = assembleDocumentRead(valid, func() (*layoutRendering, error) { return rendered, nil })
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
