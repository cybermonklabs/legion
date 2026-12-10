package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const lensCatalogueReadV2 = "GET /api/v2/lens-kinds lists the catalogue's kinds"

func (s *server) invokeLensV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !s.requireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	s.invokeLensFrom(w, r, v2Body[lensInvocationInput](r), lensCatalogueReadV2)
}

type lensKindsQuery struct{ pageQuery }

// lensKindsRead is the catalogue page, with the same item shape as the v1 schema's lens_kinds.
type lensKindsRead struct{ page[lensKindRead] }

func (s *server) listLensKindsV2(w http.ResponseWriter, r *http.Request) {
	query := v2Query[lensKindsQuery](r)
	catalogue, err := refs.LensCatalogue(r.Context(), s.deps.Store.Pool, model.Actor{})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	answer := lensKindsRead{pageOf(readLensKinds(catalogue, reader), query.pageQuery)}
	reader.resolve()
	WriteJSON(w, http.StatusOK, answer)
}
