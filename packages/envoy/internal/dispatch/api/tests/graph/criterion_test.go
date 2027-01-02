//go:build testhooks

package graph_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (r nodeOperationsRig) conversationRead(login string, criteria bool) *httptest.ResponseRecorder {
	r.t.Helper()
	target := "/api/v2/issues/" + r.issue + "/tree?view=conversation"
	if criteria {
		target += "&include=criteria"
	}
	return apitest.WantStatus(r.t, "read "+target, apitest.DispatchRequest(r.t, r.handler, http.MethodGet, target, nil, login), http.StatusOK)
}

func (r nodeOperationsRig) conversationNodes(login string, criteria bool) []displaymodel.IssueTreeNode {
	r.t.Helper()
	return apitest.DecodeBody[displaymodel.IssueTreeRead](r.t, r.conversationRead(login, criteria)).Nodes
}

func (r nodeOperationsRig) criterion(login, under, text string) nodeOperationAnswer {
	r.t.Helper()
	return r.create("create a criterion", login, map[string]any{"kind": graphstore.KindCriterion, "text": text, "under": under})
}

func lastID(address string) string { return address[len(address)-36:] }

func criterionShape(nodes []displaymodel.IssueTreeNode, names map[string]string) []string {
	shape := make([]string, len(nodes))
	for index, node := range nodes {
		name, parent := names[node.ID], "none"
		if name == "" {
			name = node.Kind + " " + node.ID
		}
		if node.Parent != nil {
			if parent = names[node.Parent.ID]; parent == "" {
				parent = node.Parent.Kind + " " + node.Parent.ID
			}
		}
		shape[index] = name + " under " + parent + " with " + strconv.Itoa(node.ChildCount)
	}
	return shape
}

func listedNode(t *testing.T, nodes []displaymodel.IssueTreeNode, kind, id string) displaymodel.IssueTreeNode {
	t.Helper()
	for _, node := range nodes {
		if node.Kind == kind && node.ID == id {
			return node
		}
	}
	t.Fatalf("the read lists no %s %s", kind, id)
	return displaymodel.IssueTreeNode{}
}

// A criterion is written under an ask, a comment or a message of its issue, a person's or an
// agent's, in its writer's words as sent, settled for a person and proposed for an agent, and the
// read with include=criteria lists it under that post with its author, words, state and revision;
// the read without it lists neither the criterion nor a post that only a criterion placed.
func TestACriterionStandsUnderAnAskOrACommentInItsWritersOwnWords(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	ask := apitest.CreateIssueAsk(t, rig.handler, rig.issue, "Which order do writes keep?")
	comment := rig.comment("alice", map[string]any{"body": "Every write keeps its order."})
	message := rig.message(nodeOperationsAgent, map[string]any{"body": "I would keep the order."})
	words := "  Writes keep **the order** they were sent in,\n\nand a reload keeps it too.  \n"
	written := []struct {
		name, login, under, parentKind, parentID, text, state, author string
	}{
		{"alice's criterion under the ask", "alice", "dispatch://" + rig.issue + "/ask/" + ask, graphstore.KindAsk, ask, words, graphstore.StateSettled, "user"},
		{"an agent's criterion under alice's comment", nodeOperationsAgent, comment, graphstore.KindComment, lastID(comment), "A reload reads the same order.", graphstore.StateProposed, "session"},
		{"alice's criterion under an agent's message", "alice", message, graphstore.KindComment, lastID(message), "The agent's words count too.", graphstore.StateSettled, "user"},
	}
	answers := make([]nodeOperationAnswer, len(written))
	for index, row := range written {
		answers[index] = rig.criterion(row.login, row.under, row.text)
		if answers[index].State != row.state || answers[index].Revision == "" || answers[index].Address != "dispatch://criterion/"+lastID(answers[index].Address) {
			t.Fatalf("%s: the write answers %+v, want a %s dispatch://criterion/<uuid> with a revision", row.name, answers[index], row.state)
		}
	}
	nodes := rig.conversationNodes("bob", true)
	for index, row := range written {
		node := listedNode(t, nodes, graphstore.KindCriterion, lastID(answers[index].Address))
		switch {
		case node.Supertag != graphstore.KindCriterion || node.Role != "tree":
			t.Errorf("%s: supertag %q role %q, want criterion and tree", row.name, node.Supertag, node.Role)
		case node.Parent == nil || node.Parent.Kind != row.parentKind || node.Parent.ID != row.parentID:
			t.Errorf("%s: stands under %+v, want %s %s", row.name, node.Parent, row.parentKind, row.parentID)
		case len(node.Author) != 1 || node.Author[0].Kind != row.author:
			t.Errorf("%s: authors %+v, want one %s", row.name, node.Author, row.author)
		case node.Text != row.text:
			t.Errorf("%s: text %q, want %q as sent", row.name, node.Text, row.text)
		case node.State != row.state || node.Revision != answers[index].Revision || node.MadeAt == nil:
			t.Errorf("%s: state %s revision %s made_at %v, want %s, %s and a time", row.name, node.State, node.Revision, node.MadeAt, row.state, answers[index].Revision)
		}
	}
	if author := listedNode(t, nodes, graphstore.KindCriterion, lastID(answers[0].Address)).Author[0]; author.ID != "alice" {
		t.Errorf("alice's criterion names %+v as its author", author)
	}
	for _, node := range rig.conversationNodes("bob", false) {
		if node.Kind == graphstore.KindCriterion || slices.Contains([]string{ask, lastID(comment), lastID(message)}, node.ID) {
			t.Errorf("the read without include=criteria lists the %s %s, which only a criterion placed", node.Kind, node.ID)
		}
	}
	var changed []string
	for _, row := range nodeChangedEvents(t, rig.database, rig.issue) {
		for _, node := range row.payload.Nodes {
			changed = append(changed, node.Kind+" "+node.Act+" "+node.Text)
		}
	}
	if want := []string{"criterion accepted " + words, "criterion proposed A reload reads the same order.", "criterion accepted The agent's words count too."}; !slices.Equal(changed, want) {
		t.Errorf("the node.changed events name %q, want %q", changed, want)
	}
}

// A criterion stands under an ask or a comment of its own issue that every reader sees, and under
// nothing else: a requirement, a check, a constraint, another criterion, the issue itself, a deleted
// comment, a post of another issue and a missing ask are each 400 NODE_NEEDS_SOURCE; it takes no
// serves, informed_by or fields, not even an empty one, and no blank words; and a refused write
// stores no criterion.
func TestACriterionUnderAnyOtherNodeIsRefusedAndStoresNothing(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	source := rig.source()
	requirement := rig.requirement("alice", source)
	check := rig.check("alice", requirement.Address)
	criterion := rig.criterion("alice", source, "Writes keep their order.")
	constraint := apitest.WantStatus(t, "write a constraint", apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/constraints",
		map[string]any{"standard": "RFC 9110", "reference": "section 9.2.2"}, "alice"), http.StatusCreated)
	deleted := rig.comment("alice", map[string]any{"body": "Gone soon."})
	apitest.SeedExec(t, rig.database, "delete the comment", `update comments set deleted_at = now() where id = $1::uuid`, lastID(deleted))
	other := testserver.CreateTestIssue(t, rig.handler, "ELSE", "Another issue")
	elsewhere := "dispatch://" + other + "/comment/" + rig.item("comment", "/api/v1/issues/"+other+"/comments", map[string]any{"body": "Elsewhere."}, "alice")
	count := func() int64 {
		t.Helper()
		return apitest.CountRows(t, rig.database, `select count(*) from graph_nodes where kind = 'criterion'`) +
			apitest.CountRows(t, rig.database, `select count(*) from graph_tuples where from_kind = 'criterion'`)
	}
	before := count()
	for name, under := range map[string]string{
		"a requirement":       requirement.Address,
		"a check":             check.Address,
		"a constraint":        apitest.DecodeBody[issues.ConstraintReadForTest](t, constraint).Address,
		"another criterion":   criterion.Address,
		"the issue itself":    "dispatch://" + rig.issue,
		"a deleted comment":   deleted,
		"another issue's":     elsewhere,
		"an ask no one wrote": "dispatch://" + rig.issue + "/ask/" + uuid.NewString(),
	} {
		rig.refused("a criterion under "+name, rig.send("alice", map[string]any{"op": "create", "kind": "criterion", "text": "A rule.", "under": under}),
			http.StatusBadRequest, "NODE_NEEDS_SOURCE")
	}
	rig.refused("a criterion under a criterion of the same write", rig.send("alice",
		map[string]any{"op": "create", "kind": "criterion", "text": "A rule.", "under": source},
		map[string]any{"op": "create", "kind": "criterion", "text": "Another.", "under": "op:1"}), http.StatusBadRequest, "NODE_NEEDS_SOURCE")
	for name, extra := range map[string]map[string]any{
		"serves":            {"serves": []string{requirement.Address}},
		"informed_by":       {"informed_by": []string{source}},
		"fields":            {"fields": map[string]string{"when": "after_merge"}},
		"empty fields":      {"fields": map[string]string{}},
		"empty serves":      {"serves": []string{}},
		"empty informed_by": {"informed_by": []string{}},
		"blank words":       {"text": " \n"},
	} {
		op := map[string]any{"op": "create", "kind": "criterion", "text": "A rule.", "under": source}
		for key, value := range extra {
			op[key] = value
		}
		rig.refused("a criterion with "+name, rig.send("alice", op), http.StatusBadRequest, "NODE_OPERATION_INPUT")
	}
	if after := count(); after != before {
		t.Errorf("refused writes stored %d rows of criteria, want none", after-before)
	}
}

// A requirement written under a criterion stands under it in the read with include=criteria, with
// the criterion's words as its parent's first line; without include=criteria it stands in the
// criterion's place under the criterion's own parent, which counts it as its own child, and a root
// comment that only a criterion placed is not listed.
func TestARequirementUnderACriterionStandsUnderItWithCriteriaAndUnderItsParentWithout(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	comment := rig.comment("alice", map[string]any{"body": "Every write keeps its order."})
	first := rig.requirement("alice", comment)
	criterion := rig.criterion("alice", comment, "A reload keeps the order.")
	under := rig.requirement(nodeOperationsAgent, criterion.Address)
	check := rig.check("alice", under.Address)
	last := rig.requirement("alice", comment)
	lone := rig.comment("alice", map[string]any{"body": "Nothing but a criterion."})
	loneCriterion := rig.criterion("alice", lone, "Only words.")
	names := map[string]string{
		rig.issue: "issue", lastID(comment): "comment", lastID(first.Address): "first", lastID(criterion.Address): "criterion",
		lastID(under.Address): "under", lastID(check.Address): "check", lastID(last.Address): "last",
		lastID(lone): "lone", lastID(loneCriterion.Address): "lone criterion",
	}
	with := rig.conversationNodes("bob", true)
	if got, want := criterionShape(with, names), []string{
		"comment under issue with 3", "first under comment with 0", "criterion under comment with 1", "under under criterion with 1",
		"check under under with 0", "last under comment with 0", "lone under issue with 1", "lone criterion under lone with 0",
	}; !slices.Equal(got, want) {
		t.Errorf("with include=criteria the read lists %q, want %q", got, want)
	}
	if line := listedNode(t, with, graphstore.KindRequirement, lastID(under.Address)).Parent.FirstLine; line != "A reload keeps the order." {
		t.Errorf("with include=criteria the requirement's parent reads %q, want the criterion's words", line)
	}
	without := rig.conversationNodes("bob", false)
	if got, want := criterionShape(without, names), []string{
		"comment under issue with 3", "first under comment with 0", "under under comment with 1", "check under under with 0", "last under comment with 0",
	}; !slices.Equal(got, want) {
		t.Errorf("without include=criteria the read lists %q, want %q", got, want)
	}
	if line := listedNode(t, without, graphstore.KindRequirement, lastID(under.Address)).Parent.FirstLine; line != "Every write keeps its order." {
		t.Errorf("without include=criteria the requirement's parent reads %q, want the comment's words", line)
	}
}

// An issue that holds no criterion reads its first page byte for byte the same with include=criteria
// and without it, the page's cursor included; include=criteria goes with view=conversation alone. Once
// the issue holds a criterion whose requirements stand across the end of the first page, a cursor
// read in one form is refused in the other, and the pages of each form, read to the last, list
// every node once under its parent: the criterion's requirements under the criterion with
// include=criteria, and without it under the criterion's own parent, with no criterion listed.
func TestAnIssueWithNoCriterionReadsTheSameWithAndWithoutCriteria(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	source := rig.source()
	underSource := graphstore.KindComment + " " + lastID(source)
	parents := map[string]string{lastID(source): graphstore.KindIssue + " " + rig.issue}
	for batch := range 3 {
		ops := make([]map[string]any, 70)
		for index := range ops {
			ops[index] = map[string]any{"op": "create", "kind": "requirement", "text": "Write " + strconv.Itoa(batch*70+index) + " keeps its order.", "under": source}
		}
		for _, written := range rig.write("write 70 requirements", nodeOperationsAgent, ops...) {
			parents[lastID(written.Address)] = underSource
		}
	}
	rejected := rig.write("alice rejects one", "alice", nodeOp("delete", rig.requirement(nodeOperationsAgent, source)))[0]
	reply := rig.comment("alice", map[string]any{"body": "A reply.", "reply_to": lastID(source)})
	parents[lastID(rejected.Address)], parents[lastID(reply)] = underSource, underSource
	for _, login := range []string{"alice", "bob"} {
		without, with := rig.conversationRead(login, false).Body.String(), rig.conversationRead(login, true).Body.String()
		if !strings.Contains(with, `"may_write_criteria":`) || strings.Contains(without, `"may_write_criteria":`) {
			t.Errorf("%s reads may_write_criteria %t with include=criteria and %t without it, want it only with it", login,
				strings.Contains(with, `"may_write_criteria":`), strings.Contains(without, `"may_write_criteria":`))
		}
		with = strings.NewReplacer(`,"may_write_criteria":true`, "", `,"may_write_criteria":false`, "").Replace(with)
		if with != without {
			t.Errorf("%s reads the issue with no criterion differently with include=criteria:\n%s\nwithout it:\n%s", login, with, without)
		}
	}
	for _, target := range []string{"/tree?include=criteria", "/tree?view=plan&include=criteria", "/tree?view=conversation&include=everything"} {
		rig.refused("GET "+target, apitest.DispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/issues/"+rig.issue+target, nil, "bob"),
			http.StatusBadRequest, "INVALID_QUERY")
	}
	read := func(cursor *string, criteria bool) *httptest.ResponseRecorder {
		t.Helper()
		target := "/api/v2/issues/" + rig.issue + "/tree?view=conversation"
		if cursor != nil {
			target += "&cursor=" + url.QueryEscape(*cursor)
		}
		if criteria {
			target += "&include=criteria"
		}
		return apitest.DispatchRequest(t, rig.handler, http.MethodGet, target, nil, "bob")
	}
	page := func(cursor *string, criteria bool) displaymodel.IssueTreeRead {
		t.Helper()
		return apitest.DecodeBody[displaymodel.IssueTreeRead](t, apitest.WantStatus(t, "read a page of the conversation", read(cursor, criteria), http.StatusOK))
	}
	first := page(nil, false).Nodes
	if len(first) != 200 {
		t.Fatalf("the first page lists %d nodes, want 200", len(first))
	}
	if anchor := first[196]; anchor.Kind != graphstore.KindRequirement || anchor.Parent == nil || anchor.Parent.ID != lastID(source) {
		t.Fatalf("the first page's 197th node is the %s %s under %+v, want a requirement under the source", anchor.Kind, anchor.ID, anchor.Parent)
	}
	criterion := rig.create("alice writes a criterion after the 197th node", "alice", map[string]any{
		"kind": graphstore.KindCriterion, "text": "Writes keep their order.", "under": source, "after": "dispatch://requirement/" + first[196].ID,
	})
	ops := make([]map[string]any, 4)
	for index := range ops {
		ops[index] = map[string]any{"op": "create", "kind": "requirement", "text": "Reload " + strconv.Itoa(index) + " keeps the order.", "under": criterion.Address}
	}
	lifted := map[string]bool{}
	for _, written := range rig.write("alice writes 4 requirements under the criterion", "alice", ops...) {
		lifted[lastID(written.Address)] = true
	}
	withCursor, withoutCursor := page(nil, true).Cursor, page(nil, false).Cursor
	if withCursor == nil || withoutCursor == nil {
		t.Fatalf("the first pages hold the cursors %v with include=criteria and %v without it, want both", withCursor, withoutCursor)
	}
	rig.refused("a cursor read with include=criteria, sent without it", read(withCursor, false), http.StatusBadRequest, "INVALID_QUERY")
	rig.refused("a cursor read without include=criteria, sent with it", read(withoutCursor, true), http.StatusBadRequest, "INVALID_QUERY")
	for _, criteria := range []bool{true, false} {
		want, above := maps.Clone(parents), underSource
		if criteria {
			want[lastID(criterion.Address)], above = underSource, graphstore.KindCriterion+" "+lastID(criterion.Address)
		}
		for id := range lifted {
			want[id] = above
		}
		got, liftedOn := map[string]string{}, [3]int{}
		var cursor *string
		for number := 0; ; number++ {
			if number == 3 {
				t.Fatalf("include=criteria %t: the read runs past 3 pages", criteria)
			}
			listed := page(cursor, criteria)
			for _, node := range listed.Nodes {
				if _, twice := got[node.ID]; twice {
					t.Errorf("include=criteria %t: the %s %s is listed twice", criteria, node.Kind, node.ID)
				}
				got[node.ID] = "no parent"
				if node.Parent != nil {
					got[node.ID] = node.Parent.Kind + " " + node.Parent.ID
				}
				if lifted[node.ID] {
					liftedOn[number]++
				}
			}
			if cursor = listed.Cursor; cursor == nil {
				break
			}
		}
		var wrong []string
		for id, parent := range want {
			if held, ok := got[id]; !ok {
				wrong = append(wrong, id+" is not listed, want it under "+parent)
			} else if held != parent {
				wrong = append(wrong, id+" is listed under "+held+", want "+parent)
			}
		}
		for id, held := range got {
			if _, ok := want[id]; !ok {
				wrong = append(wrong, id+" is listed under "+held+", want it not listed")
			}
		}
		if slices.Sort(wrong); len(wrong) > 0 {
			t.Errorf("include=criteria %t: the pages list %d nodes, want %d:\n%s", criteria, len(got), len(want), strings.Join(wrong, "\n"))
		}
		if split := map[bool][3]int{true: {2, 2}, false: {3, 1}}[criteria]; liftedOn != split {
			t.Errorf("include=criteria %t: the pages list %v of the criterion's requirements, want %v, as the criterion stands right after the first page's 197th node",
				criteria, liftedOn, split)
		}
	}
}

// A criterion is edited, moved, settled, deleted and restored as a requirement is: an agent's
// proposal waits for a person's settle, an agent deletes no criterion a person wrote, a delete
// leaves what stands under the criterion in place, and a requirement under a criterion that is
// gone comes back only once the criterion does.
func TestACriterionIsEditedMovedDeletedAndRestoredAsARequirementIs(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	comment := rig.comment("alice", map[string]any{"body": "Every write keeps its order."})
	elsewhere := rig.comment("alice", map[string]any{"body": "Reloads too."})
	proposal := rig.criterion(nodeOperationsAgent, comment, "A reload keeps the order.")
	settled := rig.write("alice settles the agent's criterion", "alice", nodeOp("settle", proposal))[0]
	if settled.State != graphstore.StateSettled {
		t.Fatalf("the settled criterion is %s", settled.State)
	}
	rig.refused("the agent deletes the criterion alice settled", rig.send(nodeOperationsAgent, nodeOp("delete", settled)),
		http.StatusForbidden, "DELETE_NOT_PERMITTED")
	edited := rig.write("alice rewords it", "alice", nodeOp("text", settled, "text", "A reload keeps every order."))[0]
	moved := rig.write("alice moves it", "alice", map[string]any{"op": "move", "node": edited.Address, "under": elsewhere, "revision": edited.Revision})[0]
	requirement := rig.requirement("alice", moved.Address)
	gone := rig.write("alice deletes the criterion", "alice", nodeOp("delete", moved))[0]
	if gone.State != graphstore.StateGone {
		t.Fatalf("the deleted criterion is %s", gone.State)
	}
	node := listedNode(t, rig.conversationNodes("bob", true), graphstore.KindCriterion, lastID(gone.Address))
	if node.State != "rejected" || node.Text != "A reload keeps every order." || node.Parent == nil || node.Parent.ID != lastID(elsewhere) || node.ChildCount != 1 {
		t.Errorf("the deleted criterion reads %s %q under %+v with %d children, want rejected, its new words, under the other comment, with its requirement",
			node.State, node.Text, node.Parent, node.ChildCount)
	}
	if parent := listedNode(t, rig.conversationNodes("bob", false), graphstore.KindRequirement, lastID(requirement.Address)).Parent; parent == nil || parent.ID != lastID(elsewhere) {
		t.Errorf("without include=criteria the requirement stands under %+v, want the other comment", parent)
	}
	withdrawn := rig.write("alice withdraws her requirement", "alice", nodeOp("delete", requirement))[0]
	rig.refused("alice restores the requirement under the gone criterion", rig.send("alice", nodeOp("restore", withdrawn)),
		http.StatusBadRequest, "NODE_NEEDS_SOURCE")
	restored := rig.write("alice restores the criterion and then the requirement", "alice", nodeOp("restore", gone), nodeOp("restore", withdrawn))
	if restored[0].State != graphstore.StateSettled || restored[1].State != graphstore.StateSettled {
		t.Errorf("the restores leave %s and %s, want both settled as before", restored[0].State, restored[1].State)
	}
}

// A criterion stands under no post that only some readers of its issue see: a create and a move
// under a comment only its author reads, and a restore under a comment only its author reads now
// or a move to another place under it, are each 400 NODE_NEEDS_SOURCE, and each stores no
// criterion row or tuple, publishes no node.changed and leaves the moved criterion under its post.
func TestACriterionIsNotCreatedMovedOrRestoredUnderAPostOnlyItsAuthorSees(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	private := "dispatch://" + rig.issue + "/comment/" +
		testserver.SeedAuthorOnlyComment(t, rig.database, rig.issue, model.Actor{Kind: "user", ID: "alice"}, "A remark alice keeps for herself.")
	public := rig.comment("alice", map[string]any{"body": "Every write keeps its order."})
	hidden := rig.comment("alice", map[string]any{"body": "Reloads keep it too."})
	standing := rig.criterion("alice", public, "Writes keep their order.")
	gone := rig.write("alice deletes her criterion under the second comment", "alice",
		nodeOp("delete", rig.criterion("alice", hidden, "A reload keeps the order.")))[0]
	rig.criterion("alice", hidden, "A reload reads the same.")
	last := rig.criterion("alice", hidden, "A reload reads it fast.")
	apitest.SeedExec(t, rig.database, "keep the second comment for alice alone",
		`update graph_nodes set visibility = $2 where kind = 'comment' and id = $1`, lastID(hidden), graphstore.VisibilityAuthor)
	if kept := apitest.CountRows(t, rig.database, `select count(*) from graph_nodes where kind = 'comment' and id = $1 and visibility = $2`,
		lastID(hidden), graphstore.VisibilityAuthor); kept != 1 {
		t.Fatalf("%d graph rows keep the second comment for alice alone, want 1", kept)
	}
	stored := func() [3]int64 {
		t.Helper()
		return [3]int64{
			apitest.CountRows(t, rig.database, `select count(*) from graph_nodes where kind = 'criterion'`),
			apitest.CountRows(t, rig.database, `select count(*) from graph_nodes where kind = 'criterion' and state = $1`, graphstore.StateGone),
			apitest.CountRows(t, rig.database, `select count(*) from graph_tuples where from_kind = 'criterion'`),
		}
	}
	before, events := stored(), len(nodeChangedEvents(t, rig.database, rig.issue))
	rig.refused("alice writes a criterion under her own comment", rig.send("alice",
		map[string]any{"op": "create", "kind": "criterion", "text": "A rule.", "under": private}), http.StatusBadRequest, "NODE_NEEDS_SOURCE")
	rig.refused("alice moves her criterion under her own comment", rig.send("alice",
		map[string]any{"op": "move", "node": standing.Address, "under": private, "revision": standing.Revision}), http.StatusBadRequest, "NODE_NEEDS_SOURCE")
	rig.refused("alice restores her criterion under the comment she alone reads now", rig.send("alice", nodeOp("restore", gone)),
		http.StatusBadRequest, "NODE_NEEDS_SOURCE")
	rig.refused("alice moves her last criterion first under the comment she alone reads now", rig.send("alice",
		map[string]any{"op": "move", "node": last.Address, "under": hidden, "after": hidden, "revision": last.Revision}), http.StatusBadRequest, "NODE_NEEDS_SOURCE")
	if after := stored(); after != before {
		t.Errorf("the refused writes leave %v criteria, gone criteria and criterion tuples, want %v", after, before)
	}
	if after := len(nodeChangedEvents(t, rig.database, rig.issue)); after != events {
		t.Errorf("the refused writes publish %d node.changed events, want none", after-events)
	}
	if parent := listedNode(t, rig.conversationNodes("alice", true), graphstore.KindCriterion, lastID(standing.Address)).Parent; parent == nil || parent.ID != lastID(public) {
		t.Errorf("after the refused move the criterion stands under %+v, want the public comment", parent)
	}
}

// The issue read's conversation_nodes counts a criterion only where its include= names criteria
// beside conversation_nodes, as the conversation read lists one only with include=criteria: an
// issue whose only spec node is a criterion reads false on GET /api/v1/issues/{key} and on GET
// /api/v2/issues/{key} with include=conversation_nodes, and true with
// include=conversation_nodes,criteria. There a criterion a person rejected still counts, and a
// criterion its own writer withdrew does not.
func TestTheIssueReadCountsACriterionOnlyWhereItsIncludeNamesCriteria(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	holds := func(when string, without, with bool) {
		t.Helper()
		for _, read := range conversationNodesReads(rig.issue, without, with) {
			response := apitest.WantStatus(t, "read "+read.target, apitest.DispatchRequest(t, rig.handler, http.MethodGet, read.target, nil, "bob"), http.StatusOK)
			if wanted, _ := json.Marshal(read.want); string(apitest.DecodeBody[map[string]json.RawMessage](t, response)["conversation_nodes"]) != string(wanted) {
				t.Fatalf("%s, GET %s answers conversation_nodes %s, want %s", when, read.target, response.Body.String(), wanted)
			}
		}
	}
	comment := rig.comment("alice", map[string]any{"body": "Every write keeps its order."})
	holds("with only a comment", false, false)
	own := rig.criterion("alice", comment, "Writes keep their order.")
	holds("with a criterion alone", false, true)
	if withdrawn := rig.write("alice withdraws her criterion", "alice", nodeOp("delete", own))[0]; withdrawn.State != graphstore.StateGone {
		t.Fatalf("the withdrawn criterion is %s, want gone", withdrawn.State)
	}
	holds("after alice withdraws her criterion", false, false)
	proposal := rig.criterion(nodeOperationsAgent, comment, "A reload keeps the order.")
	holds("after an agent proposes a criterion", false, true)
	if rejected := rig.write("alice rejects the proposal", "alice", nodeOp("delete", proposal))[0]; rejected.State != graphstore.StateGone {
		t.Fatalf("the rejected criterion is %s, want gone", rejected.State)
	}
	holds("after alice rejects the agent's criterion", false, true)
}
