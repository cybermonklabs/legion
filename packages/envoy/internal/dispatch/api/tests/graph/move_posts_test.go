//go:build testhooks

package graph_test

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func moveOp(node, under string, extra ...any) map[string]any {
	body := map[string]any{"op": "move", "node": node, "under": under}
	for index := 0; index+1 < len(extra); index += 2 {
		body[extra[index].(string)] = extra[index+1]
	}
	return body
}

func eventRows(t *testing.T, rig treeOrderRig) int64 {
	t.Helper()
	return apitest.CountRows(t, rig.database, `select count(*) from events`)
}

func commentThreadColumns(t *testing.T, rig treeOrderRig, address string) [3]string {
	t.Helper()
	var reply, answers, ask *string
	if err := rig.database.Pool.QueryRow(context.Background(),
		`select reply_to::text, answers::text, ask_id::text from comments where id = $1::uuid`,
		address[strings.LastIndex(address, "/")+1:]).Scan(&reply, &answers, &ask); err != nil {
		t.Fatalf("read the thread columns of %s: %v", address, err)
	}
	read := func(value *string) string {
		if value == nil {
			return ""
		}
		return *value
	}
	return [3]string{read(reply), read(answers), read(ask)}
}

// An ask of an issue takes a new place in its conversation tree: under a requirement, under a
// comment, after a named node there, and back under the issue itself, where it stands as a root
// again. One part_of says where it stands, and each move appends one node.changed and no other event.
func TestAnAskMovesToAnotherPlaceOfItsTreeAndBackUnderTheIssue(t *testing.T) {
	t.Parallel()
	rig := newTreeOrderRig(t)
	issue := "dispatch://" + rig.issue
	source := rig.source()
	requirement := rig.rule(source, "")
	question := rig.ask(issue, "")
	above := rig.post("Above the question.", requirement, "")
	rig.wantOrder("the question stands as a root", issue, source, question)

	before, changedBefore := eventRows(t, rig), len(nodeChangedEvents(t, rig.database, rig.issue))
	rig.write("move the question under the requirement", "alice", moveOp(question, requirement))
	rig.wantOrder("the question moved under the requirement", requirement, above, question)
	rig.wantOrder("the roots the question left", issue, source)
	if placed := currentPartOf(t, rig.database, graphstore.KindAsk, addressedNode(question).ID); !slices.Equal(
		placed, []placedUnder{addressedNode(requirement)}) {
		t.Errorf("after the move the ask stands under %v, want %s", placed, requirement)
	}

	rig.write("move the question first under the requirement", "alice", moveOp(question, requirement, "after", requirement))
	rig.wantOrder("the question placed first", requirement, question, above)

	rig.write("move the question under the message", "alice", moveOp(question, strings.Replace(source, "/comment/", "/message/", 1)))
	rig.wantOrder("the question stands under the message", source, requirement, question)
	if placed := currentPartOf(t, rig.database, graphstore.KindAsk, addressedNode(question).ID); !slices.Equal(
		placed, []placedUnder{{Kind: graphstore.KindComment, ID: addressedNode(source).ID}}) {
		t.Errorf("moved to a message's address the ask stands under %v, want the comment %s", placed, source)
	}

	rig.write("move the question back under the issue", "alice", moveOp(question, issue))
	rig.wantOrder("the question is a root again", issue, source, question)
	rig.wantOrder("what stays under the requirement", requirement, above)
	if placed := currentPartOf(t, rig.database, graphstore.KindAsk, addressedNode(question).ID); !slices.Equal(
		placed, []placedUnder{{Kind: graphstore.KindIssue, ID: rig.issue}}) {
		t.Errorf("back under the issue the ask stands under %v, want the issue %s", placed, rig.issue)
	}
	rig.write("move the question first among the roots", "alice", moveOp(question, issue, "after", issue))
	rig.wantOrder("the question stands first", issue, question, source)
	if after, changed := eventRows(t, rig), len(nodeChangedEvents(t, rig.database, rig.issue)); after-before != 5 || changed-changedBefore != 5 {
		t.Errorf("the five moves appended %d events, %d of them node.changed, want five node.changed and nothing else", after-before, changed-changedBefore)
	}
	apitest.RequireTheCensusAgreesOver(t, rig.database, "over an ask moved in its tree")
}

// An ask or a comment written with no under, an approval request among them, stands among the
// issue's roots with no place of its own, and the conversation read lists it only while a
// requirement or a check stands beneath it. A move under the issue gives it that place, as a move
// under any other node does, so the read then lists it at the top of the tree, in the order the
// roots hold: where it stood when the move names no after or the root it already follows, else
// where after puts it.
func TestAPostWrittenWithNoUnderMovedUnderTheIssueIsListedAtTheTopOfTheTree(t *testing.T) {
	t.Parallel()
	rig := newTreeOrderRig(t)
	top := "dispatch://" + rig.issue
	var spec string
	if err := rig.database.Pool.QueryRow(context.Background(), `select id::text from artifacts where issue_key = $1 and is_primary`,
		rig.issue).Scan(&spec); err != nil {
		t.Fatalf("read the issue's spec: %v", err)
	}
	approval := "dispatch://" + rig.issue + "/ask/" + apitest.RequestApproval(t, rig.handler, spec).ID
	question, post := rig.ask("", ""), rig.post("A thought of its own.", "", "")
	placed := rig.post("A thought the tree places.", top, "")
	beneath := rig.ask("", "")
	read := func() (roots []string, parents map[string]string) {
		t.Helper()
		parents = map[string]string{}
		for _, node := range conversationOf(t, rig.handler, rig.issue, "alice") {
			if node.Parent == nil || node.Kind != graphstore.KindAsk && node.Kind != graphstore.KindComment {
				continue
			}
			address, parent := rig.addressOf(node.Kind, node.ID), "dispatch://"+node.Parent.ID
			if node.Parent.Kind != graphstore.KindIssue {
				parent = rig.addressOf(node.Parent.Kind, node.Parent.ID)
			}
			parents[address] = parent
			if parent == top {
				roots = append(roots, address)
			}
		}
		return roots, parents
	}
	if roots, _ := read(); !slices.Equal(roots, []string{placed}) {
		t.Fatalf("control: before any move the tree lists the roots %q, want only the post written under the issue, %s", roots, placed)
	}
	rig.write("move an ask written with no under under the placed post", "alice", moveOp(beneath, placed))
	if _, parents := read(); parents[beneath] != placed {
		t.Fatalf("control: after a move under the placed post the tree lists the ask under %q, want %s", parents[beneath], placed)
	}

	rig.write("move the post under the issue right after the question it already follows", "alice", moveOp(post, top, "after", question))
	rig.write("move the approval request under the issue", "alice", moveOp(approval, top))
	rig.write("move the question first under the issue", "alice", moveOp(question, top, "after", top))
	want := []string{question, approval, post, placed}
	roots, parents := read()
	for _, moved := range []string{question, approval, post} {
		if parents[moved] != top {
			t.Errorf("after its move under the issue the tree lists %s under %q, want %s", moved, parents[moved], top)
		}
		if stands := currentPartOf(t, rig.database, addressedNode(moved).Kind, addressedNode(moved).ID); !slices.Equal(
			stands, []placedUnder{{Kind: graphstore.KindIssue, ID: rig.issue}}) {
			t.Errorf("after its move under the issue %s stands under %v, want the issue %s", moved, stands, rig.issue)
		}
	}
	if !slices.Equal(roots, want) {
		t.Errorf("the tree lists the roots\n%s\nwant\n%s", strings.Join(roots, "\n"), strings.Join(want, "\n"))
	}
	rig.wantOrder("the roots the moves leave", top, want...)
	apitest.RequireTheCensusAgreesOver(t, rig.database, "over posts written with no under and moved under the issue")
}

// A root comment takes a new place by the same op, by any writer the route admits. Its replies
// stand under it wherever it goes, and the move writes nothing to the columns that hold its
// thread. A root written with no under stands among the roots with no place of its own, so a
// move there without after keeps where it stands and writes its part_of.
func TestARootCommentMovesWithItsRepliesAndKeepsItsThread(t *testing.T) {
	t.Parallel()
	rig := newTreeOrderRig(t)
	issue := "dispatch://" + rig.issue
	question := rig.ask(issue, "")
	rig.answer(question)
	root := rig.post("A thought of its own.", "", "")
	reply := rig.comment("alice", map[string]any{"body": "And this follows it.", "reply_to": addressedNode(root).ID})
	thread := commentThreadColumns(t, rig, reply)
	later := rig.post("Written after it.", "", "")
	rig.write("move the root comment, written with no under, under the issue", "alice", moveOp(root, issue))
	if placed := currentPartOf(t, rig.database, graphstore.KindComment, addressedNode(root).ID); !slices.Equal(
		placed, []placedUnder{{Kind: graphstore.KindIssue, ID: rig.issue}}) {
		t.Errorf("a move of a root written with no under, under the issue without after, leaves it under %v, want the issue %s", placed, rig.issue)
	}
	if rows := partOfRows(t, rig.database, graphstore.KindComment, addressedNode(root).ID); rows != 1 {
		t.Errorf("a move of a root written with no under, under the issue without after, wrote %d part_of rows, want one", rows)
	}
	rig.wantOrder("the root stays where it stood", issue, question, root, later)

	requirement := rig.rule(rig.source(), "")
	other := createUnderIssue(t, rig.handler, "TREE", "Another tree")
	elsewhere := "dispatch://" + other + "/comment/" + postUnderComment(t, rig.handler, other, "alice", map[string]any{"body": "Elsewhere."})
	otherRequirement := rig.nodeOperationsRig.sendTo(other, "alice", map[string]any{
		"op": "create", "kind": "requirement", "text": "A rule elsewhere.", "under": elsewhere,
	})
	if otherRequirement.Code != http.StatusOK {
		t.Fatalf("a requirement of another issue: status=%d body=%s", otherRequirement.Code, otherRequirement.Body.String())
	}
	moved := rig.write("an agent moves alice's root comment under a requirement", nodeOperationsAgent, moveOp(root, requirement))
	if len(moved) != 1 || moved[0].Address != root || moved[0].State != graphstore.StateLive {
		t.Fatalf("the move answers %+v, want the comment %s, live", moved, root)
	}
	rig.wantOrder("the comment moved under the requirement", requirement, root)
	rig.wantOrder("its reply stands under it", root, reply)
	if got := commentThreadColumns(t, rig, reply); got != thread {
		t.Errorf("the move wrote the reply's thread columns as %v, want %v", got, thread)
	}
	if got := commentThreadColumns(t, rig, root); got != [3]string{"", "", ""} {
		t.Errorf("the move gave the root comment the thread columns %v, want none", got)
	}
	for _, under := range []struct{ name, under, code string }{
		{"a comment of another issue", elsewhere, "UNDER_INPUT"},
		{"a requirement of another issue", apitest.DecodeBody[nodeOperationsAnswer](t, otherRequirement).Nodes[0].Address, "UNDER_INPUT"},
		{"no address", "dispatch://nowhere", "UNDER_INPUT"},
		{"nothing", "", "NODE_OPERATION_INPUT"},
	} {
		rig.refused("move the comment under "+under.name, rig.send("alice", moveOp(root, under.under)), http.StatusBadRequest, under.code)
	}
	rig.wantOrder("after the refused moves the comment stays under the requirement", requirement, root)
	if got := commentThreadColumns(t, rig, root); got != [3]string{"", "", ""} {
		t.Errorf("the refused moves gave the root comment the thread columns %v, want none", got)
	}
}

// An answered ask carries its answer and the requirements that stand under it to its new place.
func TestAnAnsweredAskMovesWithItsAnswerAndRequirements(t *testing.T) {
	t.Parallel()
	rig := newTreeOrderRig(t)
	issue := "dispatch://" + rig.issue
	question := rig.ask(issue, "")
	rig.answer(question)
	answer := rig.post("Yes, because the reader sees it.", question, "")
	requirement := rig.rule(question, "")
	elsewhere := rig.post("Another thought.", "", "")

	rig.write("move the answered question under another comment", "alice", moveOp(question, elsewhere))
	rig.wantOrder("the question stands under the comment", elsewhere, question)
	rig.wantOrder("its answer and requirement came with it", question, answer, requirement)
	var state string
	if err := rig.database.Pool.QueryRow(context.Background(), `select state from asks where id = $1::uuid`,
		addressedNode(question).ID).Scan(&state); err != nil {
		t.Fatalf("read the state of the moved ask: %v", err)
	}
	if state != "answered" {
		t.Errorf("the moved ask is %s, want answered", state)
	}
}

// A move takes a post the tree places. A reply, a comment that is gone, an ask that stands on a
// document's text, a post of another issue and an address of no post are each refused, and the
// post stays where it stood.
func TestAMoveOfAPostTheTreeDoesNotPlaceIsRefused(t *testing.T) {
	t.Parallel()
	rig := newTreeOrderRig(t)
	issue := "dispatch://" + rig.issue
	question := rig.ask(issue, "")
	rig.answer(question)
	root := rig.post("A thought of its own.", "", "")
	reply := rig.comment("alice", map[string]any{"body": "And this follows it.", "reply_to": addressedNode(root).ID})
	gone := rig.post("Taken back.", "", "")
	apitest.WantStatus(t, "delete the comment", apitest.DispatchRequest(t, rig.handler, http.MethodDelete,
		"/api/v1/comments/"+addressedNode(gone).ID, nil, "alice"), http.StatusOK)
	anchored := rig.item("ask", "/api/v1/issues/"+rig.issue+"/asks", map[string]any{
		"question": "What does this line mean?", "anchor": map[string]any{"artifact": "spec", "quote": "quick brown fox"},
	}, nodeOperationsAgent)
	other := createUnderIssue(t, rig.handler, "TREE", "Another tree")
	elsewhere := postUnderComment(t, rig.handler, other, "alice", map[string]any{"body": "Elsewhere."})

	for _, refused := range []struct{ name, node, code string }{
		{"a reply", reply, "NODE_OPERATION_INPUT"},
		{"a comment that is gone", gone, "NODE_GONE"},
		{"an ask on a document's text", "dispatch://" + rig.issue + "/ask/" + anchored, "NODE_OPERATION_INPUT"},
		{"a comment of another issue", "dispatch://" + other + "/comment/" + elsewhere, "NODE_OPERATION_INPUT"},
		{"a comment of another issue named as this one's", "dispatch://" + rig.issue + "/comment/" + elsewhere, "NOT_FOUND"},
		{"an address of no comment", "dispatch://" + rig.issue + "/comment/" + uuid.NewString(), "NOT_FOUND"},
	} {
		rig.refused("move "+refused.name, rig.send("alice", moveOp(refused.node, question)), map[string]int{
			"NODE_OPERATION_INPUT": http.StatusBadRequest, "NOT_FOUND": http.StatusNotFound, "NODE_GONE": http.StatusConflict,
		}[refused.code], refused.code)
	}
	rig.wantOrder("the posts stay where they stood", issue, question, root, gone, "dispatch://"+rig.issue+"/ask/"+anchored)
	if got := commentThreadColumns(t, rig, reply); got[0] != addressedNode(root).ID {
		t.Errorf("the refused move left the reply's thread columns %v", got)
	}
}

// A post cannot stand under itself or under anything beneath it, its own replies included.
func TestAMoveOfAnAskUnderItsOwnTreeIsRefused(t *testing.T) {
	t.Parallel()
	rig := newTreeOrderRig(t)
	issue := "dispatch://" + rig.issue
	question := rig.ask(issue, "")
	rig.answer(question)
	answer := rig.post("Yes.", question, "")
	beneath := rig.rule(question, "")
	for _, under := range []struct{ name, under string }{
		{"itself", question},
		{"a requirement under it", beneath},
		{"a reply to it", answer},
	} {
		rig.refused("move the question under "+under.name, rig.send("alice", moveOp(question, under.under)),
			http.StatusConflict, "NODE_UNDER_ITSELF")
	}
	rig.wantOrder("the question stays a root", issue, question)
}

// A move of a post takes the post's revision, as every other op does.
func TestAMoveOfAnAskWithARevisionThatIsNotItsCurrentOneIsRefused(t *testing.T) {
	t.Parallel()
	rig := newTreeOrderRig(t)
	issue := "dispatch://" + rig.issue
	question := rig.ask(issue, "")
	root := rig.post("A thought of its own.", "", "")
	rig.refused("move the question with an old revision",
		rig.send("alice", moveOp(question, root, "revision", "0")), http.StatusConflict, "NODE_CHANGED")
	moved := rig.write("move the question under the comment", "alice", moveOp(question, root))
	if len(moved) != 1 || moved[0].Address != question {
		t.Fatalf("the move answers %+v, want the ask %s", moved, question)
	}
	rig.write("move it back with the revision it answered", "alice",
		moveOp(question, issue, "revision", moved[0].Revision))
	rig.wantOrder("the question is a root again, after every root", issue, root, question)
}

func TestALinkToAFollowerChangesTheRevisionOfAQuestionAndNotOfAComment(t *testing.T) {
	t.Parallel()
	rig := newTreeOrderRig(t)
	issue := "dispatch://" + rig.issue
	question := rig.ask(issue, "")
	comment := rig.post("A thought of its own.", "", "")
	above := rig.post("The thought above.", "", "")
	questionMoved := rig.write("move the question", "alice", moveOp(question, above))
	commentMoved := rig.write("move the comment", "alice", moveOp(comment, above))
	for _, followed := range []string{question, comment} {
		apitest.SeedExec(t, rig.database, "link "+followed+" to its follower", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ($1, $2, $3, $4, 'session-follower', now(), '{"kind":"user","id":"alice"}', 0)`,
			addressedNode(followed).Kind, addressedNode(followed).ID, graphstore.TupleFollowedBy, graphstore.KindSession)
	}
	rig.write("move the comment back with the revision from before the link", "alice",
		moveOp(comment, issue, "revision", commentMoved[0].Revision))
	rig.refused("move the comment again with the revision that its move back replaced",
		rig.send("alice", moveOp(comment, above, "revision", commentMoved[0].Revision)), http.StatusConflict, "NODE_CHANGED")
	rig.refused("move the question back with the revision from before the link",
		rig.send("alice", moveOp(question, issue, "revision", questionMoved[0].Revision)), http.StatusConflict, "NODE_CHANGED")
}

// Only a move takes an ask or a comment: the ops that write a requirement's or a check's words or
// state name no post, and a move of a post that names what only a requirement or a check holds is
// refused rather than taken without it.
func TestAnOpOtherThanMoveRefusesAnAskOrACommentAddress(t *testing.T) {
	t.Parallel()
	rig := newTreeOrderRig(t)
	issue := "dispatch://" + rig.issue
	question := rig.ask(issue, "")
	root := rig.post("A thought of its own.", "", "")
	for _, op := range []string{"text", "set", "settle", "unsettle", "delete", "restore"} {
		for _, node := range []string{question, root} {
			body := map[string]any{"op": op, "node": node}
			switch op {
			case "text":
				body["text"] = "A rule."
			case "set":
				body["fields"] = map[string]string{"when": "after_merge"}
			}
			rig.refused(op+" of a post", rig.send("alice", body), http.StatusBadRequest, "NODE_OPERATION_INPUT")
		}
	}
	for _, with := range []struct {
		member string
		value  any
	}{
		{"text", "A rule."},
		{"serves", []string{question}},
		{"fields", map[string]string{"when": "after_merge"}},
		{"informed_by", []string{question}},
	} {
		rig.refused("a move of a post naming "+with.member, rig.send("alice", moveOp(root, question, with.member, with.value)),
			http.StatusBadRequest, "NODE_OPERATION_INPUT")
	}
	rig.wantOrder("the refused moves leave the posts where they stood", issue, question, root)
}

// A root comment moves under an ask and under another comment: the move writes one part_of, which
// is where the tree draws it, and none of the columns that make a reply, so the comment keeps its
// own thread, wakes nobody, and moves out again. A chain that mixes a reply with a place is still
// a chain, so a move under a node beneath the comment is refused. A parent that is deleted after
// the move leaves the comment where the reader can still read it.
func TestARootCommentMovesUnderAnAskOrACommentAsAPlaceAndNotAsAReply(t *testing.T) {
	t.Parallel()
	rig := newTreeOrderRig(t)
	issue := "dispatch://" + rig.issue
	question := rig.ask(issue, "")
	rig.answer(question)
	root := rig.post("A thought of its own.", "", "")
	reply := rig.comment("alice", map[string]any{"body": "And this follows it.", "reply_to": addressedNode(root).ID})
	beside := rig.post("Beside it.", "", "")
	thread := commentThreadColumns(t, rig, root)

	rig.write("move the root comment under the question", "alice", moveOp(root, question))
	rig.wantOrder("the tree draws it under the question", question, root)
	rig.wantOrder("its reply still stands under it", root, reply)
	if got := commentThreadColumns(t, rig, root); got != thread || got != [3]string{"", "", ""} {
		t.Errorf("the move gave the comment the thread columns %v, want none", got)
	}
	if placed := currentPartOf(t, rig.database, graphstore.KindComment, addressedNode(root).ID); !slices.Equal(
		placed, []placedUnder{addressedNode(question)}) {
		t.Errorf("under the question the comment stands under %v, want %s", placed, question)
	}

	rig.write("move the root comment under the comment beside it", "alice", moveOp(root, beside))
	rig.wantOrder("the tree draws it under that comment", beside, root)
	if got := commentThreadColumns(t, rig, root); got != [3]string{"", "", ""} {
		t.Errorf("under a comment the move gave it the thread columns %v, want none", got)
	}

	rig.refused("move the comment under its own reply", rig.send("alice", moveOp(root, reply)),
		http.StatusConflict, "NODE_UNDER_ITSELF")

	apitest.WantStatus(t, "alice deletes the comment it now stands under", apitest.DispatchRequest(t, rig.handler, http.MethodDelete,
		"/api/v2/comments/"+beside[strings.LastIndex(beside, "/")+1:], nil, "alice"), http.StatusOK)
	rig.wantOrder("the deleted comment keeps the one that stands under it", beside, root)
	rig.wantOrder("and its own reply is still there", root, reply)

	rig.write("move the root comment back under the issue", "alice", moveOp(root, issue))
	rig.wantOrder("it is a root again", issue, question, beside, root)
}

// A move takes only an ask or a comment that every reader of the issue reads, and refuses any other
// as it refuses an address of no comment, before it says what else keeps the comment where it
// stands: bob learns nothing of a comment alice keeps for herself, whether it is a reply or deleted.
// Her comments are seeded: no route writes a comment reserved for its author.
func TestAMoveOfACommentNotEveryReaderReadsIsRefusedAsOneThatDoesNotExist(t *testing.T) {
	t.Parallel()
	rig := newTreeOrderRig(t)
	issue := "dispatch://" + rig.issue
	root := addressedNode(rig.post("A thought of its own.", "", "")).ID
	kept := func(change string) string {
		t.Helper()
		id := testserver.SeedAuthorOnlyComment(t, rig.database, rig.issue, model.Actor{Kind: "user", ID: "alice"}, "A remark alice keeps for herself.")
		if change != "" {
			apitest.SeedExec(t, rig.database, "change alice's own comment", `update comments set `+change+` where id = $1::uuid`, id)
		}
		return "dispatch://" + rig.issue + "/comment/" + id
	}
	var first string
	for _, row := range []struct{ name, node string }{
		{"a comment that does not exist", "dispatch://" + rig.issue + "/comment/" + uuid.NewString()},
		{"alice's own comment", kept("")},
		{"alice's own reply", kept(`reply_to = '` + root + `'::uuid`)},
		{"alice's own deleted comment", kept(`deleted_at = now()`)},
	} {
		response := rig.send("bob", moveOp(row.node, issue))
		said := strconv.Itoa(response.Code) + " " + strings.ReplaceAll(response.Body.String(), row.node, "<node>")
		switch {
		case response.Code != http.StatusNotFound:
			t.Errorf("bob moves %s: %s, want 404 NOT_FOUND", row.name, said)
		case first == "":
			first = said
		case said != first:
			t.Errorf("bob moves %s: %s, unlike %s", row.name, said, first)
		}
	}
}

// A move that names the place where the node stands already changes nothing and appends no event: a
// question, a post or a requirement put right after the node it follows, or first where it is first.
// So an agent's move of an accepted requirement to its own place leaves it accepted. A move one
// place on does change it.
func TestAMoveToWhereANodeStandsChangesNothing(t *testing.T) {
	t.Parallel()
	rig := newTreeOrderRig(t)
	top := "dispatch://" + rig.issue
	question, first, last := rig.ask(top, ""), rig.post("The first post.", top, ""), rig.post("The last post.", top, "")
	rig.answer(question)
	rules := []string{rig.rule(question, ""), rig.rule(question, ""), rig.rule(question, "")}
	for _, address := range rules {
		if node := rig.held(address); node.State != graphstore.StateSettled {
			rig.write("accept "+address, "alice", nodeOp("settle", node))
		}
	}
	roots, below := rig.order(top), rig.order(question)
	if !slices.Contains(roots, question) || !slices.Equal(below, rules) {
		t.Fatalf("control: the roots are %q and the nodes under the question %q", roots, below)
	}
	follows := func(address string) string {
		if at := slices.Index(roots, address); at > 0 {
			return roots[at-1]
		}
		return top
	}
	for _, tc := range []struct{ name, login, node, under, after string }{
		{"a question after the root it follows", "alice", question, top, follows(question)},
		{"a post after the root it follows", "alice", first, top, follows(first)},
		{"the last post after the root it follows", nodeOperationsAgent, last, top, follows(last)},
		{"the first root first", "alice", roots[0], top, top},
		{"a person's accepted requirement after the one it follows", "alice", rules[1], question, rules[0]},
		{"an agent's move of an accepted requirement after the one it follows", nodeOperationsAgent, rules[1], question, rules[0]},
		{"an agent's move of the last accepted requirement", nodeOperationsAgent, rules[2], question, rules[1]},
		{"an agent's move of the first accepted requirement", nodeOperationsAgent, rules[0], question, question},
	} {
		events, tuples := eventRows(t, rig), apitest.CountRows(t, rig.database, `select count(*) from graph_tuples`)
		moved := rig.write(tc.name, tc.login, moveOp(tc.node, tc.under, "after", tc.after))[0]
		if slices.Contains(rules, tc.node) && moved.State != graphstore.StateSettled {
			t.Errorf("%s left it %s, want it accepted as it was", tc.name, moved.State)
		}
		if got := eventRows(t, rig) - events; got != 0 {
			t.Errorf("%s appended %d events, want none", tc.name, got)
		}
		if got := apitest.CountRows(t, rig.database, `select count(*) from graph_tuples`) - tuples; got != 0 {
			t.Errorf("%s wrote %d tuples, want none", tc.name, got)
		}
	}
	rig.wantOrder("after the moves in place", top, roots...)
	rig.wantOrder("after the moves in place", question, below...)

	events := eventRows(t, rig)
	moved := rig.write("an agent moves the first requirement after the second", nodeOperationsAgent, moveOp(rules[0], question, "after", rules[1]))[0]
	if got := eventRows(t, rig) - events; got != 1 || moved.State != graphstore.StateProposed {
		t.Errorf("control: an agent's move of an accepted requirement one place on appended %d events and left it %s, want one event and it proposed", got, moved.State)
	}
	rig.wantOrder("after a move one place on", question, rules[1], rules[0], rules[2])
	rig.refused("a move after a node of another parent", rig.send("alice", moveOp(rules[1], question, "after", first)), http.StatusBadRequest, "UNDER_INPUT")
}

// If this test fails because it is brittle, delete it.
func TestAWriteOfSeveralMovesNamesOnlyTheNodesItLeavesElsewhere(t *testing.T) {
	t.Parallel()
	rig := newTreeOrderRig(t)
	top := "dispatch://" + rig.issue
	question, other := rig.ask(top, ""), rig.post("Another post.", top, "")
	rig.answer(question)
	rules := []string{rig.rule(question, ""), rig.rule(question, ""), rig.rule(question, ""), rig.rule(question, "")}
	for _, address := range rules {
		if node := rig.held(address); node.State != graphstore.StateSettled {
			rig.write("accept "+address, "alice", nodeOp("settle", node))
		}
	}
	a, b, c, d := rules[0], rules[1], rules[2], rules[3]
	after := func(node, sibling string) map[string]any { return moveOp(node, question, "after", sibling) }
	roots := rig.order(top)
	for _, tc := range []struct {
		name  string
		ops   []map[string]any
		order []string
		moved []string
	}{
		{"one away and back", []map[string]any{after(b, c), after(b, a)}, []string{a, b, c, d}, nil},
		{"one under another post and back", []map[string]any{moveOp(b, other), after(b, a)}, []string{a, b, c, d}, nil},
		{"each past the last in turn", []map[string]any{after(a, d), after(b, a), after(c, b), after(d, c)}, []string{a, b, c, d}, nil},
		{"one away and back, and one that stays away", []map[string]any{after(b, c), after(b, a), after(c, d)}, []string{a, b, d, c}, []string{c}},
		{"three together past the fourth", []map[string]any{after(a, c), after(b, a), after(d, b)}, []string{c, a, b, d}, []string{a, b, d}},
	} {
		before := len(nodeChangedEvents(t, rig.database, rig.issue))
		rig.write(tc.name, "alice", tc.ops...)
		rig.wantOrder(tc.name, question, tc.order...)
		var named []string
		for _, event := range nodeChangedEvents(t, rig.database, rig.issue)[before:] {
			for _, node := range event.payload.Nodes {
				named = append(named, node.Address)
			}
		}
		slices.Sort(named)
		slices.Sort(tc.moved)
		if !slices.Equal(named, tc.moved) {
			t.Errorf("%s: the event names %q as changed, want %q", tc.name, named, tc.moved)
		}
	}

	events := eventRows(t, rig)
	rig.write("a root under another root and back", "alice", moveOp(other, question), moveOp(other, top, "after", question))
	rig.wantOrder("a root under another root and back", top, roots...)
	if got := eventRows(t, rig) - events; got != 0 {
		t.Errorf("a root moved under another root and back appended %d events, want none", got)
	}
}
