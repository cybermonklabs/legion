//go:build testhooks

package going_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type closedIssueSides struct {
	status  string
	open    int
	claimed bool
}

func readClosedIssueSides(t *testing.T, w testserver.CommandWitness, issue string) closedIssueSides {
	t.Helper()
	read := apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/issues/"+issue, nil, "")
	apitest.RequireCommandStatus(t, "read "+issue, read, http.StatusOK)
	shown := apitest.DecodeBody[struct {
		Status string          `json:"status"`
		Claim  *map[string]any `json:"claim"`
	}](t, read)
	asks := apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/issues/"+issue+"/asks?state=open&limit=20", nil, "")
	apitest.RequireCommandStatus(t, "read the open asks of "+issue, asks, http.StatusOK)
	return closedIssueSides{status: shown.Status, open: apitest.DecodeBody[struct {
		Total int `json:"total"`
	}](t, asks).Total, claimed: shown.Claim != nil}
}

func carryOutShown(t *testing.T, w testserver.CommandWitness, path string, rows int) {
	t.Helper()
	ticks := make([]apitest.CommandTick, rows)
	for i := range ticks {
		ticks[i] = apitest.CommandTick{Row: i, Tick: true}
	}
	apitest.RequireCommandStatus(t, "approve the plan", w.Review(t, path, w.ReadPlan(t, path), ticks...), http.StatusOK)
	w.PlannerCarriesOut(t, time.Hour)
	w.RequireRowsDone(t, w.Reaches(t, path, "done"), rows)
}

func undoFieldOf(line goingplan.UndoLine, field string) (goingplan.UndoField, bool) {
	for _, held := range line.Fields {
		if held.Field == field {
			return held, true
		}
	}
	return goingplan.UndoField{}, false
}

// TestACloseRowSaysWhatElseItEndsAndItsUndoNamesWhatItLeavesEnded: a close of an issue also
// withdraws its open questions and releases its claim. The row says so before the person approves
// it, counted from the issue as the row shows it, and the Undo, which opens the issue again, names
// each of those it does not bring back: the claim, and a question whose document was removed while
// the issue was closed. A question the reopen opens again is not named.
func TestACloseRowSaysWhatElseItEndsAndItsUndoNamesWhatItLeavesEnded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		document bool
	}{{"every_question_opens_again", false}, {"a_question_of_a_removed_document_stays_closed", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
			for _, question := range []string{"Which paint?", "Which crew?"} {
				apitest.RequireCommandStatus(t, "ask "+question, apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v2/issues/"+issue+"/asks",
					map[string]any{"question": question}, ""), http.StatusCreated)
			}
			asked, notes := 2, ""
			if tc.document {
				notes = apitest.UploadDocument(t, w.Alice, "/api/v1/issues/"+issue, "notes.md", "# The notes\n\n"+
					":::ask{#notes_q urgency=\"med\" multiple=\"false\"}\nWhich store keeps the notes?\n\n- Postgres: The store Dispatch runs on.\n- Files: A directory beside it.\n:::\n").Artifact.ID
				testserver.AwaitSettled(t, w.Db, notes)
				apitest.RequireBlockAsk(t, w.Alice, issue, notes, "notes_q")
				asked = 3
			}
			apitest.RequireCommandStatus(t, "claim the ferry work", apitest.DispatchRequest(t, w.Alice, http.MethodPut,
				"/api/v2/issues/"+issue+"/claim", map[string]any{}, ""), http.StatusOK)
			before := readClosedIssueSides(t, w, issue)
			if before.open != asked || !before.claimed {
				t.Fatalf("control: the ferry work holds %+v, want %d open questions and a claim", before, asked)
			}

			path, _ := w.Propose(t, "close the ferry work", apitest.GoingClose(t, issue))
			told := fmt.Sprintf("Also withdraws %d open questions and releases the claim.", asked)
			if row := w.ReadPlan(t, path).Rows[0]; row.Also != told {
				t.Errorf("the close row says %q and also %q, want also %q", row.Says, row.Also, told)
			}
			carryOutShown(t, w, path, 1)
			if closed := readClosedIssueSides(t, w, issue); closed.status != "done" || closed.open != 0 || closed.claimed {
				t.Fatalf("control: the closed ferry work holds %+v, want no open question and no claim", closed)
			}
			if tc.document {
				apitest.MarkDeleted(t, w.Db, notes, 1)
			}

			line := undoLineOf(t, w.Undo(t, path, http.StatusOK), 0)
			after := readClosedIssueSides(t, w, issue)
			if status, _ := undoFieldOf(line, "status"); after.status != before.status || !status.OK {
				t.Fatalf("the Undo left the status %q and says %+v, want %q reversed", after.status, line.Fields, before.status)
			}
			if tc.document && after.open != 2 {
				t.Fatalf("control: the Undo left %d questions open, want the two outside the removed document", after.open)
			}
			questions, named := undoFieldOf(line, "questions")
			left := fmt.Sprintf("the close withdrew %d that Undo does not open again", before.open-after.open)
			if after.open != before.open && (!named || questions.OK || questions.Message != left) {
				t.Errorf("the Undo left %d of %d questions open and says %+v, want the rest named: %q", after.open, before.open, line.Fields, left)
			}
			if after.open == before.open && named {
				t.Errorf("the Undo opened every question again and says %+v of them", questions)
			}
			claim, named := undoFieldOf(line, "claim")
			if !after.claimed && (!named || claim.OK || claim.Message != "released by the close; Undo does not take it again") {
				t.Errorf("the Undo left the claim released and says %+v, want the claim named", line.Fields)
			}
		})
	}
}

func requireNotTold(t *testing.T, w testserver.CommandWitness, path, stage, key string) {
	t.Helper()
	read := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path+"/plan", nil, "")
	if read.Code == http.StatusOK && strings.Contains(read.Body.String(), key) {
		t.Errorf("%s the plan names %s, which its person cannot see: %s", stage, key, read.Body)
	}
}

// TestAPlanCountsTheIssuesItStopsOnlyWhereItsPersonSeesEachOfThem: a move into the backlog stops
// every open issue under it, in every project. The row and the Undo say how many only where the
// person sees each of them, say no number where the person sees some, and say nothing of a stop
// where the person sees none.
func TestAPlanCountsTheIssuesItStopsOnlyWhereItsPersonSeesEachOfThem(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		seen, hidden bool
		row, undo    string
	}{
		{"each_seen", true, false, "Also stops 2 open issues under it.", "told 2 open issues under it to stop; Undo does not start them again"},
		{"one_seen_and_one_hidden", true, true, "Also stops the open issues under it.", "told the open issues under it to stop; Undo does not start them again"},
		{"only_a_hidden_one", false, true, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			parent := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry refit")
			walkPatch(t, w, parent, map[string]any{"status": "todo"})
			if tc.seen {
				w.NewChild(t, "Paint the hull", parent)
			}
			child := w.VaultIssue(t)
			walkPatch(t, w, child, map[string]any{"parent": parent})
			if tc.hidden {
				w.LeaveVault(t, child)
			}
			path, _ := w.Propose(t, "shelve the ferry refit", walkCall(t, http.MethodPatch, "/api/v2/issues/"+parent, map[string]any{"status": "backlog"}))
			if row := w.ReadPlan(t, path).Rows[0]; row.Also != tc.row {
				t.Errorf("the row that shelves %s says also %q, want %q", parent, row.Also, tc.row)
			}
			carryOutShown(t, w, path, 1)
			line := undoLineOf(t, w.Undo(t, path, http.StatusOK), 0)
			if stops, _ := undoFieldOf(line, "stops"); stops.Message != tc.undo {
				t.Errorf("the Undo says of the stops %q, want %q", stops.Message, tc.undo)
			}
		})
	}
}

// TestAReopenRowNamesTheParentsItReopensThatItsPersonSees: a reopen of a closed issue also reopens
// each closed issue above it. The row names those that the person sees before they approve it, and
// the Undo, which closes the reopened issue again, names them as left open. A parent that the person
// cannot see is reopened too and is not named.
func TestAReopenRowNamesTheParentsItReopensThatItsPersonSees(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		seen, hidden bool
	}{{"a_seen_parent", true, false}, {"a_hidden_parent", false, true}, {"a_seen_parent_under_a_hidden_one", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			api.ServerDepsForTest(w.Server).ParentStatusRule = *core.NewParentStatusRuleForTest(core.ParentStatusRuleFieldsForTest{Projects: []string{apitest.CommandWitnessProject, "VAULT"}})
			var chain []string
			private := ""
			if tc.hidden {
				private = w.VaultIssue(t)
				chain = append(chain, private)
			}
			ferry, seen := walkIssues(t, w, "Ferry refit", "Paint the hull"), ""
			if tc.seen {
				seen = ferry[0]
				chain = append(chain, seen)
			}
			chain = append(chain, ferry[1])
			for i := 1; i < len(chain); i++ {
				walkPatch(t, w, chain[i], map[string]any{"parent": chain[i-1]})
			}
			for i := len(chain) - 1; i >= 0; i-- {
				walkPatch(t, w, chain[i], map[string]any{"status": "done"})
			}
			if tc.hidden {
				w.LeaveVault(t, private)
			}
			child := chain[len(chain)-1]

			path, _ := w.Propose(t, "paint again", walkCall(t, http.MethodPatch, "/api/v2/issues/"+child, map[string]any{"status": "todo"}))
			told, left := "", ""
			if tc.seen {
				told, left = "Also reopens "+seen+" above it.", "the reopen also reopened "+seen+" above it; Undo does not close it again"
			}
			if row := w.ReadPlan(t, path).Rows[0]; row.Also != told {
				t.Errorf("the row that reopens %s says also %q, want %q", child, row.Also, told)
			}
			if tc.hidden {
				requireNotTold(t, w, path, "before the approval", private)
			}
			carryOutShown(t, w, path, 1)
			line := undoLineOf(t, w.Undo(t, path, http.StatusOK), 0)
			for _, above := range chain[:len(chain)-1] {
				read := apitest.DispatchRequest(t, w.Bob, http.MethodGet, "/api/v2/issues/"+above, nil, "")
				apitest.RequireCommandStatus(t, "read "+above, read, http.StatusOK)
				if status := apitest.DecodeBody[model.Issue](t, read).Status; status != "in_progress" {
					t.Fatalf("control: %s above the reopened issue is %q after the reopen and its Undo, want in_progress", above, status)
				}
			}
			if parents, _ := undoFieldOf(line, "parents"); parents.Message != left {
				t.Errorf("the Undo says of the reopened parents %q, want %q", parents.Message, left)
			}
		})
	}
}

// TestAPlanRowIsNotReadByAPersonWhoLostAParentItNames: the row's words name a parent that the
// reopen reopens, so a person who lost that parent after the plan showed reads them no more.
func TestAPlanRowIsNotReadByAPersonWhoLostAParentItNames(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	api.ServerDepsForTest(w.Server).ParentStatusRule = *core.NewParentStatusRuleForTest(core.ParentStatusRuleFieldsForTest{Projects: []string{apitest.CommandWitnessProject, "VAULT"}})
	private := w.VaultIssue(t)
	child := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Paint the hull")
	walkPatch(t, w, child, map[string]any{"parent": private})
	walkPatch(t, w, child, map[string]any{"status": "done"})
	walkPatch(t, w, private, map[string]any{"status": "done"})
	path, _ := w.Propose(t, "paint again", walkCall(t, http.MethodPatch, "/api/v2/issues/"+child, map[string]any{"status": "todo"}))
	if row := w.ReadPlan(t, path).Rows[0]; row.Also != "Also reopens "+private+" above it." {
		t.Fatalf("while she reads %s the row that reopens %s says also %q, want it to name %s", private, child, row.Also, private)
	}
	w.LeaveVault(t, private)
	requireNotTold(t, w, path, "after she lost VAULT", private)
}

// TestAStateRowThatReopensAChildNamesTheParentsItReopens: a write of the state that reopens a closed
// issue also reopens each closed issue above it, and its row names those that the person sees.
func TestAStateRowThatReopensAChildNamesTheParentsItReopens(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	api.ServerDepsForTest(w.Server).ParentStatusRule = *core.NewParentStatusRuleForTest(core.ParentStatusRuleFieldsForTest{Projects: []string{apitest.CommandWitnessProject, "VAULT"}})
	private := w.VaultIssue(t)
	ferry := walkIssues(t, w, "Ferry refit", "Paint the hull")
	seen, child := ferry[0], ferry[1]
	walkPatch(t, w, seen, map[string]any{"parent": private})
	walkPatch(t, w, child, map[string]any{"parent": seen})
	for _, key := range []string{child, seen, private} {
		walkPatch(t, w, key, map[string]any{"status": "done"})
	}
	w.LeaveVault(t, private)
	path, _ := w.Propose(t, "start the hull and all under it", walkCall(t, http.MethodPut, "/api/v2/issues/"+child+"/state", map[string]any{"state": "in_progress", "include_children": true}))
	if row, told := w.ReadPlan(t, path).Rows[0], "Also reopens "+seen+" above it."; row.Also != told {
		t.Errorf("the row that starts %s again says also %q, want %q", child, row.Also, told)
	}
	requireNotTold(t, w, path, "before the approval", private)
	carryOutShown(t, w, path, 1)
	for _, above := range []string{seen, private} {
		read := apitest.DispatchRequest(t, w.Bob, http.MethodGet, "/api/v2/issues/"+above, nil, "")
		apitest.RequireCommandStatus(t, "read "+above, read, http.StatusOK)
		if status := apitest.DecodeBody[model.Issue](t, read).Status; status != "in_progress" {
			t.Errorf("control: %s above the started issue is %q, want in_progress", above, status)
		}
	}
}
