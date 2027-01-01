package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type layerFacts struct {
	Form          refusalform.Form
	NamesTheInput bool
}

func (s *server) refuseAsOf(w http.ResponseWriter, r *http.Request, format string, args ...any) {
	s.WriteHandlerError(w, r, core.InputErrorf(core.AsOfParameter, apicode.InvalidAsOf, format, args...))
}

func operationCodes(p routing.Policy, facts RouteFacts) []apicode.Code {
	return append(layerCodes(p, facts), routeOwnRefusalCodes(p, facts)...)
}

func codesIn(form refusalform.Form, codes []apicode.Code) []apicode.Code {
	answered := make([]apicode.Code, len(codes))
	for index, code := range codes {
		answered[index] = apirefusal.CodeIn(form, code)
	}
	return answered
}
