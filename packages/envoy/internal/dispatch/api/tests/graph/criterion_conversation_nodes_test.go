//go:build testhooks

package graph_test

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

type conversationNodesRead struct {
	target string
	want   bool
}

func conversationNodesReads(issue string, without, with bool) []conversationNodesRead {
	var reads []conversationNodesRead
	for _, target := range issueReadsOfConversationNodes(issue) {
		reads = append(reads, conversationNodesRead{target: target, want: without})
	}
	return append(reads, conversationNodesRead{target: "/api/v2/issues/" + issue + "?exclude=artifacts&include=conversation_nodes,criteria", want: with})
}

// An issue whose conversation holds criteria under messages and no requirement or check reads
// conversation_nodes false for a second reader on GET /api/v1/issues/{key} and on GET
// /api/v2/issues/{key} with include=conversation_nodes, as that reader's conversation read without
// include=criteria lists nothing, and true with include=conversation_nodes,criteria, as the read
// with include=criteria lists the criteria. include=criteria alone adds no member. A requirement
// under a criterion counts either way: the read without include=criteria lists it under the
// criterion's message.
func TestAnIssueWithOnlyCriteriaUnderMessagesHoldsConversationNodesOnlyWithIncludeCriteria(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	holds := func(when string, without, with bool) {
		t.Helper()
		for _, read := range conversationNodesReads(rig.issue, without, with) {
			response := apitest.WantStatus(t, "read "+read.target, apitest.DispatchRequest(t, rig.handler, http.MethodGet, read.target, nil, "bob"), http.StatusOK)
			if got := string(apitest.DecodeBody[map[string]json.RawMessage](t, response)["conversation_nodes"]); got != strconv.FormatBool(read.want) {
				t.Errorf("%s: bob's GET %s answers conversation_nodes %s, want %t", when, read.target, got, read.want)
			}
		}
	}
	lists := func(criteria bool) map[string]int {
		t.Helper()
		kinds := map[string]int{}
		for _, node := range rig.conversationNodes("bob", criteria) {
			kinds[node.Kind]++
		}
		return kinds
	}
	own := rig.message("alice", map[string]any{"body": "Every write keeps its order."})
	agents := rig.message(nodeOperationsAgent, map[string]any{"body": "I would keep the order."})
	holds("with only messages", false, false)
	first := rig.criterion("alice", own, "Writes keep their order.")
	rig.criterion(nodeOperationsAgent, own, "A reload reads the same order.")
	rig.criterion("alice", agents, "The agent's words count too.")
	holds("with three criteria under the messages", false, true)
	if without := lists(false); len(without) != 0 {
		t.Errorf("bob's conversation read without include=criteria lists %v, want nothing", without)
	}
	if with := lists(true); with[graphstore.KindCriterion] != 3 || with[graphstore.KindRequirement]+with[graphstore.KindCheck] != 0 {
		t.Errorf("bob's conversation read with include=criteria lists %v, want the 3 criteria and no requirement or check", with)
	}
	alone := "/api/v2/issues/" + rig.issue + "?exclude=artifacts&include=criteria"
	response := apitest.WantStatus(t, "read "+alone, apitest.DispatchRequest(t, rig.handler, http.MethodGet, alone, nil, "bob"), http.StatusOK)
	if _, given := apitest.DecodeBody[map[string]json.RawMessage](t, response)["conversation_nodes"]; given {
		t.Errorf("bob's GET %s answers conversation_nodes: %s, want no such member", alone, response.Body.String())
	}

	requirement := rig.requirement("alice", first.Address)
	holds("with a requirement under alice's criterion", true, true)
	if without := lists(false); without[graphstore.KindRequirement] != 1 || without[graphstore.KindCriterion] != 0 {
		t.Errorf("bob's conversation read without include=criteria lists %v, want the requirement and no criterion", without)
	}
	if withdrawn := rig.write("alice withdraws her requirement", "alice", nodeOp("delete", requirement))[0]; withdrawn.State != graphstore.StateGone {
		t.Fatalf("the withdrawn requirement is %s, want gone", withdrawn.State)
	}
	holds("after alice withdraws the requirement", false, true)
	if without := lists(false); len(without) != 0 {
		t.Errorf("after alice withdraws the requirement, bob's conversation read without include=criteria lists %v, want nothing", without)
	}
}
