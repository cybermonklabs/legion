//go:build testhooks

package documents_test

import (
	"bytes"
	"context"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const nulText = "a\x00b"

const nulPath = "a%00b"

type nulRequest struct {
	method   string
	target   string
	bearer   bool
	body     any
	form     map[string]string
	file     []byte
	fileType string
}

func (request nulRequest) Send(t *testing.T, handler http.Handler) *httptest.ResponseRecorder {
	t.Helper()
	fileType := request.fileType
	if fileType == "" {
		fileType = "text/markdown"
	}
	switch {
	case request.form != nil && request.bearer:
		bearer := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Header.Set("Authorization", "Bearer agent-token")
			handler.ServeHTTP(w, r)
		})
		return apitest.MultipartRequest(t, bearer, request.target, request.form, "notes.md", fileType, request.file, "")
	case request.form != nil:
		return apitest.MultipartRequest(t, handler, request.target, request.form, "notes.md", fileType, request.file, "alice")
	case request.bearer:
		return apitest.SessionRequest(t, handler, request.method, request.target, request.body)
	default:
		return apitest.DispatchRequest(t, handler, request.method, request.target, request.body, "alice")
	}
}

type nulFixture struct {
	issue       string
	spec        string
	block       string
	projectDoc  string
	projectSlug string
	ask         string
	comment     string
	mention     string
	direct      string
}

func newNulFixture(t *testing.T, handler http.Handler) nulFixture {
	t.Helper()
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "NUL fixture", "before\n")
	fixture := nulFixture{issue: issue.Key, spec: issue.PrimaryArtifactID}

	blocks := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, "alice")
	if blocks.Code != http.StatusOK {
		t.Fatalf("read spec blocks: status=%d body=%s", blocks.Code, blocks.Body.String())
	}
	fixture.block = apitest.DecodeBody[[]model.ArtifactBlock](t, blocks)[0].ID

	projectDoc := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects/TEST/artifacts", map[string]any{
		"name": "plan.md", "content": "# Plan\n\nbefore\n",
	}, "alice")
	if projectDoc.Code != http.StatusCreated {
		t.Fatalf("upload project document: status=%d body=%s", projectDoc.Code, projectDoc.Body.String())
	}
	uploaded := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, projectDoc)
	fixture.projectDoc, fixture.projectSlug = uploaded.Artifact.ID, uploaded.Artifact.Slug

	ask := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which one?", "options": []map[string]any{{"label": "A"}, {"label": "B"}},
		"actor": map[string]any{"kind": "session", "id": "s1"},
	})
	if ask.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", ask.Code, ask.Body.String())
	}
	fixture.ask = apitest.DecodeBody[model.Ask](t, ask).ID

	comment := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "A plain comment.",
	}, "alice")
	if comment.Code != http.StatusCreated {
		t.Fatalf("create comment: status=%d body=%s", comment.Code, comment.Body.String())
	}
	fixture.comment = apitest.DecodeBody[model.Comment](t, comment).ID

	fixture.mention = apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Can this ship?", "mentions": []map[string]any{{"target": "session:s1"}},
	})).ID
	fixture.direct = apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Targeted message.", "target": "session:s1", "delivery": "btw",
	}, "alice").ID
	return fixture
}

func nulListener(t *testing.T) *httptest.Server {
	t.Helper()
	listener, _ := apitest.NewBroadcastListener(t, `[{"session_id":"s1","title":"planner","capabilities":["btw","aside","steer"],"last_seen":1}]`)
	return listener
}

// Every route that stores caller text refuses a U+0000 in any text field it takes, before it
// writes anything: 400 NUL_CHARACTER naming the field, rather than the 500 of the statement
// PostgreSQL refuses. The input layer makes the check once, for a JSON body's every string and
// member name, a multipart upload's every field and its markdown file, and every path and query
// parameter, so each row below is a route and one of its text fields.
func TestEveryStoringRouteRefusesANulInItsText(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		EnvoyURL: nulListener(t).URL, Settle: time.Hour,
	})
	f := newNulFixture(t, handler)
	testserver.SettledCommentDeliveries(t, database, f.mention)
	testserver.AwaitBackgroundWrites(t, served)
	testserver.AwaitRelayAndOutboxIdle(t, database)
	session := func(id string) map[string]any { return map[string]any{"kind": "session", "id": id} }
	issue := "/api/v1/issues/" + f.issue
	spec := "/api/v2/artifacts/" + f.spec
	projectDoc := "/api/v2/artifacts/" + f.projectDoc
	ask := "/api/v1/asks/" + f.ask
	cutoff := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	before := apitest.DatabaseFingerprint(t, database)

	for _, row := range []struct {
		name    string
		request nulRequest
		field   string
	}{
		{"create project: name", nulRequest{method: http.MethodPost, target: "/api/v1/projects", body: map[string]any{"key": "NUL", "name": nulText}}, "name"},
		{"mint agent token: name", nulRequest{method: http.MethodPost, target: "/api/v1/me/agent-tokens", body: map[string]any{"name": nulText}}, "name"},
		{"set default repository: repo", nulRequest{method: http.MethodPut, target: "/api/v1/projects/TEST/default-repository", body: map[string]any{"repo": nulText}}, "repo"},
		{"set architecture source: branch", nulRequest{method: http.MethodPut, target: "/api/v1/projects/TEST/architecture-sources/acme/widgets", body: map[string]any{"branch": nulText}}, "branch"},

		{"create issue: title", nulRequest{method: http.MethodPost, target: "/api/v1/issues", body: map[string]any{"project": "TEST", "title": nulText}}, "title"},
		{"create issue: spec", nulRequest{method: http.MethodPost, target: "/api/v1/issues", body: map[string]any{"project": "TEST", "title": "Spec with a NUL", "spec": nulText}}, "spec"},
		{"create issue: label", nulRequest{method: http.MethodPost, target: "/api/v1/issues", body: map[string]any{"project": "TEST", "title": "Label with a NUL", "labels": []string{"ok", nulText}}}, "labels[1]"},
		{"create issue: components reason", nulRequest{method: http.MethodPost, target: "/api/v1/issues", body: map[string]any{"project": "TEST", "title": "Reason with a NUL", "components": map[string]any{"mode": "none", "reason": nulText}}}, "components.reason"},
		{"create issue: actor id", nulRequest{method: http.MethodPost, target: "/api/v1/issues", bearer: true, body: map[string]any{"project": "TEST", "title": "Actor with a NUL", "actor": session(nulText)}}, "actor.id"},
		{"create issue: actor origin", nulRequest{method: http.MethodPost, target: "/api/v1/issues", bearer: true, body: map[string]any{"project": "TEST", "title": "Origin with a NUL", "actor": map[string]any{"kind": "session", "id": "s1", "origin": map[string]any{"cwd": nulText}}}}, "actor.origin.cwd"},

		{"update issue: title", nulRequest{method: http.MethodPatch, target: issue, body: map[string]any{"title": nulText}}, "title"},
		{"update issue: label", nulRequest{method: http.MethodPatch, target: issue, body: map[string]any{"labels": []string{nulText}}}, "labels[0]"},
		{"update issue: route", nulRequest{method: http.MethodPatch, target: issue, body: map[string]any{"route": "session:" + nulText}}, "route"},
		{"update issue: external link", nulRequest{method: http.MethodPatch, target: issue, body: map[string]any{"external_links": []map[string]any{{"url": "https://example.com/" + nulText}}}}, "external_links[0].url"},
		{"update issue: components reason", nulRequest{method: http.MethodPatch, target: issue, body: map[string]any{"components": map[string]any{"mode": "none", "reason": nulText}}}, "components.reason"},
		{"claim issue: actor id", nulRequest{method: http.MethodPost, target: issue + "/claim", bearer: true, body: map[string]any{"actor": session(nulText)}}, "actor.id"},
		{"unsubscribe session: session id", nulRequest{method: http.MethodDelete, target: issue + "/subscribers/" + nulPath}, "path parameter session_id"},
		{"read state: dismissed", nulRequest{method: http.MethodPut, target: "/api/v1/me/issues/" + f.issue + "/state", body: map[string]any{"dismissed": []string{nulText}}}, "dismissed[0]"},

		{"post message: body", nulRequest{method: http.MethodPost, target: issue + "/messages", body: map[string]any{"body": nulText}}, "body"},
		{"post message: actor id", nulRequest{method: http.MethodPost, target: issue + "/messages", bearer: true, body: map[string]any{"body": "hi", "actor": session(nulText)}}, "actor.id"},
		{"retry message delivery: actor id", nulRequest{method: http.MethodPost, target: "/api/v1/messages/" + f.direct + "/deliveries", bearer: true, body: map[string]any{"delivery": "btw", "actor": session(nulText)}}, "actor.id"},
		{"reply to message: body", nulRequest{method: http.MethodPost, target: "/api/v1/messages/" + f.direct + "/reply", bearer: true, body: map[string]any{"actor": session("s1"), "attempt": 1, "body": nulText}}, "body"},
		{"reply to message: error", nulRequest{method: http.MethodPost, target: "/api/v1/messages/" + f.direct + "/reply", bearer: true, body: map[string]any{"actor": session("s1"), "attempt": 1, "error": nulText}}, "error"},
		{"message a session: body", nulRequest{method: http.MethodPost, target: "/api/v1/agents/s1/messages", body: map[string]any{"body": nulText, "delivery": "btw"}}, "body"},
		{"message a session: session id", nulRequest{method: http.MethodPost, target: "/api/v1/agents/" + nulPath + "/messages", body: map[string]any{"body": "hi", "delivery": "btw"}}, "path parameter session_id"},
		{"broadcast: body", nulRequest{method: http.MethodPost, target: "/api/v1/broadcasts", body: map[string]any{"body": nulText, "delivery": "btw", "session_ids": []string{"s1"}}}, "body"},
		{"agent state: session id", nulRequest{method: http.MethodPut, target: "/api/v1/me/agents/" + nulPath + "/state", body: map[string]any{"cleared_before": cutoff}}, "path parameter session_id"},

		{"open ask: question", nulRequest{method: http.MethodPost, target: issue + "/asks", body: map[string]any{"question": nulText}}, "question"},
		{"open ask: option label", nulRequest{method: http.MethodPost, target: issue + "/asks", body: map[string]any{"question": "Which?", "options": []map[string]any{{"label": "A"}, {"label": nulText}}}}, "options[1].label"},
		{"open ask: option description", nulRequest{method: http.MethodPost, target: issue + "/asks", body: map[string]any{"question": "Which?", "options": []map[string]any{{"label": "A", "description": nulText}}}}, "options[0].description"},
		{"open ask: actor id", nulRequest{method: http.MethodPost, target: issue + "/asks", bearer: true, body: map[string]any{"question": "Which?", "actor": session(nulText)}}, "actor.id"},
		{"open document ask: question", nulRequest{method: http.MethodPost, target: projectDoc + "/asks", body: map[string]any{"question": nulText}}, "question"},
		{"edit ask: question", nulRequest{method: http.MethodPatch, target: ask, body: map[string]any{"question": nulText}}, "question"},
		{"edit ask: option label", nulRequest{method: http.MethodPatch, target: ask, body: map[string]any{"options": []map[string]any{{"label": nulText}}}}, "options[0].label"},
		{"answer ask: text", nulRequest{method: http.MethodPost, target: ask + "/answer", body: map[string]any{"selected": []string{"A"}, "text": nulText, "expected_edited_at": nil}}, "text"},
		{"resolve ask: reason", nulRequest{method: http.MethodPost, target: ask + "/resolve", body: map[string]any{"kind": "retracted", "reason": nulText}}, "reason"},
		{"follow ask: session id", nulRequest{method: http.MethodPut, target: ask + "/followers/" + nulPath}, "path parameter session_id"},

		{"comment: body", nulRequest{method: http.MethodPost, target: issue + "/comments", body: map[string]any{"body": nulText}}, "body"},
		{"comment: suggestion", nulRequest{method: http.MethodPost, target: issue + "/comments", body: map[string]any{"body": "Suggest", "anchor": map[string]any{"artifact": "spec", "quote": "before"}, "suggestion": map[string]any{"replace_with": nulText}}}, "suggestion.replace_with"},
		{"comment: actor id", nulRequest{method: http.MethodPost, target: issue + "/comments", bearer: true, body: map[string]any{"body": "hi", "actor": session(nulText)}}, "actor.id"},
		{"document comment: body", nulRequest{method: http.MethodPost, target: projectDoc + "/comments", body: map[string]any{"body": nulText}}, "body"},
		{"edit comment: body", nulRequest{method: http.MethodPatch, target: "/api/v1/comments/" + f.comment, body: map[string]any{"body": nulText}}, "body"},
		{"resolve comment: actor id", nulRequest{method: http.MethodPost, target: "/api/v1/comments/" + f.comment + "/resolve", bearer: true, body: map[string]any{"actor": session(nulText)}}, "actor.id"},
		{"retry mention delivery: actor id", nulRequest{method: http.MethodPost, target: "/api/v1/comments/" + f.mention + "/deliveries", bearer: true, body: map[string]any{"target": "session:s1", "delivery": "btw", "actor": session(nulText)}}, "actor.id"},
		{"reply to mention: body", nulRequest{method: http.MethodPost, target: "/api/v1/comments/" + f.mention + "/reply", bearer: true, body: map[string]any{"actor": session("s1"), "attempt": 1, "body": nulText}}, "body"},

		{"upload issue document: name", nulRequest{method: http.MethodPost, target: "/api/v2/issues/" + f.issue + "/artifacts", body: map[string]any{"name": nulText, "content": "# Notes\n"}}, "name"},
		{"upload issue document: content", nulRequest{method: http.MethodPost, target: "/api/v2/issues/" + f.issue + "/artifacts", body: map[string]any{"name": "notes.md", "content": nulText}}, "content"},
		{"upload issue document: summary", nulRequest{method: http.MethodPost, target: "/api/v2/issues/" + f.issue + "/artifacts", body: map[string]any{"name": "notes.md", "content": "# Notes\n", "summary": nulText}}, "summary"},
		{"upload issue document: actor id", nulRequest{method: http.MethodPost, target: "/api/v2/issues/" + f.issue + "/artifacts", bearer: true, body: map[string]any{"name": "notes.md", "content": "# Notes\n", "actor": session(nulText)}}, "actor.id"},
		{"upload issue file: name", nulRequest{method: http.MethodPost, target: "/api/v2/issues/" + f.issue + "/artifacts", form: map[string]string{"name": nulText}, file: []byte("# Notes\n")}, "name"},
		{"upload issue file: summary", nulRequest{method: http.MethodPost, target: "/api/v2/issues/" + f.issue + "/artifacts", form: map[string]string{"name": "notes.md", "summary": nulText}, file: []byte("# Notes\n")}, "summary"},
		{"upload issue file: markdown", nulRequest{method: http.MethodPost, target: "/api/v2/issues/" + f.issue + "/artifacts", form: map[string]string{"name": "notes.md"}, file: []byte(nulText)}, "file"},
		{"upload issue file: actor id", nulRequest{method: http.MethodPost, target: issue + "/artifacts", bearer: true, form: map[string]string{"name": "notes.md", "actor": `{"kind":"session","id":"a\u0000b"}`}, file: []byte("# Notes\n")}, "actor.id"},
		{"upload issue file on v2: actor id", nulRequest{method: http.MethodPost, target: "/api/v2/issues/" + f.issue + "/artifacts", bearer: true, form: map[string]string{"name": "notes.md", "actor": `{"kind":"session","id":"a\u0000b"}`}, file: []byte("# Notes\n")}, "actor.id"},
		{"upload project document: content", nulRequest{method: http.MethodPost, target: "/api/v2/projects/TEST/artifacts", body: map[string]any{"name": "other.md", "content": nulText}}, "content"},
		{"upload project file: markdown", nulRequest{method: http.MethodPost, target: "/api/v2/projects/TEST/artifacts", form: map[string]string{"name": "other.md"}, file: []byte(nulText)}, "file"},

		{"edit document: replace", nulRequest{method: http.MethodPost, target: spec + "/edits", body: map[string]any{"ops": []map[string]any{{"op": "replace", "find": "before", "with": nulText}}}}, "ops[0].with"},
		{"edit document: insert", nulRequest{method: http.MethodPost, target: spec + "/edits", body: map[string]any{"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": nulText}}}}, "ops[0].markdown"},
		{"edit document: retype attribute", nulRequest{method: http.MethodPost, target: spec + "/edits", body: map[string]any{"ops": []map[string]any{{"op": "retype", "block": f.block, "type": "callout", "attributes": map[string]any{"title": nulText}}}}}, "ops[0].attributes.title"},
		{"edit document: summary", nulRequest{method: http.MethodPost, target: spec + "/edits", body: map[string]any{"summary": nulText, "ops": []map[string]any{{"op": "replace", "find": "before", "with": "after"}}}}, "summary"},
		{"edit issue document by slug", nulRequest{method: http.MethodPost, target: issue + "/artifacts/spec/edits", body: map[string]any{"ops": []map[string]any{{"op": "replace", "find": "before", "with": nulText}}}}, "ops[0].with"},
		{"edit project document by slug", nulRequest{method: http.MethodPost, target: "/api/v1/projects/TEST/artifacts/" + f.projectSlug + "/edits", body: map[string]any{"ops": []map[string]any{{"op": "replace", "find": "before", "with": nulText}}}}, "ops[0].with"},
		{"name version: summary", nulRequest{method: http.MethodPost, target: spec + "/versions", body: map[string]any{"summary": nulText}}, "summary"},
		{"name issue document version by slug", nulRequest{method: http.MethodPost, target: issue + "/artifacts/spec/versions", body: map[string]any{"summary": nulText}}, "summary"},
		{"name project document version by slug", nulRequest{method: http.MethodPost, target: "/api/v1/projects/TEST/artifacts/" + f.projectSlug + "/versions", body: map[string]any{"summary": nulText}}, "summary"},
		{"rebuild document: markdown", nulRequest{method: http.MethodPost, target: spec + "/rebuilds", body: map[string]any{"markdown": nulText}}, "markdown"},
		{"review document: reason", nulRequest{method: http.MethodPost, target: spec + "/reviews", body: map[string]any{"state": "changes_requested", "reason": nulText}}, "reason"},
		{"request approval: summary", nulRequest{method: http.MethodPost, target: spec + "/approval-requests", body: map[string]any{"summary": nulText}}, "summary"},
	} {
		t.Run(row.name, func(t *testing.T) {
			request := row.request.method + " " + row.request.target
			response := row.request.Send(t, handler)
			apitest.AssertRefusal(t, request, response.Code, response.Body.Bytes(), "NUL_CHARACTER", row.field)
			after := apitest.DatabaseFingerprint(t, database)
			apitest.AssertUnchanged(t, request, before, after)
			before = after
		})
	}
}

// A path or query parameter reaches a query as a read's text too, where PostgreSQL refuses a NUL as
// it refuses one written, so a read refuses it the same way.
func TestAReadRefusesANulInItsParameters(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "NUL reads", "before\n")
	for _, row := range []struct {
		target string
		field  string
	}{
		{"/api/v1/issues/" + issue.Key + "%00", "path parameter key"},
		{"/api/v1/issues/" + issue.Key + "/artifacts/" + nulPath, "path parameter slug"},
		{"/api/v1/issues?label=" + nulPath, "query parameter label"},
		{"/api/v1/search?q=" + nulPath + "cd", "query parameter q"},
	} {
		t.Run(row.target, func(t *testing.T) {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, row.target, nil, "alice")
			apitest.AssertRefusal(t, "GET "+row.target, response.Code, response.Body.Bytes(), "NUL_CHARACTER", row.field)
		})
	}
}

// Text that is not UTF-8 is refused like a U+0000, and for the same reason: PostgreSQL's text
// cannot hold it (invalid byte sequence for encoding "UTF8"). JSON cannot carry it, since decoding
// writes each invalid byte as U+FFFD, so it reaches only the channels the JSON check does not read:
// a path or query parameter, whose query failed with a 500, and a multipart upload's fields, its
// markdown file and a binary file part's Content-Type, which the upload stores as the artifact's
// type. Each failed with a 500 or, for the markdown file, panicked the document writer and dropped
// the connection. A markdown file stores no part header, so its Content-Type is not checked.
func TestCallerTextThatIsNotUTF8IsRefused(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Not UTF-8", "before\n")
	testserver.AwaitBackgroundWrites(t, served)
	artifacts := "/api/v1/issues/" + issue.Key + "/artifacts"
	for _, row := range []struct {
		name    string
		request nulRequest
		field   string
	}{
		{"read a document: slug", nulRequest{method: http.MethodGet, target: artifacts + "/a%FFb"}, "path parameter slug"},
		{"search: query", nulRequest{method: http.MethodGet, target: "/api/v1/search?q=ab%FFcd"}, "query parameter q"},
		{"upload a file: name", nulRequest{method: http.MethodPost, target: artifacts, form: map[string]string{"name": "notes\xff.md"}, file: []byte("# Notes\n")}, "name"},
		{"upload a file: markdown", nulRequest{method: http.MethodPost, target: artifacts, form: map[string]string{"name": "notes.md"}, file: []byte("# a\xffb\n")}, "file"},
		{"upload a file: binary part's Content-Type", nulRequest{method: http.MethodPost, target: artifacts, form: map[string]string{"name": "blob.bin"}, file: []byte{1, 2, 3}, fileType: "application/octet-stream; x=\"a\xffb\""}, "file Content-Type"},
	} {
		t.Run(row.name, func(t *testing.T) {
			request := row.request.method + " " + row.request.target
			before := apitest.DatabaseFingerprint(t, database)
			response := row.request.Send(t, handler)
			apitest.AssertRefusal(t, request, response.Code, response.Body.Bytes(), "INVALID_UTF8", row.field)
			apitest.AssertUnchanged(t, request, before, apitest.DatabaseFingerprint(t, database))
		})
	}
	markdown := apitest.MultipartRequest(t, handler, artifacts, map[string]string{"name": "typed.md"}, "typed.md", "text/markdown; x=\"a\xffb\"", []byte("# Typed\n"), "alice")
	if markdown.Code != http.StatusCreated {
		t.Fatalf("a markdown file whose part Content-Type holds 0xFF: status=%d body=%s, want 201 as on main", markdown.Code, markdown.Body.String())
	}
}

// A refusal names the field it refuses without sending the caller's U+0000 back: a multipart field
// whose own name spells one (RFC 2231's name* form, x%00y) is named with the six characters
// \u0000, as a JSON member name or a query parameter name holding one is.
func TestARefusalSendsBackNoNul(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Field name NUL", "before\n")
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("name", "r.md"); err != nil {
		t.Fatal(err)
	}
	field, err := writer.CreatePart(textproto.MIMEHeader{"Content-Disposition": {"form-data; name*=UTF-8''x%00y"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := field.Write([]byte("v\x00")); err != nil {
		t.Fatal(err)
	}
	file, err := writer.CreatePart(textproto.MIMEHeader{"Content-Disposition": {`form-data; name="file"; filename="r.md"`}, "Content-Type": {"text/markdown"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write([]byte("# ok\n")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", &body)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	apitest.AssertRefusal(t, "upload with a field named x\\u0000y", response.Code, response.Body.Bytes(), "NUL_CHARACTER", `x\u0000y`)
}

// A credential decision's or lookup's typed code is relayed to the secrets broker, which reads it
// against its own PostgreSQL, and Dispatch is the only caller of those routes: a code holding a NUL
// is refused here and never relayed.
func TestTheCredentialRelayRefusesANulBeforeTheBroker(t *testing.T) {
	t.Parallel()
	rig := apitest.NewFakeBrokerRig(t)
	handler := testserver.NewCredentialTestHandler(t, rig.Server.URL)
	for _, target := range []string{
		"/api/v1/credential-requests/rec1/approve",
		"/api/v1/credential-requests/rec1/deny",
		"/api/v1/credential-requests/machine-lookup",
	} {
		t.Run(target, func(t *testing.T) {
			before := rig.Calls
			response := apitest.DispatchRequest(t, handler, http.MethodPost, target, map[string]any{"code": nulText}, "alice")
			apitest.AssertRefusal(t, "POST "+target, response.Code, response.Body.Bytes(), "NUL_CHARACTER", "code")
			if rig.Calls != before {
				t.Errorf("POST %s relayed the code to the broker", target)
			}
		})
	}
}

// A browser's edit reaches the live document as a Yjs update, past every route's check, so it can
// put a U+0000 into the document's text: typed or pasted into a paragraph, into an ask block's
// question, or into text a comment anchors on. Text Dispatch takes from the tree to store carries
// it as U+FFFD, what CommonMark reads it as: settlement writes the version, indexes the ask and
// refreshes the anchor's quote, and agents go on editing and versioning the document. Stored as it
// is, the character fails settlement every time it runs, and every edit or named version of the
// document with it.
func TestABrowsersNulLeavesTheDocumentVersionable(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		spec   string
		anchor string
		edit   func(tree *pmdoc.Node)
	}{
		{
			name: "paragraph",
			spec: "before\n",
			edit: func(tree *pmdoc.Node) { tree.Children[0].Children[0].Text += nulText },
		},
		{
			name: "ask question",
			spec: "before\n\n:::ask{#q1 urgency=\"med\"}\nWhich one?\n\n- A\n- B\n:::\n",
			edit: func(tree *pmdoc.Node) { tree.Children[1].Children[0].Children[0].Text = "Which " + nulText + "?" },
		},
		{
			name:   "anchored text",
			spec:   "before\n",
			anchor: "before",
			edit:   func(tree *pmdoc.Node) { tree.Children[0].Children[0].Text = "bef" + nulText + "ore" },
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			documentService, handler, database := testserver.BrowserDocumentService(t)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Browser NUL", test.spec)
			if test.anchor != "" {
				if comment := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
					"body": "On this.", "anchor": map[string]any{"artifact": "spec", "quote": test.anchor},
				}, "alice"); comment.Code != http.StatusCreated {
					t.Fatalf("anchor a comment: status=%d body=%s", comment.Code, comment.Body.String())
				}
			}
			peer := apitest.ConnectBrowserPeer(t, documentService, issue.PrimaryArtifactID)
			peer.Edit(t, func(tree *pmdoc.Node) error {
				test.edit(tree)
				return nil
			})
			peer.Barrier(t)
			peer.CloseAndWait(t)

			var versions, owed int
			if err := database.Pool.QueryRow(context.Background(), `
				select (select count(*) from artifact_versions where artifact_id = $1),
					(select count(*) from doc_settlements_pending where artifact_id = $1)
			`, issue.PrimaryArtifactID).Scan(&versions, &owed); err != nil {
				t.Fatalf("read the document's settlement: %v", err)
			}
			if versions != 2 || owed != 0 {
				t.Fatalf("after the browser's edit the document has %d versions and owes %d settlements, want 2 and 0", versions, owed)
			}
			text := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"?include=text", nil, "alice")
			markdown := apitest.DecodeBody[struct {
				Markdown string `json:"markdown"`
			}](t, text).Markdown
			if strings.IndexByte(markdown, 0) >= 0 || !strings.Contains(markdown, "a\uFFFDb") {
				t.Fatalf("GET ?include=text = %q, want the NUL written as U+FFFD", markdown)
			}
			if test.name == "ask question" {
				asks := apitest.DecodeBody[[]model.Ask](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/asks", nil, "alice"))
				if len(asks) != 1 || asks[0].Question != "Which a\uFFFDb?" {
					t.Fatalf("indexed asks = %+v, want the block's question with U+FFFD", asks)
				}
			}
			if test.anchor != "" {
				comments := apitest.DecodeBody[[]model.Comment](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/comments", nil, "alice"))
				if len(comments) != 1 || comments[0].Anchor == nil || comments[0].Anchor.Quote != "befa\uFFFDbore" {
					t.Fatalf("comments = %+v, want the anchor's quote refreshed with U+FFFD", comments)
				}
			}
			if edit := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
				"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "An agent's line."}},
			}, "alice"); edit.Code != http.StatusOK {
				t.Fatalf("agent edit: status=%d body=%s", edit.Code, edit.Body.String())
			}
			if named := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/versions", map[string]any{
				"summary": "Named.",
			}, "alice"); named.Code != http.StatusCreated {
				t.Fatalf("named version: status=%d body=%s", named.Code, named.Body.String())
			}
		})
	}
}

// A hand-built client can set a block's id to text holding a U+0000, which an ask row cannot
// store. Settlement mints such an id again as it mints a missing one, so the document settles: the
// ask is indexed under the new id and the version holds no NUL.
func TestABlockIDHoldingANulIsMintedAgain(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		spec string
	}{
		{"ask block", "before\n\n:::ask{#q1 urgency=\"med\"}\nWhich one?\n\n- A\n- B\n:::\n"},
		{"callout", "before\n\n:::callout{#c1 kind=\"note\"}\ninside\n:::\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			documentService, handler, database := testserver.BrowserDocumentService(t)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Crafted block id", test.spec)
			peer := apitest.ConnectBrowserPeer(t, documentService, issue.PrimaryArtifactID)
			peer.Edit(t, func(tree *pmdoc.Node) error {
				tree.Children[1].Attrs.BlockID = pmdoc.Some("x" + nulText)
				return nil
			})
			peer.Barrier(t)
			peer.CloseAndWait(t)

			var versions, owed int
			var markdown string
			if err := database.Pool.QueryRow(context.Background(), `
				select (select count(*) from artifact_versions where artifact_id = $1),
					(select count(*) from doc_settlements_pending where artifact_id = $1),
					(select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1)
			`, issue.PrimaryArtifactID).Scan(&versions, &owed, &markdown); err != nil {
				t.Fatalf("read the document's settlement: %v", err)
			}
			if versions != 2 || owed != 0 || strings.IndexByte(markdown, 0) >= 0 || strings.Contains(markdown, "{#x") {
				t.Fatalf("after the crafted id: %d versions, %d settlements owed, latest version %q; want 2, 0 and a minted id", versions, owed, markdown)
			}
			if test.name == "ask block" {
				asks := apitest.DecodeBody[[]model.Ask](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/asks?state=open", nil, "alice"))
				if len(asks) != 1 || asks[0].BlockID == nil || strings.IndexByte(*asks[0].BlockID, 0) >= 0 || asks[0].Question != "Which one?" {
					t.Fatalf("open asks = %+v, want the block's ask under a minted id", asks)
				}
			}
			if edit := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
				"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "An agent's line."}},
			}, "alice"); edit.Code != http.StatusOK {
				t.Fatalf("agent edit: status=%d body=%s", edit.Code, edit.Body.String())
			}
		})
	}
}

// The browser editor keeps the id a pasted typed block's `#id` names, which its parser reads up to
// a quote, `#`, `.`, `<`, `=`, `>`, a backtick, `}` or whitespace, so `q:1` and `décision` are ids it
// makes. PostgreSQL stores them, so settlement keeps them: an ask pasted under one is indexed under
// it, takes its answer, and stays that one answered ask through the browser's next edit. Minting
// such an id again would leave the answered row behind and index the block as a fresh open ask, the
// question the human already answered back in their inbox.
func TestABlockIDTheEditorKeepsFromAPasteSurvivesSettlement(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"q:1", "décision"} {
		t.Run(id, func(t *testing.T) {
			documentService, handler, database := testserver.BrowserDocumentService(t)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Pasted block id", "before\n")
			pasted, err := pmdoc.Parse(":::ask{#pasted urgency=\"med\"}\nWhich one?\n\n- A\n- B\n:::\n")
			if err != nil {
				t.Fatal(err)
			}
			pasted.Children[0].Attrs.BlockID = pmdoc.Some(id)
			peer := apitest.ConnectBrowserPeer(t, documentService, issue.PrimaryArtifactID)
			peer.Edit(t, func(tree *pmdoc.Node) error {
				tree.Children = append(tree.Children, pasted.Children...)
				return nil
			})
			peer.Barrier(t)
			peer.CloseAndWait(t)
			asks := apitest.DecodeBody[[]model.Ask](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/asks", nil, "alice"))
			if len(asks) != 1 || asks[0].BlockID == nil || *asks[0].BlockID != id || asks[0].State != "open" {
				t.Fatalf("after the paste, asks = %s; want one open ask under %q", describeAsks(asks), id)
			}
			if answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+asks[0].ID+"/answer", map[string]any{
				"selected": []string{"A"},
			}, "alice"); answered.Code != http.StatusOK {
				t.Fatalf("answer the pasted ask: status=%d body=%s", answered.Code, answered.Body.String())
			}

			peer = apitest.ConnectBrowserPeer(t, documentService, issue.PrimaryArtifactID)
			peer.AppendToFirstParagraph(t, " more")
			peer.Barrier(t)
			peer.CloseAndWait(t)
			asks = apitest.DecodeBody[[]model.Ask](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/asks", nil, "alice"))
			if len(asks) != 1 || asks[0].BlockID == nil || *asks[0].BlockID != id || asks[0].State != "answered" {
				t.Fatalf("after the next browser edit, asks = %s; want the one answered ask under %q", describeAsks(asks), id)
			}
			var markdown string
			if err := database.Pool.QueryRow(context.Background(), `
				select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1
			`, issue.PrimaryArtifactID).Scan(&markdown); err != nil {
				t.Fatalf("read the latest version: %v", err)
			}
			if !strings.Contains(markdown, "{#"+id+" ") {
				t.Fatalf("latest version = %q, want the ask written under %q", markdown, id)
			}
		})
	}
}

// The browser editor gives a server attribute no default (proof-editor's writtenDefault), so an
// ask block it pastes holds each of them as undefined, and y-prosemirror writes every attribute a
// new node holds into the live document, an undefined one too, which the room reads as null: the
// pasted block arrives with `state` null although the schema's default for it is `open`. The
// server writes a server attribute into a block or nobody does, so such
// a null reads as the block not holding the attribute: the room takes the paste, every read serves
// the block with none of the server's attributes, and settlement opens its ask and stores a version
// holding none of them either.
func TestAnAskBlockPastedWithNullServerAttributesIsTaken(t *testing.T) {
	t.Parallel()
	documentService, handler, database := testserver.BrowserDocumentService(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Pasted ask", "before\n")
	pasted, err := pmdoc.Parse(":::ask{#pasted urgency=\"med\" multiple=\"false\"}\nWhich one?\n\n- A\n- B\n:::\n")
	if err != nil {
		t.Fatal(err)
	}
	attributes, _ := pmdoc.BlockTypeAttributes("ask")
	peer := apitest.ConnectBrowserPeer(t, documentService, issue.PrimaryArtifactID)
	peer.Transact(t, func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		tree, err := pmdoc.ReadInTransaction(txn, fragment)
		if err != nil {
			return err
		}
		tree.Children = append(tree.Children, pasted.Children...)
		if err := pmdoc.Update(txn, fragment, tree); err != nil {
			return err
		}
		children := fragment.Children()
		ask, ok := children[len(children)-1].(*crdt.YXmlElement)
		if !ok || ask.NodeName != "ask" {
			return fmt.Errorf("the pasted block is %T, want the ask element", children[len(children)-1])
		}
		for _, attribute := range attributes {
			if attribute.Server {
				ask.SetAttributeValue(txn, attribute.Name, nil)
			}
		}
		return nil
	})
	peer.Barrier(t)
	const opener = `:::ask{#pasted urgency="med" multiple="false"}`
	artifact := "/api/v2/artifacts/" + issue.PrimaryArtifactID
	for _, read := range []string{"?include=text", "?include=blocks"} {
		if response := apitest.DispatchRequest(t, handler, http.MethodGet, artifact+read, nil, "alice"); response.Code != http.StatusOK {
			t.Fatalf("GET %s of the pasted document = %d %s, want 200", read, response.Code, response.Body.String())
		}
	}
	apitest.RequireLiveText(t, handler, issue.PrimaryArtifactID, opener+"\nWhich one?")

	peer.CloseAndWait(t)
	asks := apitest.DecodeBody[[]model.Ask](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/asks", nil, "alice"))
	if len(asks) != 1 || asks[0].BlockID == nil || *asks[0].BlockID != "pasted" || asks[0].State != "open" {
		t.Fatalf("after the paste's settlement, asks = %s; want one open ask under %q", describeAsks(asks), "pasted")
	}
	apitest.RequireLiveText(t, handler, issue.PrimaryArtifactID, `#pasted state="open"`)
	var markdown string
	if err := database.Pool.QueryRow(context.Background(), `
		select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, issue.PrimaryArtifactID).Scan(&markdown); err != nil {
		t.Fatalf("read the latest version: %v", err)
	}
	if !strings.Contains(markdown, opener+"\n") {
		t.Fatalf("latest version = %q, want the pasted block with none of the server's attributes", markdown)
	}
	apitest.RequireNoAnswerAttributes(t, "the version the paste's settlement stored", markdown)
}

func describeAsks(asks []model.Ask) string {
	described := make([]string, 0, len(asks))
	for _, ask := range asks {
		blockID := "<none>"
		if ask.BlockID != nil {
			blockID = *ask.BlockID
		}
		described = append(described, fmt.Sprintf("{block %q, %s}", blockID, ask.State))
	}
	return "[" + strings.Join(described, " ") + "]"
}

// While a browser's block id holding a U+0000 is live and settlement has not yet minted it again,
// a comment or an ask anchored inside that block is pinned to no block, as one spanning top-level
// blocks is, rather than storing an id its row cannot hold.
func TestAnAnchorInABlockWhoseLiveIDHoldsANulIsUnpinned(t *testing.T) {
	t.Parallel()
	documentService, handler, _ := testserver.BrowserDocumentService(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Unsettled NUL id", "before\n")
	peer := apitest.ConnectBrowserPeer(t, documentService, issue.PrimaryArtifactID)
	testcleanup.Add(t, peer.Close)
	peer.Edit(t, func(tree *pmdoc.Node) error {
		tree.Children[0].Attrs.BlockID = pmdoc.Some("x" + nulText)
		return nil
	})
	peer.Barrier(t)
	anchor := map[string]any{"artifact": "spec", "quote": "before"}

	comment := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "On this.", "anchor": anchor,
	}, "alice")
	if comment.Code != http.StatusCreated {
		t.Fatalf("comment anchored in the block: status=%d body=%s", comment.Code, comment.Body.String())
	}
	if created := apitest.DecodeBody[model.Comment](t, comment); created.Anchor == nil || created.Anchor.BlockID != nil {
		t.Fatalf("comment anchor = %+v, want it pinned to no block", created.Anchor)
	}
	ask := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "This one?", "anchor": anchor, "actor": apitest.SessionActor(),
	})
	if ask.Code != http.StatusCreated {
		t.Fatalf("ask anchored in the block: status=%d body=%s", ask.Code, ask.Body.String())
	}
	if created := apitest.DecodeBody[model.Ask](t, ask); created.Anchor == nil || created.Anchor.BlockID != nil {
		t.Fatalf("ask anchor = %+v, want it pinned to no block", created.Anchor)
	}
}

// While a browser's block id holding a U+0000 is live, before settlement mints it again, every read
// serves it as U+FFFD, as it serves the character in text, and a named version is stored with it
// so. A typed block writes its id bare, `#` and the id, beside the attributes it writes quoted.
// If this test fails because it is brittle, delete it.
func TestABlockIDHoldingANulIsServedAndVersionedAsAReplacementCharacter(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		spec  string
		block int
	}{
		{"paragraph", "before\n", 0},
		{"callout", "before\n\n:::callout{#c1 kind=\"note\"}\ninside\n:::\n", 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			documentService, handler, _ := testserver.BrowserDocumentService(t)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Unsettled NUL id", test.spec)
			peer := apitest.ConnectBrowserPeer(t, documentService, issue.PrimaryArtifactID)
			testcleanup.Add(t, peer.Close)
			peer.Edit(t, func(tree *pmdoc.Node) error {
				tree.Children[test.block].Attrs.BlockID = pmdoc.Some("x" + nulText)
				return nil
			})
			peer.Barrier(t)
			artifact := "/api/v2/artifacts/" + issue.PrimaryArtifactID
			for _, read := range []string{"?include=text", "?include=blocks"} {
				response := apitest.DispatchRequest(t, handler, http.MethodGet, artifact+read, nil, "alice")
				if response.Code != http.StatusOK || bytes.Contains(response.Body.Bytes(), []byte(`\u0000`)) {
					t.Errorf("GET %s = %d %s, want 200 serving no U+0000", read, response.Code, response.Body.String())
				}
			}
			blocks := apitest.DispatchRequest(t, handler, http.MethodGet, artifact+"?include=blocks", nil, "alice")
			if !bytes.Contains(blocks.Body.Bytes(), []byte(`"xa`+"\uFFFD"+`b"`)) {
				t.Errorf("GET ?include=blocks = %s, want the block listed under xa\\uFFFDb", blocks.Body.String())
			}
			if named := apitest.DispatchRequest(t, handler, http.MethodPost, artifact+"/versions", map[string]any{
				"summary": "Named.",
			}, "alice"); named.Code != http.StatusCreated {
				t.Errorf("named version: status=%d body=%s", named.Code, named.Body.String())
			}
		})
	}
}

// Every read serves a U+0000 a browser left in the document as U+FFFD, so text is matched against
// that text too, however a caller names what it read: a quote anchors a comment and finds a
// replace's target, and a `# Title` quote and a `heading:` anchor find their heading. Text holding
// the U+0000 itself is refused at the input layer.
func TestAQuoteMatchesABrowsersNulAsEveryReadServesIt(t *testing.T) {
	t.Parallel()
	documentService, handler, _ := testserver.BrowserDocumentService(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Quote over a NUL", "# Plan\n\nbefore\n")
	peer := apitest.ConnectBrowserPeer(t, documentService, issue.PrimaryArtifactID)
	peer.Edit(t, func(tree *pmdoc.Node) error {
		tree.Children[0].Children[0].Text = "Pl" + nulText + "an"
		tree.Children[1].Children[0].Text = "bef" + nulText + "ore"
		return nil
	})
	peer.Barrier(t)
	peer.CloseAndWait(t)
	const heading, served = "Pla\uFFFDban", "befa\uFFFDbore"
	artifact := "/api/v2/artifacts/" + issue.PrimaryArtifactID
	text := apitest.DecodeBody[struct {
		Markdown string `json:"markdown"`
	}](t, apitest.DispatchRequest(t, handler, http.MethodGet, artifact+"?include=text", nil, "alice"))
	if want := "# " + heading + "\n\n" + served + "\n"; text.Markdown != want {
		t.Fatalf("GET ?include=text = %q, want %q", text.Markdown, want)
	}

	comment := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "On this.", "anchor": map[string]any{"artifact": "spec", "quote": served},
	}, "alice")
	if comment.Code != http.StatusCreated {
		t.Fatalf("comment anchored on the served text: status=%d body=%s", comment.Code, comment.Body.String())
	}
	if created := apitest.DecodeBody[model.Comment](t, comment); created.Anchor == nil || created.Anchor.Quote != served {
		t.Fatalf("comment anchor = %+v, want the quote %q", created.Anchor, served)
	}
	for _, op := range []map[string]any{
		{"op": "insert", "after": "heading:" + heading, "markdown": "Under the heading anchor."},
		{"op": "insert", "after": "# " + heading, "markdown": "Under the heading quote."},
		{"op": "replace", "find": served, "with": "after"},
	} {
		if edit := apitest.DispatchRequest(t, handler, http.MethodPost, artifact+"/edits", map[string]any{
			"ops": []map[string]any{op},
		}, "alice"); edit.Code != http.StatusOK {
			t.Errorf("%s at %v: status=%d body=%s", op["op"], op, edit.Code, edit.Body.String())
		}
	}
}
