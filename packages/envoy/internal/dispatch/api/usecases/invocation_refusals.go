package usecases

import (
	"context"

	"net/http"

	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
)

func (s *Server) AddInvocationStepsToRefusals(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if route.Version != core.ApiV2 || !KeyedMethod(route) {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if input, err := requestkit.ParseInvocation(r); err != nil || input == nil {
			handler(w, r)
			return
		}
		answer := &requestkit.InvocationRefusalWriter{ResponseWriter: w}
		scope := new(core.RefusalScope)
		r = r.WithContext(context.WithValue(r.Context(), core.RefusalScopeKey{}, scope))
		handler(answer, r)
		if answer.Holding {
			refusedStep := ""
			if scope.OwnStepOut {
				refusedStep = requestkit.InvocationStepKey(r)
			}
			if body, added := requestkit.Of(s.Server).WithInvocationRefusalSteps(r, answer.Member, answer.Body, refusedStep); added {
				answer.Body = body
				answer.Header().Set("Content-Length", strconv.Itoa(len(body)))
			}
			_ = answer.Release()
		}
	}
}

func (s *Server) invocationRefusal(r *http.Request, answer *core.KeyedAnswer) ([]byte, bool) {
	if scope, ok := r.Context().Value(core.RefusalScopeKey{}).(*core.RefusalScope); ok {
		scope.OwnStepOut = answer.Passed
	}
	if _, holds := requestkit.RefusalStepsMember(answer); !holds {
		return nil, false
	}
	return s.WithOtherInvocationSteps(r, answer.Header(), answer.Body.Bytes())
}

func (s *Server) WithOtherInvocationSteps(r *http.Request, header http.Header, body []byte) ([]byte, bool) {
	member, holds := requestkit.InvocationStepsMember(header)
	if !holds {
		return nil, false
	}
	return requestkit.Of(s.Server).WithInvocationRefusalSteps(r, member, body, requestkit.InvocationStepKey(r))
}
