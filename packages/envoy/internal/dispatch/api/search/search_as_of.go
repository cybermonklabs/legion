package search

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) startSearchAtItsTime(w http.ResponseWriter, r *http.Request, parameters searchkit.SearchParameters) (searchkit.SearchParameters, bool) {
	ctx := r.Context()
	parameters, err := searchkit.Of(s.Server).StartSearch(ctx, parameters)
	cut, atCut := asof.CutFrom(ctx)
	if err == nil && atCut {
		var versions store.TextVersions
		versions, err = s.Deps.Store.TextVersionsAt(asof.WithoutCut(ctx), cut.Time(), parameters.Deadline.Sub(parameters.Clock.Now()))
		if notReached := (*store.TextVersionsNotReachedError)(nil); errors.As(err, &notReached) {
			writeSearchNotFilled(w, r, cut, notReached)
			return parameters, false
		}
		parameters.Versions = &versions
	}
	if err != nil {
		s.WriteHandlerError(w, r, s.searchRefusal(ctx, searchkit.Of(s.Server).SearchSpan(ctx), err))
		return parameters, false
	}
	return parameters, true
}

func writeSearchNotFilled(w http.ResponseWriter, r *http.Request, cut asof.Cut, refusal *store.TextVersionsNotReachedError) {
	if !refusal.Reached {
		core.WriteError(w, r, apicode.AsOfSearchNotFilled,
			"as_of: a search at "+cut.String()+" reads the keyword index of past text, and its fill has reached no time yet; search again later")
		return
	}
	reach := asof.CutAt(refusal.Reach).String()
	w.Header().Set(contracts.DispatchAsOfFilledThroughHeader, reach)
	core.WriteError(w, r, apicode.AsOfSearchNotFilled,
		"as_of: a search at "+cut.String()+" reads the keyword index of past text, and its fill has reached "+reach+
			" only; search at "+reach+" or before, or search again later")
}
