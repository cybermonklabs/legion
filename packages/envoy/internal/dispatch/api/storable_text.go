package api

import (
	"net/http"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// refuseUnstorableParameters serves handler only when none of the request's path or query
func (s *server) refuseUnstorableParameters(pattern string, handler http.HandlerFunc) http.HandlerFunc {
	wildcards := routing.PatternWildcards(pattern)
	return func(w http.ResponseWriter, r *http.Request) {
		if refusal := unstorableParameter(r, wildcards); refusal != nil {
			s.WriteHandlerError(w, r, refusal)
			return
		}
		handler(w, r)
	}
}

func unstorableParameter(r *http.Request, wildcards []string) *apicode.Refused {
	for _, wildcard := range wildcards {
		if refusal := core.UnstorableText("path parameter "+wildcard, r.PathValue(wildcard)); refusal != nil {
			return refusal
		}
	}
	return apiaccess.UnstorableQuery(r.URL.RawQuery)
}
