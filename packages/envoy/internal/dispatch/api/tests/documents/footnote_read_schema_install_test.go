//go:build testhooks

package documents_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

//nolint:paralleltest // It installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestAFootnoteDocumentReadTwoInstallsOvertakeAnswers503InsteadOfAPartial200(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, BrowserPeers: true})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	const paragraph = "A plain paragraph reads the note[^k1] too."
	notes := testserver.UploadIssueDocument(t, handler, issue.Key, "notes.md", "Intro paragraph.\n\n"+paragraph+"\n\n"+apitest.FootnoteDefinedOutside)
	paragraphID := testserver.BlockIDsByText(t, handler, notes.ID)[paragraph]
	if paragraphID == "" {
		t.Fatal("the uploaded document lists no footnote-calling paragraph")
	}
	service := deps.Docs.(*docs.Service)
	peer := apitest.ConnectBrowserPeer(t, service, notes.ID)
	testcleanup.Add(t, peer.Close)
	if _, err := database.Pool.Exec(t.Context(), `
		update artifact_versions set renderer_version = null where artifact_id = $1
	`, notes.ID); err != nil {
		t.Fatalf("leave the document's text to its checked resident read: %v", err)
	}
	target := "/api/v1/references?" + url.Values{
		"to": {refs.BlockRef("dispatch://"+issue.Key+"/artifact/"+notes.Slug, paragraphID)}, "view": {"node"},
	}.Encode()
	if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
		t.Fatalf("invalidate the resident entry before the footnote read: %v", err)
	}
	read := func() *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, target, nil)
		request.Header.Set("X-Dispatch-User", "alice")
		request.Header.Set("Dispatch-Trees", "1")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	builds := 0
	service.OnResidentBuildForTest(func(room string) {
		if room != notes.ID {
			return
		}
		builds++
		since := pmdoc.BuiltSchemaVersion() + 1
		if builds%2 == 0 {
			since = 1
		}
		if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, since)); err != nil {
			t.Errorf("install during footnote document read %d: %v", builds, err)
		}
	})
	testcleanup.Add(t, func() { service.OnResidentBuildForTest(nil) })
	response := read()
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), docs.ErrSchemaChangedDuringRead.Error()) {
		t.Fatalf("the footnote document read two installs overtook answered %d %q, want the retryable read 503, never a partial 200", response.Code, response.Body.String())
	}
	if builds != 2 {
		t.Fatalf("the footnote document read built %d times, want its two schema attempts", builds)
	}
	service.OnResidentBuildForTest(nil)
	response = read()
	if response.Code != http.StatusOK {
		t.Fatalf("the same footnote read with no install answered %d %s, want 200", response.Code, response.Body.String())
	}
	tree, held := apitest.ValueAt(t, response, "node.text_tree")
	if !held {
		t.Fatal("the successful read carries no node.text_tree")
	}
	apitest.RequireFootnotedTree(t, "the unchanged retry's node.text_tree", tree,
		&apitest.FootnotedReference{Label: "k1", Follows: "A plain paragraph reads the note"}, "A plain paragraph reads the note", " too.")
}

//nolint:paralleltest // It installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestEachReferenceListTwoInstallsOvertakeAnswers503InsteadOfAPartial200(t *testing.T) {
	built := pmdoc.BuiltSchemaVersion() + 1
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, built))
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, BrowserPeers: true})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	reference := "dispatch://" + apitest.CreateReferenceAPIIssue(t, handler, "CORE").Key
	notes := testserver.CreateProjectDocument(t, handler, "CORE", "Notes",
		"Intro paragraph.\n\nThe plan of "+reference+" reads the note[^k1] too.\n\n"+apitest.FootnoteDefinedOutside)
	service := deps.Docs.(*docs.Service)
	peer := apitest.ConnectBrowserPeer(t, service, notes.ID)
	testcleanup.Add(t, peer.Close)
	if _, err := database.Pool.Exec(t.Context(), `update artifact_versions set renderer_version = null where artifact_id = $1`, notes.ID); err != nil {
		t.Fatalf("leave the document's text to its checked resident read: %v", err)
	}
	later := true
	install := func() {
		later = !later
		since := 1
		if later {
			since = built
		}
		if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, since)); err != nil {
			t.Errorf("install: %v", err)
		}
	}
	testcleanup.Add(t, func() { service.OnResidentBuildForTest(nil) })
	list, rows := "?"+url.Values{"to": {reference}}.Encode(), "?"+apitest.ReferenceRowsQuery(reference, "header").Encode()
	for _, target := range []string{"/api/v1/references" + list, "/api/v2/references" + list, "/api/v1/reference-rows" + rows, "/api/v2/reference-rows" + rows} {
		path, _, _ := strings.Cut(target, "?")
		read := func() *httptest.ResponseRecorder {
			request := httptest.NewRequest(http.MethodGet, target, nil)
			request.Header.Set("X-Dispatch-User", "alice")
			request.Header.Set("Dispatch-Trees", "1")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			return response
		}
		install()
		builds := 0
		service.OnResidentBuildForTest(func(room string) {
			if room == notes.ID {
				builds++
				install()
			}
		})
		overtaken := read()
		service.OnResidentBuildForTest(nil)
		if overtaken.Code != http.StatusServiceUnavailable || !strings.Contains(overtaken.Body.String(), docs.ErrSchemaChangedDuringRead.Error()) || builds != 2 {
			t.Errorf("%s, which two installs overtook, answered %d after %d builds: %.200s; want the retryable 503 after 2", path, overtaken.Code, builds, overtaken.Body.String())
		}
		if quiet := read(); quiet.Code != http.StatusOK || !strings.Contains(quiet.Body.String(), `"footnote_reference"`) {
			t.Errorf("%s with no install answered %d %.200s, want 200 with the footnote", path, quiet.Code, quiet.Body.String())
		}
	}
}
