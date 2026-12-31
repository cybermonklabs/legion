//go:build testhooks

package rest_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
)

func TestEveryReadServesATreeAtTheDepthBound(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		depth    int
		status   int
		versions int
		stored   bool
	}{
		{name: "at the bound", depth: pmdoc.MaxTreeDepth, status: http.StatusOK, versions: 2},
		{name: "past the bound", depth: pmdoc.MaxTreeDepth + 1, status: http.StatusConflict, versions: 1, stored: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			documentService, handler, database, served := testserver.BrowserDocumentServer(t)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Deep document", "before\n")
			artifactID := issue.PrimaryArtifactID
			if test.stored {
				testserver.CorruptDocument(t, database, (*api.ServerDepsForTest(served)), artifactID, apitest.AppendDeepChain(test.depth))
				if err := documentService.SettleIssueDocuments(context.Background(), issue.Key); err == nil {
					t.Fatalf("settle a stored tree %d levels deep: %v, want the document still owing its settlement", test.depth, err)
				}
			} else {
				peer := apitest.ConnectBrowserPeer(t, documentService, artifactID)
				peer.Transact(t, func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
					fragment.Delete(txn, 0, len(fragment.Children()))
					crafted.WriteDeepChain(txn, fragment, test.depth, "deepest")
					return nil
				})
				peer.Barrier(t)
				peer.CloseAndWait(t)
			}

			var versions int
			if err := database.Pool.QueryRow(context.Background(), `select count(*) from artifact_versions where artifact_id = $1`, artifactID).Scan(&versions); err != nil {
				t.Fatalf("count document versions: %v", err)
			}
			if versions != test.versions {
				t.Fatalf("settlement left %d versions of a tree %d levels deep, want %d", versions, test.depth, test.versions)
			}

			text := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/text", nil, "alice")
			blocks := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/blocks", nil, "alice")
			for _, read := range []struct {
				route    string
				response *httptest.ResponseRecorder
			}{{"GET /text", text}, {"GET /blocks", blocks}} {
				if read.response.Code != test.status {
					t.Fatalf("%s of a tree %d levels deep: status=%d body=%.300s, want %d", read.route, test.depth, read.response.Code, read.response.Body.String(), test.status)
				}
				if test.status != http.StatusOK && !strings.Contains(read.response.Body.String(), `"code":"DOC_SCHEMA"`) {
					t.Fatalf("%s of a tree %d levels deep: body=%.300s, want DOC_SCHEMA", read.route, test.depth, read.response.Body.String())
				}
			}
			if test.status != http.StatusOK {
				return
			}
			document := apitest.DecodeBody[struct {
				Markdown string `json:"markdown"`
				Version  int    `json:"version"`
				Token    string `json:"token"`
			}](t, text)
			if !strings.Contains(document.Markdown, "deepest") || document.Version != test.versions || !strings.HasPrefix(document.Token, "sha256:") {
				t.Fatalf("GET /text of a tree %d levels deep: version %d, token %q, markdown ends %q", test.depth, document.Version, document.Token, document.Markdown[max(0, len(document.Markdown)-80):])
			}
			stamped := apitest.DecodeBody[[]model.ArtifactBlock](t, blocks)
			if len(stamped) != test.depth-1 {
				t.Fatalf("GET /blocks of a tree %d levels deep lists %d blocks, want %d", test.depth, len(stamped), test.depth-1)
			}
			for _, block := range stamped {
				if !strings.HasPrefix(block.Token, "sha256:") {
					t.Fatalf("block %q (%s) has token %q", block.ID, block.Type, block.Token)
				}
			}
		})
	}
}
