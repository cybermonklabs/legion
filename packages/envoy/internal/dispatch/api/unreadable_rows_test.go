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
	"github.com/sjawhar/envoy/internal/contracts"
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
	// bodyPersonScope is whether the /api/v2 authority gate holds the value the body sends to the
	// person scope (routeDecl.Authorities: askAskedOfAuthority, askAnsweredAuthority,
	// askDeclinedAuthority), after the project gate and the decoder and before the handler.
	bodyPersonScope bool
	// delegation is whether the delegation admits a delegated token to the route
	// (routeDecl.Delegation, delegationAdmits).
	delegation bool
	// approveOnly is whether the approve list admits an approve-only token to the request: an
	// approval request's answer (routeDecl.ApproveOnly and ApproveState, approveList).
	approveOnly bool
	// podDecision is whether the route refuses a person's pod's token its person's decision before
	// it reads the row: the /api/v1 answer, decline and hand-on, whose workers start with
	// personPodDecisionRefusal (recordAnswer, recordDecline, handAskOn).
	podDecision bool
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
	case caller.personPod && write.podDecision:
		// recordAnswer, recordDecline and handAskOn refuse a person's pod's token its person's
		// decision before they read the ask (personPodDecisionRefusal).
		return http.StatusForbidden, write.codeName(apicode.PersonPodToken), ""
	case caller.scopeless && (write.personScope || write.bodyPersonScope):
		// A credential that holds no scope is refused a route held to the person scope by the
		// route's scope gate (gateRouteScopes, routeScopeRefusal), and a body value held to it by
		// the authority gate (gateV2Authorities, authorityRefusal), whatever row the path names.
		return http.StatusForbidden, write.codeName(apicode.OAuthScopeRequired), ""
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
	// personPod is whether the credential is a person's pod's token, which acts for its person but
	// makes none of the person's decisions.
	personPod bool
	// namesSession is whether the credential proves no session and holds the person scope, so it
	// names its session in actor on a route that resolves its writer through requireActor.
	namesSession bool
	// scopeless is whether the credential holds no scope and acts as no person: the deployment's
	// shared agent token and a service-account token. It names its session in actor on every
	// write, as an agent's credential of no person does (requireActor, correctionActor).
	scopeless bool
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
// being no full member and not on the list, may not read it. The sixth is the same member by a
// broker token that names the private project, another project than its rows' public one: both
// its answers are the gate's 403 PROJECT_SCOPE naming that project. Each request is one the route
// takes for a row its caller may write, a valid body, the session named in actor where a personal
// token must name one and an If-Match naming the comment body's ETag. Each row, a comment, a
// suggestion, a resolved comment, a message, a check result, a result on a public issue recorded
// against another issue's check, a question and an approval request, is seeded by the route that
// makes it, as the private project's owner, one row for each write in each project, before the
// private project turns private: the first four callers write to the private project's rows, and
// the restricted member's two tokens to the public project's. Each request names its row by its
// whole id, never a prefix, which the prefix layer would resolve on a read already limited to what
// the caller reads.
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
// Beside the routes' cases stand these. A hidden row already in a state a reader is refused a
// write for, an ask resolved or answered already, and so no longer open, and a result retracted
// already, answers the unlisted person at a browser and by a personal token as an id no row holds
// too, since the row's read comes before every rule over its state; so does a request a reader
// would be refused for its body or the row's state (a blank reason or body, a thread opened when
// it is open, a resolve of a suggestion accepted already), and an answer of a question answered
// already by the unlisted person's approve-only token and by its personal token without the
// approve scope; and so does a keyed write the unlisted person made while it read the project,
// repeated under its key once it reads it no longer, which the key does not replay. A result is
// read by whoever reads its check's project, so a result recorded on a private issue against a
// public issue's check is retracted by the unlisted person, at a browser and by a personal token,
// on both versions. A session that neither recorded a result nor holds its issue's claim, over the
// shared agent token, which lists no project, is refused the retraction of a result it reads, 403
// RETRACTION_FORBIDDEN, and is answered that of a result it may not read (one recorded on a public
// issue against the private project's check, or one of the private project retracted already) as
// one of a result that does not exist. The owner's approve-only token reads as its person: it
// answers the private project's approval request on both versions, with no Idempotency-Key and
// under one, and is refused its resolve, on both, as it is an id no row holds. Every other
// credential is held to its own read (access.Resolve): the owner's box sign-in, the owner's pod's
// token and the owner's personal token list no project, so they write the private project's rows
// as an id no row holds, and the owner's pod's token that lists the project reads its rows. A row
// of no project, a direct message and a comment and an ask on an agent's conversation file, is
// read by whom its conversation's rule admits (access.MessageClause, access.ItemOwnerClause): the
// unlisted person, the owner at a browser, a party of the direct message and each row's author are
// refused it, and each row's session reads it by its own token. That rule is not a party's
// membership: a third full member reads the rows of a session that wrote in the public project
// alone and that a person who sees no private project proved, and a party is refused a direct
// message to a session whose person sees the private project that the party does not.
//
// The shared agent token and a service-account token of the bare issuer, which act as no person
// and list no project, read the public projects alone: each comment, message and ask write of the
// private project answers them as an id no row holds. A token that names a result's own public
// project and not its check's private project is refused its retraction 403 PROJECT_SCOPE, as an
// id no row holds is, also for a body the decoder refuses. A short id names only rows the caller
// reads: one that a readable row and a row of no project hidden from the unlisted person share
// answers as the readable row's whole id, and one only the hidden row carries as one no row
// carries.
func TestAWriteToARowOfAProjectItsCallerMayNotReadAnswersAsAnIDNoRowHolds(t *testing.T) {
	t.Parallel()
	// newPrivateProjectRig's rig on a verifier that serves the delegated token too, as Dispatch's
	// does (serveDelegationForTest), and with a stand-in Envoy listener for which matrixRecipient is
	// live, so a person's direct message to that session is sent as Dispatch sends one
	// (createAgentMessage). It verifies the service-account tokens of one bare issuer, as
	// capability_matrix_test.go's service-token class is built, and lists no project repository
	// reader, so such a token is served on every route (servesServiceToken).
	issuer := newServiceTokenIssuer(t)
	rig := &privateProjectRig{brokerTokenRig: newBrokerTokenRigOn(t, testServerOptions{envoyURL: matrixMessagesListener(t, nil).URL, oidc: issuer.verifier(t)}, serveDelegationForTest),
		caller: newBrokerCaller(t)}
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
			body: map[string]any{"asked_of": brokerTestPerson}, refusedBody: map[string]any{"asked_of": 7}, personScope: true, podDecision: true,
			missing: apicode.NotFound, seed: question("Which way does the v1 hand-on take?")},
		{route: "PATCH /api/v2/asks/{id} asked_of", method: http.MethodPatch, path: "/api/v2/asks/{id}",
			body: map[string]any{"asked_of": brokerTestPerson}, refusedBody: map[string]any{"asked_of": 7}, bodyPersonScope: true,
			missing: apicode.AskNotFound, seed: question("Which way does the v2 hand-on take?")},
		// recordAnswer (ask_transitions.go): the answer, and PUT /api/v2/asks/{id}/state answered.
		{route: "POST /api/v1/asks/{id}/answer", method: http.MethodPost, path: "/api/v1/asks/{id}/answer",
			body:        map[string]any{"selected": []string{"Yes"}, "expected_edited_at": nil},
			refusedBody: map[string]any{"selected": "Yes", "expected_edited_at": nil}, personScope: true, approveOnly: true, podDecision: true,
			missing: apicode.NotFound, seed: question("Which way does the v1 answer take?")},
		{route: "PUT /api/v2/asks/{id}/state answered", method: http.MethodPut, path: "/api/v2/asks/{id}/state",
			body:        map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil},
			refusedBody: map[string]any{"state": "answered", "selected": "Yes", "expected_edited_at": nil}, approveOnly: true, bodyPersonScope: true,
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
			body: map[string]any{"note": decline}, refusedBody: map[string]any{"note": 7}, personScope: true, podDecision: true,
			missing: apicode.NotFound, seed: question("Which way does the v1 decline take?")},
		{route: "PUT /api/v2/asks/{id}/state declined", method: http.MethodPut, path: "/api/v2/asks/{id}/state",
			body: map[string]any{"state": "declined", "reason": decline}, refusedBody: map[string]any{"state": "declined", "reason": 7}, bodyPersonScope: true,
			missing: apicode.AskNotFound, seed: question("Which way does the v2 decline take?")},
	}
	// seededRow is a row's id and the If-Match a request of it carries.
	type seededRow struct{ id, ifMatch string }
	// rows is each write's row in the private project's place and in the public project's, and a
	// row of a private place of its own for the pod's token that lists the private project, whose
	// writes are taken and so change the row they write.
	podPlace := place(privateTestProject)
	rows := make([]struct{ private, public, pod seededRow }, len(writes))
	for index, write := range writes {
		rows[index].private.id, rows[index].private.ifMatch = write.seed(t, private)
		rows[index].public.id, rows[index].public.ifMatch = write.seed(t, public)
		rows[index].pod.id, rows[index].pod.ifMatch = write.seed(t, podPlace)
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

	// The private project's rows with a request a reader of the row would be refused for its body or
	// its state, which the read of the row comes before: a blank reason or body, a thread opened when
	// it is open already, and a resolve of a suggestion accepted already.
	blank := func(write unreadableRowWrite, member string) unreadableRowWrite {
		write.body = maps.Clone(write.body)
		write.body[member] = "   "
		return write
	}
	acceptedSuggestion := func(word string) func(*testing.T, unreadableRowPlace) (string, string) {
		return func(t *testing.T, place unreadableRowPlace) (string, string) {
			id, _ := suggestion(word)(t, place)
			requireTaken(t, "accept the suggestion "+id, rig.asPerson(t, http.MethodPost, "/api/v1/comments/"+id+"/accept", map[string]any{}), http.StatusOK)
			return id, ""
		}
	}
	orderWrites := []unreadableRowWrite{
		blank(as("PUT /api/v2/results/{id}/state retracted", "with a blank reason", result(false)), "reason"),
		blank(as("PATCH /api/v1/comments/{id}", "with a blank body", comment("A remark the v1 blank edit names.")), "body"),
		blank(as("PATCH /api/v2/comments/{id}", "with a blank body", comment("A remark the v2 blank edit names.")), "body"),
		blank(as("PATCH /api/v1/messages/{id}", "with a blank body", message("A note the v1 blank edit names.")), "body"),
		blank(as("PATCH /api/v2/messages/{id}", "with a blank body", message("A note the v2 blank edit names.")), "body"),
		as("PUT /api/v2/comments/{id}/state open", "of a thread open already", comment("A remark open already.")),
		as("PUT /api/v2/comments/{id}/state resolved", "of a suggestion accepted already", acceptedSuggestion("charlie")),
	}
	orderRows := make([]seededRow, len(orderWrites))
	for index, write := range orderWrites {
		orderRows[index].id, orderRows[index].ifMatch = write.seed(t, private)
	}
	// The private project's questions answered already, which an approve-only token answers no
	// approval request of and a personal token without the approve scope answers too.
	answeredWrites := []unreadableRowWrite{
		as("POST /api/v1/asks/{id}/answer", "of a question answered already", answeredAsk("Which way, answered before the v1 answers of no reader?")),
		as("PUT /api/v2/asks/{id}/state answered", "of a question answered already", answeredAsk("Which way, answered before the v2 answers of no reader?")),
	}
	answeredRows := make([]seededRow, len(answeredWrites))
	for index, write := range answeredWrites {
		answeredRows[index].id, answeredRows[index].ifMatch = write.seed(t, private)
	}

	// The keyed writes the unlisted person makes at a browser while the private project is still
	// public, each taken and kept under its key: an edit of a comment it wrote, a resolve and a
	// reopen, on both versions.
	unlistedComment := func(body string) func(*testing.T, unreadableRowPlace) (string, string) {
		return func(t *testing.T, place unreadableRowPlace) (string, string) {
			created := rig.serve(withPerson(brokerRequest(t, http.MethodPost, "/api/v1/issues/"+place.threads+"/comments", map[string]any{"body": body}, "", ""), unlistedPerson))
			requireTaken(t, "the unlisted person's comment", created, http.StatusCreated)
			return decodeBody[model.Comment](t, created).ID, ""
		}
	}
	const repeated = "repeated under its key once its caller no longer reads it"
	keyedWrites := []unreadableRowWrite{
		as("PATCH /api/v1/comments/{id}", repeated, unlistedComment("A remark the unlisted person edits under a key through /api/v1.")),
		as("PATCH /api/v2/comments/{id}", repeated, unlistedComment("A remark the unlisted person edits under a key through /api/v2.")),
		as("POST /api/v1/comments/{id}/resolve", repeated, comment("A remark resolved under a key through /api/v1.")),
		as("PUT /api/v2/comments/{id}/state resolved", repeated, comment("A remark resolved under a key through /api/v2.")),
		as("POST /api/v1/comments/{id}/reopen", repeated, resolvedComment("A remark reopened under a key through /api/v1.")),
		as("PUT /api/v2/comments/{id}/state open", repeated, resolvedComment("A remark reopened under a key through /api/v2.")),
	}
	keyedRows := make([]seededRow, len(keyedWrites))
	keys := make([]string, len(keyedWrites))
	for index, write := range keyedWrites {
		keyedRows[index].id, keyedRows[index].ifMatch = write.seed(t, private)
		keys[index] = uuid.NewString()
		first := withPerson(brokerRequest(t, write.method, strings.Replace(write.path, "{id}", keyedRows[index].id, 1), write.body, "", ""), unlistedPerson)
		first.Header.Set(contracts.IdempotencyKeyHeader, keys[index])
		requireTaken(t, write.route+": the first request, while its caller reads the project", rig.serve(first), http.StatusOK)
	}
	// The private project's approval requests, which its owner's approve-only token answers under
	// an Idempotency-Key.
	keyedApproveWrites := []unreadableRowWrite{
		approved(as("POST /api/v1/asks/{id}/answer", "of an approval request, approved under a key", approvalRequest("The v1 keyed approve-only answer's approval request"))),
		approved(as("PUT /api/v2/asks/{id}/state answered", "of an approval request, approved under a key", approvalRequest("The v2 keyed approve-only answer's approval request"))),
	}
	keyedApproveRows := make([]seededRow, len(keyedApproveWrites))
	for index, write := range keyedApproveWrites {
		keyedApproveRows[index].id, keyedApproveRows[index].ifMatch = write.seed(t, private)
	}
	// Results of the public project, which the deployment's shared agent token reads, retracted
	// through it for a session that neither recorded them nor holds their issue's claim.
	const otherSession = "of a readable result, by a session that neither recorded it nor holds its claim"
	sharedWrites := []unreadableRowWrite{
		as("POST /api/v1/results/{id}/retract", otherSession, result(false)),
		as("PUT /api/v2/results/{id}/state retracted", otherSession, result(false)),
	}
	sharedRows := make([]seededRow, len(sharedWrites))
	for index, write := range sharedWrites {
		sharedRows[index].id, sharedRows[index].ifMatch = write.seed(t, public)
	}
	// Results the shared agent token may not read, since it lists no project: one recorded on a
	// public issue against the private project's check, and one of the private project retracted
	// already, each retracted for the same session.
	const (
		onPublicIssue     = "recorded on a public issue against the private project's check, by a session that neither recorded it nor holds its claim"
		retractedOfHidden = "of the private project, retracted already, by a session that neither recorded it nor holds its claim"
	)
	var sharedHiddenWrites []unreadableRowWrite
	for _, route := range []string{"POST /api/v1/results/{id}/retract", "PUT /api/v2/results/{id}/state retracted"} {
		sharedHiddenWrites = append(sharedHiddenWrites, as(route, onPublicIssue, result(true)), as(route, retractedOfHidden, retractedResult))
	}
	sharedHiddenRows := make([]seededRow, len(sharedHiddenWrites))
	for index, write := range sharedHiddenWrites {
		sharedHiddenRows[index].id, sharedHiddenRows[index].ifMatch = write.seed(t, private)
	}

	// Rows of no project: a direct message the owner sends matrixRecipient, whose node names its two
	// parties, the owner and that session (graphstore.ThreadParties); a direct message as an older
	// build wrote one, with no node and so with no parties; and a comment and an ask, each the
	// owner's, on a file of an agent's conversation, whose one party is that conversation's session.
	// No route writes a comment or an ask on such a file (ARTIFACT_AGENT_OWNED), so each is written
	// as an older build left it, the ask with its opening event.
	directMessage := func(t *testing.T, _ unreadableRowPlace) (string, string) {
		sent := rig.asPerson(t, http.MethodPost, "/api/v1/agents/"+matrixRecipient+"/messages", map[string]any{"body": "A direct message to the session.", "delivery": "btw"})
		requireTaken(t, "the owner's direct message", sent, http.StatusCreated)
		return decodeBody[struct {
			ID string `json:"id"`
		}](t, sent).ID, ""
	}
	ownerAuthor := `{"kind":"user","id":"` + brokerTestPerson + `"}`
	partylessMessage := func(t *testing.T, _ unreadableRowPlace) (string, string) {
		id := uuid.NewString()
		seedExec(t, rig.database, "a direct message with no node", `insert into messages (id, issue_key, author, body, target) values ($1::uuid, $2, $3::jsonb, $4, $5)`,
			id, nil, ownerAuthor, "A direct message an older build wrote.", "session:"+matrixRecipient)
		return id, ""
	}
	// fileOf stores a file of the conversation of session, as artifact_no_project_test.go does, and
	// answers its id.
	fileOf := func(session string) string {
		var file string
		if err := rig.database.Pool.QueryRow(t.Context(), `
			insert into artifacts (session_id, slug, name, kind, created_by)
			values ($1, 'notes-png', 'notes.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
			returning id::text
		`, session).Scan(&file); err != nil {
			t.Fatalf("store a file of %s's conversation: %v", session, err)
		}
		seedExec(t, rig.database, "the file's version", `insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
			values ($1, 1, '\x89504e47'::bytea, 'image/png', 4, repeat('0', 64), jsonb_build_array(jsonb_build_object('kind', 'session', 'id', $2::text)))`, file, session)
		return file
	}
	// writeFileComment and writeFileAsk write the owner's comment and ask of id on file, the ask with
	// its opening event; commentOn and askOn seed each under an id of its own.
	writeFileComment := func(t *testing.T, file, id string) {
		seedExec(t, rig.database, "a comment on a conversation's file", `insert into comments (id, artifact_id, author, body) values ($1::uuid, $2::uuid, $3::jsonb, $4)`,
			id, file, ownerAuthor, "A remark on the conversation's file.")
	}
	writeFileAsk := func(t *testing.T, file, id string) {
		seedExec(t, rig.database, "an ask on a conversation's file", `insert into asks (id, artifact_id, author, question, options) values ($1::uuid, $2::uuid, $3::jsonb, $4, $5::jsonb)`,
			id, file, ownerAuthor, "Which way, on the conversation's file?", `[{"label":"Yes"},{"label":"No"}]`)
		seedExec(t, rig.database, "the ask's opening event", `insert into events (artifact_id, seq, type, actor, payload, notify)
			values ($1::uuid, (select coalesce(max(seq), 0) + 1 from events where artifact_id = $1::uuid), 'ask.opened', $2::jsonb, jsonb_build_object('id', $3::text), false)`,
			file, ownerAuthor, id)
	}
	commentOn := func(file string) func(*testing.T, unreadableRowPlace) (string, string) {
		return func(t *testing.T, _ unreadableRowPlace) (string, string) {
			id := uuid.NewString()
			writeFileComment(t, file, id)
			return id, ""
		}
	}
	commentBodyOn := func(file string) func(*testing.T, unreadableRowPlace) (string, string) {
		return func(t *testing.T, place unreadableRowPlace) (string, string) {
			id, _ := commentOn(file)(t, place)
			_, etag := commentBodyRead(t, rig.handler, id)
			return id, etag
		}
	}
	askOn := func(file string) func(*testing.T, unreadableRowPlace) (string, string) {
		return func(t *testing.T, _ unreadableRowPlace) (string, string) {
			id := uuid.NewString()
			writeFileAsk(t, file, id)
			return id, ""
		}
	}
	const conversation = "session-c0de00000000f11e"
	file := fileOf(conversation)
	fileComment, fileCommentBody, fileAsk := commentOn(file), commentBodyOn(file), askOn(file)
	const (
		betweenParties = "of a direct message between the owner and a session"
		noParties      = "of a direct message with no parties"
		onFile         = "on an agent's conversation file"
	)
	var noProjectWrites []unreadableRowWrite
	for _, route := range []string{"PATCH /api/v1/messages/{id}", "DELETE /api/v1/messages/{id}", "PATCH /api/v2/messages/{id}", "DELETE /api/v2/messages/{id}"} {
		noProjectWrites = append(noProjectWrites, as(route, betweenParties, directMessage), as(route, noParties, partylessMessage))
	}
	for _, route := range []string{
		"PATCH /api/v1/comments/{id}", "DELETE /api/v1/comments/{id}", "POST /api/v1/comments/{id}/resolve", "POST /api/v1/comments/{id}/accept",
		"POST /api/v1/comments/{id}/reject", "POST /api/v1/comments/{id}/reopen", "PATCH /api/v2/comments/{id}", "DELETE /api/v2/comments/{id}",
		"PUT /api/v2/comments/{id}/state resolved", "PUT /api/v2/comments/{id}/state accepted", "PUT /api/v2/comments/{id}/state rejected",
		"PUT /api/v2/comments/{id}/state open",
	} {
		noProjectWrites = append(noProjectWrites, as(route, "of a comment "+onFile, fileComment))
	}
	noProjectWrites = append(noProjectWrites, as("PUT /api/v2/comments/{id}/body", "of a comment "+onFile, fileCommentBody))
	for _, route := range []string{
		"PATCH /api/v1/asks/{id}", "POST /api/v1/asks/{id}/answer", "POST /api/v1/asks/{id}/resolve", "POST /api/v1/asks/{id}/decline",
		"PUT /api/v1/asks/{id}/asked-of", "PATCH /api/v2/asks/{id} question", "PATCH /api/v2/asks/{id} asked_of",
		"PUT /api/v2/asks/{id}/state answered", "PUT /api/v2/asks/{id}/state resolved", "PUT /api/v2/asks/{id}/state retracted",
		"PUT /api/v2/asks/{id}/state declined",
	} {
		noProjectWrites = append(noProjectWrites, as(route, "of an ask "+onFile, fileAsk))
	}
	noProjectRows := make([]seededRow, len(noProjectWrites))
	for index, write := range noProjectWrites {
		noProjectRows[index].id, noProjectRows[index].ifMatch = write.seed(t, private)
	}
	// One row of each kind with parties for the control, a caller the conversation rule admits.
	controlWrites := []unreadableRowWrite{
		as("PATCH /api/v1/messages/{id}", betweenParties+", by the session", directMessage),
		as("PATCH /api/v1/comments/{id}", "of a comment "+onFile+", by the conversation's session", fileComment),
		as("PATCH /api/v1/asks/{id}", "of an ask "+onFile+", by the conversation's session", fileAsk),
	}
	controlRows := make([]seededRow, len(controlWrites))
	for index, write := range controlWrites {
		controlRows[index].id, controlRows[index].ifMatch = write.seed(t, private)
	}

	// Rows of no project whose sessions access's own test of the rule seeds
	// (access_test.go, TestTheClausesOverTheSeededCallers): a filled deployment, a session that
	// wrote in the public project alone and that the unlisted person proved, who sees no private
	// project (ses_pub there), and a session that wrote there alone and that the owner proved, who
	// sees the private project (ses_pub_carol there). Every open viewer reads the first's
	// conversations; the second's reach only the viewers that see the private project too, so the
	// unlisted person, its party here, is refused it.
	const sesPub, sesPubOwner = "ses_pub_unlisted", "ses_pub_owner"
	seedExec(t, rig.database, "the filled session pairs", `insert into session_projects_filled default values on conflict do nothing`)
	seedExec(t, rig.database, "the sessions' pairs", `insert into session_projects (session_id, project_key) values ($1, $3), ($2, $3)`,
		sesPub, sesPubOwner, brokerTestProject)
	seedExec(t, rig.database, "the sessions' ties", `insert into session_owners (session_id, login) values ($1, $3), ($2, $4)`,
		sesPub, sesPubOwner, unlistedPerson, brokerTestPerson)
	seedMember(t, rig.database, rig.deps, listedPerson, "full", "")
	// writePartiedMessage writes the direct message of id by author to the last of parties, whose
	// node names parties, as access's test states a conversation's parties; partiedMessage seeds one
	// under an id of its own.
	writePartiedMessage := func(t *testing.T, id, author string, parties ...string) {
		actor := `{"kind":"user","id":"` + author + `"}`
		seedExec(t, rig.database, "a direct message", `insert into messages (id, issue_key, author, body, target) values ($1::uuid, $2, $3::jsonb, $4, $5)`,
			id, nil, actor, "A direct message between a person and a session.", parties[len(parties)-1])
		seedExec(t, rig.database, "the direct message's node", `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, parties)
			values ('message', $1, 'message', 'project', 'live', now(), $2::jsonb, 0, $3::text[])`, id, actor, parties)
	}
	partiedMessage := func(author string, parties ...string) func(*testing.T, unreadableRowPlace) (string, string) {
		return func(t *testing.T, _ unreadableRowPlace) (string, string) {
			id := uuid.NewString()
			writePartiedMessage(t, id, author, parties...)
			return id, ""
		}
	}
	// The admitted non-party: rows whose parties are the restricted member and sesPub ("PartyClause
	// bob and ses_pub"), and a comment and an ask on a file of sesPub's conversation, which carol, a
	// third person, reads as an open viewer.
	const ofAdmitted = "whose conversation every open viewer reads"
	admittedMessage := partiedMessage(unreadableRowRestricted, "person:"+unreadableRowRestricted, "session:"+sesPub)
	admittedFile := fileOf(sesPub)
	var admittedWrites []unreadableRowWrite
	for _, route := range []string{"PATCH /api/v1/messages/{id}", "DELETE /api/v1/messages/{id}", "PATCH /api/v2/messages/{id}", "DELETE /api/v2/messages/{id}"} {
		admittedWrites = append(admittedWrites, as(route, "of a direct message "+ofAdmitted, admittedMessage))
	}
	for _, route := range []string{
		"PATCH /api/v1/comments/{id}", "DELETE /api/v1/comments/{id}", "POST /api/v1/comments/{id}/resolve", "POST /api/v1/comments/{id}/accept",
		"POST /api/v1/comments/{id}/reject", "POST /api/v1/comments/{id}/reopen", "PATCH /api/v2/comments/{id}", "DELETE /api/v2/comments/{id}",
		"PUT /api/v2/comments/{id}/state resolved", "PUT /api/v2/comments/{id}/state accepted", "PUT /api/v2/comments/{id}/state rejected",
		"PUT /api/v2/comments/{id}/state open",
	} {
		admittedWrites = append(admittedWrites, as(route, "of a comment on a file "+ofAdmitted, commentOn(admittedFile)))
	}
	admittedWrites = append(admittedWrites, as("PUT /api/v2/comments/{id}/body", "of a comment on a file "+ofAdmitted, commentBodyOn(admittedFile)))
	for _, route := range []string{
		"PATCH /api/v1/asks/{id}", "POST /api/v1/asks/{id}/answer", "POST /api/v1/asks/{id}/resolve", "POST /api/v1/asks/{id}/decline",
		"PUT /api/v1/asks/{id}/asked-of", "PATCH /api/v2/asks/{id} question", "PATCH /api/v2/asks/{id} asked_of",
		"PUT /api/v2/asks/{id}/state answered", "PUT /api/v2/asks/{id}/state resolved", "PUT /api/v2/asks/{id}/state retracted",
		"PUT /api/v2/asks/{id}/state declined",
	} {
		admittedWrites = append(admittedWrites, as(route, "of an ask on a file "+ofAdmitted, askOn(admittedFile)))
	}
	admittedRows := make([]seededRow, len(admittedWrites))
	for index, write := range admittedWrites {
		admittedRows[index].id, admittedRows[index].ifMatch = write.seed(t, private)
	}
	// The refused party: direct messages by the unlisted person to sesPubOwner, whose parties are
	// those two ("PartyClause alice and ses_pub_carol"), and one more for the owner's control.
	const ofRefusedParty = "of a direct message whose person party may not read its session"
	refusedPartyMessage := partiedMessage(unlistedPerson, "person:"+unlistedPerson, "session:"+sesPubOwner)
	var refusedPartyWrites []unreadableRowWrite
	for _, route := range []string{"PATCH /api/v1/messages/{id}", "DELETE /api/v1/messages/{id}", "PATCH /api/v2/messages/{id}", "DELETE /api/v2/messages/{id}"} {
		refusedPartyWrites = append(refusedPartyWrites, as(route, ofRefusedParty, refusedPartyMessage))
	}
	refusedPartyRows := make([]seededRow, len(refusedPartyWrites))
	for index, write := range refusedPartyWrites {
		refusedPartyRows[index].id, refusedPartyRows[index].ifMatch = write.seed(t, private)
	}
	refusedPartyControl := as("PATCH /api/v1/messages/{id}", ofRefusedParty+", by the owner, who sees the private project", refusedPartyMessage)
	var refusedPartyControlRow seededRow
	refusedPartyControlRow.id, refusedPartyControlRow.ifMatch = refusedPartyControl.seed(t, private)

	// Short ids. For each kind, a row the unlisted person reads, written by its route in the public
	// project, and a row of no project that the conversation rule does not admit the unlisted person
	// to, written as an older build left it under a chosen id (chosenID) that starts with the
	// readable row's first eight characters: the shortest short id the prefix layer resolves
	// (mentions.IsIDPrefix), which so names both rows by construction. The hidden message is the
	// owner's to the conversation's session, whose node names the two; the hidden comment and ask
	// are on the conversation's file. The readable message and comment are the owner's, so the
	// unlisted person's edit of either is refused for its author, and the readable ask is resolved,
	// so its reword is refused for its state: neither request changes the row it names.
	type shortIDRows struct{ readable, hidden string }
	shortRows := func(seed func(*testing.T, unreadableRowPlace) (string, string), hide func(t *testing.T, id string)) shortIDRows {
		readable, _ := seed(t, public)
		rows := shortIDRows{readable: readable, hidden: chosenID(readable[:8], 1)}
		hide(t, rows.hidden)
		return rows
	}
	shortMessage := shortRows(message("A note a short id names."), func(t *testing.T, id string) {
		writePartiedMessage(t, id, brokerTestPerson, "person:"+brokerTestPerson, "session:"+conversation)
	})
	shortComment := shortRows(comment("A remark a short id names."), func(t *testing.T, id string) { writeFileComment(t, file, id) })
	shortAsk := shortRows(resolvedAsk("Which way, named by a short id?"), func(t *testing.T, id string) { writeFileAsk(t, file, id) })
	shortWrites := []struct {
		write unreadableRowWrite
		rows  shortIDRows
	}{
		{as("PATCH /api/v1/messages/{id}", "named by a short id", nil), shortMessage},
		{as("PATCH /api/v2/messages/{id}", "named by a short id", nil), shortMessage},
		{as("PATCH /api/v1/comments/{id}", "named by a short id", nil), shortComment},
		{as("PATCH /api/v2/comments/{id}", "named by a short id", nil), shortComment},
		{as("PATCH /api/v1/asks/{id}", "named by a short id", nil), shortAsk},
		{as("PATCH /api/v2/asks/{id} question", "named by a short id", nil), shortAsk},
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
	// The restricted member's broker token that names the private project (namingTokenOf): a project
	// other than the public project whose rows it writes, which its access list does not name.
	restrictedPrivate := rig.namingTokenOf(unreadableRowRestricted)
	// The owner's box sign-in (signInApproveAnswer) and the owner's pod's token, whose lists name no
	// project, and the owner's pod's token that lists the private project: each a person-scope
	// broker token whose read is its own list's (access.Resolve), not its person's.
	const boxToken, podToken, listingPodToken = "the owner's box sign-in", "the owner's pod's token", "the owner's pod's token listing the private project"
	rig.broker.Says(boxToken, signInApproveAnswer(rig.caller.jkt))
	pod := personScopedTokenAnswer(rig.caller.jkt)
	pod.PersonPod = true
	rig.broker.Says(podToken, pod)
	listingPod := pod
	listingPod.Projects = []string{privateTestProject}
	rig.broker.Says(listingPodToken, listingPod)
	ownerPersonal := mintPersonalToken(t, rig.handler, brokerTestPerson, "the owner's personal token", nil).Token
	presenting := func(token string) func(*testing.T, string, string, any) *http.Request {
		return func(t *testing.T, method, path string, body any) *http.Request {
			return rig.caller.presenting(t, method, path, token, body)
		}
	}
	bearer := func(token string) func(*testing.T, string, string, any) *http.Request {
		return func(t *testing.T, method, path string, body any) *http.Request {
			return brokerRequest(t, method, path, body, "Bearer "+token, "")
		}
	}
	browser := unreadableRowCaller{name: "the unlisted person at a browser", request: func(t *testing.T, method, path string, body any) *http.Request {
		return withPerson(brokerRequest(t, method, path, body, "", ""), unlistedPerson)
	}}
	personalToken := unreadableRowCaller{name: "the unlisted person's personal token", namesSession: true, request: bearer(personal)}
	owner := unreadableRowCaller{name: "the owner at a browser", request: func(t *testing.T, method, path string, body any) *http.Request {
		return withPerson(brokerRequest(t, method, path, body, "", ""), brokerTestPerson)
	}}
	// A full member at a browser who is no party of the admitted rows and no person of their
	// session, and who may not read the private project either.
	thirdPerson := unreadableRowCaller{name: "a third full member at a browser", request: func(t *testing.T, method, path string, body any) *http.Request {
		return withPerson(brokerRequest(t, method, path, body, "", ""), listedPerson)
	}}
	// The private project's hidden callers come before the ones whose rows are the public
	// project's, and the owner's credentials whose read is not their person's come last.
	callers := []unreadableRowCaller{
		browser,
		personalToken,
		{name: "the unlisted person's broker token naming the private project", names: privateTestProject, request: presenting(scoped)},
		{name: "the unlisted person's delegated token of the private project", names: privateTestProject, delegated: true, request: presenting(delegatedToken)},
		{name: "the restricted member's broker token naming the public project", names: brokerTestProject, public: true, request: presenting(restricted)},
		{name: "the restricted member's broker token naming the private project, another than its rows' public one", names: privateTestProject, public: true, request: presenting(restrictedPrivate)},
		{name: boxToken, request: presenting(boxToken)},
		{name: podToken, personPod: true, request: presenting(podToken)},
		{name: "the owner's personal token, which lists no project", namesSession: true, request: bearer(ownerPersonal)},
	}
	fullMember := unreadableRowCaller{name: "the unlisted person's broker token naming the public project, a full member's", names: brokerTestProject, request: presenting(full)}
	listingPodCaller := unreadableRowCaller{name: listingPodToken, personPod: true, request: presenting(listingPodToken)}
	// The owner's approve-only token, the broker's proxy for the person's approvals, which reads as
	// its person, and the unlisted person's, which reads as the unlisted person.
	const approveToken, unlistedApproveToken = "the owner's approve-only token", "the unlisted person's approve-only token"
	rig.broker.Says(approveToken, approveOnlyAnswer(rig.caller.jkt))
	approveOnly := unreadableRowCaller{name: approveToken, approveOnly: true, request: presenting(approveToken)}
	unlistedApprove := approveOnlyAnswer(rig.caller.jkt)
	unlistedApprove.Person = unlistedPerson
	rig.broker.Says(unlistedApproveToken, unlistedApprove)
	// The unlisted person's personal token that holds the person scope alone, without approve.
	personOnly := mintPersonalToken(t, rig.handler, unlistedPerson, "the unlisted person's token without approve", []string{model.ScopePerson}).Token
	// The deployment's shared agent token, which names its session in actor (unreadableRowSession):
	// a session that neither recorded a result nor holds its issue's claim.
	sharedAgent := unreadableRowCaller{name: "the shared agent token, naming another session", namesSession: true, scopeless: true, request: bearer("agent-token")}
	// A service-account token of the bare issuer, the service-token class's (credentialClasses),
	// which names its session in actor too.
	serviceAgent := unreadableRowCaller{name: "a service-account token of the bare issuer, naming another session", namesSession: true, scopeless: true,
		request: bearer(issuer.mint(t, serviceTokenAudience))}
	// The sessions of the rows of no project, each by a broker token of its own that proves it.
	sessionToken := func(session string) unreadableRowCaller {
		answer := personScopedTokenAnswer(rig.caller.jkt)
		answer.Session = session
		token := "the broker token of session " + session
		rig.broker.Says(token, answer)
		return unreadableRowCaller{name: token, request: presenting(token)}
	}
	controlCallers := []unreadableRowCaller{sessionToken(matrixRecipient), sessionToken(conversation), sessionToken(conversation)}

	// sendWith is caller's request of write with body, nil for none, to the row id, carrying header.
	sendWith := func(t *testing.T, caller unreadableRowCaller, write unreadableRowWrite, body map[string]any, id string, header http.Header) *httptest.ResponseRecorder {
		t.Helper()
		// An untyped nil, so a write that takes no body sends none rather than JSON null. A
		// credential of no person names its session in actor on every write, so it sends a body
		// that names it alone where the write takes none.
		var sent any
		if body == nil && caller.scopeless {
			body = map[string]any{}
		}
		if body != nil {
			named := maps.Clone(body)
			if write.namesSession && caller.namesSession || caller.scopeless {
				named["actor"] = map[string]any{"kind": "session", "id": unreadableRowSession}
			}
			sent = named
		}
		request := caller.request(t, write.method, strings.Replace(write.path, "{id}", id, 1), sent)
		for name, values := range header {
			request.Header[name] = values
		}
		return rig.serve(request)
	}
	// send is sendWith carrying the If-Match ifMatch names, where it names one.
	send := func(t *testing.T, caller unreadableRowCaller, write unreadableRowWrite, body map[string]any, id, ifMatch string) *httptest.ResponseRecorder {
		t.Helper()
		header := http.Header{}
		if ifMatch != "" {
			header.Set("If-Match", ifMatch)
		}
		return sendWith(t, caller, write, body, id, header)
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
	// takenAnswer fails t unless got, reader's valid request of write to row, answers status, the
	// write taken, rather than the answer for an id no row holds.
	takenAnswer := func(t *testing.T, reader unreadableRowCaller, write unreadableRowWrite, row seededRow, got *httptest.ResponseRecorder, status int) {
		t.Helper()
		missingStatus, missingCode, _ := write.missingAnswer(reader)
		if code, _ := unreadableRowRefusal(got); got.Code == missingStatus && code == missingCode {
			t.Errorf("%s, who reads the row %s: %d %s, the answer for an id no row holds", reader.name, row.id, got.Code, strings.TrimSpace(got.Body.String()))
		} else if got.Code != status {
			t.Errorf("%s, who reads the row %s: %d %s, want %d, the write taken", reader.name, row.id, got.Code, strings.TrimSpace(got.Body.String()), status)
		}
	}
	taken := func(t *testing.T, reader unreadableRowCaller, write unreadableRowWrite, row seededRow, status int) {
		t.Helper()
		takenAnswer(t, reader, write, row, send(t, reader, write, write.body, row.id, row.ifMatch), status)
	}

	missing := uuid.NewString()
	// answers fails t unless hidden, caller's request of write to row, answers what absent, the same
	// request of the id no row holds, answers, once the missing id is read as the row's in absent's
	// body, and, where code is not "", unless absent answers status and code, and message where it
	// is not "". It answers hidden.
	answers := func(t *testing.T, caller unreadableRowCaller, write unreadableRowWrite, what string, row seededRow, absent, hidden *httptest.ResponseRecorder,
		status int, code, message string) *httptest.ResponseRecorder {
		t.Helper()
		if got, said := unreadableRowRefusal(absent); code != "" && (absent.Code != status || got != code || (message != "" && said != message)) {
			t.Errorf("%s, %s, for an id no row holds: %d %s, want %d %s %q",
				caller.name, what, absent.Code, strings.TrimSpace(absent.Body.String()), status, code, message)
		}
		if want := strings.ReplaceAll(absent.Body.String(), missing, row.id); hidden.Code != absent.Code || hidden.Body.String() != want {
			t.Errorf("%s, %s: the row %s the caller may not read answers %d %s, and an id no row holds %d %s, want one answer",
				caller.name, what, row.id, hidden.Code, strings.TrimSpace(hidden.Body.String()), absent.Code, strings.TrimSpace(absent.Body.String()))
		}
		return hidden
	}
	// pair sends caller's request of write with body to the id no row holds and to row, and fails t
	// unless the first answers missingAnswer and the second the same. It answers the second.
	pair := func(t *testing.T, caller unreadableRowCaller, write unreadableRowWrite, what string, body map[string]any, row seededRow) *httptest.ResponseRecorder {
		t.Helper()
		status, code, message := write.missingAnswer(caller)
		return answers(t, caller, write, what, row, send(t, caller, write, body, missing, row.ifMatch), send(t, caller, write, body, row.id, row.ifMatch),
			status, code, message)
	}
	// orderPair is pair holding the two answers to one another alone: the id no row holds answers
	// the route's own refusal of the body or its not-found, whichever the route reads first.
	orderPair := func(t *testing.T, caller unreadableRowCaller, write unreadableRowWrite, row seededRow) {
		t.Helper()
		answers(t, caller, write, "a request refused its body or its state", row,
			send(t, caller, write, write.body, missing, row.ifMatch), send(t, caller, write, write.body, row.id, row.ifMatch), 0, "", "")
	}
	// keyed is header carrying key as the request's Idempotency-Key.
	keyed := func(key string) http.Header {
		header := http.Header{}
		header.Set(contracts.IdempotencyKeyHeader, key)
		return header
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
			// The pod's token that lists the private project reads its row (access.Resolve), on every
			// route but the three that refuse a pod's token its person's decision whatever the row.
			if !write.podDecision {
				notMissing(t, listingPodCaller, write, rows[index].pod)
			}
		})
	}
	// The shared agent token and a service-account token of the bare issuer act as no person and
	// list no project, so each reads the public projects alone (access.Resolve, VisibleProjectsSQL):
	// a write of a private project's comment, message or ask answers each as the same write of an id
	// no row holds.
	for index, write := range writes {
		if write.missing == apicode.ResultNotFound {
			continue
		}
		t.Run(write.route, func(t *testing.T) {
			for _, caller := range []unreadableRowCaller{sharedAgent, serviceAgent} {
				pair(t, caller, write, "a valid request", write.body, rows[index].private)
			}
		})
	}
	// A token that names a result's own public project and not its check's private project is
	// refused the retraction by the project gate, whose second project is the check's
	// (secondProjectResolverFor), as for an id no row holds, also for a body the decoder refuses.
	for index, write := range writes {
		if write.missing != apicode.ResultNotFound || !strings.HasSuffix(write.route, ", recorded on the public child against its parent's check") {
			continue
		}
		t.Run(write.route, func(t *testing.T) {
			refused, err := json.Marshal(write.refusedBody)
			if err != nil {
				t.Fatalf("encode the refused body: %v", err)
			}
			pair(t, fullMember, write, "a valid request", write.body, rows[index].private)
			pair(t, fullMember, write, "the body "+string(refused)+", which the body's decoder refuses", write.refusedBody, rows[index].private)
		})
	}
	// A short id names, among the rows of its kind, only those the caller's read admits
	// (resolveIDPrefixes, refs.Viewer.Conversations on a route that sets routeRow.HidesRow). The
	// eight-character one that both rows carry names the readable row alone, so it answers as that
	// row's whole id does, and never with the hidden row's id; one that only the hidden row carries
	// answers as a short id of the same length that no row carries, the same but for the short id:
	// the route's version's not-found.
	const absentPrefix = "0bad1d00"
	for _, each := range shortWrites {
		write, rows := each.write, each.rows
		t.Run(write.route, func(t *testing.T) {
			both, hiddenOnly := rows.readable[:8], rows.hidden[:25]
			absent := absentPrefix + hiddenOnly[len(absentPrefix):]
			for _, caller := range []unreadableRowCaller{browser, personalToken} {
				status, code, _ := write.missingAnswer(caller)
				short := send(t, caller, write, write.body, both, "")
				whole := send(t, caller, write, write.body, rows.readable, "")
				if short.Code != whole.Code || short.Body.String() != whole.Body.String() {
					t.Errorf("%s, by the short id %s that the readable row %s and the hidden row %s share: %d %s, and by the readable row's whole id %d %s, want one answer",
						caller.name, both, rows.readable, rows.hidden, short.Code, strings.TrimSpace(short.Body.String()), whole.Code, strings.TrimSpace(whole.Body.String()))
				}
				if got, _ := unreadableRowRefusal(short); short.Code == status && got == code {
					t.Errorf("%s, by the short id %s that the readable row %s carries: %d %s, the answer for an id no row holds",
						caller.name, both, rows.readable, short.Code, strings.TrimSpace(short.Body.String()))
				}
				hidden := send(t, caller, write, write.body, hiddenOnly, "")
				none := send(t, caller, write, write.body, absent, "")
				if got, _ := unreadableRowRefusal(none); none.Code != status || got != code {
					t.Errorf("%s, by the short id %s that no row carries: %d %s, want %d %s",
						caller.name, absent, none.Code, strings.TrimSpace(none.Body.String()), status, code)
				}
				if want := strings.ReplaceAll(none.Body.String(), absent, hiddenOnly); hidden.Code != none.Code || hidden.Body.String() != want {
					t.Errorf("%s, by the short id %s that only the hidden row %s carries: %d %s, and by the short id %s that no row carries %d %s, want one answer",
						caller.name, hiddenOnly, rows.hidden, hidden.Code, strings.TrimSpace(hidden.Body.String()), absent, none.Code, strings.TrimSpace(none.Body.String()))
				}
				for _, answer := range []*httptest.ResponseRecorder{short, hidden} {
					if strings.Contains(answer.Body.String(), rows.hidden) {
						t.Errorf("%s: an answer to a short id names the hidden row's id %s: %s", caller.name, rows.hidden, strings.TrimSpace(answer.Body.String()))
					}
				}
			}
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

	// The row's read comes before each rule over the request's body and the row's state, so a hidden
	// row answers as an id no row holds does for the same request.
	for index, write := range orderWrites {
		t.Run(write.route, func(t *testing.T) {
			for _, caller := range []unreadableRowCaller{browser, personalToken} {
				orderPair(t, caller, write, orderRows[index])
			}
		})
	}
	// An answer of a question answered already, which the unlisted person's approve-only token is
	// refused as no approval request and its personal token without approve would be held to
	// another's answer: the read of the row comes before both, and before the no-op rule.
	for index, write := range answeredWrites {
		t.Run(write.route, func(t *testing.T) {
			for _, caller := range []unreadableRowCaller{
				{name: unlistedApproveToken, approveOnly: true, request: presenting(unlistedApproveToken)},
				{name: "the unlisted person's personal token without approve", namesSession: true, request: bearer(personOnly)},
			} {
				pair(t, caller, write, "a request of no Idempotency-Key", write.body, answeredRows[index])
			}
		})
	}
	// A write its caller made and the key kept while it read the project, repeated under the same
	// key once it reads it no longer: the read comes before the key's answer is replayed, so the
	// repeat answers as the same request of an id no row holds, under a key of its own.
	for index, write := range keyedWrites {
		t.Run(write.route, func(t *testing.T) {
			status, code, message := write.missingAnswer(browser)
			answers(t, browser, write, "the request repeated under its key", keyedRows[index],
				sendWith(t, browser, write, write.body, missing, keyed(uuid.NewString())),
				sendWith(t, browser, write, write.body, keyedRows[index].id, keyed(keys[index])), status, code, message)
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
	// A session that neither recorded a result nor holds its issue's claim is refused the
	// retraction of a result it reads, 403 RETRACTION_FORBIDDEN on both versions: not holding the
	// result does not hide it (refuseRetractionBy).
	for index, write := range sharedWrites {
		t.Run(write.route, func(t *testing.T) {
			row := sharedRows[index]
			refused := send(t, sharedAgent, write, write.body, row.id, row.ifMatch)
			want := write.codeName(apicode.RetractionForbidden)
			if code, _ := unreadableRowRefusal(refused); refused.Code != http.StatusForbidden || code != want {
				t.Errorf("%s, of the result %s it reads: %d %s, want 403 %s", sharedAgent.name, row.id, refused.Code, strings.TrimSpace(refused.Body.String()), want)
			}
		})
	}
	// The same token is answered the retraction of a result it may not read as one of a result
	// that does not exist, 404 RESULT_NOT_FOUND, the same status, code and body.
	for index, write := range sharedHiddenWrites {
		t.Run(write.route, func(t *testing.T) {
			pair(t, sharedAgent, write, "a valid request", write.body, sharedHiddenRows[index])
		})
	}

	// The owner's approve-only token reads as its person, who reads the private project: it
	// answers the project's approval request, 200 on both versions, with no Idempotency-Key and
	// under one, and an id no row holds is answered the route's not-found. It may resolve none, on
	// either version, so both its requests answer the approve list's 403 APPROVE_ONLY_TOKEN.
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
	for index, write := range keyedApproveWrites {
		t.Run(write.route+", by "+approveToken, func(t *testing.T) {
			row := keyedApproveRows[index]
			takenAnswer(t, approveOnly, write, row, sendWith(t, approveOnly, write, write.body, row.id, keyed(uuid.NewString())), http.StatusOK)
		})
	}

	// A row of no project is read by whom its conversation's rule admits (access.MessageClause,
	// access.ItemOwnerClause), over the read access.Resolve gives each credential. Neither of these
	// rows' sessions has written in a project (a session_projects pair) or has a listener record
	// that lists projects, and while a project is private such a session passes no viewer but its
	// own (access.SessionClause), so the rule refuses the unlisted person, the owner at a browser, a
	// party of the direct message and the author of every row, and admits each row's session by its
	// own token. The direct message that names no parties passes no viewer but the server's. The
	// refused caller is answered as an id no row holds, a body that names no author.
	for index, write := range noProjectWrites {
		t.Run(write.route, func(t *testing.T) {
			for _, caller := range []unreadableRowCaller{browser, personalToken, owner} {
				hidden := pair(t, caller, write, "a valid request", write.body, noProjectRows[index])
				if strings.Contains(hidden.Body.String(), brokerTestPerson) {
					t.Errorf("%s: the row %s's answer names its author %s: %s", caller.name, noProjectRows[index].id, brokerTestPerson, strings.TrimSpace(hidden.Body.String()))
				}
			}
		})
	}
	for index, write := range controlWrites {
		t.Run(write.route, func(t *testing.T) {
			notMissing(t, controlCallers[index], write, controlRows[index])
		})
	}
	// The rule is not a party's membership. A row whose session wrote in the public project alone
	// and was proved by the unlisted person alone, who sees no private project, is read by a third
	// full member who is none of its parties: an open viewer (access.PartyClause's open arm) that
	// both session rules admit (access.SessionClause, access.SessionContentClause).
	for index, write := range admittedWrites {
		t.Run(write.route, func(t *testing.T) {
			notMissing(t, thirdPerson, write, admittedRows[index])
		})
	}
	// And a party, the author too, is hidden a row whose session party the session content rule
	// refuses it: the unlisted person's direct message to a session the owner proved, whose person
	// sees the private project that the unlisted person does not. The owner, who sees it, is not.
	for index, write := range refusedPartyWrites {
		t.Run(write.route, func(t *testing.T) {
			for _, caller := range []unreadableRowCaller{browser, personalToken} {
				hidden := pair(t, caller, write, "a valid request", write.body, refusedPartyRows[index])
				for _, party := range []string{unlistedPerson, sesPubOwner} {
					if strings.Contains(hidden.Body.String(), party) {
						t.Errorf("%s: the row %s's answer names its party %s: %s", caller.name, refusedPartyRows[index].id, party, strings.TrimSpace(hidden.Body.String()))
					}
				}
			}
		})
	}
	t.Run(refusedPartyControl.route, func(t *testing.T) {
		notMissing(t, owner, refusedPartyControl, refusedPartyControlRow)
	})
}
