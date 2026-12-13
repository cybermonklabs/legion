package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func (s *server) invokeLensV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !s.requireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	s.invokeLensFrom(w, r, v2Body[lensInvocationInput](r))
}

type lensKindsQuery struct{ pageQuery }

// lensKindsRead is the catalogue page, with the same item shape as the v1 schema's lens_kinds.
type lensKindsRead struct{ page[lensKindRead] }

// listLensKindsV2 is GET /api/v2/lens-kinds: the lens catalogue GET /api/v1/schema/blocks answers
// under lens_kinds, read as that route reads it, on cataloguePool and with no credential, so a
// caller with none reads the kinds a signed-in viewer reads, and paged.
func (s *server) listLensKindsV2(w http.ResponseWriter, r *http.Request) {
	query := v2Query[lensKindsQuery](r)
	catalogue, err := refs.LensCatalogue(r.Context(), s.cataloguePool(), model.Actor{})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	paged := pageOf(catalogue, query.pageQuery)
	answer := lensKindsRead{newPage(readLensKinds(paged.Items, reader), paged.Total, pageQuery{Limit: paged.Limit, Offset: paged.Offset})}
	reader.resolve()
	WriteJSON(w, http.StatusOK, answer)
}
