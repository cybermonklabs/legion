package docs

import (
	"context"
	"errors"
	"sync"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// residentRendering belongs to one live room. entry, rendering, flight and spelled can describe
// only generation, which the commit note moves under the live document's write lock
// (roomRendering.note). mu protects those fields, and no holder takes the live document's lock
// or the room's deliver. rendering is the room's rendering of generation, which the note sets
// once it has made that commit's rendering, the load at generation 0 (keepRendering), and a read
// that rendered generation where the room kept none (residentRead): a read inside the live
// document's View then sees the generation and the rendering of one commit. spelled is that read's
// rendering where it reads back as the room's tree, which the next commit's note takes as the
// room's own (adoptReadSpelling).
// residentRendering holds the live room's cached read entry by fragment generation.
type residentRendering struct {
	mu         sync.Mutex
	generation uint64
	entry      *documentRead
	rendering  *layoutRendering
	flight     *residentReadFlight
	spelled    *layoutRendering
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

// roomReadRendering renders a room's tree for a resident read where the room keeps no rendering of
// it: the room's document's readValidRendering, which spells it within a read's place, with
// whether that rendering reads back as the tree, so the room may keep it.
type roomReadRendering func(ctx context.Context, tree pmdoc.ValidDocument) (*layoutRendering, bool, error)

// residentRead returns the current room entry or shares one build of a miss. When wantAskTree is
// true and the entry holds an ask block (holdsAsk), it also returns an owned tree of the same
// generation: on a hit, read alongside the entry inside one live.View and validated after; on a
// miss, the build's own owned snapshot, handed to that flight's readers and kept in no entry.
// Validation and rendering run after releasing that view, outside every lock. Where the room keeps
// no rendering of the generation, the build renders the tree with render, which spells it within a
// read's place, once for every reader of that generation: the rendering then answers each later
// read of it, and the room's next commit splices into it where it reads back as the tree. If the
// generation changed, the old result answers its readers but cannot replace the room's current
// entry. A reader whose build's lead ended with its own context's error, while the reader's own
// context goes on, reads again, leading a build of its own.
func (r *roomRendering) residentRead(ctx context.Context, live *crdt.Doc, wantAskTree bool, render roomReadRendering) (read *documentRead, tree *pmdoc.Node, err error) {
	for {
		read, tree, err = r.residentReadOnce(ctx, live, wantAskTree, render)
		if !isContextError(err) || ctx.Err() != nil {
			return read, tree, err
		}
	}
}

// isContextError reports whether err is a context's end, which a read's lead can meet while the
// readers that joined it still wait.
func isContextError(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// residentReadOnce is one turn of residentRead: a hit, a join of the generation's build, or a
// build it leads.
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
	// rendered is the generation's rendering the build used, and spelled the one it made that the
	// room may keep: each is the room's for the generation once the build publishes it.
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
