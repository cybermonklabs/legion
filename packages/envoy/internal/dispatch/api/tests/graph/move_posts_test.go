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
// again. One part_of says where it stands, and the move appends no event.
func TestAnAskMovesToAnotherPlaceOfItsTreeAndBackUnderTheIssue(t *testing.T) {
	t.Parallel()
	rig := newTreeOrderRig(t)
	issue := "dispatch://" + rig.issue
	source := rig.source()
	requirement := rig.rule(source, "")
	question := rig.ask(issue, "")
	above := rig.post("Above the question.", requirement, "")
	rig.wantOrder("the question stands as a root", issue, source, question)

	before := eventRows(t, rig)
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
	if after := eventRows(t, rig); after != before {
		t.Errorf("the moves appended %d events, want none", after-before)
	}
	apitest.RequireTheCensusAgreesOver(t, rig.database, "over an ask moved in its tree")
}

// A root comment takes a new place by the same op, by any writer the route admits. Its replies
// stand under it wherever it goes, and the move writes nothing to the columns that hold its
// thread. A root written with no under already stands under the issue, so a move there without after keeps it.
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
	if rows := partOfRows(t, rig.database, graphstore.KindComment, addressedNode(root).ID); rows != 0 {
		t.Errorf("a move of a root under the issue without after wrote %d part_of rows, want none", rows)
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
