package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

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
	rule, limit, optional := route.Caller, route.BodyLimit, route.Shape.OptionalRequest
	return func(w http.ResponseWriter, r *http.Request) {
		caller, human, ok := s.admittedCaller(w, r)
		if !ok {
			return
		}
		if actsForAnySession(caller, human) {
			next(w, r)
			return
		}
		supplied, ok := s.bodyActor(w, r, limit, optional)
		if !ok {
			return
		}
		if rule.writesAnotherSession(caller, r, func() (model.Actor, error) { return bearerSessionActor(r, caller, supplied) }) {
			s.refuseCaller(w, r, rule)
			return
		}
		next(w, r)
	}
}

func (s *server) gateSubscriptionRemover(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	rule, limit, optional, sessionPath := route.Caller, route.BodyLimit, route.Shape.OptionalRequest, route.Caller.Kind.facts().path
	issue, decoded := PatternNames(route.Pattern, "key"), route.decoded()
	return func(w http.ResponseWriter, r *http.Request) {
		caller, human, ok := s.admittedCaller(w, r)
		if !ok {
			return
		}
		if human || caller.Credential.Holds(model.ScopePerson) {
			next(w, r)
			return
		}
		switch {
		case issue:
			key := r.PathValue("key")
			project, ok := s.requireSeenIssue(w, r, key)
			if !ok {
				return
			}
			r = r.WithContext(context.WithValue(r.Context(), seenIssueKey{}, seenIssueRow{key: key, project: project}))
		case !decoded:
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
		proven := credentialProvesSession(caller)
		session, err := bearerSessionActor(r, caller, supplied)
		if proven && err == nil && session.ID == r.PathValue(sessionPath) {
			next(w, r)
			return
		}
		if !issue && decoded {
			if _, ok := s.pathDocument(w, r); !ok {
				return
			}
		}
		switch {
		case !proven:
			refuseUnprovenRemover(w, r, session.ID)
		case caller.ID != r.PathValue(sessionPath):
			s.refuseCaller(w, r, rule)
		default:
			s.writeHandlerError(w, r, err)
		}
	}
}

func (s *server) gateNamedSession(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	rule, limit, optional := route.Caller, route.BodyLimit, route.Shape.OptionalRequest
	reads := route.Method == http.MethodGet
	return func(w http.ResponseWriter, r *http.Request) {
		caller, human, ok := s.admittedCaller(w, r)
		if !ok {
			return
		}
		if human {
			s.refuseCaller(w, r, rule)
			return
		}
		addressed, err := requestSessionID(r)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		acting := caller
		switch {
		case credentialProvesSession(caller):
		case reads:
			acting.ID = cmp.Or(requestSession(r), addressed)
		default:
			supplied, ok := s.bodyActor(w, r, limit, optional)
			if !ok {
				return
			}
			acting, err = bearerSessionActor(r, caller, supplied)
		}
		if err == nil && acting.ID != addressed {
			s.refuseCaller(w, r, rule)
			return
		}
		next(w, r)
	}
}

func actsForAnySession(caller model.Actor, human bool) bool {
	return human || caller.Credential.Holds(model.ScopePerson)
}

func (rule callerRule) writesAnotherSession(caller model.Actor, path pathValues, named func() (model.Actor, error)) bool {
	acting := caller
	if !credentialProvesSession(caller) {
		var err error
		if acting, err = named(); err != nil {
			return false
		}
	}
	return acting.ID != strings.TrimSpace(path.PathValue(rule.Kind.facts().path))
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

func (s *server) gateRunReport(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	rule, keyPath := route.Caller, route.Caller.Kind.facts().path
	return func(w http.ResponseWriter, r *http.Request) {
		writer, err := s.requestWriter(r, nil)
		if err != nil {
			s.writeAuthenticationError(w, r, err)
			return
		}
		switch {
		case !writer.provesReportSession():
			s.writeHandlerError(w, r, errReportSession)
		case rule.Kind == callerReportDaemon && !writer.provesProjectDaemon(legionProjectOf(r.PathValue(keyPath))):
			s.refuseCaller(w, r, rule)
		default:
			next(w, r)
		}
	}
}

func (s *server) gateUploadActor(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	wildcards := PatternWildcards(route.Pattern)
	return func(w http.ResponseWriter, r *http.Request) {
		caller, _, ok := s.admittedCaller(w, r)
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
		media := artifactUploadMediaType(r)
		var upload *artifactUploadPreparation
		defer func() {
			if upload != nil {
				upload.close()
			}
		}()
		r, prepared, ready := s.prepareKeyedRequest(w, r, &route, wildcards, keyedRoute{refuse: route.RefuseKey}, func(r *http.Request, discarded bool) (bool, error) {
			if media.refusal != nil {
				return false, media.refusal
			}
			var supplied *model.Actor
			if discarded {
				var err error
				supplied, err = repeatedUploadActor(r, media)
				if err != nil {
					return false, err
				}
			} else {
				upload = &artifactUploadPreparation{}
				s.prepareArtifactUpload(w, r, upload, media)
				if !upload.actorRead {
					return false, upload.err
				}
				supplied = upload.input.supplied
			}
			_, err := bearerSessionActor(r, caller, supplied)
			return true, err
		})
		defer prepared.close()
		if !ready {
			return
		}
		if upload != nil {
			r = r.WithContext(context.WithValue(r.Context(), artifactUploadPreparationKey{}, upload))
		}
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
	if _, err := readJSONBody(r, &body, limit.Bytes, bodyLimitRefusal(limit)); err != nil {
		s.writeHandlerError(w, r, err)
		return nil, false
	}
	r.Body = io.NopCloser(bytes.NewReader(data))
	return body.Actor, true
}
