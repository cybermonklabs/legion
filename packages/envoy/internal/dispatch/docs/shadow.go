package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
)

// A live write's own updates are stored directly after the room state its one read of the
// document found (its read point), and the browser updates the room commits after that read and
// before it takes the write are stored after the write's. The room's commit note measured
// each of those against a room without the write, while its stored prefix holds the write, so
// each is measured again, as it is stored, against a state that holds the write: the room's
// shadow. Nothing waits for the write's publish to reach the room instead: the publish's apply
// can block on ygo's full persistence channel while the room's worker, which drains that
// channel, would wait on it.

// roomShadow is what a committed live write leaves its room (Ledger.commit, installShadowLocked):
// the window of the room instance's commit positions whose classes are measured again on the
// state the write was made on, and the write's prefix, which each measure rebuilds that state
// from. A durable class of that instance with from < seq < until is provisional; until is 0,
// open, until the drain that hands over the write's last published update sets it (reachShadow).
// Whoever stores a provisional class - the room's worker, a settlement, the next write, each in
// seq order inside flushThrough - stores the class measure gives it, and the write's own publish
// measures every class of the window still unmeasured before it returns (measureWindow).
//
// cursor, load, from, until and repairs are guarded by the mu of the state holding the shadow
// (roomState.shadow); the write's prefix and what follows it by the shadow's own mu, which is
// taken holding no other lock: never under a state's mu or a room's deliver. A state holds one
// shadow, freed once no provisional class is left (dropDrainedShadowLocked), when the write's
// publish ends without reaching the instance (closeShadow), or when the room fails
// (failRoomLocked). A shadow freed by any of those, and one whose publish has measured its whole
// window, lets go of the write's prefix and measures nothing again (release).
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

	// service and room name the document whose stored rows a measure reads the write's prefix
	// from, and count what that read cost (rebuilt). rebuild stands in for the read where a
	// test gives the shadow a state of its own; nil reads the rows.
	service *Service
	room    string
	rebuild func() (*crdt.Doc, error)

	mu sync.Mutex
	// released marks a shadow whose measures stand down and whose prefix is gone (release).
	released bool
	// The write's prefix, what a measure rebuilds the state the write was made on from, in
	// proportion to the change and not to the document (rebuilt). prefix is the version the
	// document stood at just before the write's first append, so the rows at or below it hold
	// everything the write was made on - the room's updates through its read point, which the
	// write's own flush stored ahead of its appends (Ledger.flushThrough) - and none of the
	// write's own, whose replay as a remote update would drain a delete parked against it
	// (fold.go). parked is what the room held parked at that read point, which those rows do
	// not carry (liveWrite.parked). updates are the write's own, split at its last abandon
	// boundary so applyWriteUpdates preserves local pending work and retries replayed work.
	// measured are the window's classes this shadow has been
	// asked to measure, in seq order with the update each carried: the rows stop at the prefix
	// and hold none of them, so each measure applies the ones before its own class itself.
	prefix   persistence.Version
	parked   []byte
	updates  [][]byte
	replayed int
	measured []shadowRepair
}

// shadowRepair is one update the measures after it run on, at the commit position the room took
// it: a repair the instance took inside the window (recordRepairLocked), or a window class this
// shadow has been asked to measure (keepMeasuredLocked).
type shadowRepair struct {
	seq    uint64
	update []byte
}

// newShadow is the shadow write leaves its room at its commit, and nil where it leaves none: a
// write that appended nothing, a write that wrote the marks map alone, and a warm write whose
// read point stands behind no room instance. A write of the marks map alone measures every class
// of its window the same with the write as without it - a rendering reads the fragment, never
// the marks map - so the room's own measures stand, and no measure decodes the document's rows
// for it. It keeps the write's prefix, which the measures of its window rebuild the write's state
// from (roomShadow) and which the last of them lets go of (release). A write whose transaction
// replaced the document's stored history keeps the empty prefix that rebuild left behind and the
// updates from its seed on, as the write's own speculations take them (reseatRebuilt,
// liveWrite.priors): the rows the seed replaced are gone from the store.
func (w *liveWrite) newShadow(service *Service) *roomShadow {
	if w.finished || len(w.updates) == 0 || !w.writesFragment || (!w.cold && w.point.cursor == nil) {
		return nil
	}
	prefix, updates, replayed := w.versions[0]-1, w.updates, w.replayed
	if w.rebuilt {
		prefix, updates, replayed = 0, w.updates[w.rebuiltAt:], max(0, w.replayed-w.rebuiltAt)
	}
	w.shadow = &roomShadow{
		cursor: w.point.cursor, from: w.point.seq, service: service, room: w.artifactID,
		prefix: prefix, parked: w.parked, updates: updates, replayed: replayed,
	}
	return w.shadow
}

// installShadowLocked makes shadow room's shadow, once the write that left it has committed and
// before its state, held across that commit (commitConsuming), lets a durable writer queued on the
// document's advisory lock read the room's queue. It replaces the state's earlier shadow, whose
// provisional classes the write stored ahead of its own (Ledger.flushThrough): each lies before the
// earlier write's last published update, which the write's read held. A cold write's shadow names
// the instance resident now, else the load under way; with neither, the room that loads next reads
// the write from the store and needs none. A shadow it does not install is marked released,
// so it measures nothing and retains no update prefix once the write ends.
// The caller holds state.mu.
func (s *Service) installShadowLocked(room string, state *roomState, shadow *roomShadow) {
	// This shadow is not installed yet and is shared with no one, so these writes need no shadow.mu.
	if state.released || state.failed != nil {
		shadow.released = true
		shadow.prefix, shadow.parked, shadow.updates, shadow.measured = 0, nil, nil, nil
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
			shadow.prefix, shadow.parked, shadow.updates, shadow.measured = 0, nil, nil, nil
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
// is left unstored, and returns the shadow it dropped, for the caller to let go of the write's
// prefix once it holds no state lock (release). The caller holds state.mu.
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

// release ends a shadow's measures and lets go of the write's prefix: the version its rows are
// read through, the read point's parked bytes, the write's own updates and the window's measured
// classes, which together are the bytes the shadow holds between its measures (roomShadow). It
// marks the shadow released, which is what a measure still to run on it answers by (measure): a
// flush copies the room's window under the state's mu and measures its classes after it has let
// that lock go (Service.flushThrough, storedClasses), so a drop can land between the two, and a
// measure with no prefix left to rebuild from stores the class its room's observer recorded.
//
// Every shadow is released: by the drop that frees it (dropDrainedShadowLocked, closeShadow,
// failRoomLocked), and otherwise by the publish once it has measured the whole window
// (measureWindow), since no class enters a closed window and the prefix would otherwise stay
// resident until the room stored the last of them. Dropped, a shadow is reachable only through
// the origin of the room transaction that applied the write's last update (liveWriteOrigin.shadow),
// and ygo keeps the last subscription an update observer unsubscribes in the backing array of the
// room document's observer slice (crdt.Doc.OnUpdate, which shifts the slice down over the removed
// entry), so what a shadow holds outlives the write that left it by a publish or two.
//
// The caller holds no state lock: a shadow's mu is taken holding no other (roomShadow). A nil
// shadow releases nothing, and releasing one twice is releasing it once.
func (sh *roomShadow) release() {
	if sh == nil {
		return
	}
	sh.mu.Lock()
	sh.released = true
	sh.prefix, sh.parked, sh.updates, sh.measured = 0, nil, nil, nil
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

// measureWindow measures every class of write's shadow window not measured yet, in seq order,
// once the publish has reached the room and before it returns (publishLiveWrite): the drain of
// the write's last published update closed the window (reachShadow), so no class enters it after
// this, and each measure is kept on its class for whichever flush stores it (measure). It is the
// last measure the write's prefix is read for - a flush that came first measured its own classes
// as it stored them - so the shadow lets go of the prefix here (release). A window the publish
// never closed is left to closeShadow, which drops the shadow: its room took nothing of the
// write, so nothing it committed was classified without it.
//
// It reads the room's queue under the state's mu and measures with that lock let go, as a flush
// does (flushRun), and runs the hook a test drops the shadow in between the two
// (Service.beforeFlushMeasure).
func (s *Service) measureWindow(write *liveWrite) {
	shadow := write.shadow
	if shadow == nil {
		return
	}
	state := s.lockExistingState(write.artifactID)
	if state == nil {
		return
	}
	window := state.shadowWindowLocked()
	measuring := window.shadow == shadow && window.until != 0
	var taking []*queuedClass
	if measuring {
		// The queue is in the order the room's observer recorded it, which is seq order for
		// each instance, and provisional takes this instance's classes alone.
		for _, class := range state.updateClasses {
			if class.durable && !class.stored.Load() && window.provisional(class.cursor, class.seq) {
				taking = append(taking, class)
			}
		}
	}
	s.unlockState(write.artifactID, state)
	if !measuring {
		return
	}
	if len(taking) > 0 && s.beforeFlushMeasure != nil {
		s.beforeFlushMeasure(write.artifactID)
	}
	shadow.measureBatch(write.artifactID, taking, window.repairs)
	shadow.release()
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
// (documentUpdateClass.roomCredit). Every measure a flush makes runs here, before its first
// append; the publish measures whatever is left of the window (measureWindow).
func storedClasses(room string, window shadowWindow, classes []*queuedClass) []storedClass {
	var provisional []*queuedClass
	for _, class := range classes {
		if window.shadow != nil && window.provisional(class.cursor, class.seq) {
			provisional = append(provisional, class)
		}
	}
	var measured []bool
	if len(provisional) > 0 {
		measured = window.shadow.measureBatch(room, provisional, window.repairs)
	}
	stored := make([]storedClass, len(classes))
	next := 0
	for index, class := range classes {
		stored[index] = storedClass{changed: class.contentChanged, credit: class.credit}
		if window.shadow == nil || !window.provisional(class.cursor, class.seq) {
			continue
		}
		changed := measured[next]
		next++
		switch {
		case !changed:
			stored[index] = storedClass{}
		case !class.contentChanged:
			stored[index] = storedClass{changed: true, credit: class.roomCredit}
		}
	}
	return stored
}

// measure measures one repair through the same ordered path as a flush's batch.
func (sh *roomShadow) measure(room string, class *queuedClass, repairs []shadowRepair) bool {
	return sh.measureBatch(room, []*queuedClass{class}, repairs)[0]
}

// measureBatch measures classes in sequence order, rebuilding the prefix at most once.
// The rebuilt document advances through repairs and measured classes and is dropped on return;
// only each class's verdict and update survive for a later flush that rolled back. A class that
// follows another with nothing applied between them reads that class's rendering as its own
// before, so the document is not rendered twice in the same state.
func (sh *roomShadow) measureBatch(room string, classes []*queuedClass, repairs []shadowRepair) []bool {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	changed := make([]bool, len(classes))
	for _, class := range classes {
		if !sh.released {
			sh.keepMeasuredLocked(class)
		}
	}
	var doc *crdt.Doc
	var cause string
	repairAt, measuredAt := 0, 0
	applied := true
	var prevNow *string
	for index, class := range classes {
		if class.shadowed {
			changed[index] = class.shadowChanged
			continue
		}
		if sh.released {
			changed[index] = sh.departed(class, shadowCauseReleased)
			continue
		}
		if doc == nil && cause == "" {
			var err error
			doc, err = sh.rebuilt(room)
			switch {
			case errors.Is(err, errPrefixFolded):
				cause = shadowCausePrefixFolded
				logTo(sh.logger).Info("dispatch: a compaction folded the rows a live write's shadow measures a room update on; the update keeps the class its room recorded",
					"room", room, "prefix", int64(sh.prefix), "seq", class.seq)
			case err != nil:
				cause = shadowCauseRebuildFailed
				logTo(sh.logger).Error("dispatch: rebuild a live write's state to measure a room update on it; the update keeps the class its room recorded",
					"room", room, "error", err)
			}
		}
		if cause != "" {
			changed[index] = sh.departed(class, cause)
			continue
		}
		advanced := false
		for repairAt < len(repairs) || measuredAt < len(sh.measured) {
			repair := repairAt < len(repairs) && (measuredAt == len(sh.measured) || repairs[repairAt].seq <= sh.measured[measuredAt].seq)
			var next shadowRepair
			if repair {
				next = repairs[repairAt]
			} else {
				next = sh.measured[measuredAt]
			}
			if next.seq >= class.seq {
				break
			}
			if repair {
				repairAt++
			} else {
				measuredAt++
			}
			applied = applied && applyToShadow(sh.logger, room, doc, next.update)
			advanced = true
		}
		was := prevNow
		if advanced || prevNow == nil {
			was = shadowMarkdown(doc, applied)
		}
		applied = applied && applyToShadow(sh.logger, room, doc, class.update)
		now := shadowMarkdown(doc, applied)
		prevNow = now
		if measuredAt < len(sh.measured) && sh.measured[measuredAt].seq == class.seq {
			measuredAt++
		}
		changed[index] = was == nil || now == nil || *was != *now
		class.shadowed, class.shadowChanged = true, changed[index]
	}
	return changed
}

// keepMeasuredLocked keeps class among the window's classes this shadow has been asked to
// measure, in seq order with the update it carried: the rows a rebuild reads stop at the write's
// prefix and hold no class of the window, so each measure applies the ones before its own class
// itself. A class kept already - one whose flush rolled back and which another flush measures
// again - is kept once, and a repair, which is no durable class of its own, is kept nowhere but
// among the window's repairs, where the room recorded it (recordRepairLocked). The caller holds
// sh.mu.
func (sh *roomShadow) keepMeasuredLocked(class *queuedClass) {
	if !class.durable {
		return
	}
	at := len(sh.measured)
	for at > 0 && sh.measured[at-1].seq > class.seq {
		at--
	}
	if at > 0 && sh.measured[at-1].seq == class.seq {
		return
	}
	sh.measured = slices.Insert(sh.measured, at, shadowRepair{seq: class.seq, update: class.update})
}

// departed is the class its room's observer recorded, which a measure that could not measure
// takes, counted on the service under the cause it took that path for
// (ShadowMeasureCausesForTest). A shadow with no service of its own, which only a test builds,
// counts nothing. The caller holds sh.mu.
func (sh *roomShadow) departed(class *queuedClass, cause string) bool {
	if sh.service != nil {
		sh.service.shadowMeasures.took(cause)
	}
	return class.contentChanged
}

// errPrefixFolded says a compaction folded the rows a measure rebuilds the write's state from:
// the document's oldest standing row lies above the write's prefix, so no stored row is at or
// below it and that state is nowhere left to read. The measure then takes the class its room's
// observer recorded (measure). Compaction folds no row younger than its tail (compactTail,
// foldPointSQL) and the write's rows are stamped at its commit (Ledger.stampAppendedRows), so a
// window whose measures end at the publish meets this only where the publish is held past the
// tail, or where a build sharing the database folds by an older rule.
var errPrefixFolded = errors.New("a compaction folded the rows below a live write's prefix")

// rebuilt is the state the write that left this shadow was made on, built for one measure and
// dropped with it: the document's stored rows through the write's prefix (MaterializeAt), which
// hold everything the write was made on and none of its own rows, decoded as a room's load
// decodes them (buildFork); then what the room held parked at the write's read point
// (liveWrite.parked); then the write's own updates, applied as the state the write stands on
// holds them, the boundary of its last abandon rebuild included (applyWriteUpdates), which is
// how the write's stored state applies them: pending deletes stay parked across local
// operations and are retried only by replay before an abandon boundary.
// It is counted as one decode of a stored history, tagged shadow (the recorder's `loaded`). The
// caller holds sh.mu.
func (sh *roomShadow) rebuilt(room string) (*crdt.Doc, error) {
	if sh.rebuild != nil {
		return sh.rebuild()
	}
	if sh.service == nil {
		return nil, fmt.Errorf("the shadow of %s knows no service to read the document's rows with", room)
	}
	stored, err := sh.service.persistence.MaterializeAt(context.Background(), sh.room, sh.prefix)
	if err != nil {
		return nil, fmt.Errorf("read the document's rows through version %d for a live write's shadow: %w", int64(sh.prefix), err)
	}
	// A prefix the document had rows at that answers no state at all is one a compaction folded
	// away: every standing row lies above it.
	if sh.prefix > 0 && len(stored) == 0 {
		return nil, errPrefixFolded
	}
	sh.service.blockWork().loadedState(blockWorkShadowState)
	doc, err := buildFork(crdt.NewClientID(), stored)
	if err != nil {
		return nil, fmt.Errorf("decode the document's rows for a live write's shadow: %w", err)
	}
	if len(sh.parked) > 0 {
		if err := crdt.ApplyUpdateV1(doc, sh.parked, nil); err != nil {
			return nil, fmt.Errorf("apply the read point's parked work to a live write's shadow: %w", err)
		}
	}
	if err := applyWriteUpdates(doc, sh.updates, sh.replayed); err != nil {
		return nil, fmt.Errorf("rebuild a live write's state for its shadow: %w", err)
	}
	return doc, nil
}

// blockWorkShadowState tags the decode a shadow's measure makes of the document's rows
// (roomShadow.rebuilt), which the recorder holds in `loaded`.
const blockWorkShadowState = "shadow"

// The causes a measure stores a window class as its room's observer recorded it for
// (roomShadow.departed), which ShadowMeasureCausesForTest counts by name.
const (
	// shadowCausePrefixFolded: a compaction folded the rows the write's prefix is read from
	// (errPrefixFolded).
	shadowCausePrefixFolded = "prefix folded"
	// shadowCauseRebuildFailed: the rebuild of the write's state failed for another reason.
	shadowCauseRebuildFailed = "rebuild failed"
	// shadowCauseReleased: the shadow was released before the measure ran (release).
	shadowCauseReleased = "shadow released"
)

// shadowMeasureCounts is how many window classes a service's measures stored as their rooms'
// observers recorded them, one counter for each cause they took that path for. A person reads
// them through ShadowMeasureCausesForTest.
type shadowMeasureCounts struct {
	prefixFolded  atomic.Uint64
	rebuildFailed atomic.Uint64
	released      atomic.Uint64
}

// took counts one window class stored through the departure path for cause.
func (c *shadowMeasureCounts) took(cause string) {
	switch cause {
	case shadowCausePrefixFolded:
		c.prefixFolded.Add(1)
	case shadowCauseRebuildFailed:
		c.rebuildFailed.Add(1)
	case shadowCauseReleased:
		c.released.Add(1)
	}
}

// byCause is how many window classes each cause stored, leaving out every cause no measure took.
func (c *shadowMeasureCounts) byCause() map[string]uint64 {
	counts := map[string]uint64{}
	count := func(cause string, took uint64) {
		if took > 0 {
			counts[cause] = took
		}
	}
	count(shadowCausePrefixFolded, c.prefixFolded.Load())
	count(shadowCauseRebuildFailed, c.rebuildFailed.Load())
	count(shadowCauseReleased, c.released.Load())
	return counts
}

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
