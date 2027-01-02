//go:build testhooks

package graph_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func (r nodeOperationsRig) writePost(kind, login string, body map[string]any) *httptest.ResponseRecorder {
	r.t.Helper()
	path := "/api/v1/issues/" + r.issue + "/" + kind + "s"
	if login == nodeOperationsAgent {
		body["actor"] = apitest.SessionActor()
		return apitest.SessionRequest(r.t, r.handler, http.MethodPost, path, body)
	}
	return apitest.DispatchRequest(r.t, r.handler, http.MethodPost, path, body, login)
}

func (r nodeOperationsRig) placedRows() [5]int64 {
	r.t.Helper()
	return [5]int64{
		apitest.CountRows(r.t, r.database, `select count(*) from graph_nodes`),
		apitest.CountRows(r.t, r.database, `select count(*) from graph_tuples`),
		apitest.CountRows(r.t, r.database, `select count(*) from comments`),
		apitest.CountRows(r.t, r.database, `select count(*) from asks`),
		int64(len(nodeChangedEvents(r.t, r.database, r.issue))),
	}
}

// The read without include=criteria lists a node that stands under a criterion under the
// criterion's post, so a client that reads it names the post as under and that node as after. A
// create, a move of a requirement and a move of a comment written so stand under the criterion right
// after the node after names, and each read lists them where the writer put them: under the
// criterion with include=criteria, and under the post without it.
func TestAnAfterUnderACriterionOfUnderPlacesTheNodeUnderThatCriterion(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	post := rig.comment("alice", map[string]any{"body": "Every write keeps its order."})
	first := rig.requirement("alice", post)
	criterion := rig.criterion("alice", post, "A reload keeps the order.")
	one := rig.requirement("alice", criterion.Address)
	two := rig.requirement("alice", criterion.Address)
	last := rig.requirement("alice", post)
	moved := rig.requirement("alice", post)
	comment := rig.comment("alice", map[string]any{"body": "Reloads keep it too."})
	inserted := rig.create("a requirement under the post after the first under the criterion", "alice",
		map[string]any{"kind": "requirement", "text": "Reads keep it too.", "under": post, "after": one.Address})
	rig.write("a move under the post after the second under the criterion", "alice",
		nodeOp("move", moved, "under", post, "after", two.Address))
	rig.write("a move of a comment under the post after the first under the criterion", "alice",
		map[string]any{"op": "move", "node": comment, "under": post, "after": one.Address})
	names := map[string]string{
		rig.issue: "issue", lastID(post): "post", lastID(first.Address): "first", lastID(criterion.Address): "criterion",
		lastID(one.Address): "one", lastID(two.Address): "two", lastID(last.Address): "last", lastID(moved.Address): "moved",
		lastID(comment): "comment", lastID(inserted.Address): "inserted",
	}
	if got, want := criterionShape(rig.conversationNodes("bob", true), names), []string{
		"post under issue with 3", "first under post with 0", "criterion under post with 5",
		"one under criterion with 0", "comment under criterion with 0", "inserted under criterion with 0",
		"two under criterion with 0", "moved under criterion with 0", "last under post with 0",
	}; !slices.Equal(got, want) {
		t.Errorf("with include=criteria the read lists %q, want %q", got, want)
	}
	if got, want := criterionShape(rig.conversationNodes("bob", false), names), []string{
		"post under issue with 7", "first under post with 0", "one under post with 0", "comment under post with 0",
		"inserted under post with 0", "two under post with 0", "moved under post with 0", "last under post with 0",
	}; !slices.Equal(got, want) {
		t.Errorf("without include=criteria the read lists %q, want %q", got, want)
	}
}

// A comment and an ask written under a post, after a node that stands under a criterion under that
// post, are written, not refused: the comment is a reply to the post and the ask stands under it,
// each right after the criterion. The read with include=criteria lists them right after the
// criterion, and the read without it after the last node under the criterion.
func TestAPostWrittenAfterANodeUnderACriterionStandsRightAfterTheCriterion(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	post := rig.comment("alice", map[string]any{"body": "Every write keeps its order."})
	first := rig.requirement("alice", post)
	criterion := rig.criterion("alice", post, "A reload keeps the order.")
	one := rig.requirement("alice", criterion.Address)
	two := rig.requirement("alice", criterion.Address)
	last := rig.requirement("alice", post)
	reply := rig.comment("alice", map[string]any{"body": "And after a restart?", "under": post, "after": one.Address})
	ask := rig.item("ask", "/api/v1/issues/"+rig.issue+"/asks",
		map[string]any{"question": "Which order after a restart?", "type": "text", "under": post, "after": two.Address}, nodeOperationsAgent)
	names := map[string]string{
		rig.issue: "issue", lastID(post): "post", lastID(first.Address): "first", lastID(criterion.Address): "criterion",
		lastID(one.Address): "one", lastID(two.Address): "two", lastID(last.Address): "last", lastID(reply): "reply", ask: "ask",
	}
	if got, want := criterionShape(rig.conversationNodes("bob", true), names), []string{
		"post under issue with 5", "first under post with 0", "criterion under post with 2", "one under criterion with 0",
		"two under criterion with 0", "ask under post with 0", "reply under post with 0", "last under post with 0",
	}; !slices.Equal(got, want) {
		t.Errorf("with include=criteria the read lists %q, want %q", got, want)
	}
	if got, want := criterionShape(rig.conversationNodes("bob", false), names), []string{
		"post under issue with 6", "first under post with 0", "one under post with 0", "two under post with 0",
		"ask under post with 0", "reply under post with 0", "last under post with 0",
	}; !slices.Equal(got, want) {
		t.Errorf("without include=criteria the read lists %q, want %q", got, want)
	}
	if replies := apitest.CountRows(t, rig.database, `select count(*) from comments where id = $1::uuid and reply_to = $2::uuid`,
		lastID(reply), lastID(post)); replies != 1 {
		t.Errorf("%d comments reply to the post from the comment written under it, want 1", replies)
	}
}

// A server refuses, on a child issue, a create, a move of a requirement and a move of a comment
// whose after places them under a criterion by the criterion's post, each 400 NODE_NEEDS_SOURCE
// naming the child issue, and stores nothing.
func TestAServerPlacesNoNodeUnderACriterionOfAChildIssueByItsPost(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	rig.issue = apitest.CreateIssue(t, rig.handler, map[string]any{"project": "TREE", "title": "A view", "parent": rig.issue}, "alice").Key
	post := rig.comment("alice", map[string]any{"body": "Every write keeps its order."})
	criterion := rig.criterion("alice", post, "A reload keeps the order.")
	one := rig.requirement("alice", criterion.Address)
	requirement := rig.requirement("alice", post)
	comment := rig.comment("alice", map[string]any{"body": "Reloads keep it too."})
	held := rig
	held.handler, _, _ = testserver.NewTestServer(t, testserver.TestServerOptions{Store: rig.database})
	before := rig.placedRows()
	for name, op := range map[string]map[string]any{
		"a create":                {"op": "create", "kind": "requirement", "text": "Reads keep it too.", "under": post, "after": one.Address},
		"a move of a requirement": nodeOp("move", requirement, "under", post, "after", one.Address),
		"a move of a comment":     {"op": "move", "node": comment, "under": post, "after": one.Address},
	} {
		response := held.send("alice", op)
		held.refused(name, response, http.StatusBadRequest, "NODE_NEEDS_SOURCE")
		if !strings.Contains(response.Body.String(), "issue "+rig.issue+" is a child issue") {
			t.Errorf("%s: the refusal %s does not name the child issue", name, response.Body.String())
		}
	}
	if after := rig.placedRows(); after != before {
		t.Errorf("the refused writes leave %v nodes, tuples, comments, asks and node.changed events, want %v", after, before)
	}
}

// An after that names a node under a criterion that does not stand under under keeps today's rule: a
// create, a move of a requirement, a move of a comment and a new comment or ask under another post,
// or at the top of the tree, are each 400 UNDER_INPUT and store nothing.
func TestAnAfterUnderACriterionOfAnotherNodeIsStillRefused(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	post := rig.comment("alice", map[string]any{"body": "Every write keeps its order."})
	other := rig.comment("alice", map[string]any{"body": "Reloads keep it too."})
	criterion := rig.criterion("alice", other, "A reload keeps the order.")
	one := rig.requirement("alice", criterion.Address)
	requirement := rig.requirement("alice", post)
	comment := rig.comment("alice", map[string]any{"body": "Which comes first?"})
	top := "dispatch://" + rig.issue
	before := rig.placedRows()
	for name, op := range map[string]map[string]any{
		"a create under the other post":          {"op": "create", "kind": "requirement", "text": "Reads keep it too.", "under": post, "after": one.Address},
		"a move of a requirement under the post": nodeOp("move", requirement, "under", post, "after", one.Address),
		"a move of a comment under the post":     {"op": "move", "node": comment, "under": post, "after": one.Address},
		"a move of a comment to the top":         {"op": "move", "node": comment, "under": top, "after": one.Address},
	} {
		rig.refused(name, rig.send("alice", op), http.StatusBadRequest, "UNDER_INPUT")
	}
	for name, write := range map[string]func() *httptest.ResponseRecorder{
		"a comment under the post": func() *httptest.ResponseRecorder {
			return rig.writePost("comment", "alice", map[string]any{"body": "And after a restart?", "under": post, "after": one.Address})
		},
		"a comment at the top": func() *httptest.ResponseRecorder {
			return rig.writePost("comment", "alice", map[string]any{"body": "And after a restart?", "under": top, "after": one.Address})
		},
		"an ask under the post": func() *httptest.ResponseRecorder {
			return rig.writePost("ask", nodeOperationsAgent, map[string]any{"question": "Which order?", "type": "text", "under": post, "after": one.Address})
		},
	} {
		rig.refused(name, write(), http.StatusBadRequest, "UNDER_INPUT")
	}
	if after := rig.placedRows(); after != before {
		t.Errorf("the refused writes leave %v nodes, tuples, comments, asks and node.changed events, want %v", after, before)
	}
}
