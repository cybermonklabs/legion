//go:build testhooks

package graph_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
)

type acceptedVersion struct {
	Text       string            `json:"text"`
	TextTree   json.RawMessage   `json:"text_tree,omitempty"`
	Attributes map[string]string `json:"attributes"`
	Parent     *struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"parent"`
	Serves []string `json:"serves"`
}

func (v acceptedVersion) under() string {
	if v.Parent == nil {
		return ""
	}
	return v.Parent.Kind + "/" + v.Parent.ID
}

type wordedNode struct {
	acceptedVersion
	Kind     string           `json:"kind"`
	ID       string           `json:"id"`
	State    string           `json:"state"`
	Rank     *string          `json:"rank"`
	Revision string           `json:"revision"`
	Accepted *acceptedVersion `json:"accepted"`
}

func (r nodeOperationsRig) worded(node nodeOperationAnswer) wordedNode {
	r.t.Helper()
	found, listed := r.listed(node)
	if !listed {
		r.t.Fatalf("the conversation lists no %s", node.Address)
	}
	return found
}

func (r nodeOperationsRig) listed(node nodeOperationAnswer) (wordedNode, bool) {
	r.t.Helper()
	response := r.readConversation()
	for _, each := range apitest.DecodeBody[struct {
		Nodes []wordedNode `json:"nodes"`
	}](r.t, response).Nodes {
		if "dispatch://"+each.Kind+"/"+each.ID == node.Address {
			return each, true
		}
	}
	return wordedNode{}, false
}

func (r nodeOperationsRig) readConversation() *httptest.ResponseRecorder {
	r.t.Helper()
	response := apitest.DispatchRequest(r.t, r.handler, http.MethodGet, "/api/v2/issues/"+r.issue+"/tree?view=conversation", nil, "alice")
	if response.Code != http.StatusOK {
		r.t.Fatalf("read the conversation: status=%d body=%s", response.Code, response.Body.String())
	}
	return response
}

func (r nodeOperationsRig) waits(name string, node nodeOperationAnswer, words, accepted string) wordedNode {
	r.t.Helper()
	read := r.worded(node)
	if read.State != graphstore.StateProposed || read.Text != words || read.Accepted == nil || read.Accepted.Text != accepted {
		r.t.Fatalf("%s: the node is %s and reads %q beside the accepted %+v, want it proposed with %q beside the accepted %q",
			name, read.State, read.Text, read.Accepted, words, accepted)
	}
	return read
}

func (r nodeOperationsRig) stands(name string, node nodeOperationAnswer, state, words string) wordedNode {
	r.t.Helper()
	read := r.worded(node)
	if read.State != state || read.Text != words || read.Accepted != nil {
		r.t.Fatalf("%s: the node is %s and reads %q beside the accepted %+v, want it %s with %q and nothing beside it",
			name, read.State, read.Text, read.Accepted, state, words)
	}
	return read
}

func (r nodeOperationsRig) at(node nodeOperationAnswer) nodeOperationAnswer {
	r.t.Helper()
	read := r.worded(node)
	return nodeOperationAnswer{Address: node.Address, State: read.State, Revision: read.Revision}
}

func (r nodeOperationsRig) session(owner string) string {
	r.t.Helper()
	return testserver.PersonalTokenOwnedBy(r.t, r.database, owner, model.ScopePerson)
}

const (
	acceptedWords = "Writes keep their order."
	changedWords  = "Writes keep the order they were sent in."
	laterWords    = "Writes keep the order of the sender's clock."
)

func (r nodeOperationsRig) changedRequirement(login string) nodeOperationAnswer {
	r.t.Helper()
	accepted := r.requirement("alice", r.source())
	return r.write("an agent changes the accepted requirement", login, nodeOp("text", accepted, "text", changedWords))[0]
}

func sameVersion(t *testing.T, name string, got, want acceptedVersion) {
	t.Helper()
	got.TextTree, want.TextTree = nil, nil
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: %+v under %s, want %+v under %s", name, got, got.under(), want, want.under())
	}
}

func (r nodeOperationsRig) writeState(node nodeOperationAnswer, state string, who model.Actor) {
	r.t.Helper()
	ctx := context.Background()
	tx, err := r.database.Pool.Begin(ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	held, found, err := graphstore.ReadAnyNode(ctx, tx, graphstore.KindRequirement, node.Address[len(node.Address)-36:])
	if err != nil || !found {
		r.t.Fatalf("read %s: found=%v err=%v", node.Address, found, err)
	}
	if _, err := graphstore.WriteState(ctx, tx, []graphstore.Node{held}, state, time.Now().UTC(), who); err != nil {
		r.t.Fatalf("write %s %s: %v", node.Address, state, err)
	}
	if err := tx.Commit(ctx); err != nil {
		r.t.Fatal(err)
	}
}

func TestAnAgentsChangeLeavesTheAcceptedRequirementInTheSpecView(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	other := rig.message("alice", map[string]any{"body": "Rows are kept for a year."})
	source := rig.source()
	first, second := rig.requirement("alice", source), rig.requirement("alice", source)

	for _, change := range []struct {
		name  string
		node  func() nodeOperationAnswer
		op    string
		extra []any
	}{
		{"the text", func() nodeOperationAnswer { return rig.requirement("alice", source) }, "text", []any{"text", changedWords}},
		{"the parent", func() nodeOperationAnswer { return rig.requirement("alice", source) }, "move", []any{"under", other}},
		{"the place", func() nodeOperationAnswer { return rig.requirement("alice", source) }, "move", []any{"under", source, "after", first.Address}},
		{"the fields", func() nodeOperationAnswer { return rig.check("alice", first.Address) }, "set",
			[]any{"fields", map[string]string{"negative_control": "Swap the two writes.", "when": "before_merge"}}},
		{"the requirements served", func() nodeOperationAnswer { return rig.check("alice", first.Address, second.Address) }, "set",
			[]any{"serves", []string{first.Address}}},
	} {
		node := change.node()
		accepted := rig.stands(change.name+", accepted", node, graphstore.StateSettled, rig.worded(node).Text)
		rig.write("an agent changes "+change.name, nodeOperationsAgent, nodeOp(change.op, node, change.extra...))
		waiting := rig.worded(node)
		if waiting.State != graphstore.StateProposed || waiting.Accepted == nil {
			t.Fatalf("a change of %s leaves the node %s with the accepted version %+v, want it proposed beside one", change.name, waiting.State, waiting.Accepted)
		}
		sameVersion(t, "the accepted version beside a change of "+change.name, *waiting.Accepted, accepted.acceptedVersion)
		if tree := waiting.Accepted.TextTree; len(tree) == 0 || !bytes.Equal(tree, accepted.TextTree) {
			t.Fatalf("the accepted words beside a change of %s are drawn from %s, want the tree they had before it, %s", change.name, tree, accepted.TextTree)
		}
		if change.name != "the place" && reflect.DeepEqual(waiting.acceptedVersion, accepted.acceptedVersion) {
			t.Fatalf("a change of %s left the node as it was", change.name)
		}

		rejected := rig.write("alice rejects the change of "+change.name, "alice", nodeOp("delete", rig.at(node)))[0]
		if rejected.State != graphstore.StateSettled {
			t.Fatalf("the reject of a change of %s answers %+v, want the node settled", change.name, rejected)
		}
		back := rig.stands("the reject of "+change.name, node, graphstore.StateSettled, accepted.Text)
		sameVersion(t, "the node after the reject of a change of "+change.name, back.acceptedVersion, accepted.acceptedVersion)
		if !reflect.DeepEqual(back.Rank, accepted.Rank) {
			t.Fatalf("the reject of a change of %s leaves the place %v, want %v", change.name, back.Rank, accepted.Rank)
		}

		rig.write("an agent changes it again", nodeOperationsAgent, nodeOp(change.op, rig.at(node), change.extra...))
		again := rig.worded(node)
		settled := rig.write("alice accepts the change of "+change.name, "alice", nodeOp("settle", rig.at(node)))[0]
		if settled.State != graphstore.StateSettled {
			t.Fatalf("the accept of a change of %s answers %+v, want the node settled", change.name, settled)
		}
		inForce := rig.stands("the accept of "+change.name, node, graphstore.StateSettled, again.Text)
		sameVersion(t, "the node after the accept of a change of "+change.name, inForce.acceptedVersion, again.acceptedVersion)
	}
}

func TestTheAcceptedVersionIsTheOneAPersonLastAcceptedOrWrote(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)

	twice := rig.changedRequirement(nodeOperationsAgent)
	twice = rig.write("a second change", nodeOperationsAgent, nodeOp("text", twice, "text", laterWords))[0]
	rig.waits("two agent changes", twice, laterWords, acceptedWords)

	own := rig.requirement(nodeOperationsAgent, rig.source())
	own = rig.write("alice accepts it", "alice", nodeOp("settle", own))[0]
	own = rig.write("alice rewords what she accepted", "alice", nodeOp("text", own, "text", changedWords))[0]
	own = rig.write("an agent changes it", nodeOperationsAgent, nodeOp("text", own, "text", laterWords))[0]
	rig.waits("an agent's change after a person's own", own, laterWords, changedWords)
	own = rig.write("alice accepts the change", "alice", nodeOp("settle", own))[0]
	own = rig.write("an agent changes it again", nodeOperationsAgent, nodeOp("text", own, "text", acceptedWords))[0]
	rig.waits("a change after an accepted change", own, acceptedWords, laterWords)

	taken := rig.requirement("alice", rig.source())
	taken = rig.write("alice takes her accept back", "alice", nodeOp("unsettle", taken))[0]
	rig.stands("an accept taken back", taken, graphstore.StateProposed, acceptedWords)
	taken = rig.write("an agent changes the proposal", nodeOperationsAgent, nodeOp("text", taken, "text", changedWords))[0]
	rig.stands("an agent's change of what nobody accepts any more", taken, graphstore.StateProposed, changedWords)

	never := rig.requirement(nodeOperationsAgent, rig.source())
	never = rig.write("an agent rewords its proposal", nodeOperationsAgent, nodeOp("text", never, "text", changedWords))[0]
	rig.stands("a change of a proposal nobody accepted", never, graphstore.StateProposed, changedWords)

	restored := rig.changedRequirement(nodeOperationsAgent)
	restored = rig.write("bob deletes the requirement itself", "bob", nodeOp("delete", restored), nodeOp("delete", restored))[1]
	rig.stands("a deleted requirement", restored, "rejected", acceptedWords)
	restored = rig.write("alice restores it", "alice", nodeOp("restore", restored))[0]
	rig.stands("a requirement deleted after a reject and restored", restored, graphstore.StateSettled, acceptedWords)

	// A build before the reject deleted such a node with its change.
	whole := rig.changedRequirement(nodeOperationsAgent)
	rig.writeState(whole, graphstore.StateGone, model.BrowserActor("bob"))
	rig.stands("a requirement deleted with its change", whole, "rejected", changedWords)
	rig.write("alice restores it", "alice", nodeOp("restore", rig.at(whole)))
	rig.waits("a requirement deleted with its change and restored", whole, changedWords, acceptedWords)
}

func TestARejectPutsBackAnAcceptedVersionWhoseOtherEndIsGone(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	other := rig.source()

	left := rig.comment("alice", map[string]any{"body": "Keep the order."})
	moved := rig.requirement("alice", left)
	moved = rig.write("an agent moves it", nodeOperationsAgent, nodeOp("move", moved, "under", other))[0]
	apitest.WantStatus(t, "alice deletes the comment it stood under", apitest.DispatchRequest(t, rig.handler, http.MethodDelete,
		"/api/v1/comments/"+left[len(left)-36:], nil, "alice"), http.StatusOK)
	if waiting := rig.waits("a parent deleted since", moved, acceptedWords, acceptedWords); waiting.Accepted.Parent != nil {
		t.Fatalf("the accepted version stands under %s, which this tree does not list, want no parent", waiting.Accepted.under())
	}
	moved = rig.write("alice rejects the move", "alice", nodeOp("delete", moved))[0]
	if back := rig.stands("the reject of the move", moved, graphstore.StateSettled, acceptedWords); back.under() != "comment/"+left[len(left)-36:] {
		t.Fatalf("the requirement stands under %s, want the comment it was accepted under", back.under())
	}

	kept, gone := rig.requirement("alice", other), rig.requirement("alice", other)
	both := rig.check("alice", kept.Address, gone.Address)
	both = rig.write("an agent narrows what the check serves", nodeOperationsAgent, nodeOp("set", both, "serves", []string{kept.Address}))[0]
	alone := rig.create("a check of the other requirement alone", "alice", map[string]any{
		"kind": "check", "text": "Reads see writes.", "under": other, "serves": []string{gone.Address}, "fields": map[string]string{"when": "after_merge"},
	})
	alone = rig.write("an agent points it elsewhere", nodeOperationsAgent, nodeOp("set", alone, "serves", []string{kept.Address}))[0]
	rig.write("alice deletes the requirement both served", "alice", nodeOp("delete", gone))
	both = rig.write("alice rejects the narrower serves", "alice", nodeOp("delete", both))[0]
	if back := rig.worded(both); back.State != graphstore.StateSettled || !slices.Equal(back.Serves, []string{kept.Address, gone.Address}) {
		t.Fatalf("the check is %s and serves %q, want both requirements it was accepted with", back.State, back.Serves)
	}
	rig.refused("a reject that leaves a check serving nothing that stands", rig.send("alice", nodeOp("delete", alone)),
		http.StatusConflict, "REQUIREMENT_HAS_CHECKS")

	under := rig.comment("alice", map[string]any{"body": "Order matters."})
	turned := rig.requirement("alice", under)
	turned = rig.write("an agent moves the requirement", nodeOperationsAgent, nodeOp("move", turned, "under", other))[0]
	rig.write("alice moves the comment beneath the requirement", "alice", map[string]any{"op": "move", "node": under, "under": turned.Address})
	rig.refused("a reject that would put the requirement beneath itself", rig.send("alice", nodeOp("delete", rig.at(turned))),
		http.StatusConflict, "NODE_UNDER_ITSELF")
}

func TestARejectOfAChangeDeletesNothingAPersonAccepted(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	source := rig.source()
	accepted := rig.requirement("alice", source)
	check := rig.check("alice", accepted.Address)
	changed := rig.write("an agent changes the requirement", nodeOperationsAgent, nodeOp("text", accepted, "text", changedWords))[0]

	rig.refused("a reject of words that changed since", rig.send("alice", nodeOp("delete", accepted)), http.StatusConflict, "NODE_CHANGED")
	rig.waits("a refused reject", changed, changedWords, acceptedWords)

	written := rig.write("an older page's reject names the requirement and the check it alone is served by", "alice",
		nodeOp("delete", changed), nodeOp("delete", check))
	for _, node := range written {
		if node.State != graphstore.StateSettled {
			t.Fatalf("the reject answers %+v, want both nodes settled", written)
		}
	}
	rig.stands("the requirement after an older page's reject", accepted, graphstore.StateSettled, acceptedWords)
	rig.stands("its check after an older page's reject", check, graphstore.StateSettled, "Two writes read back in order.")

	changed = rig.write("an agent changes it again", nodeOperationsAgent, nodeOp("text", written[0], "text", changedWords))[0]
	deleted := rig.write("alice deletes the requirement itself, with its check", "alice",
		nodeOp("delete", changed), nodeOp("delete", changed), nodeOp("delete", check))
	if deleted[0].State != graphstore.StateGone || deleted[2].State != graphstore.StateGone {
		t.Fatalf("the delete answers %+v, want both nodes gone", deleted)
	}

	alone := rig.requirement("alice", source)
	checked := rig.check("alice", alone.Address)
	checked = rig.write("an agent changes the check", nodeOperationsAgent, nodeOp("text", checked, "text", "Three writes read back in order."))[0]
	rig.write("bob deletes the requirement that no change waits on, with its check", "bob",
		nodeOp("delete", alone), nodeOp("delete", checked), nodeOp("delete", checked))
	if read, listed := rig.listed(checked); !listed || read.State != "rejected" {
		t.Fatalf("the check deleted beside its requirement is %+v, want it rejected", read)
	}
}

func TestAnAgentTakesBackOnlyItsOwnWaitingChange(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	mine, another := rig.session("alice"), rig.session("bob")

	own := rig.changedRequirement(mine)
	rig.refused("another session takes the change back", rig.send(another, nodeOp("delete", own)), http.StatusForbidden, "DELETE_NOT_PERMITTED")
	rig.refused("a writer that proves no session takes it back", rig.send(nodeOperationsAgent, nodeOp("delete", own)), http.StatusForbidden, "DELETE_NOT_PERMITTED")
	own = rig.write("its writer takes it back", mine, nodeOp("delete", own))[0]
	rig.stands("a change taken back", own, graphstore.StateSettled, acceptedWords)
	rig.refused("its writer deletes the accepted requirement", rig.send(mine, nodeOp("delete", own)), http.StatusForbidden, "DELETE_NOT_PERMITTED")
	rig.refused("its writer settles a change of its own", rig.send(mine,
		nodeOp("text", own, "text", changedWords), map[string]any{"op": "settle", "node": own.Address}), http.StatusForbidden, "SETTLE_NOT_PERMITTED")
	rig.refused("another session rewords the accepted words unseen",
		rig.send(another, map[string]any{"op": "text", "node": own.Address, "text": laterWords}), http.StatusConflict, "NODE_CHANGED")

	shared := rig.changedRequirement(mine)
	shared = rig.write("another session changes it further", another, nodeOp("text", shared, "text", laterWords))[0]
	rig.refused("the first writer takes back the words of both", rig.send(mine, nodeOp("delete", shared)), http.StatusForbidden, "DELETE_NOT_PERMITTED")

	reworded := rig.changedRequirement(mine)
	reworded = rig.write("alice rewords the change that waits", "alice", nodeOp("text", reworded, "text", laterWords))[0]
	rig.waits("a waiting change a person reworded", reworded, laterWords, acceptedWords)
	rig.refused("the first writer takes back alice's words", rig.send(mine, nodeOp("delete", reworded)), http.StatusForbidden, "DELETE_NOT_PERMITTED")
}

func TestARestoreBringsBackTheChangeAPersonLastDecided(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	mine := rig.session("alice")

	for _, decision := range []string{"settle", "delete"} {
		changed := rig.changedRequirement(mine)
		before := rig.worded(changed)
		decided := rig.write("alice decides by "+decision, "alice", nodeOp(decision, changed))[0]
		rig.refused("a session without approve takes the decision back", rig.send(mine, nodeOp("restore", decided)), http.StatusConflict, "NODE_NOT_GONE")
		undone := rig.write("alice takes it back", "alice", nodeOp("restore", decided))[0]
		after := rig.waits("the undo of "+decision, undone, changedWords, acceptedWords)
		sameVersion(t, "the change after the undo of "+decision, after.acceptedVersion, before.acceptedVersion)
		sameVersion(t, "the accepted version after the undo of "+decision, *after.Accepted, *before.Accepted)
		rig.write("the session takes back the change that waits again", mine, nodeOp("delete", undone))
		rig.stands("a change taken back after the undo of "+decision, undone, graphstore.StateSettled, acceptedWords)
	}

	reworded := rig.changedRequirement(mine)
	reworded = rig.write("alice accepts the change", "alice", nodeOp("settle", reworded))[0]
	reworded = rig.write("alice rewords it", "alice", nodeOp("text", reworded, "text", laterWords))[0]
	rig.refused("a restore of a decision older than a person's words", rig.send("alice", nodeOp("restore", reworded)), http.StatusConflict, "NODE_NOT_GONE")

	moved := rig.changedRequirement(mine)
	moved = rig.write("alice accepts the change", "alice", nodeOp("settle", moved))[0]
	moved = rig.write("alice moves it", "alice", nodeOp("move", moved, "under", rig.source()))[0]
	rig.refused("a restore of a decision older than a person's move", rig.send("alice", nodeOp("restore", moved)), http.StatusConflict, "NODE_NOT_GONE")

	plain := rig.requirement("alice", rig.source())
	rig.refused("a restore of a node no change waited on", rig.send("alice", nodeOp("restore", plain)), http.StatusConflict, "NODE_NOT_GONE")
}

func TestAWaitingChangeAddsNoStatementToTheConversationRead(t *testing.T) {
	t.Parallel()
	counter := &apitest.StatementCounter{}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: counter})
	issue := apitest.CreateInteractionIssue(t, handler, "TREE", "A conversation tree", "The quick brown fox jumps.\n")
	rig := nodeOperationsRig{t: t, handler: handler, database: database, issue: issue.Key}
	accepted := rig.requirement("alice", rig.source())
	reads := func() int {
		t.Helper()
		rig.readConversation()
		since := counter.Mark()
		rig.readConversation()
		return counter.Mark() - since
	}
	without := reads()
	rig.write("an agent changes it", nodeOperationsAgent, nodeOp("text", accepted, "text", changedWords))
	with := reads()
	t.Logf("a conversation read sends %d statements with no change waiting and %d with one", without, with)
	if without == 0 || with != without {
		t.Fatalf("a conversation read sends %d statements with no change waiting and %d with one, want the same number", without, with)
	}
}

func TestANodeChangedCarriesTheAcceptedVersionBesideAChangeOfIt(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	mine, session := rig.session("alice"), "session-0123456789abcdef"
	source, other := rig.source(), rig.source()
	want := func(name, described string, change, accepted model.AcceptedVersion) nodeChangedRow {
		t.Helper()
		logged := nodeChangedEvents(t, rig.database, rig.issue)
		last := logged[len(logged)-1]
		if len(last.payload.Nodes) != 1 {
			t.Fatalf("%s names %q, want one node", name, describeAll(last.payload.Nodes))
		}
		node := last.payload.Nodes[0]
		if got := describeChanged(node); got != described+" under "+change.Under {
			t.Fatalf("%s names %q, want %q", name, got, described+" under "+change.Under)
		}
		if got := (model.AcceptedVersion{Text: node.Text, Under: node.Under, Fields: node.Fields, Serves: node.Serves}); !reflect.DeepEqual(got, change) {
			t.Fatalf("%s tells the change %+v, want %+v", name, got, change)
		}
		if node.Accepted == nil || !reflect.DeepEqual(*node.Accepted, accepted) {
			t.Fatalf("%s tells the accepted version %+v, want %+v", name, node.Accepted, accepted)
		}
		if node.ChangeAuthor == nil || node.ChangeAuthor.ActingSession() != session || node.Author.ActingSession() != "" {
			t.Fatalf("%s names %+v as the writer of the change and %+v as the node's author, want the session %q and alice", name, node.ChangeAuthor, node.Author, session)
		}
		return last
	}

	node := rig.requirement("alice", source)
	first := model.AcceptedVersion{Text: acceptedWords, Under: source}
	second := model.AcceptedVersion{Text: changedWords, Under: source}
	node = rig.write("a session changes the requirement", nodeOperationsAgent, nodeOp("text", node, "text", changedWords))[0]
	want("the session's change", "edited requirement settled->proposed", second, first)
	node = rig.write("alice accepts the change", "alice", nodeOp("settle", node))[0]
	want("alice's accept", "accepted requirement proposed->settled", second, first)
	moved := model.AcceptedVersion{Text: changedWords, Under: other}
	node = rig.write("the session moves the requirement", nodeOperationsAgent, nodeOp("move", node, "under", other))[0]
	want("the session's move", "moved requirement settled->proposed", moved, second)
	node = rig.write("alice rejects the move", "alice", nodeOp("delete", node))[0]
	if row := want("alice's reject", "rejected requirement proposed->settled", moved, second); row.quiet || !row.notify {
		t.Fatalf("alice's reject is quiet %v and notifies %v, want it to notify", row.quiet, row.notify)
	}
	node = rig.write("alice takes her reject back", "alice", nodeOp("restore", node))[0]
	want("the undo of alice's reject", "restored requirement settled->proposed", moved, second)
	node = rig.write("alice rejects it after all", "alice", nodeOp("delete", node))[0]
	session = ""
	node = rig.write("a token moves the requirement", mine, nodeOp("move", node, "under", other))[0]
	node = rig.write("the token takes its move back", mine, nodeOp("delete", node))[0]
	if row := want("the token's take-back", "withdrawn requirement proposed->settled", moved, second); !row.quiet {
		t.Fatal("the token's take-back of its own change is not quiet")
	}
	session = "session-0123456789abcdef"
	node = rig.write("the session changes the requirement again", nodeOperationsAgent, nodeOp("text", node, "text", laterWords))[0]
	node = rig.write("alice accepts that change too", "alice", nodeOp("settle", node))[0]
	want("alice's second accept", "accepted requirement proposed->settled", model.AcceptedVersion{Text: laterWords, Under: source}, second)
	rig.write("alice rewords the requirement", "alice", nodeOp("text", node, "text", acceptedWords))
	if logged := nodeChangedEvents(t, rig.database, rig.issue); logged[len(logged)-1].payload.Nodes[0].Accepted != nil {
		t.Fatalf("alice's own edit tells an accepted version beside it: %s", logged[len(logged)-1].raw)
	}

	served := rig.requirement("alice", source)
	check := rig.check("alice", node.Address)
	check = rig.write("the session changes what the check serves and its fields", nodeOperationsAgent, nodeOp("set", check,
		"serves", []string{node.Address, served.Address}, "fields", map[string]string{"surface": "api"}))[0]
	both := slices.Sorted(slices.Values([]string{node.Address, served.Address}))
	was := model.AcceptedVersion{Text: "Two writes read back in order.", Under: node.Address, Fields: map[string]string{"surface": ""}, Serves: []string{node.Address}}
	now := model.AcceptedVersion{Text: was.Text, Under: node.Address, Fields: map[string]string{"surface": "api"}, Serves: both}
	want("the session's change of the check", "proposed check settled->proposed", now, was)
	rig.write("alice rejects the change of the check", "alice", nodeOp("delete", check))
	want("alice's reject of the change of the check", "rejected check proposed->settled", now, was)

	long := strings.Repeat("A requirement long enough to share the bound.\n", 1200)
	wordy := rig.create("alice writes a long requirement", "alice", map[string]any{"kind": "requirement", "text": long, "under": source})
	rig.write("the session makes it longer", nodeOperationsAgent, nodeOp("text", wordy, "text", long+long))
	logged := nodeChangedEvents(t, rig.database, rig.issue)
	cut := logged[len(logged)-1].payload.Nodes[0]
	if units := len(utf16.Encode([]rune(cut.Text + cut.Accepted.Text))); !cut.TextCut || !cut.Accepted.TextCut || units > contracts.DispatchEventBodyMax {
		t.Fatalf("the change and the accepted words carry %d units (cut %v and %v), want both cut to %d together",
			units, cut.TextCut, cut.Accepted.TextCut, contracts.DispatchEventBodyMax)
	}
}

func TestAPersonsDecisionWakesTheSessionThatWroteTheChange(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	api.ServerDepsForTest(served).ResolveWriteDestinations = func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, envoy, outbox.Deps{Store: database}, ids)
	}
	issue := apitest.CreateInteractionIssue(t, handler, "TREE", "A conversation tree", "The quick brown fox jumps.\n")
	rig := nodeOperationsRig{t: t, handler: handler, database: database, issue: issue.Key}
	for _, decision := range []string{"settle", "delete"} {
		changed := rig.changedRequirement(nodeOperationsAgent)
		response := rig.send("alice", nodeOp(decision, changed))
		apitest.WantStatus(t, "alice's "+decision, response, http.StatusOK)
		if got := sessionsOf(apitest.DecodeBody[nodeWriteRecipients](t, response).Recipients); !slices.Equal(got, []string{"session-0123456789abcdef routed"}) {
			t.Fatalf("alice's %s of a change of her own requirement reaches %q, want the session that wrote the change", decision, got)
		}
	}
}
