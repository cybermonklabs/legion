//go:build testhooks

package documents_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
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
		{"/api/v2/reference-rows", "", "items.0.excerpt.text_tree"},
	} {
		t.Run(row.path, func(t *testing.T) {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1)); err != nil {
				t.Fatal(err)
			}
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, BrowserPeers: true})
			apitest.CreateReferenceAPIProject(t, handler, "CORE")
			issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
			cited := "dispatch://" + apitest.CreateOutcomeIssue(t, handler, "CORE", "The issue the paragraph cites")
			paragraph := "A plain paragraph reads the note[^k1] too, as " + cited + " says."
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
			if row.parameter == "" {
				target = row.path + "?surface=header&kind=mentions&node_kind=block&to=" + url.QueryEscape(cited)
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
				&apitest.FootnotedReference{Label: "k1", Follows: "A plain paragraph reads the note"}, "A plain paragraph reads the note", " too, as ")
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

//nolint:paralleltest // It installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestEachReferenceListTwoInstallsOvertakeAnswersTheWholeFootnotedText(t *testing.T) {
	built := pmdoc.BuiltSchemaVersion() + 1
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, built))
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, BrowserPeers: true})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	reference := "dispatch://" + apitest.CreateReferenceAPIIssue(t, handler, "CORE").Key
	notes := testserver.CreateProjectDocument(t, handler, "CORE", "Notes",
		"Intro paragraph.\n\nA plain paragraph reads the note[^k1] and cites "+reference+".\n\n"+apitest.FootnoteDefinedOutside)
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
	for _, row := range []struct{ path, query, tree string }{
		{"/api/v1/references", list, "edges.0.excerpt.text_tree"},
		{"/api/v2/references", list, "items.0.excerpt.text_tree"},
		{"/api/v2/reference-rows", rows, "items.0.excerpt.text_tree"},
	} {
		read := func() *httptest.ResponseRecorder {
			request := httptest.NewRequest(http.MethodGet, row.path+row.query, nil)
			request.Header.Set("X-Dispatch-User", "alice")
			request.Header.Set("Dispatch-Trees", "1")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			return response
		}
		install()
		builds := 0
		service.OnResidentBuildForTest(func(room string) {
			if room != notes.ID {
				return
			}
			builds++
			if builds <= 2 {
				install()
			}
		})
		overtaken := read()
		service.OnResidentBuildForTest(nil)
		if overtaken.Code != http.StatusOK {
			t.Errorf("%s, which two installs overtook, answered %d %.200s, want 200", row.path, overtaken.Code, overtaken.Body.String())
			continue
		}
		if builds != 3 {
			t.Errorf("%s, which two installs overtook, built the document %d times, want once and once more after each install", row.path, builds)
		}
		tree, held := apitest.ValueAt(t, overtaken, row.tree)
		if !held {
			t.Errorf("%s, which two installs overtook, carries no %s: %s", row.path, row.tree, overtaken.Body.String())
			continue
		}
		apitest.RequireFootnotedTree(t, row.path+"'s overtaken "+row.tree, tree,
			&apitest.FootnotedReference{Label: "k1", Follows: "A plain paragraph reads the note"}, "A plain paragraph reads the note", " and cites ")
		quiet := read()
		if want, held := apitest.ValueAt(t, quiet, row.tree); quiet.Code != http.StatusOK || !held || string(tree) != string(want) {
			t.Errorf("%s, which two installs overtook, answered the tree\n  %s\nwant what a read made after the installs answers (%d)\n  %s", row.path, tree, quiet.Code, want)
		}
	}
}
