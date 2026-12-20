package docs

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// spellInRun spells tree in form for a write of artifactID that path names, within a write's
// place it takes and releases here. Slice W's spell_run.go defines it with the request's run.
func (s *Service) spellInRun(ctx context.Context, artifactID, path string, form pmdoc.Form, tree *pmdoc.Node) (pmdoc.DocumentSpelling, error) {
	place, err := s.places.take(ctx, false)
	if err != nil {
		return pmdoc.DocumentSpelling{}, err
	}
	defer place.release()
	return form.In(place).Spell(tree)
}
