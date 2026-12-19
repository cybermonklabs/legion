package docs

import (
	"context"
	"slices"
	"sync"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// residentRendering belongs to one live room. entry, rendering and flight can describe only
// generation, which the commit note moves under the live document's write lock
// (roomRendering.note); a margin commit also drops the flight (moveMarginGeneration). mu protects
// those fields, and no holder takes the live document's lock or the room's deliver. rendering is
// the room's rendering of generation, which the note sets once it has made that commit's
// rendering, and the load at generation 0 (keepRendering): a read inside the live document's View
// then sees the generation and the rendering of one commit.
// residentRendering holds the live room's cached read entry by fragment generation.
type residentRendering struct {
	mu         sync.Mutex
	generation uint64
	entry      *documentRead
	rendering  *layoutRendering
	flight     *residentReadFlight
	// marginGeneration counts the commits that changed the margin map, which leave the rendering
	// alone; entryMarginGeneration is the count entry's anchor times were read at.
	marginGeneration, entryMarginGeneration uint64
}

// residentReadFlight shares one snapshot and build between the readers of the same fragment and
// margin generations. Result fields are published by closing done. A commit can start a new
// flight without waiting for the old one, whose readers still get the version they asked for.
// tree is kept only on the flight (never on the resident entry) so concurrent ask-text readers
// joining the flight receive the snapshot of that build and drop it once the flight ends.
// sources says its leader records the text's sources, so its entry serves every read.
type residentReadFlight struct {
	done       chan struct{}
	read       *documentRead
	tree       *pmdoc.Node
	times      anchorTimes
	err        error
	panicValue any
	sources    bool
}

// residentRead returns the current room entry or shares one build of a miss. When wantAskTree is
// true and the entry holds an ask block (holdsAsk), it also returns an owned tree of the same
// generation: on a hit, read alongside the entry inside one live.View and validated after; on a
// miss, the build's own owned snapshot, handed to that flight's readers and kept in no entry.
// The leader reads the anchor times of its snapshot's marks in the same view. Validation and
// rendering run after releasing that view. If a fragment or margin commit overtook the flight,
// the old result answers its readers but cannot replace the room's current entry. An entry whose
// margin map changed since it read its anchor times takes them again under the view, without
// rendering. Where the read builds or joins a build, times receives that build's anchor times.
//
// times is not nil exactly for a read that serves sources (askedText under WithTextSources). Such
// a read takes no entry built from a splice's rendering, which recorded none (withoutSources), and
// joins no flight whose leader records none (residentReadFlight.sources): it leads a build that
// records them in its place, which replaces that entry, and becomes the room's flight, so the
// earlier flight answers only its own readers. So a read waits out at most one build.
func (r *roomRendering) residentRead(ctx context.Context, live *crdt.Doc, wantAskTree bool, times *anchorTimes) (read *documentRead, tree *pmdoc.Node, err error) {
	wantSources := times != nil
	usable := func(read *documentRead) bool {
		return read != nil && (!wantSources || !read.withoutSources)
	}
	cache := &r.resident
	cache.mu.Lock()
	read = cache.entry
	if cache.entryMarginGeneration != cache.marginGeneration {
		read = nil
	}
	cache.mu.Unlock()
	if usable(read) && (!wantAskTree || !read.holdsAsk) {
		return read, nil, nil
	}

	var flight *residentReadFlight
	var flightTree *pmdoc.Node
	var buildTimes anchorTimes
	var lead bool
	defer func() {
		if !lead {
			return
		}
		flight.read, flight.tree, flight.times, flight.err = read, flightTree, buildTimes, err
		flight.panicValue = recover()
		cache.mu.Lock()
		if cache.flight == flight {
			cache.entry, cache.flight = read, nil
			cache.entryMarginGeneration = cache.marginGeneration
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
		if read != nil && cache.entryMarginGeneration != cache.marginGeneration {
			if len(read.sources.Anchors) != 0 {
				refreshed := *read
				refreshed.sources.Anchors = slices.Clone(read.sources.Anchors)
				refreshed.sources.setAnchorTimes(func(id string) *string {
					return marginTimeInView(view, r.margin, id)
				})
				cache.entry, read = &refreshed, &refreshed
			}
			cache.entryMarginGeneration = cache.marginGeneration
		}
		if !usable(read) {
			read = nil
		}
		if read != nil {
			cache.mu.Unlock()
			if wantAskTree && read.holdsAsk {
				snapshot, err = pmdoc.ReadOwnedInView(view, r.fragment)
			}
			return
		}
		if flight != nil && (!wantSources || flight.sources) {
			cache.mu.Unlock()
			return
		}
		flight = &residentReadFlight{done: make(chan struct{}), sources: wantSources}
		cache.flight, lead = flight, true
		rendered = cache.rendering
		cache.mu.Unlock()
		r.paths.residentReadBuilds.Add(1)
		snapshot, err = pmdoc.ReadOwnedInView(view, r.fragment)
		if err == nil {
			buildTimes = anchorTimesInView(view, r.margin, snapshot)
		}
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
			if times != nil {
				*times = flight.times
			}
			if flight.read != nil && !wantAskTree {
				return flight.read, nil, flight.err
			}
			return flight.read, flight.tree, flight.err
		}
	}
	if times != nil {
		*times = buildTimes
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
	read, err = assembleDocumentRead(valid, rendered, wantSources)
	if err != nil {
		flightTree = valid.Node()
		return nil, flightTree, nil
	}
	if rendered != nil && rendered.sources != nil {
		// The room's rendering is never written: the entry takes the anchor times into its own
		// copy of the segments.
		read.sources.Anchors = slices.Clone(read.sources.Anchors)
	}
	read.sources.setTimes(buildTimes)
	if read.holdsAsk {
		flightTree = valid.Node()
		if wantAskTree {
			tree = flightTree
		}
	}
	return read, tree, nil
}

// anchorTimesInView is readAnchorTimes of tree, read through view, which holds the live
// document's read lock: the margin record's creation time of each anchor mark tree holds.
func anchorTimesInView(view *crdt.ApplyView, margin *crdt.YMap, tree *pmdoc.Node) anchorTimes {
	return anchorTimesOf(tree, func(id string) *string {
		return marginTimeInView(view, margin, id)
	})
}

// marginTimeInView is markCreationTime read through view, which takes no lock the view's
// holder already holds.
func marginTimeInView(view *crdt.ApplyView, margin *crdt.YMap, id string) *string {
	entry, _ := view.MapGet(margin, id)
	return marginEntryCreationTime(entry)
}
