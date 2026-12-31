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
	for _, row := range []struct {
		path, parameter, tree string
	}{
		{"/api/v1/references", "view=node&to", "node.text_tree"},
		{"/api/v2/references", "to", "node.text_tree"},
		{"/api/v2/reference-targets", "ref", "items.0.text_tree"},
	} {
		t.Run(row.path, func(t *testing.T) {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1)); err != nil {
				t.Fatal(err)
			}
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
			target := row.path + "?" + row.parameter + "=" + url.QueryEscape(refs.BlockRef("dispatch://"+issue.Key+"/artifact/"+notes.Slug, paragraphID))
			read := func() *httptest.ResponseRecorder {
				t.Helper()
				request := httptest.NewRequest(http.MethodGet, target, nil)
				request.Header.Set("X-Dispatch-User", "alice")
				request.Header.Set("Dispatch-Trees", "1")
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				return response
			}
			testcleanup.Add(t, func() { service.OnResidentBuildForTest(nil) })
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
				t.Fatalf("invalidate the resident entry before the footnote read: %v", err)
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
			response := read()
			if response.Code != http.StatusOK {
				t.Fatalf("the footnote document read two installs overtook answered %d %s, want 200", response.Code, response.Body.String())
			}
			if builds != 3 {
				t.Fatalf("the footnote document read built %d times, want once and once more after each of two installs", builds)
			}
			tree, held := apitest.ValueAt(t, response, row.tree)
			if !held {
				t.Fatalf("the read carries no %s: %s", row.tree, response.Body.String())
			}
			apitest.RequireFootnotedTree(t, "the overtaken read's "+row.tree, tree,
				&apitest.FootnotedReference{Label: "k1", Follows: "A plain paragraph reads the note"}, "A plain paragraph reads the note", " too.")
			service.OnResidentBuildForTest(nil)
			undisturbed := read()
			if undisturbed.Code != http.StatusOK {
				t.Fatalf("the same footnote read with no install answered %d %s, want 200", undisturbed.Code, undisturbed.Body.String())
			}
			if want, held := apitest.ValueAt(t, undisturbed, row.tree); !held || string(tree) != string(want) {
				t.Errorf("the overtaken read answered the tree\n  %s\nwant what a read made after the installs answers\n  %s", tree, want)
			}
		})
	}
}

//nolint:paralleltest // It installs the process-wide block schema during a document read.
func TestAFootnoteDocumentReadRetriesOnceBeforePublishingItsTree(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, BrowserPeers: true})
	apitest.CreateReferenceAPIProject(t, handler, "FNONE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "FNONE")
	const paragraph = "One complete read calls this note[^one]."
	notes := testserver.UploadIssueDocument(t, handler, issue.Key, "notes.md", "A lead.\n\n"+paragraph+"\n\n[^one]: A definition outside the block.\n")
	paragraphID := testserver.BlockIDsByText(t, handler, notes.ID)[paragraph]
	if paragraphID == "" {
		t.Fatal("the document lists no footnote-calling paragraph")
	}
	service := deps.Docs.(*docs.Service)
	peer := apitest.ConnectBrowserPeer(t, service, notes.ID)
	testcleanup.Add(t, peer.Close)
	if _, err := database.Pool.Exec(t.Context(), `update artifact_versions set renderer_version = null where artifact_id = $1`, notes.ID); err != nil {
		t.Fatal(err)
	}
	if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
		t.Fatal(err)
	}
	builds := 0
	service.OnResidentBuildForTest(func(room string) {
		if room != notes.ID {
			return
		}
		builds++
		if builds == 1 {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1)); err != nil {
				t.Error(err)
			}
		}
	})
	testcleanup.Add(t, func() { service.OnResidentBuildForTest(nil) })
	target := "/api/v1/references?" + url.Values{
		"to": {refs.BlockRef("dispatch://"+issue.Key+"/artifact/"+notes.Slug, paragraphID)}, "view": {"node"},
	}.Encode()
	response := testserver.ListRead(t, handler, target, apitest.ListReadOptions{Trees: true})
	if response.Code != http.StatusOK || builds != 2 {
		t.Fatalf("one install: builds=%d status=%d body=%s, want two builds and one complete response", builds, response.Code, response.Body.Bytes())
	}
	tree, held := apitest.ValueAt(t, response, "node.text_tree")
	if !held {
		t.Fatal("the accepted read carries no node.text_tree")
	}
	apitest.RequireFootnotedTree(t, "the accepted node tree", tree,
		&apitest.FootnotedReference{Label: "one", Follows: "One complete read calls this note"}, "One complete read calls this note", ".")
	service.OnResidentBuildForTest(nil)
	if again := testserver.ListRead(t, handler, target, apitest.ListReadOptions{Trees: true}); again.Code != http.StatusOK {
		t.Fatalf("unchanged read: %d %s, want 200", again.Code, again.Body.Bytes())
	} else if next, held := apitest.ValueAt(t, again, "node.text_tree"); !held || string(next) != string(tree) || builds != 2 {
		t.Fatalf("unchanged read: builds=%d tree=%s, want the accepted tree without another build", builds, next)
	}
}
