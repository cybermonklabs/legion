// This file is the skill-scenario rig's, not Dispatch's: the read-back glue for a docs package
// whose editBatch.readBack takes the written node and its rendering and whose finishBatch renders
// the valid document through the write's searches (writeSearches.documentRendering), which run
// within a place the document service holds. The selector in dispatch-blocks-glue.ts chooses this
// declaration-specific form; dispatch-blocks-docs-with-rendered-read-back.go is the form for one
// that renders it with documentRenderingValidWithLayout.
package docs

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// skillScenariosReadBackSearches are the searches of a write that runs under no spelling run, on
// a service that holds nothing but the places NewService gives one.
var skillScenariosReadBackSearches = (&Service{places: newSpellPlaces(spellPlaceCapacity(), holdBound, time.Now)}).searchesOf(context.Background())

// skillScenariosReadBack follows finishBatch: render the valid document once,
// then let readBack cut its excerpts from that exact rendering and its offsets.
func skillScenariosReadBack(batch editBatch, outcome EditOutcome, written pmdoc.ValidDocument) (EditOutcome, error) {
	markdown, offsets, _, err := skillScenariosReadBackSearches.documentRendering(written)
	if err != nil {
		return EditOutcome{}, err
	}
	outcome.Written = batch.readBack(written.Node(), markdown, offsets)
	return outcome, nil
}

// SkillScenariosWritten is the written member the edit route answers.
func SkillScenariosWritten(outcome EditOutcome) (string, bool) {
	return outcome.Written, true
}
