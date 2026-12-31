//go:build testhooks

package going_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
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
			if says := w.ReadPlan(t, path).Rows[0].Says; !strings.HasSuffix(says, told) {
				t.Errorf("the close row says %q, want it to end %q", says, told)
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
