package docs

import (
	"context"
	"sync"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// residentRendering belongs to one live room. entry, rendering and flight can describe only
// generation, which the commit note moves under the live document's write lock
// (roomRendering.note). mu protects those fields, and no holder takes the live document's lock
// or the room's deliver. rendering is the room's rendering of generation, which the note sets
// once it has made that commit's rendering, and the load at generation 0 (keepRendering): a read
// inside the live document's View then sees the generation and the rendering of one commit.
// residentRendering holds the live room's cached read entry by fragment generation.
type residentRendering struct {
	mu         sync.Mutex
	generation uint64
	entry      *documentRead
	rendering  *layoutRendering
	flight     *residentReadFlight
}

// residentReadFlight shares one snapshot and build between the readers of one generation.
// Result fields are published by closing done. A new generation can start its own flight
// without waiting for the old one, whose readers still get the version they asked for.
// tree is kept only on the flight (never on the resident entry) so concurrent ask-text readers
// joining the flight receive the snapshot of that build and drop it once the flight ends.
type residentReadFlight struct {
	done       chan struct{}
	read       *documentRead
	tree       *pmdoc.Node
	err        error
	panicValue any
}

// residentRead returns the current room entry or shares one build of a miss. When wantAskTree is
// true and the entry holds an ask block (holdsAsk), it also returns an owned tree of the same
// generation: on a hit, read alongside the entry inside one live.View and validated after; on a
// miss, the build's own owned snapshot, handed to that flight's readers and kept in no entry.
// Validation and rendering run after releasing that view. If the generation changed, the old
// result answers its readers but cannot replace the room's current entry.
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
