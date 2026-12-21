// unreadable_rows_test.go holds every write route that shares a worker with a /api/v2 route, on
// both versions, to one rule: a caller who may not read a row's project learns nothing of the row.
// The same request, sent for an id no row holds and for a row of a private project its caller may
// not read, each named by its whole id, answers the same status, code and body. The rig, the
// callers and the seeding helpers are private_project_writes_test.go's,
// private_project_document_credentials_test.go's, capability_check_test.go's and
// project_scope_test.go's.
package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// unreadableRowSession is the session the unlisted person's personal token names in actor on a
// route that resolves its writer through requireActor, which takes a bearer that proves no session
// as the session its body names.
const unreadableRowSession = "session-fedcba9876543210"

// unreadableRowWrite is one valid request of one route, with the row of the private project it
// writes to.
type unreadableRowWrite struct {
	// route is the route, "<method> <pattern>", and the state its body sends where one route takes
	// several.
	route        string
	method, path string
	// body is a body the route's handler takes for a row its caller may write; nil sends none.
	body map[string]any
	// refusedBody is a body the route's body decoder refuses, a member of the wrong JSON type: on
	// /api/v2 the decoder's (readV2Body), on /api/v1 the handler's own decode.
	refusedBody map[string]any
	// namesSession is whether the route resolves its writer through requireActor, so a bearer that
	// proves no session names one in actor.
	namesSession bool
	// personScope is whether the route's declaration holds it to the person scope
	// (routeDecl.OAuthScopes).
	personScope bool
	// delegation is whether the delegation admits a delegated token to the route
	// (routeDecl.Delegation, delegationAdmits).
	delegation bool
	// missing is the code the route answers a caller whose credential names no project for an id
	// no row holds: its version's own not-found.
	missing apicode.Code
	// seed writes the row, as the private project's owner while the project is still public, and
	// answers its id and the If-Match the request carries, empty for none.
	seed func(t *testing.T) (id, ifMatch string)
}

// v1 is whether the write is a /api/v1 route.
func (write unreadableRowWrite) v1() bool {
	return strings.HasPrefix(write.path, "/api/v1/")
}

// codeName is code as write's version names it.
func (write unreadableRowWrite) codeName(code apicode.Code) string {
	if write.v1() {
		return code.V1Name()
	}
	return code.Name()
}

// missingAnswer is the status, the code as write's version names it and the message write answers
// caller for an id no row holds. The message is "" where only the status and the code are held.
func (write unreadableRowWrite) missingAnswer(caller unreadableRowCaller) (status int, code, message string) {
	switch {
	case caller.delegated && !write.delegation:
		// refuseLimitedToken, outside every other check of the route (server.go, routeLayers),
		// refuses a delegated token each route the delegation does not admit (limitedTokenRefusal),
		// whatever row the path names.
		refusal := delegationRefusal("this route is not a session read or a permitted text answer operation")
		return http.StatusForbidden, write.codeName(refusal.code), refusal.message
	case caller.delegated:
		// The project gate refuses a delegated write whose target resolves to nothing as the
		// delegation refuses it (projectScopeRefusal, outsideScopeRefusal).
		refusal := outsideScopeRefusal(privateTestProject, true)
		return http.StatusForbidden, write.codeName(refusal.code), refusal.message
	case caller.scoped && write.personScope:
		// gateRouteScopes runs before withinProjectScope (server.go, routeLayers), and a broker
		// token that names one project holds no person scope (brokerTokenActor), so the route's
		// person scope refuses the token before the project check can.
		return http.StatusForbidden, write.codeName(apicode.OAuthScopeRequired), ""
	case caller.scoped:
		refusal := outsideScopeRefusal(privateTestProject, false)
		return http.StatusForbidden, write.codeName(refusal.code), refusal.message
	}
	return http.StatusNotFound, write.codeName(write.missing), ""
}

// unreadableRowCaller is one credential a request carries.
type unreadableRowCaller struct {
	name string
	// scoped is whether the credential is a broker token that names one project, which
	// withinProjectScope holds it to.
	scoped bool
	// delegated is whether the credential is a delegated token, which names one project too and
	// which the delegation holds to its text answers.
	delegated bool
	// namesSession is whether the credential proves no session and holds the person scope, so it
	// names its session in actor on a route that resolves its writer through requireActor.
	namesSession bool
	request      func(t *testing.T, method, path string, body any) *http.Request
}

// unreadableRowRefusal is the code and the message a refusal's body names, each "" for a body that
// names none.
func unreadableRowRefusal(response *httptest.ResponseRecorder) (code, message string) {
	var refusal struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	_ = json.Unmarshal(response.Body.Bytes(), &refusal)
	return refusal.Code, refusal.Error
}

// TestAWriteToARowOfAProjectItsCallerMayNotReadAnswersAsAnIDNoRowHolds: each write route that
// shares a worker with a /api/v2 route, and each /api/v2 route that shares it, answers a caller who
// may not read a row's project for that row exactly as it answers the same request for an id no
// row holds. The callers are the unlisted person, a full member whom the private project's access
// list does not name: at a browser; by a personal token, which names no project; by a broker token
// that names the private project, whose list covers the project while its person still may not
// read it; and by a delegated token of the private project, whose person is the unlisted person
// too. Each request is one the route takes for a row its caller may write, a valid body, the
// session named in actor where a personal token must name one and an If-Match naming the comment
// body's ETag. Each row, a comment, a suggestion, a resolved comment, a message, a check result, a
// result on a public issue whose check is a private issue's, a question and an approval request,
// is seeded by the route that makes it, as the project's owner, one row for each write, before the
// project turns private. Each request names its row by its whole id, never a prefix, which the
// prefix layer would resolve on a read already limited to what the caller reads.
//
// The id no row holds answers the version's own not-found to a credential that names no project:
// 404 NOT_FOUND on /api/v1 (404 RESULT_NOT_FOUND for a result), never a code only /api/v2 declares,
// and on /api/v2 the object's own (COMMENT_NOT_FOUND, MESSAGE_NOT_FOUND, ASK_NOT_FOUND,
// RESULT_NOT_FOUND). It answers the project-scoped token 403 PROJECT_SCOPE, but for POST
// /api/v1/asks/{id}/answer, /decline and PUT /api/v1/asks/{id}/asked-of, whose person scope
// refuses that token first, 403 OAUTH_SCOPE_REQUIRED. It answers the delegated token the
// delegation's 403 DELEGATION_ONLY_TOKEN: the write that does not resolve within the delegated
// project on the two routes the delegation admits, the comment's resolve and PUT
// /api/v2/comments/{id}/state, and the route the delegation does not admit on every other
// (missingAnswer). The row answers the same status and body. The one part of a body read apart is
// the id itself, which a /api/v2 not-found names ("no comment has the id <id>"): the missing id is
// read as the row's in that answer before the two are compared.
//
// The project gate refuses a token that names the row's project, and whose person may not read
// it, before the body is decoded, so each of the two tokens also sends each route a body the
// decoder refuses, for the id no row holds and for the row: both answer the gate's refusal, as
// the valid request's pair does. The same valid request by the project's owner at a browser, who
// reads the row, is not answered as missing.
func TestAWriteToARowOfAProjectItsCallerMayNotReadAnswersAsAnIDNoRowHolds(t *testing.T) {
	t.Parallel()
	// newPrivateProjectRig's rig on a verifier that serves the delegated token too, as Dispatch's
	// does (serveDelegationForTest).
	rig := &privateProjectRig{brokerTokenRig: newBrokerTokenRigOn(t, testServerOptions{}, serveDelegationForTest), caller: newBrokerCaller(t)}
	for _, project := range []string{brokerTestProject, privateTestProject} {
		requireTaken(t, "create project "+project, rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}), http.StatusCreated)
	}
	seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")

	// The issue that holds the comments, the messages, the questions and the check results, whose
	// spec gives each suggestion a word of its own to replace.
	threads := rig.issue(t, privateTestProject, "Rows a caller who may not read them writes to",
		map[string]any{"spec": "# Spec\n\nAlpha bravo charlie delta echo foxtrot golf hotel.\n"})
	uploadDocument(t, rig.handler, "/api/v1/issues/"+threads, "verification.md", twoChecks)
	// An issue of the public project under threads, with no Verification document of its own, so
	// a result it records against k1 is on threads' check: a retraction's second project.
	child := rig.issue(t, brokerTestProject, "Records on the private project's check", map[string]any{"parent": threads})

	comment := func(body string) func(t *testing.T) (string, string) {
		return func(t *testing.T) (string, string) {
			return seededID(t, rig.brokerTokenRig, "comment", "/api/v1/issues/"+threads+"/comments", map[string]any{"body": body}), ""
		}
	}
	suggestion := func(word string) func(t *testing.T) (string, string) {
		return func(t *testing.T) (string, string) {
			return seededID(t, rig.brokerTokenRig, "suggestion", "/api/v1/issues/"+threads+"/comments", map[string]any{
				"body": "Say " + strings.ToUpper(word) + " instead.", "anchor": map[string]any{"artifact": "spec", "quote": word},
				"suggestion": map[string]string{"replace_with": strings.ToUpper(word)},
			}), ""
		}
	}
	resolvedComment := func(body string) func(t *testing.T) (string, string) {
		return func(t *testing.T) (string, string) {
			id, _ := comment(body)(t)
			requireTaken(t, "resolve the comment "+id, rig.asPerson(t, http.MethodPost, "/api/v1/comments/"+id+"/resolve", map[string]any{}), http.StatusOK)
			return id, ""
		}
	}
	commentBody := func(body string) func(t *testing.T) (string, string) {
		return func(t *testing.T) (string, string) {
			id, _ := comment(body)(t)
			_, etag := commentBodyRead(t, rig.handler, id)
			return id, etag
		}
	}
	message := func(body string) func(t *testing.T) (string, string) {
		return func(t *testing.T) (string, string) {
			return seededID(t, rig.brokerTokenRig, "message", "/api/v1/issues/"+threads+"/messages", map[string]any{"body": body}), ""
		}
	}
	result := func(issue string) func(t *testing.T) (string, string) {
		return func(t *testing.T) (string, string) {
			recorded := recordResultAsSession(t, rig.handler, issue, brokerTestSession, resultBody("k1", "pass", headCommit, nil))
			if recorded.CheckIssueKey != threads {
				t.Fatalf("the result %s recorded on %s is on the check of %s, want the check of %s", recorded.ID, issue, recorded.CheckIssueKey, threads)
			}
			return recorded.ID, ""
		}
	}
	question := func(words string) func(t *testing.T) (string, string) {
		return func(t *testing.T) (string, string) {
			return seededID(t, rig.brokerTokenRig, "question", "/api/v1/issues/"+threads+"/asks", map[string]any{
				"question": words, "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
			}), ""
		}
	}
	// An approval request is one to a document, so each opens on a spec of its own.
	approvalRequest := func(title string) func(t *testing.T) (string, string) {
		return func(t *testing.T) (string, string) {
			issue := createdIssue(t, "file "+title, rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": privateTestProject, "title": title, "spec": "# Spec\n\nA passage to approve.\n", "force": true,
			}))
			return openApprovalAsk(t, rig.handler, issue.PrimaryArtifactID), ""
		}
	}

	const (
		edited  = "Edited by a caller who may not read it."
		reason  = "Settled in the thread."
		retract = "The run was against the wrong commit."
		decline = "Not mine to answer."
	)
	writes := []unreadableRowWrite{
		// editCommentAs (comment_actions.go): PATCH /api/v1/comments/{id}, PATCH /api/v2/comments/{id}
		// and PUT /api/v2/comments/{id}/body.
		{route: "PATCH /api/v1/comments/{id}", method: http.MethodPatch, path: "/api/v1/comments/{id}",
			body: map[string]any{"body": edited}, refusedBody: map[string]any{"body": 7},
			missing: apicode.NotFound, seed: comment("A remark the v1 edit names.")},
		{route: "PATCH /api/v2/comments/{id}", method: http.MethodPatch, path: "/api/v2/comments/{id}",
			body: map[string]any{"body": edited}, refusedBody: map[string]any{"body": 7},
			missing: apicode.CommentNotFound, seed: comment("A remark the v2 edit names.")},
		{route: "PUT /api/v2/comments/{id}/body", method: http.MethodPut, path: "/api/v2/comments/{id}/body",
			body: map[string]any{"body": edited}, refusedBody: map[string]any{"body": 7},
			missing: apicode.CommentNotFound, seed: commentBody("A remark the body's replacement names.")},
		// deleteCommentAs (comment_delete.go).
		{route: "DELETE /api/v1/comments/{id}", method: http.MethodDelete, path: "/api/v1/comments/{id}",
			refusedBody: map[string]any{"actor": 7}, missing: apicode.NotFound, seed: comment("A remark the v1 delete names.")},
		{route: "DELETE /api/v2/comments/{id}", method: http.MethodDelete, path: "/api/v2/comments/{id}",
			refusedBody: map[string]any{"actor": 7}, missing: apicode.CommentNotFound, seed: comment("A remark the v2 delete names.")},
		// commentActionAs (comment_actions.go): the resolve, the accept and the reject, and PUT
		// /api/v2/comments/{id}/state resolved, accepted and rejected. The delegation admits the
		// resolve and its successor, whose other states it refuses in the body (delegationBodyRefusal).
		{route: "POST /api/v1/comments/{id}/resolve", method: http.MethodPost, path: "/api/v1/comments/{id}/resolve",
			body: map[string]any{}, refusedBody: map[string]any{"actor": 7}, namesSession: true, delegation: true,
			missing: apicode.NotFound, seed: comment("A remark the v1 resolve names.")},
		{route: "PUT /api/v2/comments/{id}/state resolved", method: http.MethodPut, path: "/api/v2/comments/{id}/state",
			body: map[string]any{"state": "resolved"}, refusedBody: map[string]any{"state": "resolved", "actor": 7}, namesSession: true, delegation: true,
			missing: apicode.CommentNotFound, seed: comment("A remark the v2 resolve names.")},
		{route: "POST /api/v1/comments/{id}/accept", method: http.MethodPost, path: "/api/v1/comments/{id}/accept",
			body: map[string]any{}, refusedBody: map[string]any{"actor": 7},
			missing: apicode.NotFound, seed: suggestion("bravo")},
		{route: "PUT /api/v2/comments/{id}/state accepted", method: http.MethodPut, path: "/api/v2/comments/{id}/state",
			body: map[string]any{"state": "accepted"}, refusedBody: map[string]any{"state": "accepted", "actor": 7}, delegation: true,
			missing: apicode.CommentNotFound, seed: suggestion("delta")},
		{route: "POST /api/v1/comments/{id}/reject", method: http.MethodPost, path: "/api/v1/comments/{id}/reject",
			body: map[string]any{}, refusedBody: map[string]any{"actor": 7},
			missing: apicode.NotFound, seed: suggestion("foxtrot")},
		{route: "PUT /api/v2/comments/{id}/state rejected", method: http.MethodPut, path: "/api/v2/comments/{id}/state",
			body: map[string]any{"state": "rejected"}, refusedBody: map[string]any{"state": "rejected", "actor": 7}, delegation: true,
			missing: apicode.CommentNotFound, seed: suggestion("hotel")},
		// reopenCommentAs (comment_actions.go): the reopen, and PUT /api/v2/comments/{id}/state open.
		{route: "POST /api/v1/comments/{id}/reopen", method: http.MethodPost, path: "/api/v1/comments/{id}/reopen",
			body: map[string]any{}, refusedBody: map[string]any{"actor": 7},
			missing: apicode.NotFound, seed: resolvedComment("A remark the v1 reopen names.")},
		{route: "PUT /api/v2/comments/{id}/state open", method: http.MethodPut, path: "/api/v2/comments/{id}/state",
			body: map[string]any{"state": "open"}, refusedBody: map[string]any{"state": "open", "actor": 7}, delegation: true,
			missing: apicode.CommentNotFound, seed: resolvedComment("A remark the v2 reopen names.")},
		// editMessageAs and deleteMessageAs (message_corrections.go).
		{route: "PATCH /api/v1/messages/{id}", method: http.MethodPatch, path: "/api/v1/messages/{id}",
			body: map[string]any{"body": edited}, refusedBody: map[string]any{"body": 7},
			missing: apicode.NotFound, seed: message("A note the v1 edit names.")},
		{route: "PATCH /api/v2/messages/{id}", method: http.MethodPatch, path: "/api/v2/messages/{id}",
			body: map[string]any{"body": edited}, refusedBody: map[string]any{"body": 7},
			missing: apicode.MessageNotFound, seed: message("A note the v2 edit names.")},
		{route: "DELETE /api/v1/messages/{id}", method: http.MethodDelete, path: "/api/v1/messages/{id}",
			refusedBody: map[string]any{"actor": 7}, missing: apicode.NotFound, seed: message("A note the v1 delete names.")},
		{route: "DELETE /api/v2/messages/{id}", method: http.MethodDelete, path: "/api/v2/messages/{id}",
			refusedBody: map[string]any{"actor": 7}, missing: apicode.MessageNotFound, seed: message("A note the v2 delete names.")},
		// retractCheckResultAs (results_retract.go), for a result of the private project and for a
		// result of the public child whose check is the private issue's.
		{route: "POST /api/v1/results/{id}/retract", method: http.MethodPost, path: "/api/v1/results/{id}/retract",
			body: map[string]any{"reason": retract}, refusedBody: map[string]any{"reason": 7}, namesSession: true,
			missing: apicode.ResultNotFound, seed: result(threads)},
		{route: "POST /api/v1/results/{id}/retract, its check the private issue's", method: http.MethodPost, path: "/api/v1/results/{id}/retract",
			body: map[string]any{"reason": retract}, refusedBody: map[string]any{"reason": 7}, namesSession: true,
			missing: apicode.ResultNotFound, seed: result(child)},
		{route: "PUT /api/v2/results/{id}/state retracted", method: http.MethodPut, path: "/api/v2/results/{id}/state",
			body: map[string]any{"state": "retracted", "reason": retract}, refusedBody: map[string]any{"state": "retracted", "reason": 7}, namesSession: true,
			missing: apicode.ResultNotFound, seed: result(threads)},
		{route: "PUT /api/v2/results/{id}/state retracted, its check the private issue's", method: http.MethodPut, path: "/api/v2/results/{id}/state",
			body: map[string]any{"state": "retracted", "reason": retract}, refusedBody: map[string]any{"state": "retracted", "reason": 7}, namesSession: true,
			missing: apicode.ResultNotFound, seed: result(child)},
		// rewordAsk (asks.go): PATCH /api/v1/asks/{id} and PATCH /api/v2/asks/{id}'s reword.
		{route: "PATCH /api/v1/asks/{id}", method: http.MethodPatch, path: "/api/v1/asks/{id}",
			body: map[string]any{"question": "Which way, reworded through /api/v1?"}, refusedBody: map[string]any{"question": 7}, namesSession: true,
			missing: apicode.NotFound, seed: question("Which way does the v1 reword take?")},
		{route: "PATCH /api/v2/asks/{id} question", method: http.MethodPatch, path: "/api/v2/asks/{id}",
			body: map[string]any{"question": "Which way, reworded through /api/v2?"}, refusedBody: map[string]any{"question": 7}, namesSession: true,
			missing: apicode.AskNotFound, seed: question("Which way does the v2 reword take?")},
		// handAskOn (ask_asked_of.go): PUT /api/v1/asks/{id}/asked-of and PATCH /api/v2/asks/{id}'s
		// hand-on, to the owner, who has signed in, as allowedLogin requires before the ask is read.
		{route: "PUT /api/v1/asks/{id}/asked-of", method: http.MethodPut, path: "/api/v1/asks/{id}/asked-of",
			body: map[string]any{"asked_of": brokerTestPerson}, refusedBody: map[string]any{"asked_of": 7}, personScope: true,
			missing: apicode.NotFound, seed: question("Which way does the v1 hand-on take?")},
		{route: "PATCH /api/v2/asks/{id} asked_of", method: http.MethodPatch, path: "/api/v2/asks/{id}",
			body: map[string]any{"asked_of": brokerTestPerson}, refusedBody: map[string]any{"asked_of": 7},
			missing: apicode.AskNotFound, seed: question("Which way does the v2 hand-on take?")},
		// recordAnswer (ask_transitions.go): the answer, and PUT /api/v2/asks/{id}/state answered.
		{route: "POST /api/v1/asks/{id}/answer", method: http.MethodPost, path: "/api/v1/asks/{id}/answer",
			body:        map[string]any{"selected": []string{"Yes"}, "expected_edited_at": nil},
			refusedBody: map[string]any{"selected": "Yes", "expected_edited_at": nil}, personScope: true,
			missing: apicode.NotFound, seed: question("Which way does the v1 answer take?")},
		{route: "PUT /api/v2/asks/{id}/state answered", method: http.MethodPut, path: "/api/v2/asks/{id}/state",
			body:        map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil},
			refusedBody: map[string]any{"state": "answered", "selected": "Yes", "expected_edited_at": nil},
			missing:     apicode.AskNotFound, seed: question("Which way does the v2 answer take?")},
		// recordResolution (ask_transitions.go): the resolve, and PUT /api/v2/asks/{id}/state
		// resolved and retracted, of an approval request, which only its asking session or a
		// credential holding the person scope closes.
		{route: "POST /api/v1/asks/{id}/resolve", method: http.MethodPost, path: "/api/v1/asks/{id}/resolve",
			body: map[string]any{"kind": "resolved", "reason": reason}, refusedBody: map[string]any{"kind": "resolved", "reason": 7}, namesSession: true,
			missing: apicode.NotFound, seed: approvalRequest("The v1 resolve's approval request")},
		{route: "PUT /api/v2/asks/{id}/state resolved", method: http.MethodPut, path: "/api/v2/asks/{id}/state",
			body: map[string]any{"state": "resolved", "reason": reason}, refusedBody: map[string]any{"state": "resolved", "reason": 7}, namesSession: true,
			missing: apicode.AskNotFound, seed: approvalRequest("The v2 resolve's approval request")},
		{route: "PUT /api/v2/asks/{id}/state retracted", method: http.MethodPut, path: "/api/v2/asks/{id}/state",
			body: map[string]any{"state": "retracted", "reason": reason}, refusedBody: map[string]any{"state": "retracted", "reason": 7}, namesSession: true,
			missing: apicode.AskNotFound, seed: approvalRequest("The v2 retraction's approval request")},
		// recordDecline (ask_transitions.go): the decline, and PUT /api/v2/asks/{id}/state declined,
		// of a question, since an approval request is no question to decline.
		{route: "POST /api/v1/asks/{id}/decline", method: http.MethodPost, path: "/api/v1/asks/{id}/decline",
			body: map[string]any{"note": decline}, refusedBody: map[string]any{"note": 7}, personScope: true,
			missing: apicode.NotFound, seed: question("Which way does the v1 decline take?")},
		{route: "PUT /api/v2/asks/{id}/state declined", method: http.MethodPut, path: "/api/v2/asks/{id}/state",
			body: map[string]any{"state": "declined", "reason": decline}, refusedBody: map[string]any{"state": "declined", "reason": 7},
			missing: apicode.AskNotFound, seed: question("Which way does the v2 decline take?")},
	}
	type seededRow struct{ id, ifMatch string }
	rows := make([]seededRow, len(writes))
	for index, write := range writes {
		rows[index].id, rows[index].ifMatch = write.seed(t)
	}
	rig.makePrivate(t)

	personal := mintPersonalToken(t, rig.handler, unlistedPerson, "the unlisted person's token", nil).Token
	scoped := rig.namingTokenOf(unlistedPerson)
	// The broker's registered-session delegation of the private project, as capabilityTwins'
	// delegated class is built, acting for the unlisted person: its subject is the session it
	// proves, and its act the Legion daemon of the one project it names.
	const delegatedToken = "the unlisted person's delegated token of the private project"
	delegated := personScopedTokenAnswer(rig.caller.jkt)
	delegated.Person, delegated.Subject, delegated.Scope = unlistedPerson, brokerTestSession, ""
	delegated.ProjectScope, delegated.Projects = ciphertoken.ProjectScopeDelegated, []string{privateTestProject}
	delegated.Act = &oauthwire.Actor{Subject: ciphertoken.LegionDaemonSessionPrefix + privateTestProject}
	rig.broker.Says(delegatedToken, delegated)
	callers := []unreadableRowCaller{
		{name: "the unlisted person at a browser", request: func(t *testing.T, method, path string, body any) *http.Request {
			return withPerson(brokerRequest(t, method, path, body, "", ""), unlistedPerson)
		}},
		{name: "the unlisted person's personal token", namesSession: true, request: func(t *testing.T, method, path string, body any) *http.Request {
			return brokerRequest(t, method, path, body, "Bearer "+personal, "")
		}},
		{name: "the unlisted person's broker token naming the private project", scoped: true, request: func(t *testing.T, method, path string, body any) *http.Request {
			return rig.caller.presenting(t, method, path, scoped, body)
		}},
		{name: "the unlisted person's delegated token of the private project", delegated: true, request: func(t *testing.T, method, path string, body any) *http.Request {
			return rig.caller.presenting(t, method, path, delegatedToken, body)
		}},
	}
	owner := unreadableRowCaller{name: "the owner at a browser", request: func(t *testing.T, method, path string, body any) *http.Request {
		return withPerson(brokerRequest(t, method, path, body, "", ""), brokerTestPerson)
	}}
	// send is caller's request of write with body, nil for none, to the row id.
	send := func(t *testing.T, caller unreadableRowCaller, write unreadableRowWrite, body map[string]any, id, ifMatch string) *httptest.ResponseRecorder {
		t.Helper()
		// An untyped nil, so a write that takes no body sends none rather than JSON null.
		var sent any
		if body != nil {
			named := maps.Clone(body)
			if write.namesSession && caller.namesSession {
				named["actor"] = map[string]any{"kind": "session", "id": unreadableRowSession}
			}
			sent = named
		}
		request := caller.request(t, write.method, strings.Replace(write.path, "{id}", id, 1), sent)
		if ifMatch != "" {
			request.Header.Set("If-Match", ifMatch)
		}
		return rig.serve(request)
	}

	missing := uuid.NewString()
	for index, write := range writes {
		row := rows[index]
		t.Run(write.route, func(t *testing.T) {
			// pair sends caller's request of write with body to the id no row holds and to the
			// row, and fails t unless the first answers missingAnswer and the second the same.
			pair := func(caller unreadableRowCaller, what string, body map[string]any) {
				absent := send(t, caller, write, body, missing, row.ifMatch)
				hidden := send(t, caller, write, body, row.id, row.ifMatch)
				status, code, message := write.missingAnswer(caller)
				if got, said := unreadableRowRefusal(absent); absent.Code != status || got != code || (message != "" && said != message) {
					t.Errorf("%s, %s, for an id no row holds: %d %s, want %d %s %q",
						caller.name, what, absent.Code, strings.TrimSpace(absent.Body.String()), status, code, message)
				}
				if want := strings.ReplaceAll(absent.Body.String(), missing, row.id); hidden.Code != absent.Code || hidden.Body.String() != want {
					t.Errorf("%s, %s: the row %s of a project the caller may not read answers %d %s, and an id no row holds %d %s, want one answer",
						caller.name, what, row.id, hidden.Code, strings.TrimSpace(hidden.Body.String()), absent.Code, strings.TrimSpace(absent.Body.String()))
				}
			}
			refused, err := json.Marshal(write.refusedBody)
			if err != nil {
				t.Fatalf("encode the refused body: %v", err)
			}
			for _, caller := range callers {
				pair(caller, "a valid request", write.body)
				if caller.scoped || caller.delegated {
					pair(caller, "the body "+string(refused)+", which the body's decoder refuses", write.refusedBody)
				}
			}
			read := send(t, owner, write, write.body, row.id, row.ifMatch)
			if status, code, _ := write.missingAnswer(owner); read.Code == status {
				if got, _ := unreadableRowRefusal(read); got == code {
					t.Errorf("%s, who reads the row %s: %d %s, the answer for an id no row holds",
						owner.name, row.id, read.Code, strings.TrimSpace(read.Body.String()))
				}
			}
		})
	}
}
