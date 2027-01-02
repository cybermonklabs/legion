//go:build testhooks

package graph_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestThisReleaseWritesNoCriterionAndPlacesNoNodeUnderOne reads one store through two servers: one
// that opens the criterion writes, as a test server may, and one that holds them, as every server
// of this release does. The second refuses a create of a criterion, a create of a requirement
// under one, a move of a requirement, of a comment and of the criterion itself under one, each 400
// NODE_OPERATION_INPUT naming the hold, and stores no node, no tuple and no node.changed. It still
// writes a requirement under the comment and reads the criterion with include=criteria.
func TestThisReleaseWritesNoCriterionAndPlacesNoNodeUnderOne(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	comment := rig.comment("alice", map[string]any{"body": "Every write keeps its order."})
	other := rig.comment("alice", map[string]any{"body": "Reloads keep it too."})
	criterion := rig.criterion("alice", comment, "A reload keeps the order.")
	requirement := rig.requirement("alice", comment)
	held := rig
	held.handler, _, _ = testserver.NewTestServer(t, testserver.TestServerOptions{Store: rig.database})
	stored := func() [3]int64 {
		t.Helper()
		return [3]int64{
			apitest.CountRows(t, rig.database, `select count(*) from graph_nodes where kind in ('criterion', 'requirement')`),
			apitest.CountRows(t, rig.database, `select count(*) from graph_tuples`),
			int64(len(nodeChangedEvents(t, rig.database, rig.issue))),
		}
	}
	before := stored()
	for name, op := range map[string]map[string]any{
		"a criterion under a comment": {"op": "create", "kind": "criterion", "text": "A rule.", "under": comment},
		"a criterion under nothing":   {"op": "create", "kind": "criterion", "text": "A rule."},
		"a requirement under a criterion": {"op": "create", "kind": "requirement", "text": "Writes keep their order.",
			"under": criterion.Address},
		"a move of a requirement under a criterion": nodeOp("move", requirement, "under", criterion.Address),
		"a move of a comment under a criterion":     {"op": "move", "node": other, "under": criterion.Address},
		"a move of the criterion":                   nodeOp("move", criterion, "under", other),
	} {
		response := held.send("alice", op)
		held.refused(name, response, http.StatusBadRequest, "NODE_OPERATION_INPUT")
		if !strings.Contains(response.Body.String(), "writes no criterion and places no node under one") {
			t.Errorf("%s: the refusal %s names no hold of the criterion writes", name, response.Body.String())
		}
	}
	if after := stored(); after != before {
		t.Errorf("the held writes leave %v nodes, tuples and node.changed events, want %v", after, before)
	}
	held.write("a requirement under the comment", "alice", map[string]any{"op": "create", "kind": "requirement",
		"text": "Reloads keep their order.", "under": comment})
	listedNode(t, held.conversationNodes("bob", true), "criterion", lastID(criterion.Address))
}
