package usecases

import (
	"context"
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (s *Server) GateCallerRuleLate(route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	facts := core.CallerKindFactsOf(route.Caller.Kind)
	lateRefuses := facts.LateRefuses
	if facts.LateRefusesUnlisted {
		lateRefuses = requestkit.OutsideServiceList(facts.Services, lateRefuses)
	}
	var gate func(http.HandlerFunc) http.HandlerFunc
	switch {
	case lateRefuses != nil:
		return requestkit.Of(s.Server).RefusingGate(route, lateRefuses, next)
	case facts.LateGate != nil:
		gate = func(next http.HandlerFunc) http.HandlerFunc { return facts.LateGate(s.Server, route, next) }
	case facts.OwnSession && !route.Decoded(), route.Body.Kind == routing.BodyUpload && (facts.OwnSession || route.HumaReads):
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

func (s *Server) gateUploadActor(route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	wildcards := routing.PatternWildcards(route.Pattern)
	suppliedActor := func(r *http.Request) (*model.Actor, error) {
		return documents.RepeatedUploadActor(r, documentkit.ArtifactUploadMediaType(r))
	}
	if route.HumaReads {
		suppliedActor = MustV2Decoder(route).UploadActor
	}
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
		media := documentkit.ArtifactUploadMediaType(r)
		var upload *documentkit.ArtifactUploadPreparation
		defer func() {
			if upload != nil {
				upload.Close()
			}
		}()
		r, prepared, ready := requestkit.Of(s.Server).PrepareKeyedRequest(w, r, &route, wildcards, core.KeyedRoute{Refuse: route.Recovery.Keyed.Refuse}, func(r *http.Request, discarded bool) (bool, error) {
			if route.Decoded() {
				supplied, err := suppliedActor(r.WithContext(r.Context()))
				var refused *apicode.Refused
				if route.HumaReads && err != nil && !errors.As(err, &refused) {
					return true, err
				}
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
				upload = &documentkit.ArtifactUploadPreparation{}
				documentkit.Of(s.Server).PrepareArtifactUpload(w, r, upload, media)
				if !upload.ActorRead {
					return false, upload.Err
				}
				supplied = upload.Input.Supplied
			}
			_, _, err := s.ResolveBearerSession(r, caller, supplied)
			return true, err
		})
		defer prepared.Close()
		if !ready {
			return
		}
		if upload != nil {
			r = r.WithContext(context.WithValue(r.Context(), documentkit.ArtifactUploadPreparationKey{}, upload))
		}
		next(w, r)
	}
}
