//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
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
// renames a document or a priority, rewords an ask, resolves an ask, retracts a check result, or
// closes an issue with an open question. The item changes outside the bar after the plan shows it.
// The approval of the plan as it was shown writes nothing and releases nothing to a worker: the row
// shows the item as it is now and waits for approval again, and the approval of that row writes its
// change once.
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
		"a_resolve_after_a_reword": func(t *testing.T, w testserver.CommandWitness, issue string) changedSinceCase {
			id := changedSinceID(t, changedSinceWrite(t, w, "ask", http.MethodPost, "/api/v2/issues/"+issue+"/asks",
				map[string]any{"question": "Does the ferry sail on Saturday?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}}}, http.StatusCreated))
			path := "/api/v2/asks/" + id
			return changedSinceCase{
				change: apitest.CommandCall(t, http.MethodPut, path+"/state", map[string]any{"state": "resolved", "reason": "The timetable answers it."}),
				edit: func(t *testing.T) {
					changedSinceWrite(t, w, "reword the ask", http.MethodPatch, path, map[string]any{"question": "Does the ferry sail on Sunday?"}, http.StatusOK)
				},
				shows: changedSinceMember("question", "Does the ferry sail on Sunday?"),
				done: func(t *testing.T) {
					var read struct{ State string }
					if err := json.Unmarshal(changedSinceWrite(t, w, "read the ask", http.MethodGet, path, nil, http.StatusOK), &read); err != nil || read.State != "resolved" {
						t.Errorf("the ask is %q (%v) after the approved resolve, want resolved", read.State, err)
					}
				},
			}
		},
		"a_suggestion_accept_after_its_text_changed": func(t *testing.T, w testserver.CommandWitness, issue string) changedSinceCase {
			document := testserver.CreateIssueDocument(t, w.Alice, issue, "tide-notes.md", "# Tide notes\n\nHigh water at noon.\n")
			id := changedSinceID(t, changedSinceWrite(t, w, "suggest", http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{
				"body": "Say when it really is.", "anchor": map[string]string{"artifact": document.ID, "quote": "High water at noon."},
				"suggestion": map[string]string{"replace_with": "High water at one."},
			}, http.StatusCreated))
			path := "/api/v2/comments/" + id
			return changedSinceCase{
				change: apitest.CommandCall(t, http.MethodPut, path+"/state", map[string]any{"state": "accepted"}),
				edit: func(t *testing.T) {
					apitest.SeedExec(t, w.Db, "rewrite the suggestion's text", `update comments set suggestion = jsonb_set(suggestion, '{replace_with}', '"High water at two."')
						where id = $1::uuid`, id)
				},
				shows: func(row goingplan.Row) bool {
					var now struct {
						Suggestion struct {
							ReplaceWith string `json:"replace_with"`
						}
					}
					return json.Unmarshal(row.Before, &now) == nil && now.Suggestion.ReplaceWith == "High water at two."
				},
				done: func(t *testing.T) {
					var read struct{ Suggestion struct{ Accepted *bool } }
					if err := json.Unmarshal(changedSinceWrite(t, w, "read the suggestion", http.MethodGet, path, nil, http.StatusOK), &read); err != nil || read.Suggestion.Accepted == nil || !*read.Suggestion.Accepted {
						t.Errorf("the suggestion is accepted=%v (%v) after the approved accept, want true", read.Suggestion.Accepted, err)
					}
				},
			}
		},
		"a_suggestion_accept_after_its_quote_changed": func(t *testing.T, w testserver.CommandWitness, issue string) changedSinceCase {
			document := testserver.CreateIssueDocument(t, w.Alice, issue, "tide-notes.md", "# Tide notes\n\nHigh water at noon.\n\nLow water at six.\n")
			id := changedSinceID(t, changedSinceWrite(t, w, "suggest", http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{
				"body": "Say when it really is.", "anchor": map[string]string{"artifact": document.ID, "quote": "High water at noon."},
				"suggestion": map[string]string{"replace_with": "High water at one."},
			}, http.StatusCreated))
			path := "/api/v2/comments/" + id
			return changedSinceCase{
				change: apitest.CommandCall(t, http.MethodPut, path+"/state", map[string]any{"state": "accepted"}),
				edit: func(t *testing.T) {
					changedSinceWrite(t, w, "change the quoted words", http.MethodPost, "/api/v2/artifacts/"+document.ID+"/edits", map[string]any{
						"ops": []map[string]string{{"op": "replace", "find": "noon", "with": "half past noon"}}}, http.StatusOK)
				},
				shows: func(row goingplan.Row) bool { return row.Document != nil && row.Document.Version == 2 },
				done: func(t *testing.T) {
					var read struct{ Suggestion struct{ Accepted *bool } }
					if err := json.Unmarshal(changedSinceWrite(t, w, "read the suggestion", http.MethodGet, path, nil, http.StatusOK), &read); err != nil || read.Suggestion.Accepted == nil || !*read.Suggestion.Accepted {
						t.Errorf("the suggestion is accepted=%v (%v) after the approved accept, want true", read.Suggestion.Accepted, err)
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
		"a_rename_of_a_priority_past_the_first_page": func(t *testing.T, w testserver.CommandWitness, issue string) changedSinceCase {
			for at := range 60 {
				apitest.CreateTestPriority(t, w.Alice, map[string]any{"id": fmt.Sprintf("harbour-%02d", at), "title": fmt.Sprintf("Harbour work %02d", at), "owner": "alice"}, "")
			}
			var listed struct{ Items []struct{ ID, Title string } }
			if err := json.Unmarshal(changedSinceWrite(t, w, "list the priorities", http.MethodGet, "/api/v2/priorities?limit=200", nil, http.StatusOK), &listed); err != nil || len(listed.Items) < 56 {
				t.Fatalf("the priorities list %d items (%v), want the 60 seeded", len(listed.Items), err)
			}
			id, was := listed.Items[55].ID, listed.Items[55].Title
			path := "/api/v2/priorities/" + id
			return changedSinceCase{
				change: apitest.CommandCall(t, http.MethodPatch, path, map[string]any{"title": "Pier timetable"}),
				edit: func(t *testing.T) {
					changedSinceWrite(t, w, "rename the priority", http.MethodPatch, path, map[string]any{"title": was + " moved"}, http.StatusOK)
				},
				shows: changedSinceMember("title", was+" moved"),
				done: func(t *testing.T) {
					if title := apitest.ReadTestPriority(t, w.Alice, id).Title; title != "Pier timetable" {
						t.Errorf("the priority past the first page is called %q after the approved rename, want Pier timetable", title)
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
		"a_retraction_after_the_same_one_outside_the_bar": func(t *testing.T, w testserver.CommandWitness, issue string) changedSinceCase {
			apitest.UploadDocument(t, w.Alice, "/api/v1/issues/"+issue, "verification.md", apitest.TwoChecks)
			id := apitest.RecordResultAsSession(t, w.Handler, issue, "ses-tide-recorder", apitest.ResultBody("k1", "fail", apitest.HeadCommit, nil)).ID
			path := "/api/v2/results/" + id + "/state"
			const reason = "The run read last year's tide table."
			retraction := map[string]any{"state": "retracted", "reason": reason}
			return changedSinceCase{
				change: apitest.CommandCall(t, http.MethodPut, path, retraction),
				edit: func(t *testing.T) {
					changedSinceWrite(t, w, "retract the result", http.MethodPut, path, retraction, http.StatusOK)
				},
				shows: func(row goingplan.Row) bool {
					var now struct{ Retracted *struct{ Reason string } }
					return json.Unmarshal(row.Before, &now) == nil && now.Retracted != nil && now.Retracted.Reason == reason
				},
				done: func(t *testing.T) {
					if stored, held := apitest.StoredRetraction(t, w.Db, id); !held || stored.Reason != reason {
						t.Errorf("the result's retraction is %+v (held %v) after the approved retraction, want the one made outside the bar", stored, held)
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

// TestAnApprovedRowReadsItsRecordOnceItHoldsItsRunsWriteLock: an approved rename waits for its
// run's write lock, which another write holds, and the document is renamed meanwhile. The row reads
// the document once it holds the lock, so it shows the name now and waits for approval again, and
// the rename made meanwhile stands.
func TestAnApprovedRowReadsItsRecordOnceItHoldsItsRunsWriteLock(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	document := "/api/v2/artifacts/" + testserver.CreateIssueDocument(t, w.Alice, issue, "tide-notes.md", "# Tide notes\n\nHigh water at noon.\n").ID
	path, client := w.Propose(t, "rename the tide notes", apitest.CommandCall(t, http.MethodPatch, document, map[string]any{"name": "tide-table.md"}))
	apitest.RequireCommandStatus(t, "approve the rename", w.Review(t, path, w.ReadPlan(t, path), apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	run, step := apitest.ClaimCommandRows(t, client, apitest.RunIDOf(path), []int{0})
	holder, err := w.Db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(t.Context()) }()
	if err := apiMoveGoing.LockGoingWrites(t.Context(), holder, run.ID); err != nil {
		t.Fatal(err)
	}
	row, answered := run.Rows[0], make(chan error, 1)
	go func() {
		_, err := client.Call(context.WithoutCancel(t.Context()), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
			Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
		answered <- err
	}()
	storetest.WaitForLockWaiters(t, holder, 1)
	changedSinceWrite(t, w, "rename the document while the row waits for its run", http.MethodPatch, document, map[string]any{"name": "harbour-notes.md"}, http.StatusOK)
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	apitest.RequireAgentCode(t, testwait.Receive(t, "the row once its run's write lock is free", answered), apicode.AgentRowWaits.FrameName())
	var read struct{ Name string }
	if err := json.Unmarshal(changedSinceWrite(t, w, "read the document", http.MethodGet, document, nil, http.StatusOK), &read); err != nil || read.Name != "harbour-notes.md" {
		t.Fatalf("the document is named %q (%v), want the rename made while the row waited to stand", read.Name, err)
	}
	if fresh := w.ReadPlan(t, path); fresh.State != "waiting" || fresh.Rows[0].State != "waiting" || !changedSinceMember("name", "harbour-notes.md")(fresh.Rows[0]) {
		t.Fatalf("the plan is %s with its row %s showing %s, want it waiting again with the name now", fresh.State, fresh.Rows[0].State, fresh.Rows[0].Before)
	} else if !fresh.Rows[0].ChangedSinceApproval {
		t.Errorf("the row that waits again reads %+v, want it marked changed since its approval, so the person reads why it waits", fresh.Rows[0])
	}
}

// TestAnApprovedRowWhoseWriteMeetsAnotherReadsItsRecordAgainBeforeItWritesAgain: the first attempt of
// an approved rename meets another write in the database, and the document changes before the rename
// is sent again. A document renamed meanwhile keeps that name: the row shows it and waits for approval
// again. A document whose text alone changed, which the row does not show, is renamed as approved, as
// is one that did not change: the person sees nothing of the write that met another.
func TestAnApprovedRowWhoseWriteMeetsAnotherReadsItsRecordAgainBeforeItWritesAgain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		meanwhile func(t *testing.T, w testserver.CommandWitness, issue, document string)
		named     string
		waits     bool
	}{
		"the_document_renamed_meanwhile": {func(t *testing.T, w testserver.CommandWitness, _, document string) {
			changedSinceWrite(t, w, "rename the document after the first attempt of the row's write", http.MethodPatch, document, map[string]any{"name": "harbour-notes.md"}, http.StatusOK)
		}, "harbour-notes.md", true},
		"its_text_changed_meanwhile": {func(t *testing.T, w testserver.CommandWitness, issue, _ string) {
			apitest.AsOfUpload(t, w.Alice, "/api/v1/issues/"+issue, "tide-notes.md", "# Tide notes\n\nHigh water at one.\n")
		}, "tide-table.md", false},
		"nothing_changed_meanwhile": {nil, "tide-table.md", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
			document := "/api/v2/artifacts/" + testserver.CreateIssueDocument(t, w.Alice, issue, "tide-notes.md", "# Tide notes\n\nHigh water at noon.\n").ID
			path, client := w.Propose(t, "rename the tide notes", apitest.CommandCall(t, http.MethodPatch, document, map[string]any{"name": "tide-table.md"}))
			apitest.RequireCommandStatus(t, "approve the rename", w.Review(t, path, w.ReadPlan(t, path), apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
			run, step := apitest.ClaimCommandRows(t, client, apitest.RunIDOf(path), []int{0})
			apitest.ExpectConflict(t)
			(*api.ServerConflictHookForTest(w.Server)) = &core.WriteConflictHookForTest{}
			writes := testserver.GoingWritesOf(w.Server)
			canonical, first, conflicting := writes.Handler(), new(atomic.Bool), http.NewServeMux()
			armed := make(chan func() []core.WriteAttemptTraceForTest, 1)
			conflicting.HandleFunc("/", func(rw http.ResponseWriter, r *http.Request) {
				if first.CompareAndSwap(false, true) {
					armed <- testserver.RefuseCommits(w.Server, r.Method+" "+r.URL.Path, 1)
				}
				canonical.ServeHTTP(rw, r)
			})
			writes.Put(conflicting)
			change := func() {
				if tc.meanwhile != nil {
					tc.meanwhile(t, w, issue, document)
				}
			}
			inside := new(atomic.Bool)
			api.SetServerWriteAttemptWaitForTest(w.Server, func() time.Duration {
				api.SetServerWriteAttemptWaitForTest(w.Server, nil)
				inside.Store(true)
				change()
				return 0
			})
			row := run.Rows[0]
			call := func() error {
				_, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
					Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
				return err
			}
			called := call()
			if attempts := testwait.Receive(t, "the first attempt of the row's write", armed)(); len(attempts) == 0 || attempts[0].CaseID == "" {
				t.Fatalf("control: the rename ran %+v, want a first attempt that met the armed conflict", attempts)
			}
			if !inside.Load() {
				apitest.RequireAgentCode(t, called, apicode.AgentCallFailed.FrameName())
				change()
				called = call()
			}
			var read struct{ Name string }
			if err := json.Unmarshal(changedSinceWrite(t, w, "read the document", http.MethodGet, document, nil, http.StatusOK), &read); err != nil || read.Name != tc.named {
				t.Fatalf("the document is named %q (%v) after the row's write answered %v, want %q", read.Name, err, called, tc.named)
			}
			fresh := w.ReadPlan(t, path)
			if !tc.waits {
				if called != nil || fresh.Rows[0].State != "done" || fresh.Rows[0].Reason != "" {
					t.Fatalf("the row's write answered %v and the row is %s with the reason %q, want the rename written once and the row done", called, fresh.Rows[0].State, fresh.Rows[0].Reason)
				}
				return
			}
			apitest.RequireAgentCode(t, called, apicode.AgentRowWaits.FrameName())
			if fresh.State != "waiting" || fresh.Rows[0].State != "waiting" || !changedSinceMember("name", tc.named)(fresh.Rows[0]) {
				t.Fatalf("the plan is %s with its row %s showing %s, want it waiting again with the name now", fresh.State, fresh.Rows[0].State, fresh.Rows[0].Before)
			}
		})
	}
}

// TestAQuestionThatOpensAfterTheApprovalOfACloseMakesTheCloseWaitAgain: the person approves the close
// of an issue, which withdraws its one open question, and a second question opens before the close is
// written. The write withdraws nothing: the row says what the close does now and waits for approval
// again, also where an earlier row of the plan that cannot change what the close does, a comment,
// landed first. Where an earlier row that can change it landed, a question the plan itself asks, the
// close is written as approved.
func TestAQuestionThatOpensAfterTheApprovalOfACloseMakesTheCloseWaitAgain(t *testing.T) {
	t.Parallel()
	for name, before := range map[string]struct {
		path    string
		body    map[string]any
		changes bool
	}{
		"alone":           {},
		"after_a_comment": {path: "/comments", body: map[string]any{"body": "The ferry work is finished."}},
		"after_a_question_of_the_plan": {path: "/asks", body: map[string]any{"question": "Is the gate locked?",
			"options": []map[string]string{{"label": "Yes"}, {"label": "No"}}}, changes: true},
	} {
		earlier := before.path != ""
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
			ask := func(question string) {
				changedSinceWrite(t, w, "ask on the issue", http.MethodPost, "/api/v2/issues/"+issue+"/asks",
					map[string]any{"question": question, "options": []map[string]string{{"label": "Yes"}, {"label": "No"}}}, http.StatusCreated)
			}
			ask("Is the pier open?")
			changes := []agentwire.PlanChange{apitest.CommandCall(t, http.MethodPatch, "/api/v2/issues/"+issue, map[string]any{"status": "done"})}
			if earlier {
				changes = append([]agentwire.PlanChange{apitest.CommandCall(t, http.MethodPost, "/api/v2/issues/"+issue+before.path, before.body)}, changes...)
			}
			closing := len(changes) - 1
			path, client := w.Propose(t, "close the ferry work", changes...)
			shown := w.ReadPlan(t, path)
			if len(shown.Rows) != len(changes) || shown.Rows[closing].Also != "Also withdraws 1 open question." {
				t.Fatalf("control: the plan shows %+v, want its close to say that it withdraws the one open question", shown.Rows)
			}
			var ticks []apitest.CommandTick
			var rows []int
			for row := range changes {
				ticks, rows = append(ticks, apitest.CommandTick{Row: row, Tick: true}), append(rows, row)
			}
			apitest.RequireCommandStatus(t, "approve the plan", w.Review(t, path, shown, ticks...), http.StatusOK)
			run, step := apitest.ClaimCommandRows(t, client, apitest.RunIDOf(path), rows)
			call := func(at int) (agentwire.CallAnswer, error) {
				row := run.Rows[at]
				return client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
					Step: step + at, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
			}
			if earlier {
				if answer, err := call(0); err != nil || answer.Status != http.StatusCreated {
					t.Fatalf("the earlier row answered %d %s, %v, want it written", answer.Status, answer.Body, err)
				}
			}
			ask("Is the ramp repaired?")
			answer, err := call(closing)
			var read struct{ Status string }
			if err := json.Unmarshal(changedSinceWrite(t, w, "read the issue", http.MethodGet, "/api/v2/issues/"+issue, nil, http.StatusOK), &read); err != nil {
				t.Fatal(err)
			}
			if before.changes {
				if err != nil || answer.Status != http.StatusOK || read.Status != "done" {
					t.Fatalf("the close after an earlier row answered %d %s, %v, and the issue is %q, want it closed as approved", answer.Status, answer.Body, err, read.Status)
				}
				return
			}
			apitest.RequireAgentCode(t, err, apicode.AgentRowWaits.FrameName())
			if read.Status == "done" {
				t.Fatalf("the issue is closed, want the close that would withdraw a question the person never saw left unwritten")
			}
			if fresh := w.ReadPlan(t, path); fresh.State != "waiting" || fresh.Rows[closing].State != "waiting" || fresh.Rows[closing].Also != "Also withdraws 2 open questions." {
				t.Fatalf("the plan is %s with its row %s saying %q, want it waiting again and saying that the close withdraws both questions", fresh.State, fresh.Rows[closing].State, fresh.Rows[closing].Also)
			}
		})
	}
}

// TestARemovalOfARecordThatNoLabelCallsComparesWhatItsWriteSetsAndNotItsTime: the removal of a
// project's Legion daemon, a record no list calls by a label, shows the daemon's state_url, the
// member that the daemon's own write sets. After the plan shows it, the daemon is named again at the
// same URL, which moves only its updated_at: the approval removes it without waiting. Named at
// another URL, the row shows that URL and waits for approval again.
func TestARemovalOfARecordThatNoLabelCallsComparesWhatItsWriteSetsAndNotItsTime(t *testing.T) {
	t.Parallel()
	const named = "https://legion.d.example"
	for name, now := range map[string]string{"the_same_url_again": named, "another_url": "https://legion-two.d.example"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
			daemon := "/api/v2/projects/" + apitest.CommandWitnessProject + "/legion/daemon"
			name := func(url string) {
				changedSinceWrite(t, w, "name the daemon", http.MethodPut, daemon, map[string]any{"state_url": url}, http.StatusOK)
			}
			name(named)
			written := func() string {
				var read struct {
					UpdatedAt string `json:"updated_at"`
				}
				if err := json.Unmarshal(changedSinceWrite(t, w, "read the daemon", http.MethodGet, daemon, nil, http.StatusOK), &read); err != nil {
					t.Fatal(err)
				}
				return read.UpdatedAt
			}
			path, client := w.Propose(t, "stop reading the Legion daemon", apitest.CommandCall(t, http.MethodDelete, daemon, nil))
			shown := w.ReadPlan(t, path)
			if len(shown.Rows) != 1 || string(shown.Rows[0].Before) != `{"state_url":"`+named+`"}` {
				t.Fatalf("the plan shows %+v, want one row that shows the daemon's state_url alone", shown.Rows)
			}
			was := written()
			name(now)
			if written() == was {
				t.Fatalf("control: the daemon named again still reads updated_at %s, want it moved", was)
			}
			tick := apitest.CommandTick{Row: 0, Tick: true}
			if now != named {
				if res := w.Review(t, path, shown, tick); res.Code != http.StatusOK && res.Code != http.StatusConflict {
					t.Fatalf("the approval answered %d %s", res.Code, res.Body)
				}
				if fresh := w.ReadPlan(t, path); fresh.State != "waiting" || !changedSinceMember("state_url", now)(fresh.Rows[0]) {
					t.Fatalf("after the daemon moved the plan is %s with rows %+v, want its row to show the URL now and wait", fresh.State, fresh.Rows)
				}
				return
			}
			apitest.RequireCommandStatus(t, "approve the removal as it was shown", w.Review(t, path, shown, tick), http.StatusOK)
			apitest.ApplyCommandRows(t, client, apitest.RunIDOf(path), []int{0})
			if body := changedSinceWrite(t, w, "read the daemon", http.MethodGet, daemon, nil, http.StatusOK); strings.TrimSpace(string(body)) != "null" {
				t.Fatalf("the daemon reads %s after the approved removal, want none", body)
			}
		})
	}
}

// TestARowWhoseItemLiesPastThePagesItsPlanReadsIsJudgedByItsWrite: a rename of a priority that lies
// past the pages of the priorities list that a plan reads. The plan the page reads shows nothing of
// the priority as it is, says in fixed words that Dispatch could not read it, and is not refused as
// gone. The priority is renamed outside the bar, and the approval of the plan as it was shown writes
// the rename once: the write alone judges the priority. Its server's plans read 400 rows of a list
// (PlanListedRows) where a server reads 3,000, so the list is 410 priorities.
func TestARowWhoseItemLiesPastThePagesItsPlanReadsIsJudgedByItsWrite(t *testing.T) {
	t.Parallel()
	listed := 2 * question.ListedPage
	w := testserver.NewCookieCommandWitness(t, storetest.Open(t), false, func(options *testserver.TestServerOptions) { options.PlanListedRows = listed })
	seeded := listed + 10
	apitest.SeedExec(t, w.Db, "write priorities past the rows that a plan reads", `
		with made as (
			insert into priority_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			select 'priority', 'pier-' || lpad(n::text, 4, '0'), 'priority', 'project', 'live',
				jsonb_build_object('title', 'Pier work ' || lpad(n::text, 4, '0'), 'description', '', 'owner', 'alice', 'rank', 'a' || lpad(n::text, 4, '0')),
				now(), '{"kind": "user", "id": "alice"}'::jsonb, 0
			from generate_series(0, $1::int - 1) n
			returning id, attributes, made_at, made_by
		)
		insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select 'priority', made.id, stated.kind, 'value', stated.value, made.made_at, made.made_by, 0, true
		from made cross join lateral (values ('visibility', 'project'), ('state', 'live'), ('description', ''),
			('owner', 'alice'), ('rank', made.attributes->>'rank'), ('title', made.attributes->>'title')) stated(kind, value)`, seeded)
	var past struct{ Items []struct{ ID, Title string } }
	read := fmt.Sprintf("/api/v2/priorities?limit=50&offset=%d", listed)
	if err := json.Unmarshal(changedSinceWrite(t, w, "list the priorities past the rows a plan reads", http.MethodGet, read, nil, http.StatusOK), &past); err != nil || len(past.Items) == 0 {
		t.Fatalf("the priorities list %d items past the first %d (%v), want some of the %d seeded", len(past.Items), listed, err, seeded)
	}
	id, was := past.Items[0].ID, past.Items[0].Title
	var pages atomic.Int64
	w.DuringEachReadOf("/api/v2/priorities", func() { pages.Add(1) })
	path, client := w.Propose(t, "rename a pier priority", apitest.CommandCall(t, http.MethodPatch, "/api/v2/priorities/"+id, map[string]any{"title": "Pier timetable"}))
	shown := w.ReadPlan(t, path)
	if len(shown.Rows) != 1 || shown.Rows[0].State != "waiting" || string(shown.Rows[0].Before) != "null" ||
		shown.Rows[0].Also != "Dispatch could not read what this changes: the list is longer than it reads." {
		t.Fatalf("the plan shows %+v, want one waiting row that shows nothing of a priority past the pages it reads and says so", shown.Rows)
	}
	changedSinceWrite(t, w, "rename the priority outside the bar", http.MethodPatch, "/api/v2/priorities/"+id, map[string]any{"title": was + " moved"}, http.StatusOK)
	apitest.RequireCommandStatus(t, "approve the plan as it was shown", w.Review(t, path, shown, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	if approved := w.ReadPlan(t, path); approved.State != "approved" || approved.Rows[0].State != "approved" || approved.Rows[0].Also != shown.Rows[0].Also {
		t.Fatalf("the approval left the plan %s with its row %s saying %q, want it approved as it was shown", approved.State, approved.Rows[0].State, approved.Rows[0].Also)
	}
	apitest.ApplyCommandRows(t, client, shown.Run, []int{0})
	if title := apitest.ReadTestPriority(t, w.Alice, id).Title; title != "Pier timetable" {
		t.Errorf("the priority past the pages read is called %q after the approved rename, want Pier timetable", title)
	}
	if read, want := pages.Load(), int64(7*listed/question.ListedPage); read != want {
		t.Errorf("the plan read %d pages of the priorities, want %d: the whole list once in each of seven passes over the plan, its build, "+
			"the write the run tries before the approval, the read of the plan, its approval, the read of the approved plan, the listing "+
			"of the rows to run and the check before the write", read, want)
	}
}
