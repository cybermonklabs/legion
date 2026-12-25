package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/plantcommit"
)

func (s *server) gateControllerRule(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if !admitsController(route) {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		handler(w, stampAdmitted(s.withControllerAdmission(w, r)))
	}
}

func admitsController(route apiRoute) bool {
	if route.OAuthAlternative == controllerRule {
		return true
	}
	for _, rule := range route.Authorities {
		if rule.Alternative == controllerRule {
			return true
		}
	}
	return false
}

func (s *server) withControllerAdmission(w http.ResponseWriter, r *http.Request) *http.Request {
	if r.Header.Get("Controller") == "" {
		refuseMissingScope(w, r, "settings")
	}
	return r.WithContext(plantcommit.WithStep(r.Context(), recheckAdmittedController()))
}

func recheckAdmittedController() plantcommit.Step {
	return func(context.Context) error {
		return errorf(apicode.OAuthScopeRequired, "the controller changed after this request was admitted")
	}
}

func stampAdmitted(r *http.Request) *http.Request {
	return r.WithContext(plantcommit.WithStep(r.Context(), func(context.Context) error {
		return errorf(apicode.IssueClosed, "the issue closed after this request was admitted")
	}))
}

func (s *server) handleInertAdmitted(w http.ResponseWriter, r *http.Request) {
	WriteJSON(w, http.StatusOK, nil)
}

func (s *server) handleInertAuthorized(w http.ResponseWriter, r *http.Request) {
	WriteJSON(w, http.StatusOK, nil)
}

func (s *server) handleInertUnread(w http.ResponseWriter, r *http.Request) {
	WriteJSON(w, http.StatusOK, nil)
}

func (s *server) handleInertReassigned(w http.ResponseWriter, r *http.Request) {
	WriteJSON(w, http.StatusOK, nil)
}

func (s *server) judgeInertAdmitted(input string) (*ruleAtCall, error) { return nil, nil }

func (s *server) judgeInertAuthorized(input string) (*ruleAtCall, error) { return nil, nil }

func (s *server) judgeInertUnread(input string) (*ruleAtCall, error) { return nil, nil }

func (s *server) judgeInertReassigned(input string) (*ruleAtCall, error) { return nil, nil }
