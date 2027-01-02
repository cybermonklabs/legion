//go:build testhooks

package graph_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

type treeOrderRig struct {
	nodeOperationsRig
}

func newTreeOrderRig(t *testing.T) treeOrderRig {
	t.Helper()
	return treeOrderRig{newNodeOperationsRig(t)}
}

func (r treeOrderRig) source() string {
	r.t.Helper()
	return strings.Replace(r.nodeOperationsRig.source(), "/message/", "/comment/", 1)
}

func (r treeOrderRig) placed(body map[string]any, under, after string) map[string]any {
	if under != "" {
		body["under"] = under
	}
	if after != "" {
		body["after"] = after
	}
	return body
}

func (r treeOrderRig) ask(under, after string) string {
	r.t.Helper()
	body := r.placed(map[string]any{"question": "What next?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}}}, under, after)
	return "dispatch://" + r.issue + "/ask/" + r.item("ask", "/api/v1/issues/"+r.issue+"/asks", body, nodeOperationsAgent)
}

func (r treeOrderRig) answer(ask string) {
	r.t.Helper()
	apitest.WantStatus(r.t, "alice answers "+ask, apitest.DispatchRequest(r.t, r.handler, http.MethodPost,
		"/api/v1/asks/"+ask[strings.LastIndex(ask, "/")+1:]+"/answer", map[string]any{"selected": []string{"Yes"}}, "alice"), http.StatusOK)
}

func (r treeOrderRig) post(words, under, after string) string {
	r.t.Helper()
	return r.comment("alice", r.placed(map[string]any{"body": words}, under, after))
}

func (r treeOrderRig) rule(under, after string) string {
	r.t.Helper()
	return r.create("create a requirement", "alice", r.placed(map[string]any{"kind": "requirement", "text": "A rule."}, under, after)).Address
}

func (r treeOrderRig) held(address string) nodeOperationAnswer {
	r.t.Helper()
	return r.write("read "+address, "alice", map[string]any{"op": "text", "node": address, "text": "A rule."})[0]
}

func (r treeOrderRig) madeAt(address, at string, arg any) {
	r.t.Helper()
	facts.ExecItems(r.t, r.database.Pool, `update comments set created_at = `+at+` where id = $1::uuid`,
		address[strings.LastIndex(address, "/")+1:], arg)
}

func treeKeyOf(issue, address string) (kind, id string) {
	rest := strings.TrimPrefix(address, "dispatch://")
	parts := strings.Split(rest, "/")
	switch len(parts) {
	case 1:
		return graphstore.KindIssue, parts[0]
	case 2:
		return parts[0], parts[1]
	}
	return parts[1], parts[2]
}

func (r treeOrderRig) addressOf(kind, id string) string {
	if graphstore.IsConversationKind(kind) {
		return "dispatch://" + kind + "/" + id
	}
	return "dispatch://" + r.issue + "/" + kind + "/" + id
}

func (r treeOrderRig) order(parent string) []string {
	r.t.Helper()
	kind, id := treeKeyOf(r.issue, parent)
	siblings, err := graphstore.Siblings(context.Background(), r.database.Pool, kind, id)
	if err != nil {
		r.t.Fatal(err)
	}
	slices.SortFunc(siblings, func(a, b graphstore.Sibling) int {
		if order := strings.Compare(a.Place, b.Place); order != 0 {
			return order
		}
		return strings.Compare(a.ID, b.ID)
	})
	addresses := make([]string, len(siblings))
	for index, sibling := range siblings {
		addresses[index] = r.addressOf(sibling.Kind, sibling.ID)
	}
	return addresses
}

func (r treeOrderRig) wantOrder(what, parent string, want ...string) {
	r.t.Helper()
	if got := r.order(parent); !slices.Equal(got, want) {
		r.t.Fatalf("%s: the nodes under %s stand as\n%s\nwant\n%s", what, parent, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// If this test fails because it is brittle, delete it.
func TestAnAnswerARequirementAndALaterQuestionUnderOneNodeKeepTheOrderTheyWereWrittenIn(t *testing.T) {
	t.Parallel()
	rig := newTreeOrderRig(t)
	question := rig.ask("dispatch://"+rig.issue, "")
	rig.answer(question)
	answer := rig.post("Yes, because the order is what the reader sees.", question, "")
	requirement := rig.rule(question, "")
	later := rig.ask(question, "")
	rig.wantOrder("an answer, a requirement and a later question", question, answer, requirement, later)
	reply := rig.post("And one more thought.", question, "")
	rig.wantOrder("a later reply", question, answer, requirement, later, reply)
	if rows := apitest.CountRows(t, rig.database, `select count(*) from graph_tuples where kind = $1 and from_kind in ('ask', 'comment', 'requirement', 'check')`,
		graphstore.AttributePlace); rows != 0 {
		t.Fatalf("writes that named no after stored %d ranks, want none", rows)
	}
}

// If this test fails because it is brittle, delete it.
func TestACommentPlacedFirstStandsFirstWhileMoreArrive(t *testing.T) {
	t.Parallel()
	rig := newTreeOrderRig(t)
	question := rig.ask("dispatch://"+rig.issue, "")
	rig.answer(question)
	earlier := rig.post("Written before.", question, "")
	first := rig.post("Placed first.", question, question)
	rig.wantOrder("a comment placed first", question, first, earlier)
	more := []string{rig.post("Arrives later.", question, ""), rig.rule(question, ""), rig.ask(question, "")}
	rig.wantOrder("a comment placed first, then more", question, append([]string{first, earlier}, more...)...)
	placedAsk := rig.ask(question, first)
	rig.wantOrder("an ask placed right after the first", question, append([]string{first, placedAsk, earlier}, more...)...)
	firstRule := rig.rule(question, question)
	firstAsk := rig.ask(question, question)
	firstCheck := rig.create("a check placed first under the answered question", "alice", map[string]any{
		"kind": "check", "text": "Two writes read back in order.", "serves": []string{firstRule},
		"fields": map[string]string{"when": "after_merge"}, "under": question, "after": question,
	}).Address
	rig.wantOrder("a requirement, an ask and a check each placed first under the answered question", question,
		append([]string{firstCheck, firstAsk, firstRule, first, placedAsk, earlier}, more...)...)

	root := rig.post("Placed first in the tree.", "dispatch://"+rig.issue, "dispatch://"+rig.issue)
	if got := rig.order("dispatch://" + rig.issue); got[0] != root {
		t.Fatalf("a comment placed first under the issue stands at %d of %v", slices.Index(got, root), got)
	}
	rig.post("At the end of the tree.", "dispatch://"+rig.issue, "")
	if got := rig.order("dispatch://" + rig.issue); got[0] != root {
		t.Fatalf("after another root, the comment placed first stands at %d of %v", slices.Index(got, root), got)
	}
	apitest.RequireTheCensusAgreesOver(t, rig.database, "over asks and comments placed with after")
}

// If this test fails because it is brittle, delete it.
func TestARowPlacedBetweenTwoOthersStaysBetweenThemFiftyTimesAtOneSpot(t *testing.T) {
	t.Parallel()
	rig := newTreeOrderRig(t)
	question := rig.ask("dispatch://"+rig.issue, "")
	rig.answer(question)
	above, below := rig.post("Above.", question, ""), rig.post("Below.", question, "")
	var placed []string
	for index := range 50 {
		var row string
		if index%2 == 0 {
			row = rig.post(fmt.Sprintf("Row %d.", index), question, above)
		} else {
			row = rig.rule(question, above)
		}
		placed = append([]string{row}, placed...)
		rig.wantOrder(fmt.Sprintf("row %d placed right after the one above", index), question,
			append(append([]string{above}, placed...), below)...)
	}
	last := above
	var chain []string
	for index := range 50 {
		row := rig.post(fmt.Sprintf("Next %d.", index), question, last)
		chain = append(chain, row)
		last = row
	}
	rig.wantOrder("fifty rows each placed right after the one before", question,
		append(append(append([]string{above}, chain...), placed...), below)...)
}

// If this test fails because it is brittle, delete it.
func TestARequirementMovedWithAfterStandsThere(t *testing.T) {
	t.Parallel()
	rig := newTreeOrderRig(t)
	question := rig.ask("dispatch://"+rig.issue, "")
	rig.answer(question)
	first, second, third := rig.rule(question, ""), rig.rule(question, ""), rig.rule(question, "")
	rig.write("move the third first", "alice", nodeOp("move", rig.held(third), "under", question, "after", question))
	rig.wantOrder("the third moved first", question, third, first, second)
	rig.write("move the third after the first", "alice", nodeOp("move", rig.held(third), "under", question, "after", first))
	rig.wantOrder("the third moved after the first", question, first, third, second)

	source := rig.source()
	elsewhere := rig.rule(source, "")
	rig.write("move the second under another source, first there", "alice", nodeOp("move", rig.held(second), "under", source, "after", source))
	rig.wantOrder("the second moved first under another source", source, second, elsewhere)
	rig.wantOrder("what stays under the question", question, first, third)
	rig.write("move the first there with no after", "alice", nodeOp("move", rig.held(first), "under", source))
	rig.wantOrder("a move without after stands last", source, second, elsewhere, first)

	check := rig.create("a check placed first under its requirement", "alice", map[string]any{
		"kind": "check", "text": "Two writes read back in order.", "serves": []string{third},
		"fields": map[string]string{"when": "after_merge"}, "after": third,
	}).Address
	reply := rig.post("Why this check?", third, "")
	firstReply := rig.post("Placed above the check.", third, third)
	rig.wantOrder("a comment placed first under a requirement", third, firstReply, check, reply)
}

// If this test fails because it is brittle, delete it.
func TestARowPlacedLastAfterANodeOfAClockAheadStandsAboveWhatIsWrittenAfterThatNodesTime(t *testing.T) {
	t.Parallel()
	for _, ahead := range []string{"5 milliseconds", "1 second"} {
		for _, how := range []string{"after", "a move without after"} {
			t.Run(ahead+" ahead, placed by "+how, func(t *testing.T) {
				t.Parallel()
				rig := newTreeOrderRig(t)
				question := rig.ask("dispatch://"+rig.issue, "")
				rig.answer(question)
				early := rig.post("Written where the clock runs ahead.", question, "")
				rig.madeAt(early, `created_at + $2::interval`, ahead)
				var placed string
				if how == "after" {
					placed = rig.post("Placed right after it.", question, early)
				} else {
					placed = rig.rule(rig.source(), "")
					rig.write("move the requirement last under the question", "alice", nodeOp("move", rig.held(placed), "under", question))
				}
				chain := []string{placed}
				for range 3 {
					chain = append(chain, rig.post("Placed right after the one above.", question, chain[len(chain)-1]))
				}
				later := rig.post("Written after the time of the first.", question, "")
				rig.madeAt(later, `(select created_at from comments where id = $2::uuid) + interval '1 microsecond'`,
					early[strings.LastIndex(early, "/")+1:])
				rig.wantOrder("rows placed after a node a clock ahead made, then a row written after its time", question,
					append(append([]string{early}, chain...), later)...)
			})
		}
	}
	t.Run("first under a node with nothing under it", func(t *testing.T) {
		t.Parallel()
		rig := newTreeOrderRig(t)
		question := rig.ask("dispatch://"+rig.issue, "")
		first := rig.post("Placed first.", question, question)
		later := rig.post("Written after it.", question, "")
		again := rig.post("Placed first again.", question, question)
		rig.wantOrder("rows placed first under a node with nothing under it", question, again, first, later)
	})
	t.Run("sixty rows placed right after the first under a node with nothing else under it", func(t *testing.T) {
		t.Parallel()
		rig := newTreeOrderRig(t)
		question := rig.ask("dispatch://"+rig.issue, "")
		first := rig.post("Placed first.", question, question)
		want := []string{first}
		for index := range 60 {
			want = slices.Insert(want, 1, rig.post(fmt.Sprintf("Placed right after the first, %d.", index), question, first))
		}
		rig.wantOrder("sixty rows placed right after the first", question, want...)
	})
}

// If this test fails because it is brittle, delete it.
func TestAnAfterThatNamesNoNodeUnderItsUnderIsRefused(t *testing.T) {
	t.Parallel()
	rig := newTreeOrderRig(t)
	question := rig.ask("dispatch://"+rig.issue, "")
	rig.answer(question)
	other := rig.ask("dispatch://"+rig.issue, "")
	rig.answer(other)
	underOther := rig.post("Under the other question.", other, "")
	requirement := rig.rule(question, "")
	elsewhere := testserver.CreateTestIssue(t, rig.handler, "ELSE", "Another issue")
	foreign := "dispatch://" + elsewhere + "/comment/" + rig.item("comment", "/api/v1/issues/"+elsewhere+"/comments", map[string]any{"body": "Elsewhere."}, "alice")
	hidden := testserver.SeedAuthorOnlyComment(t, rig.database, rig.issue, model.Actor{Kind: "user", ID: "carol"}, "A remark carol keeps.")
	hiddenRef := "dispatch://" + rig.issue + "/comment/" + hidden
	if _, err := rig.database.Pool.Exec(context.Background(), `update comments set ask_id = $1::uuid where id = $2::uuid`,
		question[strings.LastIndex(question, "/")+1:], hidden); err != nil {
		t.Fatalf("put carol's remark under the question: %v", err)
	}
	placedTuples := `select count(*) from graph_tuples where kind in ('part_of', '` + graphstore.AttributePlace + `', 'text') and from_kind in ('ask', 'comment', 'requirement')`
	before := apitest.CountRows(t, rig.database, placedTuples)

	for _, after := range []string{underOther, foreign, hiddenRef, "dispatch://" + rig.issue, "dispatch://nothing", "words", other} {
		for _, write := range []struct {
			name, path, login string
			body              map[string]any
		}{
			{"a comment", "/api/v2/issues/" + rig.issue + "/comments", "alice", map[string]any{"body": "Here?"}},
			{"an ask", "/api/v2/issues/" + rig.issue + "/asks", "alice", map[string]any{"question": "Here?"}},
		} {
			response := apitest.DispatchRequest(t, rig.handler, http.MethodPost, write.path, rig.placed(write.body, question, after), write.login)
			rig.refused(write.name+" after "+after, response, http.StatusBadRequest, "UNDER_INPUT")
			if !strings.Contains(response.Body.String(), "names no node that stands right under "+question) {
				t.Fatalf("%s after %s is refused in other words: %s", write.name, after, response.Body.String())
			}
		}
		rig.refused("a requirement after "+after, rig.send("alice", map[string]any{
			"op": "create", "kind": "requirement", "text": "Here?", "under": question, "after": after,
		}), http.StatusBadRequest, "UNDER_INPUT")
	}
	node := rig.write("read the requirement", "alice", map[string]any{"op": "text", "node": requirement, "text": "A rule."})[0]
	rig.refused("a requirement moved after itself", rig.send("alice", nodeOp("move", node, "under", question, "after", requirement)),
		http.StatusBadRequest, "UNDER_INPUT")
	for _, write := range []struct {
		name, path, code string
		body             map[string]any
	}{
		{"a comment", "/api/v2/issues/" + rig.issue + "/comments", "INVALID_COMMENT", map[string]any{"body": "Here?", "after": question}},
		{"an ask", "/api/v2/issues/" + rig.issue + "/asks", "INVALID_ASK", map[string]any{"question": "Here?", "after": question}},
	} {
		rig.refused(write.name+" with after and no under", apitest.DispatchRequest(t, rig.handler, http.MethodPost, write.path, write.body, "alice"),
			http.StatusBadRequest, write.code)
	}
	if after := apitest.CountRows(t, rig.database, placedTuples); after != before {
		t.Fatalf("the refused writes stored %d tuples", after-before)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnAfterNamesAConstraintOrADeletedCommentThatStandsUnderItsUnder(t *testing.T) {
	t.Parallel()
	rig := newTreeOrderRig(t)
	root := "dispatch://" + rig.issue
	constraint := apitest.DecodeBody[issues.ConstraintReadForTest](t, apitest.WantStatus(t, "write a constraint under the issue",
		apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/issues/"+rig.issue+"/constraints",
			map[string]any{"standard": "Every read answers in a second", "reference": "the service's own target"}, "alice"),
		http.StatusCreated))
	later := rig.post("Written after the constraint.", root, "")
	afterConstraint := rig.post("Placed right after the constraint.", root, constraint.Address)
	ask := rig.ask(root, constraint.Address)
	rig.wantOrder("a comment and an ask placed after a constraint under the issue", root,
		rig.addressOf(graphstore.KindConstraint, constraint.ID), ask, afterConstraint, later)

	question := rig.ask(root, "")
	rig.answer(question)
	gone := rig.post("Deleted later.", question, "")
	next := rig.post("Written after it.", question, "")
	apitest.WantStatus(t, "alice deletes her comment", apitest.DispatchRequest(t, rig.handler, http.MethodDelete,
		"/api/v2/comments/"+gone[strings.LastIndex(gone, "/")+1:], nil, "alice"), http.StatusOK)
	afterGone := rig.post("Placed right after the deleted comment.", question, gone)
	rule := rig.rule(question, gone)
	rig.wantOrder("a comment and a requirement placed after a deleted comment", question, gone, rule, afterGone, next)
}

func TestAnAfterTakesAPostsIDHoweverItIsWritten(t *testing.T) {
	t.Parallel()
	rig := newTreeOrderRig(t)
	root := "dispatch://" + rig.issue
	for _, spelled := range []struct {
		name string
		of   func(id string) string
	}{
		{"in capitals", strings.ToUpper},
		{"without hyphens", func(id string) string { return strings.ReplaceAll(id, "-", "") }},
		{"in braces", func(id string) string { return "{" + id + "}" }},
	} {
		question := rig.ask(root, "")
		rig.answer(question)
		first, last := rig.post("First.", question, ""), rig.post("Last.", question, "")
		_, id := treeKeyOf(rig.issue, first)
		after := strings.TrimSuffix(first, id) + spelled.of(id)
		comment := root + "/comment/" + rig.item("comment", "/api/v2/issues/"+rig.issue+"/comments",
			rig.placed(map[string]any{"body": "Between."}, question, after), "alice")
		ask := root + "/ask/" + rig.item("ask", "/api/v2/issues/"+rig.issue+"/asks",
			rig.placed(map[string]any{"question": "Between?"}, question, after), nodeOperationsAgent)
		rig.wantOrder("a comment, then an ask, after an id "+spelled.name, question, first, ask, comment, last)
	}
}

// If this test fails because it is brittle, delete it.
func TestARequirementAnEarlierReleaseRankedStandsAtTheTimeItWasMade(t *testing.T) {
	t.Parallel()
	rig := newTreeOrderRig(t)
	rankedAsTheEarlierReleaseDid := func(address, rank string) {
		t.Helper()
		if _, err := rig.database.Pool.Exec(context.Background(), `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ($1, $2, 'rank', $3, $4, now(), '{"kind":"user","id":"alice"}'::jsonb, 0, true)`,
			graphstore.KindRequirement, address[len(address)-36:], graphstore.KindValue, rank); err != nil {
			t.Fatalf("rank %s %s as the earlier release did: %v", address, rank, err)
		}
	}
	question := rig.ask("dispatch://"+rig.issue, "")
	rig.answer(question)
	answer := rig.post("Yes.", question, "")
	ranked := rig.rule(question, "")
	rankedAsTheEarlierReleaseDid(ranked, "U")
	later := rig.post("Written after the ranked requirement.", question, "")
	rig.wantOrder("a requirement the earlier release ranked, then a later post", question, answer, ranked, later)

	duringTheRoll := rig.rule(question, "")
	rankedAsTheEarlierReleaseDid(duringTheRoll, "V")
	placed := rig.post("Placed right after the ranked requirement.", question, ranked)
	rig.wantOrder("a requirement the earlier release ranked while this one serves, and a post placed after the first",
		question, answer, ranked, placed, later, duringTheRoll)
}

// If this test fails because it is brittle, delete it.
func TestTheCreatesOfOneWriteStandInTheOrderOfTheirOps(t *testing.T) {
	t.Parallel()
	rig := newTreeOrderRig(t)
	question := rig.ask("dispatch://"+rig.issue, "")
	rig.answer(question)
	want := []string{rig.post("Yes.", question, "")}
	for round := range 4 {
		ops := make([]map[string]any, 6)
		for index := range ops {
			ops[index] = map[string]any{"op": "create", "kind": "requirement", "text": fmt.Sprintf("Rule %d of write %d.", index, round), "under": question}
		}
		for _, node := range rig.write(fmt.Sprintf("write %d of six requirements", round), "alice", ops...) {
			want = append(want, node.Address)
		}
		rig.wantOrder(fmt.Sprintf("the six requirements of write %d, after those of the writes before it", round), question, want...)
	}
	rule := want[1]
	checks := make([]map[string]any, 6)
	for index := range checks {
		checks[index] = map[string]any{"op": "create", "kind": "check", "text": fmt.Sprintf("Check %d.", index),
			"serves": []string{rule}, "fields": map[string]string{"when": "after_merge"}}
	}
	var placed []string
	for _, node := range rig.write("one write of six checks under the requirement they serve", "alice", checks...) {
		placed = append(placed, node.Address)
	}
	rig.wantOrder("six checks of one write under the requirement they serve", rule, placed...)
}

// If this test fails because it is brittle, delete it.
func TestTwoWritersAtOnePlaceAreBothStoredInAStableOrder(t *testing.T) {
	t.Parallel()
	rig := newTreeOrderRig(t)
	question := rig.ask("dispatch://"+rig.issue, "")
	rig.answer(question)
	above, below := rig.post("Above.", question, ""), rig.post("Below.", question, "")
	const writers = 6
	responses := make([]*httptest.ResponseRecorder, writers)
	var group sync.WaitGroup
	for index := range writers {
		group.Go(func() {
			if index%2 == 0 {
				responses[index] = apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/issues/"+rig.issue+"/comments",
					map[string]any{"body": fmt.Sprintf("Writer %d.", index), "under": question, "after": above}, "alice")
				return
			}
			responses[index] = rig.send("alice", map[string]any{"op": "create", "kind": "requirement", "text": "A rule.", "under": question, "after": above})
		})
	}
	group.Wait()
	for index, response := range responses {
		if response.Code != http.StatusCreated && response.Code != http.StatusOK {
			t.Fatalf("writer %d: status=%d body=%s", index, response.Code, response.Body.String())
		}
	}
	order := rig.order(question)
	if len(order) != writers+2 || order[0] != above || order[len(order)-1] != below {
		t.Fatalf("the writers stand as %v, want all %d between %s and %s", order, writers, above, below)
	}
	kind, id := treeKeyOf(rig.issue, question)
	siblings, err := graphstore.Siblings(context.Background(), rig.database.Pool, kind, id)
	if err != nil {
		t.Fatal(err)
	}
	places := map[string]bool{}
	for _, sibling := range siblings {
		places[sibling.Place] = true
	}
	if len(places) != len(siblings) {
		t.Fatalf("%d nodes under the question hold %d places, want one each", len(siblings), len(places))
	}
	for range 3 {
		if again := rig.order(question); !slices.Equal(again, order) {
			t.Fatalf("a second read orders the writers as %v, not %v", again, order)
		}
	}
}
