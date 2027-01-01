//go:build testhooks

package delivery_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type retiredThread struct {
	what       string
	document   string
	root       model.Comment
	replyRoute string
	written    apitest.VersionsAndUpdates
}

type retiredThreads struct {
	handler  http.Handler
	database *store.Store
	threads  []retiredThread
}

func newRetiredThreads(t *testing.T, resolved bool) retiredThreads {
	t.Helper()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "A spec.\n")
	notes := testserver.UploadIssueDocument(t, handler, issue.Key, "notes.md", "Notes on the census.\n")
	decisions := apitest.SeedDecisionsDocument(t, database, deps.Docs.(*docs.Service), issue.Key, "# Decisions\n\n## Transport\n\nHTTP it is.\n")
	design := testserver.CreateProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n")

	issueComments := "/api/v1/issues/" + issue.Key + "/comments"
	designComments := "/api/v1/artifacts/" + design.ID + "/comments"
	fixture := retiredThreads{handler: handler, database: database}
	for _, thread := range []struct {
		what, document, route, artifact, quote string
	}{
		{"notes.md of the issue", notes.ID, issueComments, notes.ID, "census"},
		{"decisions.md of the issue", decisions, issueComments, "decisions-md", "HTTP it is"},
		{"project document Design notes", design.ID, designComments, design.Slug, "notes"},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodPost, thread.route, map[string]any{
			"body": "Which census?", "anchor": map[string]string{"artifact": thread.artifact, "quote": thread.quote},
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("a comment on a quote of %s: status=%d body=%s", thread.what, response.Code, response.Body.String())
		}
		root := apitest.DecodeBody[model.Comment](t, response)
		if resolved {
			if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+root.ID+"/resolve", nil, "alice"); response.Code != http.StatusOK {
				t.Fatalf("resolve the thread on %s before its retirement: status=%d body=%s", thread.what, response.Code, response.Body.String())
			}
		}
		apitest.RetireTestDocument(t, database, thread.document)
		fixture.threads = append(fixture.threads, retiredThread{
			what: thread.what, document: thread.document, root: root, replyRoute: thread.route,
			written: apitest.ReadDocumentWrites(t, database, thread.document),
		})
	}
	return fixture
}

func (f retiredThreads) Taken(t *testing.T, thread retiredThread, action string, want int, response *httptest.ResponseRecorder) bool {
	t.Helper()
	if response.Code != want {
		t.Errorf("%s, on the thread in the retired %s: status=%d body=%s, want %d: the thread takes it and its margin record skips the retired document (docs.Service.ProjectMark)",
			action, thread.what, response.Code, response.Body.String(), want)
		return false
	}
	apitest.Unwritten(t, f.database, thread.document, action+", on the thread in the retired "+thread.what+",", thread.written)
	return true
}

func (f retiredThreads) commentRow(t *testing.T, id string) (bool, string) {
	t.Helper()
	var resolved bool
	var body string
	if err := f.database.Pool.QueryRow(context.Background(), `select resolved, body from comments where id = $1`, id).Scan(&resolved, &body); err != nil {
		t.Fatalf("read comment %s: %v", id, err)
	}
	return resolved, body
}

func TestAThreadInARetiredDocumentResolvesAndWritesTheDocumentNothing(t *testing.T) {
	t.Parallel()
	f := newRetiredThreads(t, false)
	for _, thread := range f.threads {
		if !f.Taken(t, thread, "the resolve", http.StatusOK,
			apitest.DispatchRequest(t, f.handler, http.MethodPost, "/api/v1/comments/"+thread.root.ID+"/resolve", nil, "alice")) {
			continue
		}
		if resolved, _ := f.commentRow(t, thread.root.ID); !resolved {
			t.Errorf("after the resolve the thread in the retired %s reads open, want resolved", thread.what)
		}
	}
}

func TestAThreadInARetiredDocumentReopensAndWritesTheDocumentNothing(t *testing.T) {
	t.Parallel()
	f := newRetiredThreads(t, true)
	for _, thread := range f.threads {
		if !f.Taken(t, thread, "the reopen", http.StatusOK,
			apitest.DispatchRequest(t, f.handler, http.MethodPost, "/api/v1/comments/"+thread.root.ID+"/reopen", nil, "alice")) {
			continue
		}
		if resolved, _ := f.commentRow(t, thread.root.ID); resolved {
			t.Errorf("after the reopen the thread in the retired %s reads resolved, want open", thread.what)
		}
	}
}

func TestACommentOfAThreadInARetiredDocumentTakesAnEditAndWritesTheDocumentNothing(t *testing.T) {
	t.Parallel()
	f := newRetiredThreads(t, false)
	for _, thread := range f.threads {
		for _, version := range []string{"v1", "v2"} {
			edited := "Which census, the corpus one? (" + version + ")"
			if !f.Taken(t, thread, "the "+version+" edit of its root", http.StatusOK,
				apitest.DispatchRequest(t, f.handler, http.MethodPatch, "/api/"+version+"/comments/"+thread.root.ID, map[string]any{"body": edited}, "alice")) {
				continue
			}
			if _, body := f.commentRow(t, thread.root.ID); body != edited {
				t.Errorf("after the %s edit the root of the thread in the retired %s reads %q, want %q", version, thread.what, body, edited)
			}
		}
		saved := "Which census, the corpus one? (v2 body)"
		_, etag := testserver.CommentBodyRead(t, f.handler, thread.root.ID)
		if !f.Taken(t, thread, "the v2 save of its root's body", http.StatusOK,
			apitest.PutCommentBody(t, f.handler, thread.root.ID, []string{etag}, map[string]any{"body": saved})) {
			continue
		}
		if _, body := f.commentRow(t, thread.root.ID); body != saved {
			t.Errorf("after the v2 save of its body the root of the thread in the retired %s reads %q, want %q", thread.what, body, saved)
		}
	}
}

func TestAReplyToAThreadInARetiredDocumentIsTakenAndWritesTheDocumentNothing(t *testing.T) {
	t.Parallel()
	f := newRetiredThreads(t, false)
	for _, thread := range f.threads {
		response := apitest.DispatchRequest(t, f.handler, http.MethodPost, thread.replyRoute, map[string]any{
			"body": "The corpus one.", "reply_to": thread.root.ID,
		}, "alice")
		if !f.Taken(t, thread, "a reply through POST "+thread.replyRoute, http.StatusCreated, response) {
			continue
		}
		reply := apitest.DecodeBody[model.Comment](t, response)
		var replyTo string
		if err := f.database.Pool.QueryRow(context.Background(), `select coalesce(reply_to::text, '') from comments where id = $1`, reply.ID).Scan(&replyTo); err != nil || replyTo != thread.root.ID {
			t.Errorf("the reply to the thread in the retired %s is stored replying to %q (%v), want its root %s", thread.what, replyTo, err, thread.root.ID)
		}
	}
}

func TestARewordOfABlockAskInARetiredDocumentIsRefusedAsAnEditOfItIs(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	documents := deps.Docs.(*docs.Service)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "A spec.\n")
	const notesQuestion, decisionsQuestion = "Should the census print the corpus size?", "Should the census print its run time?"
	notes := testserver.UploadIssueDocument(t, handler, issue.Key, "notes.md", "Notes.\n\n"+
		":::ask{#n1 urgency=\"low\" multiple=\"false\"}\n"+notesQuestion+"\n\n- Yes: Print it.\n- No: Leave it out.\n:::\n")
	decisions := apitest.SeedDecisionsDocument(t, database, documents, issue.Key, "# Decisions\n\n"+
		":::ask{#d1 urgency=\"low\" multiple=\"false\"}\n"+decisionsQuestion+"\n\n- Yes: Print it.\n- No: Leave it out.\n:::\n")
	apitest.SettleIssue(t, documents, issue.Key)

	for _, reword := range []struct {
		what, document, block, question, askID, code string
	}{
		{"notes.md of the issue", notes.ID, "n1", notesQuestion, apitest.BlockAskID(t, handler, issue.Key, "n1"), "DOCUMENT_RETIRED"},
		{"decisions.md of the issue", decisions, "d1", decisionsQuestion, apitest.BlockAskID(t, handler, issue.Key, "d1"), apicode.DecisionsAreNodes.V1Name()},
	} {
		apitest.RetireTestDocument(t, database, reword.document)
		before := apitest.ReadDocumentWrites(t, database, reword.document)

		response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+reword.askID, map[string]any{
			"question": reword.question + " Say why.",
		}, "alice")
		body := response.Body.String()
		if response.Code != http.StatusConflict || apitest.ResponseCode(t, response) != reword.code {
			t.Errorf("PATCH /api/v1/asks/%s, the ask's block %s in the retired %s: status=%d body=%s, want 409 %s",
				reword.askID, reword.block, reword.what, response.Code, body, reword.code)
		}
		if ask := testserver.ReadBlockAsk(t, handler, reword.askID); ask.Question != reword.question {
			t.Errorf("after the refused reword the ask of block %s reads %q, want %q", reword.block, ask.Question, reword.question)
		}
		apitest.Unwritten(t, database, reword.document, "the refused reword of block "+reword.block+" in the retired "+reword.what, before)
	}
}

type retiredRefusal struct {
	what, route   string
	body          map[string]any
	document      string
	code          string
	beforeRequest func()
}

func refusedOnRetired(t *testing.T, handler http.Handler, database *store.Store, writes []retiredRefusal) {
	t.Helper()
	for _, write := range writes {
		before := apitest.ReadDocumentWrites(t, database, write.document)
		if write.beforeRequest != nil {
			write.beforeRequest()
		}
		response := apitest.DispatchRequest(t, handler, http.MethodPost, write.route, write.body, "alice")
		body := response.Body.String()
		if response.Code != http.StatusConflict || apitest.ResponseCode(t, response) != write.code {
			t.Errorf("%s, POST %s: status=%d body=%s, want 409 %s", write.what, write.route, response.Code, body, write.code)
		}
		apitest.Unwritten(t, database, write.document, write.what, before)
	}
}

func TestANamedVersionOfARetiredDocumentIsRefusedAndWritesNoVersion(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "A spec.\n")
	notes := testserver.UploadIssueDocument(t, handler, issue.Key, "notes.md", "Notes on the census.\n")
	decisions := apitest.SeedDecisionsDocument(t, database, deps.Docs.(*docs.Service), issue.Key, "# Decisions\n\n## Transport\n\nHTTP it is.\n")
	design := testserver.CreateProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n")
	for _, document := range []string{notes.ID, decisions, design.ID} {
		apitest.RetireTestDocument(t, database, document)
	}

	named := map[string]any{"summary": "Named once the document was retired."}
	refusedOnRetired(t, handler, database, []retiredRefusal{
		{what: "a named version of the retired notes.md by its id", route: "/api/v1/artifacts/" + notes.ID + "/versions", body: named, document: notes.ID, code: "DOCUMENT_RETIRED"},
		{what: "a named version of the retired notes.md by its slug", route: "/api/v1/issues/" + issue.Key + "/artifacts/" + notes.Slug + "/versions", body: named, document: notes.ID, code: "DOCUMENT_RETIRED"},
		{what: "a named version of the retired decisions.md by its id", route: "/api/v1/artifacts/" + decisions + "/versions", body: named, document: decisions, code: apicode.DecisionsAreNodes.V1Name()},
		{what: "a named version of the retired decisions.md by its slug", route: "/api/v1/issues/" + issue.Key + "/artifacts/decisions-md/versions", body: named, document: decisions, code: apicode.DecisionsAreNodes.V1Name()},
		{what: "a named version of the retired project document by its slug", route: "/api/v1/projects/CORE/artifacts/" + design.Slug + "/versions", body: named, document: design.ID, code: "DOCUMENT_RETIRED"},
	})
}

func TestARebuildOfARetiredDocumentIsRefusedAndWritesNothing(t *testing.T) {
	t.Parallel()
	var broken *apitest.InvalidLoadOnceStore
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		Settle: time.Hour,
		Persistence: func(database *store.Store) docs.VersionedStore {
			broken = &apitest.InvalidLoadOnceStore{VersionedStore: docs.NewPgVersioned(database), Invalid: make(map[string]bool)}
			return broken
		},
	})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "A spec.\n")
	notes := testserver.UploadIssueDocument(t, handler, issue.Key, "notes.md", "Notes on the census.\n")
	decisions := apitest.SeedDecisionsDocument(t, database, deps.Docs.(*docs.Service), issue.Key, "# Decisions\n\n## Transport\n\nHTTP it is.\n")
	for _, document := range []string{notes.ID, decisions} {
		apitest.RetireTestDocument(t, database, document)
	}

	failLoad := func(document string) func() { return func() { broken.FailNextLoad(document) } }
	supplied := map[string]any{"markdown": "Rebuilt once the document was retired.\n"}
	refusedOnRetired(t, handler, database, []retiredRefusal{
		{what: "a rebuild of the retired notes.md from its latest version", route: "/api/v1/artifacts/" + notes.ID + "/rebuild", body: map[string]any{}, document: notes.ID, code: "DOCUMENT_RETIRED", beforeRequest: failLoad(notes.ID)},
		{what: "a rebuild of the retired notes.md from supplied markdown", route: "/api/v1/artifacts/" + notes.ID + "/rebuild", body: supplied, document: notes.ID, code: "DOCUMENT_RETIRED", beforeRequest: failLoad(notes.ID)},
		{what: "a rebuild of the retired decisions.md from supplied markdown", route: "/api/v1/artifacts/" + decisions + "/rebuild", body: supplied, document: decisions, code: apicode.DecisionsAreNodes.V1Name(), beforeRequest: failLoad(decisions)},
	})
}
