//go:build testhooks

package graph_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

// childRig is an issue, rig.issue, with a child issue and a grandchild. The issue holds a
// requirement, rule, and a plan with the steps t1 and t2.
type childRig struct {
	nodeOperationsRig
	child, grandchild string
	rule              nodeOperationAnswer
}

func newChildRig(t *testing.T) childRig {
	t.Helper()
	rig := childRig{nodeOperationsRig: newNodeOperationsRig(t)}
	rig.rule = rig.requirement("alice", rig.source())
	rig.plan(rig.issue, apitest.PlanTaskServing("t1", "")+"\n"+apitest.PlanTaskServing("t2", ""))
	rig.child = rig.issueUnder("TREE", rig.issue)
	rig.grandchild = rig.issueUnder("TREE", rig.child)
	return rig
}

func (r childRig) issueUnder(project, parent string) string {
	r.t.Helper()
	body := map[string]string{"project": project, "title": uuid.NewString(), "spec": "Its spec.\n"}
	if parent != "" {
		body["parent"] = parent
	}
	return apitest.DecodeBody[struct{ Key string }](r.t, apitest.WantStatus(r.t, "create an issue under "+parent,
		apitest.DispatchRequest(r.t, r.handler, http.MethodPost, "/api/v1/issues", body, "alice"), http.StatusCreated)).Key
}

func (r childRig) plan(issue, markdown string) {
	r.t.Helper()
	documents := "/api/v1/issues/" + issue + "/artifacts"
	apitest.WantStatus(r.t, "write the plan of "+issue, apitest.DispatchRequest(r.t, r.handler, http.MethodPost, documents, map[string]any{
		"name": "plan.md", "content": markdown, "precondition": apitest.UploadBaseNamed(r.t, r.handler, documents, "plan.md"),
	}, "alice"), http.StatusCreated)
}

func stepOf(issue, id string) string { return "dispatch://" + issue + "/artifact/plan-md#b-" + id }

func (r childRig) on(issue string) nodeOperationsRig {
	r.issue = issue
	return r.nodeOperationsRig
}

func proposal(under string) map[string]any {
	return map[string]any{"op": "create", "kind": "requirement", "text": "The child keeps its order.", "under": under}
}

func checkOf(under string, serves ...string) map[string]any {
	op := map[string]any{"op": "create", "kind": "check", "text": "Two writes read back in order.", "serves": serves,
		"fields": map[string]string{"when": "after_merge"}}
	if under != "" {
		op["under"] = under
	}
	return op
}

// refusedUnder sends op to issue, wants it refused NODE_NEEDS_SOURCE with nothing stored, and answers
// the refusal's words with the node's own id and the address op names taken out.
func (r childRig) refusedUnder(name, issue, login string, op map[string]any) string {
	r.t.Helper()
	return r.refusedWith(name, issue, login, "NODE_NEEDS_SOURCE", op, op["under"].(string))
}

func (r childRig) refusedWith(name, issue, login, code string, op map[string]any, address string) string {
	r.t.Helper()
	nodes, tuples := r.storedNodes()
	response := r.sendTo(issue, login, op)
	r.refused(name, response, http.StatusBadRequest, code)
	if afterNodes, afterTuples := r.storedNodes(); afterNodes != nodes || afterTuples != tuples {
		r.t.Errorf("%s: the refused write left %d nodes and %d tuples, want %d and %d", name, afterNodes, afterTuples, nodes, tuples)
	}
	words := apitest.DecodeBody[apitest.ApiErrorBody](r.t, response).Error
	words = strings.ReplaceAll(words, strings.TrimPrefix(address, "dispatch://"), "<address>")
	if _, rest, named := strings.Cut(words, "the requirement "); named {
		if id, _, cut := strings.Cut(rest, " "); cut {
			words = strings.ReplaceAll(words, id, "<node>")
		}
	}
	if _, rest, named := strings.Cut(words, "the check "); named {
		if id, _, cut := strings.Cut(rest, " "); cut {
			words = strings.ReplaceAll(words, id, "<node>")
		}
	}
	return words
}

type aboveNode struct {
	Kind        string           `json:"kind"`
	ID          string           `json:"id"`
	State       string           `json:"state"`
	Text        string           `json:"text"`
	Parent      map[string]any   `json:"parent"`
	Serves      []string         `json:"serves"`
	ServesAbove []map[string]any `json:"serves_above"`
}

func (r childRig) conversation(issue, login string) (raw string, nodes []aboveNode) {
	r.t.Helper()
	response := apitest.WantStatus(r.t, "read the conversation of "+issue+" as "+login, apitest.DispatchRequest(r.t, r.handler, http.MethodGet,
		"/api/v2/issues/"+issue+"/tree?view=conversation", nil, login), http.StatusOK)
	return response.Body.String(), apitest.DecodeBody[struct {
		Nodes []aboveNode `json:"nodes"`
	}](r.t, response).Nodes
}

func (r childRig) nodeIn(issue, login, address string) aboveNode {
	r.t.Helper()
	raw, nodes := r.conversation(issue, login)
	for _, node := range nodes {
		if node.ID == idOf(address) {
			return node
		}
	}
	r.t.Fatalf("the conversation of %s, read by %s, does not list %s: %s", issue, login, address, raw)
	return aboveNode{}
}

func (r childRig) order(issue string) []string {
	r.t.Helper()
	var ids []string
	_, nodes := r.conversation(issue, "bob")
	for _, node := range nodes {
		ids = append(ids, node.ID)
	}
	return ids
}

func TestAChildRequirementUnderItsOwnCommentIsRefused(t *testing.T) {
	t.Parallel()
	rig := newChildRig(t)
	words := rig.refusedUnder("a requirement of a child issue under the child's own comment", rig.child, "alice",
		proposal(rig.on(rig.child).comment("alice", map[string]any{"body": "Keep the order."})))
	for _, names := range []string{"a requirement of the parent issue", "plan_task"} {
		if !strings.Contains(words, names) {
			t.Errorf("the refusal says %q, want it to name %s among what this issue accepts", words, names)
		}
	}
}

func TestAChildRequirementStandsUnderARequirementOrAPlanStepOfItsParentIssueAndNothingElse(t *testing.T) {
	t.Parallel()
	rig := newChildRig(t)
	for name, under := range map[string]string{
		"a requirement of the parent issue":                          rig.rule.Address,
		"a plan step of the parent issue":                            stepOf(rig.issue, "t1"),
		"a plan step of the parent issue, addressed by its plan tab": "dispatch://" + rig.issue + "/plan#b-t2",
	} {
		t.Logf("%s: %s", name, under)
		if written := rig.on(rig.child).requirement(nodeOperationsAgent, under); written.State != graphstore.StateProposed {
			t.Errorf("a requirement under %s is %s, want proposed", name, written.State)
		}
	}
	own := rig.on(rig.child).requirement("alice", rig.rule.Address)
	rig.plan(rig.child, apitest.PlanTaskServing("t1", ""))
	sibling := rig.issueUnder("TREE", rig.issue)
	deleted := rig.requirement("alice", rig.source())
	rig.write("delete a requirement of the parent issue", "alice", nodeOp("delete", deleted))
	documents := "/api/v1/issues/" + rig.issue + "/artifacts"
	apitest.WantStatus(t, "write another document of the parent issue", apitest.DispatchRequest(t, rig.handler, http.MethodPost, documents,
		map[string]any{"name": "notes.md", "content": ":::requirement{#r1}\nA requirement of the document.\n:::\n"}, "alice"), http.StatusCreated)
	for name, under := range map[string]string{
		"the child's own message":                           rig.on(rig.child).source(),
		"a message of the parent issue":                     rig.source(),
		"another requirement of the child":                  own.Address,
		"a plan step of the child":                          stepOf(rig.child, "t1"),
		"a requirement of an issue beside it":               rig.on(sibling).requirement("alice", rig.rule.Address).Address,
		"a requirement of an issue under it":                rig.on(rig.grandchild).requirement("alice", own.Address).Address,
		"a requirement of the parent issue that is deleted": deleted.Address,
		"a block of the parent issue that is no plan step":  "dispatch://" + rig.issue + "/artifact/notes-md#b-r1",
		"a block that no document holds":                    stepOf(rig.issue, "t9"),
		"the parent issue itself":                           "dispatch://" + rig.issue,
	} {
		rig.refusedUnder("a requirement of a child issue under "+name, rig.child, "alice", proposal(under))
	}
	rig.refusedUnder("a requirement of a grandchild under one of its grandparent issue", rig.grandchild, "alice", proposal(rig.rule.Address))
	rig.refusedUnder("a requirement of a grandchild under a plan step of its grandparent issue", rig.grandchild, "alice", proposal(stepOf(rig.issue, "t1")))
}

func TestARequirementOfAnIssueWithNoParentStandsUnderNoRequirementAndNoPlanStep(t *testing.T) {
	t.Parallel()
	rig := newChildRig(t)
	rig.requirement("alice", rig.source())
	below := rig.on(rig.child).requirement("alice", rig.rule.Address)
	for name, under := range map[string]string{
		"its own requirement": rig.rule.Address, "its own plan step": stepOf(rig.issue, "t1"), "a requirement of its child": below.Address,
	} {
		if words := rig.refusedUnder("a requirement of an issue with no parent under "+name, rig.issue, "alice", proposal(under)); strings.Contains(words, "parent issue") {
			t.Errorf("the refusal under %s says %q, and the issue has no parent issue", name, words)
		}
	}
	rig.refusedWith("a check of an issue with no parent that serves a requirement of its child", rig.issue, "alice", "NODE_OPERATION_INPUT",
		checkOf(rig.source(), below.Address), below.Address)
	if check := rig.write("a check under a message", "alice", checkOf(rig.source(), rig.rule.Address))[0]; check.State != graphstore.StateSettled {
		t.Errorf("a check of an issue with no parent under its message is %s, want settled", check.State)
	}
}

func TestAChildsCheckStandsUnderARequirementItServesOfItsIssueOrOfOneAbove(t *testing.T) {
	t.Parallel()
	rig := newChildRig(t)
	of, below := rig.on(rig.child), rig.on(rig.grandchild)
	own := of.requirement("alice", rig.rule.Address)
	for name, op := range map[string]map[string]any{
		"its own requirement":                                checkOf("", own.Address),
		"a requirement of its parent issue":                  checkOf("", rig.rule.Address),
		"its own requirement, and one of its parent issue":   checkOf("", own.Address, rig.rule.Address),
		"its parent's, and it serves another of its own too": checkOf(rig.rule.Address, own.Address, rig.rule.Address),
	} {
		if check := of.write("a check under "+name, "alice", op)[0]; check.State != graphstore.StateSettled {
			t.Errorf("a check under %s is %s, want settled", name, check.State)
		}
	}
	far := below.write("a check of a grandchild that serves a requirement two issues above", "alice", checkOf("", rig.rule.Address))[0]
	below.write("the check serves one of the issue between too", "alice", nodeOp("set", far, "serves", []string{rig.rule.Address, own.Address}))

	words := rig.refusedUnder("a check of a child issue under the child's own message", rig.child, "alice", checkOf(of.source(), rig.rule.Address))
	if !strings.Contains(words, "a requirement it serves") {
		t.Errorf("the refusal says %q, want it to name a requirement it serves", words)
	}
	rig.refusedUnder("a check under a plan step of the parent issue", rig.child, "alice", checkOf(stepOf(rig.issue, "t1"), rig.rule.Address))
	rig.refusedUnder("a check under a requirement it does not serve", rig.child, "alice", checkOf(rig.rule.Address, own.Address))
	sibling := rig.on(rig.issueUnder("TREE", rig.issue)).requirement("alice", rig.rule.Address)
	rig.refusedWith("a check that serves a requirement of an issue beside it", rig.child, "alice", "NODE_OPERATION_INPUT",
		checkOf(own.Address, own.Address, sibling.Address), sibling.Address)
	lower := below.requirement("alice", own.Address)
	rig.refusedWith("a check that serves a requirement of an issue under it", rig.child, "alice", "NODE_OPERATION_INPUT",
		checkOf(own.Address, own.Address, lower.Address), lower.Address)
}

func TestANodeWrittenBeforeItsIssueHadAParentStaysAndTakesEveryWriteButAMoveToSuchAPlace(t *testing.T) {
	t.Parallel()
	rig := newChildRig(t)
	key := rig.issueUnder("TREE", "")
	of := rig.on(key)
	source := of.source()
	first, second := of.requirement(nodeOperationsAgent, source), of.requirement("alice", source)
	check := of.write("a check under a message", "alice", checkOf(source, second.Address))[0]
	rig.link(key, rig.issue)

	for _, node := range []nodeOperationAnswer{first, second, check} {
		read := rig.nodeIn(key, "bob", node.Address)
		if read.Parent["id"] != idOf(source) || read.ServesAbove != nil {
			t.Errorf("%s reads under %v serving above %v, want under the message %s and nothing above", node.Address, read.Parent, read.ServesAbove, source)
		}
	}
	first = of.write("edit it", "alice", map[string]any{"op": "text", "node": first.Address, "text": "Other words."})[0]
	first = of.write("reject it", "alice", nodeOp("delete", first))[0]
	first = of.write("restore it", "alice", nodeOp("restore", first))[0]
	first = of.write("accept it", "alice", nodeOp("settle", first))[0]
	first = of.write("move it after the other under the message both stand under", "alice", nodeOp("move", first, "under", source, "after", second.Address))[0]
	check = of.write("set a field of the check", "alice", nodeOp("set", check, "fields", map[string]string{"when": "default_branch"}))[0]
	rig.refusedUnder("move it under another message of its issue", key, "alice", nodeOp("move", first, "under", of.source()))
	of.write("move it under a requirement of the parent issue", "alice", nodeOp("move", first, "under", rig.rule.Address))
	of.write("delete the check", "alice", nodeOp("delete", check))
}

func (r childRig) link(issue, parent string) {
	r.t.Helper()
	apitest.WantStatus(r.t, "give "+issue+" the parent "+parent, apitest.DispatchRequest(r.t, r.handler, http.MethodPatch,
		"/api/v1/issues/"+issue, map[string]any{"parent": parent}, "alice"), http.StatusOK)
}

func TestAMoveOfAChildRequirementToItsOwnCommentIsRefused(t *testing.T) {
	t.Parallel()
	rig := newChildRig(t)
	of := rig.on(rig.child)
	node := of.requirement("alice", rig.rule.Address)
	rig.refusedUnder("move a child's requirement under the child's own comment", rig.child, "alice",
		nodeOp("move", node, "under", of.comment("alice", map[string]any{"body": "Keep the order."})))
	moved := of.write("move it under a plan step of the parent issue", "alice", nodeOp("move", node, "under", stepOf(rig.issue, "t1")))[0]
	if above := rig.nodeIn(rig.child, "bob", moved.Address).ServesAbove; len(above) != 1 || above[0]["address"] != stepOf(rig.issue, "t1") {
		t.Errorf("the moved requirement reads serving above %v, want the step alone", above)
	}
}

func TestAParentDeletedLaterLeavesTheChildsNodesWhereTheyAre(t *testing.T) {
	t.Parallel()
	rig := newChildRig(t)
	of := rig.on(rig.child)
	rule := of.requirement("alice", rig.rule.Address)
	step := of.requirement("alice", stepOf(rig.issue, "t1"))
	check := of.write("a check of the parent's requirement alone", "alice", checkOf("", rig.rule.Address))[0]
	alone := rig.write("delete the parent's requirement, which only a child's nodes serve", "alice", nodeOp("delete", rig.rule))[0]
	if alone.State != graphstore.StateGone {
		t.Fatalf("the deleted requirement is %s, want gone", alone.State)
	}
	rig.plan(rig.issue, apitest.PlanTaskServing("t2", ""))
	for address, want := range map[string]map[string]any{
		rule.Address:  {"address": rig.rule.Address, "kind": "requirement", "issue": rig.issue, "first_line": "Writes keep their order.", "removed": true},
		check.Address: {"address": rig.rule.Address, "kind": "requirement", "issue": rig.issue, "first_line": "Writes keep their order.", "removed": true},
		step.Address:  {"address": stepOf(rig.issue, "t1"), "kind": "plan_task", "issue": rig.issue, "first_line": "Do the work.", "removed": true},
	} {
		node := rig.nodeIn(rig.child, "bob", address)
		if len(node.ServesAbove) != 1 || !reflect.DeepEqual(node.ServesAbove[0], want) {
			t.Errorf("%s reads serving above %v, want %v alone", address, node.ServesAbove, want)
		}
	}
	of.write("edit each of them", "alice", nodeOp("text", rule, "text", "Other words."), nodeOp("text", step, "text", "Other words."),
		nodeOp("text", check, "text", "Other words."))
	gone := of.write("delete the requirement", "alice", map[string]any{"op": "delete", "node": rule.Address})[0]
	rig.refusedWith("restore it under a parent that is deleted", rig.child, "alice", "NODE_NEEDS_SOURCE", nodeOp("restore", gone), rig.rule.Address)
}

func TestAChildRequirementComesBackWhereItStood(t *testing.T) {
	t.Parallel()
	rig := newChildRig(t)
	of := rig.on(rig.child)
	for name, under := range map[string]string{"a requirement": rig.rule.Address, "a plan step": stepOf(rig.issue, "t1")} {
		gone := of.write("delete one under "+name, "alice", nodeOp("delete", of.requirement("alice", under)))[0]
		back := of.write("restore one under "+name, "alice", nodeOp("restore", gone))[0]
		if above := rig.nodeIn(rig.child, "bob", back.Address).ServesAbove; back.State != graphstore.StateSettled || len(above) != 1 || above[0]["address"] != under {
			t.Errorf("the restored requirement is %s serving above %v, want settled under %s", back.State, above, under)
		}
	}
}

func TestAWriterWhoMayNotReadTheParentIssueGetsTheRefusalOfAnUnknownAddress(t *testing.T) {
	t.Parallel()
	rig := newChildRig(t)
	elsewhere := apitest.CreateInteractionIssue(t, rig.handler, "ELSE", "A tree of another project", "Its spec.\n").Key
	above := rig.on(elsewhere).requirement("alice", rig.on(elsewhere).source())
	rig.plan(elsewhere, apitest.PlanTaskServing("t1", ""))
	child := rig.issueUnder("TREE", elsewhere)
	of := rig.on(child)
	of.requirement("bob", above.Address)
	apitest.SeedExec(t, rig.database, "make the other project alice's own", `update projects set owner = 'alice', visibility = 'private' where key = 'ELSE'`)
	own := of.requirement("alice", above.Address)
	of.requirement("alice", stepOf(elsewhere, "t1"))
	check := of.write("a check of alice's", "alice", checkOf("", own.Address, above.Address))[0]

	unknown, unknownStep := "dispatch://requirement/"+uuid.NewString(), stepOf(elsewhere, "t9")
	same := func(name, code, hidden, missing string, op func(address string) map[string]any) {
		t.Helper()
		said := rig.refusedWith(name+" the writer may not read", child, "bob", code, op(hidden), hidden)
		if want := rig.refusedWith(name+" no node holds", child, "bob", code, op(missing), missing); said != want {
			t.Errorf("%s the writer may not read is refused with %q, want the words of one no node holds, %q", name, said, want)
		}
	}
	same("a requirement under one", "NODE_NEEDS_SOURCE", above.Address, unknown, proposal)
	same("a requirement under a step", "NODE_NEEDS_SOURCE", stepOf(elsewhere, "t1"), unknownStep, proposal)
	same("a requirement right after a node under one", "NODE_NEEDS_SOURCE", above.Address, unknown, func(address string) map[string]any {
		op := proposal(address)
		op["after"] = own.Address
		return op
	})
	same("a move under one", "NODE_NEEDS_SOURCE", above.Address, unknown, func(address string) map[string]any {
		return map[string]any{"op": "move", "node": own.Address, "under": address}
	})
	same("a check under one", "NODE_NEEDS_SOURCE", above.Address, unknown, func(address string) map[string]any { return checkOf("", address) })
	same("a check that serves one beside its own", "NODE_OPERATION_INPUT", above.Address, unknown, func(address string) map[string]any {
		return checkOf(own.Address, own.Address, address)
	})
	plain := of.write("a check of its own requirement alone", "alice", checkOf("", own.Address))[0]
	same("a set of serves that names one", "NODE_OPERATION_INPUT", above.Address, unknown, func(address string) map[string]any {
		return map[string]any{"op": "set", "node": plain.Address, "revision": plain.Revision, "serves": []string{own.Address, address}}
	})
	of.write("bob edits the words of a check that serves one he may not read", "bob",
		map[string]any{"op": "text", "node": check.Address, "revision": check.Revision, "text": "Other words."})
}

func TestAReaderWhoMayNotReadTheParentIssueSeesOnlyThatTheNodeServesSomething(t *testing.T) {
	t.Parallel()
	rig := newChildRig(t)
	elsewhere := apitest.CreateInteractionIssue(t, rig.handler, "ELSE", "A tree of another project", "Its spec.\n").Key
	const words = "A rule of the parent issue."
	rule1, rule2 := proposal(rig.on(elsewhere).source()), proposal(rig.on(elsewhere).source())
	rule1["text"], rule2["text"] = words, words
	theirs := rig.on(elsewhere).write("two requirements of the parent issue", "alice", rule1, rule2)
	above, other := theirs[0], theirs[1]
	rig.plan(elsewhere, apitest.PlanTaskServing("t1", ""))
	child := rig.issueUnder("TREE", elsewhere)
	of := rig.on(child)
	rule, step := of.requirement("alice", above.Address), of.requirement("alice", stepOf(elsewhere, "t1"))
	check := of.write("a check of its own requirement and two of the parent's", "alice", checkOf("", above.Address, rule.Address, other.Address))[0]
	apitest.SeedExec(t, rig.database, "make the other project alice's own", `update projects set owner = 'alice', visibility = 'private' where key = 'ELSE'`)

	raw, _ := rig.conversation(child, "bob")
	for _, hidden := range []string{elsewhere, idOf(above.Address), idOf(other.Address), words, "Do the work."} {
		if strings.Contains(raw, hidden) {
			t.Errorf("a reader who may not read %s reads %q in %s", elsewhere, hidden, raw)
		}
	}
	for _, address := range []string{rule.Address, step.Address, check.Address} {
		node := rig.nodeIn(child, "bob", address)
		if len(node.ServesAbove) != 1 || node.ServesAbove[0] == nil || len(node.ServesAbove[0]) != 0 {
			t.Errorf("%s reads serving above %v for a reader who may not read it, want one empty entry", address, node.ServesAbove)
		}
	}
	if serves := rig.nodeIn(child, "bob", check.Address).Serves; !slices.Equal(serves, []string{rule.Address}) {
		t.Errorf("the check reads serving %v for a reader who may not read the parent issue, want its own %s alone", serves, rule.Address)
	}
	if node := rig.nodeIn(child, "alice", check.Address); len(node.ServesAbove) != 2 || len(node.Serves) != 3 {
		t.Errorf("the check reads serving %v and above %v for alice, want all three and the two of the parent issue", node.Serves, node.ServesAbove)
	}
}

func TestTheConversationOfAChildIssueListsItsNodesAtTheTopWithWhatTheyServeAbove(t *testing.T) {
	t.Parallel()
	rig := newChildRig(t)
	before, _ := rig.conversation(rig.issue, "bob")
	of := rig.on(rig.child)
	rule, step := of.requirement("alice", rig.rule.Address), of.requirement(nodeOperationsAgent, stepOf(rig.issue, "t1"))
	above := of.write("a check of the parent's requirement", "alice", checkOf("", rig.rule.Address))[0]
	own := of.write("a check of its own requirement", "alice", checkOf("", rule.Address))[0]
	theRule := map[string]any{"address": rig.rule.Address, "kind": "requirement", "issue": rig.issue, "first_line": "Writes keep their order."}
	theStep := map[string]any{"address": stepOf(rig.issue, "t1"), "kind": "plan_task", "issue": rig.issue, "first_line": "Do the work."}
	for _, want := range []struct {
		address, parent string
		above           []map[string]any
	}{
		{rule.Address, rig.child, []map[string]any{theRule}},
		{step.Address, rig.child, []map[string]any{theStep}},
		{above.Address, rig.child, []map[string]any{theRule}},
		{own.Address, idOf(rule.Address), nil},
	} {
		node := rig.nodeIn(rig.child, "bob", want.address)
		if node.Parent["id"] != want.parent || !reflect.DeepEqual(node.ServesAbove, want.above) {
			t.Errorf("%s reads under %v serving above %v, want under %s and %v", want.address, node.Parent, node.ServesAbove, want.parent, want.above)
		}
	}
	if order := rig.order(rig.child); !slices.Equal(order, []string{idOf(rule.Address), idOf(own.Address), idOf(step.Address), idOf(above.Address)}) {
		t.Errorf("the child's conversation reads %v, want its nodes in the order they were made, each check under its own requirement", order)
	}
	if after, _ := rig.conversation(rig.issue, "bob"); after != before {
		t.Errorf("the parent issue's conversation reads %s once its child holds nodes, want it as before, %s", after, before)
	}
}

func TestTwoChildIssuesUnderOneRequirementDoNotDisturbEachOther(t *testing.T) {
	t.Parallel()
	rig := newChildRig(t)
	beside := rig.issueUnder("TREE", rig.issue)
	one, two := rig.on(rig.child), rig.on(beside)
	for _, under := range []string{rig.rule.Address, stepOf(rig.issue, "t1")} {
		after := func(address string) map[string]any {
			op := proposal(under)
			op["after"] = address
			return op
		}
		theirs := two.requirement("alice", under)
		first, last := one.requirement("alice", under), one.requirement("alice", under)
		top := one.write("a requirement first under "+under, "alice", after(under))[0]
		middle := one.write("a requirement after the first", "alice", after(first.Address))[0]
		moved := one.write("move the last after the top", "alice", nodeOp("move", last, "under", under, "after", top.Address))[0]
		want := []string{idOf(top.Address), idOf(moved.Address), idOf(first.Address), idOf(middle.Address)}
		order := slices.DeleteFunc(rig.order(rig.child), func(id string) bool { return !slices.Contains(want, id) })
		if !slices.Equal(order, want) {
			t.Errorf("the child's nodes under %s stand as %v, want %v", under, order, want)
		}
		rig.refusedWith("a requirement right after one of another child issue", rig.child, "alice", "UNDER_INPUT", after(theirs.Address), theirs.Address)
		if order := rig.order(beside); !slices.Contains(order, idOf(theirs.Address)) || slices.Contains(order, idOf(top.Address)) {
			t.Errorf("the conversation of the issue beside it reads %v, want its own node and none of the child's", order)
		}
	}

	const writers = 8
	responses := make([]*httptest.ResponseRecorder, writers)
	counts := []int{len(rig.order(rig.child)), len(rig.order(beside))}
	var group sync.WaitGroup
	for index := range writers {
		group.Go(func() {
			op := proposal(rig.rule.Address)
			op["after"], op["text"] = rig.rule.Address, fmt.Sprintf("Rule %d.", index)
			responses[index] = rig.sendTo([]string{rig.child, beside}[index%2], "alice", op)
		})
	}
	group.Wait()
	for index, response := range responses {
		apitest.WantStatus(t, fmt.Sprintf("writer %d of %d at one place", index, writers), response, http.StatusOK)
	}
	for index, issue := range []string{rig.child, beside} {
		if order := rig.order(issue); len(order) != counts[index]+writers/2 || !slices.Equal(order, rig.order(issue)) {
			t.Errorf("%s lists %d nodes after %d writers at one place, want %d in one order", issue, len(order), writers, counts[index]+writers/2)
		}
	}
}

func TestTheReadersOfRequirementsAndChecksKeepAChildsNodesApartFromItsParents(t *testing.T) {
	t.Parallel()
	rig := newChildRig(t)
	holds := func(issue string) bool {
		t.Helper()
		return apitest.DecodeBody[struct {
			ConversationNodes bool `json:"conversation_nodes"`
		}](t, apitest.WantStatus(t, "read "+issue, apitest.DispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+issue, nil, "bob"), http.StatusOK)).ConversationNodes
	}
	parent := rig.issueUnder("TREE", "")
	child := rig.issueUnder("TREE", parent)
	rig.plan(parent, apitest.PlanTaskServing("t1", ""))
	rig.on(child).requirement("alice", stepOf(parent, "t1"))
	if holds(parent) || !holds(child) {
		t.Errorf("conversation_nodes of the parent is %t and of the child %t, want only the child's", holds(parent), holds(child))
	}

	marked := supersessionRig{nodeOperationsRig: rig.nodeOperationsRig, top: "dispatch://" + rig.issue}
	post := marked.post("alice", "Keep the order.", marked.top, "")
	rule := rig.requirement("alice", post)
	below := rig.on(rig.child).requirement("alice", rule.Address)
	mark := marked.mark("an agent marks the branch", nodeOperationsAgent, post)
	marked.superseded("while the parent's requirement stands", mark.Address, "proposed", post, rule.Address)
	rig.write("the writer takes the parent's requirement back", "alice", nodeOp("delete", rule))
	marked.superseded("once only a child's requirement stands under it", mark.Address, "settled", post)
	if read := rig.nodeIn(rig.child, "bob", below.Address); read.State != graphstore.StateSettled {
		t.Errorf("the child's requirement reads %s, want settled as it was", read.State)
	}

	results := apitest.DispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+rig.issue+"/coverage", nil, "bob")
	if strings.Contains(results.Body.String(), idOf(below.Address)) {
		t.Errorf("the coverage of the parent issue names its child's requirement: %s", results.Body.String())
	}
}

func TestANodeChangedNamesTheRequirementOrTheStepAChildsNodeStandsUnder(t *testing.T) {
	t.Parallel()
	rig := newChildRig(t)
	of := rig.on(rig.child)
	node := of.requirement(nodeOperationsAgent, rig.rule.Address)
	of.write("move it under a plan step", "alice", nodeOp("move", node, "under", stepOf(rig.issue, "t1")))
	var said []string
	for _, event := range nodeChangedEvents(t, rig.database, rig.child) {
		said = append(said, describeAll(event.payload.Nodes)...)
	}
	want := []string{
		"proposed requirement none->proposed under " + rig.rule.Address,
		"moved requirement proposed->proposed under " + stepOf(rig.issue, "t1"),
	}
	if !slices.Equal(said, want) {
		t.Errorf("the events of the child say %q, want %q", said, want)
	}
}

func TestATreeWithANodeThatServesAnIssueAboveCostsNoStatementMore(t *testing.T) {
	t.Parallel()
	counter := &testserver.RoundTrips{}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: counter})
	issue := apitest.CreateInteractionIssue(t, handler, "TREE", "A conversation tree", "The quick brown fox jumps.\n")
	rig := childRig{nodeOperationsRig: nodeOperationsRig{t: t, handler: handler, database: database, issue: issue.Key}}
	rule := rig.requirement("alice", rig.source())
	child := rig.issueUnder("TREE", issue.Key)
	statements := func(of string) int {
		t.Helper()
		request := apitest.NewDispatchRequest(t, http.MethodGet, "/api/v2/issues/"+of+"/tree?view=conversation", nil, "bob")
		counter.Take()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request.WithContext(context.WithValue(request.Context(), apitest.CountedRead{}, true)))
		apitest.WantStatus(t, "read the conversation", response, http.StatusOK)
		return len(counter.Take())
	}
	statements(issue.Key)
	without := statements(issue.Key)
	rig.on(child).requirement("alice", rule.Address)
	with := statements(child)
	t.Logf("a read of a tree with no node under another issue's sends %d statements, and of one with such a node %d", without, with)
	if with != without {
		t.Errorf("a read of a tree with a node under another issue's sends %d statements, want the %d of one without", with, without)
	}
}
