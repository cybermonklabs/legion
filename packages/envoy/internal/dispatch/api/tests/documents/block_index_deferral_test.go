//go:build testhooks

package documents_test

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const (
	blocksUnderTheBound = apitest.ItemsUnderTheBlockBound + 1
)

func mentionOf(t *testing.T, handler http.Handler, target string) model.GraphEdge {
	t.Helper()
	edges := apitest.GraphEdges(t, handler, url.Values{"to": {target}, "kind": {"mentions"}}).Edges
	if len(edges) != 1 {
		t.Fatalf("mentions of %s = %#v, want exactly one", target, edges)
	}
	return edges[0]
}

func TestADocumentPastTheBlockBoundLeavesItsBlocksToTheReconciliation(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	ctx := context.Background()
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	mentioned := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	holder := apitest.CreateSpecIssue(t, handler, "CORE", "The heavy document's issue.\n")
	target := "dispatch://" + mentioned.Key
	item := "Last " + target

	notes := apitest.UploadDocument(t, handler, "/api/v1/issues/"+holder.Key, "heavy.md", apitest.DeferralList(apitest.ItemsOverTheBlockBound, target)).Artifact
	if indexed := apitest.BlockIndexVersion(t, database, notes.ID); indexed != nil {
		t.Fatalf("the write indexed the blocks at version %d, want them left owed to the block-index reconciliation", *indexed)
	}
	if indexedBlocks, _ := apitest.ReadIndexedBlocks(t, database, notes.ID); len(indexedBlocks) != 0 {
		t.Fatalf("the write recorded %d block nodes, want none", len(indexedBlocks))
	}
	if edge := mentionOf(t, handler, target); edge.Node.Kind != "artifact" || edge.Node.ID != notes.ID {
		t.Fatalf("before the block-index reconciliation the mention of %s comes from %#v, want the document itself", target, edge.Node)
	}

	tick, err := deps.Docs.(*docs.Service).ReconcileBlockIndex(ctx, docs.BlockIndexCursors{}, nil)
	if err != nil {
		t.Fatalf("one pass of the block-index reconciliation: %v", err)
	}
	if tick.Documents < 1 {
		t.Fatalf("the block-index reconciliation indexed %d documents (%+v), want the deferred one", tick.Documents, tick)
	}
	apitest.RequireIndexedAt(t, database, notes.ID, 1)
	indexedBlocks, _ := apitest.ReadIndexedBlocks(t, database, notes.ID)
	if len(indexedBlocks) != apitest.BlocksOverTheBound {
		t.Fatalf("the block-index reconciliation recorded %d block nodes of the %d-item list, want %d",
			len(indexedBlocks), apitest.ItemsOverTheBlockBound, apitest.BlocksOverTheBound)
	}
	holding := testserver.BlockIDsByText(t, handler, notes.ID)[item]
	if holding == "" {
		t.Fatalf("no block of %s holds %q", notes.ID, item)
	}
	if edge := mentionOf(t, handler, target); edge.Node.Kind != "block" || edge.Node.BlockID != holding {
		t.Fatalf("after the block-index reconciliation the mention of %s comes from %#v, want block %q", target, edge.Node, holding)
	}
}

func TestADocumentUnderTheBlockBoundIsIndexedByItsOwnWrite(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	mentioned := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	holder := apitest.CreateSpecIssue(t, handler, "CORE", "The heavy document's issue.\n")
	target := "dispatch://" + mentioned.Key
	item := "Last " + target

	notes := apitest.UploadDocument(t, handler, "/api/v1/issues/"+holder.Key, "heavy.md", apitest.DeferralList(apitest.ItemsUnderTheBlockBound, target)).Artifact
	apitest.RequireIndexedAt(t, database, notes.ID, 1)
	indexedBlocks, _ := apitest.ReadIndexedBlocks(t, database, notes.ID)
	if len(indexedBlocks) != blocksUnderTheBound {
		t.Fatalf("the write recorded %d block nodes of the %d-item list, want %d",
			len(indexedBlocks), apitest.ItemsUnderTheBlockBound, blocksUnderTheBound)
	}
	holding := testserver.BlockIDsByText(t, handler, notes.ID)[item]
	if holding == "" {
		t.Fatalf("no block of %s holds %q", notes.ID, item)
	}
	if edge := mentionOf(t, handler, target); edge.Node.Kind != "block" || edge.Node.BlockID != holding {
		t.Fatalf("the write's mention of %s comes from %#v, want block %q", target, edge.Node, holding)
	}
}
