//go:build testhooks

package going_test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
)

const alreadySo = "It already was so."

type shownRow struct {
	Row       int    `json:"row"`
	State     string `json:"state"`
	Reason    string `json:"reason"`
	Unchanged bool   `json:"unchanged"`
}

func TestAWriteThatFindsItsChangeAlreadyMadeIsMadeWithNoChangeAndNoUndo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, issue string) agentwire.PlanChange
		undo   string
		then   func(t *testing.T, issue string) agentwire.PlanChange
	}{
		{"a_kept_title", func(t *testing.T, issue string) agentwire.PlanChange {
			return apitest.E4Rename(t, issue, "Ferry timetable for May")
		}, "title", nil},
		{"a_state_call", startState, "", nil},
		{"a_kept_status_then_a_state_call", startStatus, "", startState},
		{"a_state_call_then_a_kept_status", startState, "", startStatus},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
			then := tc.change
			if tc.then != nil {
				then = tc.then
			}
			path, _ := w.Propose(t, "make the same change twice", tc.change(t, issue), then(t, issue))
			ticks := []apitest.CommandTick{{Row: 0, Tick: true}, {Row: 1, Tick: true}}
			apitest.RequireCommandStatus(t, "approve the plan", w.Review(t, path, w.ReadPlan(t, path), ticks...), http.StatusOK)
			w.PlannerCarriesOut(t, time.Hour)
			w.Reaches(t, path, "done")
			res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path+"/plan", nil, "")
			apitest.RequireCommandStatus(t, "read the plan", res, http.StatusOK)
			rows := apitest.DecodeBody[struct {
				Rows []shownRow `json:"rows"`
			}](t, res).Rows
			if len(rows) != 2 {
				t.Fatalf("the plan reads %s, want its two rows", res.Body)
			}
			if made := rows[0]; made.State != "done" || made.Unchanged || made.Reason != "" {
				t.Errorf("control: the first write reads %+v, want it done as a change", made)
			}
			if already := rows[1]; already.State != "done" || !already.Unchanged || already.Reason != alreadySo {
				t.Errorf("the second write, which found its change made, reads %+v, want it done with no change and the reason %q", already, alreadySo)
			}
			landings, err := goingplan.Landings(t.Context(), w.Db.Pool, apitest.RunIDOf(path))
			if err != nil || len(landings) != 2 {
				t.Fatalf("the run kept %+v (%v), want the landings of both writes", landings, err)
			}
			if landings[0].Effect == nil {
				t.Errorf("control: the first write kept no effect, want its change")
			}
			if landings[1].Effect != nil {
				t.Errorf("the second write kept the effect %+v, want none: it changed nothing", *landings[1].Effect)
			}
			if tc.undo == "" {
				return
			}
			undone := w.Undo(t, path, http.StatusOK)
			requireOwnUndoField(t, undoLineOf(t, undone, 0), tc.undo, true, "reversed")
			if slices.ContainsFunc(undone.Lines, func(line goingplan.UndoLine) bool { return line.Row == 1 }) {
				t.Errorf("the Undo answered %+v, want no line for the write that changed nothing", undone.Lines)
			}
		})
	}
}

func startState(t *testing.T, issue string) agentwire.PlanChange {
	return apitest.CommandCall(t, http.MethodPut, "/api/v2/issues/"+issue+"/state", map[string]any{"state": "in_progress", "reason": "The crew started on it."})
}

func startStatus(t *testing.T, issue string) agentwire.PlanChange {
	return apitest.CommandCall(t, http.MethodPatch, "/api/v2/issues/"+issue, map[string]any{"status": "in_progress"})
}
