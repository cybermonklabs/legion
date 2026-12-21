// unreadable_rows_test.go holds every write route that shares a worker with a /api/v2 route, on
// both versions, to one rule: a caller who may not read a row's project learns nothing of the row.
// The same valid request, sent for an id no row holds and for a row of a private project its
// caller may not read, each named by its whole id, answers the same status, code and body. The
// rig, the callers and the seeding helpers are private_project_writes_test.go's,
// private_project_document_credentials_test.go's and project_scope_test.go's.
package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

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
	// namesSession is whether the route resolves its writer through requireActor, so a bearer that
	// proves no session names one in actor.
	namesSession bool
	// personScope is whether the route's declaration holds it to the person scope
	// (routeDecl.OAuthScopes).
	personScope bool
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

// missingAnswer is the status and code write answers for an id no row holds, to the
// project-scoped token where scoped is true and to a credential that names no project where it is
// false, the code named as write's version names it.
func (write unreadableRowWrite) missingAnswer(scoped bool) (int, string) {
	status, code := http.StatusNotFound, write.missing
	switch {
	case scoped && write.personScope:
		// gateRouteScopes runs before withinProjectScope (server.go, routeLayers), and a broker
		// token that names one project holds no person scope (brokerTokenActor), so the route's
		// person scope refuses the token before the project check can.
		status, code = http.StatusForbidden, apicode.OAuthScopeRequired
	case scoped:
		status, code = http.StatusForbidden, apicode.ProjectScope
	}
	if write.v1() {
		return status, code.V1Name()
	}
	return status, code.Name()
}

// unreadableRowCaller is one credential a request carries.
type unreadableRowCaller struct {
	name string
	// scoped is whether the credential names one project, which withinProjectScope holds it to.
	scoped bool
	// namesSession is whether the credential proves no session and holds the person scope, so it
	// names its session in actor on a route that resolves its writer through requireActor.
	namesSession bool
	request      func(t *testing.T, method, path string, body any) *http.Request
}

// unreadableRowCode is the code a refusal's body names, and "" for a body that names none.
func unreadableRowCode(response *httptest.ResponseRecorder) string {
	var refusal struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(response.Body.Bytes(), &refusal)
	return refusal.Code
}

// TestAWriteToARowOfAProjectItsCallerMayNotReadAnswersAsAnIDNoRowHolds: each write route that
// shares a worker with a /api/v2 route, and each /api/v2 route that shares it, answers a caller who
// may not read a row's project for that row exactly as it answers the same request for an id no
// row holds. The callers are the unlisted person, a full member whom the private project's access
// list does not name: at a browser, by a personal token, which names no project, and by a broker
// token that names the private project, which withinProjectScope lets through to the handler since
// its list covers the project, and whose person still may not read it. Each request is one the
// route takes for a row its caller may write, a valid body, the session named in actor where a
// personal token must name one and an If-Match naming the comment body's ETag. Each row, a comment,
// a suggestion, a resolved comment, a message, a check result, a result on a public issue whose
// check is a private issue's, a question and an approval request, is seeded by the route that makes
// it, as the project's owner, one row for each write, before the project turns private. Each
// request names its row by its whole id, never a prefix, which the prefix layer would resolve on a
// read already limited to what the caller reads.
//
// The id no row holds answers the version's own not-found to a credential that names no project:
// 404 NOT_FOUND on /api/v1 (404 RESULT_NOT_FOUND for a result), never a code only /api/v2 declares,
// and on /api/v2 the object's own (COMMENT_NOT_FOUND, MESSAGE_NOT_FOUND, ASK_NOT_FOUND,
// RESULT_NOT_FOUND). It answers the project-scoped token 403 PROJECT_SCOPE, but for POST
// /api/v1/asks/{id}/answer, /decline and PUT /api/v1/asks/{id}/asked-of, whose person scope
// refuses that token first, 403 OAUTH_SCOPE_REQUIRED (missingAnswer). The row answers the same
// status and body. The one part of a body read apart is the id itself, which a /api/v2 not-found
// names ("no comment has the id <id>"): the missing id is read as the row's in that answer before
// the two are compared. The same request by the project's owner at a browser, who reads the row, is
// not answered as missing.
func TestAWriteToARowOfAProjectItsCallerMayNotReadAnswersAsAnIDNoRowHolds(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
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
			body: map[string]any{"body": edited}, missing: apicode.NotFound, seed: comment("A remark the v1 edit names.")},
		{route: "PATCH /api/v2/comments/{id}", method: http.MethodPatch, path: "/api/v2/comments/{id}",
			body: map[string]any{"body": edited}, missing: apicode.CommentNotFound, seed: comment("A remark the v2 edit names.")},
		{route: "PUT /api/v2/comments/{id}/body", method: http.MethodPut, path: "/api/v2/comments/{id}/body",
			body: map[string]any{"body": edited}, missing: apicode.CommentNotFound, seed: commentBody("A remark the body's replacement names.")},
		// deleteCommentAs (comment_delete.go).
		{route: "DELETE /api/v1/comments/{id}", method: http.MethodDelete, path: "/api/v1/comments/{id}",
			missing: apicode.NotFound, seed: comment("A remark the v1 delete names.")},
		{route: "DELETE /api/v2/comments/{id}", method: http.MethodDelete, path: "/api/v2/comments/{id}",
			missing: apicode.CommentNotFound, seed: comment("A remark the v2 delete names.")},
		// commentActionAs (comment_actions.go): the resolve, the accept and the reject, and PUT
		// /api/v2/comments/{id}/state resolved, accepted and rejected.
		{route: "POST /api/v1/comments/{id}/resolve", method: http.MethodPost, path: "/api/v1/comments/{id}/resolve",
			body: map[string]any{}, namesSession: true, missing: apicode.NotFound, seed: comment("A remark the v1 resolve names.")},
		{route: "PUT /api/v2/comments/{id}/state resolved", method: http.MethodPut, path: "/api/v2/comments/{id}/state",
			body: map[string]any{"state": "resolved"}, namesSession: true, missing: apicode.CommentNotFound, seed: comment("A remark the v2 resolve names.")},
		{route: "POST /api/v1/comments/{id}/accept", method: http.MethodPost, path: "/api/v1/comments/{id}/accept",
			body: map[string]any{}, missing: apicode.NotFound, seed: suggestion("bravo")},
		{route: "PUT /api/v2/comments/{id}/state accepted", method: http.MethodPut, path: "/api/v2/comments/{id}/state",
			body: map[string]any{"state": "accepted"}, missing: apicode.CommentNotFound, seed: suggestion("delta")},
		{route: "POST /api/v1/comments/{id}/reject", method: http.MethodPost, path: "/api/v1/comments/{id}/reject",
			body: map[string]any{}, missing: apicode.NotFound, seed: suggestion("foxtrot")},
		{route: "PUT /api/v2/comments/{id}/state rejected", method: http.MethodPut, path: "/api/v2/comments/{id}/state",
			body: map[string]any{"state": "rejected"}, missing: apicode.CommentNotFound, seed: suggestion("hotel")},
		// reopenCommentAs (comment_actions.go): the reopen, and PUT /api/v2/comments/{id}/state open.
		{route: "POST /api/v1/comments/{id}/reopen", method: http.MethodPost, path: "/api/v1/comments/{id}/reopen",
			body: map[string]any{}, missing: apicode.NotFound, seed: resolvedComment("A remark the v1 reopen names.")},
		{route: "PUT /api/v2/comments/{id}/state open", method: http.MethodPut, path: "/api/v2/comments/{id}/state",
			body: map[string]any{"state": "open"}, missing: apicode.CommentNotFound, seed: resolvedComment("A remark the v2 reopen names.")},
		// editMessageAs and deleteMessageAs (message_corrections.go).
		{route: "PATCH /api/v1/messages/{id}", method: http.MethodPatch, path: "/api/v1/messages/{id}",
			body: map[string]any{"body": edited}, missing: apicode.NotFound, seed: message("A note the v1 edit names.")},
		{route: "PATCH /api/v2/messages/{id}", method: http.MethodPatch, path: "/api/v2/messages/{id}",
			body: map[string]any{"body": edited}, missing: apicode.MessageNotFound, seed: message("A note the v2 edit names.")},
		{route: "DELETE /api/v1/messages/{id}", method: http.MethodDelete, path: "/api/v1/messages/{id}",
			missing: apicode.NotFound, seed: message("A note the v1 delete names.")},
		{route: "DELETE /api/v2/messages/{id}", method: http.MethodDelete, path: "/api/v2/messages/{id}",
			missing: apicode.MessageNotFound, seed: message("A note the v2 delete names.")},
		// retractCheckResultAs (results_retract.go), for a result of the private project and for a
		// result of the public child whose check is the private issue's.
		{route: "POST /api/v1/results/{id}/retract", method: http.MethodPost, path: "/api/v1/results/{id}/retract",
			body: map[string]any{"reason": retract}, namesSession: true, missing: apicode.ResultNotFound, seed: result(threads)},
		{route: "POST /api/v1/results/{id}/retract, its check the private issue's", method: http.MethodPost, path: "/api/v1/results/{id}/retract",
			body: map[string]any{"reason": retract}, namesSession: true, missing: apicode.ResultNotFound, seed: result(child)},
		{route: "PUT /api/v2/results/{id}/state retracted", method: http.MethodPut, path: "/api/v2/results/{id}/state",
			body: map[string]any{"state": "retracted", "reason": retract}, namesSession: true, missing: apicode.ResultNotFound, seed: result(threads)},
		{route: "PUT /api/v2/results/{id}/state retracted, its check the private issue's", method: http.MethodPut, path: "/api/v2/results/{id}/state",
			body: map[string]any{"state": "retracted", "reason": retract}, namesSession: true, missing: apicode.ResultNotFound, seed: result(child)},
		// rewordAsk (asks.go): PATCH /api/v1/asks/{id} and PATCH /api/v2/asks/{id}'s reword.
		{route: "PATCH /api/v1/asks/{id}", method: http.MethodPatch, path: "/api/v1/asks/{id}",
			body: map[string]any{"question": "Which way, reworded through /api/v1?"}, namesSession: true, missing: apicode.NotFound,
			seed: question("Which way does the v1 reword take?")},
		{route: "PATCH /api/v2/asks/{id} question", method: http.MethodPatch, path: "/api/v2/asks/{id}",
			body: map[string]any{"question": "Which way, reworded through /api/v2?"}, namesSession: true, missing: apicode.AskNotFound,
			seed: question("Which way does the v2 reword take?")},
		// handAskOn (ask_asked_of.go): PUT /api/v1/asks/{id}/asked-of and PATCH /api/v2/asks/{id}'s
		// hand-on, to the owner, who has signed in, as allowedLogin requires before the ask is read.
		{route: "PUT /api/v1/asks/{id}/asked-of", method: http.MethodPut, path: "/api/v1/asks/{id}/asked-of",
			body: map[string]any{"asked_of": brokerTestPerson}, personScope: true, missing: apicode.NotFound,
			seed: question("Which way does the v1 hand-on take?")},
		{route: "PATCH /api/v2/asks/{id} asked_of", method: http.MethodPatch, path: "/api/v2/asks/{id}",
			body: map[string]any{"asked_of": brokerTestPerson}, missing: apicode.AskNotFound,
			seed: question("Which way does the v2 hand-on take?")},
		// recordAnswer (ask_transitions.go): the answer, and PUT /api/v2/asks/{id}/state answered.
		{route: "POST /api/v1/asks/{id}/answer", method: http.MethodPost, path: "/api/v1/asks/{id}/answer",
			body: map[string]any{"selected": []string{"Yes"}, "expected_edited_at": nil}, personScope: true, missing: apicode.NotFound,
			seed: question("Which way does the v1 answer take?")},
		{route: "PUT /api/v2/asks/{id}/state answered", method: http.MethodPut, path: "/api/v2/asks/{id}/state",
			body: map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil}, missing: apicode.AskNotFound,
			seed: question("Which way does the v2 answer take?")},
		// recordResolution (ask_transitions.go): the resolve, and PUT /api/v2/asks/{id}/state
		// resolved and retracted, of an approval request, which only its asking session or a
		// credential holding the person scope closes.
		{route: "POST /api/v1/asks/{id}/resolve", method: http.MethodPost, path: "/api/v1/asks/{id}/resolve",
			body: map[string]any{"kind": "resolved", "reason": reason}, namesSession: true, missing: apicode.NotFound,
			seed: approvalRequest("The v1 resolve's approval request")},
		{route: "PUT /api/v2/asks/{id}/state resolved", method: http.MethodPut, path: "/api/v2/asks/{id}/state",
			body: map[string]any{"state": "resolved", "reason": reason}, namesSession: true, missing: apicode.AskNotFound,
			seed: approvalRequest("The v2 resolve's approval request")},
		{route: "PUT /api/v2/asks/{id}/state retracted", method: http.MethodPut, path: "/api/v2/asks/{id}/state",
			body: map[string]any{"state": "retracted", "reason": reason}, namesSession: true, missing: apicode.AskNotFound,
			seed: approvalRequest("The v2 retraction's approval request")},
		// recordDecline (ask_transitions.go): the decline, and PUT /api/v2/asks/{id}/state declined,
		// of a question, since an approval request is no question to decline.
		{route: "POST /api/v1/asks/{id}/decline", method: http.MethodPost, path: "/api/v1/asks/{id}/decline",
			body: map[string]any{"note": decline}, personScope: true, missing: apicode.NotFound,
			seed: question("Which way does the v1 decline take?")},
		{route: "PUT /api/v2/asks/{id}/state declined", method: http.MethodPut, path: "/api/v2/asks/{id}/state",
			body: map[string]any{"state": "declined", "reason": decline}, missing: apicode.AskNotFound,
			seed: question("Which way does the v2 decline take?")},
	}
	type seededRow struct{ id, ifMatch string }
	rows := make([]seededRow, len(writes))
	for index, write := range writes {
		rows[index].id, rows[index].ifMatch = write.seed(t)
	}
	rig.makePrivate(t)

	personal := mintPersonalToken(t, rig.handler, unlistedPerson, "the unlisted person's token", nil).Token
	scoped := rig.namingTokenOf(unlistedPerson)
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
	}
	owner := unreadableRowCaller{name: "the owner at a browser", request: func(t *testing.T, method, path string, body any) *http.Request {
		return withPerson(brokerRequest(t, method, path, body, "", ""), brokerTestPerson)
	}}
	send := func(t *testing.T, caller unreadableRowCaller, write unreadableRowWrite, id, ifMatch string) *httptest.ResponseRecorder {
		t.Helper()
		// An untyped nil, so a write that takes no body sends none rather than JSON null.
		var body any
		if write.body != nil {
			sent := maps.Clone(write.body)
			if write.namesSession && caller.namesSession {
				sent["actor"] = map[string]any{"kind": "session", "id": unreadableRowSession}
			}
			body = sent
		}
		request := caller.request(t, write.method, strings.Replace(write.path, "{id}", id, 1), body)
		if ifMatch != "" {
			request.Header.Set("If-Match", ifMatch)
		}
		return rig.serve(request)
	}

	missing := uuid.NewString()
	for index, write := range writes {
		row := rows[index]
		t.Run(write.route, func(t *testing.T) {
			for _, caller := range callers {
				absent := send(t, caller, write, missing, row.ifMatch)
				hidden := send(t, caller, write, row.id, row.ifMatch)
				status, code := write.missingAnswer(caller.scoped)
				if got := unreadableRowCode(absent); absent.Code != status || got != code {
					t.Errorf("%s, for an id no row holds: %d %s, want %d %s",
						caller.name, absent.Code, strings.TrimSpace(absent.Body.String()), status, code)
				}
				if want := strings.ReplaceAll(absent.Body.String(), missing, row.id); hidden.Code != absent.Code || hidden.Body.String() != want {
					t.Errorf("%s: the row %s of a project the caller may not read answers %d %s, and an id no row holds %d %s, want one answer",
						caller.name, row.id, hidden.Code, strings.TrimSpace(hidden.Body.String()), absent.Code, strings.TrimSpace(absent.Body.String()))
				}
			}
			read := send(t, owner, write, row.id, row.ifMatch)
			if status, code := write.missingAnswer(false); read.Code == status && unreadableRowCode(read) == code {
				t.Errorf("%s, who reads the row %s: %d %s, the answer for an id no row holds",
					owner.name, row.id, read.Code, strings.TrimSpace(read.Body.String()))
			}
		})
	}
}
