//go:build testhooks

package documents_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const deletedDecisionsBlock = "keep_the_store"

type deletedSubjectKind int

const (
	deletedIssueDocument deletedSubjectKind = iota
	deletedProjectDocument
	deletedDecisionsDocument
)

type deletedSubject struct {
	kind       deletedSubjectKind
	name       string
	artifact   model.Artifact
	ref        string
	block      string
	decision   string
	ask        string
	suggestion string
	linkRef    string
	lens       string
	latest     int
}

type deletedFixture struct {
	handler   http.Handler
	database  *store.Store
	project   string
	issue     string
	issueDoc  deletedSubject
	projDoc   deletedSubject
	decisions deletedSubject
}

func askOfBlock(t *testing.T, handler http.Handler, asks, document, block string) string {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, asks, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", asks, response.Code, response.Body.String())
	}
	var rows []struct {
		ID            string `json:"id"`
		BlockID       string `json:"block_id"`
		BlockArtifact struct {
			ID string `json:"id"`
		} `json:"block_artifact"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &rows); err != nil {
		t.Fatalf("decode %s: %v; body=%s", asks, err, response.Body.String())
	}
	for _, row := range rows {
		if row.BlockID == block && row.BlockArtifact.ID == document {
			return row.ID
		}
	}
	t.Fatalf("%s lists no ask of block %s of %s: %s", asks, block, document, response.Body.String())
	return ""
}

func awaitLinked(t *testing.T, handler http.Handler, ref, linkID string) {
	t.Helper()
	testwait.UntilPolling(t, 20*time.Millisecond, "the reference index to hold the link to "+ref, func() (string, bool) {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/references?to="+url.QueryEscape(ref), nil, "alice")
		if response.Code != http.StatusOK {
			return response.Body.String(), false
		}
		return response.Body.String(), slices.ContainsFunc(apitest.DecodeBody[model.GraphReferences](t, response).Edges,
			func(edge model.GraphEdge) bool { return edgeFrom(edge, linkID) })
	})
}

func edgeFrom(edge model.GraphEdge, id string) bool {
	return edge.Node.ID == id || (edge.Node.Parent != nil && edge.Node.Parent.ID == id)
}

func newDeletedFixture(t *testing.T, key, documentDeleteFile string) *deletedFixture {
	t.Helper()
	stand := modeltest.New(t)
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		RewriteDefine:        requestkit.NewRewriteDefine(core.RewriteDefineConfig{Model: apitest.StandInModel(stand.URL), Rules: reviewer.DefaultRules}),
		DocumentsTestOptions: apitest.DocumentsTestOptions{DocumentDeleteFile: documentDeleteFile},
	})
	issue := apitest.CreateInteractionIssue(t, handler, key, "Documents a delete takes", "The spec.\n")
	f := &deletedFixture{handler: handler, database: database, project: key, issue: issue.Key}
	issueOwner, projectOwner := "/api/v1/issues/"+issue.Key, "/api/v1/projects/"+key
	build := func(kind deletedSubjectKind, owner, refOwner, name, block string) deletedSubject {
		apitest.UploadDocument(t, handler, owner, name, "# "+name+"\n\nThe first version of the design.\n")
		artifact := apitest.UploadDocument(t, handler, owner, name, apitest.DeletedDocumentText(name, block)).Artifact
		return deletedSubject{
			kind: kind, name: name, artifact: artifact, block: block,
			ref: "dispatch://" + refOwner + "/artifact/" + artifact.Slug, latest: 2,
		}
	}
	f.issueDoc = build(deletedIssueDocument, issueOwner, issue.Key, "design.md", "design_ask")
	f.projDoc = build(deletedProjectDocument, projectOwner, key, "notes.md", "notes_ask")
	documents := deps.Docs.(*docs.Service)
	decisions := apitest.SeedDecisionsDocument(t, database, documents, issue.Key,
		"# Decisions\n\n::::decision{#"+deletedDecisionsBlock+"}\nWe keep Postgres.\n::::\n")
	apitest.SettleIssue(t, documents, issue.Key)
	f.decisions = deletedSubject{kind: deletedDecisionsDocument, name: "decisions.md",
		ref: "dispatch://" + issue.Key + "/artifact/" + refs.RetiredDecisionsSlug, decision: deletedDecisionsBlock,
		artifact: model.Artifact{ID: decisions, Slug: refs.RetiredDecisionsSlug, Name: "decisions.md"}}
	testserver.AwaitSettled(t, database, f.issueDoc.artifact.ID, f.projDoc.artifact.ID, decisions)

	f.issueDoc.ask = askOfBlock(t, handler, issueOwner+"/asks", f.issueDoc.artifact.ID, f.issueDoc.block)
	f.projDoc.ask = askOfBlock(t, handler, "/api/v1/artifacts/"+f.projDoc.artifact.ID+"/asks", f.projDoc.artifact.ID, f.projDoc.block)
	suggestion := apitest.DispatchRequest(t, handler, http.MethodPost, issueOwner+"/comments", map[string]any{
		"body": "Say it plainly.", "anchor": map[string]any{"artifact": f.issueDoc.artifact.Slug, "quote": "second version"},
		"suggestion": map[string]any{"replace_with": "next version"},
	}, "alice")
	if suggestion.Code != http.StatusCreated {
		t.Fatalf("suggest a change to design.md: status=%d body=%s", suggestion.Code, suggestion.Body.String())
	}
	f.issueDoc.suggestion = apitest.DecodeBody[apitest.WrittenRecord](t, suggestion).ID
	lens := apitest.DispatchRequest(t, handler, http.MethodPost, issueOwner+"/lenses",
		map[string]any{"on": f.issueDoc.ref, "kind": graphstore.LensKindPreMortem}, "alice")
	if lens.Code != http.StatusCreated {
		t.Fatalf("invoke a pre-mortem on design.md: status=%d body=%s", lens.Code, lens.Body.String())
	}
	f.issueDoc.lens = apitest.DecodeBody[issues.LensInvokedForTest](t, lens).Address
	if comment := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+f.projDoc.artifact.ID+"/comments",
		map[string]any{"body": "The notes read well."}, "alice"); comment.Code != http.StatusCreated {
		t.Fatalf("comment on notes.md: status=%d body=%s", comment.Code, comment.Body.String())
	}
	for _, subject := range []*deletedSubject{&f.issueDoc, &f.projDoc} {
		id := subject.artifact.ID
		if review := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+id+"/reviews",
			map[string]any{"state": "approved", "reason": "It reads well."}, "alice"); review.Code != http.StatusCreated {
			t.Fatalf("review %s: status=%d body=%s", subject.name, review.Code, review.Body.String())
		}
		if mark := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/marks/document/"+id,
			map[string]any{"read_version": 1}, "alice"); mark.Code != http.StatusOK {
			t.Fatalf("mark %s read: status=%d body=%s", subject.name, mark.Code, mark.Body.String())
		}
		owner, refOwner := issueOwner, issue.Key
		if subject.kind == deletedProjectDocument {
			owner, refOwner = projectOwner, key
		}
		link := apitest.UploadDocument(t, handler, owner, "links-"+subject.name, "The design lives at "+subject.ref+".\n").Artifact
		subject.linkRef = "dispatch://" + refOwner + "/artifact/" + link.Slug
		awaitLinked(t, handler, subject.ref, link.ID)
	}
	return f
}

func (f *deletedFixture) deleteSubjects(t *testing.T) {
	t.Helper()
	apitest.MarkDeleted(t, f.database, f.issueDoc.artifact.ID, 1)
	apitest.MarkDeleted(t, f.database, f.projDoc.artifact.ID, 1)
	apitest.MarkDeleted(t, f.database, f.decisions.artifact.ID, 1)
}

var deletedRefusalOffProject = regexp.MustCompile(`\boff for project ([A-Z][A-Z0-9]*)\b`)

const deletedRestoreCommand = "dispatch artifact-restore"

func requireDeletedAnswerWithRestoreOff(t *testing.T, what, project string, response *httptest.ResponseRecorder) {
	t.Helper()
	message := apitest.RequireDeletedAnswer(t, what, response)
	if match := deletedRefusalOffProject.FindStringSubmatch(message); len(match) == 0 || match[1] != project {
		t.Errorf("%s: error = %q, want it to name project %s as off", what, message, project)
	}
	if !strings.Contains(message, "document_delete") {
		t.Errorf("%s: error = %q, want the document_delete flag", what, message)
	}
	if strings.Contains(message, deletedRestoreCommand) {
		t.Errorf("%s: error = %q, want no restore command", what, message)
	}
}

func TestADefinitionStreamStopsWhenItsDocumentIsDeleted(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, nil)
	issue := "/api/v1/issues/" + rig.Issue
	notes := apitest.UploadDocument(t, rig.Handler, issue, "notes.md", "# Notes\n\nThe store holds the held texts.\n").Artifact
	anchored := rig.AskAt(issue+"/asks", map[string]any{
		"anchor": map[string]any{"artifact": notes.Slug, "quote": "The store holds the held texts."},
	})
	type row struct {
		name, document string
		input          map[string]any
	}
	subjects := []row{
		{"document", notes.ID, map[string]any{"document": notes.ID, "words": []string{"store"}}},
		{"ask anchored to the document's words", notes.ID, map[string]any{"ask_id": anchored, "words": []string{"store"}}},
	}
	for _, subject := range rig.AsksOfDeletableDocuments() {
		subjects = append(subjects, row{subject.Name, subject.Document, map[string]any{"ask_id": subject.Ask, "words": []string{"store"}}})
	}
	for _, tt := range subjects {
		t.Run(tt.name, func(t *testing.T) {
			const definitions = "/api/v2/definitions"
			id := rig.Define("alice", tt.input).ID
			path := definitions + "/" + id + "/stream"
			writeDraft := func(meaning string) {
				t.Helper()
				_, err := rig.Database.Pool.Exec(t.Context(), `update definitions set finished_at = null, heartbeat_at = now(),
					draft = jsonb_build_object('definitions', jsonb_build_array(jsonb_build_object('words', 'store', 'meaning', $2::text)))
					where id = $1`, id, meaning)
				if err != nil {
					t.Fatal(err)
				}
			}
			writeDraft("first visible draft")
			stream := &apitest.DefinitionStreamRecorder{ResponseRecorder: httptest.NewRecorder(), OnFirstFrame: func() {
				apitest.MarkDeleted(t, rig.Database, tt.document, 1)
				writeDraft("draft after soft deletion")
			}}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			request := httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil)
			request.Header.Set("X-Dispatch-User", "alice")
			rig.Handler.ServeHTTP(stream, request)
			if body := stream.Body.String(); !strings.Contains(body, "first visible draft") || strings.Contains(body, "draft after soft deletion") {
				t.Errorf("the open stream must stop showing drafts after soft deletion, got %q", body)
			}
			requireDeletedAnswerWithRestoreOff(t, "the text route refuses the document", "RWD",
				apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/artifacts/"+tt.document+"?include=text", nil, "alice"))
			fresh := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, "alice")
			apitest.WantStatus(t, "a new stream refuses the deleted document", fresh, http.StatusNotFound)
		})
		apitest.UnmarkDeleted(t, rig.Database, tt.document)
	}
}

type deletedRoute struct {
	kinds  []deletedSubjectKind
	target func(f *deletedFixture, s deletedSubject) string
	body   func(f *deletedFixture, s deletedSubject) any
}

var (
	bothDocuments = []deletedSubjectKind{deletedIssueDocument, deletedProjectDocument}
	issueDocument = []deletedSubjectKind{deletedIssueDocument}
	projectOnly   = []deletedSubjectKind{deletedProjectDocument}
	decisionsOnly = []deletedSubjectKind{deletedDecisionsDocument}
)

func fixed(body any) func(*deletedFixture, deletedSubject) any {
	return func(*deletedFixture, deletedSubject) any { return body }
}

func byID(version, suffix string, body func(*deletedFixture, deletedSubject) any) deletedRoute {
	return deletedRoute{kinds: bothDocuments, body: body, target: func(_ *deletedFixture, s deletedSubject) string {
		return "/api/" + version + "/artifacts/" + s.artifact.ID + strings.ReplaceAll(suffix, "{block_id}", s.block)
	}}
}

func bySlug(kind deletedSubjectKind, suffix string, body func(*deletedFixture, deletedSubject) any) deletedRoute {
	return deletedRoute{kinds: []deletedSubjectKind{kind}, body: body, target: func(f *deletedFixture, s deletedSubject) string {
		owner := "/api/v1/issues/" + f.issue
		if kind == deletedProjectDocument {
			owner = "/api/v1/projects/" + f.project
		}
		return owner + "/artifacts/" + s.artifact.Slug + suffix
	}}
}

func sentAt(kinds []deletedSubjectKind, target func(f *deletedFixture, s deletedSubject) string, body func(*deletedFixture, deletedSubject) any) deletedRoute {
	return deletedRoute{kinds: kinds, target: target, body: body}
}

var (
	walkAsk = map[string]any{
		"question": "Which day does the walk end?", "options": []map[string]any{{"label": "Monday"}, {"label": "Friday"}},
	}
	walkComment = map[string]any{"body": "A comment the walk writes."}
	walkEdit    = map[string]any{"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "A line the walk adds."}}}
	walkVersion = map[string]any{"summary": "Named by the walk."}
	walkReview  = map[string]any{"state": "approved", "reason": "Approved."}
	walkDigest  = strings.Repeat("0", 64)
)

func rename(_ *deletedFixture, s deletedSubject) any {
	return map[string]any{"name": "renamed-" + s.name}
}

func upload(_ *deletedFixture, s deletedSubject) any {
	return map[string]any{"name": s.name, "content": "A text under a deleted name.\n"}
}

func anchored(body map[string]any) func(*deletedFixture, deletedSubject) any {
	return func(_ *deletedFixture, s deletedSubject) any {
		out := map[string]any{"anchor": map[string]any{"artifact": s.artifact.Slug, "quote": "which the review reads"}}
		for key, value := range body {
			out[key] = value
		}
		return out
	}
}

func issueTarget(version, suffix string) func(*deletedFixture, deletedSubject) string {
	return func(f *deletedFixture, _ deletedSubject) string {
		return "/api/" + version + "/issues/" + f.issue + suffix
	}
}

func projectTarget(version, suffix string) func(*deletedFixture, deletedSubject) string {
	return func(f *deletedFixture, _ deletedSubject) string {
		return "/api/" + version + "/projects/" + f.project + suffix
	}
}

func fixedTarget(target string) func(*deletedFixture, deletedSubject) string {
	return func(*deletedFixture, deletedSubject) string { return target }
}

var relatedText = map[string]any{"title": "The marbled " + apitest.DeletedSearchWord, "text": "The marbled " + apitest.DeletedSearchWord + " counts."}

var deletedRoutes = map[string]deletedRoute{
	"GET /api/v1/artifacts/{id}":                             byID("v1", "", nil),
	"PATCH /api/v1/artifacts/{id}":                           byID("v1", "", rename),
	"POST /api/v1/artifacts/{id}/approval-requests":          byID("v1", "/approval-requests", fixed(map[string]any{"summary": "Approve the walk."})),
	"GET /api/v1/artifacts/{id}/asks":                        byID("v1", "/asks", nil),
	"POST /api/v1/artifacts/{id}/asks":                       byID("v1", "/asks", fixed(walkAsk)),
	"GET /api/v1/artifacts/{id}/blocks":                      byID("v1", "/blocks", nil),
	"GET /api/v1/artifacts/{id}/blocks/{block_id}":           byID("v1", "/blocks/{block_id}", nil),
	"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep":     byID("v1", "/blocks/{block_id}/keep", fixed(map[string]any{"text_sha256": walkDigest})),
	"GET /api/v1/artifacts/{id}/changes":                     byID("v1", "/changes?from=1&to=2", nil),
	"GET /api/v1/artifacts/{id}/comments":                    byID("v1", "/comments", nil),
	"POST /api/v1/artifacts/{id}/comments":                   byID("v1", "/comments", fixed(walkComment)),
	"POST /api/v1/artifacts/{id}/edits":                      byID("v1", "/edits", fixed(walkEdit)),
	"GET /api/v1/artifacts/{id}/events":                      byID("v1", "/events?limit=200", nil),
	"POST /api/v1/artifacts/{id}/plan-reviews":               byID("v1", "/plan-reviews", fixed(map[string]any{"version": 1})),
	"POST /api/v1/artifacts/{id}/rebuild":                    byID("v1", "/rebuild", fixed(map[string]any{})),
	"GET /api/v1/artifacts/{id}/references":                  byID("v1", "/references", nil),
	"GET /api/v1/artifacts/{id}/reviews":                     byID("v1", "/reviews", nil),
	"POST /api/v1/artifacts/{id}/reviews":                    byID("v1", "/reviews", fixed(walkReview)),
	"GET /api/v1/artifacts/{id}/spec-form":                   byID("v1", "/spec-form", nil),
	"GET /api/v1/artifacts/{id}/subscribers":                 byID("v1", "/subscribers", nil),
	"GET /api/v1/artifacts/{id}/text":                        byID("v1", "/text", nil),
	"POST /api/v1/artifacts/{id}/versions":                   byID("v1", "/versions", fixed(walkVersion)),
	"GET /api/v1/artifacts/{id}/versions/{number}":           byID("v1", "/versions/1", nil),
	"POST /api/v1/artifacts/{id}/versions/{number}/reviews":  byID("v1", "/versions/2/reviews", fixed(walkReview)),
	"GET /api/v2/artifacts/{id}":                             byID("v2", "", nil),
	"PATCH /api/v2/artifacts/{id}":                           byID("v2", "", rename),
	"GET /api/v2/artifacts/{id}/asks":                        byID("v2", "/asks", nil),
	"GET /api/v2/artifacts/{id}/comments":                    byID("v2", "/comments", nil),
	"GET /api/v2/artifacts/{id}/events":                      byID("v2", "/events", nil),
	"GET /api/v2/artifacts/{id}/references":                  byID("v2", "/references", nil),
	"GET /api/v2/artifacts/{id}/reviews":                     byID("v2", "/reviews", nil),
	"POST /api/v2/artifacts/{id}/asks":                       byID("v2", "/asks", fixed(walkAsk)),
	"POST /api/v2/artifacts/{id}/comments":                   byID("v2", "/comments", fixed(walkComment)),
	"POST /api/v2/artifacts/{id}/reviews":                    byID("v2", "/reviews", fixed(walkReview)),
	"POST /api/v2/artifacts/{id}/edits":                      byID("v2", "/edits", fixed(walkEdit)),
	"POST /api/v2/artifacts/{id}/versions":                   byID("v2", "/versions", fixed(walkVersion)),
	"POST /api/v2/artifacts/{id}/approval-requests":          byID("v2", "/approval-requests", fixed(map[string]any{"summary": "Approve the walk."})),
	"POST /api/v2/artifacts/{id}/plan-reviews":               byID("v2", "/plan-reviews", fixed(map[string]any{"version": 1})),
	"POST /api/v2/artifacts/{id}/rebuilds":                   byID("v2", "/rebuilds", fixed(map[string]any{})),
	"GET /api/v2/artifacts/{id}/blocks/{block_id}":           byID("v2", "/blocks/{block_id}", nil),
	"GET /api/v2/artifacts/{id}/changes":                     byID("v2", "/changes?version_from=1&version_to=2", nil),
	"GET /api/v2/artifacts/{id}/spec-form":                   byID("v2", "/spec-form", nil),
	"GET /api/v2/artifacts/{id}/versions":                    byID("v2", "/versions", nil),
	"GET /api/v2/artifacts/{id}/versions/{number}":           byID("v2", "/versions/1", nil),
	"GET /api/v2/artifacts/{id}/subscribers":                 byID("v2", "/subscribers", nil),
	"DELETE /api/v2/artifacts/{id}/subscribers/{session_id}": byID("v2", "/subscribers/ses-walk-0123456789", nil),

	"GET /api/v1/issues/{key}/artifacts/{slug}":                   bySlug(deletedIssueDocument, "", nil),
	"GET /api/v1/issues/{key}/artifacts/{slug}/blocks":            bySlug(deletedIssueDocument, "/blocks", nil),
	"GET /api/v1/issues/{key}/artifacts/{slug}/text":              bySlug(deletedIssueDocument, "/text", nil),
	"GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}": bySlug(deletedIssueDocument, "/versions/1", nil),
	"POST /api/v1/issues/{key}/artifacts/{slug}/edits":            bySlug(deletedIssueDocument, "/edits", fixed(walkEdit)),
	"POST /api/v1/issues/{key}/artifacts/{slug}/versions":         bySlug(deletedIssueDocument, "/versions", fixed(walkVersion)),
	"POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert": bySlug(deletedIssueDocument, "/premortem-convert",
		fixed(map[string]any{"prevented_by": []any{}, "dry_run": true})),
	"GET /api/v1/projects/{key}/artifacts/{slug}":                   bySlug(deletedProjectDocument, "", nil),
	"GET /api/v1/projects/{key}/artifacts/{slug}/blocks":            bySlug(deletedProjectDocument, "/blocks", nil),
	"GET /api/v1/projects/{key}/artifacts/{slug}/text":              bySlug(deletedProjectDocument, "/text", nil),
	"GET /api/v1/projects/{key}/artifacts/{slug}/summary":           bySlug(deletedProjectDocument, "/summary", nil),
	"GET /api/v1/projects/{key}/artifacts/{slug}/versions/{number}": bySlug(deletedProjectDocument, "/versions/1", nil),
	"POST /api/v1/projects/{key}/artifacts/{slug}/edits":            bySlug(deletedProjectDocument, "/edits", fixed(walkEdit)),
	"POST /api/v1/projects/{key}/artifacts/{slug}/versions":         bySlug(deletedProjectDocument, "/versions", fixed(walkVersion)),

	"GET /api/v1/issues/{key}/artifacts":    sentAt(issueDocument, issueTarget("v1", "/artifacts"), nil),
	"GET /api/v2/issues/{key}/artifacts":    sentAt(issueDocument, issueTarget("v2", "/artifacts"), nil),
	"GET /api/v1/projects/{key}/artifacts":  sentAt(bothDocuments, projectTarget("v1", "/artifacts"), nil),
	"GET /api/v2/projects/{key}/artifacts":  sentAt(bothDocuments, projectTarget("v2", "/artifacts"), nil),
	"GET /api/v1/issues/{key}":              sentAt(issueDocument, issueTarget("v1", ""), nil),
	"GET /api/v2/issues/{key}":              sentAt(issueDocument, issueTarget("v2", ""), nil),
	"GET /api/v1/issues/{key}/summary":      sentAt(issueDocument, issueTarget("v1", "/summary"), nil),
	"POST /api/v1/issues/{key}/artifacts":   sentAt(issueDocument, issueTarget("v1", "/artifacts"), upload),
	"POST /api/v1/projects/{key}/artifacts": sentAt(projectOnly, projectTarget("v1", "/artifacts"), upload),
	"POST /api/v2/issues/{key}/artifacts":   sentAt(issueDocument, issueTarget("v2", "/artifacts"), upload),
	"POST /api/v2/projects/{key}/artifacts": sentAt(projectOnly, projectTarget("v2", "/artifacts"), upload),

	"POST /api/v1/comments/{id}/accept": sentAt(issueDocument, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v1/comments/" + s.suggestion + "/accept"
	}, fixed(map[string]any{})),
	"POST /api/v1/comments/{id}/reject": sentAt(issueDocument, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v1/comments/" + s.suggestion + "/reject"
	}, fixed(map[string]any{})),
	"PUT /api/v2/comments/{id}/state": sentAt(issueDocument, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v2/comments/" + s.suggestion + "/state"
	}, fixed(map[string]any{"state": "accepted"})),
	"GET /api/v1/issues/{key}/decisions": sentAt(decisionsOnly, issueTarget("v1", "/decisions"), nil),
	"GET /api/v2/issues/{key}/decisions": sentAt(decisionsOnly, issueTarget("v2", "/decisions"), nil),
	"PUT /api/v2/issues/{key}/decisions/{block_id}/state": sentAt(decisionsOnly, func(f *deletedFixture, s deletedSubject) string {
		return "/api/v2/issues/" + f.issue + "/decisions/" + s.decision + "/state"
	}, fixed(map[string]any{"state": "kept", "text_sha256": walkDigest})),
	"GET /api/v1/me/documents/{id}/read": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v1/me/documents/" + s.artifact.ID + "/read"
	}, nil),
	"PUT /api/v1/me/documents/{id}/read": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v1/me/documents/" + s.artifact.ID + "/read"
	}, fixed(map[string]any{"version": 1})),
	"GET /api/v2/me/marks/{kind}/{id}": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v2/me/marks/document/" + s.artifact.ID
	}, nil),
	"PATCH /api/v2/me/marks/{kind}/{id}": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v2/me/marks/document/" + s.artifact.ID
	}, fixed(map[string]any{"read_version": 1})),
	"GET /api/v2/me/marks": sentAt(bothDocuments, fixedTarget("/api/v2/me/marks?kind=document"), nil),
	"PATCH /api/v2/me/marks": sentAt(bothDocuments, fixedTarget("/api/v2/me/marks"), func(_ *deletedFixture, s deletedSubject) any {
		return map[string]any{"items": []map[string]any{{"kind": "document", "id": s.artifact.ID, "read_version": 1}}}
	}),
	"GET /api/v1/references/questions": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v1/references/questions?kind=artifact&id=" + s.artifact.ID
	}, nil),
	"GET /api/v1/references": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v1/references?to=" + url.QueryEscape(s.ref)
	}, nil),
	"GET /api/v2/references": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v2/references?to=" + url.QueryEscape(s.ref)
	}, nil),
	"GET /api/v1/issues/{key}/references":        sentAt(issueDocument, issueTarget("v1", "/references"), nil),
	"GET /api/v2/issues/{key}/references":        sentAt(issueDocument, issueTarget("v2", "/references"), nil),
	"GET /api/v2/issues/{key}/reference-summary": sentAt(issueDocument, issueTarget("v2", "/reference-summary"), nil),
	"GET /api/v1/block-links": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v1/block-links?from=" + url.QueryEscape(s.linkRef) + "&to=" + url.QueryEscape(s.ref)
	}, nil),
	"GET /api/v2/block-links": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v2/block-links?from=" + url.QueryEscape(s.linkRef) + "&to=" + url.QueryEscape(s.ref)
	}, nil),
	"GET /api/v1/reference-targets": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v1/reference-targets?ref=" + url.QueryEscape(s.ref)
	}, nil),
	"GET /api/v2/reference-targets": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v2/reference-targets?ref=" + url.QueryEscape(s.ref)
	}, nil),
	"GET /api/v2/nodes":                        sentAt(issueDocument, fixedTarget("/api/v2/nodes?person=alice"), nil),
	"GET /api/v1/people/{login}/nodes":         sentAt(issueDocument, fixedTarget("/api/v1/people/alice/nodes"), nil),
	"GET /api/v1/issues/{key}/comments":        sentAt(issueDocument, issueTarget("v1", "/comments"), nil),
	"GET /api/v2/issues/{key}/comments":        sentAt(issueDocument, issueTarget("v2", "/comments"), nil),
	"GET /api/v2/issues/{key}/comment-threads": sentAt(issueDocument, issueTarget("v2", "/comment-threads"), nil),
	"GET /api/v1/issues/{key}/asks":            sentAt(issueDocument, issueTarget("v1", "/asks"), nil),
	"GET /api/v2/issues/{key}/asks":            sentAt(issueDocument, issueTarget("v2", "/asks"), nil),
	"GET /api/v2/issues/{key}/ask-threads":     sentAt(issueDocument, issueTarget("v2", "/ask-threads"), nil),
	"GET /api/v1/issues/{key}/results":         sentAt(issueDocument, issueTarget("v1", "/results"), nil),
	"GET /api/v2/issues/{key}/checks":          sentAt(issueDocument, issueTarget("v2", "/checks"), nil),
	"GET /api/v1/search":                       sentAt(bothDocuments, nil, nil),
	"GET /api/v1/search/results":               sentAt(bothDocuments, nil, nil),
	"GET /api/v2/search-results":               sentAt(bothDocuments, nil, nil),
	"GET /api/v1/projects/{key}/related": sentAt(bothDocuments,
		projectTarget("v1", "/related?title=The+marbled+"+apitest.DeletedSearchWord+"&text=The+marbled+"+apitest.DeletedSearchWord+"+counts."), nil),
	"POST /api/v1/projects/{key}/related":          sentAt(bothDocuments, projectTarget("v1", "/related"), fixed(relatedText)),
	"POST /api/v2/projects/{key}/related-searches": sentAt(bothDocuments, projectTarget("v2", "/related-searches"), fixed(relatedText)),

	"PATCH /api/v1/asks/{id}": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string { return "/api/v1/asks/" + s.ask },
		fixed(map[string]any{"question": "Which store keeps the walk's records, reworded?"})),
	"PATCH /api/v2/asks/{id}": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string { return "/api/v2/asks/" + s.ask },
		fixed(map[string]any{"question": "Which store keeps the walk's records, reworded again?"})),
	"POST /api/v2/asks/{id}/rewrites": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string { return "/api/v2/asks/" + s.ask + "/rewrites" }, nil),
	"POST /api/v1/asks/{id}/instructed-rewrites": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v1/asks/" + s.ask + "/instructed-rewrites"
	},
		fixed(map[string]any{"instructions": "Make it shorter."})),
	"POST /api/v2/asks/{id}/instructed-rewrites": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v2/asks/" + s.ask + "/instructed-rewrites"
	},
		fixed(map[string]any{"instructions": "Make it shorter."})),
	"POST /api/v2/definitions": sentAt(bothDocuments, fixedTarget("/api/v2/definitions"), func(_ *deletedFixture, s deletedSubject) any {
		return map[string]any{"ask_id": s.ask, "words": []string{"store"}}
	}),
	"POST /api/v1/asks/{id}/answer": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string { return "/api/v1/asks/" + s.ask + "/answer" },
		fixed(map[string]any{"selected": []string{"Postgres"}, "expected_edited_at": nil})),
	"POST /api/v1/asks/{id}/decline": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string { return "/api/v1/asks/" + s.ask + "/decline" },
		fixed(map[string]any{"note": "The walk declines it."})),
	"POST /api/v1/asks/{id}/resolve": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string { return "/api/v1/asks/" + s.ask + "/resolve" },
		fixed(map[string]any{"kind": "resolved", "reason": "The walk resolves it."})),
	"PUT /api/v2/asks/{id}/state": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string { return "/api/v2/asks/" + s.ask + "/state" },
		fixed(map[string]any{"state": "answered", "selected": []string{"Postgres"}, "expected_edited_at": nil})),
	"POST /api/v1/issues/{key}/comments": sentAt(issueDocument, issueTarget("v1", "/comments"), anchored(map[string]any{"body": "A comment the walk anchors."})),
	"POST /api/v2/issues/{key}/comments": sentAt(issueDocument, issueTarget("v2", "/comments"), anchored(map[string]any{"body": "A comment the walk anchors."})),
	"POST /api/v1/issues/{key}/asks":     sentAt(issueDocument, issueTarget("v1", "/asks"), anchored(walkAsk)),
	"POST /api/v2/issues/{key}/asks":     sentAt(issueDocument, issueTarget("v2", "/asks"), anchored(walkAsk)),
	"GET /api/v2/lenses": sentAt(issueDocument, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v2/lenses?on=" + url.QueryEscape(s.ref)
	}, nil),
	"POST /api/v1/issues/{key}/lenses": sentAt(issueDocument, issueTarget("v1", "/lenses"), func(_ *deletedFixture, s deletedSubject) any {
		return map[string]any{"on": s.ref, "kind": "trade-off"}
	}),
	"POST /api/v2/issues/{key}/lenses": sentAt(issueDocument, issueTarget("v2", "/lenses"), func(_ *deletedFixture, s deletedSubject) any {
		return map[string]any{"on": s.ref, "kind": "trade-off"}
	}),
	"POST /api/v1/issues/{key}/nodes/{id}/findings": sentAt(issueDocument, func(f *deletedFixture, s deletedSubject) string {
		return "/api/v1/issues/" + f.issue + apitest.NodePath(s.lens, "findings")
	}, fixed(map[string]any{"text": "A finding the walk adds."})),
	"POST /api/v2/issues/{key}/nodes/{id}/findings": sentAt(issueDocument, func(f *deletedFixture, s deletedSubject) string {
		return "/api/v2/issues/" + f.issue + apitest.NodePath(s.lens, "findings")
	}, fixed(map[string]any{"text": "A finding the walk adds."})),
	"POST /api/v1/issues/{key}/risks": sentAt(issueDocument, issueTarget("v1", "/risks"), func(_ *deletedFixture, s deletedSubject) any {
		return map[string]any{"lens": s.lens, "heading": "The walk stalls.", "early_warning": "Rows stop.", "prevention": "Batch it."}
	}),
	"POST /api/v2/issues/{key}/risks": sentAt(issueDocument, issueTarget("v2", "/risks"), func(_ *deletedFixture, s deletedSubject) any {
		return map[string]any{"lens": s.lens, "heading": "The walk stalls.", "early_warning": "Rows stop.", "prevention": "Batch it."}
	}),
	"POST /api/v1/issues/{key}/nodes/{id}/state": sentAt(issueDocument, func(f *deletedFixture, s deletedSubject) string {
		return "/api/v1/issues/" + f.issue + apitest.NodePath(s.ref, "state")
	}, fixed(map[string]any{"state": graphstore.StateOvertaken})),
	"POST /api/v1/issues/{key}/nodes/{id}/settle": sentAt(issueDocument, func(f *deletedFixture, s deletedSubject) string {
		return "/api/v1/issues/" + f.issue + apitest.NodePath(s.ref, "settle")
	}, fixed(map[string]any{})),
	"PUT /api/v2/issues/{key}/nodes/{id}/state": sentAt(issueDocument, func(f *deletedFixture, s deletedSubject) string {
		return "/api/v2/issues/" + f.issue + apitest.NodePath(s.ref, "state")
	}, fixed(map[string]any{"state": graphstore.StateOvertaken})),
	"POST /api/v1/issues/{key}/nodes/{id}/pointers": sentAt(issueDocument, func(f *deletedFixture, s deletedSubject) string {
		return "/api/v1/issues/" + f.issue + apitest.NodePath(s.lens, "pointers")
	}, fixed(map[string]any{"kind": graphstore.TupleHasKind, "action": issuekit.PointerRetargetForTest, "from": graphstore.LensKindPreMortem, "to": "trade-off"})),
	"POST /api/v2/issues/{key}/nodes/{id}/pointers": sentAt(issueDocument, func(f *deletedFixture, s deletedSubject) string {
		return "/api/v2/issues/" + f.issue + apitest.NodePath(s.lens, "pointers")
	}, fixed(map[string]any{"kind": graphstore.TupleHasKind, "action": issuekit.PointerRetargetForTest, "from": graphstore.LensKindPreMortem, "to": "trade-off"})),
}

var deletedSearchTargets = map[string]string{
	"GET /api/v1/search":         "/api/v1/search?q=" + apitest.DeletedSearchWord + "&project=",
	"GET /api/v1/search/results": "/api/v1/search/results?q=" + apitest.DeletedSearchWord + "&keywords_only=true&project=",
	"GET /api/v2/search-results": "/api/v2/search-results?q=" + apitest.DeletedSearchWord + "&project=",
}

func (route deletedRoute) TargetOf(name string, f *deletedFixture, s deletedSubject) string {
	if search, ok := deletedSearchTargets[name]; ok {
		return search + f.project
	}
	return route.target(f, s)
}

func (route deletedRoute) Send(t *testing.T, name string, f *deletedFixture, s deletedSubject) *httptest.ResponseRecorder {
	t.Helper()
	method, _, _ := strings.Cut(name, " ")
	var body any
	if route.body != nil {
		body = route.body(f, s)
	}
	return apitest.DispatchRequest(t, f.handler, method, route.TargetOf(name, f, s), body, "alice")
}

func (f *deletedFixture) subjects(kinds []deletedSubjectKind) []deletedSubject {
	var subjects []deletedSubject
	for _, subject := range []deletedSubject{f.issueDoc, f.projDoc, f.decisions} {
		if slices.Contains(kinds, subject.kind) {
			subjects = append(subjects, subject)
		}
	}
	return subjects
}

type listing func(body []byte, s deletedSubject) bool

func listedIn(member string) listing {
	return func(body []byte, s deletedSubject) bool {
		var items []map[string]any
		if member == "" {
			_ = json.Unmarshal(body, &items)
		} else {
			var object map[string]json.RawMessage
			_ = json.Unmarshal(body, &object)
			_ = json.Unmarshal(object[member], &items)
		}
		return slices.ContainsFunc(items, func(item map[string]any) bool { return item["id"] == s.artifact.ID })
	}
}

func documentHit(body []byte, s deletedSubject) bool {
	var value any
	_ = json.Unmarshal(body, &value)
	var walk func(any) bool
	walk = func(node any) bool {
		switch typed := node.(type) {
		case map[string]any:
			if typed["kind"] == "document" && typed["id"] == s.artifact.ID {
				return true
			}
			for _, child := range typed {
				if walk(child) {
					return true
				}
			}
		case []any:
			return slices.ContainsFunc(typed, walk)
		}
		return false
	}
	return walk(value)
}

func decisionsListed(body []byte, s deletedSubject) bool {
	var answer struct {
		Document *string `json:"document"`
	}
	_ = json.Unmarshal(body, &answer)
	return answer.Document != nil && *answer.Document == s.ref
}

var deletedListings = map[string]struct {
	listed listing
	before bool
}{
	"GET /api/v1/issues/{key}/artifacts":           {listedIn(""), true},
	"GET /api/v2/issues/{key}/artifacts":           {listedIn("items"), true},
	"GET /api/v1/projects/{key}/artifacts":         {listedIn(""), true},
	"GET /api/v2/projects/{key}/artifacts":         {listedIn("items"), true},
	"GET /api/v1/issues/{key}":                     {listedIn("artifacts"), true},
	"GET /api/v2/issues/{key}":                     {listedIn("artifacts"), true},
	"GET /api/v1/issues/{key}/summary":             {listedIn("documents"), true},
	"GET /api/v1/issues/{key}/decisions":           {decisionsListed, true},
	"GET /api/v2/issues/{key}/decisions":           {decisionsListed, true},
	"GET /api/v2/me/marks":                         {listedIn("items"), true},
	"GET /api/v1/search":                           {documentHit, true},
	"GET /api/v1/search/results":                   {documentHit, true},
	"GET /api/v2/search-results":                   {documentHit, true},
	"GET /api/v1/projects/{key}/related":           {documentHit, true},
	"POST /api/v1/projects/{key}/related":          {documentHit, true},
	"POST /api/v2/projects/{key}/related-searches": {documentHit, true},
}

var uuidPattern = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

type deletedReadAnswer struct {
	status int
	ids    []string
	body   string
}

func deletedAnswerOf(response *httptest.ResponseRecorder) deletedReadAnswer {
	ids := uuidPattern.FindAllString(response.Body.String(), -1)
	slices.Sort(ids)
	return deletedReadAnswer{status: response.Code, ids: slices.Compact(ids), body: response.Body.String()}
}

func TestADeletedDocumentAnswersEachRouteOfTheTable(t *testing.T) {
	t.Parallel()
	f := newDeletedFixture(t, "DELW", "")
	routes := slices.Sorted(func(yield func(string) bool) {
		for route := range deletedRoutes {
			if !yield(route) {
				return
			}
		}
	})
	before := map[string]deletedReadAnswer{}
	for _, route := range routes {
		walk := deletedRoutes[route]
		for _, subject := range f.subjects(walk.kinds) {
			switch deletedDocumentAnswers[route] {
			case answerLive:
				response := walk.Send(t, route, f, subject)
				before[route+" "+subject.name] = deletedAnswerOf(response)
				if route == "GET /api/v2/lenses" {
					answer := apitest.DecodeBody[graph.NodeLensesForTest](t, response)
					if response.Code != http.StatusOK || answer.On.Address != subject.ref ||
						len(answer.Lenses) != 1 || answer.Lenses[0].Address != subject.lens {
						t.Fatalf("%s before the delete: status=%d body=%s, want 200 listing the pre-delete lens %s on %s",
							route, response.Code, response.Body.String(), subject.lens, subject.ref)
					}
				}
			case answerListed:
				response := walk.Send(t, route, f, subject)
				if listing := deletedListings[route]; listing.before && (response.Code != http.StatusOK || !listing.listed(response.Body.Bytes(), subject)) {
					t.Fatalf("%s for %s before the delete: status=%d, want 200 listing it: %s", route, subject.name, response.Code, response.Body.String())
				}
			}
		}
	}

	f.deleteSubjects(t)

	for _, route := range routes {
		walk := deletedRoutes[route]
		subjects := f.subjects(walk.kinds)
		if len(subjects) == 0 {
			t.Errorf("%s is sent for no subject of the fixture", route)
		}
		for _, subject := range subjects {
			response := walk.Send(t, route, f, subject)
			what := route + " for the deleted " + subject.name
			switch deletedDocumentAnswers[route] {
			case answer410:
				requireDeletedAnswerWithRestoreOff(t, what, f.project, response)
			case answerLive:
				was, now := before[route+" "+subject.name], deletedAnswerOf(response)
				if now.status != was.status {
					t.Errorf("%s: status=%d body=%s, want %d as for the live document: %s", what, now.status, now.body, was.status, was.body)
				}
				for _, id := range was.ids {
					if !slices.Contains(now.ids, id) {
						t.Errorf("%s no longer names %s, which it named for the live document: %s", what, id, now.body)
					}
				}
				if route == "GET /api/v2/lenses" && !apitest.JsonEqual(t, response.Body.Bytes(), was.body) {
					t.Errorf("%s changed the retained lens's data:\n  before: %s\n  after: %s", what, was.body, now.body)
				}
			case answerListed:
				if response.Code != http.StatusOK || deletedListings[route].listed(response.Body.Bytes(), subject) {
					t.Errorf("%s: status=%d body=%s, want 200 leaving it out", what, response.Code, response.Body.String())
				}
			default:
				t.Errorf("%s is classed %d, which the walk does not send", route, deletedDocumentAnswers[route])
			}
		}
	}

	for _, target := range []string{
		"/api/v1/issues/" + f.issue + "/artifacts/" + url.PathEscape(f.issueDoc.name),
		"/api/v1/issues/" + f.issue + "/artifacts/" + url.PathEscape(f.issueDoc.name) + "/text",
		"/api/v1/projects/" + f.project + "/artifacts/" + url.PathEscape(f.projDoc.name),
		"/api/v1/projects/" + f.project + "/artifacts/" + url.PathEscape(f.projDoc.name) + "/summary",
	} {
		requireDeletedAnswerWithRestoreOff(t, "GET "+target+" by the deleted document's filename", f.project,
			apitest.DispatchRequest(t, f.handler, http.MethodGet, target, nil, "alice"))
	}

	for _, subject := range []deletedSubject{f.issueDoc, f.projDoc} {
		blockRef := refs.BlockRef(subject.ref, subject.block)
		for _, version := range []string{"v1", "v2"} {
			for _, target := range []string{blockRef, fmt.Sprintf("%s@v%d", blockRef, subject.latest)} {
				path := "/api/" + version + "/references?to=" + url.QueryEscape(target)
				requireDeletedAnswerWithRestoreOff(t, "GET "+path+" for the deleted "+subject.name, f.project,
					apitest.DispatchRequest(t, f.handler, http.MethodGet, path, nil, "alice"))
			}
		}
	}
}

func TestEach410OfADeletedDocumentHoldsToItsRoutesSchema(t *testing.T) {
	t.Parallel()
	f := newDeletedFixture(t, "DELH", "")
	f.deleteSubjects(t)
	contracts := map[core.ApiVersionForTest]*testserver.TourContract{}
	for _, version := range []core.ApiVersionForTest{core.ApiV1ForTest, core.ApiV2ForTest} {
		contracts[version] = testserver.NewTourContractOf(t, version)
	}
	held := map[core.ApiVersionForTest]int{}
	for _, route := range slices.Sorted(maps.Keys(deletedRoutes)) {
		if deletedDocumentAnswers[route] != answer410 {
			continue
		}
		row, walk := testserver.TableRoute(t, route), deletedRoutes[route]
		for _, subject := range f.subjects(walk.kinds) {
			response := walk.Send(t, route, f, subject)
			apitest.RequireDeletedAnswer(t, route+" for the deleted "+subject.name, response)
			if row.Version == core.ApiV2ForTest {
				contracts[row.Version].Hold(t, row, response)
			} else {
				contracts[row.Version].HoldStatusOrDefault(t, row, response)
			}
			held[row.Version]++
		}
	}
	if held[core.ApiV1ForTest] == 0 || held[core.ApiV2ForTest] == 0 {
		t.Fatalf("the walk held %v 410 answers by API version, want some of each", held)
	}
}

func listedIDs(t *testing.T, handler http.Handler, target, member string) map[string]map[string]any {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	var items []map[string]any
	if member == "" {
		_ = json.Unmarshal(response.Body.Bytes(), &items)
	} else {
		var object map[string]json.RawMessage
		_ = json.Unmarshal(response.Body.Bytes(), &object)
		_ = json.Unmarshal(object[member], &items)
	}
	listed := map[string]map[string]any{}
	for _, item := range items {
		if id, ok := item["id"].(string); ok {
			listed[id] = item
		}
	}
	return listed
}

func requireListedDeleted(t *testing.T, what string, item map[string]any) {
	t.Helper()
	by, _ := item["deleted_by"].(map[string]any)
	_, holdsText := item["markdown"]
	if item == nil || item["deleted_at"] == nil || by["kind"] != "user" || by["id"] != "alice" || holdsText {
		t.Errorf("%s lists %v, want the deleted document with deleted_at, deleted_by user alice and no markdown", what, item)
	}
}

func TestTheListsLeaveOutADeletedDocument(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "DELL", "Lists of documents", "The spec.\n")
	issueOwner, projectOwner := "/api/v1/issues/"+issue.Key, "/api/v1/projects/DELL"
	design := apitest.UploadDocument(t, handler, issueOwner, "design.md", "# Design\n\nThe design.\n").Artifact
	notes := apitest.UploadDocument(t, handler, projectOwner, "notes.md", "# Notes\n\nThe notes.\n").Artifact
	kept := apitest.UploadDocument(t, handler, issueOwner, "kept.md", "# Kept\n\nThe kept text.\n").Artifact
	apitest.MarkDeleted(t, database, design.ID, 1)
	apitest.MarkDeleted(t, database, notes.ID, 1)

	for _, read := range []struct{ target, member string }{
		{issueOwner + "/artifacts", ""}, {"/api/v2/issues/" + issue.Key + "/artifacts", "items"},
		{projectOwner + "/artifacts", ""}, {"/api/v2/projects/DELL/artifacts", "items"},
		{issueOwner, "artifacts"}, {"/api/v2/issues/" + issue.Key, "artifacts"}, {issueOwner + "/summary", "documents"},
	} {
		listed := listedIDs(t, handler, read.target, read.member)
		if _, held := listed[design.ID]; held {
			t.Errorf("GET %s lists the deleted design.md", read.target)
		}
		if _, held := listed[notes.ID]; held {
			t.Errorf("GET %s lists the deleted notes.md", read.target)
		}
		if _, held := listed[kept.ID]; !held && !strings.HasPrefix(read.target, projectOwner) && !strings.HasPrefix(read.target, "/api/v2/projects") {
			t.Errorf("GET %s leaves out the live kept.md", read.target)
		}
	}

	v1 := listedIDs(t, handler, issueOwner+"/artifacts?include_deleted=true", "")
	requireListedDeleted(t, "the /api/v1 issue list with include_deleted=true", v1[design.ID])
	v2 := listedIDs(t, handler, "/api/v2/issues/"+issue.Key+"/artifacts?include_deleted=true&include=text", "items")
	requireListedDeleted(t, "the /api/v2 issue list with include_deleted=true&include=text", v2[design.ID])
	if text, ok := v2[kept.ID]["markdown"].(string); !ok || !strings.Contains(text, "The kept text.") {
		t.Errorf("the /api/v2 issue list with include=text gives the live kept.md %v, want its text", v2[kept.ID])
	}
	for _, read := range []struct{ target, member string }{
		{projectOwner + "/artifacts?include_deleted=true", ""}, {"/api/v2/projects/DELL/artifacts?include_deleted=true", "items"},
	} {
		listed := listedIDs(t, handler, read.target, read.member)
		requireListedDeleted(t, "GET "+read.target+" of design.md", listed[design.ID])
		requireListedDeleted(t, "GET "+read.target+" of notes.md", listed[notes.ID])
	}
	for _, read := range []struct{ target, member string }{
		{projectOwner + "/artifacts?include_deleted=true&unlinked=true", ""},
		{"/api/v2/projects/DELL/artifacts?include_deleted=true&issue=none", "items"},
	} {
		listed := listedIDs(t, handler, read.target, read.member)
		requireListedDeleted(t, "GET "+read.target+" of notes.md", listed[notes.ID])
		if _, held := listed[design.ID]; held {
			t.Errorf("GET %s lists the issue's design.md, want the project's own documents alone", read.target)
		}
	}
	for _, list := range []string{
		issueOwner + "/artifacts", projectOwner + "/artifacts",
		"/api/v2/issues/" + issue.Key + "/artifacts", "/api/v2/projects/DELL/artifacts",
	} {
		for _, value := range []string{"", "1", "yes", "TRUE", "true&include_deleted=x", "true&include_deleted=true"} {
			target := list + "?include_deleted=" + value
			refused := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
			if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || code != "INVALID_QUERY" {
				t.Errorf("GET %s: status=%d body=%s, want 400 INVALID_QUERY", target, refused.Code, refused.Body.String())
			}
		}
	}

	apitest.UnmarkDeleted(t, database, design.ID)
	if _, listed := listedIDs(t, handler, issueOwner+"/artifacts", "")[design.ID]; !listed {
		t.Error("the issue's list leaves out design.md after clearing its mark")
	}
}

func hasDocumentHit(response displaymodel.SearchResponse, id string) bool {
	return slices.ContainsFunc(response.Results, func(result displaymodel.SearchResult) bool {
		return result.Kind == "document" && result.ID == id
	})
}

func TestTheSearchArmsLeaveOutADeletedDocument(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: &apitest.FakeEmbedder{}}})
	database.TextVersionsReachMargin = apitest.AsOfReachMargin
	issue := apitest.CreateInteractionIssue(t, handler, "DELS", "Searches of a deleted document", "The spec.\n")
	document := testserver.UploadSearchDocument(t, handler, issue.Key, "field-notes.md",
		"# Field notes\n\nThe "+apitest.DeletedSearchWord+" counted the burrows.\n")

	settledCut := func() asof.Cut {
		t.Helper()
		testserver.SettleServed(t, served)
		cut := apitest.DatabaseCut(t, database)
		apitest.FillTextVersionsPast(t, database, cut)
		return cut
	}
	atTheCut := func(when string, cut asof.Cut, kinds ...string) displaymodel.SearchResponse {
		t.Helper()
		answer := apitest.SearchResponse(t, handler, url.Values{"q": {apitest.DeletedSearchWord}, "kind": kinds, core.AsOfParameterForTest: {cut.String()}}.Encode())
		if answer.Degraded != "" {
			t.Fatalf("%s the search of %v at the cut %s answered degraded %q", when, kinds, cut, answer.Degraded)
		}
		return answer
	}
	everyKindAndDocuments := [][]string{nil, {"document"}}
	find := func(when string, want bool) {
		t.Helper()
		keyword := apitest.SearchResponse(t, handler, "q="+apitest.DeletedSearchWord+"&keywords_only=true")
		if hasDocumentHit(keyword, document.ID) != want {
			t.Errorf("%s the keyword arm finds the document %t, want %t: %+v", when, !want, want, keyword.Results)
		}
		for _, kinds := range everyKindAndDocuments {
			if answer := atTheCut(when, settledCut(), kinds...); hasDocumentHit(answer, document.ID) != want {
				t.Errorf("%s the search of %v at a cut after it finds the document %t, want %t: %+v", when, kinds, !want, want, answer.Results)
			}
		}
		v2 := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/search-results?q="+apitest.DeletedSearchWord, nil, "alice")
		if v2.Code != http.StatusOK || documentHit(v2.Body.Bytes(), deletedSubject{artifact: document}) != want {
			t.Errorf("%s GET /api/v2/search-results: status=%d, finds the document %t, want %t: %s", when, v2.Code, !want, want, v2.Body.String())
		}
	}
	find("before the mark,", true)
	beforeTheMark := settledCut()
	apitest.AwaitDatabasePast(t, database, beforeTheMark.Time())
	apitest.MarkDeleted(t, database, document.ID, 1)
	find("after the mark,", false)
	for _, kinds := range everyKindAndDocuments {
		if answer := atTheCut("after the mark,", beforeTheMark, kinds...); !hasDocumentHit(answer, document.ID) {
			t.Errorf("after the mark, the search of %v at the cut before it leaves out the document, which stood then: %+v", kinds, answer.Results)
		}
	}
	apitest.UnmarkDeleted(t, database, document.ID)
	find("after clearing the mark,", true)
}

func TestTheReferenceReadsMarkADeletedDocument(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	const project = "DELF"
	issue := apitest.CreateInteractionIssue(t, handler, project, "References of a deleted document", "The spec.\n")
	owner := "/api/v1/issues/" + issue.Key
	design := apitest.UploadDocument(t, handler, owner, "design.md", apitest.DeletedDocumentText("design.md", "design_ask")).Artifact
	testserver.AwaitSettled(t, database, design.ID)
	ref := "dispatch://" + issue.Key + "/artifact/" + design.Slug
	blockRef := refs.BlockRef(ref, "design_ask")
	pinnedBlockRef := blockRef + "@v1"
	missingBlockRef := refs.BlockRef(ref, "never_held")
	link := apitest.UploadDocument(t, handler, owner, "links.md", "The design lives at "+ref+".\n").Artifact
	awaitLinked(t, handler, ref, link.ID)

	read := func(when string, deleted bool) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/references?to="+url.QueryEscape(ref), nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s GET /api/v1/references: status=%d body=%s", when, response.Code, response.Body.String())
		}
		answer := apitest.DecodeBody[model.GraphReferences](t, response)
		marked := answer.Node.DeletedAt != nil && answer.Node.DeletedBy != nil && answer.Node.DeletedBy.ID == "alice"
		if marked != deleted || (!deleted && answer.Node.DeletedBy != nil) {
			t.Errorf("%s the node of design.md is %+v, want it marked deleted %t", when, answer.Node, deleted)
		}
		if !slices.ContainsFunc(answer.Edges, func(edge model.GraphEdge) bool { return edgeFrom(edge, link.ID) }) {
			t.Errorf("%s GET /api/v1/references no longer holds the link from links.md: %s", when, response.Body.String())
		}
		for _, version := range []string{"v1", "v2"} {
			for _, trees := range []bool{false, true} {
				what := fmt.Sprintf("%s /api/%s/reference-targets (trees %t)", when, version, trees)
				targets := testserver.DeletedReferenceTargets(t, handler, version, trees, ref, blockRef, pinnedBlockRef, missingBlockRef)
				if len(targets) != 4 {
					t.Fatalf("%s answers %d members, want 4: %+v", what, len(targets), targets)
				}
				document := targets[0]
				if document.Gone || document.Name != "design.md" {
					t.Errorf("%s names design.md %+v, want it not gone and named", what, document)
				}
				if deleted {
					if document.DeletedAt == nil || document.DeletedBy == nil || document.DeletedBy.Kind != "user" || document.DeletedBy.ID != "alice" {
						t.Errorf("%s names design.md %+v, want a delete mark naming alice and when", what, document)
					}
				} else if document.DeletedAt != nil || document.DeletedBy != nil {
					t.Errorf("%s marks the live document deleted: %+v", what, document)
				}
				for _, block := range targets[1:3] {
					if block.Gone || block.Kind != "block" {
						t.Errorf("%s answers %s with gone=%t and kind=%q, want a block that is not gone", what, block.Ref, block.Gone, block.Kind)
					}
					if deleted {
						if block.DeletedAt == nil || document.DeletedAt == nil || !block.DeletedAt.Equal(*document.DeletedAt) ||
							block.DeletedBy == nil || document.DeletedBy == nil ||
							block.DeletedBy.Kind != document.DeletedBy.Kind || block.DeletedBy.ID != document.DeletedBy.ID {
							t.Errorf("%s answers %s without the document's delete mark", what, block.Ref)
						}
						if block.Name != "" || len(block.TextTree) != 0 || block.Pin != nil {
							t.Errorf("%s gives deleted block text for %s: name=%q tree=%s pin=%+v", what, block.Ref, block.Name, block.TextTree, block.Pin)
						}
					} else if block.DeletedAt != nil || block.DeletedBy != nil || block.Name == "" ||
						trees != strings.Contains(string(block.TextTree), "Which store keeps the records") {
						t.Errorf("%s answers the live block %s with marks or wrong text: name=%q tree=%s", what, block.Ref, block.Name, block.TextTree)
					}
				}
				missing := targets[3]
				if !missing.Gone || missing.Name != "" || missing.DeletedAt != nil || missing.DeletedBy != nil || len(missing.TextTree) != 0 {
					t.Errorf("%s answers a block the document never held as %+v, want gone without a name, mark or tree", what, missing)
				}
			}
			if deleted {
				for _, reference := range []string{blockRef, pinnedBlockRef} {
					target := "/api/" + version + "/references?to=" + url.QueryEscape(reference)
					requireDeletedAnswerWithRestoreOff(t, target, project, apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"))
				}
			}
		}
	}
	read("before the mark,", false)
	apitest.MarkDeleted(t, database, design.ID, 1)
	read("after the mark,", true)
	apitest.UnmarkDeleted(t, database, design.ID)
	read("after clearing the mark,", false)
}

func TestAReadAtACutGivesTheDocumentAsItStood(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	const project = "DELC"
	issue := apitest.CreateInteractionIssue(t, handler, project, "A document read at a cut", "The spec.\n")
	owner := "/api/v1/issues/" + issue.Key
	design := apitest.UploadDocument(t, handler, owner, "design.md", "# Design\n\nThe design.\n").Artifact
	testserver.SettleServed(t, served)
	cut := func() asof.Cut {
		testserver.SettleServed(t, served)
		at := apitest.DatabaseCut(t, database)
		apitest.AwaitDatabasePast(t, database, at.Time())
		return at
	}
	var written time.Time
	if err := database.Pool.QueryRow(t.Context(), `select created_at from artifact_versions where artifact_id = $1 and number = 1`, design.ID).Scan(&written); err != nil {
		t.Fatal(err)
	}
	first := asof.CutAt(written)
	live := cut()
	apitest.MarkDeleted(t, database, design.ID, 1)
	deleted := cut()
	apitest.UnmarkDeleted(t, database, design.ID)
	restored := cut()

	for _, step := range []struct {
		name    string
		at      asof.Cut
		deleted bool
	}{
		{"at its first version", first, false},
		{"before the mark", live, false},
		{"after the mark", deleted, true},
		{"after clearing the mark", restored, false},
	} {
		for _, target := range []string{"/api/v1/artifacts/" + design.ID, "/api/v1/artifacts/" + design.ID + "/text", owner + "/artifacts/" + design.Slug} {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, testserver.WithAsOf(t, target, step.at), nil, "alice")
			if step.deleted {
				requireDeletedAnswerWithRestoreOff(t, "GET "+target+" at a cut "+step.name, project, response)
				continue
			}
			if response.Code != http.StatusOK || strings.Contains(response.Body.String(), `"deleted_at"`) {
				t.Errorf("GET %s at a cut %s: status=%d body=%s, want the document live", target, step.name, response.Code, response.Body.String())
			}
		}
		listed := listedIDs(t, handler, testserver.WithAsOf(t, owner+"/artifacts", step.at), "")
		if _, held := listed[design.ID]; held == step.deleted {
			t.Errorf("GET %s/artifacts at a cut %s lists design.md %t, want %t", owner, step.name, held, !step.deleted)
		}
	}
}

func TestAnUploadUnderADeletedNameIsRefused(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	const project = "DELU"
	issue := apitest.CreateInteractionIssue(t, handler, project, "Uploads under a deleted name", "The spec.\n")
	issueDoc := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "design.md", "# Design\n\nThe design.\n").Artifact
	projectDoc := apitest.UploadDocument(t, handler, "/api/v1/projects/"+project, "notes.md", "# Notes\n\nThe notes.\n").Artifact
	apitest.MarkDeleted(t, database, issueDoc.ID, 1)
	apitest.MarkDeleted(t, database, projectDoc.ID, 1)
	for _, upload := range []struct {
		document model.Artifact
		owners   []string
	}{
		{issueDoc, []string{"/api/v1/issues/" + issue.Key, "/api/v2/issues/" + issue.Key}},
		{projectDoc, []string{"/api/v1/projects/" + project, "/api/v2/projects/" + project}},
	} {
		for _, owner := range upload.owners {
			for _, name := range []string{upload.document.Name, upload.document.Slug} {
				response := apitest.DispatchRequest(t, handler, http.MethodPost, owner+"/artifacts",
					map[string]any{"name": name, "content": "A text under a deleted name.\n"}, "alice")
				requireDeletedAnswerWithRestoreOff(t, "POST "+owner+"/artifacts under "+name, project, response)
			}
		}
		if versions := specVersionCount(t, database, upload.document.ID); versions != 1 {
			t.Errorf("%s holds %d versions after the refused uploads, want its one", upload.document.Name, versions)
		}
	}
}

const (
	deletedDecisionBlock = "keep_store"
	deletedReadingBlock  = "keep_store_reading"
)

const deletedDecisionText = "# Choices\n\n::::decision{#" + deletedDecisionBlock + "}\nWe keep the records in Postgres.\n\n" +
	":::reading{#" + deletedReadingBlock + "}\nEvery record of the issue stays in Postgres.\n:::\n::::\n"

const (
	deletedSourceAsk = ":::ask{#a1 urgency=\"med\" multiple=\"false\"}\nWhich transport?\n\n- REST: Plain HTTP\n- gRPC: Streaming\n:::\n"
	deletedCopiedAsk = "::::ask{#a1 urgency=\"med\" multiple=\"false\"}\nWhich transport?\n\n- REST: Plain HTTP\n- gRPC: Streaming\n\n" +
		":::reading{#g1}\nThe agent reads the copied answer as REST.\n:::\n::::\n"
)

const deletedShapedTarget = "# Target\n\n:::callout{#t1 kind=\"note\" title=\"\"}\nThe corpus lives in one database.\n:::\n"

func decisionsRowsNaming(t *testing.T, handler http.Handler, issue string, document apitest.DecisionDocument, ref string) []string {
	t.Helper()
	ofDocument := func(node string) bool { return strings.HasPrefix(node, document.RefKey+"#") }
	ofAddress := func(held string) bool { return held == ref || strings.HasPrefix(held, ref+"#") }
	into := func(link displaymodel.DecisionLink) bool {
		return ofDocument(link.To.ID) || ofAddress(link.To.Document) || ofAddress(link.To.Ref)
	}
	var rows []string
	view := testserver.ReadIssueDecisions(t, handler, issue)
	for _, entry := range view.Entries {
		if ofDocument(entry.Node.ID) || ofAddress(entry.Ref) || (entry.Document != nil && entry.Document.ArtifactID == document.Id) {
			rows = append(rows, "v1 entry "+entry.Node.ID)
		}
		for _, reading := range entry.Readings {
			if ofDocument(reading.Node.ID) || (reading.ArtifactID != nil && *reading.ArtifactID == document.Id) {
				rows = append(rows, "v1 reading "+reading.Node.ID+" of "+entry.Node.ID)
			}
		}
		for _, link := range entry.Shaped {
			if into(link) {
				rows = append(rows, "v1 shaped "+link.To.ID+" of "+entry.Node.ID)
			}
		}
	}
	for _, decision := range view.Decisions {
		if ofAddress(decision.Ref) {
			rows = append(rows, "v1 decision "+decision.Ref)
		}
		for _, link := range decision.Links {
			if into(link) {
				rows = append(rows, "v1 decision link "+link.To.ID+" of "+decision.Ref)
			}
		}
	}
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue+"/decisions", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/issues/%s/decisions: status=%d body=%s", issue, response.Code, response.Body.String())
	}
	for _, item := range apitest.DecodeBody[struct {
		Items []displaymodel.Decision `json:"items"`
	}](t, response).Items {
		if ofAddress(item.Ref) {
			rows = append(rows, "v2 item "+item.Ref)
		}
		for _, link := range item.Links {
			if into(link) {
				rows = append(rows, "v2 item link "+link.To.ID+" of "+item.Ref)
			}
		}
	}
	slices.Sort(rows)
	return rows
}

func requireLeftOutWhileDeleted(t *testing.T, handler http.Handler, database *store.Store, issue string, document apitest.DecisionDocument, ref string, whileDeleted func(), want ...string) {
	t.Helper()
	before := decisionsRowsNaming(t, handler, issue, document, ref)
	for _, row := range want {
		if !slices.Contains(before, row) {
			t.Fatalf("before %s is marked deleted the Decisions reads hold %q, want %s among them", ref, before, row)
		}
	}
	apitest.MarkDeleted(t, database, document.Id, 1)
	if held := decisionsRowsNaming(t, handler, issue, document, ref); len(held) != 0 {
		t.Errorf("while %s is marked deleted the Decisions reads still hold %q, want no row of it", ref, held)
	}
	whileDeleted()
	apitest.UnmarkDeleted(t, database, document.Id)
	if after := decisionsRowsNaming(t, handler, issue, document, ref); !slices.Equal(after, before) {
		t.Errorf("after clearing the mark of %s, Decisions reads hold %q, want %q", ref, after, before)
	}
}

func TestTheDecisionsReadsLeaveOutADeletedDocumentsDecisions(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	const project = "DELD"
	issue := apitest.CreateInteractionIssue(t, handler, project, "A decision a delete takes", "The spec.\n")
	choices := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "choices.md", deletedDecisionText).Artifact
	testserver.AwaitSettled(t, database, choices.ID)
	document := apitest.ReadDecisionDocument(t, database, issue.Key, choices.Slug)
	ref := "dispatch://" + issue.Key + "/artifact/" + choices.Slug
	decision, reading := refs.BlockAddress(document.RefKey, deletedDecisionBlock), refs.BlockAddress(document.RefKey, deletedReadingBlock)
	address := refs.BlockRef(ref, deletedDecisionBlock)
	keep := "/api/v2/issues/" + issue.Key + "/decisions/" + deletedDecisionBlock + "/state"
	requireLeftOutWhileDeleted(t, handler, database, issue.Key, document, ref, func() {
		requireDeletedAnswerWithRestoreOff(t, "PUT "+keep+" for the deleted "+choices.Name, project,
			apitest.DispatchRequest(t, handler, http.MethodPut, keep, map[string]any{"state": "kept", "text_sha256": walkDigest}, "alice"))
	}, "v1 entry "+decision, "v1 reading "+reading+" of "+decision, "v1 decision "+address, "v2 item "+address)
}

func TestTheDecisionsReadsLeaveOutAReadingOfADeletedDocument(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	documents := deps.Docs.(*docs.Service)
	issue := apitest.CreateInteractionIssue(t, handler, "DELR", "A reading a delete takes", "The spec.\n")
	apitest.UploadAs(t, handler, issue.Key, "asks.md", deletedSourceAsk, "alice")
	apitest.SettleIssue(t, documents, issue.Key)
	ask := apitest.BlockAskID(t, handler, issue.Key, "a1")
	apitest.AnswerDecisionBlock(t, handler, ask, "alice", []string{"REST"}, "", nil)
	apitest.UploadAs(t, handler, issue.Key, "copy.md", deletedCopiedAsk, "alice")
	copied := apitest.ReadDecisionDocument(t, database, issue.Key, "copy-md")
	requireLeftOutWhileDeleted(t, handler, database, issue.Key, copied, "dispatch://"+issue.Key+"/artifact/copy-md", func() {
		if view := testserver.ReadIssueDecisions(t, handler, issue.Key); !slices.ContainsFunc(view.Entries, func(entry issues.DecisionEntryForTest) bool { return entry.Node.ID == ask }) {
			t.Errorf("while copy.md is deleted the Decisions read holds no entry of the ask %s, whose own document stands: %#v", ask, view.Entries)
		}
	}, "v1 reading "+refs.BlockAddress(copied.RefKey, "g1")+" of "+ask)
}

func TestTheDecisionsReadsLeaveOutAShapedLinkIntoADeletedDocument(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "DELL", "A link a delete takes", "The spec.\n")
	owner := "/api/v1/issues/" + issue.Key
	target := apitest.UploadDocument(t, handler, owner, "target.md", deletedShapedTarget).Artifact
	targetRef := "dispatch://" + issue.Key + "/artifact/" + target.Slug
	choices := apitest.UploadDocument(t, handler, owner, "choices.md",
		":::decision{#d1 shaped=\""+refs.BlockRef(targetRef, "t1")+"\"}\nWe keep one database.\n:::\n").Artifact
	testserver.AwaitSettled(t, database, target.ID, choices.ID)
	targeted, deciding := apitest.ReadDecisionDocument(t, database, issue.Key, target.Slug), apitest.ReadDecisionDocument(t, database, issue.Key, choices.Slug)
	decision, shaped := refs.BlockAddress(deciding.RefKey, "d1"), refs.BlockAddress(targeted.RefKey, "t1")
	address := refs.BlockRef("dispatch://"+issue.Key+"/artifact/"+choices.Slug, "d1")
	requireLeftOutWhileDeleted(t, handler, database, issue.Key, targeted, targetRef, func() {
		if view := testserver.ReadIssueDecisions(t, handler, issue.Key); !slices.ContainsFunc(view.Entries, func(entry issues.DecisionEntryForTest) bool { return entry.Node.ID == decision }) {
			t.Errorf("while target.md is deleted the Decisions read holds no entry of the decision %s, whose own document stands: %#v", decision, view.Entries)
		}
	}, "v1 shaped "+shaped+" of "+decision, "v1 decision link "+shaped+" of "+address, "v2 item link "+shaped+" of "+address)
}

func TestTheV2KeepTakesALiveDecisionOverADeletedOneOfTheSameBlock(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	const project = "DELK"
	apitest.CreateReferenceAPIProject(t, handler, project)
	issue := apitest.CreateSpecIssue(t, handler, project, "A spec to decide about.\n")
	upload := func(name, words string) model.Artifact {
		t.Helper()
		uploaded := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]any{
			"name": name, "actor": apitest.SessionActor(), "content": ":::decision{#d1}\n" + words + "\n:::\n",
		})
		apitest.RequireAgentWrite(t, "the agent's "+name, uploaded, http.StatusCreated)
		return apitest.DecodeBody[documents.ArtifactUploadResponseForTest](t, uploaded).Artifact
	}
	older := upload("a.md", "We keep one database.")
	newer := upload("b.md", "We keep two databases.")
	testserver.AwaitSettled(t, database, older.ID, newer.ID)
	apitest.MarkDeleted(t, database, older.ID, 1)

	newerRef := refs.BlockRef("dispatch://"+issue.Key+"/artifact/"+newer.Slug, "d1")
	listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue.Key+"/decisions", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("GET the decisions: status=%d body=%s", listed.Code, listed.Body.String())
	}
	var live *displaymodel.Decision
	items := apitest.DecodeBody[struct {
		Items []displaymodel.Decision `json:"items"`
	}](t, listed).Items
	for index := range items {
		if items[index].Ref == newerRef {
			live = &items[index]
		}
	}
	if live == nil {
		t.Fatalf("the Decisions read lists no decision at %s: %s", newerRef, listed.Body.String())
	}
	keep := "/api/v2/issues/" + issue.Key + "/decisions/d1/state"
	kept := apitest.DispatchRequest(t, handler, http.MethodPut, keep, map[string]any{"state": "kept", "text_sha256": live.TextSHA256}, "alice")
	if kept.Code != http.StatusOK {
		t.Fatalf("PUT %s with b.md's sum while a.md is deleted: status=%d body=%s, want 200", keep, kept.Code, kept.Body.String())
	}
	if got := apitest.DecodeBody[model.DecisionKeep](t, kept); got.ArtifactID != newer.ID || got.BlockID != "d1" {
		t.Fatalf("the Keep = %#v, want d1 of b.md (%s)", got, newer.ID)
	}

	apitest.MarkDeleted(t, database, newer.ID, 1)
	requireDeletedAnswerWithRestoreOff(t, "PUT "+keep+" once both documents are deleted", project,
		apitest.DispatchRequest(t, handler, http.MethodPut, keep, map[string]any{"state": "kept", "text_sha256": live.TextSHA256}, "alice"))
}

func TestTheRestoreBringsBackEveryVersionCommentAskAndLink(t *testing.T) {
	t.Parallel()
	const project = "DELB"
	flag := filepath.Join(t.TempDir(), "document-delete")
	apitest.WriteFlagForDocumentTest(t, flag, "project:"+project)
	f := newDeletedFixture(t, project, flag)
	document := f.issueDoc
	blockRef := refs.BlockRef(document.ref, document.block)
	pinnedBlockRef := fmt.Sprintf("%s@v%d", blockRef, document.latest)
	reads := []string{
		"/api/v2/artifacts/" + document.artifact.ID + "/versions",
		"/api/v1/artifacts/" + document.artifact.ID + "/text",
		"/api/v1/artifacts/" + document.artifact.ID + "/reviews",
		"/api/v1/issues/" + f.issue + "/comments",
		"/api/v1/issues/" + f.issue + "/asks",
		"/api/v1/references?to=" + url.QueryEscape(document.ref),
		"/api/v1/references?to=" + url.QueryEscape(blockRef),
		"/api/v1/references?to=" + url.QueryEscape(pinnedBlockRef),
	}
	before := make([]deletedReadAnswer, len(reads))
	for i, target := range reads {
		before[i] = deletedAnswerOf(apitest.DispatchRequest(t, f.handler, http.MethodGet, target, nil, "alice"))
		if before[i].status != http.StatusOK {
			t.Fatalf("GET %s before delete: status=%d body=%s", target, before[i].status, before[i].body)
		}
	}
	apitest.RemovedDocument(t, f.handler, document.artifact.ID)
	requireDeletedBy(t, f.database, document.artifact.ID, "user", "alice")
	t.Run("question map offers restore", func(t *testing.T) {
		const route = "GET /api/v1/references/questions"
		response := deletedRoutes[route].Send(t, route, f, document)
		message := apitest.RequireDeletedAnswer(t, route, response)
		if !strings.Contains(message, deletedRestoreCommand) ||
			strings.Contains(message, "document_delete") || strings.Contains(message, "off for project") {
			t.Errorf("%s: error = %q, want the restore command and no flag refusal", route, message)
		}
	})
	apitest.RestoredDocument(t, f.handler, document.artifact.ID)
	for i, target := range reads {
		after := deletedAnswerOf(apitest.DispatchRequest(t, f.handler, http.MethodGet, target, nil, "alice"))
		if after.status != http.StatusOK || !slices.Equal(after.ids, before[i].ids) {
			t.Errorf("GET %s after restore: status=%d ids %v, want 200 and the IDs it named before delete, %v: %s",
				target, after.status, after.ids, before[i].ids, after.body)
		}
	}
	if ask := askOfBlock(t, f.handler, "/api/v1/issues/"+f.issue+"/asks", document.artifact.ID, document.block); ask != document.ask {
		t.Errorf("the restored document's block ask is %s, want %s", ask, document.ask)
	}
}
