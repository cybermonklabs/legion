//go:build testhooks

package graph_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

func (r nodeOperationsRig) keepCommentForItsAuthor(comment string) {
	r.t.Helper()
	apitest.SeedExec(r.t, r.database, "keep the comment for its author alone",
		`update graph_nodes set visibility = $2 where kind = 'comment' and id = $1`, lastID(comment), graphstore.VisibilityAuthor)
	if kept := apitest.CountRows(r.t, r.database, `select count(*) from graph_nodes where kind = 'comment' and id = $1 and visibility = $2`,
		lastID(comment), graphstore.VisibilityAuthor); kept != 1 {
		r.t.Fatalf("%d graph rows keep the comment %s for its author alone, want 1", kept, comment)
	}
}

// TestACriterionUnderAPostItsReaderMayNotSeeIsNotListedNorWhatStandsOnlyUnderIt: once alice's
// comment is kept for her alone, bob's read, with include=criteria and without it, lists neither
// the criterion under it nor what stands only under that criterion: its requirement, the check of
// that requirement, a comment moved under the criterion, a criterion under that comment and its
// requirement. A requirement right under the hidden comment stands under the issue as it did
// before. Under a comment bob sees, a criterion stays listed, a comment moved under it and then
// hidden is not, a criterion under that hidden comment and its requirement are not, and a
// requirement right under the hidden comment stands in that comment's place. alice reads every
// row as before, and neither read of bob's has more rows than it lists.
func TestACriterionUnderAPostItsReaderMayNotSeeIsNotListedNorWhatStandsOnlyUnderIt(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	hidden := rig.comment("alice", map[string]any{"body": "Every write keeps its order."})
	beside := rig.requirement("alice", hidden)
	criterion := rig.criterion("alice", hidden, "A reload keeps the order.")
	under := rig.requirement("alice", criterion.Address)
	check := rig.check("alice", under.Address)
	moved := rig.comment("alice", map[string]any{"body": "Reloads read the same."})
	rig.write("alice moves a comment under the criterion", "alice", map[string]any{"op": "move", "node": moved, "under": criterion.Address})
	nested := rig.criterion("alice", moved, "A reload reads it fast.")
	nestedUnder := rig.requirement("alice", nested.Address)
	shown := rig.comment("alice", map[string]any{"body": "Writes are fast."})
	kept := rig.criterion("alice", shown, "A write ends in a second.")
	inner := rig.comment("alice", map[string]any{"body": "Reads are fast too."})
	rig.write("alice moves a comment under the criterion bob sees", "alice", map[string]any{"op": "move", "node": inner, "under": kept.Address})
	innerCriterion := rig.criterion("alice", inner, "A read ends in a second.")
	innerUnder := rig.requirement("alice", innerCriterion.Address)
	innerBeside := rig.requirement("alice", inner)
	rig.keepCommentForItsAuthor(hidden)
	rig.keepCommentForItsAuthor(inner)
	names := map[string]string{
		rig.issue: "issue", lastID(hidden): "hidden", lastID(beside.Address): "beside", lastID(criterion.Address): "criterion",
		lastID(under.Address): "under", lastID(check.Address): "check", lastID(moved): "moved", lastID(nested.Address): "nested",
		lastID(nestedUnder.Address): "nested under", lastID(shown): "shown", lastID(kept.Address): "kept", lastID(inner): "inner",
		lastID(innerCriterion.Address): "inner criterion", lastID(innerUnder.Address): "inner under", lastID(innerBeside.Address): "inner beside",
	}
	for _, read := range []struct {
		login    string
		criteria bool
		want     []string
	}{
		{"alice", true, []string{
			"hidden under issue with 2", "beside under hidden with 0", "criterion under hidden with 2", "under under criterion with 1",
			"check under under with 0", "moved under criterion with 1", "nested under moved with 1", "nested under under nested with 0",
			"shown under issue with 1", "kept under shown with 1", "inner under kept with 2", "inner criterion under inner with 1",
			"inner under under inner criterion with 0", "inner beside under inner with 0",
		}},
		{"alice", false, []string{
			"hidden under issue with 3", "beside under hidden with 0", "under under hidden with 1", "check under under with 0",
			"moved under hidden with 1", "nested under under moved with 0", "shown under issue with 1", "inner under shown with 2",
			"inner under under inner with 0", "inner beside under inner with 0",
		}},
		{"bob", true, []string{
			"beside under issue with 0", "shown under issue with 1", "kept under shown with 1", "inner beside under kept with 0",
		}},
		{"bob", false, []string{
			"beside under issue with 0", "shown under issue with 1", "inner beside under shown with 0",
		}},
	} {
		page := apitest.DecodeBody[displaymodel.IssueTreeRead](t, rig.conversationRead(read.login, read.criteria))
		if got := criterionShape(page.Nodes, names); !slices.Equal(got, read.want) {
			t.Errorf("%s reads with include=criteria %t %q, want %q", read.login, read.criteria, got, read.want)
		}
		if page.Remaining != nil || page.Cursor != nil {
			t.Errorf("%s's read with include=criteria %t leaves %v rows and the cursor %v, want none", read.login, read.criteria, page.Remaining, page.Cursor)
		}
	}
}

// TestWhatStandsOnlyUnderACriterionOfAPostItsReaderMayNotSeeCountsInNoTotalOfThatReader: the issue
// read's conversation_nodes is false for bob once the only post that holds a criterion and its
// requirement is kept for alice alone, and stays true for alice. With a second comment and 199
// requirements under it, bob's first page of the conversation holds those 200 rows, with
// include=criteria and without it, and counts no more beyond them, so it has no cursor; alice's
// first page counts the rows of her hidden comment beyond its 200.
func TestWhatStandsOnlyUnderACriterionOfAPostItsReaderMayNotSeeCountsInNoTotalOfThatReader(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	hidden := rig.comment("alice", map[string]any{"body": "Every write keeps its order."})
	criterion := rig.criterion("alice", hidden, "A reload keeps the order.")
	under := rig.requirement("alice", criterion.Address)
	holds := func(login, when string, want bool) {
		t.Helper()
		for _, target := range issueReadsOfConversationNodes(rig.issue) {
			response := apitest.WantStatus(t, "read "+target, apitest.DispatchRequest(t, rig.handler, http.MethodGet, target, nil, login), http.StatusOK)
			if wanted, _ := json.Marshal(want); string(apitest.DecodeBody[map[string]json.RawMessage](t, response)["conversation_nodes"]) != string(wanted) {
				t.Errorf("%s, GET %s as %s answers conversation_nodes %s, want %s", when, target, login, response.Body.String(), wanted)
			}
		}
	}
	holds("alice", "before the comment is kept for alice", true)
	holds("bob", "before the comment is kept for alice", true)
	rig.keepCommentForItsAuthor(hidden)
	holds("alice", "once the comment is kept for alice", true)
	holds("bob", "once the comment is kept for alice", false)
	shown := rig.comment("alice", map[string]any{"body": "Writes are fast."})
	for written := 0; written < 199; {
		ops := make([]map[string]any, min(70, 199-written))
		for index := range ops {
			ops[index] = map[string]any{"op": "create", "kind": "requirement", "text": "Write " + strconv.Itoa(written+index) + " is fast.", "under": shown}
		}
		rig.write("alice writes requirements under the second comment", "alice", ops...)
		written += len(ops)
	}
	cut := []string{lastID(hidden), lastID(criterion.Address), lastID(under.Address)}
	for _, read := range []struct {
		login     string
		criteria  bool
		remaining int
	}{{"bob", true, 0}, {"bob", false, 0}, {"alice", true, 3}, {"alice", false, 2}} {
		page := apitest.DecodeBody[displaymodel.IssueTreeRead](t, rig.conversationRead(read.login, read.criteria))
		remaining := 0
		if page.Remaining != nil {
			remaining = *page.Remaining
		}
		if len(page.Nodes) != 200 || remaining != read.remaining || (page.Cursor != nil) != (read.remaining > 0) {
			t.Errorf("%s's first page with include=criteria %t lists %d rows and leaves %d with the cursor %v, want 200 rows and %d beyond them",
				read.login, read.criteria, len(page.Nodes), remaining, page.Cursor, read.remaining)
		}
		for _, node := range page.Nodes {
			if read.login == "bob" && slices.Contains(cut, node.ID) {
				t.Errorf("bob's first page with include=criteria %t lists the %s %s", read.criteria, node.Kind, node.ID)
			}
		}
	}
}
