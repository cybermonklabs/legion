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

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) gateCallerRuleLate(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	facts := callerKindFactsOf(route.Caller.Kind)
	lateRefuses := facts.lateRefuses
	if facts.lateRefusesUnlisted {
		lateRefuses = outsideServiceList(facts.services, lateRefuses)
	}
	var gate func(http.HandlerFunc) http.HandlerFunc
	switch {
	case lateRefuses != nil:
		return s.refusingGate(route, lateRefuses, next)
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
	rule, limit, optional, path := route.Caller, route.BodyLimit, route.Shape.OptionalRequest, callerKindFactsOf(route.Caller.Kind).path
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
<<<<<<< be577013d29adce3b4dea3b6140739f7194338cf
		actor, err := s.recordedActor(r, caller, human, supplied)
=======
		actor, err := judgedActor(r, caller, human, supplied)
>>>>>>> 3ffebc2b7c954d41085ab8464ed6f427e567e9b4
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
	rule, limit, optional, sessionPath := route.Caller, route.BodyLimit, route.Shape.OptionalRequest, callerKindFactsOf(route.Caller.Kind).path
	return func(w http.ResponseWriter, r *http.Request) {
		caller, human, ok := s.admittedCaller(w, r)
		if !ok {
			return
		}
		if human || caller.Credential.Holds(model.ScopePerson) {
			next(w, r)
			return
		}
		supplied, ok := s.bodyActor(w, r, limit, optional)
		if !ok {
			return
		}
		acting := caller
		var err error
		if !credentialProvesSession(caller) {
<<<<<<< be577013d29adce3b4dea3b6140739f7194338cf
			acting, err = s.bearerSessionActor(r, caller, supplied)
=======
			acting, err = judgedSessionActor(r, caller, supplied)
>>>>>>> 3ffebc2b7c954d41085ab8464ed6f427e567e9b4
		}
		if err == nil && acting.ID != strings.TrimSpace(r.PathValue(sessionPath)) {
			s.refuseCaller(w, r, rule)
			return
		}
		next(w, r)
	}
}

func (s *server) gateSubscriptionRemover(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	rule, limit, optional, sessionPath := route.Caller, route.BodyLimit, route.Shape.OptionalRequest, callerKindFactsOf(route.Caller.Kind).path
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
<<<<<<< be577013d29adce3b4dea3b6140739f7194338cf
		session, err := s.bearerSessionActor(r, caller, supplied)
=======
		session, err := judgedSessionActor(r, caller, supplied)
>>>>>>> 3ffebc2b7c954d41085ab8464ed6f427e567e9b4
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
<<<<<<< be577013d29adce3b4dea3b6140739f7194338cf
			acting, err = s.bearerSessionActor(r, caller, supplied)
=======
			acting, err = judgedSessionActor(r, caller, supplied)
>>>>>>> 3ffebc2b7c954d41085ab8464ed6f427e567e9b4
		}
		if err == nil && acting.ID != addressed {
			s.refuseCaller(w, r, rule)
			return
		}
		next(w, r)
	}
}

func (s *server) gateProjectController(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	rule, keyPath := route.Caller, callerKindFactsOf(route.Caller.Kind).path
	return func(w http.ResponseWriter, r *http.Request) {
		writer, err := s.judgedWriter(r, v2Body[projectControllerInput](r).Actor)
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

// gateIssueCloser applies the verified caller rule or the reasoned cancellation's stored authority.
func (s *server) gateIssueCloser(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	rule, keyPath := route.Caller, callerKindFactsOf(route.Caller.Kind).path
	return func(w http.ResponseWriter, r *http.Request) {
		caller, _, ok := s.admittedCaller(w, r)
		if !ok {
			return
		}
		person := caller.Credential.IsPerson()
		if !person && !credentialProvesSession(caller) {
			s.refuseCaller(w, r, rule)
			return
		}
		writer, err := s.requestWriter(r, nil)
		if err != nil {
			s.writeAuthenticationError(w, r, err)
			return
		}
		key := r.PathValue(keyPath)
		project := legionProjectOf(key)
		input := v2Body[issueCloseInput](r)
		if !person && !writer.provesProjectDaemon(project) &&
			(input.Reason == nil || !provesManagingCloseSession(writer, project)) {
			s.refuseCaller(w, r, rule)
			return
		}
		admission := admittedIssueClose{writer: writer}
		if input.Reason != nil {
			admission.request = s.prepareIssueClose(w, r, key, input, writer)
			if admission.request == nil {
				return
			}
		}
		next(w, r.WithContext(context.WithValue(r.Context(), admittedIssueCloseKey{}, admission)))
	}
}

func (s *server) gateProjectDaemon(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	rule, keyPath := route.Caller, callerKindFactsOf(route.Caller.Kind).path
	return func(w http.ResponseWriter, r *http.Request) {
		writer, err := s.judgedWriter(r, nil)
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
	rule, keyPath := route.Caller, callerKindFactsOf(route.Caller.Kind).path
	return func(w http.ResponseWriter, r *http.Request) {
		writer, err := s.judgedWriter(r, nil)
		if err != nil {
			s.writeAuthenticationError(w, r, err)
			return
		}
		if !writer.provesReportSession() {
			s.writeHandlerError(w, r, errReportSession)
			return
		}
		if keyPath != "" && !writer.provesProjectDaemon(legionProjectOf(r.PathValue(keyPath))) {
			executes, err := s.executesOutsideTask(r, route, writer)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			if !executes {
				s.refuseCaller(w, r, rule)
				return
			}
		}
		next(w, r)
	}
}

func (s *server) gateResultSupersession(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	id := callerKindFactsOf(route.Caller.Kind).path
	return func(w http.ResponseWriter, r *http.Request) {
		caller, human, ok := s.admittedCaller(w, r)
		if !ok || !s.requireResultV2(w, r, r.PathValue(id)) {
			return
		}
		if !human && (!credentialProvesSession(caller) || !caller.Proven) {
			echoSupersessionRefusalKey(w, r)
			s.refuseCaller(w, r, route.Caller)
			return
		}
		if !human && v2Body[checkResultSupersessionInput](r).AttestLegacyBranches {
			echoSupersessionRefusalKey(w, r)
			writeError(w, r, apicode.ResultSupersessionForbidden, "only a signed-in person can attest to missing historical run branches")
			return
		}
		next(w, r)
	}
}

func echoSupersessionRefusalKey(w http.ResponseWriter, r *http.Request) {
	if key, present, err := requestKeyHeader(r); present && err == nil {
		w.Header().Set(contracts.IdempotencyKeyHeader, key)
	}
}

// executesOutsideTask reports whether a caller that is not the path issue's own daemon is
// the proven daemon of the project that executes the task work the request names. A team of
// another project takes a task by naming a team issue of its own project, then confirms,
// retires and releases the attempt recorded with its project. The router admits that daemon
// on those routes alone; the native handler still decides the team's authority in its own
// transaction. Every other caller, including a proven session that is no daemon, stays
// refused before anything is read.
func (s *server) executesOutsideTask(r *http.Request, route apiRoute, writer issueWriter) (bool, error) {
	ctx, issue, project := r.Context(), r.PathValue("key"), writer.callerProject
	if project == "" || !writer.provesProjectDaemon(project) || hidesIssue(ctx, issue) {
		return false, nil
	}
	switch kind := route.Caller.Kind; {
	case kind == callerReportDaemon && route.Resource == "take":
		decoded, read := decodedV2(r)
		if !read || !decoded.bodyRead {
			return false, nil
		}
		take, ok := decoded.body.(report.TaskTake)
		return ok && take.TeamIssue != "" && take.TeamIssue != issue && legionProjectOf(take.TeamIssue) == project, nil
	case kind == callerReportDaemon && route.Resource == "launches" &&
		(route.Method == http.MethodPut || route.Method == http.MethodDelete):
		target, err := runReportTargetOf(r)
		if err != nil {
			return false, nil
		}
		pool, err := s.readyPool()
		if err != nil {
			return false, err
		}
		executing, _, err := taskRunAuthority(ctx, pool, target.issue, target.run)
		return err == nil && executing == project, err
	case kind == callerTaskRelease:
		pool, err := s.readyPool()
		if err != nil {
			return false, err
		}
		var held bool
		err = pool.QueryRow(ctx, `select exists (select 1 from workflow_task_attempts
			where issue_key = $1 and team_project = $2)`, issue, project).Scan(&held)
		return held, err
	}
	return false, nil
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
<<<<<<< be577013d29adce3b4dea3b6140739f7194338cf
			_, err := s.bearerSessionActor(r, caller, supplied)
=======
			_, err := judgedSessionActor(r, caller, supplied)
>>>>>>> 3ffebc2b7c954d41085ab8464ed6f427e567e9b4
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
