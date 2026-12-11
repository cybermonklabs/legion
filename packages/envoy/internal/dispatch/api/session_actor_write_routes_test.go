package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// actorWriteAnswerProbes names real registered writes, not example response values.
// Each invocation owns the objects it changes.
func actorWriteAnswerProbes() map[string]actorWriteAnswerProbe {
	probes := map[string]actorWriteAnswerProbe{}
	add := func(method, route, status string, probe actorWriteAnswerProbe) {
		probes[method+" "+route+" "+status] = func(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
			w.values["actorWriteArtifact"] = ""
			response := probe(t, w, login, site)
			if login == rlsOwner {
				actorWriteExpectStored(t, w, site, response)
			}
			return response
		}
	}
	both := func(method, route, status string, probe actorWriteAnswerProbe) {
		add(method, "/api/v1"+route, status, probe)
		add(method, "/api/v2"+route, status, probe)
	}

	both(http.MethodDelete, "/comments/{id}", "200", actorWriteCommentCorrection)
	both(http.MethodDelete, "/messages/{id}", "200", actorWriteMessageCorrection)
	both(http.MethodDelete, "/issues/{key}/claim", "200", actorWriteClaim)
	both(http.MethodDelete, "/issues/{key}/claim", "409", actorWriteClaimConflict)
	both(http.MethodPatch, "/artifacts/{id}", "200", actorWriteArtifactRename)
	both(http.MethodPatch, "/asks/{id}", "200", actorWriteAskEdit)
	both(http.MethodPatch, "/comments/{id}", "200", actorWriteCommentCorrection)
	both(http.MethodPatch, "/messages/{id}", "200", actorWriteMessageCorrection)
	both(http.MethodPatch, "/issues/{key}", "200", actorWriteIssueEdit)
	both(http.MethodPatch, "/priorities/{id}", "200", actorWritePriorityEdit)
	add(http.MethodPatch, "/api/v1/delivery/session-groups/{id}", "200", actorWriteGroupEdit)
	add(http.MethodPatch, "/api/v2/session-groups/{id}", "200", actorWriteGroupEdit)

	both(http.MethodPost, "/agents/{session_id}/artifacts", "201", actorWriteAgentUpload)
	both(http.MethodPost, "/agents/{session_id}/messages", "201", actorWriteAgentMessage)
	both(http.MethodPost, "/artifacts/{id}/approval-requests", "200", actorWriteApprovalRequest)
	both(http.MethodPost, "/artifacts/{id}/approval-requests", "201", actorWriteApprovalRequest)
	both(http.MethodPost, "/artifacts/{id}/asks", "201", actorWriteAskCreate)
	both(http.MethodPost, "/artifacts/{id}/comments", "201", actorWriteCommentCreate)
	both(http.MethodPost, "/artifacts/{id}/edits", "200", actorWriteDocumentEdit)
	both(http.MethodPost, "/artifacts/{id}/plan-reviews", "201", actorWritePlanReview)
	both(http.MethodPost, "/artifacts/{id}/reviews", "201", actorWriteDocumentReview)
	both(http.MethodPost, "/artifacts/{id}/versions", "201", actorWriteDocumentVersion)
	add(http.MethodPost, "/api/v1/artifacts/{id}/versions/{number}/reviews", "201", actorWriteDocumentReview)
	add(http.MethodPost, "/api/v1/asks/{id}/answer", "200", actorWriteAskState)
	add(http.MethodPost, "/api/v1/asks/{id}/decline", "200", actorWriteAskState)
	add(http.MethodPost, "/api/v1/asks/{id}/resolve", "200", actorWriteAskState)
	both(http.MethodPost, "/broadcasts", "201", actorWriteBroadcast)
	add(http.MethodPost, "/api/v1/comments/{id}/accept", "200", actorWriteSuggestion)
	add(http.MethodPost, "/api/v1/comments/{id}/reject", "200", actorWriteSuggestion)
	add(http.MethodPost, "/api/v1/comments/{id}/reopen", "200", actorWriteCommentState)
	add(http.MethodPost, "/api/v1/comments/{id}/resolve", "200", actorWriteCommentState)
	add(http.MethodPost, "/api/v1/comments/{id}/reply", "200", actorWriteCommentReply)
	add(http.MethodPost, "/api/v1/comments/{id}/reply", "201", actorWriteCommentReply)
	add(http.MethodPost, "/api/v2/comments/{id}/replies", "200", actorWriteCommentReply)
	add(http.MethodPost, "/api/v2/comments/{id}/replies", "201", actorWriteCommentReply)
	add(http.MethodPost, "/api/v1/delivery/session-groups", "201", actorWriteGroupCreate)
	add(http.MethodPost, "/api/v2/session-groups", "201", actorWriteGroupCreate)
	both(http.MethodPost, "/deploys", "200", actorWriteDeploy)
	both(http.MethodPost, "/deploys", "201", actorWriteDeploy)
	add(http.MethodPost, "/api/v1/going/requests", "201", actorWriteGoing)
	add(http.MethodPost, "/api/v2/going-requests", "201", actorWriteGoing)
	both(http.MethodPost, "/issues", "200", actorWriteIssueCreate)
	both(http.MethodPost, "/issues", "201", actorWriteIssueCreate)
	both(http.MethodPost, "/issues/{key}/artifacts", "201", actorWriteDocumentUpload)
	both(http.MethodPost, "/projects/{key}/artifacts", "201", actorWriteDocumentUpload)
	add(http.MethodPost, "/api/v1/issues/{key}/artifacts/{slug}/edits", "200", actorWriteDocumentEdit)
	add(http.MethodPost, "/api/v1/projects/{key}/artifacts/{slug}/edits", "200", actorWriteDocumentEdit)
	add(http.MethodPost, "/api/v1/issues/{key}/artifacts/{slug}/versions", "201", actorWriteDocumentVersion)
	add(http.MethodPost, "/api/v1/projects/{key}/artifacts/{slug}/versions", "201", actorWriteDocumentVersion)
	both(http.MethodPost, "/issues/{key}/asks", "201", actorWriteAskCreate)
	add(http.MethodPost, "/api/v1/issues/{key}/claim", "200", actorWriteClaim)
	add(http.MethodPost, "/api/v1/issues/{key}/claim", "409", actorWriteClaimConflict)
	add(http.MethodPut, "/api/v2/issues/{key}/claim", "200", actorWriteClaim)
	add(http.MethodPut, "/api/v2/issues/{key}/claim", "409", actorWriteClaimConflict)
	both(http.MethodPost, "/issues/{key}/comments", "201", actorWriteCommentCreate)
	add(http.MethodPost, "/api/v1/issues/{key}/handoffs/{phase}", "201", actorWriteHandoff)
	add(http.MethodPost, "/api/v2/issues/{key}/handoffs", "201", actorWriteHandoff)
	both(http.MethodPost, "/issues/{key}/messages", "201", actorWriteMessageCreate)
	both(http.MethodPost, "/issues/{key}/results", "201", actorWriteResult)
	add(http.MethodPost, "/api/v1/issues/{key}/status-change", "200", actorWriteStatus)
	both(http.MethodPost, "/issues/{key}/status-writes", "200", actorWriteMarkedStatus)
	add(http.MethodPost, "/api/v1/issues/{key}/status-change", "403", actorWriteStatusScopeConflict)
	add(http.MethodPost, "/api/v1/issues/{key}/status-change", "409", actorWriteStatusRuleConflict)
	add(http.MethodPatch, "/api/v2/issues/{key}", "400", actorWriteStatusDependencyFailure)
	add(http.MethodPatch, "/api/v2/issues/{key}", "403", actorWriteStatusScopeConflict)
	add(http.MethodPatch, "/api/v2/issues/{key}", "404", actorWriteStatusDependencyFailure)
	add(http.MethodPatch, "/api/v2/issues/{key}", "409", actorWriteStatusRuleConflict)
	add(http.MethodPatch, "/api/v2/issues/{key}", "500", actorWriteStatusDependencyFailure)
	add(http.MethodPatch, "/api/v2/issues/{key}", "503", actorWriteStatusDependencyFailure)
	both(http.MethodPost, "/messages/{id}/deliveries", "201", actorWriteMessageDelivery)
	add(http.MethodPost, "/api/v1/messages/{id}/reply", "200", actorWriteMessageReply)
	add(http.MethodPost, "/api/v1/messages/{id}/reply", "201", actorWriteMessageReply)
	add(http.MethodPost, "/api/v2/messages/{id}/replies", "200", actorWriteMessageReply)
	add(http.MethodPost, "/api/v2/messages/{id}/replies", "201", actorWriteMessageReply)
	both(http.MethodPost, "/priorities", "201", actorWritePriorityCreate)
	add(http.MethodPost, "/api/v1/projects/{key}/architecture-source/sync", "200", actorWriteSourceSync)
	add(http.MethodPost, "/api/v1/projects/{key}/architecture-sources/sync", "200", actorWriteSourceSync)
	add(http.MethodPost, "/api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync", "200", actorWriteSourceSync)
	add(http.MethodPost, "/api/v2/projects/{key}/architecture-syncs", "200", actorWriteSourceSync)
	add(http.MethodPost, "/api/v1/results/{id}/retract", "201", actorWriteResultRetract)
	add(http.MethodPut, "/api/v2/results/{id}/state", "200", actorWriteResultRetract)
	add(http.MethodPut, "/api/v1/asks/{id}/asked-of", "200", actorWriteAskHandOn)
	add(http.MethodPut, "/api/v2/asks/{id}/state", "200", actorWriteAskState)
	add(http.MethodPut, "/api/v2/comments/{id}/state", "200", actorWriteCommentState)
	both(http.MethodPut, "/projects/{key}/architecture-sources/{owner}/{repo}", "200", actorWriteSourceSave)
	add(http.MethodPut, "/api/v1/projects/{key}/spec-sources/{owner}/{repo}", "200", actorWriteSourceSave)
	both(http.MethodPut, "/projects/{key}/legion/daemon", "200", actorWriteDaemon)
	both(http.MethodPut, "/settings/delivery", "200", actorWriteDeliverySettings)
	// The lost-edit refusals register their own stored-row expectation (actorWriteLostEdit),
	// so they are not routed through add: its actorWriteExpectStored reads an /edits answer's
	// version, which a 409 does not have.
	for _, name := range []string{
		http.MethodPost + " /api/v1/artifacts/{id}/edits 409",
		http.MethodPost + " /api/v1/issues/{key}/artifacts/{slug}/edits 409",
		http.MethodPost + " /api/v1/projects/{key}/artifacts/{slug}/edits 409",
		http.MethodPost + " /api/v2/artifacts/{id}/edits 409",
		http.MethodPut + " /api/v2/comments/{id}/state 409",
		http.MethodDelete + " /api/v1/comments/{id} 409",
		http.MethodDelete + " /api/v2/comments/{id} 409",
	} {
		probes[name] = actorWriteLostEdit
	}
	return probes
}

func actorWritePath(t *testing.T, site sessionActorSite, values map[string]string) string {
	t.Helper()
	target := site.route
	for _, name := range patternWildcards(site.route) {
		value, ok := values[name]
		if !ok {
			t.Fatalf("write probe %s %s has no {%s}", site.method, site.route, name)
		}
		target = strings.Replace(target, "{"+name+"}", url.PathEscape(value), 1)
	}
	return target
}

func actorWriteStatusCode(t *testing.T, site sessionActorSite) int {
	t.Helper()
	status, err := strconv.Atoi(site.status)
	if err != nil {
		t.Fatal(err)
	}
	return status
}

func actorWriteSessionBody(body map[string]any) map[string]any {
	body = maps.Clone(body)
	if body == nil {
		body = map[string]any{}
	}
	body["actor"] = claimActorBody(sightHidden, sightHiddenTitle)
	return body
}

func actorWriteAsSession(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite, values map[string]string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return actorWriteCredentialAnswer(t, w, login, site, actorWritePath(t, site, values), actorWriteSessionBody(body))
}

// actorWriteCredentialAnswer also serves the routes whose writer is taken only
// from the credential (deploys and going requests), with no invented body actor.
func actorWriteCredentialAnswer(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	status := actorWriteStatusCode(t, site)
	token := w.readerToken(t, login, "write-reader-"+uuid.NewString(), []string{model.ScopePerson, model.ScopeApprove})
	key := ""
	if actorWriteUsesKey(t, w, site) {
		key = uuid.NewString()
		request := w.caller.presenting(t, site.method, target, "sight-"+login, body)
		request.Header.Set("Idempotency-Key", key)
		wantStatus(t, "the real broker-session write", w.serve(t, request), status)
	}
	request := brokerRequest(t, site.method, target, body, "Bearer "+token.Token, "")
	if key != "" {
		request.Header.Set("Idempotency-Key", key)
	}
	response := wantStatus(t, login+"'s personal-token write answer", w.serve(t, request), status)
	if key != "" && !replayed(response) {
		t.Fatal("the same-login personal-token request did not replay the real write")
	}
	return response
}

// actorWriteAsPerson keeps the caller a person on author-only corrections and on
// session-addressed routes. The personal token proves no other session; its act
// names T through the real actingPerson query parameter.
func actorWriteAsPerson(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite, values map[string]string, body any) *httptest.ResponseRecorder {
	t.Helper()
	token := w.readerToken(t, login, "write-answer-"+uuid.NewString(), []string{model.ScopePerson, model.ScopeApprove})
	target := actorWritePath(t, site, values) + "?session=" + url.QueryEscape(sightHidden)
	return wantStatus(t, login+"'s "+site.method+" "+target, w.bearer(t, token.Token, site.method, target, body), actorWriteStatusCode(t, site))
}

func actorWriteSeedT(t *testing.T, w *actorAnswerWorld, method, target string, body map[string]any, status int) *httptest.ResponseRecorder {
	t.Helper()
	return w.personT(t, rlsOwner, method, target, actorWriteSessionBody(body), status)
}

func actorWriteSeedDocument(t *testing.T, w *actorAnswerWorld, owner, name, content string) uploadedArtifact {
	t.Helper()
	return decodeBody[uploadedArtifact](t, actorWriteSeedT(t, w, http.MethodPost, owner+"/artifacts", map[string]any{
		"name": name, "content": content, "precondition": uploadBaseNamed(t, w.handler, owner+"/artifacts", name),
	}, http.StatusCreated))
}

// actorWritePost first makes the real keyed mutation under a proven T credential.
// Its returned replay uses the same login's personal token, which proves no
// session: unlike the provisioning credential, that reader can fail to see T.
func actorWritePost(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite, values map[string]string, body map[string]any, kind string) *httptest.ResponseRecorder {
	t.Helper()
	target, key := actorWritePath(t, site, values), uuid.NewString()
	body = actorWriteSessionBody(body)
	request := w.caller.presenting(t, site.method, target, "sight-"+login, body)
	request.Header.Set("Idempotency-Key", key)
	first := wantStatus(t, "the real broker-session post", w.serve(t, request), actorWriteStatusCode(t, site))
	actorWritePostMark(t, w, site, first, kind)
	token := w.readerToken(t, login, "write-post-reader-"+uuid.NewString(), []string{model.ScopePerson, model.ScopeApprove})
	repeat := brokerRequest(t, site.method, target, body, "Bearer "+token.Token, "")
	repeat.Header.Set("Idempotency-Key", key)
	response := wantStatus(t, login+"'s personal-token post replay", w.serve(t, repeat), actorWriteStatusCode(t, site))
	if !replayed(response) {
		t.Fatal("the same-login personal-token request did not replay the post")
	}
	return response
}

func actorWritePostMark(t *testing.T, w *actorAnswerWorld, site sessionActorSite, response *httptest.ResponseRecorder, kind string) {
	t.Helper()
	var post struct {
		ID        string          `json:"id"`
		DeletedBy json.RawMessage `json:"deleted_by"`
		ReplyTo   *string         `json:"reply_to"`
		InReplyTo *string         `json:"in_reply_to"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &post); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(site.path, ".reply_block.deleted_by") {
		parent := post.ReplyTo
		if kind == "messages" {
			parent = post.InReplyTo
		}
		if parent == nil {
			t.Fatalf("%s needs a real quoted parent at %s", site.route, site.path)
		}
		actorWriteSeedT(t, w, http.MethodDelete, "/api/v1/"+kind+"/"+*parent, nil, http.StatusOK)
		return
	}
	if strings.Contains(site.path, ".deleted_by") && (len(post.DeletedBy) == 0 || string(post.DeletedBy) == "null") {
		actorWriteSeedT(t, w, http.MethodDelete, "/api/v1/"+kind+"/"+post.ID, nil, http.StatusOK)
		return
	}
	if strings.Contains(site.path, ".resolved_by") {
		actorWriteSeedT(t, w, http.MethodPost, "/api/v1/comments/"+post.ID+"/resolve", nil, http.StatusOK)
		return
	}
	if kind == "messages" && strings.Contains(site.path, ".deliveries[]") {
		actorWriteSeedT(t, w, http.MethodPost, "/api/v1/messages/"+post.ID+"/deliveries", map[string]any{"delivery": "btw"}, http.StatusCreated)
		return
	}
}

func actorWriteNewIssue(t *testing.T, w *actorAnswerWorld, parent string) model.Issue {
	t.Helper()
	body := map[string]any{"project": rlsOpen, "title": "Write answer " + uuid.NewString(), "spec": "# Spec\n\nA passage the sweep reads.\n", "force": true}
	if parent != "" {
		body["parent"] = parent
	}
	issue := createdIssue(t, "T's fresh write-answer issue", actorWriteSeedT(t, w, http.MethodPost, "/api/v1/issues", body, http.StatusCreated))
	awaitSettled(t, w.database, issue.PrimaryArtifactID)
	actorWriteSeedT(t, w, http.MethodPost, "/api/v1/issues/"+issue.Key+"/claim", nil, http.StatusOK)
	return issue
}

func actorWriteNewAsk(t *testing.T, w *actorAnswerWorld) string {
	t.Helper()
	return idOf(t, "T's fresh write-answer ask", actorWriteSeedT(t, w, http.MethodPost, "/api/v1/issues/"+w.issue+"/asks", map[string]any{
		"question": "Which way does this write answer go? " + uuid.NewString(),
		"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
	}, http.StatusCreated))
}

func actorWriteNewComment(t *testing.T, w *actorAnswerWorld) string {
	t.Helper()
	return idOf(t, "T's fresh write-answer comment", actorWriteSeedT(t, w, http.MethodPost, "/api/v1/issues/"+w.issue+"/comments", map[string]any{"body": "A fresh write-answer comment."}, http.StatusCreated))
}

func actorWriteNewMessage(t *testing.T, w *actorAnswerWorld) string {
	t.Helper()
	return idOf(t, "T's fresh write-answer message", actorWriteSeedT(t, w, http.MethodPost, "/api/v1/issues/"+w.issue+"/messages", map[string]any{
		"body": "A fresh write-answer message.", "target": "session:" + sightSeen, "delivery": "btw",
	}, http.StatusCreated))
}

func actorWriteNewDocument(t *testing.T, w *actorAnswerWorld, site sessionActorSite) uploadedArtifact {
	t.Helper()
	owner := "/api/v1/issues/" + w.issue
	if strings.Contains(site.route, "/projects/") || strings.Contains(site.route, "/artifacts/{id}/comments") || strings.Contains(site.route, "/artifacts/{id}/asks") {
		owner = "/api/v1/projects/" + rlsOpen
	}
	document := actorWriteSeedDocument(t, w, owner, "write-answer-"+uuid.NewString()+".md", "# Notes\n\nA passage the sweep reads.\n")
	awaitSettled(t, w.database, document.Artifact.ID)
	return document
}

func actorWriteDocumentValues(w *actorAnswerWorld, site sessionActorSite, document uploadedArtifact) map[string]string {
	key := w.issue
	if document.Artifact.IssueKey != nil {
		key = *document.Artifact.IssueKey
	}
	if strings.Contains(site.route, "/projects/") {
		key = rlsOpen
	}
	return map[string]string{"id": document.Artifact.ID, "key": key, "slug": document.Artifact.Slug}
}

func actorWriteCommentCorrection(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	if site.method == http.MethodDelete && site.path == "$.deleted_by.act" {
		// The personal-token correction fixture records a user with a hidden
		// act, without making T the reader's own proven session.
		comment := createThreadComment(t, w.handler, w.issue, map[string]any{"body": "The person's own comment."}, login)
		return actorWriteAsPerson(t, w, login, site, map[string]string{"id": comment.ID}, nil)
	}
	parent := actorWriteNewComment(t, w)
	comment := idOf(t, "T's fresh quoted reply", actorWriteSeedT(t, w, http.MethodPost, "/api/v1/issues/"+w.issue+"/comments", map[string]any{
		"body": "The fresh reply before correction.", "reply_to": parent, "reply_to_block": "b1",
	}, http.StatusCreated))
	actorWriteSeedT(t, w, http.MethodPost, "/api/v1/comments/"+comment+"/resolve", nil, http.StatusOK)
	if site.method == http.MethodDelete {
		actorWriteSeedT(t, w, http.MethodDelete, "/api/v1/comments/"+parent, nil, http.StatusOK)
		return actorWriteAsSession(t, w, login, site, map[string]string{"id": comment}, nil)
	}
	return actorWritePost(t, w, login, site, map[string]string{"id": comment}, map[string]any{"body": "The fresh reply, corrected."}, "comments")
}

func actorWriteMessageCorrection(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	if site.method == http.MethodDelete && site.path == "$.deleted_by.act" {
		message := idOf(t, "the person's own issue message", w.asOK(t, login, http.MethodPost, "/api/v1/issues/"+w.issue+"/messages", map[string]any{"body": "The person's own issue message."}, http.StatusCreated))
		return actorWriteAsPerson(t, w, login, site, map[string]string{"id": message}, nil)
	}
	parent := actorWriteNewMessage(t, w)
	message := idOf(t, "T's fresh quoted message reply", actorWriteSeedT(t, w, http.MethodPost, "/api/v1/issues/"+w.issue+"/messages", map[string]any{
		"body": "The fresh message reply before correction.", "in_reply_to": parent, "in_reply_to_block": "b1", "target": "session:" + sightSeen, "delivery": "btw",
	}, http.StatusCreated))
	if site.method == http.MethodDelete {
		actorWriteSeedT(t, w, http.MethodDelete, "/api/v1/messages/"+parent, nil, http.StatusOK)
		return actorWriteAsSession(t, w, login, site, map[string]string{"id": message}, nil)
	}
	return actorWritePost(t, w, login, site, map[string]string{"id": message}, map[string]any{"body": "The fresh message reply, corrected."}, "messages")
}

func actorWriteClaim(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	issue := actorWriteNewIssue(t, w, "")
	return actorWriteAsSession(t, w, login, site, map[string]string{"key": issue.Key}, nil)
}

func actorWriteClaimConflict(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	issue := actorWriteNewIssue(t, w, "")
	w.values["actorWriteClaimIssue"] = issue.Key
	// The no-scope personal token keeps login's viewer, but not a person's
	// override authority on DELETE. Its named session is not the live holder T.
	token := w.readerToken(t, login, "write-claim-"+uuid.NewString(), []string{})
	return wantStatus(t, login+"'s claim conflict", w.bearer(t, token.Token, site.method, actorWritePath(t, site, map[string]string{"key": issue.Key}), map[string]any{
		"actor": claimActorBody(sightSeen, sightSeenTitle),
	}), http.StatusConflict)
}

func actorWriteArtifactRename(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	document := actorWriteArtifactForSite(t, w, site)
	return actorWriteAsPerson(t, w, login, site, map[string]string{"id": document.Artifact.ID}, map[string]any{"name": "Renamed " + uuid.NewString() + ".md"})
}

func actorWriteAskEdit(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	if strings.Contains(site.path, ".approval.") {
		return actorWriteAskHandOn(t, w, login, site)
	}
	ask := actorWriteNewAsk(t, w)
	if strings.Contains(site.path, ".last_reply.") {
		actorWriteSeedT(t, w, http.MethodPost, "/api/v1/issues/"+w.issue+"/comments", map[string]any{"body": "T's last reply before rewording.", "ask_id": ask}, http.StatusCreated)
	}
	return actorWriteAsSession(t, w, login, site, map[string]string{"id": ask}, map[string]any{"question": "Which way does the corrected write answer go?"})
}

func actorWriteIssueEdit(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	if strings.HasPrefix(site.path, "$.issue.") || strings.HasPrefix(site.path, "$.changed[]") {
		return actorWriteStatus(t, w, login, site)
	}
	issue := actorWriteNewIssue(t, w, "")
	return actorWriteAsSession(t, w, login, site, map[string]string{"key": issue.Key}, map[string]any{"title": "The renamed write-answer issue"})
}

func actorWritePriorityBody() map[string]any {
	return map[string]any{"id": "write-answer-" + uuid.NewString(), "title": "A fresh write-answer priority", "owner": rlsOwner}
}

func actorWritePriorityCreate(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	return actorWriteAsSession(t, w, login, site, nil, actorWritePriorityBody())
}

func actorWritePriorityEdit(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	priority := idOf(t, "T's fresh priority", actorWriteSeedT(t, w, http.MethodPost, "/api/v1/priorities", actorWritePriorityBody(), http.StatusCreated))
	return actorWriteAsSession(t, w, login, site, map[string]string{"id": priority}, map[string]any{"title": "The renamed write-answer priority"})
}

func actorWriteGroupBody(t *testing.T, w *actorAnswerWorld) map[string]any {
	t.Helper()
	member := "ses_write_group_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	placeSessions(t, w.database, rlsOpen, member)
	return map[string]any{"name": "Write answer " + uuid.NewString(), "sessions": []string{member}}
}

func actorWriteGroupCreate(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	return actorWriteAsSession(t, w, login, site, nil, actorWriteGroupBody(t, w))
}

func actorWriteGroupEdit(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	group := idOf(t, "T's fresh group", actorWriteSeedT(t, w, http.MethodPost, "/api/v1/delivery/session-groups", actorWriteGroupBody(t, w), http.StatusCreated))
	return actorWriteAsSession(t, w, login, site, map[string]string{"id": group}, map[string]any{"name": "Renamed write answer " + uuid.NewString()})
}

func actorWriteAgentUpload(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	name := "write-answer-" + uuid.NewString() + ".txt"
	body := actorRequest{file: name}.encoded(t, map[string]any{"name": name, "actor": claimActorBody(sightHidden, sightHiddenTitle)})
	token := w.readerToken(t, login, "write-upload-"+uuid.NewString(), []string{model.ScopePerson})
	path := map[string]string{"session_id": sightSeen}
	if site.target == "ActorAct" {
		path["session_id"] = sightHidden
		key := uuid.NewString()
		request := (&routeTour{}).request(t, apiRoute{Method: site.method, Pattern: site.route}, tourRequest{Path: path, Body: body}, key)
		signed := w.caller.caller.Signed(t, site.method, testServerURL+request.URL.String(), "sight-"+login)
		request.Header.Set("Authorization", signed.Header.Get("Authorization"))
		request.Header.Set("DPoP", signed.Header.Get("DPoP"))
		// A multipart boundary is part of the keyed request's bytes. Reuse the
		// actual body and Content-Type, not a second independently encoded upload.
		sent, err := io.ReadAll(request.Body)
		if err != nil {
			t.Fatal(err)
		}
		request.Body = io.NopCloser(bytes.NewReader(sent))
		wantStatus(t, "the real broker-session conversation upload", w.serve(t, request), http.StatusCreated)
		repeat := httptest.NewRequest(site.method, request.URL.String(), bytes.NewReader(sent))
		repeat.Header.Set("Content-Type", request.Header.Get("Content-Type"))
		repeat.Header.Set("Authorization", "Bearer "+token.Token)
		repeat.Header.Set("Idempotency-Key", key)
		response := wantStatus(t, login+"'s personal-token upload replay", w.serve(t, repeat), http.StatusCreated)
		if !replayed(response) {
			t.Fatal("the personal-token upload did not replay the broker-session write")
		}
		return response
	}
	request := (&routeTour{}).request(t, apiRoute{Method: site.method, Pattern: site.route}, tourRequest{
		Path: path, Query: url.Values{"session": {sightHidden}}, Body: body, As: tourBearer(token.Token),
	}, "")
	return wantStatus(t, login+"'s conversation upload", w.serve(t, request), http.StatusCreated)
}

func actorWriteAgentMessage(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	target := actorWritePath(t, site, map[string]string{"session_id": sightSeen}) + "?session=" + url.QueryEscape(sightHidden)
	token := w.readerToken(t, login, "write-direct-"+uuid.NewString(), []string{model.ScopePerson})
	body := map[string]any{"body": "A fresh direct write-answer message.", "delivery": "btw"}
	key := uuid.NewString()
	send := func() *httptest.ResponseRecorder {
		request := brokerRequest(t, site.method, target, body, "Bearer "+token.Token, "")
		request.Header.Set("Idempotency-Key", key)
		return wantStatus(t, login+"'s direct message", w.serve(t, request), http.StatusCreated)
	}
	first := send()
	if strings.Contains(site.path, ".deliveries[]") {
		w.personT(t, login, http.MethodPost, "/api/v1/messages/"+idOf(t, "the direct message", first)+"/deliveries", actorWriteSessionBody(map[string]any{"delivery": "btw"}), http.StatusCreated)
		return send()
	}
	return first
}

func actorWriteApprovalRequest(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	document := actorWriteNewDocument(t, w, site)
	if strings.Contains(site.path, ".approval.by") || strings.Contains(site.path, ".approval.approved.") {
		document = actorWritePriorApproval(t, w)
	}
	target := "/api/v1/artifacts/" + document.Artifact.ID + "/approval-requests"
	body := map[string]any{}
	if site.status == "200" || strings.Contains(site.path, ".last_reply.") {
		opened := decodeBody[approvalRequestResponse](t, actorWriteSeedT(t, w, http.MethodPost, target, nil, http.StatusCreated))
		if strings.Contains(site.path, ".last_reply.") {
			w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/issues/"+w.issue+"/comments", map[string]any{"body": "Please clarify the approval.", "ask_id": opened.Ask.ID}, http.StatusCreated)
			actorWriteSeedT(t, w, http.MethodPost, "/api/v1/issues/"+w.issue+"/comments", map[string]any{"body": "T's last approval reply.", "ask_id": opened.Ask.ID, "turn": "agent"}, http.StatusCreated)
			// A summary change makes the real renewal answer 201.
			if site.status == "201" {
				body["summary"] = "A reworded approval request."
			}
			if site.status == "200" {
				actorWriteSeedT(t, w, http.MethodPost, target, nil, http.StatusCreated)
			}
		}
	}
	return actorWriteAsSession(t, w, login, site, map[string]string{"id": document.Artifact.ID}, body)
}

func actorWriteAskCreate(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	values := map[string]string{"key": w.issue}
	if strings.Contains(site.route, "/artifacts/") {
		values["id"] = actorWriteNewDocument(t, w, site).Artifact.ID
	}
	return actorWriteAsSession(t, w, login, site, values, map[string]any{"question": "Can this fresh HTTP write answer ship? " + uuid.NewString()})
}

func actorWriteCommentCreate(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	values := map[string]string{"key": w.issue}
	body := map[string]any{"body": "A fresh HTTP write-answer comment."}
	if strings.Contains(site.route, "/artifacts/") {
		document := actorWriteNewDocument(t, w, site)
		values["id"] = document.Artifact.ID
		if strings.Contains(site.path, ".reply_block.") {
			body["reply_to"] = idOf(t, "T's project-document parent", actorWriteSeedT(t, w, http.MethodPost, "/api/v1/artifacts/"+document.Artifact.ID+"/comments", map[string]any{"body": "A project-document parent."}, http.StatusCreated))
		}
	} else if strings.Contains(site.path, ".reply_block.") {
		body["reply_to"] = actorWriteNewComment(t, w)
	}
	if body["reply_to"] != nil {
		body["reply_to_block"] = "b1"
	}
	return actorWritePost(t, w, login, site, values, body, "comments")
}

func actorWriteDocumentEdit(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	document := actorWriteNewDocument(t, w, site)
	w.values["actorWriteArtifact"] = document.Artifact.ID
	return actorWriteAsSession(t, w, login, site, actorWriteDocumentValues(w, site, document), map[string]any{
		"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "A line the real HTTP write adds."}}, "summary": "The real HTTP write's version",
	})
}

func actorWriteDocumentVersion(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	document := actorWriteNewDocument(t, w, site)
	w.values["actorWriteArtifact"] = document.Artifact.ID
	return actorWriteAsSession(t, w, login, site, actorWriteDocumentValues(w, site, document), map[string]any{"summary": "The real HTTP write's named version"})
}

func actorWritePlanReview(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	issue := actorWriteNewIssue(t, w, "")
	plan := w.document(t, "/api/v1/issues/"+issue.Key, "plan.md", "# Plan\n\nThe real HTTP write's plan.\n")
	awaitSettled(t, w.database, plan.Artifact.ID)
	tour := &routeTour{database: w.database}
	return actorWriteAsSession(t, w, login, site, map[string]string{"id": plan.Artifact.ID}, map[string]any{"version": tour.latestVersion(t, plan.Artifact.ID)})
}

func actorWriteDocumentReview(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	document := actorWriteNewDocument(t, w, site)
	tour := &routeTour{database: w.database}
	return actorWriteAsPerson(t, w, login, site, map[string]string{"id": document.Artifact.ID, "number": strconv.Itoa(tour.latestVersion(t, document.Artifact.ID))}, map[string]any{"state": "approved"})
}

func actorWriteAskState(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	ask := actorWriteNewAsk(t, w)
	body := map[string]any{}
	answer := strings.HasSuffix(site.route, "/answer") || (strings.HasSuffix(site.route, "/state") && strings.Contains(site.path, ".answer."))
	if strings.Contains(site.path, ".approval.") {
		document := actorWritePriorApproval(t, w)
		opened := decodeBody[approvalRequestResponse](t, actorWriteSeedT(t, w, http.MethodPost, "/api/v1/artifacts/"+document.Artifact.ID+"/approval-requests", nil, http.StatusCreated))
		ask = opened.Ask.ID
		answer = !strings.HasSuffix(site.route, "/resolve")
		if answer {
			body["selected"] = []string{"Approve"}
		}
	}
	if strings.Contains(site.path, ".last_reply.") {
		actorWriteSeedT(t, w, http.MethodPost, "/api/v1/issues/"+w.issue+"/comments", map[string]any{"body": "T's last reply before the state change.", "ask_id": ask}, http.StatusCreated)
	}
	switch {
	case answer:
		w.asOK(t, rlsOwner, http.MethodPut, "/api/v1/asks/"+ask+"/asked-of", map[string]any{"asked_of": login}, http.StatusOK)
		body["text"], body["expected_edited_at"] = "Yes.", nil
		if strings.HasSuffix(site.route, "/state") {
			body["state"] = "answered"
		}
	case strings.HasSuffix(site.route, "/decline"):
		w.asOK(t, rlsOwner, http.MethodPut, "/api/v1/asks/"+ask+"/asked-of", map[string]any{"asked_of": login}, http.StatusOK)
		body["note"] = "The fresh write does not need an answer."
	case strings.HasSuffix(site.route, "/resolve"):
		body["kind"], body["reason"] = "resolved", "The fresh write is settled."
	case strings.HasSuffix(site.route, "/state"):
		body["state"], body["reason"] = "resolved", "The fresh write is settled."
	default:
		t.Fatalf("no ask transition for %s", site.route)
	}
	return actorWriteAsSession(t, w, login, site, map[string]string{"id": ask}, body)
}

func actorWriteAskHandOn(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	ask := actorWriteNewAsk(t, w)
	if strings.Contains(site.path, ".approval.") {
		document := actorWritePriorApproval(t, w)
		opened := decodeBody[approvalRequestResponse](t, actorWriteSeedT(t, w, http.MethodPost, "/api/v1/artifacts/"+document.Artifact.ID+"/approval-requests", nil, http.StatusCreated))
		ask = opened.Ask.ID
	}
	return actorWriteAsPerson(t, w, login, site, map[string]string{"id": ask}, map[string]any{"asked_of": login})
}

func actorWriteBroadcast(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	token := w.readerToken(t, login, "write-broadcast-"+uuid.NewString(), []string{model.ScopePerson})
	target, key := site.route+"?session="+url.QueryEscape(sightHidden), uuid.NewString()
	body := map[string]any{"body": "A fresh HTTP write-answer broadcast.", "delivery": "btw", "session_ids": []string{sightSeen}}
	send := func() *httptest.ResponseRecorder {
		request := brokerRequest(t, site.method, target, body, "Bearer "+token.Token, "")
		request.Header.Set("Idempotency-Key", key)
		return wantStatus(t, login+"'s real broadcast", w.serve(t, request), http.StatusCreated)
	}
	first := send()
	if !strings.Contains(site.path, ".recipients[]") {
		return first
	}
	w.awaitWork(t)
	var broadcast struct {
		Recipients []struct {
			Message struct {
				ID string `json:"id"`
			} `json:"message"`
		} `json:"recipients"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &broadcast); err != nil {
		t.Fatal(err)
	}
	if len(broadcast.Recipients) != 1 {
		t.Fatalf("broadcast has %d recipients, want U alone", len(broadcast.Recipients))
	}
	message := broadcast.Recipients[0].Message.ID
	if strings.Contains(site.path, ".replies[]") {
		if strings.Contains(site.path, ".author.act") {
			// A real person-owned reply can carry T in its act without asking
			// a session other than U to answer U's callback.
			wantStatus(t, "the person's real broadcast reply", w.bearer(t, token.Token, http.MethodPost, "/api/v1/agents/"+sightSeen+"/messages?session="+url.QueryEscape(sightHidden), map[string]any{
				"body": "The person's broadcast reply through T.", "delivery": "btw", "in_reply_to": message,
			}), http.StatusCreated)
		} else {
			// The listener records the real takeover of U's sent attempt by T.
			// A personal bearer names T, so the successor-principal rule accepts
			// that unproven session without inventing a proven principal.
			restore := w.allowHiddenSuccessor(t)
			defer restore()
			reply := wantStatus(t, "T's real successor reply", w.bearer(t, token.Token, http.MethodPost, "/api/v1/messages/"+message+"/reply", actorWriteSessionBody(map[string]any{
				"attempt": 1, "body": "The successor answers the broadcast.",
			})), http.StatusCreated)
			if strings.Contains(site.path, ".deliveries[]") {
				w.personT(t, login, http.MethodPost, "/api/v1/messages/"+idOf(t, "the successor reply", reply)+"/deliveries", actorWriteSessionBody(map[string]any{"delivery": "btw"}), http.StatusCreated)
			}
		}
	} else if strings.Contains(site.path, ".deliveries[]") {
		w.personT(t, login, http.MethodPost, "/api/v1/messages/"+message+"/deliveries", actorWriteSessionBody(map[string]any{"delivery": "btw"}), http.StatusCreated)
	}
	return send()
}

func actorWriteSuggestion(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	issue := actorWriteNewIssue(t, w, "")
	suggestion := idOf(t, "T's fresh anchored suggestion", actorWriteSeedT(t, w, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Say it plainer.", "anchor": map[string]any{"artifact": "spec", "quote": "A passage"}, "suggestion": map[string]any{"replace_with": "A paragraph"},
	}, http.StatusCreated))
	awaitSettled(t, w.database, issue.PrimaryArtifactID)
	return actorWritePost(t, w, login, site, map[string]string{"id": suggestion}, nil, "comments")
}

// actorWriteLostEditParagraph is the paragraph of a fresh write-answer document
// (actorWriteNewDocument) a lost-edit probe writes into and T's socket removes.
const actorWriteLostEditParagraph = "A passage the sweep reads."

// actorWriteSplitLeft and actorWriteSplitRight are the two paragraphs the lost-edit probe of a
// comment delete adds to its fresh document. The end of the first and the start of the second, QQ
// and ZZ, are the text of a pending insert suggestion, as though it had typed them, with a
// paragraph break between, into "Hello world." (actorWriteSplitInsert), so its reject joins the
// two paragraphs again.
const (
	actorWriteSplitLeft  = "HelloQQ"
	actorWriteSplitRight = "ZZ world."
)

// actorWriteLostEdit is site's route's real 409 EDIT_LOST_TO_CONCURRENT_CHANGE, whose participants
// are the document's connected actors (docs/lostedit.go, lostWriteParticipants): T among them,
// connected through a writable document socket its broker token opens. On a fresh document the
// login's own write replaces the text of a paragraph, accepts a suggestion anchored in it, or
// deletes the login's own comment on a pending insert suggestion that split a paragraph in two
// (actorWriteSplitInsert). Its writer is never T, whom lostWriteParticipants would leave out as
// the writer: an edit's bearer caller names a session, so the edit names U, whom both readers see;
// the accept and the delete, which take the person's own credential and name no writer,
// are the login's person. The write is held after its first append (docs.PauseAfterFirstAppend),
// holding the document's advisory lock, while T's socket removes a paragraph; once the room holds
// T's change the write goes on, finds its text gone from the room, and is refused, naming T.
// The edit on POST /api/v2/artifacts/{id}/edits carries a summary, so its refusal comes from
// applyEdits' NamedVersion capture, and the other three edits routes' from its SnapshotVersion.
//
// The delete's first append is its reject of the suggestion (docs.RejectDeletedCommentSuggestion),
// which joins the two paragraphs: it keeps the first paragraph's element and writes the second's
// remaining text into it under the delete's own client (pmdoc.Update). T's socket removes that
// first paragraph, as T's copy holds it before the reject, HelloQQ, so the text the reject wrote
// again goes with it, and the delete is refused at the version it settles after the reject
// (deleteCommentAs, docs.SettleVersion). Its request names no writer and carries no body: the
// writer's own person-scoped token is the comment's author (correctionActor).
//
// The room holds T's change once it answers a request for its document, sent on T's socket after
// the change, with a state holding everything T's copy holds (syncedPeer.barrier). The held write's
// lock holds back only the store of T's change and the sync status that waits for that store
// (ygo's Server.AnswerOnceStored): ygo answers a SyncStep1 at once, outside the answers a peer is
// owed in order.
//
// The expected T, the whole actor and its act, is the author the version of an API write with
// the same token stored (artifact_versions.authors), which is the actor that token's socket
// connects as (TestADocumentSocketAdmitsABrokerTokenAsItsSession), never the answer under test.
func actorWriteLostEdit(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	t.Helper()
	hooks, ok := w.deps.Docs.(documentTestHooks)
	if !ok {
		t.Fatal("the world's document service has no test hooks (rlsServerConfig.docTestHooks)")
	}
	document := actorWriteNewDocument(t, w, site)
	room := document.Artifact.ID
	// removed is the paragraph T's socket removes while the write is held.
	deletes, removed := site.method == http.MethodDelete, actorWriteLostEditParagraph
	seed := []map[string]any{{"op": "insert", "after": "end", "markdown": "T's own line, written with its socket's token."}}
	if deletes {
		removed = actorWriteSplitLeft
		seed = append(seed, map[string]any{"op": "insert", "after": "end", "markdown": actorWriteSplitLeft + "\n\n" + actorWriteSplitRight})
	}
	token := "lost-edit-T-" + uuid.NewString()
	answer := personScopedTokenAnswer(w.caller.jkt)
	answer.Session, answer.Person = sightHidden, rlsOwner
	w.broker.Says(token, answer)
	seeded := decodeBody[struct {
		Version *struct {
			Number int `json:"number"`
		} `json:"version"`
	}](t, wantStatus(t, "T's API write with its socket's token", w.serve(t, w.caller.presenting(t, http.MethodPost, "/api/v1/artifacts/"+room+"/edits", token, map[string]any{
		"ops": seed,
	})), http.StatusOK))
	if seeded.Version == nil {
		t.Fatal("T's API write with its socket's token stored no version, so no stored author names T")
	}
	authors := actorWriteStoredJSON(t, w, `select authors from artifact_versions where artifact_id=$1 and number=$2`, room, seeded.Version.Number)
	var stored map[string]any
	for _, author := range actorsAt(authors, "$[]", sightHidden) {
		if author["kind"] != "session" {
			continue
		}
		if stored != nil {
			t.Fatalf("version %d of %s lists T more than once: %v", seeded.Version.Number, room, authors)
		}
		stored = author
	}
	if stored == nil || stored["act"] == nil {
		t.Fatalf("version %d of %s, written with T's token, lists no T author with an act: %v", seeded.Version.Number, room, authors)
	}
	w.expectActorAt(t, "$.participants[]", stored)
	w.expectActorAt(t, "$.participants[].act", stored["act"])

	target := actorWritePath(t, site, actorWriteDocumentValues(w, site, document))
	edit := map[string]any{
		"ops":   []map[string]any{{"op": "replace", "find": actorWriteLostEditParagraph, "with": "A passage the sweep reads, edited."}},
		"actor": claimActorBody(sightSeen, sightSeenTitle),
	}
	if site.route == "/api/v2/artifacts/{id}/edits" {
		edit["summary"] = "The lost-edit probe's named version"
	}
	var body any = edit
	switch {
	case strings.HasSuffix(site.route, "/comments/{id}/state"):
		suggestion := idOf(t, "T's fresh suggestion in the paragraph", actorWriteSeedT(t, w, http.MethodPost, "/api/v1/issues/"+w.issue+"/comments", map[string]any{
			"body": "Say it plainer.", "anchor": map[string]any{"artifact": room, "quote": "A passage"}, "suggestion": map[string]any{"replace_with": "A paragraph"},
		}, http.StatusCreated))
		target, body = actorWritePath(t, site, map[string]string{"id": suggestion}), map[string]any{"state": "accepted"}
	case deletes:
		target, body = actorWritePath(t, site, map[string]string{"id": actorWriteSplitInsert(t, w, room, login)}), nil
	}
	awaitSettled(t, w.database, room)
	writer := w.readerToken(t, login, "lost-edit-"+uuid.NewString(), []string{model.ScopePerson, model.ScopeApprove})
	request := brokerRequest(t, site.method, target, body, "Bearer "+writer.Token, "")
	what := login + "'s " + site.method + " " + target

	peer := w.openDocumentAs(t, room, token)
	if scope := tokenMessageScope(t, peer); scope != "read-write" {
		t.Fatalf("T's socket is answered %q, want read-write: its token may write the document", scope)
	}
	if err := hooks.ArmLiveWritePause(room, docs.PauseAfterFirstAppend); err != nil {
		t.Fatalf("arm the pause after the first append of %s: %v", what, err)
	}
	// Released below once T's change is in the room; a run that fails first leaves no write held.
	testcleanup.Add(t, func() { _, _ = hooks.ReleaseLiveWritePause(room, docs.PauseAfterFirstAppend) })
	awaiting, stopAwaiting := context.WithCancel(testwait.Context(t))
	defer stopAwaiting()
	written := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		w.handler.ServeHTTP(response, request)
		written <- response
		stopAwaiting()
	}()
	if err := hooks.AwaitLiveWriteParked(awaiting, room, docs.PauseAfterFirstAppend); err != nil {
		select {
		case response := <-written:
			t.Fatalf("%s answered %d before it was held after its first append: %s", what, response.Code, cutBody(response.Body.String()))
		default:
		}
		t.Fatalf("%s was never held after its first append: %v", what, err)
	}
	peer.edit(t, func(tree *pmdoc.Node) error {
		kept := make([]*pmdoc.Node, 0, len(tree.Children))
		for _, block := range tree.Children {
			own := ""
			for _, child := range block.Children {
				if child.Type == "text" {
					own += child.Text
				}
			}
			if own != removed {
				kept = append(kept, block)
			}
		}
		if len(kept) == len(tree.Children) {
			return errors.New("T's copy of the document holds no paragraph " + strconv.Quote(removed))
		}
		tree.Children = kept
		return nil
	})
	peer.barrier(t)
	if released, err := hooks.ReleaseLiveWritePause(room, docs.PauseAfterFirstAppend); err != nil || !released {
		t.Fatalf("release %s held after its first append = %t, %v", what, released, err)
	}
	response := testwait.Receive(t, what+" to answer once released", written)
	var refusal struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &refusal); err != nil || response.Code != http.StatusConflict || refusal.Code != "EDIT_LOST_TO_CONCURRENT_CHANGE" {
		t.Fatalf("%s, whose paragraph T's socket removed while it was held, answered %d %s, want 409 EDIT_LOST_TO_CONCURRENT_CHANGE", what, response.Code, cutBody(response.Body.String()))
	}
	peer.closeAndWait(t)
	return response
}

// actorWriteSplitInsert writes into room, as a browser writes one, the mark of a pending insert
// suggestion that split a paragraph in two: one mark id, of kind insert, over QQ at the end of
// actorWriteSplitLeft and over ZZ at the start of actorWriteSplitRight (writeBrowserMark, once for
// each run, as docs' TestARejectThatJoinsBlocksAnswersForTheTextItWroteAgain marks them). The two
// runs meet across the paragraph boundary, so they are one span (pmdoc.MarkSpans), which the
// reject deletes whole, joining the paragraphs (docs.rejectedInsert), and which an anchor on the
// mark quotes with a space for the boundary (pmdoc.FindMark). It answers the id of the comment
// login makes on that mark, whose replacement is that quote. The comment is made at login's
// sign-in, which is the login's person: the create takes no person from a personal token, whose
// bearer must name a session (bearerSessionActor), and the delete is its author's alone (403
// NOT_AUTHOR), which the writer's person-scoped token is (correctionActor).
func actorWriteSplitInsert(t *testing.T, w *actorAnswerWorld, room, login string) string {
	t.Helper()
	documents, ok := w.deps.Docs.(*docs.Service)
	if !ok {
		t.Fatalf("the world's document service is %T, want *docs.Service", w.deps.Docs)
	}
	mark := "lost-edit-insert-" + uuid.NewString()
	for _, run := range []string{"QQ", "ZZ"} {
		writeBrowserMark(t, w.database, documents, room, docs.MarkSpec{
			Kind: docs.MarkSuggestion, ID: mark, Attrs: browserSuggestionAttrs(mark, "user:"+login, "insert"),
		}, run)
	}
	const quote = "QQ ZZ"
	comment := createThreadComment(t, w.handler, w.issue, map[string]any{
		"body": "Keep the paragraph whole.", "anchor": map[string]any{"artifact": room, "mark_id": mark},
		"suggestion": map[string]any{"replace_with": quote},
	}, login)
	if comment.Anchor == nil || comment.Anchor.Quote != quote {
		t.Fatalf("%s's comment on the split insert has anchor %#v, want its one mark quoting %q across the two paragraphs", login, comment.Anchor, quote)
	}
	return comment.ID
}

func actorWriteCommentState(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	comment := actorWriteNewComment(t, w)
	if strings.Contains(site.path, ".reply_block.") {
		comment = idOf(t, "T's fresh thread reply", actorWriteSeedT(t, w, http.MethodPost, "/api/v1/issues/"+w.issue+"/comments", map[string]any{"body": "A quoted thread reply.", "reply_to": comment, "reply_to_block": "b1"}, http.StatusCreated))
	}
	if strings.HasSuffix(site.route, "/reopen") {
		actorWriteSeedT(t, w, http.MethodPost, "/api/v1/comments/"+comment+"/resolve", nil, http.StatusOK)
	}
	body := map[string]any{}
	if strings.HasSuffix(site.route, "/state") {
		body["state"] = "resolved"
	}
	return actorWritePost(t, w, login, site, map[string]string{"id": comment}, body, "comments")
}

func actorWriteCommentReply(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	comment := idOf(t, "the fresh mention of T", actorWriteSeedT(t, w, http.MethodPost, "/api/v1/issues/"+w.issue+"/comments", map[string]any{
		"body": "Can the fresh write ship?", "mentions": []map[string]string{{"target": "session:" + sightHidden}}, "delivery": "btw",
	}, http.StatusCreated))
	settledCommentDeliveries(t, w.database, comment)
	body := map[string]any{"attempt": 1, "body": "The real callback answers."}
	if strings.Contains(site.path, ".reply_block.") {
		body["reply_to_block"] = "b1"
	}
	if site.status == "200" {
		actorWriteSeedT(t, w, site.method, actorWritePath(t, site, map[string]string{"id": comment}), body, http.StatusCreated)
	}
	return actorWritePost(t, w, login, site, map[string]string{"id": comment}, body, "comments")
}

func actorWriteDeploy(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	body := map[string]any{"repo": "acme/infra", "program": "write-" + uuid.NewString(), "commit": shaInfra}
	if site.status == "200" {
		w.personT(t, login, http.MethodPost, "/api/v1/deploys", body, http.StatusCreated)
	}
	return actorWriteCredentialAnswer(t, w, login, site, site.route, body)
}

func actorWriteGoing(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	return actorWriteCredentialAnswer(t, w, login, site, site.route, map[string]any{"words": "Which way does this HTTP write answer go?", "project": rlsOpen})
}

func actorWriteIssueCreate(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	body := map[string]any{"project": rlsOpen, "title": "HTTP write answer " + uuid.NewString(), "force": true}
	if site.status == "200" {
		body["external"] = "acme/infra#" + strconv.FormatUint(uint64(uuid.New().ID())+1, 10)
		imported := createdIssue(t, "T's real import", actorWriteSeedT(t, w, http.MethodPost, "/api/v1/issues", body, http.StatusCreated))
		actorWriteSeedT(t, w, http.MethodPost, "/api/v1/issues/"+imported.Key+"/claim", nil, http.StatusOK)
	}
	return actorWriteAsSession(t, w, login, site, nil, body)
}

func actorWriteDocumentUpload(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	document := actorWriteArtifactForSite(t, w, site)
	owner := "/api/v1/projects/" + rlsOpen
	if document.Artifact.IssueKey != nil {
		owner = "/api/v1/issues/" + *document.Artifact.IssueKey
	}
	values := actorWriteDocumentValues(w, site, document)
	return actorWriteAsSession(t, w, login, site, values, map[string]any{
		"name": document.Artifact.Name, "content": "# Notes\n\nA passage the sweep reads.\n",
		"precondition": uploadBaseNamed(t, w.handler, owner+"/artifacts", document.Artifact.Name),
	})
}

func actorWriteHandoff(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	body := map[string]any{"body": `{"plan":"the real HTTP write"}`}
	if strings.HasSuffix(site.route, "/handoffs") {
		body["phase"] = "plan"
	}
	return actorWriteAsSession(t, w, login, site, map[string]string{"key": w.issue, "phase": "plan"}, body)
}

func actorWriteMessageCreate(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	body := map[string]any{"body": "A fresh HTTP write-answer message.", "target": "session:" + sightSeen, "delivery": "btw"}
	if strings.Contains(site.path, ".reply_block.") {
		body["in_reply_to"], body["in_reply_to_block"] = actorWriteNewMessage(t, w), "b1"
	}
	return actorWritePost(t, w, login, site, map[string]string{"key": w.issue}, body, "messages")
}

func actorWriteResultIssue(t *testing.T, w *actorAnswerWorld) model.Issue {
	t.Helper()
	issue := actorWriteNewIssue(t, w, "")
	verification := w.document(t, "/api/v1/issues/"+issue.Key, "verification.md", tourChecks)
	awaitSettled(t, w.database, verification.Artifact.ID)
	publishRoleHolders(t, w.handler, issue.Key, []issueRoleHolder{{Role: "implementer", Session: sightHidden}})
	return issue
}

func actorWriteResult(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	issue := actorWriteResultIssue(t, w)
	return actorWriteAsSession(t, w, login, site, map[string]string{"key": issue.Key}, resultBody("k1", "pass", headCommit, nil))
}

func actorWriteResultRetract(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	issue := actorWriteResultIssue(t, w)
	written := decodeBody[struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}](t, actorWriteSeedT(t, w, http.MethodPost, "/api/v1/issues/"+issue.Key+"/results", resultBody("k1", "pass", headCommit, nil), http.StatusCreated))
	body := map[string]any{"reason": "The fresh result named the wrong run."}
	if strings.HasSuffix(site.route, "/state") {
		body["state"] = "retracted"
	}
	return actorWriteAsSession(t, w, login, site, map[string]string{"id": written.Result.ID}, body)
}

func actorWriteStatus(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	issue := actorWriteNewIssue(t, w, "")
	actorWriteNewIssue(t, w, issue.Key)
	return actorWriteAsSession(t, w, login, site, map[string]string{"key": issue.Key}, map[string]any{"status": "in_progress", "include_children": true})
}

func actorWriteMarkedStatus(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	issue := actorWriteNewIssue(t, w, "")
	var sequence int64
	if err := w.database.Pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, issue.Key).Scan(&sequence); err != nil {
		t.Fatal(err)
	}
	return actorWriteAsSession(t, w, login, site, map[string]string{"key": issue.Key},
		map[string]any{"status": "in_progress", "expected_sequence": sequence, "write_id": uuid.NewString()})
}

func actorWriteMessageDelivery(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	return actorWriteAsSession(t, w, login, site, map[string]string{"id": actorWriteNewMessage(t, w)}, map[string]any{"delivery": "btw"})
}

func actorWriteMessageReply(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	message := idOf(t, "the fresh message to T", actorWriteSeedT(t, w, http.MethodPost, "/api/v1/issues/"+w.issue+"/messages", map[string]any{
		"body": "Can the fresh write ship?", "target": "session:" + sightHidden, "delivery": "btw",
	}, http.StatusCreated))
	body := map[string]any{"attempt": 1, "body": "The real message callback answers."}
	if strings.HasPrefix(site.path, "$.requested_by") {
		delete(body, "body")
		body["error"] = "The real session reports its attempt failed."
	} else {
		if strings.Contains(site.path, ".reply_block.") {
			body["in_reply_to_block"] = "b1"
		}
		if site.status == "200" {
			actorWriteSeedT(t, w, site.method, actorWritePath(t, site, map[string]string{"id": message}), body, http.StatusCreated)
		}
	}
	return actorWritePost(t, w, login, site, map[string]string{"id": message}, body, "messages")
}

func actorWriteSourceSync(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	actorWriteSeedT(t, w, http.MethodPut, sourcePath(rlsOpen, "acme/infra"), map[string]any{"branch": "main"}, http.StatusOK)
	return w.as(t, login, site.method, actorWritePath(t, site, map[string]string{"key": rlsOpen, "owner": "acme", "repo": "infra"}), map[string]any{})
}

func actorWriteSourceSave(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	if site.version == apiV2 {
		actorWriteSeedT(t, w, http.MethodPut, sourcePath(rlsOpen, "acme/infra"), map[string]any{"branch": "main"}, http.StatusOK)
	}
	return actorWriteAsSession(t, w, login, site, map[string]string{"key": rlsOpen, "owner": "acme", "repo": "infra"}, map[string]any{"branch": "main"})
}

func actorWriteDaemon(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	return actorWriteAsSession(t, w, login, site, map[string]string{"key": rlsOpen}, map[string]any{"state_url": "http://daemon.example:13370"})
}

func actorWriteDeliverySettings(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	return actorWriteAsSession(t, w, login, site, nil, map[string]any{
		"deploy_repo": "acme/infra", "deploy_workflow_path": ".github/workflows/deploy.yml", "production_job_names": []string{"release"},
		"pr_checks_workflow_path": ".github/workflows/pr-checks.yml", "population_authors": []string{"octocat"},
	})
}

// actorWriteAskStateFailure is the existing issueAskFailingDocs pattern, scoped
// to one fresh issue. Only the dependency fails: the registered status handler
// commits its earlier step, chooses the refusal status, and encodes changed.
type actorWriteAskStateFailure struct {
	docs.API
	issue   string
	cause   error
	reached atomic.Bool
}

func (failure *actorWriteAskStateFailure) WriteIssueAskStates(ctx context.Context, issue string, asks []model.Ask, actor model.Actor, unindexed bool) ([]docs.BlockRef, error) {
	if issue == failure.issue && !unindexed {
		failure.reached.Store(true)
		return nil, failure.cause
	}
	return failure.API.WriteIssueAskStates(ctx, issue, asks, actor, unindexed)
}

func actorWriteRequireStoredIssue(t *testing.T, w *actorAnswerWorld, issue, status string) {
	t.Helper()
	var gotStatus, author string
	if err := w.database.Pool.QueryRow(t.Context(), `select status, created_by->>'id' from issues where key=$1`, issue).Scan(&gotStatus, &author); err != nil {
		t.Fatal(err)
	}
	if gotStatus != status || author != sightHidden {
		t.Fatalf("stored issue %s: status=%s author=%s, want %s and T", issue, gotStatus, author, status)
	}
}

func actorWriteRequirePartialIssue(t *testing.T, response *httptest.ResponseRecorder, issue string) {
	t.Helper()
	var answer struct {
		Changed []struct {
			Key   string          `json:"key"`
			Issue json.RawMessage `json:"issue"`
		} `json:"changed"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	if len(answer.Changed) != 1 || answer.Changed[0].Key != issue || len(answer.Changed[0].Issue) == 0 || string(answer.Changed[0].Issue) == "null" {
		t.Fatalf("partial answer does not carry the one committed issue %s: %s", issue, response.Body.String())
	}
}

func actorWriteStatusDependencyFailure(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	parent := actorWriteNewIssue(t, w, "")
	child := actorWriteNewIssue(t, w, parent.Key)
	actorWriteRequireStoredIssue(t, w, parent.Key, model.IssueStatusTriage)
	w.awaitWork(t)
	original := w.served.deps.Docs
	failure := &actorWriteAskStateFailure{API: original, issue: child.Key}
	switch site.status {
	case "400":
		failure.cause = &docs.ErrInvalidAskBlock{Reason: errors.New("the later issue's ask block cannot be written")}
	case "404":
		failure.cause = pgx.ErrNoRows
	case "500":
		failure.cause = errors.New("the later issue's document store failed")
	case "503":
		failure.cause = docs.ErrServiceUnavailable
	default:
		t.Fatalf("no document failure class for status %s", site.status)
	}
	w.served.deps.Docs = failure
	defer func() { w.served.deps.Docs = original }()
	response := w.asOK(t, login, site.method, actorWritePath(t, site, map[string]string{"key": child.Key}), map[string]any{"status": "done", "include_parent": true}, actorWriteStatusCode(t, site))
	if !failure.reached.Load() {
		t.Fatal("the later real status step never reached its document dependency")
	}
	actorWriteRequireStoredIssue(t, w, parent.Key, "in_progress")
	actorWriteRequireStoredIssue(t, w, child.Key, model.IssueStatusTriage)
	actorWriteRequirePartialIssue(t, response, parent.Key)
	return response
}

func actorWriteStatusScopeConflict(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	parent := actorWriteNewIssue(t, w, "")
	child := actorWriteNewIssue(t, w, parent.Key)
	token := w.readerToken(t, login, "write-status-"+uuid.NewString(), []string{})
	originalHook, originalScope := w.served.statusChangeAfterStep, w.served.deps.LegionStatusScope
	w.served.deps.LegionStatusScope = true
	defer func() {
		w.served.statusChangeAfterStep, w.served.deps.LegionStatusScope = originalHook, originalScope
	}()
	w.served.statusChangeAfterStep = func(_ context.Context, step int) {
		if step == 0 {
			actorWriteRequireStoredIssue(t, w, parent.Key, "in_progress")
			w.asOK(t, rlsOwner, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"labels_add": []string{"legion"}}, http.StatusOK)
		}
	}
	response := wantStatus(t, login+"'s later status-scope refusal", w.bearer(t, token.Token, site.method, actorWritePath(t, site, map[string]string{"key": parent.Key}), map[string]any{
		"status": "in_progress", "include_children": true, "actor": claimActorBody(sightSeen, sightSeenTitle),
	}), http.StatusForbidden)
	actorWriteRequireStoredIssue(t, w, parent.Key, "in_progress")
	actorWriteRequireStoredIssue(t, w, child.Key, model.IssueStatusTriage)
	actorWriteRequirePartialIssue(t, response, parent.Key)
	return response
}

func actorWriteStatusRuleConflict(t *testing.T, w *actorAnswerWorld, login string, site sessionActorSite) *httptest.ResponseRecorder {
	// The existing status-change sequence-fence race: an unrelated event on the
	// named issue lands after its ancestor's real status write committed.
	parent := actorWriteNewIssue(t, w, "")
	child := actorWriteNewIssue(t, w, parent.Key)
	sequence := issueLastSeq(t, w.database, child.Key)
	originalHook := w.served.statusChangeAfterStep
	defer func() { w.served.statusChangeAfterStep = originalHook }()
	w.served.statusChangeAfterStep = func(_ context.Context, step int) {
		if step == 0 {
			actorWriteRequireStoredIssue(t, w, parent.Key, "in_progress")
			actorWriteSeedT(t, w, http.MethodPost, "/api/v1/issues/"+child.Key+"/comments", map[string]any{"body": "An unrelated writer changes the sequence between steps."}, http.StatusCreated)
		}
	}
	response := w.asOK(t, login, site.method, actorWritePath(t, site, map[string]string{"key": child.Key}), map[string]any{"status": "done", "include_parent": true, "expected_sequence": sequence}, http.StatusConflict)
	actorWriteRequireStoredIssue(t, w, parent.Key, "in_progress")
	actorWriteRequireStoredIssue(t, w, child.Key, model.IssueStatusTriage)
	actorWriteRequirePartialIssue(t, response, parent.Key)
	return response
}

func actorWriteExpectedJSON(t *testing.T, value any) any {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	return decoded
}

func actorWriteExpectSource(t *testing.T, w *actorAnswerWorld, site sessionActorSite, source any, sourcePath string) {
	t.Helper()
	field := "id"
	if site.target == "ActorAct" {
		field = "session"
	}
	for _, actor := range objectsAt(actorWriteExpectedJSON(t, source), sourcePath) {
		if actor[field] == sightHidden {
			w.expectActorAt(t, site.path, actor)
		}
	}
}

func actorWriteStoredJSON(t *testing.T, w *actorAnswerWorld, query string, args ...any) any {
	t.Helper()
	var raw []byte
	if err := w.database.Pool.QueryRow(t.Context(), query, args...).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if len(raw) == 0 {
		return nil
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func actorWriteStoredComment(t *testing.T, w *actorAnswerWorld, id string) model.Comment {
	t.Helper()
	comment, err := w.served.loadComment(t.Context(), w.database.Pool, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := hydrateCommentReplyBlocks(t.Context(), w.database.Pool, everyReader, &comment); err != nil {
		t.Fatal(err)
	}
	return comment
}

func actorWriteStoredMessage(t *testing.T, w *actorAnswerWorld, id string) model.Message {
	t.Helper()
	message, err := w.served.loadMessage(t.Context(), w.database.Pool, "", id)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.served.hydrateStoredWrittenMessage(t.Context(), w.database.Pool, &message); err != nil {
		t.Fatal(err)
	}
	if err := hydrateMessageReplyBlocks(t.Context(), w.database.Pool, everyReader, &message); err != nil {
		t.Fatal(err)
	}
	return message
}

func actorWriteStoredAsk(t *testing.T, w *actorAnswerWorld, id string, lastReply bool) any {
	t.Helper()
	ask, err := w.served.loadAsk(t.Context(), w.database.Pool, id)
	if err != nil {
		t.Fatal(err)
	}
	value := actorWriteExpectedJSON(t, ask).(map[string]any)
	if lastReply {
		author := actorWriteStoredJSON(t, w, `select author from comments where ask_id=$1 and deleted_at is null order by created_at desc,id desc limit 1`, id)
		value["last_reply"] = map[string]any{"author": author}
	}
	return value
}

// actorWriteExpectStored uses only the tested response's object identifiers.
// Every expected actor is read independently from that object's owner-store row,
// never copied from the alice response under test.
func actorWriteExpectStored(t *testing.T, w *actorAnswerWorld, site sessionActorSite, response *httptest.ResponseRecorder) {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		var rows []map[string]any
		if err := json.Unmarshal(response.Body.Bytes(), &rows); err != nil {
			t.Fatal(err)
		}
		var stored []any
		for _, row := range rows {
			stored = append(stored, actorWriteStoredJSON(t, w, `select to_jsonb(s) from architecture_sources s where project_key=$1 and repo=$2`, rlsOpen, row["repo"]))
		}
		actorWriteExpectSource(t, w, site, stored, site.path)
		return
	}
	id, _ := body["id"].(string)
	register := func(source any, path string) { actorWriteExpectSource(t, w, site, source, path) }
	switch {
	case strings.Contains(site.route, "/broadcasts"):
		stored := map[string]any{"author": actorWriteStoredJSON(t, w, `select author from broadcasts where id=$1`, id)}
		var recipients []any
		for _, value := range body["recipients"].([]any) {
			row := value.(map[string]any)
			message := row["message"].(map[string]any)
			entry := map[string]any{"message": actorWriteStoredMessage(t, w, message["id"].(string))}
			var replies []any
			if listed, ok := row["replies"].([]any); ok {
				for _, reply := range listed {
					replies = append(replies, actorWriteStoredMessage(t, w, reply.(map[string]any)["id"].(string)))
				}
			}
			entry["replies"] = replies
			recipients = append(recipients, entry)
		}
		stored["recipients"] = recipients
		register(stored, site.path)
	case body["message_id"] != nil:
		stored := actorWriteStoredJSON(t, w, `select to_jsonb(d) from message_deliveries d where message_id=$1 and attempt=$2`, body["message_id"], int(body["attempt"].(float64)))
		register(stored, site.path)
	case strings.Contains(site.route, "/comments"):
		register(actorWriteStoredComment(t, w, id), site.path)
	case strings.Contains(site.route, "/messages"):
		register(actorWriteStoredMessage(t, w, id), site.path)
	case strings.Contains(site.route, "/approval-requests"):
		if strings.HasPrefix(site.path, "$.ask.") {
			ask := body["ask"].(map[string]any)
			register(actorWriteStoredAsk(t, w, ask["id"].(string), strings.Contains(site.path, ".last_reply.")), strings.Replace(site.path, "$.ask.", "$.", 1))
		} else {
			artifact, err := w.served.loadArtifact(t.Context(), w.database.Pool, body["artifact_id"].(string))
			if err != nil {
				t.Fatal(err)
			}
			register(artifact, site.path)
		}
	case strings.Contains(site.route, "/asks"):
		register(actorWriteStoredAsk(t, w, id, strings.Contains(site.path, ".last_reply.")), site.path)
	case strings.Contains(site.route, "/reviews") || strings.Contains(site.route, "/plan-reviews"):
		actor := actorWriteStoredJSON(t, w, `select actor from artifact_reviews where id=$1`, id)
		register(map[string]any{"actor": actor}, site.path)
	case strings.Contains(site.route, "/edits") || strings.HasSuffix(site.route, "/versions"):
		version := body
		path := site.path
		if value, ok := body["version"].(map[string]any); ok {
			version = value
			path = strings.Replace(path, "$.version.", "$.", 1)
		}
		authors := actorWriteStoredJSON(t, w, `select authors from artifact_versions where artifact_id=$1 and number=$2`, w.values["actorWriteArtifact"], int(version["number"].(float64)))
		register(map[string]any{"authors": authors}, path)
	case strings.HasSuffix(site.route, "/artifacts") || strings.HasSuffix(site.route, "/artifacts/{id}"):
		artifactID := id
		path := site.path
		if value, ok := body["artifact"].(map[string]any); ok {
			artifactID = value["id"].(string)
			path = strings.Replace(path, "$.artifact.", "$.", 1)
		}
		if strings.HasPrefix(site.path, "$.version.") {
			version := body["version"].(map[string]any)
			authors := actorWriteStoredJSON(t, w, `select authors from artifact_versions where artifact_id=$1 and number=$2`, artifactID, int(version["number"].(float64)))
			register(map[string]any{"authors": authors}, strings.Replace(site.path, "$.version.", "$.", 1))
		} else {
			artifact, err := w.served.loadArtifact(t.Context(), w.database.Pool, artifactID)
			if err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(site.path, "$.artifact.versions[]") {
				var versions []any
				for _, value := range body["artifact"].(map[string]any)["versions"].([]any) {
					number := int(value.(map[string]any)["number"].(float64))
					authors := actorWriteStoredJSON(t, w, `select authors from artifact_versions where artifact_id=$1 and number=$2`, artifactID, number)
					versions = append(versions, map[string]any{"authors": authors})
				}
				register(map[string]any{"versions": versions}, path)
			} else {
				register(artifact, path)
			}
		}
	case strings.Contains(site.route, "/handoffs"):
		author := actorWriteStoredJSON(t, w, `select author from handoffs where id=$1`, id)
		register(map[string]any{"author": author}, site.path)
	case strings.Contains(site.route, "/results"):
		row := body
		path := site.path
		if result, ok := body["result"].(map[string]any); ok {
			row = result
			path = strings.Replace(path, "$.result.", "$.", 1)
		}
		resultID, _ := row["id"].(string)
		if resultID == "" {
			resultID = body["result_id"].(string)
		}
		stored := actorWriteStoredJSON(t, w, `select jsonb_build_object('actor',r.actor,'retracted',(select jsonb_build_object('actor',x.actor) from check_result_retractions x where x.result_id=r.id)) from check_results r where r.id=$1`, resultID)
		if strings.HasSuffix(site.route, "/retract") {
			register(stored.(map[string]any)["retracted"], site.path)
		} else {
			register(stored, path)
		}
	case strings.Contains(site.route, "/priorities"):
		node, held, err := prioritystore.Read(t.Context(), w.database.Pool, id)
		if err != nil {
			t.Fatal(err)
		}
		if !held {
			t.Fatalf("the probe's priority %s is absent", id)
		}
		register(priorityFrom(node), site.path)
	case strings.Contains(site.route, "/session-groups"):
		register(actorWriteStoredJSON(t, w, `select to_jsonb(g) from delivery_session_groups g where id=$1`, id), site.path)
	case strings.Contains(site.route, "/architecture"):
		if items, ok := body["items"].([]any); ok {
			var stored []any
			for _, item := range items {
				stored = append(stored, actorWriteStoredJSON(t, w, `select to_jsonb(s) from architecture_sources s where project_key=$1 and repo=$2`, rlsOpen, item.(map[string]any)["repo"]))
			}
			register(map[string]any{"items": stored}, site.path)
		} else {
			register(actorWriteStoredJSON(t, w, `select to_jsonb(s) from architecture_sources s where project_key=$1 and repo=$2`, rlsOpen, body["repo"]), site.path)
		}
	case strings.Contains(site.route, "/spec-sources"):
		register(actorWriteStoredJSON(t, w, `select to_jsonb(s) from spec_sources s where project_key=$1 and repo=$2`, rlsOpen, body["repo"]), site.path)
	case strings.Contains(site.route, "/legion/daemon"):
		setting, err := legion.GetSettings(t.Context(), w.database.Pool, rlsOpen)
		if err != nil {
			t.Fatal(err)
		}
		register(setting, site.path)
	case strings.HasSuffix(site.route, "/settings/delivery"):
		setting, err := delivery.GetSettings(t.Context(), w.database.Pool)
		if err != nil {
			t.Fatal(err)
		}
		register(setting, site.path)
	case strings.HasSuffix(site.route, "/deploys"):
		deploy := body
		path := site.path
		if value, ok := body["deploy"].(map[string]any); ok {
			deploy = value
			path = strings.Replace(path, "$.deploy.", "$.", 1)
		}
		actor := actorWriteStoredJSON(t, w, `select recorded_by from deploys where id=$1`, deploy["id"])
		register(map[string]any{"recorded_by": actor}, path)
	case strings.Contains(site.route, "/going"):
		author := actorWriteStoredJSON(t, w, `select author from going_requests where id=$1`, id)
		register(map[string]any{"author": author}, site.path)
	case strings.Contains(site.route, "/issues"):
		if strings.HasPrefix(site.path, "$.changed[]") {
			for _, value := range body["changed"].([]any) {
				entry := value.(map[string]any)
				issue, err := w.served.loadIssue(t.Context(), w.database.Pool, entry["key"].(string))
				if err != nil {
					t.Fatal(err)
				}
				register(issue, strings.Replace(site.path, "$.changed[].issue.", "$.", 1))
			}
		} else {
			row := body
			path := site.path
			if issue, ok := body["issue"].(map[string]any); ok {
				row = issue
				path = strings.Replace(path, "$.issue.", "$.", 1)
			}
			key, _ := row["key"].(string)
			if key == "" {
				key = w.values["actorWriteClaimIssue"]
			}
			issue, err := w.served.loadIssue(t.Context(), w.database.Pool, key)
			if err != nil {
				t.Fatal(err)
			}
			register(issue, path)
		}
	default:
		t.Fatalf("no stored-object expectation source for %s %s", site.method, site.route)
	}
}

func actorWritePriorApproval(t *testing.T, w *actorAnswerWorld) uploadedArtifact {
	t.Helper()
	document := actorWriteSeedDocument(t, w, "/api/v1/issues/"+w.issue, "prior-approval-"+uuid.NewString()+".md", "# Notes\n\nA passage the sweep reads.\n")
	awaitSettled(t, w.database, document.Artifact.ID)
	w.personT(t, rlsOwner, http.MethodPost, "/api/v1/artifacts/"+document.Artifact.ID+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated)
	actorWriteSeedT(t, w, http.MethodPost, "/api/v1/artifacts/"+document.Artifact.ID+"/edits", map[string]any{"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "A genuinely new passage needing re-approval."}}}, http.StatusOK)
	awaitSettled(t, w.database, document.Artifact.ID)
	return document
}

func actorWriteArtifactForSite(t *testing.T, w *actorAnswerWorld, site sessionActorSite) uploadedArtifact {
	t.Helper()
	if strings.Contains(site.path, ".approval.by") && site.target == "Actor" && !strings.Contains(site.route, "/projects/") {
		issue := actorWriteNewIssue(t, w, "")
		document := actorWriteSeedDocument(t, w, "/api/v1/issues/"+issue.Key, "plan.md", "# Notes\n\nA passage the sweep reads.\n")
		awaitSettled(t, w.database, document.Artifact.ID)
		tour := &routeTour{database: w.database}
		actorWriteSeedT(t, w, http.MethodPost, "/api/v1/artifacts/"+document.Artifact.ID+"/plan-reviews", map[string]any{"version": tour.latestVersion(t, document.Artifact.ID)}, http.StatusCreated)
		return document
	}
	document := actorWriteNewDocument(t, w, site)
	if strings.Contains(site.path, ".approval.by") {
		w.personT(t, rlsOwner, http.MethodPost, "/api/v1/artifacts/"+document.Artifact.ID+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated)
	}
	if strings.Contains(site.path, ".approval.requested_by") {
		actorWriteSeedT(t, w, http.MethodPost, "/api/v1/artifacts/"+document.Artifact.ID+"/approval-requests", nil, http.StatusCreated)
	}
	return document
}

func actorWriteUsesKey(t *testing.T, w *actorAnswerWorld, site sessionActorSite) bool {
	t.Helper()
	name := "actorWriteKeyed:" + site.method + " " + site.route
	if cached := w.values[name]; cached != "" {
		return cached == "yes"
	}
	for _, route := range w.served.routes() {
		if route.Method == site.method && route.Pattern == site.route {
			keyed := keyedMethod(route)
			w.values[name] = "no"
			if keyed {
				w.values[name] = "yes"
			}
			return keyed
		}
	}
	t.Fatalf("write probe names an unregistered route: %s %s", site.method, site.route)
	return false
}
