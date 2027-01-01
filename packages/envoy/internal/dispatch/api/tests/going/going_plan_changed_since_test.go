//go:build testhooks

package going_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
)

type changedSinceCase struct {
	change agentwire.PlanChange
	edit   func(t *testing.T)
	shows  func(row goingplan.Row) bool
	done   func(t *testing.T)
}

func changedSinceMember(member, value string) func(goingplan.Row) bool {
	return func(row goingplan.Row) bool {
		var now map[string]any
		return json.Unmarshal(row.Before, &now) == nil && now[member] == value
	}
}

func changedSinceWrite(t *testing.T, w testserver.CommandWitness, doing, method, path string, body map[string]any, status int) []byte {
	t.Helper()
	res := apitest.DispatchRequest(t, w.Alice, method, path, body, "")
	apitest.RequireCommandStatus(t, doing, res, status)
	return res.Body.Bytes()
}

func changedSinceID(t *testing.T, body []byte) string {
	t.Helper()
	var made struct{ ID string }
	if err := json.Unmarshal(body, &made); err != nil || made.ID == "" {
		t.Fatalf("the seeded record answered %s with no id (%v)", body, err)
	}
	return made.ID
}

// TestAnItemThatChangedAfterItsPlanWasShownWaitsForApprovalAgain: the person's plan deletes a comment,
// renames a document or a priority, rewords an ask, or closes an issue with an open question. The
// item changes outside the bar after the plan shows it. The approval of the plan as it was shown
// writes nothing and releases nothing to a worker: the row shows the item as it is now and waits for
// approval again, and the approval of that row writes its change once.
func TestAnItemThatChangedAfterItsPlanWasShownWaitsForApprovalAgain(t *testing.T) {
	t.Parallel()
	for name, seed := range map[string]func(t *testing.T, w testserver.CommandWitness, issue string) changedSinceCase{
		"a_delete_after_an_edit": func(t *testing.T, w testserver.CommandWitness, issue string) changedSinceCase {
			id := changedSinceID(t, changedSinceWrite(t, w, "comment", http.MethodPost, "/api/v2/issues/"+issue+"/comments",
				map[string]any{"body": "The ferry leaves at nine."}, http.StatusCreated))
			return changedSinceCase{
				change: apitest.CommandCall(t, http.MethodDelete, "/api/v2/comments/"+id, nil),
				edit: func(t *testing.T) {
					changedSinceWrite(t, w, "edit the comment", http.MethodPatch, "/api/v2/comments/"+id, map[string]any{"body": "The ferry leaves at ten."}, http.StatusOK)
				},
				shows: changedSinceMember("body", "The ferry leaves at ten."),
				done: func(t *testing.T) {
					var read struct {
						DeletedAt *string `json:"deleted_at"`
					}
					if err := json.Unmarshal(changedSinceWrite(t, w, "read the comment", http.MethodGet, "/api/v2/comments/"+id, nil, http.StatusOK), &read); err != nil || read.DeletedAt == nil {
						t.Errorf("the comment stands after the approved delete (%v), want it deleted", err)
					}
				},
			}
		},
		"a_document_rename": func(t *testing.T, w testserver.CommandWitness, issue string) changedSinceCase {
			id := testserver.CreateIssueDocument(t, w.Alice, issue, "tide-notes.md", "# Tide notes\n\nHigh water at noon.\n").ID
			path := "/api/v2/artifacts/" + id
			return changedSinceCase{
				change: apitest.CommandCall(t, http.MethodPatch, path, map[string]any{"name": "tide-table.md"}),
				edit: func(t *testing.T) {
					changedSinceWrite(t, w, "rename the document", http.MethodPatch, path, map[string]any{"name": "harbour-notes.md"}, http.StatusOK)
				},
				shows: changedSinceMember("name", "harbour-notes.md"),
				done: func(t *testing.T) {
					var read struct{ Name string }
					if err := json.Unmarshal(changedSinceWrite(t, w, "read the document", http.MethodGet, path, nil, http.StatusOK), &read); err != nil || read.Name != "tide-table.md" {
						t.Errorf("the document is named %q (%v) after the approved rename, want tide-table.md", read.Name, err)
					}
				},
			}
		},
		"an_ask_reword": func(t *testing.T, w testserver.CommandWitness, issue string) changedSinceCase {
			id := changedSinceID(t, changedSinceWrite(t, w, "ask", http.MethodPost, "/api/v2/issues/"+issue+"/asks",
				map[string]any{"question": "Does the ferry sail on Friday?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}}}, http.StatusCreated))
			path := "/api/v2/asks/" + id
			return changedSinceCase{
				change: apitest.CommandCall(t, http.MethodPatch, path, map[string]any{"question": "Does the ferry sail on Saturday?"}),
				edit: func(t *testing.T) {
					changedSinceWrite(t, w, "reword the ask", http.MethodPatch, path, map[string]any{"question": "Does the ferry sail on Sunday?"}, http.StatusOK)
				},
				shows: changedSinceMember("question", "Does the ferry sail on Sunday?"),
				done: func(t *testing.T) {
					var read struct{ Question string }
					if err := json.Unmarshal(changedSinceWrite(t, w, "read the ask", http.MethodGet, path, nil, http.StatusOK), &read); err != nil || read.Question != "Does the ferry sail on Saturday?" {
						t.Errorf("the ask reads %q (%v) after the approved reword, want the Saturday question", read.Question, err)
					}
				},
			}
		},
		"a_priority_rename": func(t *testing.T, w testserver.CommandWitness, issue string) changedSinceCase {
			const id = "ferry-times"
			apitest.CreateTestPriority(t, w.Alice, map[string]any{"id": id, "title": "Ferry times", "owner": "alice"}, "")
			path := "/api/v2/priorities/" + id
			return changedSinceCase{
				change: apitest.CommandCall(t, http.MethodPatch, path, map[string]any{"title": "Ferry timetable"}),
				edit: func(t *testing.T) {
					changedSinceWrite(t, w, "rename the priority", http.MethodPatch, path, map[string]any{"title": "Harbour times"}, http.StatusOK)
				},
				shows: changedSinceMember("title", "Harbour times"),
				done: func(t *testing.T) {
					if title := apitest.ReadTestPriority(t, w.Alice, id).Title; title != "Ferry timetable" {
						t.Errorf("the priority is called %q after the approved rename, want Ferry timetable", title)
					}
				},
			}
		},
		"a_close_with_a_new_question": func(t *testing.T, w testserver.CommandWitness, issue string) changedSinceCase {
			ask := func(question string) {
				changedSinceWrite(t, w, "ask on the issue", http.MethodPost, "/api/v2/issues/"+issue+"/asks",
					map[string]any{"question": question, "options": []map[string]string{{"label": "Yes"}, {"label": "No"}}}, http.StatusCreated)
			}
			ask("Is the pier open?")
			return changedSinceCase{
				change: apitest.CommandCall(t, http.MethodPatch, "/api/v2/issues/"+issue, map[string]any{"status": "done"}),
				edit:   func(t *testing.T) { ask("Is the ramp repaired?") },
				shows:  func(row goingplan.Row) bool { return strings.Contains(row.Also, "withdraws 2 open questions") },
				done: func(t *testing.T) {
					var read struct{ Status string }
					if err := json.Unmarshal(changedSinceWrite(t, w, "read the issue", http.MethodGet, "/api/v2/issues/"+issue, nil, http.StatusOK), &read); err != nil || read.Status != "done" {
						t.Errorf("the issue is %q (%v) after the approved close, want done", read.Status, err)
					}
				},
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
			c := seed(t, w, issue)
			path, client := w.Propose(t, "change the ferry work", c.change)
			shown := w.ReadPlan(t, path)
			if len(shown.Rows) != 1 || c.shows(shown.Rows[0]) {
				t.Fatalf("control: the plan shows %+v before the item changed, want one row that does not yet show the change", shown.Rows)
			}
			c.edit(t)
			tick := apitest.CommandTick{Row: 0, Tick: true}
			if res := w.Review(t, path, shown, tick); res.Code != http.StatusOK && res.Code != http.StatusConflict {
				t.Fatalf("the approval of the plan as it was shown answered %d %s", res.Code, res.Body)
			}
			if claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "changed-since-witness"}); err != nil || claim.Run != nil {
				t.Fatalf("the approval of a row whose item changed after the plan showed it released the row to a worker: %+v, %v", claim.Run, err)
			}
			fresh := w.ReadPlan(t, path)
			if fresh.Version == shown.Version || fresh.State != "waiting" || len(fresh.Rows) != 1 || fresh.Rows[0].State != "waiting" || !c.shows(fresh.Rows[0]) {
				t.Fatalf("after the item changed the plan is %s with rows %+v, want a new version whose row shows the item as it is now and waits", fresh.State, fresh.Rows)
			}
			apitest.RequireCommandStatus(t, "approve the row as it shows the item now", w.Review(t, path, fresh, tick), http.StatusOK)
			apitest.ApplyCommandRows(t, client, fresh.Run, []int{0})
			c.done(t)
		})
	}
}
