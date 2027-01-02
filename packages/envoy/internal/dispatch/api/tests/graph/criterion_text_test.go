//go:build testhooks

package graph_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

// TestACriterionStoresEachLineEndAsLFAndRefusesBlankText writes a criterion's text as a
// requirement's is written: each CRLF and each lone CR of a create and of a text edit is stored as
// LF, and the read with include=criteria lists those words. Text that is blank, also once its line
// ends are LF, is 400 NODE_OPERATION_INPUT on a create and on an edit, and stores nothing.
func TestACriterionStoresEachLineEndAsLFAndRefusesBlankText(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	comment := rig.comment("alice", map[string]any{"body": "Every write keeps its order."})
	crlf := rig.criterion("alice", comment, "Writes keep their order.\r\nA reload keeps it too.\r\n")
	lone := rig.criterion("alice", comment, "Writes keep their order.\rA reload keeps it too.")
	edited := rig.write("alice edits her criterion", "alice",
		nodeOp("text", rig.criterion("alice", comment, "A rule."), "text", "Writes keep their order.\r\nA reload\rkeeps it too."))[0]
	nodes := rig.conversationNodes("bob", true)
	for address, want := range map[string]string{
		crlf.Address:   "Writes keep their order.\nA reload keeps it too.\n",
		lone.Address:   "Writes keep their order.\nA reload keeps it too.",
		edited.Address: "Writes keep their order.\nA reload\nkeeps it too.",
	} {
		if got := listedNode(t, nodes, graphstore.KindCriterion, lastID(address)).Text; got != want {
			t.Errorf("the criterion %s reads %q, want %q", address, got, want)
		}
	}
	stored := func() [2]int64 {
		t.Helper()
		return [2]int64{
			apitest.CountRows(t, rig.database, `select count(*) from graph_nodes where kind = 'criterion'`),
			apitest.CountRows(t, rig.database, `select count(*) from graph_tuples where from_kind = 'criterion'`),
		}
	}
	before := stored()
	for name, op := range map[string]map[string]any{
		"a create with no text":         {"op": "create", "kind": "criterion", "text": "", "under": comment},
		"a create of blank line ends":   {"op": "create", "kind": "criterion", "text": " \r\n\t\r ", "under": comment},
		"an edit to blank line ends":    nodeOp("text", edited, "text", "\r\n \r"),
		"an edit to spaces and nothing": nodeOp("text", edited, "text", "   "),
	} {
		rig.refused(name, rig.send("alice", op), http.StatusBadRequest, "NODE_OPERATION_INPUT")
	}
	if after := stored(); after != before {
		t.Errorf("the refused writes leave %v criteria and criterion tuples, want %v", after, before)
	}
}
