//go:build testhooks

package asks_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestPlanDocumentPublishAndSuggestionUsePlanCustody(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	const original = "An ordinary plan paragraph."
	plan := testserver.UploadIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md", original)
	notes := testserver.UploadIssueDocument(t, rig.Handler, rig.Issue.Key, "notes.md", original)
	suggest := func(slug string) string {
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue.Key+"/comments", map[string]any{
			"body": "Use the revised phrase.", "anchor": map[string]any{"artifact": slug, "quote": original},
			"suggestion": map[string]any{"replace_with": "The suggested paragraph."},
		}, "alice")
		return apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, apitest.WantStatus(t, "propose a suggestion", response, http.StatusCreated)).ID
	}
	planSuggestion, notesSuggestion := suggest(plan.Slug), suggest(notes.Slug)
	testserver.ActivateTaskTeam(t, rig)
	architect := rig.Worker(t, "session-architect")
	write := func(method, path string, actor testserver.TourCaller, body any) *http.Request {
		return rig.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: method, Pattern: path}}), testserver.TourRequest{As: actor, Body: body}, "")
	}
	versions := "/api/v2/artifacts/" + plan.ID + "/versions"
	apitest.WantStatus(t, "a person cannot publish the held plan",
		rig.Serve(write(http.MethodPost, versions, testserver.TourPerson("alice"), map[string]string{"summary": "Publish the plan"})), http.StatusForbidden)
	apitest.WantStatus(t, "the plan holder publishes a named version",
		rig.Serve(write(http.MethodPost, versions, architect, map[string]string{"summary": "Publish the plan"})), http.StatusCreated)
	accept := "/api/v2/comments/" + planSuggestion + "/state"
	state := map[string]string{"state": "accepted"}
	apitest.WantStatus(t, "a person cannot apply an anchored replacement to the held plan",
		rig.Serve(write(http.MethodPut, accept, testserver.TourPerson("alice"), state)), http.StatusForbidden)
	apitest.WantStatus(t, "the same person can apply an anchored replacement to unrelated notes",
		rig.Serve(write(http.MethodPost, "/api/v1/comments/"+notesSuggestion+"/accept", testserver.TourPerson("alice"), nil)), http.StatusOK)
	apitest.WantStatus(t, "the plan holder can apply the same pending suggestion",
		rig.Serve(write(http.MethodPut, accept, architect, state)), http.StatusOK)
	const changed = "The plan holder uploaded revised text."
	upload := "/api/v1/issues/" + rig.Issue.Key + "/artifacts"
	apitest.WantStatus(t, "a person cannot replace the official plan by uploading it",
		apitest.IssueDocumentUpload(t, rig.Handler, rig.Issue.Key, "plan.md", changed), http.StatusForbidden)
	apitest.WantStatus(t, "the plan holder can replace the official plan by uploading it",
		rig.Serve(write(http.MethodPost, upload, architect, apitest.TourUpload{
			Fields:   map[string]string{"name": "plan.md", "precondition": apitest.EncodeUploadBase(t, apitest.UploadBaseNamed(t, rig.Handler, upload, "plan.md"))},
			Filename: "plan.md", ContentType: "text/markdown", Content: []byte(changed),
		})), http.StatusCreated)
	if stored := apitest.StoredDocumentText(t, rig.Database, plan.ID); !strings.Contains(stored, changed) {
		t.Fatalf("the holder's uploaded plan is absent from storage: %q", stored)
	}
	apitest.WantStatus(t, "a person cannot rebuild the held plan with supplied text",
		rig.Serve(write(http.MethodPost, "/api/v2/artifacts/"+plan.ID+"/rebuilds", testserver.TourPerson("alice"), map[string]string{"markdown": "Replacement plan."})), http.StatusForbidden)
	for what, body := range map[string]any{"rebuild": map[string]any{"rebuild": map[string]string{"markdown": "Replacement plan."}}, "name": map[string]string{"summary": "As it was approved"}} {
		asEdit := rig.Serve(write(http.MethodPost, "/api/v2/artifacts/"+plan.ID+"/edits", testserver.TourPerson("alice"), body))
		if code := apitest.DecodeBody[core.ErrorBodyForTest](t, apitest.WantStatus(t, "a person's "+what+" of the held plan as an edit", asEdit, http.StatusForbidden)).Code; code != "RUN_REPORT_FORBIDDEN" {
			t.Fatalf("a person's %s of the held plan as an edit returned %q, want RUN_REPORT_FORBIDDEN", what, code)
		}
	}
	for address, body := range map[string]any{"rebuilds": map[string]string{"markdown": "Replacement plan."}, "edits": map[string]any{"rebuild": map[string]string{"markdown": "Replacement plan."}}} {
		rebuild := rig.Serve(write(http.MethodPost, "/api/v2/artifacts/"+plan.ID+"/"+address, architect, body))
		apitest.WantStatus(t, "the named architect credential lacks the person scope of a rebuild at the "+address, rebuild, http.StatusForbidden)
		if code := apitest.DecodeBody[core.ErrorBodyForTest](t, rebuild).Code; code != "OAUTH_SCOPE_REQUIRED" {
			t.Fatalf("the architect's rebuild at the %s returned %q, want OAUTH_SCOPE_REQUIRED", address, code)
		}
	}
}

func TestPlanDocumentSocketRechecksCustodyBeforeStoring(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	plan := testserver.UploadIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md", "The standing plan.")
	notes := testserver.UploadIssueDocument(t, rig.Handler, rig.Issue.Key, "notes.md", "Separate notes.")
	sockets := &apitest.ServedSockets{Finished: make(map[string]chan struct{})}
	mux := http.NewServeMux()
	api.DocumentSocketPathForTest.Handle(mux, sockets.Serve(api.ServerDocumentSocketHandlerForTest(rig.Served, testserver.RoutedDocuments(t, rig.Served)).ServeHTTP))
	server := httptest.NewServer(mux)
	testcleanup.Add(t, server.Close)
	open := func(t *testing.T, room string) *apitest.SyncedPeer {
		t.Helper()
		peer := &apitest.SyncedPeer{
			WsURL: "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/" + room, Sockets: sockets,
			Headers: http.Header{"X-Dispatch-User": {"alice"}}, ArtifactID: room, Doc: crdt.New(),
		}
		peer.Connect(t)
		testcleanup.Add(t, peer.Close)
		return peer
	}
	before := open(t, plan.ID)
	apitest.RequireEditStored(t, rig.Database, before, plan.ID, "Allowed before plan custody.")
	testserver.ActivateTaskTeam(t, rig)

	t.Run("new connections are read-only", func(t *testing.T) {
		after := open(t, plan.ID)
		if scope := apitest.TokenMessageScope(t, after); scope != "readonly" {
			t.Fatalf("the newly admitted browser was told %q, want readonly", scope)
		}
		apitest.RequireEditDropped(t, rig.Database, after, plan.ID, "Refused from a newly admitted socket.")
	})

	const refused = "Refused from a socket that predated custody."
	before.AppendParagraph(t, refused)
	testwait.UntilPolling(t, 20*time.Millisecond, "the post-take append to be refused or persisted", func() (string, bool) {
		select {
		case <-before.Connection().Ended:
			return "the old socket closed", true
		default:
			stored := apitest.StoredDocumentText(t, rig.Database, plan.ID)
			return stored, strings.Contains(stored, refused)
		}
	})
	if stored := apitest.StoredDocumentText(t, rig.Database, plan.ID); strings.Contains(stored, refused) {
		t.Fatalf("the pre-custody browser connection persisted %q: %q", refused, stored)
	}
	if code := before.Connection().CloseFrame(); code != 4412 {
		t.Fatalf("the old browser socket closed with code %d, want the append access refusal 4412", code)
	}
	apitest.RequireEditStored(t, rig.Database, open(t, notes.ID), notes.ID, "The browser can still edit separate notes.")
}

func TestPlanDocumentInsertionSuggestionRequiresPlanCustody(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	const text = "Text to reject directly.\n\nText to remove by deleting its suggestion."
	plan := testserver.UploadIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md", text)
	notes := testserver.UploadIssueDocument(t, rig.Handler, rig.Issue.Key, "notes.md", text)
	documents := testserver.RoutedDocuments(t, rig.Served)
	comment := func(artifactID, slug, mark, inserted string) string {
		t.Helper()
		apitest.WriteBrowserMark(t, rig.Database, documents, artifactID, docs.MarkSpec{
			Kind: docs.MarkSuggestion, ID: mark, Attrs: apitest.BrowserSuggestionAttrs(mark, "user:alice", "insert"),
		}, inserted)
		return apitest.CreateThreadComment(t, rig.Handler, rig.Issue.Key, map[string]any{
			"body": "Add these words.", "anchor": map[string]string{"artifact": slug, "mark_id": mark},
			"suggestion": map[string]string{"replace_with": inserted},
		}, "alice").ID
	}
	type suggestionRoute struct {
		method, suffix, mark, inserted string
		plan, notes                    string
	}
	routes := []suggestionRoute{
		{method: http.MethodPost, suffix: "/reject", mark: "reject-insertion", inserted: "Text to reject directly."},
		{method: http.MethodDelete, mark: "delete-insertion", inserted: "Text to remove by deleting its suggestion."},
	}
	for i := range routes {
		route := &routes[i]
		route.plan = comment(plan.ID, plan.Slug, route.mark, route.inserted)
		route.notes = comment(notes.ID, notes.Slug, route.mark, route.inserted)
	}
	testserver.ActivateTaskTeam(t, rig)
	for _, route := range routes {
		t.Run(route.method, func(t *testing.T) {
			result := apitest.DispatchRequest(t, rig.Handler, route.method, "/api/v1/comments/"+route.plan+route.suffix, nil, "alice")
			if result.Code != http.StatusForbidden {
				t.Errorf("the plan insertion route returned %d, want 403: %s", result.Code, result.Body.String())
			}
			control := apitest.DispatchRequest(t, rig.Handler, route.method, "/api/v1/comments/"+route.notes+route.suffix, nil, "alice")
			apitest.WantStatus(t, "the same route can remove a pending insertion from separate notes", control, http.StatusOK)
			if stored := apitest.StoredDocumentText(t, rig.Database, plan.ID); !strings.Contains(stored, route.inserted) {
				t.Errorf("the route removed the plan's inserted words: %q", stored)
			}
			if stored := apitest.StoredDocumentText(t, rig.Database, notes.ID); strings.Contains(stored, route.inserted) {
				t.Errorf("the positive control did not remove the notes' inserted words: %q", stored)
			}
		})
	}
}
