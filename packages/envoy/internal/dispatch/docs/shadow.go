package docs

import (
	"log/slog"
	"sync"

	"github.com/reearth/ygo/crdt"
)

type roomShadow struct {
	cursor         *roomCursor
	load           *roomLoad
	generation     int64
	othersMeasured int64
	from           uint64
	until          uint64
	repairs        []shadowRepair
	logger         *slog.Logger

	mu        sync.Mutex
	unread    bool
	doc       *crdt.Doc
	markdown  *string
	installed bool
	rendered  bool
	repaired  int
	released  bool
}

type shadowRepair struct {
	seq    uint64
	update []byte
}

func (w *liveWrite) newShadow() *roomShadow {
	if w.finished || len(w.updates) == 0 || w.fork == nil && !w.renderingStored || (!w.cold && w.point.cursor == nil) {
		return nil
	}
	w.shadow = &roomShadow{unread: w.fork == nil, doc: w.fork, cursor: w.point.cursor, generation: w.generation, othersMeasured: int64(w.versions[0]), from: w.point.seq}
	return w.shadow
}

func (sh *roomShadow) unsharedFork() bool {
	if sh == nil {
		return true
	}
	sh.mu.Lock()
	defer sh.mu.Unlock()
	return !sh.installed || (sh.released && !sh.rendered)
}

func (s *Service) installShadowLocked(room string, state *roomState, shadow *roomShadow) {
	if state.released || state.failed != nil {
		shadow.doc = nil
		return
	}
	if shadow.cursor == nil {
		if live := s.srv.GetDoc(room); live != nil {
			if !s.roomAtGeneration(room, live, shadow.generation) {
				shadow.doc = nil
				return
			}
			shadow.cursor = s.cursorOf(live)
		} else if loading, ok := s.roomLoads.Load(room); ok && s.roomHeld(room) {
			shadow.load = loading.(*roomLoad)
		}
		if shadow.cursor == nil && shadow.load == nil {
			shadow.doc = nil
			return
		}
	}
	shadow.mu.Lock()
	shadow.installed = true
	shadow.mu.Unlock()
	shadow.logger = s.logger
	state.shadow = shadow
}

func (sh *roomShadow) cursorLocked() *roomCursor {
	if sh.cursor == nil && sh.load != nil {
		sh.load.mu.Lock()
		if instance := sh.load.instance; instance != nil {
			if instance.cursor.historyGeneration() == sh.generation {
				sh.cursor = &instance.cursor
			}
		}
		sh.load.mu.Unlock()
		if sh.cursor != nil {
			sh.load = nil
		}
	}
	return sh.cursor
}

type shadowWindow struct {
	shadow  *roomShadow
	cursor  *roomCursor
	from    uint64
	until   uint64
	repairs []shadowRepair
}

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

func (w shadowWindow) measured(room string, class *queuedClass) (changed bool, othersMeasured int64) {
	if !w.provisional(class.cursor, class.seq) {
		return class.contentChanged, class.othersMeasured
	}
	return w.shadow.measure(room, class, w.repairs), min(class.othersMeasured, w.shadow.othersMeasured)
}

func (state *roomState) recordRepairLocked(class documentUpdateClass) {
	if window := state.shadowWindowLocked(); window.provisional(class.cursor, class.seq) {
		window.shadow.repairs = append(window.shadow.repairs, shadowRepair{seq: class.seq, update: class.update})
	}
}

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

func (sh *roomShadow) release() {
	if sh == nil {
		return
	}
	sh.mu.Lock()
	sh.doc, sh.markdown, sh.released = nil, nil, true
	sh.mu.Unlock()
}

func (s *Service) reachShadow(room string, shadow *roomShadow, cursor *roomCursor, seq uint64) {
	state := s.lockExistingState(room)
	if state == nil {
		return
	}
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

type storedClass struct {
	changed        bool
	credit         *UpdateCredit
	othersMeasured int64
}

func storedClasses(room string, window shadowWindow, classes []*queuedClass) []storedClass {
	stored := make([]storedClass, len(classes))
	for index, class := range classes {
		changed, othersMeasured := window.measured(room, class)
		stored[index] = storedClass{changed: changed, othersMeasured: othersMeasured}
		switch {
		case changed && class.contentChanged:
			stored[index].credit = class.credit
		case changed:
			stored[index].credit = class.roomCredit
		case class.cursor.tookOthersAfter(othersMeasured):
			stored[index].changed, stored[index].credit = true, class.unmeasuredCredit
		}
	}
	return stored
}

func (sh *roomShadow) measure(room string, class *queuedClass, repairs []shadowRepair) bool {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if class.shadowed {
		return class.shadowChanged
	}
	if sh.released || sh.unread {
		return class.contentChanged
	}
	if !sh.rendered {
		sh.rendered = true
		sh.renderLocked()
	}
	if sh.repaired < len(repairs) && repairs[sh.repaired].seq < class.seq {
		for sh.repaired < len(repairs) && repairs[sh.repaired].seq < class.seq {
			sh.applyLocked(room, repairs[sh.repaired].update)
			sh.repaired++
		}
		sh.renderLocked()
	}
	before := sh.markdown
	sh.applyLocked(room, class.update)
	sh.renderLocked()
	changed := before == nil || sh.markdown == nil || *before != *sh.markdown
	class.shadowed, class.shadowChanged = true, changed
	return changed
}

func (sh *roomShadow) applyLocked(room string, update []byte) {
	if sh.doc == nil {
		return
	}
	if err := crdt.ApplyUpdateV1(sh.doc, update, nil); err != nil {
		logTo(sh.logger).Error("dispatch: apply a room update to a live write's shadow; later updates it measures count as content changes", "room", room, "error", err)
		sh.doc = nil
	}
}

func (sh *roomShadow) renderLocked() {
	sh.markdown = nil
	if sh.doc == nil {
		return
	}
	markdown, err := renderFragmentMarkdown(sh.doc.GetXmlFragment(fragmentName))
	if err != nil {
		return
	}
	sh.markdown = &markdown
}
