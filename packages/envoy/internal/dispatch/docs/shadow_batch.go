package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync/atomic"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func (sh *roomShadow) measure(read prefixRead, room string, class *queuedClass, repairs []shadowRepair) bool {
	return sh.measureBatch(read, room, []*queuedClass{class}, repairs)[0]
}

func (sh *roomShadow) measureBatch(read prefixRead, room string, classes []*queuedClass, repairs []shadowRepair) []bool {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	changed := make([]bool, len(classes))
	schema := pmdoc.ServedSchema()
	for _, class := range classes {
		if !sh.released {
			sh.keepMeasuredLocked(class)
		}
	}
	var doc *crdt.Doc
	var cause string
	repairAt, measuredAt := 0, 0
	applied := true
	var previous *string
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
			doc, err = sh.rebuilt(read, room)
			switch {
			case errors.Is(err, errPrefixFolded):
				cause = shadowCausePrefixFolded
				logTo(sh.logger).Info("dispatch: the shadow's stored prefix was folded or its history was replaced; keeping the room's observed class",
					"room", room, "prefix", int64(sh.prefix), "seq", class.seq)
			case err != nil:
				cause = shadowCauseRebuildFailed
				logTo(sh.logger).Error("dispatch: rebuild a shadow's stored prefix; keeping the room's observed class", "room", room, "error", err)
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
		before := previous
		if advanced || previous == nil {
			before = sh.markdown(doc, applied, schema)
		}
		applied = applied && applyToShadow(sh.logger, room, doc, class.update)
		after := sh.markdown(doc, applied, schema)
		previous = after
		if measuredAt < len(sh.measured) && sh.measured[measuredAt].seq == class.seq {
			measuredAt++
		}
		changed[index] = before == nil || after == nil || *before != *after
		class.shadowed, class.shadowChanged = true, changed[index]
	}
	return changed
}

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

var errPrefixFolded = errors.New("the shadow's stored prefix was folded or its history was replaced")

func (sh *roomShadow) rebuilt(read prefixRead, room string) (*crdt.Doc, error) {
	if sh.rebuild != nil {
		return sh.rebuild()
	}
	if sh.service == nil {
		return nil, fmt.Errorf("shadow of %s has no service to read its prefix", room)
	}
	var stored []byte
	if sh.prefix > 0 {
		var err error
		stored, err = sh.readPrefix(read)
		if err != nil {
			return nil, err
		}
		if len(stored) == 0 {
			return nil, errPrefixFolded
		}
	}
	sh.service.blockWork().loadedState("shadow")
	doc, err := buildFork(crdt.NewClientID(), stored)
	if err != nil {
		return nil, err
	}
	if len(sh.parked) > 0 {
		if err := crdt.ApplyUpdateV1(doc, sh.parked, nil); err != nil {
			return nil, err
		}
	}
	if err := applyWriteUpdates(doc, sh.updates, sh.replayed); err != nil {
		return nil, err
	}
	return doc, nil
}

const (
	shadowCausePrefixFolded  = "prefix folded"
	shadowCauseRebuildFailed = "rebuild failed"
	shadowCauseReleased      = "shadow released"
)

type shadowMeasureCounts struct {
	prefixFolded  atomic.Uint64
	rebuildFailed atomic.Uint64
	released      atomic.Uint64
}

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

// ShadowMeasureCausesForTest returns counts of classes stored as their rooms observed them.
func (s *Service) ShadowMeasureCausesForTest() []byte {
	counts := map[string]uint64{}
	for cause, count := range map[string]uint64{
		shadowCausePrefixFolded:  s.shadowMeasures.prefixFolded.Load(),
		shadowCauseRebuildFailed: s.shadowMeasures.rebuildFailed.Load(),
		shadowCauseReleased:      s.shadowMeasures.released.Load(),
	} {
		if count != 0 {
			counts[cause] = count
		}
	}
	encoded, err := json.Marshal(counts)
	if err != nil {
		panic(err)
	}
	return encoded
}

func (sh *roomShadow) departed(class *queuedClass, cause string) bool {
	if sh.service != nil {
		sh.service.shadowMeasures.took(cause)
	}
	return class.contentChanged
}

func applyToShadow(logger *slog.Logger, room string, doc *crdt.Doc, update []byte) bool {
	if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
		logTo(logger).Error("dispatch: apply a shadow update; later measures count as changes", "room", room, "error", err)
		return false
	}
	return true
}

func (sh *roomShadow) markdown(doc *crdt.Doc, applied bool, schema pmdoc.Schema) *string {
	if !applied || pmdoc.ServedSchema() != schema {
		return nil
	}
	tree, err := readFragmentForRendering(doc.GetXmlFragment(fragmentName))
	if err != nil {
		return nil
	}
	if sh.renders != nil {
		sh.renders()
	}
	markdown, err := documentMarkdown(tree)
	if err != nil || pmdoc.ServedSchema() != schema {
		return nil
	}
	return &markdown
}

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
	var classes []*queuedClass
	if measuring {
		for _, class := range state.updateClasses {
			if class.durable && !class.stored.Load() && window.provisional(class.cursor, class.seq) {
				classes = append(classes, class)
			}
		}
	}
	s.unlockState(write.artifactID, state)
	if !measuring {
		return
	}
	if len(classes) > 0 && s.beforeFlushMeasure != nil {
		s.beforeFlushMeasure(write.artifactID)
	}
	shadow.measureBatch(prefixRead{ctx: context.Background()}, write.artifactID, classes, window.repairs)
	shadow.release()
}
