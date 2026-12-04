package docs

import (
	"context"
	"fmt"
	"log/slog"
	"sync"

	"github.com/reearth/ygo/crdt"
)

// A live write's own updates are stored directly after the room state its fork was read at (its
// read point), and the browser updates the room commits after that read and before it takes the
// write are stored after the write's. The room's update observer measured each of
// those against a room without the write, while its stored prefix holds the write, so each is
// measured again, as it is stored, against a state that holds the write: the room's shadow. Nothing
// waits for the write's publish to reach the room instead: the publish's apply can block on ygo's
// full persistence channel while the room's worker, which drains that channel, would wait on it.

// roomShadow is what a committed live write leaves its room (Ledger.commit, installShadowLocked):
// its frozen fork, the room as the write's read found it with the write's own updates applied,
// and the window of the room instance's commit positions whose classes are measured on it again.
// A durable class of that instance with from < seq < until is provisional; until is 0, open, until
// the drain that hands over the write's last published update sets it (reachShadow). Whoever
// stores a provisional class - the room's worker, a settlement, the next write, each in seq order
// inside flushThrough - applies it to doc and stores the class that render gives (measure).
//
// cursor, load, from, until and repairs are guarded by the mu of the state holding the shadow
// (roomState.shadow); doc and what follows it by the shadow's own mu, which is taken holding no
// other lock: never under a state's mu or a room's deliver. A state holds one shadow, freed once no
// provisional class is left (dropDrainedShadowLocked), when the write's publish ends without
// reaching the instance (closeShadow), or when the room fails (failRoomLocked). A shadow freed
// by either of the first two lets go of its document and measures nothing on it again (release).
type roomShadow struct {
	// cursor names the room instance whose classes the shadow measures. A cold write
	// (coldFork) whose room was still loading at its commit names the load instead, whose
	// instance the shadow measures once the load leaves one (cursorLocked).
	cursor *roomCursor
	load   *roomLoad
	from   uint64
	until  uint64
	// repairs are the repair updates the instance took inside the window, in commit order: the
	// classes after one are measured on a state that holds it (classifyDrained).
	repairs []shadowRepair
	// logger is the service's logger as the service holds it (Service.logger), set as the shadow
	// is installed, before any measure reads it (installShadowLocked), and resolved at each line
	// (logTo).
	logger *slog.Logger

	// What a measure rebuilds the write's state from, in proportion to the change and not to
	// the document (rebuilt): service and room read the committed rows, which through the
	// measure hold everything the write was made on and the write's own appends and nothing
	// after them - the flush holds the document's advisory lock and stores the window's own
	// classes only after every measure - and parked is what the room held parked at the write's
	// read point, which those rows do not carry (liveWrite.parked). The rebuilt document is
	// dropped with the measure, so the shadow holds none between them. rebuild stands in for
	// the rows where a test gives the shadow a state of its own; nil reads them.
	service *Service
	room    string
	parked  []byte
	rebuild func() (*crdt.Doc, error)

	mu sync.Mutex
	// released marks a shadow whose window is closed and whose measures stand down (release).
	released bool
}

type shadowRepair struct {
	seq    uint64
	update []byte
}

func (w *liveWrite) newShadow(service *Service) *roomShadow {
	if w.finished || len(w.updates) == 0 || (!w.cold && w.point.cursor == nil) {
		return nil
	}
	w.shadow = &roomShadow{cursor: w.point.cursor, from: w.point.seq, service: service, room: w.artifactID, parked: w.parked}
	return w.shadow
}

// installShadowLocked makes shadow room's shadow, once the write that left it has committed and
// before its state, held across that commit (commitConsuming), lets a durable writer queued on the
// document's advisory lock read the room's queue. It replaces the state's earlier shadow, whose
// provisional classes the write stored ahead of its own (Ledger.flushThrough): each lies before the
// earlier write's last published update, which the write's read held. A cold write's shadow names
// the instance resident now, else the load under way; with neither, the room that loads next reads
// the write from the store and needs none. A shadow it does not install lets go of its document,
// so a cold write's fork is collected at releaseFork, before the publish. The
// caller holds state.mu.
func (s *Service) installShadowLocked(room string, state *roomState, shadow *roomShadow) {
	if state.released || state.failed != nil {
		shadow.released = true
		return
	}
	if shadow.cursor == nil {
		if live := s.srv.GetDoc(room); live != nil {
			shadow.cursor = s.cursorOf(live)
		} else if loading, ok := s.roomLoads.Load(room); ok {
			shadow.load = loading.(*roomLoad)
		}
		if shadow.cursor == nil && shadow.load == nil {
			shadow.released = true
			return
		}
	}
	shadow.logger = s.logger
	state.shadow = shadow
}

// cursorLocked is the instance the shadow measures, nil while the load it names has left none.
// The caller holds the mu of the state holding the shadow.
func (sh *roomShadow) cursorLocked() *roomCursor {
	if sh.cursor == nil && sh.load != nil {
		sh.load.mu.Lock()
		if instance := sh.load.instance; instance != nil {
			sh.cursor = &instance.cursor
		}
		sh.load.mu.Unlock()
		if sh.cursor != nil {
			sh.load = nil
		}
	}
	return sh.cursor
}

// shadowWindow is a state's shadow and its window as of one hold of the state's mu: what a flush
// measures its classes against once it has released that lock.
type shadowWindow struct {
	shadow  *roomShadow
	cursor  *roomCursor
	from    uint64
	until   uint64
	repairs []shadowRepair
}

// shadowWindowLocked is state's shadow window, the zero window while it holds no shadow. The caller
// holds state.mu.
func (state *roomState) shadowWindowLocked() shadowWindow {
	shadow := state.shadow
	if shadow == nil {
		return shadowWindow{}
	}
	return shadowWindow{shadow: shadow, cursor: shadow.cursorLocked(), from: shadow.from, until: shadow.until, repairs: shadow.repairs}
}

func (w shadowWindow) provisional(cursor *roomCursor, seq uint64) bool {
	return w.cursor != nil && cursor == w.cursor && seq > w.from && (w.until == 0 || seq < w.until)
}

// recordRepairLocked keeps a repair's update the room took at seq inside state's shadow window, for
// the classes after it (measure). The caller holds state.mu.
func (state *roomState) recordRepairLocked(class documentUpdateClass) {
	if window := state.shadowWindowLocked(); window.provisional(class.cursor, class.seq) {
		window.shadow.repairs = append(window.shadow.repairs, shadowRepair{seq: class.seq, update: class.update})
	}
}

// dropDrainedShadowLocked frees state's shadow once its window is closed and no provisional class
// is left unstored, and returns the shadow it dropped, for the caller to let go of its document
// once it holds no state lock (release). The caller holds state.mu.
func (state *roomState) dropDrainedShadowLocked() *roomShadow {
	window := state.shadowWindowLocked()
	if window.shadow == nil || window.until == 0 {
		return nil
	}
	for _, class := range state.updateClasses {
		if class.durable && !class.stored.Load() && window.provisional(class.cursor, class.seq) {
			return nil
		}
	}
	state.shadow = nil
	return window.shadow
}

// release lets go of a dropped shadow's document and its rendering: the fork the write that left
// the shadow was made on. It marks the shadow released, which is what a measure still to run on
// it answers by (measure): a flush copies the room's window under the state's mu and measures its
// classes after it has let that lock go (Service.flushThrough, storedClasses), so a drop can land
// between the two, and a class measured on a document that is gone would render nothing and count
// as a content change. Dropped, a shadow is reachable only through the origin of the room
// transaction that applied the write's last update (liveWriteOrigin.shadow), and ygo keeps the
// last subscription an update observer unsubscribes in the backing array of the room document's
// observer slice (crdt.Doc.OnUpdate, which shifts the slice down over the removed entry) - so the
// publish's own capturing observer (applyCaptured) left the room holding the whole fork, a second
// copy of a heavy document for a write that has long since answered (liveWrite.releaseFork says
// why that matters), until the next publish took that slot. The caller holds no state lock: a
// shadow's mu is taken holding no other (roomShadow). A nil shadow releases nothing.
func (sh *roomShadow) release() {
	if sh == nil {
		return
	}
	sh.mu.Lock()
	sh.released = true
	sh.mu.Unlock()
}

// reachShadow closes shadow's window at seq, the commit position the drain of room's instance
// cursor names handed over the write's last published update at, and frees it when nothing in it
// is left unstored. A publish that reached another instance than the one the shadow measures - the
// room was replaced, or a cold write's room loaded holding the write - leaves no class to measure.
func (s *Service) reachShadow(room string, shadow *roomShadow, cursor *roomCursor, seq uint64) {
	state := s.lockExistingState(room)
	if state == nil {
		return
	}
	// Deferred before the unlock below, so it runs after it: a shadow this drops lets go of its
	// document holding no state lock.
	var dropped *roomShadow
	defer func() { dropped.release() }()
	defer s.unlockState(room, state)
	if state.shadow != shadow {
		return
	}
	if shadow.cursorLocked() != cursor {
		state.shadow, dropped = nil, shadow
		return
	}
	shadow.until = seq
	dropped = state.dropDrainedShadowLocked()
}

// closeShadow ends write's shadow once its publish has returned: a window the publish never closed
// - it failed, or the room took nothing from it, holding the write already - has no class to
// measure again.
func (s *Service) closeShadow(write *liveWrite) {
	shadow := write.shadow
	if shadow == nil {
		return
	}
	write.shadow = nil
	state := write.state
	state.mu.Lock()
	var dropped *roomShadow
	if state.shadow == shadow && shadow.until == 0 {
		state.shadow, dropped = nil, shadow
	}
	s.unlockState(write.artifactID, state)
	dropped.release()
}

// storedClass is the class a flushed update is stored with, and the credit its append takes
// (UpdateCredit.take).
type storedClass struct {
	changed bool
	credit  *UpdateCredit
}

// storedClasses is the class each of classes, in seq order, is stored with: the one its update
// observer recorded, or for a provisional class the one window's shadow measures. A class measured
// again from a change to none writes no author, though its in-flight credit still lands with it
// (markStored); one measured from none to a change writes the authors the room recorded for it
// (documentUpdateClass.roomCredit). Every measure runs here, before the flush's first append.
func storedClasses(room string, window shadowWindow, classes []*queuedClass) []storedClass {
	stored := make([]storedClass, len(classes))
	for index, class := range classes {
		stored[index] = storedClass{changed: class.contentChanged, credit: class.credit}
		if window.shadow == nil || !window.provisional(class.cursor, class.seq) {
			continue
		}
		changed := window.shadow.measure(room, class, window.repairs, classes[:index])
		switch {
		case !changed:
			stored[index] = storedClass{}
		case !class.contentChanged:
			stored[index] = storedClass{changed: true, credit: class.roomCredit}
		}
	}
	return stored
}

// measure reports whether class's update changed the document's rendered markdown, the measure
// the room's commit note uses (roomRendering.note): true when either side does not render. A
// class is measured once, and the measure is kept on the class, so a flush that rolled back
// leaves it for the next.
//
// The shadow holds no document between measures (roomShadow): each measure rebuilds the state
// the write was made on - the committed rows, which hold the write's own appends and nothing
// after them while the flush holds the document's advisory lock, and what the room held parked
// at the read point - then the window's repairs and the classes of this flush before the
// measured one, each in commit order, and renders the markdown before and after the measured
// class. The rebuilt document is dropped as the measure returns, so the shadow holds a document
// only while it is measuring, and only where a browser committed inside the window.
//
// A shadow released since the flush copied the room's window (release) measures nothing, so the
// class stands as its room's observer recorded it - what a flush that starts after the drop
// stores, since it finds no shadow at all (storedClasses). A rebuild that fails leaves the
// class as its observer recorded it too, logged with its cause.
func (sh *roomShadow) measure(room string, class *queuedClass, repairs []shadowRepair, before []*queuedClass) bool {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if class.shadowed {
		return class.shadowChanged
	}
	if sh.released {
		return class.contentChanged
	}
	doc, err := sh.rebuilt(room)
	if err != nil {
		logTo(sh.logger).Error("dispatch: rebuild a live write's state to measure a room update on it; the update keeps the class its room recorded",
			"room", room, "error", err)
		return class.contentChanged
	}
	// The window's repairs and this flush's earlier classes, in commit order, as the room took
	// them: each lies before the measured class.
	applied := true
	for _, repair := range repairs {
		if repair.seq < class.seq {
			applied = applied && applyToShadow(sh.logger, room, doc, repair.update)
		}
	}
	for _, earlier := range before {
		// Only the window's own classes: one at or below the read point is in the rows the
		// rebuild loaded already, and applying it again would measure the class against itself.
		if earlier.cursor == class.cursor && earlier.seq > sh.from && earlier.seq < class.seq {
			applied = applied && applyToShadow(sh.logger, room, doc, earlier.update)
		}
	}
	was := shadowMarkdown(doc, applied)
	applied = applied && applyToShadow(sh.logger, room, doc, class.update)
	now := shadowMarkdown(doc, applied)
	changed := was == nil || now == nil || *was != *now
	class.shadowed, class.shadowChanged = true, changed
	return changed
}

// rebuilt is the state the write that left this shadow was made on, built for one measure and
// dropped with it: the document's committed rows, decoded as a room's load decodes them
// (buildFork), with what the room held parked at the write's read point applied over them
// (liveWrite.parked). It is counted as one decode of a stored history, tagged shadow (the
// recorder's `loaded`). The caller holds sh.mu.
func (sh *roomShadow) rebuilt(room string) (*crdt.Doc, error) {
	if sh.rebuild != nil {
		return sh.rebuild()
	}
	if sh.service == nil {
		return nil, fmt.Errorf("the shadow of %s knows no service to read the document's rows with", room)
	}
	loaded, err := sh.service.persistence.Load(context.Background(), sh.room)
	if err != nil {
		return nil, fmt.Errorf("read the document's rows for a live write's shadow: %w", err)
	}
	sh.service.blockWork().loadedState(blockWorkShadowState)
	doc, err := buildFork(crdt.NewClientID(), loaded.Update)
	if err != nil {
		return nil, fmt.Errorf("decode the document's rows for a live write's shadow: %w", err)
	}
	if len(sh.parked) > 0 {
		if err := crdt.ApplyUpdateV1(doc, sh.parked, nil); err != nil {
			return nil, fmt.Errorf("apply the read point's parked work to a live write's shadow: %w", err)
		}
	}
	return doc, nil
}

// blockWorkShadowState tags the decode a shadow's measure makes of the document's rows
// (roomShadow.rebuilt), which the recorder holds in `loaded`.
const blockWorkShadowState = "shadow"

// applyToShadow applies update to a measure's rebuilt document and reports whether it took. One
// that does not apply leaves the measure unable to say what the update changed, so every reading
// after it counts as a content change.
func applyToShadow(logger *slog.Logger, room string, doc *crdt.Doc, update []byte) bool {
	if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
		logTo(logger).Error("dispatch: apply a room update to a live write's shadow; later updates it measures count as content changes", "room", room, "error", err)
		return false
	}
	return true
}

// shadowMarkdown is the rendering of a measure's document, and nil where the applies before it
// failed or the document does not render.
func shadowMarkdown(doc *crdt.Doc, applied bool) *string {
	if !applied {
		return nil
	}
	markdown, err := renderFragmentMarkdown(doc.GetXmlFragment(fragmentName))
	if err != nil {
		return nil
	}
	return &markdown
}
