package api

import (
	"net/http"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func (s *server) readsWithItsListedProject(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, _, _ := core.AdmittedCallerOf(r)
		if viewer, carried := core.ViewerFrom(r.Context()); carried && core.WritesByItsListAlone(caller.Credential) {
			listed, err := s.CallerProject(r)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			apiaccess.HoldListedProject(r.Context(), caller.Credential, viewer, listed.Key())
		}
		next(w, r)
	}
}

func (s *server) holdToSight(route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	if route.Method == http.MethodGet {
		next = s.readsWithItsListedProject(next)
	}
	held := (&apiaccess.Server{Server: s.Server}).RefuseOwnerlessComment(route, (&apiaccess.Server{Server: s.Server}).HoldToSightClass(route, next))
	if apiaccess.HoldsEveryCaller(route) {
		return held
	}
	return func(w http.ResponseWriter, r *http.Request) {
		listed, err := s.CallerProject(r)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if listed.Tied() {
			r, viewer, resolved, err := s.RequestViewerOf(r)
			if err != nil {
				s.WriteAuthenticationError(w, r, err)
				return
			}
			if resolved {
				caller, _, _ := core.AdmittedCallerOf(r)
				apiaccess.HoldListedProject(r.Context(), caller.Credential, viewer, listed.Key())
			}
			next(w, r)
			return
		}
		held(w, r)
	}
}
