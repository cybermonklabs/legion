package docs

import (
	"context"
	"slices"
	"sync"
	"weak"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// residentRendering belongs to one live room. entry, rendering and flight can describe only
// generation, which the commit note moves under the live document's write lock. mu protects
// every field except fragment, the live root set during load. No holder of mu takes the live
// document's or replica's lock.
type residentRendering struct {
	fragment   *crdt.YXmlFragment
	mu         sync.Mutex
	generation uint64
	entry      *documentRead
	rendering  *replicaRendering
	flight     *residentReadFlight
	// loaded is the load's rendering, held weakly until the replica takes its base.
	loaded weak.Pointer[replicaRendering]
	// base keeps the markdown and layout from a successful generation-zero read until the
	// replica starts. The first log base has that fragment even if the live room has moved
	// on, and the independent base holder does not keep the load's weak wrapper alive.
	base      *replicaRendering
	baseTaken bool
}

// takeBase takes and clears the original log base's rendering sources, preferring the load's
// rendering to a generation-zero read's. initial says whether the replica can offer a whole
// rendering of this base to generation-zero reads.
func (cache *residentRendering) takeBase() (base *replicaRendering, fromLoad, initial bool) {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	initial = !cache.baseTaken
	base = cache.base
	cache.base, cache.baseTaken = nil, true
	loaded := cache.loaded.Value()
	cache.loaded = weak.Pointer[replicaRendering]{}
	if loaded != nil {
		return loaded, true, initial
	}
	return base, false, initial
}

// residentReadFlight shares one snapshot and build between the readers of one generation.
// Result fields are published by closing done. A new generation can start its own flight
// without waiting for the old one, whose readers still get the version they asked for.
type residentReadFlight struct {
	done       chan struct{}
	read       *documentRead
	tree       *pmdoc.Node
	err        error
	panicValue any
}

// noteFragmentCommit runs before the live document releases its write lock. A changed
// fragment, including a delete that leaves the state vector alone, drops the previous entry.
// The returned generation travels with exactly this commit in the ordered update log.
func (r *renderedReplica) noteFragmentCommit(_ *crdt.Transaction, view *crdt.ApplyView) any {
	cache := &r.resident
	root := crdt.SharedType(cache.fragment)
	changed := slices.ContainsFunc(view.ChangedTypes(), func(kind crdt.SharedType) bool {
		block, whole := fragmentChange(root, kind)
		return block != nil || whole
	})
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if changed {
		cache.generation++
		cache.entry, cache.rendering, cache.flight = nil, nil, nil
	}
	return cache.generation
}

// keepResidentRendering offers the replica's rendering as of a logged commit. It belongs
// to the live fragment only while the two generations match. A splice has no block offsets
// to offer, even when its markdown did not change. The caller holds the replica's lock.
func (r *renderedReplica) keepResidentRendering(generation uint64) {
	cache := &r.resident
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if generation != cache.generation {
		return
	}
	cache.rendering = nil
	if rendering := r.rendering; rendering != nil && rendering.whole {
		cache.rendering = rendering
	}
}

// dropReplicaRendering clears rendering sources when the replica loses its footing. It
// leaves the read entry alone because that entry was built from live, not from the replica.
// The caller holds the replica's lock.
func (r *renderedReplica) dropReplicaRendering() {
	cache := &r.resident
	cache.mu.Lock()
	cache.loaded = weak.Pointer[replicaRendering]{}
	cache.rendering = nil
	cache.base, cache.baseTaken = nil, true
	cache.mu.Unlock()
}

// publishRead stores the result if the flight still belongs to the current generation and
// releases its waiters either way. The base is independent of the current generation.
func (cache *residentRendering) publishRead(flight *residentReadFlight, base *replicaRendering) {
	cache.mu.Lock()
	if cache.flight == flight {
		cache.entry, cache.flight = flight.read, nil
	}
	if base != nil && !cache.baseTaken {
		cache.base = base
	}
	close(flight.done)
	cache.mu.Unlock()
}

// residentRead returns the current room entry or shares one build of a miss. It joins or
// starts the flight under the live view, the same view the leader reads the tree from.
// Validation and rendering run after releasing that view. If the generation changed,
// the old result answers its readers but cannot replace the room's current entry.
func (r *renderedReplica) residentRead(ctx context.Context, live *crdt.Doc) (*documentRead, *pmdoc.Node, error) {
	cache := &r.resident
	cache.mu.Lock()
	read := cache.entry
	cache.mu.Unlock()
	if read != nil {
		return read, nil, nil
	}

	var flight *residentReadFlight
	var lead bool
	defer func() {
		if lead {
			if value := recover(); value != nil {
				flight.panicValue = value
				cache.publishRead(flight, nil)
				panic(value)
			}
		}
	}()

	var build residentEntryBuild
	live.View(func(view *crdt.ApplyView) {
		cache.mu.Lock()
		read, flight = cache.entry, cache.flight
		if read != nil || flight != nil {
			cache.mu.Unlock()
			return
		}
		flight = &residentReadFlight{done: make(chan struct{})}
		cache.flight, lead = flight, true
		build.rendered = cache.rendering
		if build.rendered == nil && cache.generation == 0 {
			build.rendered = cache.loaded.Value()
		}
		build.prepareBase = cache.generation == 0 && !cache.baseTaken
		cache.mu.Unlock()
		r.paths.residentReadBuilds.Add(1)
		build.snapshot, build.err = pmdoc.ReadOwnedInView(view, cache.fragment)
	})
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
	read, tree, base, err := buildResidentEntry(build)
	flight.read, flight.tree, flight.err = read, tree, err
	cache.publishRead(flight, base)
	return read, tree, err
}

// residentEntryBuild holds what the leader takes from the live view to build an entry.
type residentEntryBuild struct {
	snapshot    *pmdoc.Node
	rendered    *replicaRendering
	prepareBase bool
	err         error
}

// buildResidentEntry validates and assembles a read without holding the live view or the
// cache lock. If the tree does not render or assemble, the caller still gets the validated tree.
func buildResidentEntry(build residentEntryBuild) (*documentRead, *pmdoc.Node, *replicaRendering, error) {
	if build.err != nil {
		return nil, nil, nil, documentSchemaError(build.err)
	}
	valid, err := pmdoc.ValidateReadDocument(build.snapshot)
	if err != nil {
		return nil, nil, nil, documentSchemaError(err)
	}
	rendered := build.rendered
	if build.prepareBase && rendered == nil {
		markdown, offsets, layout, renderErr := documentRenderingValidWithLayout(valid)
		if renderErr != nil {
			return nil, valid.Node(), nil, nil
		}
		rendered = wholeReplicaRendering(markdown, offsets, layout)
	}
	read, err := assembleDocumentRead(valid, rendered)
	if err != nil {
		return nil, valid.Node(), nil, nil
	}
	var base *replicaRendering
	if build.prepareBase {
		// Keep the markdown and layout for the replica, not the load's weakly held wrapper.
		base = &replicaRendering{markdown: rendered.markdown, layout: rendered.layout}
	}
	return read, nil, base, nil
}
