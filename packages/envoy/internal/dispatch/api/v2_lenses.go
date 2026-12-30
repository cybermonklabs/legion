package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func (s *server) invokeLensV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	s.invokeLensFrom(w, r, core.V2Body[lensInvocationInput](r))
}

type lensKindsQuery struct {
	core.PageQuery `dispatch:"private"`
}

type lensKindsRead struct {
	core.Page[lensKindRead] `dispatch:"private"`
}

func (s *server) listLensKindsV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[lensKindsQuery](r)
	catalogue, err := refs.LensCatalogue(r.Context(), s.Deps.Store.Pool, model.Actor{})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	paged := core.PageOf(catalogue, query.PageQuery)
	answer := lensKindsRead{core.NewPage(readLensKinds(paged.Items, reader), paged.Total, core.PageQuery{Limit: paged.Limit, Offset: paged.Offset})}
	reader.Resolve()
	routing.WriteJSON(w, http.StatusOK, answer)
}
