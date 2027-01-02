//go:build testhooks

package checks_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/checknodes"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The read of a check node finds the document of each block moved to it by the document's key, as
// Dispatch's request role as well as its owner.
func TestAReadOfACheckNodeFindsTheDocumentOfAMovedBlockByItsKey(t *testing.T) {
	t.Parallel()
	rig := newCheckNodeRig(t, "CNIDX", testserver.TestServerOptions{})
	moved := rig.siblingIssue("A block moved to a node")
	document := apitest.UploadDocument(t, rig.handler, "/api/v1/issues/"+moved, "verification.md", apitest.TwoChecks).Artifact.ID
	node := rig.check(moved, afterMergeWords, rig.requirement(moved), map[string]string{"when": "after_merge"})
	var refKey string
	if err := rig.database.Pool.QueryRow(t.Context(), `select ref_key from artifacts where id = $1`, document).Scan(&refKey); err != nil {
		t.Fatalf("read the document's graph key: %v", err)
	}
	apitest.PlantMovedTo(t, rig.database, refKey+"#k2", graphstore.KindCheck, strings.TrimPrefix(node.Address, "dispatch://check/"))

	judged, statements := storetest.WithOwnRequestStatements(t.Context())
	ctx := store.WithViewer(judged, store.Viewer{Sees: []string{"CNIDX"}, Person: "alice", Open: true})
	nodes, err := checknodes.OfIssue(ctx, storetest.Request(t, rig.database).Pool, moved)
	if err != nil {
		t.Fatalf("read the check nodes of %s as %s: %v", moved, store.RequestRole, err)
	}
	if len(nodes) != 1 {
		t.Fatalf("the check nodes of %s as %s: %+v, want one node", moved, store.RequestRole, nodes)
	}
	server, loses := storetest.ServerLosesLeakyIndexConditions(t, rig.database.Pool)
	if !loses {
		t.Logf("the index check is not applicable here: PostgreSQL %s keeps an index condition that a leaky join loses on PostgreSQL 18.7 and later", server)
		return
	}
	lost := slices.DeleteFunc(statements.LostIndexes(t), func(fault storetest.IndexFault) bool {
		return fault.Table != "artifacts" || fault.Check || fault.Closed || fault.Refused != nil
	})
	if len(lost) != 0 {
		t.Errorf("the read of a check node loses the index of artifacts as %s (PostgreSQL %s): %v", store.RequestRole, server, lost)
	}
}
