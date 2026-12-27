package docs

import (
	"unsafe"
	"weak"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// SchemaAddedBytesForTest counts live schema facts and their exact source provenance
// across resident rooms, loads and the supplied caller-owned ledgers, without live trees.
// Shared owners and backing storage count once; map allocation slack is excluded.
func (s *Service) SchemaAddedBytesForTest(ledgers ...*Ledger) int {
	var cells []*pmdoc.SchemaRendering
	var retained []any
	addRendering := func(rendering *layoutRendering) {
		if rendering != nil {
			cells = append(cells, rendering.schema)
		}
	}
	addReread := func(entry *rereadEntry) {
		if entry != nil {
			cells = append(cells, entry.schema)
			retained = append(retained, entry)
		}
	}
	if s != nil {
		s.renderings.Range(func(key, value any) bool {
			live := key.(weak.Pointer[crdt.Doc]).Value()
			room := value.(weak.Pointer[roomRendering]).Value()
			if live == nil || room == nil {
				return true
			}
			live.View(func(*crdt.ApplyView) { addRendering(room.rendering) })
			room.resident.mu.Lock()
			addRendering(room.resident.rendering)
			room.resident.mu.Unlock()
			room.reread.mu.Lock()
			latest, approved := room.reread.latest, room.reread.approved
			room.reread.mu.Unlock()
			addReread(latest)
			addReread(approved)
			return true
		})
		s.preloads.Range(func(_, value any) bool {
			preload := value.(*preloadedDocument)
			preload.mu.Lock()
			addRendering(preload.rendered.rendering)
			preload.mu.Unlock()
			return true
		})
		s.roomLoads.Range(func(_, value any) bool {
			load := value.(*roomLoad)
			load.mu.Lock()
			addRendering(load.rendered.rendering)
			load.mu.Unlock()
			return true
		})
	}
	owners := make(map[*Ledger]bool)
	for _, ledger := range ledgers {
		if ledger == nil || owners[ledger] {
			continue
		}
		owners[ledger] = true
		for _, write := range ledger.live {
			cells = append(cells, write.schema)
			addRendering(write.pointRendering)
			for _, publication := range write.renderings {
				addRendering(publication.rendered)
			}
		}
		for _, seed := range ledger.seeds {
			cells = append(cells, seed.rendered.schema)
		}
		for _, whole := range ledger.wholeTexts {
			cells = append(cells, whole.schema)
		}
		for _, reread := range ledger.rereads {
			addReread(reread.entry)
		}
	}
	bytes := pmdoc.SchemaRetentionBytesForTest(cells, retained...)
	if s != nil && s.schemaRegistration.Load() != nil {
		bytes += int(unsafe.Sizeof(weakSchemaParticipant{}))
	}
	return bytes
}
