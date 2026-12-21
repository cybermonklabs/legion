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
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// unreadableRowSession is the session the unlisted person's personal token names in actor on a
// route that resolves its writer through requireActor, which takes a bearer that proves no session
// as the session its body names.
const unreadableRowSession = "session-fedcba9876543210"

// unreadableRowRestricted is a restricted member whom no project's access list names, so the
// public project is one they may not read (accessrule.PersonSeesProjectSQL).
const unreadableRowRestricted = "restricted-member@example.com"

// unreadableRowPlace is where a write's row is seeded: threads, an issue of project with a
// Verification document and a spec that holds each suggestion's word, and child, an issue of the
// public project under threads with no Verification document of its own, which so records its
// results against threads' check.
type unreadableRowPlace struct {
	project, threads, child string
}

// unreadableRowWrite is one valid request of one route, with the row it writes to.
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
	// approveOnly is whether the approve list admits an approve-only token to the request: an
	// approval request's answer (routeDecl.ApproveOnly and ApproveState, approveList).
	approveOnly bool
	// missing is the code the route answers a caller whose credential names no project for an id
	// no row holds: its version's own not-found.
	missing apicode.Code
	// seed writes the row in place, as the private project's owner while that project is still
	// public, and answers its id and the If-Match the request carries, empty for none.
	seed func(t *testing.T, place unreadableRowPlace) (id, ifMatch string)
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
		refusal := outsideScopeRefusal(caller.names, true)
		return http.StatusForbidden, write.codeName(refusal.code), refusal.message
	case caller.names != "" && write.personScope:
		// gateRouteScopes runs before withinProjectScope (server.go, routeLayers), and a broker
		// token that names one project holds no person scope (brokerTokenActor), so the route's
		// person scope refuses the token before the project check can.
		return http.StatusForbidden, write.codeName(apicode.OAuthScopeRequired), ""
	case caller.names != "":
		refusal := outsideScopeRefusal(caller.names, false)
		return http.StatusForbidden, write.codeName(refusal.code), refusal.message
	case caller.approveOnly && !write.approveOnly:
		// The approve list admits an approve-only token to an approval request's answer alone:
		// refuseLimitedToken refuses it every other route (limitedTokenRefusal), and on /api/v2
		// gateApproveOnlyStates every other state (approveOnlyStateRefusal), before anything reads
		// the path's row.
		return http.StatusForbidden, write.codeName(apicode.ApproveOnlyToken), ""
	}
	return http.StatusNotFound, write.codeName(write.missing), ""
}

// unreadableRowCaller is one credential a request carries.
type unreadableRowCaller struct {
	name string
	// names is the one project the credential names, which withinProjectScope holds it to: a
	// broker token's of the project scope named, or a delegated token's; "" for a credential that
	// names none.
	names string
	// delegated is whether the credential is a delegated token, which the delegation holds to its
	// text answers.
	delegated bool
	// approveOnly is whether the credential is an approve-only token, which reads as its person and
	// writes an approval request's answer alone.
	approveOnly bool
	// namesSession is whether the credential proves no session and holds the person scope, so it
	// names its session in actor on a route that resolves its writer through requireActor.
	namesSession bool
	// public is whether the rows the caller may not read are the public project's, which a
	// restricted member whom its access list does not name may not read, rather than the private
	// project's.
	public  bool
	request func(t *testing.T, method, path string, body any) *http.Request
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
// row holds. Four callers are the unlisted person, a full member whom the private project's access
// list does not name: at a browser; by a personal token, which names no project; by a broker token
// that names the private project, whose list covers the project while its person still may not
// read it; and by a delegated token of the private project, whose person is the unlisted person
// too. The fifth is a restricted member whom no access list names, by a broker token that names
// the public project: its list covers that project (access.CredentialCovers) while its person,
// being no full member and not on the list, may not read it. Each request is one the route takes
// for a row its caller may write, a valid body, the session named in actor where a personal token
// must name one and an If-Match naming the comment body's ETag. Each row, a comment, a suggestion,
// a resolved comment, a message, a check result, a result on a public issue recorded against
// another issue's check, a question and an approval request, is seeded by the route that makes it,
// as the private project's owner, one row for each write in each project, before the private
// project turns private: the first four callers write to the private project's rows, and the
// restricted member to the public project's. Each request names its row by its whole id, never a
// prefix, which the prefix layer would resolve on a read already limited to what the caller reads.
//
// The id no row holds answers the version's own not-found to a credential that names no project:
// 404 NOT_FOUND on /api/v1 (404 RESULT_NOT_FOUND for a result), never a code only /api/v2 declares,
// and on /api/v2 the object's own (COMMENT_NOT_FOUND, MESSAGE_NOT_FOUND, ASK_NOT_FOUND,
// RESULT_NOT_FOUND). It answers each broker token 403 PROJECT_SCOPE naming the project it names,
// but for POST /api/v1/asks/{id}/answer, /decline and PUT /api/v1/asks/{id}/asked-of, whose person
// scope refuses such a token first, 403 OAUTH_SCOPE_REQUIRED. It answers the delegated token the
// delegation's 403 DELEGATION_ONLY_TOKEN: the write that does not resolve within the delegated
// project on the two routes the delegation admits, the comment's resolve and PUT
// /api/v2/comments/{id}/state, and the route the delegation does not admit on every other
// (missingAnswer). The row answers the same status and body. The one part of a body read apart is
// the id itself, which a /api/v2 not-found names ("no comment has the id <id>"): the missing id is
// read as the row's in that answer before the two are compared.
//
// The project gate refuses a token that names the row's project, and whose person may not read
// it, before the body is decoded, so each of the three tokens also sends each route a body the
// decoder refuses, for the id no row holds and for the row: both answer the gate's refusal, as
// the valid request's pair does. A caller who reads the row is not answered as missing for the
// same valid request: the project's owner at a browser for the private project's rows, and for
// the public project's a full member's broker token that names that project, which reads it as
// every full member reads a public project, or the owner at a browser on the three /api/v1 routes
// whose person scope refuses that token whatever its row.
//
// Three cases stand beside the routes'. A hidden row already in a state a reader is refused a
// write for, an ask resolved or answered already, and so no longer open, and a result retracted
// already, answers the unlisted person at a browser and by a personal token as an id no row holds
// too, since the row's read comes before every rule over its state. A result is read by whoever
// reads its check's project, so a result recorded on a private issue against a public issue's check
// is retracted by the unlisted person, at a browser and by a personal token, on both versions. And
// the owner's approve-only token reads as its person: it answers the private project's approval
// request on both versions, and is refused its resolve, on both, as it is an id no row holds.
func TestAWriteToARowOfAProjectItsCallerMayNotReadAnswersAsAnIDNoRowHolds(t *testing.T) {
	t.Parallel()
	// newPrivateProjectRig's rig on a verifier that serves the delegated token too, as Dispatch's
	// does (serveDelegationForTest).
	rig := &privateProjectRig{brokerTokenRig: newBrokerTokenRigOn(t, testServerOptions{}, serveDelegationForTest), caller: newBrokerCaller(t)}
	for _, project := range []string{brokerTestProject, privateTestProject} {
		requireTaken(t, "create project "+project, rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}), http.StatusCreated)
	}
	seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")
	seedMember(t, rig.database, rig.deps, unreadableRowRestricted, string(model.MemberRestricted), "")

	// Each project's place: its issue that holds the comments, the messages, the questions and the
	// check results, whose spec gives each suggestion a word of its own to replace, and an issue of
	// the public project under it that records against its check, for the private project a
	// retraction's second project.
	place := func(project string) unreadableRowPlace {
		threads := rig.issue(t, project, "Rows a caller who may not read them writes to in "+project,
			map[string]any{"spec": "# Spec\n\nAlpha bravo charlie delta echo foxtrot golf hotel.\n"})
		uploadDocument(t, rig.handler, "/api/v1/issues/"+threads, "verification.md", twoChecks)
		child := rig.issue(t, brokerTestProject, "Records on the check of "+threads, map[string]any{"parent": threads})
		return unreadableRowPlace{project: project, threads: threads, child: child}
	}
	private, public := place(privateTestProject), place(brokerTestProject)

	comment := func(body string) func(*testing.T, unreadableRowPlace) (string, string) {
		return func(t *testing.T, place unreadableRowPlace) (string, string) {
			return seededID(t, rig.brokerTokenRig, "comment", "/api/v1/issues/"+place.threads+"/comments", map[string]any{"body": body}), ""
		}
	}
	suggestion := func(word string) func(*testing.T, unreadableRowPlace) (string, string) {
		return func(t *testing.T, place unreadableRowPlace) (string, string) {
			return seededID(t, rig.brokerTokenRig, "suggestion", "/api/v1/issues/"+place.threads+"/comments", map[string]any{
				"body": "Say " + strings.ToUpper(word) + " instead.", "anchor": map[string]any{"artifact": "spec", "quote": word},
				"suggestion": map[string]string{"replace_with": strings.ToUpper(word)},
			}), ""
		}
	}
	resolvedComment := func(body string) func(*testing.T, unreadableRowPlace) (string, string) {
		return func(t *testing.T, place unreadableRowPlace) (string, string) {
			id, _ := comment(body)(t, place)
			requireTaken(t, "resolve the comment "+id, rig.asPerson(t, http.MethodPost, "/api/v1/comments/"+id+"/resolve", map[string]any{}), http.StatusOK)
			return id, ""
		}
	}
	commentBody := func(body string) func(*testing.T, unreadableRowPlace) (string, string) {
		return func(t *testing.T, place unreadableRowPlace) (string, string) {
			id, _ := comment(body)(t, place)
			_, etag := commentBodyRead(t, rig.handler, id)
			return id, etag
		}
	}
	message := func(body string) func(*testing.T, unreadableRowPlace) (string, string) {
		return func(t *testing.T, place unreadableRowPlace) (string, string) {
			return seededID(t, rig.brokerTokenRig, "message", "/api/v1/issues/"+place.threads+"/messages", map[string]any{"body": body}), ""
		}
	}
	// result records a result against threads' check k1: on threads itself, or on child, the
	// public issue under it.
	result := func(onChild bool) func(*testing.T, unreadableRowPlace) (string, string) {
		return func(t *testing.T, place unreadableRowPlace) (string, string) {
			issue := place.threads
			if onChild {
				issue = place.child
			}
			recorded := recordResultAsSession(t, rig.handler, issue, brokerTestSession, resultBody("k1", "pass", headCommit, nil))
			if recorded.CheckIssueKey != place.threads {
				t.Fatalf("the result %s recorded on %s is on the check of %s, want the check of %s", recorded.ID, issue, recorded.CheckIssueKey, place.threads)
			}
			return recorded.ID, ""
		}
	}
	question := func(words string) func(*testing.T, unreadableRowPlace) (string, string) {
		return func(t *testing.T, place unreadableRowPlace) (string, string) {
			return seededID(t, rig.brokerTokenRig, "question", "/api/v1/issues/"+place.threads+"/asks", map[string]any{
				"question": words, "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
			}), ""
		}
	}
	// An approval request is one to a document, so each opens on a spec of its own.
	approvalRequest := func(title string) func(*testing.T, unreadableRowPlace) (string, string) {
		return func(t *testing.T, place unreadableRowPlace) (string, string) {
			issue := createdIssue(t, "file "+title, rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": place.project, "title": title + " in " + place.project, "spec": "# Spec\n\nA passage to approve.\n", "force": true,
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
		// retractCheckResultAs (results_retract.go), for a result recorded on threads and for one
		// recorded on the public child against threads' check: in the private project's place, a
		// result whose check is of a project other than its own.
		{route: "POST /api/v1/results/{id}/retract", method: http.MethodPost, path: "/api/v1/results/{id}/retract",
			body: map[string]any{"reason": retract}, refusedBody: map[string]any{"reason": 7}, namesSession: true,
			missing: apicode.ResultNotFound, seed: result(false)},
		{route: "POST /api/v1/results/{id}/retract, recorded on the public child against its parent's check", method: http.MethodPost, path: "/api/v1/results/{id}/retract",
			body: map[string]any{"reason": retract}, refusedBody: map[string]any{"reason": 7}, namesSession: true,
			missing: apicode.ResultNotFound, seed: result(true)},
		{route: "PUT /api/v2/results/{id}/state retracted", method: http.MethodPut, path: "/api/v2/results/{id}/state",
			body: map[string]any{"state": "retracted", "reason": retract}, refusedBody: map[string]any{"state": "retracted", "reason": 7}, namesSession: true,
			missing: apicode.ResultNotFound, seed: result(false)},
		{route: "PUT /api/v2/results/{id}/state retracted, recorded on the public child against its parent's check", method: http.MethodPut, path: "/api/v2/results/{id}/state",
			body: map[string]any{"state": "retracted", "reason": retract}, refusedBody: map[string]any{"state": "retracted", "reason": 7}, namesSession: true,
			missing: apicode.ResultNotFound, seed: result(true)},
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
			refusedBody: map[string]any{"selected": "Yes", "expected_edited_at": nil}, personScope: true, approveOnly: true,
			missing: apicode.NotFound, seed: question("Which way does the v1 answer take?")},
		{route: "PUT /api/v2/asks/{id}/state answered", method: http.MethodPut, path: "/api/v2/asks/{id}/state",
			body:        map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil},
			refusedBody: map[string]any{"state": "answered", "selected": "Yes", "expected_edited_at": nil}, approveOnly: true,
			missing: apicode.AskNotFound, seed: question("Which way does the v2 answer take?")},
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
	// seededRow is a row's id and the If-Match a request of it carries.
	type seededRow struct{ id, ifMatch string }
	// rows is each write's row in the private project's place and in the public project's.
	rows := make([]struct{ private, public seededRow }, len(writes))
	for index, write := range writes {
		rows[index].private.id, rows[index].private.ifMatch = write.seed(t, private)
		rows[index].public.id, rows[index].public.ifMatch = write.seed(t, public)
	}

	// as is the write of route above, its row seeded by seed and named for it in the route.
	byRoute := make(map[string]unreadableRowWrite, len(writes))
	for _, write := range writes {
		byRoute[write.route] = write
	}
	as := func(route, row string, seed func(*testing.T, unreadableRowPlace) (string, string)) unreadableRowWrite {
		write, found := byRoute[route]
		if !found {
			t.Fatalf("no write of %s", route)
		}
		write.route, write.seed = route+", "+row, seed
		return write
	}

	// The private project's rows already in a state a reader of them is refused a write for: an ask
	// resolved or answered already by its owner, and so no longer open, and a result its recording
	// session retracted already.
	resolvedAsk := func(words string) func(*testing.T, unreadableRowPlace) (string, string) {
		return func(t *testing.T, place unreadableRowPlace) (string, string) {
			id, _ := question(words)(t, place)
			requireTaken(t, "resolve the ask "+id, rig.asPerson(t, http.MethodPost, "/api/v1/asks/"+id+"/resolve",
				map[string]any{"kind": "resolved", "reason": reason}), http.StatusOK)
			return id, ""
		}
	}
	answeredAsk := func(words string) func(*testing.T, unreadableRowPlace) (string, string) {
		return func(t *testing.T, place unreadableRowPlace) (string, string) {
			id, _ := question(words)(t, place)
			requireTaken(t, "answer the ask "+id, rig.asPerson(t, http.MethodPost, "/api/v1/asks/"+id+"/answer",
				map[string]any{"selected": []string{"Yes"}, "expected_edited_at": nil}), http.StatusOK)
			return id, ""
		}
	}
	retractedResult := func(t *testing.T, place unreadableRowPlace) (string, string) {
		id, _ := result(false)(t, place)
		requireTaken(t, "retract the result "+id, retractAsSession(t, rig.handler, id, brokerTestSession, retract), http.StatusCreated)
		return id, ""
	}
	var storedWrites []unreadableRowWrite
	for _, route := range []string{
		"POST /api/v1/asks/{id}/answer", "POST /api/v1/asks/{id}/resolve", "POST /api/v1/asks/{id}/decline",
		"PUT /api/v2/asks/{id}/state answered", "PUT /api/v2/asks/{id}/state resolved", "PUT /api/v2/asks/{id}/state retracted",
		"PUT /api/v2/asks/{id}/state declined",
	} {
		storedWrites = append(storedWrites,
			as(route, "of an ask resolved already", resolvedAsk("Which way, settled before "+route+"?")),
			as(route, "of an ask answered already", answeredAsk("Which way, answered before "+route+"?")))
	}
	for _, route := range []string{"PATCH /api/v1/asks/{id}", "PATCH /api/v2/asks/{id} question", "PUT /api/v1/asks/{id}/asked-of", "PATCH /api/v2/asks/{id} asked_of"} {
		storedWrites = append(storedWrites, as(route, "of an ask no longer open", resolvedAsk("Which way, closed before "+route+"?")))
	}
	for _, route := range []string{"POST /api/v1/results/{id}/retract", "PUT /api/v2/results/{id}/state retracted"} {
		storedWrites = append(storedWrites, as(route, "of a result retracted already", retractedResult))
	}
	storedRows := make([]seededRow, len(storedWrites))
	for index, write := range storedWrites {
		storedRows[index].id, storedRows[index].ifMatch = write.seed(t, private)
	}

	// A result recorded on an issue of the private project against the check of the public
	// project's threads: the check's project, which decides who reads a result, is the public one.
	// Each caller who reads it retracts a row of its own, on each version.
	reverseChild := rig.issue(t, privateTestProject, "Records on the check of "+public.threads, map[string]any{"parent": public.threads})
	reverseResult := func(t *testing.T, _ unreadableRowPlace) (string, string) {
		recorded := recordResultAsSession(t, rig.handler, reverseChild, brokerTestSession, resultBody("k1", "pass", headCommit, nil))
		if recorded.CheckIssueKey != public.threads {
			t.Fatalf("the result %s recorded on %s is on the check of %s, want the check of %s", recorded.ID, reverseChild, recorded.CheckIssueKey, public.threads)
		}
		return recorded.ID, ""
	}
	const reverse = "recorded on a private issue against a public issue's check"
	reverseWrites := []unreadableRowWrite{
		as("POST /api/v1/results/{id}/retract", reverse, reverseResult),
		as("PUT /api/v2/results/{id}/state retracted", reverse, reverseResult),
	}
	// reverseRows is each reverse write's row for the browser's request and for the personal
	// token's.
	reverseRows := make([][2]seededRow, len(reverseWrites))
	for index, write := range reverseWrites {
		for at := range reverseRows[index] {
			reverseRows[index][at].id, reverseRows[index][at].ifMatch = write.seed(t, private)
		}
	}

	// The private project's approval requests, which its owner's approve-only token answers, and
	// which that token may not resolve on either version.
	approved := func(write unreadableRowWrite) unreadableRowWrite {
		write.body = maps.Clone(write.body)
		write.body["selected"] = []string{docs.ApprovalOptionApprove}
		return write
	}
	approveWrites := []unreadableRowWrite{
		approved(as("POST /api/v1/asks/{id}/answer", "of an approval request, approved", approvalRequest("The v1 approve-only answer's approval request"))),
		approved(as("PUT /api/v2/asks/{id}/state answered", "of an approval request, approved", approvalRequest("The v2 approve-only answer's approval request"))),
		as("POST /api/v1/asks/{id}/resolve", "of an approval request", approvalRequest("The v1 approve-only resolve's approval request")),
		as("PUT /api/v2/asks/{id}/state resolved", "of an approval request", approvalRequest("The v2 approve-only resolve's approval request")),
	}
	approveRows := make([]seededRow, len(approveWrites))
	for index, write := range approveWrites {
		approveRows[index].id, approveRows[index].ifMatch = write.seed(t, private)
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
	// Two broker tokens that name the public project, as liveNamedToken names it: the restricted
	// member's, and a full member's, the unlisted person's, who reads the public project.
	namingPublic := func(token, person string) string {
		answer := liveNamedToken(rig.caller.jkt)
		answer.Person = person
		rig.broker.Says(token, answer)
		return token
	}
	restricted := namingPublic("the restricted member's broker token naming the public project", unreadableRowRestricted)
	full := namingPublic("the unlisted person's broker token naming the public project", unlistedPerson)
	presenting := func(token string) func(*testing.T, string, string, any) *http.Request {
		return func(t *testing.T, method, path string, body any) *http.Request {
			return rig.caller.presenting(t, method, path, token, body)
		}
	}
	browser := unreadableRowCaller{name: "the unlisted person at a browser", request: func(t *testing.T, method, path string, body any) *http.Request {
		return withPerson(brokerRequest(t, method, path, body, "", ""), unlistedPerson)
	}}
	personalToken := unreadableRowCaller{name: "the unlisted person's personal token", namesSession: true, request: func(t *testing.T, method, path string, body any) *http.Request {
		return brokerRequest(t, method, path, body, "Bearer "+personal, "")
	}}
	callers := []unreadableRowCaller{
		browser,
		personalToken,
		{name: "the unlisted person's broker token naming the private project", names: privateTestProject, request: presenting(scoped)},
		{name: "the unlisted person's delegated token of the private project", names: privateTestProject, delegated: true, request: presenting(delegatedToken)},
		{name: "the restricted member's broker token naming the public project", names: brokerTestProject, public: true, request: presenting(restricted)},
	}
	owner := unreadableRowCaller{name: "the owner at a browser", request: func(t *testing.T, method, path string, body any) *http.Request {
		return withPerson(brokerRequest(t, method, path, body, "", ""), brokerTestPerson)
	}}
	fullMember := unreadableRowCaller{name: "the unlisted person's broker token naming the public project, a full member's", names: brokerTestProject, request: presenting(full)}
	// The owner's approve-only token, the broker's proxy for the person's approvals, which reads as
	// its person.
	const approveToken = "the owner's approve-only token"
	rig.broker.Says(approveToken, approveOnlyAnswer(rig.caller.jkt))
	approveOnly := unreadableRowCaller{name: approveToken, approveOnly: true, request: presenting(approveToken)}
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
	// notMissing fails t where reader's request of write to row is answered as reader's request of
	// an id no row holds is, in status and code.
	notMissing := func(t *testing.T, reader unreadableRowCaller, write unreadableRowWrite, row seededRow) {
		t.Helper()
		read := send(t, reader, write, write.body, row.id, row.ifMatch)
		if status, code, _ := write.missingAnswer(reader); read.Code == status {
			if got, _ := unreadableRowRefusal(read); got == code {
				t.Errorf("%s, who reads the row %s: %d %s, the answer for an id no row holds",
					reader.name, row.id, read.Code, strings.TrimSpace(read.Body.String()))
			}
		}
	}
	// taken fails t unless reader's valid request of write to row answers status, the write taken,
	// rather than the answer for an id no row holds.
	taken := func(t *testing.T, reader unreadableRowCaller, write unreadableRowWrite, row seededRow, status int) {
		t.Helper()
		got := send(t, reader, write, write.body, row.id, row.ifMatch)
		missingStatus, missingCode, _ := write.missingAnswer(reader)
		if code, _ := unreadableRowRefusal(got); got.Code == missingStatus && code == missingCode {
			t.Errorf("%s, who reads the row %s: %d %s, the answer for an id no row holds", reader.name, row.id, got.Code, strings.TrimSpace(got.Body.String()))
		} else if got.Code != status {
			t.Errorf("%s, who reads the row %s: %d %s, want %d, the write taken", reader.name, row.id, got.Code, strings.TrimSpace(got.Body.String()), status)
		}
	}

	missing := uuid.NewString()
	// pair sends caller's request of write with body to the id no row holds and to row, and fails t
	// unless the first answers missingAnswer and the second the same.
	pair := func(t *testing.T, caller unreadableRowCaller, write unreadableRowWrite, what string, body map[string]any, row seededRow) {
		t.Helper()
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

	for index, write := range writes {
		t.Run(write.route, func(t *testing.T) {
			refused, err := json.Marshal(write.refusedBody)
			if err != nil {
				t.Fatalf("encode the refused body: %v", err)
			}
			for _, caller := range callers {
				row := rows[index].private
				if caller.public {
					row = rows[index].public
				}
				pair(t, caller, write, "a valid request", write.body, row)
				if caller.names != "" {
					pair(t, caller, write, "the body "+string(refused)+", which the body's decoder refuses", write.refusedBody, row)
				}
			}
			notMissing(t, owner, write, rows[index].private)
			// The full member's token holds no person scope, so on a route that requires it the
			// route's own scope gate answers that token for every row alike (missingAnswer), and the
			// owner at a browser reads the public project's row there instead.
			reader := fullMember
			if write.personScope {
				reader = owner
			}
			notMissing(t, reader, write, rows[index].public)
		})
	}

	// The row's read is decided before every rule over the state it stands in, so a hidden row
	// that a reader would be refused for its state answers as an id no row holds.
	for index, write := range storedWrites {
		t.Run(write.route, func(t *testing.T) {
			for _, caller := range []unreadableRowCaller{browser, personalToken} {
				pair(t, caller, write, "a valid request", write.body, storedRows[index])
			}
		})
	}

	// A result is read by whoever reads its check's project, as loadCheckResults lists a check's
	// results whatever issue recorded them: the unlisted person reads the public project, so each
	// retraction of a result recorded on a private issue against a public issue's check is taken,
	// 201 on /api/v1 and 200 on /api/v2, as a person may retract any result (refuseRetractionBy).
	for index, write := range reverseWrites {
		t.Run(write.route, func(t *testing.T) {
			status := http.StatusOK
			if write.v1() {
				status = http.StatusCreated
			}
			for at, caller := range []unreadableRowCaller{browser, personalToken} {
				taken(t, caller, write, reverseRows[index][at], status)
			}
		})
	}

	// The owner's approve-only token reads as its person, who reads the private project: it
	// answers the project's approval request, 200 on both versions, and an id no row holds is
	// answered the route's not-found. It may resolve none, on either version, so both its requests
	// answer the approve list's 403 APPROVE_ONLY_TOKEN.
	for index, write := range approveWrites {
		t.Run(write.route+", by "+approveToken, func(t *testing.T) {
			if !write.approveOnly {
				pair(t, approveOnly, write, "a valid request", write.body, approveRows[index])
				return
			}
			status, code, _ := write.missingAnswer(approveOnly)
			if absent := send(t, approveOnly, write, write.body, missing, ""); absent.Code != status {
				t.Errorf("%s, for an id no row holds: %d %s, want %d %s", approveToken, absent.Code, strings.TrimSpace(absent.Body.String()), status, code)
			} else if got, _ := unreadableRowRefusal(absent); got != code {
				t.Errorf("%s, for an id no row holds: %d %s, want %d %s", approveToken, absent.Code, strings.TrimSpace(absent.Body.String()), status, code)
			}
			taken(t, approveOnly, write, approveRows[index], http.StatusOK)
		})
	}
}
