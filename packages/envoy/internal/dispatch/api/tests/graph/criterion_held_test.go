//go:build testhooks

package graph_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// TestNoIssueTakesACriterionWriteYet reads one store through two servers: one that opens the
// criterion writes on every issue, as a test server may, and one that opens them only where the
// issue takes criteria, which no issue does yet. The second refuses a create of a criterion, a
// create of a requirement under one, a move of a requirement, of a comment and of the criterion
// itself, each 400 NODE_OPERATION_INPUT naming the issue, and stores no node, no tuple and no
// node.changed. It still writes a requirement under the comment, edits the criterion's words, and
// reads the criterion with include=criteria. No criterion write of either server adds a version to
// the issue's spec document.
func TestNoIssueTakesACriterionWriteYet(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	versions := func() int64 {
		t.Helper()
		return apitest.CountRows(t, rig.database,
			`select count(*) from artifact_versions v join artifacts a on a.id = v.artifact_id where a.issue_key = $1`, rig.issue)
	}
	document := versions()
	comment := rig.comment("alice", map[string]any{"body": "Every write keeps its order."})
	other := rig.comment("alice", map[string]any{"body": "Reloads keep it too."})
	criterion := rig.criterion("alice", comment, "A reload keeps the order.")
	rig.requirement("alice", criterion.Address)
	criterion = rig.write("alice moves her criterion", "alice", nodeOp("move", criterion, "under", other))[0]
	loose := rig.requirement("alice", comment)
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
		"a move of a requirement under a criterion": nodeOp("move", loose, "under", criterion.Address),
		"a move of a comment under a criterion":     {"op": "move", "node": comment, "under": criterion.Address},
		"a move of the criterion":                   nodeOp("move", criterion, "under", comment),
	} {
		response := held.send("alice", op)
		held.refused(name, response, http.StatusBadRequest, "NODE_OPERATION_INPUT")
		if !strings.Contains(response.Body.String(), "issue "+rig.issue+" takes no criterion write yet") {
			t.Errorf("%s: the refusal %s does not say the issue takes no criterion write yet", name, response.Body.String())
		}
	}
	if after := stored(); after != before {
		t.Errorf("the held writes leave %v nodes, tuples and node.changed events, want %v", after, before)
	}
	held.write("a requirement under the comment", "alice", map[string]any{"op": "create", "kind": "requirement",
		"text": "Reloads keep their order.", "under": comment})
	held.write("alice edits her criterion", "alice", nodeOp("text", criterion, "text", "A reload keeps every order."))
	if listed := listedNode(t, held.conversationNodes("bob", true), "criterion", lastID(criterion.Address)); listed.Text != "A reload keeps every order." {
		t.Errorf("the criterion reads %q after its edit, want its new words", listed.Text)
	}
	if after := versions(); after != document {
		t.Errorf("the criterion writes leave %d versions of the issue's documents, want %d", after, document)
	}
	for name, server := range map[string]nodeOperationsRig{"the open server": rig, "the held server": held} {
		for _, criteria := range []bool{false, true} {
			read := apitest.DecodeBody[displaymodel.IssueTreeRead](t, server.conversationRead("alice", criteria))
			switch want := name == "the open server"; {
			case !criteria && read.MayWriteCriteria != nil:
				t.Errorf("%s answers may_write_criteria %v without include=criteria, want none", name, *read.MayWriteCriteria)
			case criteria && (read.MayWriteCriteria == nil || *read.MayWriteCriteria != want):
				t.Errorf("%s answers may_write_criteria %v to alice with include=criteria, want %t", name, read.MayWriteCriteria, want)
			}
		}
	}
}
