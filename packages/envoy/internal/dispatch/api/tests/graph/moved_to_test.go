//go:build testhooks

package graph_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

type movedNode struct {
	Kind    string `json:"kind"`
	ID      string `json:"id"`
	MovedTo string `json:"moved_to"`
}

type movedLink struct {
	Node movedNode `json:"node"`
}

func (r nodeOperationsRig) ask(login, question string) string {
	r.t.Helper()
	return "dispatch://" + r.issue + "/ask/" + r.item("ask", "/api/v2/issues/"+r.issue+"/asks", map[string]any{"question": question, "under": "dispatch://" + r.issue}, login)
}

func (r nodeOperationsRig) deleteComment(address string) {
	r.t.Helper()
	apitest.WantStatus(r.t, "delete "+address, apitest.DispatchRequest(r.t, r.handler, http.MethodDelete,
		"/api/v2/comments/"+addressedNode(address).ID, nil, "alice"), http.StatusOK)
}

func (r nodeOperationsRig) retract(address string) {
	r.t.Helper()
	apitest.WantStatus(r.t, "retract "+address, apitest.DispatchRequest(r.t, r.handler, http.MethodPut,
		"/api/v2/asks/"+addressedNode(address).ID+"/state", map[string]any{"state": "retracted", "reason": "Asked in another form."}, "alice"), http.StatusOK)
}

func (r nodeOperationsRig) changed(from, to string) {
	r.t.Helper()
	old, became := addressedNode(from), addressedNode(to)
	if old.Kind == graphstore.KindRequirement || old.Kind == graphstore.KindCheck {
		apitest.PlantGoneMovedTo(r.t, r.database, old.Kind, old.ID, became.Kind, became.ID)
		return
	}
	apitest.PlantMovedTo(r.t, r.database, old.Kind, old.ID, became.Kind, became.ID)
}

func (r nodeOperationsRig) wantMoved(when, address, want string) {
	r.t.Helper()
	r.wantMovedFor("alice", when, address, want)
}

func (r nodeOperationsRig) wantMovedFor(login, when, address, want string) {
	r.t.Helper()
	node := addressedNode(address)
	target := "/api/v2/comments/" + node.ID
	if node.Kind == graphstore.KindAsk {
		target = "/api/v2/asks/" + node.ID
	}
	read := apitest.WantStatus(r.t, login+" reads "+target, apitest.DispatchRequest(r.t, r.handler, http.MethodGet, target, nil, login), http.StatusOK)
	if got := apitest.DecodeBody[movedNode](r.t, read).MovedTo; got != want {
		r.t.Errorf("%s, %s's GET %s answers moved_to %q, want %q", when, login, target, got, want)
	}
	references := apitest.WantStatus(r.t, login+" reads the references of "+address, apitest.DispatchReferences(r.t, r.handler, address, login), http.StatusOK)
	if got := apitest.DecodeBody[struct {
		Node movedNode `json:"node"`
	}](r.t, references).Node; got.Kind != node.Kind || got.ID != node.ID || got.MovedTo != want {
		r.t.Errorf("%s, %s's GET /api/v1/references?to=%s names the node %+v, want %s %s with moved_to %q", when, login, address, got, node.Kind, node.ID, want)
	}
}

func (r nodeOperationsRig) conversation(login string) map[string]displaymodel.IssueTreeNode {
	r.t.Helper()
	nodes := map[string]displaymodel.IssueTreeNode{}
	for _, node := range conversationOf(r.t, r.handler, r.issue, login) {
		address := "dispatch://" + r.issue + "/" + node.Kind + "/" + node.ID
		if node.Kind == graphstore.KindRequirement || node.Kind == graphstore.KindCheck {
			address = "dispatch://" + node.Kind + "/" + node.ID
		}
		nodes[address] = node
	}
	return nodes
}

func (r nodeOperationsRig) holdsConversationNodes() string {
	r.t.Helper()
	target := "/api/v2/issues/" + r.issue + "?exclude=artifacts&include=conversation_nodes"
	response := apitest.WantStatus(r.t, "read "+target, apitest.DispatchRequest(r.t, r.handler, http.MethodGet, target, nil, "alice"), http.StatusOK)
	return string(apitest.DecodeBody[map[string]json.RawMessage](r.t, response)["conversation_nodes"])
}

// If this test fails because it is brittle, delete it.
func TestAReadOfAnItemThatChangedKindNamesTheLastItemItBecame(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	post := rig.comment("alice", map[string]any{"body": "Writes keep their order."})
	question := rig.ask("alice", "Do writes keep their order?")
	rig.deleteComment(post)
	rig.wantMoved("before any change", post, "")

	rig.changed(post, question)
	rig.wantMoved("after the comment became an ask", post, question)
	rig.wantMoved("of the ask the comment became", question, "")

	rig.retract(question)
	answer := rig.comment("alice", map[string]any{"body": "Writes keep their order, as asked."})
	rig.changed(question, answer)
	rig.wantMoved("after the ask became a comment in turn", post, answer)
	rig.wantMoved("after the ask became a comment", question, answer)
	rig.wantMoved("of the last comment", answer, "")

	requirement := rig.requirement("alice", rig.source())
	check := rig.check("alice", requirement.Address)
	rule := rig.comment("alice", map[string]any{"body": "A rule: writes keep their order."})
	rig.deleteComment(rule)
	rig.changed(rule, requirement.Address)
	rig.wantMoved("after the comment became a requirement", rule, requirement.Address)
	test := rig.ask("alice", "Do two writes read back in order?")
	rig.retract(test)
	rig.changed(test, check.Address)
	rig.wantMoved("after the ask became a check", test, check.Address)
	apitest.RequireTheCensusAgreesOver(t, rig.database, "over items that changed kind")
}

// If this test fails because it is brittle, delete it.
func TestAReadNamesTheItemAChangeMadeOnlyToAReaderWhoMaySeeIt(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	post := rig.comment("alice", map[string]any{"body": "Writes keep their order."})
	question := rig.ask("alice", "Do two writes read back in order?")
	note := rig.comment("alice", map[string]any{"body": "Writes keep their order, in my notes."})
	rule := rig.requirement("alice", rig.source()).Address
	apitest.SeedExec(t, rig.database, "keep the comment for alice",
		`update graph_nodes set visibility = 'author' where kind = 'comment' and id = $1`, addressedNode(note).ID)
	apitest.SeedExec(t, rig.database, "keep the requirement for alice",
		`update graph_nodes set visibility = 'author' where kind = 'requirement' and id = $1`, addressedNode(rule).ID)
	rig.deleteComment(post)
	rig.retract(question)
	rig.changed(post, note)
	rig.changed(question, rule)
	for _, reader := range []struct{ login, post, question string }{{"alice", note, rule}, {"bob", "", ""}} {
		rig.wantMovedFor(reader.login, "after the comment became a comment alice keeps for herself", post, reader.post)
		rig.wantMovedFor(reader.login, "after the ask became a requirement alice keeps for herself", question, reader.question)
	}
}

// If this test fails because it is brittle, delete it.
func TestAReadNamesTheItemAChangeMadeInAPrivateProjectOnlyToAReaderWhoSeesThatProject(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	rig := nodeOperationsRig{t: t, handler: handler, database: database,
		issue: apitest.CreateInteractionIssue(t, handler, "TREE", "A conversation tree", "The quick brown fox jumps.\n").Key}
	vault := nodeOperationsRig{t: t, handler: handler, database: database,
		issue: apitest.CreateInteractionIssue(t, handler, "HIDE", "A conversation bob does not see", "A spec.\n").Key}
	kept := vault.comment("alice", map[string]any{"body": "Writes keep their order, in the vault."})
	rule := vault.requirement("alice", vault.source()).Address
	testserver.MakeProjectPrivate(t, database, deps, "HIDE")
	post := rig.comment("alice", map[string]any{"body": "Writes keep their order."})
	question := rig.ask("alice", "Do two writes read back in order?")
	rig.deleteComment(post)
	rig.retract(question)
	rig.changed(post, kept)
	rig.changed(question, rule)
	for _, reader := range []struct{ login, post, question string }{{"alice", kept, rule}, {"bob", "", ""}} {
		rig.wantMovedFor(reader.login, "after the comment became a comment of a project only alice sees", post, reader.post)
		rig.wantMovedFor(reader.login, "after the ask became a requirement of a project only alice sees", question, reader.question)
	}
}

// If this test fails because it is brittle, delete it.
func TestAChangeOfKindThatLoopsOrRunsPastTheBoundNamesNoItem(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	first := rig.comment("alice", map[string]any{"body": "One."})
	second := rig.comment("alice", map[string]any{"body": "Two."})
	rig.changed(first, second)
	rig.changed(second, first)
	rig.wantMoved("in a loop", first, "")
	rig.wantMoved("in a loop", second, "")

	last := rig.comment("alice", map[string]any{"body": "The last."})
	for _, chain := range []struct {
		tuples int
		want   string
	}{{graphstore.MovedToHops, last}, {graphstore.MovedToHops + 1, ""}} {
		start := rig.comment("alice", map[string]any{"body": "Start of " + strconv.Itoa(chain.tuples) + "."})
		from := start
		for range chain.tuples - 1 {
			next := "dispatch://" + rig.issue + "/comment/" + uuid.NewString()
			rig.changed(from, next)
			from = next
		}
		rig.changed(from, last)
		rig.wantMoved(fmt.Sprintf("after a chain of %d changes", chain.tuples), start, chain.want)
	}
}

// If this test fails because it is brittle, delete it.
func TestALinkToAnItemThatChangedKindNamesTheItemItBecame(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	post := rig.comment("alice", map[string]any{"body": "Writes keep their order."})
	question := rig.ask("alice", "Do two writes read back in order?")
	other := createUnderIssue(t, rig.handler, "TREE", "A conversation that cites another")
	apitest.CreateReferenceAPIComment(t, rig.handler, other, "As "+post+" and "+question+" say.")
	links := func(when string, want map[string]string) {
		t.Helper()
		response := apitest.WantStatus(t, "read the references of "+other,
			apitest.DispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+other+"/references", nil, "alice"), http.StatusOK)
		got := map[string]string{}
		for _, link := range apitest.DecodeBody[struct {
			Links []movedLink `json:"links"`
		}](t, response).Links {
			got[link.Node.Kind+"/"+link.Node.ID] = link.Node.MovedTo
		}
		for address, moved := range want {
			node := addressedNode(address)
			if held, linked := got[node.Kind+"/"+node.ID]; !linked || held != moved {
				t.Errorf("%s, the link of %s to %s reads moved_to %q (linked %t), want %q; links %v", when, other, address, held, linked, moved, got)
			}
		}
	}
	links("before any change", map[string]string{post: "", question: ""})

	rig.deleteComment(post)
	rig.retract(question)
	requirement := rig.requirement("alice", rig.source())
	check := rig.check("alice", requirement.Address)
	rig.changed(post, requirement.Address)
	rig.changed(question, check.Address)
	links("after the comment became a requirement and the ask a check", map[string]string{post: requirement.Address, question: check.Address})
	apitest.RequireTheCensusAgreesOver(t, rig.database, "over links to items that changed kind")
}

// If this test fails because it is brittle, delete it.
func TestTheConversationLeavesOutARowThatChangedKindAndWhatStandsUnderIt(t *testing.T) {
	t.Parallel()
	base := newNodeOperationsRig(t)
	for _, row := range []struct {
		name    string
		arrange func(rig nodeOperationsRig) (old []string, became string)
	}{
		{"a requirement a person changed into a comment", func(rig nodeOperationsRig) ([]string, string) {
			proposal := rig.requirement("alice", rig.source())
			return []string{proposal.Address}, rig.comment("alice", map[string]any{"body": "Writes keep their order.", "under": "dispatch://" + rig.issue})
		}},
		{"a check a person changed into an ask", func(rig nodeOperationsRig) ([]string, string) {
			requirement := rig.requirement("alice", rig.source())
			proposal := rig.check("alice", requirement.Address)
			return []string{proposal.Address}, rig.ask("alice", "Do two writes read back in order?")
		}},
		{"a deleted comment that holds a requirement became an ask", func(rig nodeOperationsRig) ([]string, string) {
			post := rig.comment("alice", map[string]any{"body": "Writes keep their order."})
			proposal := rig.requirement("alice", post)
			rig.deleteComment(post)
			return []string{post, proposal.Address}, rig.ask("alice", "Do writes keep their order?")
		}},
		{"a retracted ask that holds a reply became a comment", func(rig nodeOperationsRig) ([]string, string) {
			question := rig.ask("alice", "Do writes keep their order?")
			reply := commentUnderOnRig(t, rig, question)
			rig.retract(question)
			return []string{question, reply}, rig.comment("alice", map[string]any{"body": "Writes keep their order.", "under": "dispatch://" + rig.issue})
		}},
	} {
		rig := base
		rig.issue = createUnderIssue(t, base.handler, "TREE", row.name)
		old, became := row.arrange(rig)
		listed := func(when string, nodes map[string]displaymodel.IssueTreeNode, want bool) {
			t.Helper()
			lists := false
			for _, node := range nodes {
				lists = lists || node.Kind == graphstore.KindRequirement || node.Kind == graphstore.KindCheck
			}
			for _, address := range old {
				if _, held := nodes[address]; held != want {
					t.Errorf("%s: %s, the conversation lists %s: %t, want %t", row.name, when, address, held, want)
				}
			}
			if _, held := nodes[became]; !held {
				t.Errorf("%s: %s, the conversation does not list %s", row.name, when, became)
			}
			if got := rig.holdsConversationNodes(); got != strconv.FormatBool(lists) {
				t.Errorf("%s: %s, conversation_nodes is %s, and the conversation lists a requirement or a check: %t", row.name, when, got, lists)
			}
		}
		listed("before the change", rig.conversation("alice"), true)
		rig.changed(old[0], became)
		listed("after the change", rig.conversation("alice"), false)
	}
	apitest.RequireTheCensusAgreesOver(t, base.database, "over rows that changed kind")
}

// If this test fails because it is brittle, delete it.
func TestRespondsToAndInformedByNameTheItemTheirTargetBecame(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	post := rig.comment("alice", map[string]any{"body": "Writes keep their order."})
	question := rig.ask("alice", "Do writes keep their order?")
	source := rig.source()
	toPost := "dispatch://" + rig.issue + "/comment/" + postUnderComment(t, rig.handler, rig.issue, "alice", map[string]any{"body": "They do.", "responds_to": post})
	toQuestion := "dispatch://" + rig.issue + "/comment/" + postUnderComment(t, rig.handler, rig.issue, "alice", map[string]any{"body": "Yes.", "responds_to": question})
	informed := rig.create("a requirement that both informed", "alice", map[string]any{
		"kind": "requirement", "text": "Writes keep their order.", "under": source, "informed_by": []string{post, question},
	})
	read := func(when, wantPost, wantQuestion string, wantInformed []string) {
		t.Helper()
		nodes := rig.conversation("alice")
		if got := nodes[toPost].RespondsTo; got != wantPost {
			t.Errorf("%s, the reply to the post responds to %q, want %q", when, got, wantPost)
		}
		if got := nodes[toQuestion].RespondsTo; got != wantQuestion {
			t.Errorf("%s, the reply to the ask responds to %q, want %q", when, got, wantQuestion)
		}
		if got := nodes[informed.Address].InformedBy; !slices.Equal(got, wantInformed) {
			t.Errorf("%s, the requirement is informed by %v, want %v", when, got, wantInformed)
		}
	}
	read("before any change", post, question, []string{post, question})

	rig.deleteComment(post)
	rig.retract(question)
	asked := rig.ask("alice", "Which order do writes keep?")
	rig.changed(post, asked)
	rig.retract(asked)
	answered := rig.comment("alice", map[string]any{"body": "The order they were sent in."})
	rig.changed(asked, answered)
	requirement := rig.requirement("alice", source)
	rig.changed(question, requirement.Address)
	read("after the post became an ask and then a comment, and the ask a requirement", answered, requirement.Address, []string{answered, requirement.Address})
	apitest.RequireTheCensusAgreesOver(t, rig.database, "over responds_to and informed_by of items that changed kind")
}
