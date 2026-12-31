package api

import (
	"context"

	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (s *server) gateCallerRuleLate(route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	facts := core.CallerKindFactsOf(route.Caller.Kind)
	lateRefuses := facts.LateRefuses
	if facts.LateRefusesUnlisted {
		lateRefuses = outsideServiceList(facts.Services, lateRefuses)
	}
	var gate func(http.HandlerFunc) http.HandlerFunc
	switch {
	case lateRefuses != nil:
		return s.refusingGate(route, lateRefuses, next)
	case facts.LateGate != nil:
		gate = func(next http.HandlerFunc) http.HandlerFunc { return facts.LateGate(s.Server, route, next) }
	case facts.OwnSession && (!route.Decoded() || route.Body.Kind == routing.BodyUpload):
		gate = func(next http.HandlerFunc) http.HandlerFunc { return s.gateUploadActor(route, next) }
	default:
		return next
	}
	cacheControl := route.CacheControl
	if cacheControl == "" {
		return gate(next)
	}
	gated := gate(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Del("Cache-Control")
		next(w, r)
	})
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", cacheControl)
		gated(w, r)
	}
}

func (s *server) gateUploadActor(route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	wildcards := routing.PatternWildcards(route.Pattern)
	return func(w http.ResponseWriter, r *http.Request) {
		caller, _, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		if !core.CredentialProvesSession(caller) || r.Body == nil || r.Body == http.NoBody || r.ContentLength > route.BodyLimit.Bytes {
			next(w, r)
			return
		}
		if _, err := core.RequestSessionID(r); err != nil {
			next(w, r)
			return
		}
		if route.Decoded() {
			// Without a key nothing is replayed or kept, so the handler's own check of the actor is enough.
			if _, present, _ := core.RequestKeyHeader(r); !present {
				next(w, r)
				return
			}
		}
		media := core.ArtifactUploadMediaType(r)
		var upload *core.ArtifactUploadPreparation
		defer func() {
			if upload != nil {
				upload.Close()
			}
		}()
		r, prepared, ready := s.prepareKeyedRequest(w, r, &route, wildcards, core.KeyedRoute{Refuse: route.RefuseKey}, func(r *http.Request, discarded bool) (bool, error) {
			if route.Decoded() {
				supplied, err := documents.RepeatedUploadActor(r.WithContext(r.Context()), media)
				if err != nil {
					// The route's own decoder refuses this body, in its own words.
					return false, nil
				}
				_, _, err = s.ResolveBearerSession(r, caller, supplied)
				return true, err
			}
			if media.Refusal != nil {
				return false, media.Refusal
			}
			var supplied *model.Actor
			if discarded {
				var err error
				supplied, err = documents.RepeatedUploadActor(r, media)
				if err != nil {
					return false, err
				}
			} else {
				upload = &core.ArtifactUploadPreparation{}
				s.PrepareArtifactUpload(w, r, upload, media)
				if !upload.ActorRead {
					return false, upload.Err
				}
				supplied = upload.Input.Supplied
			}
			_, _, err := s.ResolveBearerSession(r, caller, supplied)
			return true, err
		})
		defer prepared.close()
		if !ready {
			return
		}
		if upload != nil {
			r = r.WithContext(context.WithValue(r.Context(), core.ArtifactUploadPreparationKey{}, upload))
		}
		next(w, r)
	}
}
