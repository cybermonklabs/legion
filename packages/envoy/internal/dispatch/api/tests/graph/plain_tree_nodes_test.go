//go:build testhooks

package graph_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func plainTreeOf(t *testing.T, handler http.Handler, issue string, query url.Values, login string) (displaymodel.IssueTreeRead, string) {
	t.Helper()
	path := "/api/v2/issues/" + issue + "/tree"
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("read GET %s as %s: status=%d body=%s", path, login, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[displaymodel.IssueTreeRead](t, response), response.Body.String()
}

func treeNodeOf(nodes []displaymodel.IssueTreeNode, kind, id string) (displaymodel.IssueTreeNode, bool) {
	index := slices.IndexFunc(nodes, func(node displaymodel.IssueTreeNode) bool { return node.Kind == kind && node.ID == id })
	if index < 0 {
		return displaymodel.IssueTreeNode{}, false
	}
	return nodes[index], true
}

type plainSpecFields struct {
	Supertag    string            `json:"supertag"`
	Text        string            `json:"text"`
	State       string            `json:"state"`
	Visibility  string            `json:"visibility"`
	Revision    string            `json:"revision"`
	Rank        *string           `json:"rank"`
	Author      []model.Actor     `json:"author"`
	MadeAt      *time.Time        `json:"made_at"`
	Attributes  map[string]string `json:"attributes"`
	Serves      []string          `json:"serves"`
	InformedBy  []string          `json:"informed_by"`
	RejectedBy  *model.Actor      `json:"rejected_by"`
	RejectedAt  *time.Time        `json:"rejected_at"`
	WithdrawnBy *model.Actor      `json:"withdrawn_by"`
	WithdrawnAt *time.Time        `json:"withdrawn_at"`
}

func specFieldsOf(t *testing.T, node displaymodel.IssueTreeNode) string {
	t.Helper()
	encoded, err := json.Marshal(plainSpecFields{
		Supertag: node.Supertag, Text: node.Text, State: node.State, Visibility: node.Visibility, Revision: node.Revision, Rank: node.Rank,
		Author: node.Author, MadeAt: node.MadeAt, Attributes: node.Attributes, Serves: node.Serves, InformedBy: node.InformedBy,
		RejectedBy: node.RejectedBy, RejectedAt: node.RejectedAt, WithdrawnBy: node.WithdrawnBy, WithdrawnAt: node.WithdrawnAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func specRowsOf(nodes []displaymodel.IssueTreeNode) []string {
	var rows []string
	for _, node := range nodes {
		if node.Kind != graphstore.KindRequirement && node.Kind != graphstore.KindCheck {
			continue
		}
		above := "no parent"
		if node.Parent != nil {
			above = node.Parent.Kind + " " + node.Parent.ID
		}
		rows = append(rows, node.Kind+" "+node.ID+" "+node.State+" under "+above)
	}
	slices.Sort(rows)
	return rows
}

// TestThePlainTreeListsARequirementAndItsCheckWithTheirWords: a requirement written under a
// comment, and a check that serves it, stand in the plain tree read under the comment and under
// the requirement, with their words and the state, revision, rank, attributes, serves and
// informed_by the conversation read gives them, and each parent counts what stands under it. A
// branch read of the comment, and of the requirement, lists them the same way. Production change
// that fails it: a plain read that keeps only the node kinds the graph resolves, or reads a
// node's words from its attributes.
func TestThePlainTreeListsARequirementAndItsCheckWithTheirWords(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	comment := rig.comment("alice", map[string]any{"body": "Every write keeps its order."})
	reason := rig.comment("alice", map[string]any{"body": "Readers rely on the order."})
	requirement := rig.create("a requirement under the comment", "alice", map[string]any{
		"kind": "requirement", "text": "Writes keep their order.", "under": comment, "informed_by": []string{reason},
	})
	check := rig.check("alice", requirement.Address)
	post, req, chk := addressedNode(comment).ID, addressedNode(requirement.Address).ID, addressedNode(check.Address).ID
	conversation := conversationOf(t, rig.handler, rig.issue, "alice")
	for _, read := range []struct {
		name    string
		query   url.Values
		comment bool
		above   bool
	}{
		{"the issue's read", nil, true, true},
		{"the comment's branch", url.Values{"branch": {post}}, false, true},
		{"the requirement's branch", url.Values{"branch": {req}}, false, false},
	} {
		nodes, _ := plainTreeOf(t, rig.handler, rig.issue, read.query, "alice")
		if node, found := treeNodeOf(nodes.Nodes, graphstore.KindComment, post); found != read.comment || found && node.ChildCount != 1 {
			t.Errorf("%s lists the comment %t with %d children, want %t with its requirement alone", read.name, found, node.ChildCount, read.comment)
		}
		for _, want := range []struct {
			kind, id, text, parentKind, parentID string
			children                             int
			listed                               bool
		}{
			{graphstore.KindRequirement, req, "Writes keep their order.", graphstore.KindComment, post, 1, read.above},
			{graphstore.KindCheck, chk, "Two writes read back in order.", graphstore.KindRequirement, req, 0, true},
		} {
			node, found := treeNodeOf(nodes.Nodes, want.kind, want.id)
			if found != want.listed {
				t.Errorf("%s lists the %s %s: %t, want %t; it lists %v", read.name, want.kind, want.id, found, want.listed, specRowsOf(nodes.Nodes))
				continue
			}
			if !found {
				continue
			}
			if node.Parent == nil || node.Parent.Kind != want.parentKind || node.Parent.ID != want.parentID {
				t.Errorf("%s stands the %s under %+v, want %s %s", read.name, want.kind, node.Parent, want.parentKind, want.parentID)
			}
			if node.Text != want.text || node.ChildCount != want.children {
				t.Errorf("%s gives the %s the words %q and %d children, want %q and %d", read.name, want.kind, node.Text, node.ChildCount, want.text, want.children)
			}
			held, found := treeNodeOf(conversation, want.kind, want.id)
			if !found {
				t.Fatalf("the conversation read lists no %s %s", want.kind, want.id)
			}
			if got, wanted := specFieldsOf(t, node), specFieldsOf(t, held); got != wanted {
				t.Errorf("%s gives the %s\n  %s\nand the conversation read gives it\n  %s", read.name, want.kind, got, wanted)
			}
		}
	}
	if node, _ := treeNodeOf(conversation, graphstore.KindCheck, chk); !slices.Equal(node.Serves, []string{requirement.Address}) || node.Revision == "" {
		t.Errorf("the conversation read gives the check serves %v at revision %q, want %s at a revision", node.Serves, node.Revision, requirement.Address)
	}
	if node, _ := treeNodeOf(conversation, graphstore.KindRequirement, req); !slices.Equal(node.InformedBy, []string{reason}) {
		t.Errorf("the conversation read gives the requirement informed_by %v, want %s", node.InformedBy, reason)
	}
}

// TestThePlainTreeGivesAReaderNoTraceOfANodeKeptFromThem: a requirement alice keeps for herself
// and the check under it are in her plain tree read, and in no row and no count of bob's: his
// read of the issue and of the comment's branch are the bytes they were before alice wrote them,
// and his branch read of either node is refused as one of a node the issue does not hold. The
// kept requirement is seeded: no route writes one.
func TestThePlainTreeGivesAReaderNoTraceOfANodeKeptFromThem(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	comment := rig.comment("alice", map[string]any{"body": "Every write keeps its order."})
	post := addressedNode(comment).ID
	reads := []url.Values{nil, {"branch": {post}}}
	before := make([]string, len(reads))
	for index, query := range reads {
		_, before[index] = plainTreeOf(t, rig.handler, rig.issue, query, "bob")
	}
	requirement := rig.requirement("alice", comment)
	check := rig.check("alice", requirement.Address)
	req, chk := addressedNode(requirement.Address).ID, addressedNode(check.Address).ID
	apitest.SeedExec(t, rig.database, "keep the requirement for alice",
		`update graph_nodes set visibility = 'author' where kind = 'requirement' and id = $1`, req)

	for index, query := range reads {
		if _, after := plainTreeOf(t, rig.handler, rig.issue, query, "bob"); after != before[index] {
			t.Errorf("bob's read at %v changed with a requirement kept for alice:\n  before %s\n  after  %s", query, before[index], after)
		}
	}
	mine, _ := plainTreeOf(t, rig.handler, rig.issue, nil, "alice")
	if node, found := treeNodeOf(mine.Nodes, graphstore.KindRequirement, req); !found || node.Visibility != graphstore.VisibilityAuthor || node.ChildCount != 1 {
		t.Errorf("alice's read lists her kept requirement %t at %q with %d children, want it at author with its check; it lists %v",
			found, node.Visibility, node.ChildCount, specRowsOf(mine.Nodes))
	}
	if _, found := treeNodeOf(mine.Nodes, graphstore.KindCheck, chk); !found {
		t.Errorf("alice's read lists no check under her kept requirement; it lists %v", specRowsOf(mine.Nodes))
	}
	if node, _ := treeNodeOf(mine.Nodes, graphstore.KindComment, post); node.ChildCount != 1 {
		t.Errorf("alice's read counts %d children of the comment, want her requirement", node.ChildCount)
	}
	branch := func(id string) *http.Response {
		t.Helper()
		return apitest.DispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/issues/"+rig.issue+"/tree?branch="+id, nil, "bob").Result()
	}
	absent := branch(uuid.NewString())
	for _, id := range []string{req, chk} {
		if hidden := branch(id); hidden.StatusCode != absent.StatusCode || hidden.StatusCode == http.StatusOK {
			t.Errorf("bob's branch read of %s answers %d, and of a node the issue does not hold %d", id, hidden.StatusCode, absent.StatusCode)
		}
	}
}

// TestThePlainTreeListsAGoneNodeAsTheConversationReadDoes: a requirement or a check another
// writer rejected stands in the plain tree read as rejected, one its own writer withdrew stands
// as withdrawn while a node the read lists stands under it, and one withdrawn with nothing listed
// under it is no row and no count. A withdrawn requirement with nothing under it leaves the read
// the bytes it was before it was written. For alice and for bob, the plain read lists the same
// requirements and checks in the same states under the same parents as the conversation read.
func TestThePlainTreeListsAGoneNodeAsTheConversationReadDoes(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	comment := rig.comment("alice", map[string]any{"body": "Every write keeps its order."})
	post := addressedNode(comment).ID
	_, before := plainTreeOf(t, rig.handler, rig.issue, nil, "bob")
	withdrawn := rig.requirement("alice", comment)
	rig.write("alice withdraws her requirement", "alice", nodeOp("delete", withdrawn))
	if _, after := plainTreeOf(t, rig.handler, rig.issue, nil, "bob"); after != before {
		t.Errorf("a requirement its writer withdrew with nothing under it changed bob's read:\n  before %s\n  after  %s", before, after)
	}

	rejected := rig.requirement(nodeOperationsAgent, comment)
	rejectedCheck := rig.check(nodeOperationsAgent, rejected.Address)
	rig.write("alice rejects the agent's requirement and its check", "alice", nodeOp("delete", rejected), nodeOp("delete", rejectedCheck))
	held := rig.requirement("alice", comment)
	heldBelow := rig.check(nodeOperationsAgent, held.Address)
	rig.write("alice withdraws her requirement and rejects the agent's check under it", "alice", nodeOp("delete", held), nodeOp("delete", heldBelow))
	bare := rig.requirement("alice", comment)
	bareBelow := rig.check("alice", bare.Address)
	rig.write("alice withdraws her requirement and her check under it", "alice", nodeOp("delete", bare), nodeOp("delete", bareBelow))

	id := func(node nodeOperationAnswer) string { return addressedNode(node.Address).ID }
	heldCheck := fmt.Sprintf("check %s rejected under requirement %s", id(heldBelow), id(held))
	want := []string{
		fmt.Sprintf("requirement %s rejected under comment %s", id(rejected), post),
		fmt.Sprintf("check %s rejected under requirement %s", id(rejectedCheck), id(rejected)),
		fmt.Sprintf("requirement %s withdrawn under comment %s", id(held), post),
		heldCheck,
	}
	slices.Sort(want)
	for _, login := range []string{"alice", "bob"} {
		read, _ := plainTreeOf(t, rig.handler, rig.issue, nil, login)
		if got := specRowsOf(read.Nodes); !slices.Equal(got, want) {
			t.Errorf("%s's plain read lists\n  %v\nwant\n  %v", login, got, want)
		}
		if got, conversation := specRowsOf(read.Nodes), specRowsOf(conversationOf(t, rig.handler, rig.issue, login)); !slices.Equal(got, conversation) {
			t.Errorf("%s's plain read lists\n  %v\nand the conversation read\n  %v", login, got, conversation)
		}
		if node, _ := treeNodeOf(read.Nodes, graphstore.KindComment, post); node.ChildCount != 2 {
			t.Errorf("%s's plain read counts %d children of the comment, want the rejected and the held requirement", login, node.ChildCount)
		}
		if node, _ := treeNodeOf(read.Nodes, graphstore.KindRequirement, id(rejected)); node.RejectedBy == nil || node.RejectedBy.ID != "alice" || node.RejectedAt == nil {
			t.Errorf("%s's plain read says the rejected requirement was rejected by %+v at %v, want alice at a time", login, node.RejectedBy, node.RejectedAt)
		}
		if node, _ := treeNodeOf(read.Nodes, graphstore.KindRequirement, id(held)); node.WithdrawnBy == nil || node.WithdrawnBy.ID != "alice" || node.WithdrawnAt == nil {
			t.Errorf("%s's plain read says the held requirement was withdrawn by %+v at %v, want alice at a time", login, node.WithdrawnBy, node.WithdrawnAt)
		}
	}
	shown, _ := plainTreeOf(t, rig.handler, rig.issue, url.Values{"branch": {id(held)}}, "bob")
	if got := specRowsOf(shown.Nodes); !slices.Equal(got, []string{heldCheck}) {
		t.Errorf("bob's branch read of the withdrawn requirement lists %v, want the rejected check under it", got)
	}
	gone := apitest.DispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/issues/"+rig.issue+"/tree?branch="+id(bare), nil, "bob")
	if gone.Code == http.StatusOK {
		t.Errorf("bob's branch read of a withdrawn requirement with nothing listed under it answers 200: %s", gone.Body.String())
	}
}

// TestAPersonWhoseOnlyNodeIsARequirementHasAPage: a person page exists for someone with a node
// its reader sees, of any kind, those the page does not list too. bob writes nothing but a
// requirement, which alice sees where it stands, so his page answers alice; it did not while
// the registry held no rule for a requirement. Production change that fails it: a person page
// that judges a requirement by no rule and so hides it.
func TestAPersonWhoseOnlyNodeIsARequirementHasAPage(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	page := func(login string) int {
		t.Helper()
		return apitest.DispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/people/"+login+"/nodes", nil, "alice").Code
	}
	if before := page("bob"); before == http.StatusOK {
		t.Fatalf("bob's page answers alice %d before he writes anything, want no page", before)
	}
	rig.requirement("bob", rig.source())
	if after := page("bob"); after != http.StatusOK {
		t.Errorf("bob's page answers alice %d once he writes a requirement she sees, want 200", after)
	}
}

// TestThePlainTreePagesTheRequirementsUnderAPost: fifty-one requirements written one at a time
// under one comment are all counted by it; the first page holds the first fifty in the order they
// were written and a cursor to the rest, and the cursor's page holds the last one and no further
// cursor. Production change that fails it: an order key of a requirement that the cursor does not
// read back, or one that does not follow when each was made.
func TestThePlainTreePagesTheRequirementsUnderAPost(t *testing.T) {
	t.Parallel()
	const width = 50
	rig := newNodeOperationsRig(t)
	comment := rig.comment("alice", map[string]any{"body": "Every write keeps its order."})
	post := addressedNode(comment).ID
	var written []string
	for index := range width + 1 {
		node := rig.create("alice writes a requirement", "alice", map[string]any{
			"kind": "requirement", "text": fmt.Sprintf("Write %d keeps its place.", index+1), "under": comment,
		})
		written = append(written, addressedNode(node.Address).ID)
	}
	under := func(nodes []displaymodel.IssueTreeNode) []string {
		var ids []string
		for _, node := range nodes {
			if node.Kind == graphstore.KindRequirement && node.Parent != nil && node.Parent.Kind == graphstore.KindComment && node.Parent.ID == post {
				ids = append(ids, node.ID)
			}
		}
		return ids
	}
	first, _ := plainTreeOf(t, rig.handler, rig.issue, nil, "alice")
	node, _ := treeNodeOf(first.Nodes, graphstore.KindComment, post)
	if node.ChildCount != width+1 || node.ChildrenCursor == nil || len(under(first.Nodes)) != width {
		t.Fatalf("the first page counts %d children of the comment, lists %d with cursor %v, want %d, %d and a cursor",
			node.ChildCount, len(under(first.Nodes)), node.ChildrenCursor, width+1, width)
	}
	rest, _ := plainTreeOf(t, rig.handler, rig.issue, url.Values{"branch": {post}, "cursor": {*node.ChildrenCursor}}, "alice")
	if len(under(rest.Nodes)) != 1 || rest.Cursor != nil || rest.Remaining != nil {
		t.Fatalf("the cursor's page lists %v with cursor %v and remaining %v, want one requirement and no cursor", under(rest.Nodes), rest.Cursor, rest.Remaining)
	}
	if listed := append(under(first.Nodes), under(rest.Nodes)...); !slices.Equal(listed, written) {
		t.Errorf("the two pages list\n  %v\nwant each requirement once in the order it was written\n  %v", listed, written)
	}
}

func plainBranchStatus(t *testing.T, rig nodeOperationsRig, id, login string) int {
	t.Helper()
	return apitest.DispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/issues/"+rig.issue+"/tree?branch="+id, nil, login).Code
}

// TestThePlainTreeKeepsADeletedCommentThatHoldsARequirement: a comment deleted after a
// requirement was written under it stands in the plain tree read, as in the conversation read,
// deleted and with no words, with the requirement under it and the check under that, for the
// issue's read and for a branch read of the comment and of the requirement. A deleted comment
// that holds no requirement stays out of the read. Production change that fails it: a plain read
// that drops every deleted comment, and with it what stands under it.
func TestThePlainTreeKeepsADeletedCommentThatHoldsARequirement(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	holding := rig.comment("alice", map[string]any{"body": "Every write keeps its order."})
	bare := rig.comment("alice", map[string]any{"body": "A remark with nothing under it."})
	requirement := rig.requirement("alice", holding)
	check := rig.check("alice", requirement.Address)
	post, req, chk := addressedNode(holding).ID, addressedNode(requirement.Address).ID, addressedNode(check.Address).ID
	for _, comment := range []string{holding, bare} {
		apitest.WantStatus(t, "alice deletes a comment", apitest.DispatchRequest(t, rig.handler, http.MethodDelete,
			"/api/v1/comments/"+addressedNode(comment).ID, nil, "alice"), http.StatusOK)
	}
	for _, login := range []string{"alice", "bob"} {
		conversation := conversationOf(t, rig.handler, rig.issue, login)
		held, found := treeNodeOf(conversation, graphstore.KindComment, post)
		if !found || held.State != "deleted" {
			t.Fatalf("%s's conversation read lists the deleted comment %t as %q, want it deleted", login, found, held.State)
		}
		for _, read := range []struct {
			name    string
			query   url.Values
			comment bool
			above   bool
		}{
			{"the issue's read", nil, true, true},
			{"the comment's branch", url.Values{"branch": {post}}, false, true},
			{"the requirement's branch", url.Values{"branch": {req}}, false, false},
		} {
			nodes, _ := plainTreeOf(t, rig.handler, rig.issue, read.query, login)
			node, found := treeNodeOf(nodes.Nodes, graphstore.KindComment, post)
			if found != read.comment {
				t.Errorf("%s's %s lists the deleted comment: %t, want %t", login, read.name, found, read.comment)
			}
			if found && (node.State != held.State || node.Text != "" || node.DeletedAt == nil || node.ChildCount != 1) {
				t.Errorf("%s's %s lists the deleted comment as %q with words %q, deleted at %v and %d children, want %q, no words, a time and its requirement",
					login, read.name, node.State, node.Text, node.DeletedAt, node.ChildCount, held.State)
			}
			if _, found := treeNodeOf(nodes.Nodes, graphstore.KindComment, addressedNode(bare).ID); found {
				t.Errorf("%s's %s lists the deleted comment that holds nothing", login, read.name)
			}
			rows := specRowsOf(nodes.Nodes)
			want := []string{fmt.Sprintf("check %s settled under requirement %s", chk, req)}
			if read.above {
				want = append(want, fmt.Sprintf("requirement %s settled under comment %s", req, post))
			}
			slices.Sort(want)
			if !slices.Equal(rows, want) {
				t.Errorf("%s's %s lists\n  %v\nwant\n  %v", login, read.name, rows, want)
			}
		}
	}
}

// TestACheckNamesOnlyTheRequirementsItsReaderSees: a check that serves a requirement every reader
// sees and one alice keeps for herself names both in serves for alice, and only the first for bob,
// who sees the check, in the plain tree read and in the conversation read. Production change that
// fails it: a serves list that names each requirement the check serves whoever reads it.
func TestACheckNamesOnlyTheRequirementsItsReaderSees(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	comment := rig.comment("alice", map[string]any{"body": "Every write keeps its order."})
	shown, kept := rig.requirement("alice", comment), rig.requirement("alice", comment)
	check := rig.check("alice", shown.Address, kept.Address)
	apitest.SeedExec(t, rig.database, "keep the second requirement for alice",
		`update graph_nodes set visibility = 'author' where kind = 'requirement' and id = $1`, addressedNode(kept.Address).ID)
	chk := addressedNode(check.Address).ID
	for _, reader := range []struct {
		login  string
		serves []string
	}{
		{"alice", []string{shown.Address, kept.Address}},
		{"bob", []string{shown.Address}},
	} {
		plain, _ := plainTreeOf(t, rig.handler, rig.issue, nil, reader.login)
		for name, nodes := range map[string][]displaymodel.IssueTreeNode{
			"plain tree read": plain.Nodes, "conversation read": conversationOf(t, rig.handler, rig.issue, reader.login),
		} {
			node, found := treeNodeOf(nodes, graphstore.KindCheck, chk)
			if !found || !slices.Equal(node.Serves, reader.serves) {
				t.Errorf("%s's %s lists the check %t serving %v, want it serving %v", reader.login, name, found, node.Serves, reader.serves)
			}
		}
	}
}

// TestAWithdrawnCheckStaysWhileAPostStandsUnderIt: a check its writer withdrew stands in the plain
// tree read, withdrawn, while a comment or an ask its reader sees stands under it, as in the
// conversation read; one whose only post under it the reader may not see is no row for that
// reader, and one with nothing under it is no row. The posts stand where the plain read puts
// them. Production change that fails it: a plain read that counts only nodes as what keeps a
// withdrawn check.
func TestAWithdrawnCheckStaysWhileAPostStandsUnderIt(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	comment := rig.comment("alice", map[string]any{"body": "Every write keeps its order."})
	requirement := rig.requirement("alice", comment)
	withComment, withAsk, withHidden, bare := rig.check("alice", requirement.Address), rig.check("alice", requirement.Address),
		rig.check("alice", requirement.Address), rig.check("alice", requirement.Address)
	id := func(node nodeOperationAnswer) string { return addressedNode(node.Address).ID }
	commentUnderOnRig(t, rig, withComment.Address)
	if response := postUnderOnRig(t, rig, graphstore.KindAsk, withAsk.Address); response.Code != http.StatusCreated {
		t.Fatalf("an ask under a check: status=%d body=%s", response.Code, response.Body.String())
	}
	hidden := testserver.SeedAuthorOnlyComment(t, rig.database, rig.issue, model.Actor{Kind: "user", ID: "alice"}, "A note alice keeps for herself.")
	apitest.SeedExec(t, rig.database, "stand alice's own comment under a check", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('comment', $1, 'part_of', 'check', $2, statement_timestamp(), '{"kind":"user","id":"alice"}', 0, true)`, hidden, id(withHidden))
	rig.write("alice withdraws her checks", "alice", nodeOp("delete", withComment), nodeOp("delete", withAsk), nodeOp("delete", withHidden), nodeOp("delete", bare))
	req := id(requirement)
	row := func(check nodeOperationAnswer) string {
		return fmt.Sprintf("check %s withdrawn under requirement %s", id(check), req)
	}
	for _, reader := range []struct {
		login string
		kept  []nodeOperationAnswer
	}{
		{"alice", []nodeOperationAnswer{withComment, withAsk, withHidden}},
		{"bob", []nodeOperationAnswer{withComment, withAsk}},
	} {
		want := []string{fmt.Sprintf("requirement %s settled under comment %s", req, addressedNode(comment).ID)}
		for _, check := range reader.kept {
			want = append(want, row(check))
		}
		slices.Sort(want)
		read, _ := plainTreeOf(t, rig.handler, rig.issue, nil, reader.login)
		if got := specRowsOf(read.Nodes); !slices.Equal(got, want) {
			t.Errorf("%s's plain read lists\n  %v\nwant\n  %v", reader.login, got, want)
		}
		if got, conversation := specRowsOf(read.Nodes), specRowsOf(conversationOf(t, rig.handler, rig.issue, reader.login)); !slices.Equal(got, conversation) {
			t.Errorf("%s's plain read lists\n  %v\nand the conversation read\n  %v", reader.login, got, conversation)
		}
		if node, _ := treeNodeOf(read.Nodes, graphstore.KindRequirement, req); node.ChildCount != len(reader.kept) {
			t.Errorf("%s's plain read counts %d children of the requirement, want %d", reader.login, node.ChildCount, len(reader.kept))
		}
		if status := plainBranchStatus(t, rig, id(bare), reader.login); status == http.StatusOK {
			t.Errorf("%s's branch read of a withdrawn check with nothing under it answers 200", reader.login)
		}
	}
}

// TestThePlainTreeBranchReadStopsWhereTheIssueReadStops: a requirement under alice's reply to a
// comment she keeps for herself, and the check under it, are in no row of bob's issue read, and
// his branch read of either is refused as one of a node the issue does not hold; alice reads both
// in each read. Production change that fails it: a branch read that steps from a comment straight
// to its issue past a parent its reader may not see.
func TestThePlainTreeBranchReadStopsWhereTheIssueReadStops(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	h := seedHiddenParent(t, rig.handler, rig.database, rig.issue)
	requirement := rig.requirement("alice", h.comment)
	check := rig.check("alice", requirement.Address)
	req, chk := addressedNode(requirement.Address).ID, addressedNode(check.Address).ID
	absent := plainBranchStatus(t, rig, uuid.NewString(), "bob")
	if read, _ := plainTreeOf(t, rig.handler, rig.issue, nil, "bob"); len(specRowsOf(read.Nodes)) != 0 {
		t.Errorf("bob's issue read lists %v under a comment he may not see", specRowsOf(read.Nodes))
	}
	for _, id := range []string{req, chk} {
		if status := plainBranchStatus(t, rig, id, "bob"); status != absent || status == http.StatusOK {
			t.Errorf("bob's branch read of %s answers %d, and of a node the issue does not hold %d", id, status, absent)
		}
	}
	mine, _ := plainTreeOf(t, rig.handler, rig.issue, nil, "alice")
	want := []string{
		fmt.Sprintf("check %s settled under requirement %s", chk, req),
		fmt.Sprintf("requirement %s settled under comment %s", req, addressedNode(h.comment).ID),
	}
	if got := specRowsOf(mine.Nodes); !slices.Equal(got, want) {
		t.Errorf("alice's issue read lists\n  %v\nwant\n  %v", got, want)
	}
	branch, _ := plainTreeOf(t, rig.handler, rig.issue, url.Values{"branch": {req}}, "alice")
	if got := specRowsOf(branch.Nodes); !slices.Equal(got, want[:1]) {
		t.Errorf("alice's branch read of the requirement lists %v, want its check", got)
	}
}

// TestThePlainTreeReadsARequirementWhereItWasMovedWithItsRank: a requirement moved after another
// under its comment has the rank the conversation read gives it, and a requirement moved to another
// comment stands under that comment alone, in the issue's read and in a branch read of each
// comment. Production change that fails it: a plain read that keeps a node under the place a move
// retracted, or drops its rank.
func TestThePlainTreeReadsARequirementWhereItWasMovedWithItsRank(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	first := rig.comment("alice", map[string]any{"body": "Every write keeps its order."})
	second := rig.comment("alice", map[string]any{"body": "Readers rely on the order."})
	ranked, moved := rig.requirement("alice", first), rig.requirement("alice", first)
	rig.write("alice moves a requirement after the other", "alice", map[string]any{"op": "move", "node": ranked.Address, "under": first, "after": moved.Address})
	rig.write("alice moves the other requirement to the second comment", "alice", map[string]any{"op": "move", "node": moved.Address, "under": second})
	one, two := addressedNode(first).ID, addressedNode(second).ID
	want := []string{
		fmt.Sprintf("requirement %s settled under comment %s", addressedNode(ranked.Address).ID, one),
		fmt.Sprintf("requirement %s settled under comment %s", addressedNode(moved.Address).ID, two),
	}
	slices.Sort(want)
	read, _ := plainTreeOf(t, rig.handler, rig.issue, nil, "alice")
	if got := specRowsOf(read.Nodes); !slices.Equal(got, want) {
		t.Errorf("the issue's read lists\n  %v\nwant\n  %v", got, want)
	}
	for _, post := range []string{one, two} {
		if node, _ := treeNodeOf(read.Nodes, graphstore.KindComment, post); node.ChildCount != 1 {
			t.Errorf("the issue's read counts %d children of comment %s, want one requirement", node.ChildCount, post)
		}
		branch, _ := plainTreeOf(t, rig.handler, rig.issue, url.Values{"branch": {post}}, "alice")
		if got := specRowsOf(branch.Nodes); len(got) != 1 || !slices.Contains(want, got[0]) {
			t.Errorf("the branch read of comment %s lists %v, want the one requirement under it", post, got)
		}
	}
	node, _ := treeNodeOf(read.Nodes, graphstore.KindRequirement, addressedNode(ranked.Address).ID)
	held, _ := treeNodeOf(conversationOf(t, rig.handler, rig.issue, "alice"), graphstore.KindRequirement, addressedNode(ranked.Address).ID)
	if node.Rank == nil || *node.Rank == "" {
		t.Errorf("the issue's read gives the moved requirement no rank")
	}
	if got, wanted := specFieldsOf(t, node), specFieldsOf(t, held); got != wanted {
		t.Errorf("the issue's read gives the moved requirement\n  %s\nand the conversation read\n  %s", got, wanted)
	}
}

// TestAHiddenRequirementKeepsNoDeletedCommentForAnotherReader: a deleted comment with a requirement
// alice keeps for herself under it, and a check every reader sees under that requirement, reads for
// bob as if the check were hidden too: his issue read has the same bytes and his branch read of the
// comment is refused the same way. alice reads the deleted comment with her requirement and its
// check. Production change that fails it: a deleted comment kept for a node below it that the reader
// sees past a node the reader may not see.
func TestAHiddenRequirementKeepsNoDeletedCommentForAnotherReader(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	comment := rig.comment("alice", map[string]any{"body": "Every write keeps its order."})
	requirement := rig.requirement("alice", comment)
	check := rig.check("alice", requirement.Address)
	post, req, chk := addressedNode(comment).ID, addressedNode(requirement.Address).ID, addressedNode(check.Address).ID
	apitest.SeedExec(t, rig.database, "keep the requirement for alice",
		`update graph_nodes set visibility = 'author' where kind = 'requirement' and id = $1`, req)
	apitest.WantStatus(t, "alice deletes the comment", apitest.DispatchRequest(t, rig.handler, http.MethodDelete,
		"/api/v1/comments/"+post, nil, "alice"), http.StatusOK)
	_, seen := plainTreeOf(t, rig.handler, rig.issue, nil, "bob")
	seenBranch := plainBranchStatus(t, rig, post, "bob")
	apitest.SeedExec(t, rig.database, "keep the check for alice too",
		`update graph_nodes set visibility = 'author' where kind = 'check' and id = $1`, chk)
	if _, control := plainTreeOf(t, rig.handler, rig.issue, nil, "bob"); seen != control {
		t.Errorf("bob's issue read with the check he may see differs from his read with it hidden:\n  seen    %s\n  control %s", seen, control)
	}
	if control := plainBranchStatus(t, rig, post, "bob"); seenBranch != control || seenBranch == http.StatusOK {
		t.Errorf("bob's branch read of the deleted comment answers %d with the check he may see and %d with it hidden, want one refusal", seenBranch, control)
	}
	mine, _ := plainTreeOf(t, rig.handler, rig.issue, nil, "alice")
	want := []string{
		fmt.Sprintf("check %s settled under requirement %s", chk, req),
		fmt.Sprintf("requirement %s settled under comment %s", req, post),
	}
	if got := specRowsOf(mine.Nodes); !slices.Equal(got, want) {
		t.Errorf("alice's issue read lists\n  %v\nwant\n  %v", got, want)
	}
	if node, found := treeNodeOf(mine.Nodes, graphstore.KindComment, post); !found || node.State != "deleted" {
		t.Errorf("alice's issue read lists the deleted comment %t as %q, want it deleted", found, node.State)
	}
}

// TestAWithdrawnCheckStaysWhileADeletedPostUnderItHoldsSomething: a withdrawn check stays in the
// plain tree read, as in the conversation read, while a deleted comment under it holds a reply or a
// requirement its reader sees; one whose deleted comment holds nothing is no row, and its branch read
// is refused. Production change that fails it: a withdrawn check kept only by a live post directly
// under it.
func TestAWithdrawnCheckStaysWhileADeletedPostUnderItHoldsSomething(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	comment := rig.comment("alice", map[string]any{"body": "Every write keeps its order."})
	requirement := rig.requirement("alice", comment)
	replied, holding, bare := rig.check("alice", requirement.Address), rig.check("alice", requirement.Address), rig.check("alice", requirement.Address)
	id := func(node nodeOperationAnswer) string { return addressedNode(node.Address).ID }
	repliedPost := commentUnderOnRig(t, rig, replied.Address)
	commentUnderOnRig(t, rig, repliedPost)
	holdingPost := commentUnderOnRig(t, rig, holding.Address)
	held := rig.requirement("alice", holdingPost)
	barePost := commentUnderOnRig(t, rig, bare.Address)
	for _, post := range []string{repliedPost, holdingPost, barePost} {
		apitest.WantStatus(t, "alice deletes a comment under a check", apitest.DispatchRequest(t, rig.handler, http.MethodDelete,
			"/api/v1/comments/"+addressedNode(post).ID, nil, "alice"), http.StatusOK)
	}
	rig.write("alice withdraws her checks", "alice", nodeOp("delete", replied), nodeOp("delete", holding), nodeOp("delete", bare))
	req := id(requirement)
	want := []string{
		fmt.Sprintf("requirement %s settled under comment %s", req, addressedNode(comment).ID),
		fmt.Sprintf("check %s withdrawn under requirement %s", id(replied), req),
		fmt.Sprintf("check %s withdrawn under requirement %s", id(holding), req),
		fmt.Sprintf("requirement %s settled under comment %s", id(held), addressedNode(holdingPost).ID),
	}
	slices.Sort(want)
	for _, login := range []string{"alice", "bob"} {
		read, _ := plainTreeOf(t, rig.handler, rig.issue, nil, login)
		if got := specRowsOf(read.Nodes); !slices.Equal(got, want) {
			t.Errorf("%s's plain read lists\n  %v\nwant\n  %v", login, got, want)
		}
		if got, conversation := specRowsOf(read.Nodes), specRowsOf(conversationOf(t, rig.handler, rig.issue, login)); !slices.Equal(got, conversation) {
			t.Errorf("%s's plain read lists\n  %v\nand the conversation read\n  %v", login, got, conversation)
		}
		for _, check := range []nodeOperationAnswer{replied, holding} {
			if status := plainBranchStatus(t, rig, id(check), login); status != http.StatusOK {
				t.Errorf("%s's branch read of a withdrawn check a deleted comment under it keeps answers %d, want 200", login, status)
			}
		}
		if status := plainBranchStatus(t, rig, id(bare), login); status == http.StatusOK {
			t.Errorf("%s's branch read of a withdrawn check whose deleted comment holds nothing answers 200", login)
		}
	}
}
