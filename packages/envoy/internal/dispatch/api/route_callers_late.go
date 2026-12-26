package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) gateCallerRuleLate(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	facts := route.Caller.Kind.facts()
	var gate func(http.HandlerFunc) http.HandlerFunc
	switch {
	case facts.lateRefuses != nil:
		return s.refusingGate(route, facts.lateRefuses, next)
	case facts.lateGate != nil:
		gate = func(next http.HandlerFunc) http.HandlerFunc { return facts.lateGate(s, route, next) }
	case facts.ownSession && !route.decoded():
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

func (s *server) gateDaemonWriter(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	rule, limit, optional, path := route.Caller, route.BodyLimit, route.Shape.OptionalRequest, route.Caller.Kind.facts().path
	personWrites := rule.Kind == callerStepWriter
	return func(w http.ResponseWriter, r *http.Request) {
		caller, human, ok := s.admittedCaller(w, r)
		if !ok {
			return
		}
		if personWrites && caller.Credential.Holds(model.ScopePerson) {
			next(w, r)
			return
		}
		supplied, ok := s.bodyActor(w, r, limit, optional)
		if !ok {
			return
		}
		actor, err := recordedActor(r, caller, human, supplied)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if !s.isIssueDaemon(r, actor, r.PathValue(path)) {
			s.refuseCaller(w, r, rule)
			return
		}
		next(w, r)
	}
}

func provesResultsToken(credential *model.Credential) bool {
	return credential != nil && credential.ResultsOnly && credential.CI != nil
}

func (s *server) gatePathSession(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	rule, limit, optional, sessionPath := route.Caller, route.BodyLimit, route.Shape.OptionalRequest, route.Caller.Kind.facts().path
	follower, issue := rule.Kind == callerFollower, rule.Kind == callerSubscriptionRemover && patternNames(route.Pattern, "key")
	document := rule.Kind == callerSubscriptionRemover && patternNames(route.Pattern, "id")
	return func(w http.ResponseWriter, r *http.Request) {
		caller, human, ok := s.admittedCaller(w, r)
		if !ok {
			return
		}
		if human || caller.Credential.Holds(model.ScopePerson) {
			next(w, r)
			return
		}
		if issue {
			key := r.PathValue("key")
			project, ok := s.requireSeenIssue(w, r, key)
			if !ok {
				return
			}
			r = r.WithContext(context.WithValue(r.Context(), seenIssueKey{}, seenIssueRow{key: key, project: project}))
		}
		if document && !route.decoded() {
			artifact, ok := s.pathDocument(w, r)
			if !ok {
				return
			}
			r = r.WithContext(context.WithValue(r.Context(), seenDocumentKey{}, artifact))
		}
		supplied, ok := s.bodyActor(w, r, limit, optional)
		if !ok {
			return
		}
		path := r.PathValue(sessionPath)
		if follower {
			path = strings.TrimSpace(path)
		}
		acting := caller
		var err error
		if !credentialProvesSession(caller) {
			acting, err = bearerSessionActor(r, caller, supplied)
		}
		if err == nil && acting.ID != path {
			if document && route.decoded() {
				if _, ok := s.pathDocument(w, r); !ok {
					return
				}
			}
			s.refuseCaller(w, r, rule)
			return
		}
		next(w, r)
	}
}

func (s *server) gateProjectController(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	rule, keyPath := route.Caller, route.Caller.Kind.facts().path
	return func(w http.ResponseWriter, r *http.Request) {
		writer, err := s.requestWriter(r, v2Body[projectControllerInput](r).Actor)
		if err != nil {
			s.writeAuthenticationError(w, r, err)
			return
		}
		if !writer.credential.Holds(model.ScopePerson) && !writer.provesProjectDaemon(r.PathValue(keyPath)) {
			s.refuseCaller(w, r, rule)
			return
		}
		next(w, r)
	}
}

func (s *server) gateProjectDaemon(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	rule, keyPath := route.Caller, route.Caller.Kind.facts().path
	return func(w http.ResponseWriter, r *http.Request) {
		writer, err := s.requestWriter(r, nil)
		if err != nil {
			s.writeAuthenticationError(w, r, err)
			return
		}
		key := r.PathValue(keyPath)
		provenDaemon := writer.provesProjectDaemon(key)
		if s.deps.IssueCreateScope && !provenDaemon {
			decoded, ok := decodedV2(r)
			if !ok || !decoded.bodyRead {
				s.writeHandlerError(w, r, fmt.Errorf("project-daemon caller gate reached without a decoded body"))
				return
			}
			if input, ok := decoded.body.(legionOutageInput); ok && input.Action == "join" {
				if err := refuseIssueCreateWithoutScope(true, writer, key, false, false, false); err != nil {
					s.writeHandlerError(w, r, err)
					return
				}
			}
		}
		switch covers := writer.callerProject; {
		case covers != "" && covers != key:
			s.writeHandlerError(w, r, outsideProjectScopeError(covers))
			return
		case !provenDaemon:
			s.refuseCaller(w, r, rule)
			return
		}
		next(w, r)
	}
}

func (s *server) gateUploadActor(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, human, ok := s.admittedCaller(w, r)
		if !ok {
			return
		}
		if !credentialProvesSession(caller) || r.Body == nil || r.Body == http.NoBody || r.ContentLength > route.BodyLimit.Bytes {
			next(w, r)
			return
		}
		if _, err := requestSessionID(r); err != nil {
			next(w, r)
			return
		}
		mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if mediaType != "application/json" && mediaType != "multipart/form-data" {
			next(w, r)
			return
		}
		if key, present, keyErr := requestKeyHeader(r); present && keyErr == nil && s.deps.Store != nil && s.deps.Store.Pool != nil {
			login := requestKeyLogin(caller, human)
			_, runRefused := r.Context().Value(goingRunRefusedKey{}).(goingRunRefused)
			inFlight := false
			stopReceiving := func() {}
			if !runRefused {
				var err error
				inFlight, err = s.requestKeyInFlight(r.Context(), login, key)
				if err != nil {
					w.Header().Set(contracts.IdempotencyKeyHeader, key)
					s.writeHandlerError(w, r, err)
					return
				}
				if inFlight && expectsContinue(r) {
					next(w, r.WithContext(context.WithValue(r.Context(), preparedKeyedRequestKey{}, &preparedKeyedRequest{inFlight: true})))
					return
				}
				r.Body, stopReceiving = s.receiving.start(login, key, r.Body, r.ContentLength)
				defer stopReceiving()
			}
			if inFlight || runRefused {
				if inFlight && s.repeatFoundInFlight != nil {
					s.repeatFoundInFlight()
				}
				prepared, refusal := s.inspectRepeatedKeyedRequest(w, r, route, func(r *http.Request) error {
					supplied, actorRead, err := s.inspectArtifactUpload(r)
					if !actorRead {
						return err
					}
					_, err = bearerSessionActor(r, caller, supplied)
					return err
				})
				stopReceiving()
				if prepared.err == nil && prepared.size <= route.BodyLimit.Bytes && refusal != nil {
					s.writeHandlerError(w, r, refusal)
					return
				}
				next(w, r.WithContext(context.WithValue(r.Context(), preparedKeyedRequestKey{}, prepared)))
				return
			}
			prepared := readKeyedRequest(r, route)
			defer prepared.close()
			stopReceiving()
			r = r.WithContext(context.WithValue(r.Context(), preparedKeyedRequestKey{}, prepared))
			if prepared.err != nil || prepared.size > route.BodyLimit.Bytes {
				next(w, r)
				return
			}
			if err := prepared.restoreBody(r); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		}
		prepared := &artifactUploadPreparation{}
		defer prepared.close()
		s.prepareArtifactUpload(w, r, prepared)
		if !prepared.actorRead {
			s.writeHandlerError(w, r, prepared.err)
			return
		}
		if _, err := bearerSessionActor(r, caller, prepared.input.supplied); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if keyed := preparedKeyedRequestOf(r); keyed != nil {
			if err := keyed.restoreBody(r); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		}
		r = r.WithContext(context.WithValue(r.Context(), artifactUploadPreparationKey{}, prepared))
		next(w, r)
	}
}

func (s *server) bodyActor(w http.ResponseWriter, r *http.Request, limit routeBodyLimit, optional bool) (supplied *model.Actor, ok bool) {
	var body struct {
		Actor *model.Actor `json:"actor"`
	}
	if decoded, read := decodedV2(r); read && decoded.bodyRead {
		if len(decoded.raw) > 0 {
			if err := json.Unmarshal(decoded.raw, &body); err != nil {
				s.writeHandlerError(w, r, errorf(apicode.InvalidJSON, "invalid JSON body: %v", err))
				return nil, false
			}
		}
		return body.Actor, true
	}
	if optional && r.ContentLength == 0 {
		return nil, true
	}
	if refusal := jsonContentTypeRefusal(r); refusal != nil {
		s.writeHandlerError(w, r, refusal)
		return nil, false
	}
	data, err := readBounded(r, limit)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, false
	}
	r.Body = io.NopCloser(bytes.NewReader(data))
	if _, err := readJSONBody(r, &body, limit.Bytes, limit.TooLarge); err != nil {
		s.writeHandlerError(w, r, err)
		return nil, false
	}
	r.Body = io.NopCloser(bytes.NewReader(data))
	return body.Actor, true
}
