//go:build testhooks

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
)

// A live tree as deep as the schema allows is a document every read serves, and one level deeper
// is outside the schema for every read alike. At the bound, a crafted browser client writes the
// tree through the room's CRDT, below pmdoc.Update's own validation, and the last peer's
// settlement stamps the chain's blocks and versions it: GET /text answers 200 with its markdown and
// token, and GET /blocks 200 with a token for every block, each of which hashes the subtree below
// it. One level deeper, the room refuses a page's update that inserts such a tree and closes the
// page, so no browser can write it; the tree is written into the document's stored history below
// that check instead, as a document an earlier build stored can hold it. The settlement an issue's
// close runs writes no version of it and leaves the document owing its settlement, and both reads
// answer 409 DOC_SCHEMA naming the repair: the stored tree is outside the schema, and a replacement
// from markdown repairs it.
func TestEveryReadServesATreeAtTheDepthBound(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		depth    int
		status   int
		versions int
		// stored writes the tree into the stored history rather than through a browser peer.
		stored bool
	}{
		{name: "at the bound", depth: pmdoc.MaxTreeDepth, status: http.StatusOK, versions: 2},
		{name: "past the bound", depth: pmdoc.MaxTreeDepth + 1, status: http.StatusConflict, versions: 1, stored: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			documentService, handler, database, served := browserDocumentServer(t)
			issue := createInteractionIssue(t, handler, "TEST", "Deep document", "before\n")
			artifactID := issue.PrimaryArtifactID
			if test.stored {
				corruptDocument(t, database, served.deps, artifactID, appendDeepChain(test.depth))
				if err := documentService.SettleIssueDocuments(context.Background(), issue.Key); err == nil || !strings.Contains(err.Error(), "the document still owes a settlement") {
					t.Fatalf("settle a stored tree %d levels deep: %v, want the document still owing its settlement", test.depth, err)
				}
			} else {
				peer := connectBrowserPeer(t, documentService, artifactID)
				peer.transact(t, func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
					fragment.Delete(txn, 0, len(fragment.Children()))
					crafted.WriteDeepChain(txn, fragment, test.depth, "deepest")
					return nil
				})
				peer.barrier(t)
				peer.closeAndWait(t)
			}

			var versions int
			if err := database.Pool.QueryRow(context.Background(), `select count(*) from artifact_versions where artifact_id = $1`, artifactID).Scan(&versions); err != nil {
				t.Fatalf("count document versions: %v", err)
			}
			if versions != test.versions {
				t.Fatalf("settlement left %d versions of a tree %d levels deep, want %d", versions, test.depth, test.versions)
			}

			text := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/text", nil, "alice")
			blocks := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/blocks", nil, "alice")
			for _, read := range []struct {
				route    string
				response *httptest.ResponseRecorder
			}{{"GET /text", text}, {"GET /blocks", blocks}} {
				if read.response.Code != test.status {
					t.Fatalf("%s of a tree %d levels deep: status=%d body=%.300s, want %d", read.route, test.depth, read.response.Code, read.response.Body.String(), test.status)
				}
				if test.status != http.StatusOK && (!strings.Contains(read.response.Body.String(), `"code":"DOC_SCHEMA"`) || !strings.Contains(read.response.Body.String(), "A person decides whether to replace the document")) {
					t.Fatalf("%s of a tree %d levels deep: body=%.300s, want DOC_SCHEMA naming the repair and that a person decides it", read.route, test.depth, read.response.Body.String())
				}
			}
			if test.status != http.StatusOK {
				return
			}
			document := decodeBody[struct {
				Markdown string `json:"markdown"`
				Version  int    `json:"version"`
				Token    string `json:"token"`
			}](t, text)
			if !strings.Contains(document.Markdown, "deepest") || document.Version != test.versions || !strings.HasPrefix(document.Token, "sha256:") {
				t.Fatalf("GET /text of a tree %d levels deep: version %d, token %q, markdown ends %q", test.depth, document.Version, document.Token, document.Markdown[max(0, len(document.Markdown)-80):])
			}
			stamped := decodeBody[[]model.ArtifactBlock](t, blocks)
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
