//go:build testhooks

package documents_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestEachRouteThatNamesAVersionWritesTheNodesOfItsNewBlocks(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, BrowserPeers: true})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	notes := testserver.UploadIssueDocument(t, handler, issue.Key, "notes.md", "The issue's notes.\n")
	guide := testserver.CreateProjectDocument(t, handler, "CORE", "Guide", "The project's guide.\n")
	documents := deps.Docs.(*docs.Service)
	writers := map[string]*apitest.SyncedPeer{
		notes.ID: apitest.ConnectBrowserPeer(t, documents, notes.ID),
		guide.ID: apitest.ConnectBrowserPeer(t, documents, guide.ID),
	}
	for _, writer := range writers {
		testcleanup.Add(t, writer.Close)
	}
	for _, named := range []struct{ route, path, document, block string }{
		{"POST /api/v1/artifacts/{id}/versions", "/api/v1/artifacts/" + notes.ID + "/versions", notes.ID, "by-id-v1"},
		{"POST /api/v2/artifacts/{id}/versions", "/api/v2/artifacts/" + notes.ID + "/versions", notes.ID, "by-id-v2"},
		{"POST /api/v1/issues/{key}/artifacts/{slug}/versions", "/api/v1/issues/" + issue.Key + "/artifacts/" + notes.Slug + "/versions", notes.ID, "by-issue"},
		{"POST /api/v1/projects/{key}/artifacts/{slug}/versions", "/api/v1/projects/CORE/artifacts/" + guide.Slug + "/versions", guide.ID, "by-project"},
	} {
		writers[named.document].AppendParagraph(t, ":::requirement{#"+named.block+"}\nThe list opens on "+named.block+".\n:::\n")
		writers[named.document].Barrier(t)
		nodes := func() (count int) {
			t.Helper()
			if err := database.Pool.QueryRow(t.Context(), `select count(*) from graph_nodes where id like '%#' || $1`, named.block).Scan(&count); err != nil {
				t.Fatalf("count the nodes of block %s: %v", named.block, err)
			}
			return count
		}
		if count := nodes(); count != 0 {
			t.Fatalf("block %s holds %d nodes before a version names it", named.block, count)
		}
		response := apitest.DispatchRequest(t, handler, http.MethodPost, named.path, map[string]string{"summary": "adds " + named.block}, "alice")
		if response.Code != http.StatusCreated {
			t.Errorf("%s: status=%d body=%s", named.route, response.Code, response.Body.String())
			continue
		}
		if count := nodes(); count != 1 {
			t.Errorf("%s left block %s with %d nodes, want one", named.route, named.block, count)
		}
	}
}
