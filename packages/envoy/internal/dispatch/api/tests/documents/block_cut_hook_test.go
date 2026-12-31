//go:build testhooks

package documents_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func blockCutPaths(document string) []string {
	return []string{
		"/api/v1/artifacts/" + document + "/_test/block-cut",
		"/api/v2/_test/artifacts/" + document + "/block-cut",
	}
}

func blockCutDocument(t *testing.T, handler http.Handler, project string) (model.Artifact, []string) {
	t.Helper()
	apitest.CreateReferenceAPIProject(t, handler, project)
	document := testserver.CreateProjectDocument(t, handler, project, "Cuts", "Row one.\n\nRow two.\n")
	blocks := apitest.DecodeBody[[]apitest.BlockWithReferences](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document.ID+"/blocks", nil, "alice"))
	if len(blocks) != 2 {
		t.Fatalf("the document's blocks are %+v, want its two paragraphs", blocks)
	}
	return document, []string{blocks[0].ID, blocks[1].ID}
}

type storedBlockCut struct {
	excerpt, sum, latest string
	texts                int
}

func readBlockCut(t *testing.T, database *store.Store, document, block string) storedBlockCut {
	t.Helper()
	var held storedBlockCut
	if err := database.Pool.QueryRow(context.Background(), `
		select d.excerpt, d.text_sha256,
		       coalesce((select t.text from document_block_texts t where t.artifact_id = d.artifact_id and t.block_id = d.block_id
		                 order by t.version desc limit 1), ''),
		       (select count(*) from document_block_texts t where t.artifact_id = d.artifact_id and t.block_id = d.block_id)
		from document_blocks d where d.artifact_id = $1 and d.block_id = $2`, document, block).Scan(&held.excerpt, &held.sum, &held.latest, &held.texts); err != nil {
		t.Fatalf("read block %s of %s: %v", block, document, err)
	}
	return held
}

// The block-cut hook is a route of the test hooks alone: a server with its hooks off mounts neither
// its /api/v1 path nor its /api/v2/_test path, and each answers 404; with them on, a caller with no
// identity is refused 401. Either way the block keeps its excerpt, its sum and its texts.
func TestTheBlockCutHookIsMountedOnlyUnderTestHooks(t *testing.T) {
	t.Parallel()
	for _, hooks := range []bool{false, true} {
		handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{TestHooks: hooks})
		document, blocks := blockCutDocument(t, handler, "HOOK")
		before := readBlockCut(t, database, document.ID, blocks[0])
		body := map[string]any{"block_id": blocks[0], "excerpt": "- [x] <!-- -->", "text_gone": true}
		for _, path := range blockCutPaths(document.ID) {
			if !hooks {
				if answer := apitest.DispatchRequest(t, handler, http.MethodPost, path, body, "alice"); answer.Code != http.StatusNotFound {
					t.Fatalf("without the test hooks, POST %s answered %d %s, want 404", path, answer.Code, answer.Body.String())
				}
				continue
			}
			if answer := apitest.DispatchRequest(t, handler, http.MethodPost, path, body, ""); answer.Code != http.StatusUnauthorized {
				t.Fatalf("with the test hooks, POST %s from a caller with no identity answered %d %s, want 401", path, answer.Code, answer.Body.String())
			}
		}
		if after := readBlockCut(t, database, document.ID, blocks[0]); after != before {
			t.Fatalf("test hooks %v: the block holds %+v, want %+v as it was", hooks, after, before)
		}
	}
}
