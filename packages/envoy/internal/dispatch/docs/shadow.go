package docs

import (
	"log/slog"
	"sync"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type roomShadow struct {
	cursor     *roomCursor
	load       *roomLoad
	generation int64
	from       uint64
	until      uint64
	repairs    []shadowRepair
	logger     *slog.Logger

	service   *Service
	room      string
	readBound time.Duration
	rebuild   func() (*crdt.Doc, error)
	renders   pmdoc.WholeRenderCount
	mu        sync.Mutex
	released  bool
	prefix    persistence.Version
	parked    []byte
	updates   [][]byte
	replayed  int
	measured  []shadowRepair
}

type shadowRepair struct {
	seq    uint64
	update []byte
}

func (w *liveWrite) newShadow(service *Service) *roomShadow {
	if w.finished || len(w.updates) == 0 || !w.writesFragment || (!w.cold && w.point.cursor == nil) {
		return nil
	}
	prefix, updates, replayed := w.versions[0]-1, w.updates, w.replayed
	if w.rebuilt {
		prefix, updates, replayed = 0, w.updates[w.rebuiltAt:], max(0, w.replayed-w.rebuiltAt)
	}
	w.shadow = &roomShadow{
		cursor: w.point.cursor, generation: w.generation, from: w.point.seq, service: service, room: w.artifactID,
		readBound: shadowReadBound, prefix: prefix, parked: w.parked, updates: updates,
		replayed: replayed, renders: w.shadowRenders(),
	}
	return w.shadow
}

func (s *Service) installShadowLocked(room string, state *roomState, shadow *roomShadow) {
	if state.released || state.failed != nil {
		shadow.release()
		return
	}
	if shadow.cursor == nil {
		if live := s.srv.GetDoc(room); live != nil {
			if !s.roomAtGeneration(room, live, shadow.generation) {
				shadow.release()
				return
			}
			shadow.cursor = s.cursorOf(live)
		} else if loading, ok := s.roomLoads.Load(room); ok && s.roomHeld(room) {
			shadow.load = loading.(*roomLoad)
		}
		if shadow.cursor == nil && shadow.load == nil {
			shadow.release()
			return
		}
	}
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
	sh.released = true
	sh.prefix, sh.parked, sh.updates, sh.measured = 0, nil, nil, nil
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
	changed bool
	credit  *UpdateCredit
}

func storedClasses(read prefixRead, room string, window shadowWindow, classes []*queuedClass) []storedClass {
	var provisional []*queuedClass
	for _, class := range classes {
		if window.shadow != nil && window.provisional(class.cursor, class.seq) {
			provisional = append(provisional, class)
		}
	}
	var measured []bool
	if len(provisional) > 0 {
		measured = window.shadow.measureBatch(read, room, provisional, window.repairs)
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
