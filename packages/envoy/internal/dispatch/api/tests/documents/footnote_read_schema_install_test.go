//go:build testhooks

package documents_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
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
func TestAFootnoteDocumentReadTwoInstallsOvertakeAnswersTheWholeFootnotedText(t *testing.T) {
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
		since := 1
		switch builds {
		case 1:
			since = pmdoc.BuiltSchemaVersion() + 1
		case 2:
		default:
			return
		}
		if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, since)); err != nil {
			t.Errorf("install during footnote document read %d: %v", builds, err)
		}
	})
	testcleanup.Add(t, func() { service.OnResidentBuildForTest(nil) })
	response := read()
	if response.Code != http.StatusOK {
		t.Fatalf("the footnote document read two installs overtook answered %d %s, want 200", response.Code, response.Body.String())
	}
	if builds != 3 {
		t.Fatalf("the footnote document read built %d times, want once and once more after each of two installs", builds)
	}
	tree, held := apitest.ValueAt(t, response, "node.text_tree")
	if !held {
		t.Fatal("the read carries no node.text_tree")
	}
	apitest.RequireFootnotedTree(t, "the overtaken read's node.text_tree", tree,
		&apitest.FootnotedReference{Label: "k1", Follows: "A plain paragraph reads the note"}, "A plain paragraph reads the note", " too.")
	service.OnResidentBuildForTest(nil)
	undisturbed := read()
	if undisturbed.Code != http.StatusOK {
		t.Fatalf("the same footnote read with no install answered %d %s, want 200", undisturbed.Code, undisturbed.Body.String())
	}
	if want, held := apitest.ValueAt(t, undisturbed, "node.text_tree"); !held || string(tree) != string(want) {
		t.Errorf("the overtaken read answered the tree\n  %s\nwant what a read made after the installs answers\n  %s", tree, want)
	}
}
