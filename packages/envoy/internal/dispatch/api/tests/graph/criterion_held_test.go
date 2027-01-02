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

// TestACriterionIsWrittenOnAnIssueWithNoParentAndNotOnAChildIssue reads one store through a test
// server that opens the criterion writes on every issue and through a server that opens them where
// the issue takes them. The second writes a criterion, and a requirement under it, on an issue with
// no parent, and answers may_write_criteria true there. On a child issue, a view of its parent, it
// refuses a create and a restore of a criterion, a create of a requirement under one and a move of
// a comment under one, each 400 NODE_NEEDS_SOURCE naming the issue, stores no node, no tuple and
// no node.changed, still edits the words of a criterion the store holds there, and answers
// may_write_criteria false. No criterion write adds a version to either issue's documents.
func TestACriterionIsWrittenOnAnIssueWithNoParentAndNotOnAChildIssue(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	child := rig
	child.issue = apitest.CreateIssue(t, rig.handler, map[string]any{"project": "TREE", "title": "A view", "parent": rig.issue}, "alice").Key
	versions := func() int64 {
		t.Helper()
		return apitest.CountRows(t, rig.database,
			`select count(*) from artifact_versions v join artifacts a on a.id = v.artifact_id where a.issue_key in ($1, $2)`, rig.issue, child.issue)
	}
	documents := versions()
	post := child.comment("alice", map[string]any{"body": "Every write keeps its order."})
	other := child.comment("alice", map[string]any{"body": "Reloads keep it too."})
	standing := child.criterion("alice", post, "A reload keeps the order.")
	gone := child.write("alice deletes a criterion", "alice", nodeOp("delete", child.criterion("alice", post, "A rule.")))[0]

	served := rig
	served.handler, _, _ = testserver.NewTestServer(t, testserver.TestServerOptions{Store: rig.database})
	top := served.comment("alice", map[string]any{"body": "The top issue's words."})
	criterion := served.criterion("alice", top, "The top issue keeps the order.")
	served.create("a requirement under the top issue's criterion", "alice", map[string]any{"kind": "requirement", "text": "Writes keep their order.", "under": criterion.Address})
	listedNode(t, served.conversationNodes("bob", true), "criterion", lastID(criterion.Address))

	view := child
	view.handler = served.handler
	stored := func() [3]int64 {
		t.Helper()
		return [3]int64{
			apitest.CountRows(t, rig.database, `select count(*) from graph_nodes where kind in ('criterion', 'requirement')`),
			apitest.CountRows(t, rig.database, `select count(*) from graph_tuples`),
			int64(len(nodeChangedEvents(t, rig.database, child.issue))),
		}
	}
	before := stored()
	for name, op := range map[string]map[string]any{
		"a criterion":                             {"op": "create", "kind": "criterion", "text": "A rule.", "under": post},
		"a restore of a criterion":                nodeOp("restore", gone),
		"a requirement under a criterion":         {"op": "create", "kind": "requirement", "text": "Writes keep their order.", "under": standing.Address},
		"a move of a comment under a criterion":   {"op": "move", "node": other, "under": standing.Address},
		"a move of the criterion under a comment": nodeOp("move", standing, "under", other),
	} {
		response := view.send("alice", op)
		view.refused(name+" on the child issue", response, http.StatusBadRequest, "NODE_NEEDS_SOURCE")
		if !strings.Contains(response.Body.String(), "issue "+child.issue+" is a child issue") {
			t.Errorf("%s on the child issue: the refusal %s does not name the child issue", name, response.Body.String())
		}
	}
	if after := stored(); after != before {
		t.Errorf("the refused writes leave %v nodes, tuples and node.changed events, want %v", after, before)
	}
	view.write("alice edits the child issue's criterion", "alice", nodeOp("text", standing, "text", "A reload keeps every order."))
	for _, reader := range []struct {
		name string
		rig  nodeOperationsRig
		want bool
	}{{"the issue with no parent", served, true}, {"the child issue", view, false}} {
		for _, criteria := range []bool{false, true} {
			read := apitest.DecodeBody[displaymodel.IssueTreeRead](t, reader.rig.conversationRead("alice", criteria))
			switch {
			case !criteria && read.MayWriteCriteria != nil:
				t.Errorf("%s answers may_write_criteria %v without include=criteria, want none", reader.name, *read.MayWriteCriteria)
			case criteria && (read.MayWriteCriteria == nil || *read.MayWriteCriteria != reader.want):
				t.Errorf("%s answers may_write_criteria %v to alice with include=criteria, want %t", reader.name, read.MayWriteCriteria, reader.want)
			}
		}
	}
	if after := versions(); after != documents {
		t.Errorf("the criterion writes leave %d versions of the two issues' documents, want %d", after, documents)
	}
}
