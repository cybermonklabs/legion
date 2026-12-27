package docs

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var skillScenariosReadBackSearches = (&Service{places: newSpellPlaces(spellPlaceCapacity(), holdBound, time.Now)}).searchesOf(context.Background())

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
