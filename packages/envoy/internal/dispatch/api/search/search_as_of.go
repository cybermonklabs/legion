package search

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) startSearchAtItsTime(ctx context.Context, parameters searchkit.SearchParameters) (searchkit.SearchParameters, error) {
	parameters, err := searchkit.Of(s.Server).StartSearch(ctx, parameters)
	if cut, atCut := asof.CutFrom(ctx); err == nil && atCut {
		var versions store.TextVersions
		versions, err = s.Deps.Store.TextVersionsAt(asof.WithoutCut(ctx), cut.Time(), parameters.Deadline.Sub(parameters.Clock.Now()))
		if notReached, ok := errors.AsType[*store.TextVersionsNotReachedError](err); ok {
			return parameters, searchNotFilled(cut, notReached)
		}
		parameters.Versions = &versions
	}
	if err != nil {
		return parameters, s.searchRefusal(ctx, searchkit.Of(s.Server).SearchSpan(ctx), err)
	}
	return parameters, nil
}

type searchNotFilledError struct {
	refused *apicode.Refused
	through string
}

func (e *searchNotFilledError) Error() string { return e.refused.Error() }

func (e *searchNotFilledError) Unwrap() error { return e.refused }

func searchNotFilled(cut asof.Cut, refusal *store.TextVersionsNotReachedError) *searchNotFilledError {
	if !refusal.Reached {
		return &searchNotFilledError{refused: core.Errorf(apicode.AsOfSearchNotFilled, "%s",
			"as_of: a search at "+cut.String()+" reads the keyword index of past text, and its fill has reached no time yet; search again later")}
	}
	reach := asof.CutAt(refusal.Reach).String()
	return &searchNotFilledError{through: reach, refused: core.Errorf(apicode.AsOfSearchNotFilled, "%s",
		"as_of: a search at "+cut.String()+" reads the keyword index of past text, and its fill has reached "+reach+
			" only; search at "+reach+" or before, or search again later")}
}
