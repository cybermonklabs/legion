package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// gateCallerRuleLate is the late part of the route's caller rule: the part of each rule whose
// refusal waits for the body, the project check or the sight gate, as its kind states it in
// callerKind.facts, among them the part of the three Legion daemon rules and of callerOwnSession
// that judges the writer a body names, which runs once the body is read and before the handler.
// routeHandler wraps every row in it after the body is read where the decoder reads it
// (readV2Body, gateV2Authorities), inside the project check (withinProjectScope) and the sight
// gate (holdToSight), and outside the keyed layer and the upload's spool, so a writer it refuses
// claims no idempotency key. It gates the rule
// of every kind that states a late test (callerKindFacts.lateRefuses) with refusingGate, of every
// kind that states a late gate (lateGate) with that gate, and of the kind that holds a write to the
// caller's own session (callerKindFacts.ownSession) on a route the decoder does not read; every
// other rule returns next unwrapped. The caller is the one the early part admitted
// (admittedCaller), and the actor is the body's actor member (bodyActor).
//
// The results token's rule, the follower rule, the subscription remover's rule, the project
// controller's rule and the project daemon's rule refuse a caller its credential, or its own
// session against the path's, already tells apart, but they run here and not in the early gate
// because the project check answers first: a credential that names another project than the
// path's object is answered 403 PROJECT_SCOPE before the rule judges it. The early gate cannot tell
// that credential apart without the path's project, which the project check reads. The exclusion
// roster's reader's rule runs here so that the query decoder and the sight gate answer first: a
// restricted member gets 403 RESTRICTED_MEMBER, as the route's description states; so do the
// session move rules, whose handlers made their check after the sight gate. By the rule's kind:
//
//   - callerLegionDaemon and callerRoleHolderDaemon build the actor the write records from the
//     caller and that member as the handler builds it (recordedActor, which requireActor runs),
//     and answer its refusal as they answer it: 400 ACTOR_KIND for a credential that proves no
//     session and a body that names none, 403 ACTOR_SESSION_MISMATCH for a body naming a writer
//     other than the session the credential proved. Each then refuses with its code an actor that
//     is no writer of the records of the path's issue (isIssueDaemon).
//   - callerStepWriter passes a credential that holds person, whose acceptance the write's
//     transaction holds to the issue's assignee, and holds every other credential as
//     callerLegionDaemon does, with words that name both writers.
//   - callerResultsToken refuses every credential but a CI job's results token, one that names the
//     run it was minted for (model.Credential.ResultsOnly and CI), 403 RESULTS_SCOPE_REQUIRED. It
//     reads no body.
//   - callerFollower and callerSubscriptionRemover admit a person at a browser and a credential
//     that holds person, for any session. Every other credential acts as the session
//     bearerSessionActor names, the one its broker token proved, else the one its body's actor
//     names, read as the handler reads it (bodyActor, which answers a /api/v1 body that is no JSON
//     415 as decodeJSON does, and reads none from a subscriber removal that sends no body, as
//     decodeOptionalJSON reads none). Each refuses that session, when it is not the session the
//     path names, with its code, and leaves bearerSessionActor's own refusal (400 ACTOR_KIND, 403
//     ACTOR_SESSION_MISMATCH) to the handler, which answers the ask, the comment or the document
//     the path names first. The refusal is the same whether or not the caller sees the ask the
//     path names, and whether or not it exists. Before the body, the removal of an issue's
//     subscriber holds that caller to the issue it sees (requireSeenIssue, 404 ISSUE_NOT_FOUND), as
//     the handler held it before anything else: the handler reads the issue's project from that
//     check (seenIssueKey).
//   - callerProjectController and callerProjectDaemon first build the write's writer from the
//     caller and the actor the decoded body names (requestWriter), and answer its refusal before
//     the rule judges the writer: 400 ACTOR_KIND for a credential that proves no session and a body
//     that names none, whatever the credential holds. callerProjectController then admits a
//     credential that holds person and the Legion daemon of the project the path names on its own
//     broker token (issueWriter.provesProjectDaemon), and refuses every other writer 403
//     ROLE_HOLDER_FORBIDDEN, in the words of a clear where the body clears the controller, and of a
//     publication otherwise (refuseControllerWriter). callerProjectDaemon answers a credential that
//     names another project than the path's as a key of no project is answered
//     (outsideProjectScopeError), and refuses every writer but that project's Legion daemon on its
//     own broker token 403 ROLE_HOLDER_FORBIDDEN (gateProjectDaemon).
//   - callerExclusionRosterReader refuses every caller but the read-only broker service
//     Deps.ExclusionRosterReaders names for the path's project, on its own token
//     (readsExclusionRoster), 403 SERVICE_CALLER_REQUIRED, reading no body (lateRefuses).
//   - callerAccessAccount refuses every credential but a verified service-account token that acts
//     for no person and whose subject and issuer an entry of Deps.AccessAccounts names
//     (listsServiceAccount), 403 ACCESS_ACCOUNT_REQUIRED, once the query decoder and the sight gate
//     have answered, reading no body (lateRefuses).
//   - callerPersonalCredential builds the grant of a command-bar run from the caller (goingGrantOf)
//     and hands it to the run's create, refusing a credential no grant names 403
//     RUN_NEEDS_PERSON_CREDENTIAL, then one that holds no person 403 OAUTH_SCOPE_REQUIRED, reading
//     no body (gateRunGrant).
//   - callerAdmin and callerAdminApprove refuse every caller but an administrator who is a full
//     member on their own sign-in, as the viewer the sight gate read names them
//     (refusesAllButAnAdmin), 403 ADMIN_REQUIRED, reading no body (lateRefuses).
//   - callerBoxSession refuses every credential but a session's own box sign-in token
//     (boxSessionPerson) 403 NOT_AUTHOR, and callerSessionMoveConsumer every credential but a
//     verified service-account token that acts for no person and whose subject and issuer an entry
//     of Deps.SessionMoveConsumers names (listsServiceAccount) 403 SESSION_MOVE_CONSUMER_REQUIRED,
//     each reading no body (lateRefuses).
//   - callerOwnSession, on any other /api/v1 route, refuses a credential that proved a session and
//     a JSON body whose actor names another writer, 403 ACTOR_SESSION_MISMATCH
//     (bearerSessionActor), reading the actor within maxJSONRequestBytes (uploadActor). The
//     sessions a /api/v2 body names are gateV2Authorities' (sessionAddressing). An upload sent as
//     a multipart form, or as any body uploadActor does not read to its end as one JSON object,
//     is left to the handler: the upload's reader reads the actor of a form from its part, and the
//     handler refuses the same mismatch as it builds the actor (requireActor).
//
// Every refusal of the late part, as of the early one (refusingGate), stands in the place of the
// route's handler: it carries the route's Cache-Control and names no Idempotency-Key, since the
// keyed layer behind the gate never judged the key, and nothing is stored under it.
func (s *server) gateCallerRuleLate(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	facts := route.Caller.Kind.facts()
	var gate func(http.HandlerFunc) http.HandlerFunc
	switch {
	case facts.lateRefuses != nil:
		return s.refusingGate(route, facts.lateRefuses, next)
	case facts.lateGate != nil:
		gate = func(next http.HandlerFunc) http.HandlerFunc { return facts.lateGate(s, route, next) }
	case facts.ownSession && !route.decoded():
		gate = s.gateUploadActor
	default:
		return next
	}
	// Every refusal such a part writes is one in the place of the route's handler, and carries the
	// Cache-Control that handler sets before its checks; a request the part passes on reaches next
	// without it, and the handler sets its own. A late gate hands next the writer it was given and
	// sets no header on a request it passes on (callerKindFacts.lateGate), so the one header set
	// here is the one taken off.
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

// gateDaemonWriter is the late part of callerLegionDaemon, callerRoleHolderDaemon and
// callerStepWriter (gateCallerRuleLate). callerStepWriter passes a credential that holds person
// before the body is read, since such a writer is the person the credential acts for, whatever
// actor the body names (stepWriter).
func (s *server) gateDaemonWriter(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	// The closure keeps the few facts it reads, not the route (gateCallerScopes says why).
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

// provesResultsToken is whether credential is a CI job's results token, one that names the run it
// was minted for (model.Credential.ResultsOnly and CI): callerResultsToken's test, which its late
// part (callerKindFacts.lateRefuses) and the one handler behind it (recordSpecCheckResult) both
// ask.
func provesResultsToken(credential *model.Credential) bool {
	return credential != nil && credential.ResultsOnly && credential.CI != nil
}

// gatePathSession is the late part of callerFollower and callerSubscriptionRemover
// (gateCallerRuleLate).
func (s *server) gatePathSession(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	// The closure keeps the few facts it reads, not the route (gateCallerScopes says why).
	rule, limit, optional, sessionPath := route.Caller, route.BodyLimit, route.Shape.OptionalRequest, route.Caller.Kind.facts().path
	follower, issue := rule.Kind == callerFollower, rule.Kind == callerSubscriptionRemover && patternNames(route.Pattern, "key")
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
		supplied, ok := s.bodyActor(w, r, limit, optional)
		if !ok {
			return
		}
		path := r.PathValue(sessionPath)
		if follower {
			path = strings.TrimSpace(path)
		}
		if acting, err := bearerSessionActor(r, caller, supplied); err == nil && acting.ID != path {
			s.refuseCaller(w, r, rule)
			return
		}
		next(w, r)
	}
}

// gateProjectController is the late part of callerProjectController (gateCallerRuleLate). It
// builds the write's writer from the caller and the actor the decoded body names (requestWriter)
// and answers that writer's refusal first, as the handler does, so a bearer whose body names no
// writer is told so before the rule judges it.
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

// gateProjectDaemon is the late part of callerProjectDaemon (gateCallerRuleLate). It builds the
// write's writer from the caller alone (requestWriter), whose body names none, and answers that
// writer's refusal first, as the handler does: a bearer that proves no session is told it names
// no writer before the rule judges it. Then a credential that names another project is refused
// as a key of no project is (outsideProjectScopeError), so the answer says nothing of which keys
// exist: the project check passes a public project of another (routeRow.ProjectScopedCallers).
// Every other writer but the project's own daemon on its broker token is refused the rule's own
// code.
func (s *server) gateProjectDaemon(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	rule, keyPath := route.Caller, route.Caller.Kind.facts().path
	return func(w http.ResponseWriter, r *http.Request) {
		writer, err := s.requestWriter(r, nil)
		if err != nil {
			s.writeAuthenticationError(w, r, err)
			return
		}
		key := r.PathValue(keyPath)
		switch covers := writer.callerProject; {
		case covers != "" && covers != key:
			s.writeHandlerError(w, r, outsideProjectScopeError(covers))
			return
		case !writer.provesProjectDaemon(key):
			s.refuseCaller(w, r, rule)
			return
		}
		next(w, r)
	}
}

// gateUploadActor is the late part of callerOwnSession on a route the decoder does not read
// (gateCallerRuleLate).
func (s *server) gateUploadActor(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, _, ok := s.admittedCaller(w, r)
		if !ok {
			return
		}
		if !credentialProvesSession(caller) {
			next(w, r)
			return
		}
		if mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mediaType != "application/json" {
			next(w, r)
			return
		}
		if supplied, read := uploadActor(r); read {
			if _, err := bearerSessionActor(r, caller, supplied); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		}
		next(w, r)
	}
}

// bodyActor is the writer a JSON body names in its actor member, nil where it names none, for the
// late part of a caller rule (gateCallerRuleLate). On a route the decoder reads it is read from
// the body's bytes the decoder kept (v2Request.raw), which it has decoded already. On every other
// route a request that sends no body, where the route's body is optional (optional, as
// decodeOptionalJSON reads it), names none; any other body is read here whole, within the route's
// body bound limit (readBounded), its actor is decoded as decodeJSON decodes a body
// (readJSONBody), and the bytes are put back as r.Body for the handler, which decodes the whole
// body itself, as readV2Body puts them back for the keyed layer: a body this cannot read is
// answered as decodeJSON answers it, 415 for one that is no JSON, 400 INVALID_JSON, and the
// route's 413 among them. ok is false once it has written that answer.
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

// uploadActor is the actor member of a JSON upload's body, nil where it names none, for the late
// part of callerOwnSession (gateCallerRuleLate), read within the bound of a JSON body
// (maxJSONRequestBytes): at most one byte past that bound is read, and put back in front of the
// rest of r.Body, which stays unread for the layers behind, the keyed layer's spool among them.
// read is false for a body longer than the bound, and for one that is no JSON object: the handler
// reads the whole upload and refuses what it holds as it always did (jsonArtifactUpload), the
// writer's mismatch included (requireActor). A body that declares a length past the bound
// (Content-Length) is not read at all, so a client that waits on Expect: 100-continue is sent no
// 100 Continue for a body the route's limit then refuses.
func uploadActor(r *http.Request) (supplied *model.Actor, read bool) {
	if r.ContentLength > maxJSONRequestBytes {
		return nil, false
	}
	head, err := io.ReadAll(io.LimitReader(r.Body, maxJSONRequestBytes+1))
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(head), r.Body), r.Body}
	if err != nil || int64(len(head)) > maxJSONRequestBytes {
		return nil, false
	}
	var body struct {
		Actor *model.Actor `json:"actor"`
	}
	if json.Unmarshal(head, &body) != nil {
		return nil, false
	}
	return body.Actor, true
}
