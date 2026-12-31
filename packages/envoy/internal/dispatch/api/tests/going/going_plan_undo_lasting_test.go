//go:build testhooks

package going_test

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
)

func undoLineOf(t *testing.T, undone goingplan.Undo, row int) goingplan.UndoLine {
	t.Helper()
	at := slices.IndexFunc(undone.Lines, func(line goingplan.UndoLine) bool { return line.Row == row })
	if at < 0 {
		t.Fatalf("the undo has no line for change %d: %+v", row+1, undone)
	}
	return undone.Lines[at]
}

func requireUndoField(t *testing.T, line goingplan.UndoLine, field string, ok bool, message string) {
	t.Helper()
	if len(line.Fields) != 1 || line.Fields[0].Field != field || line.Fields[0].OK != ok || line.Fields[0].Message != message {
		t.Fatalf("change %d undid %+v, want %s ok=%t %q", line.Row+1, line.Fields, field, ok, message)
	}
}

func TestUndoTriesAgainAReversalThatDispatchRefusedOnceNothingRefusesIt(t *testing.T) {
	t.Parallel()
	for _, obstacle := range []string{"loop", "closed"} {
		for _, gone := range []string{"before_the_first_undo", "after_the_first_undo"} {
			t.Run(obstacle+"/"+gone, func(t *testing.T) {
				t.Parallel()
				w := testserver.NewCommandWitness(t)
				blocked := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
				blocker, renamed := w.FileIssue(t, "Harbour work"), w.FileIssue(t, "Pier work")
				bob := func(doing, issue string, body map[string]any) {
					t.Helper()
					apitest.RequireCommandStatus(t, doing, apitest.DispatchRequest(t, w.Bob, http.MethodPatch, "/api/v2/issues/"+issue, body, ""), http.StatusOK)
				}
				bob("make the ferry work wait on the harbour work", blocked, map[string]any{"needs_add": []string{blocker}})
				path := w.CarryOutAll(t, "rename the pier work and let the ferry work stop waiting",
					apitest.E4Rename(t, renamed, "Renamed pier work"),
					agentwire.PlanChange{Tool: "dispatch_issue_blocker_remove", Arguments: apitest.CommandJSON(t, map[string]any{"issue": blocked, "blocked_by": []string{blocker}})})
				if obstacle == "loop" {
					bob("make the harbour work wait on the ferry work", blocker, map[string]any{"needs_add": []string{blocked}})
				} else {
					bob("close the ferry work", blocked, map[string]any{"status": "done"})
				}
				clear := func() {
					t.Helper()
					if obstacle == "loop" {
						bob("let the harbour work stop waiting", blocker, map[string]any{"needs_remove": []string{blocked}})
					} else {
						bob("open the ferry work again", blocked, map[string]any{"status": "todo"})
					}
				}
				waits := func() bool {
					t.Helper()
					var waits bool
					if err := w.Db.Pool.QueryRow(t.Context(), `select exists (select from issue_links
						where issue_key = $1 and target_key = $2 and kind = 'blocked_by')`, blocked, blocker).Scan(&waits); err != nil {
						t.Fatal(err)
					}
					return waits
				}
				if gone == "before_the_first_undo" {
					clear()
					undone := w.Undo(t, path, http.StatusOK)
					requireUndoField(t, undoLineOf(t, undone, 1), "blocked_by", true, "reversed")
					requireUndoField(t, undoLineOf(t, undone, 0), "title", true, "reversed")
					if !waits() {
						t.Fatal("control: the first Undo, with nothing in its way, did not make the ferry work wait on the harbour work again")
					}
					return
				}
				res := apitest.ReverseCommand(w.Alice, path)
				apitest.RequireCommandStatus(t, "the first Undo", res, http.StatusOK)
				first := apitest.DecodeBody[goingplan.Undo](t, res)
				refused := undoLineOf(t, first, 1)
				if len(refused.Fields) != 1 || refused.Fields[0].Field != "blocked_by" || refused.Fields[0].OK {
					t.Fatalf("the first Undo says %+v of the blocker, want it refused", refused)
				}
				requireUndoField(t, undoLineOf(t, first, 0), "title", true, "reversed")
				apitest.E4IssueTitle(t, w.Alice, renamed, "", "Pier work")
				if waits() {
					t.Fatal("control: the refused Undo made the ferry work wait on the harbour work")
				}
				var stored int
				if err := w.Db.Pool.QueryRow(t.Context(), `select count(*) from going_plan_landings where run_id = $1::uuid and row = 1 and reversal is not null`,
					strings.TrimPrefix(path, apitest.CommandBarRuns+"/")).Scan(&stored); err != nil || stored != 0 {
					t.Fatalf("the refused reversal is stored %d times (%v), want never, so that a later Undo tries it again", stored, err)
				}
				if told := refused.Fields[0].Message; !strings.HasPrefix(told, "kept; Dispatch refused to reverse it: ") {
					t.Errorf("the first Undo says %q of the blocker, want Dispatch's refusal and why", told)
				}

				clear()
				second := w.Undo(t, path, http.StatusOK)
				requireUndoField(t, undoLineOf(t, second, 1), "blocked_by", true, "reversed")
				requireUndoField(t, undoLineOf(t, second, 0), "title", true, "reversed")
				if !waits() {
					t.Errorf("after the obstacle went, a second Undo did not make the ferry work wait on the harbour work again")
				}
			})
		}
	}
}

func TestAnUndoThatDispatchRefusedAnswersTheSameUnderItsKey(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	path := w.CarryOutAll(t, "rename the ferry work", apitest.E4Rename(t, issue, "Renamed ferry work"))
	routes := *api.ServerGoingWritesForTest(w.Server)
	w.AnswerWritesTo(issue, apicode.ParentStatusConflict.Status(), core.ErrorBodyForTest{Code: apicode.ParentStatusConflict.Name(), Error: "the write was refused"})
	send := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, path+"/reversal", nil)
		req.Header.Set(contracts.IdempotencyKeyHeader, "refused-undo")
		res := httptest.NewRecorder()
		w.Alice.ServeHTTP(res, req)
		return res
	}
	first := send()
	apitest.RequireCommandStatus(t, "the refused Undo", first, http.StatusOK)
	requireUndoField(t, undoLineOf(t, apitest.DecodeBody[goingplan.Undo](t, first), 0), "title", false, "kept; Dispatch refused to reverse it: the write was refused")
	*api.ServerGoingWritesForTest(w.Server) = routes
	again := send()
	if again.Code != http.StatusOK || !apitest.Replayed(again) || !goingplan.SameValue(again.Body.Bytes(), first.Body.Bytes()) {
		t.Errorf("the key of the refused Undo answers HTTP %d %s (replayed %t), want its first answer %s", again.Code, again.Body, apitest.Replayed(again), first.Body)
	}
	apitest.E4IssueTitle(t, w.Alice, issue, "", "Renamed ferry work")
}

func TestUndoKeepsAStatusThatOnlyTheIssuesArchitectMayPutBack(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	renamed := w.FileIssue(t, "Pier work")
	apitest.RequireCommandStatus(t, "move the ferry work to testing", apitest.DispatchRequest(t, w.Alice, http.MethodPatch,
		"/api/v2/issues/"+issue, map[string]any{"status": "testing"}, ""), http.StatusOK)
	apitest.RequireCommandStatus(t, "give the ferry work to Legion", apitest.DispatchRequest(t, w.Alice, http.MethodPatch,
		"/api/v2/issues/"+issue, map[string]any{"labels_add": []string{"legion"}}, ""), http.StatusOK)
	path := w.CarryOutAll(t, "rename the pier work and move the ferry work back to todo",
		apitest.E4Rename(t, renamed, "Renamed pier work"),
		agentwire.PlanChange{Tool: "dispatch_issue_update", Arguments: apitest.CommandJSON(t, map[string]any{"issue": issue, "status": "todo"})})

	words := "kept; Dispatch refused to reverse it: " + issue + " stays todo: only the issue architect's proven session can move it to testing."
	for range 2 {
		undone := w.Undo(t, path, http.StatusOK)
		requireUndoField(t, undoLineOf(t, undone, 1), "status", false, words)
		requireUndoField(t, undoLineOf(t, undone, 0), "title", true, "reversed")
		apitest.E4IssueTitle(t, w.Alice, renamed, "", "Pier work")
	}
}

func TestUndoTriesAgainEveryReversalThatDispatchRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		code   apicode.Code
		status int
	}{
		{"a contended rank", apicode.RankContended, http.StatusInternalServerError},
		{"a contended parent", apicode.ParentContended, http.StatusInternalServerError},
		{"an ended sign-in", apicode.NoIdentity, http.StatusConflict},
		{"a plan that changed", apicode.GoingPlanChanged, http.StatusConflict},
		{"a run that has not ended", apicode.GoingRunNotEnded, http.StatusConflict},
		{"a fault of the server", apicode.InternalError, http.StatusInternalServerError},
		{"a refusal of the write", apicode.ParentStatusConflict, http.StatusOK},
	} {
		t.Run(strings.ReplaceAll(tc.name, " ", "_"), func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
			path := w.CarryOutAll(t, "rename the ferry work", apitest.E4Rename(t, issue, "Renamed ferry work"))
			routes := (*api.ServerGoingWritesForTest(w.Server))
			w.AnswerWritesTo(issue, tc.code.Status(), core.ErrorBodyForTest{Code: tc.code.Name(), Error: "the write was refused"})
			first := w.UndoKeyed(t, path, "first-undo", tc.status)
			if tc.status == http.StatusOK {
				requireUndoField(t, undoLineOf(t, first, 0), "title", false, "kept; Dispatch refused to reverse it: the write was refused")
			}
			apitest.E4IssueTitle(t, w.Alice, issue, "", "Renamed ferry work")
			(*api.ServerGoingWritesForTest(w.Server)) = routes
			again := "first-undo"
			if tc.status != http.StatusInternalServerError {
				again = "second-undo"
			}
			requireUndoField(t, undoLineOf(t, w.UndoKeyed(t, path, again, http.StatusOK), 0), "title", true, "reversed")
			apitest.E4IssueTitle(t, w.Alice, issue, "", "Original ferry work")
		})
	}
}

func TestAnUndoWhoseSignInEndsKeepsNoChangeAndRunsAgainAfterASignIn(t *testing.T) {
	t.Parallel()
	for _, order := range []struct {
		name    string
		lasting bool
	}{
		{"before_the_write", false},
		{"after_a_refusal", true},
	} {
		for _, end := range []struct{ name, change string }{
			{"signed_out", `update user_sessions set generation = generation + 1 where login = $1`},
			{"member_removed", `update people set refresh_token = null, confirmed_at = null where email = $1`},
			{"sign_in_provider_down", `update people set confirmed_at = now() - interval '2 hours' where email = $1`},
		} {
			t.Run(order.name+"/"+end.name, func(t *testing.T) {
				t.Parallel()
				w := testserver.NewCommandWitness(t)
				older := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original harbour work")
				newer := w.FileIssue(t, "Original ferry work")
				path := w.CarryOutAll(t, "rename the harbour work and the ferry work",
					apitest.E4Rename(t, older, "Renamed harbour work"), apitest.E4Rename(t, newer, "Renamed ferry work"))
				routes, ending := (*api.ServerGoingWritesForTest(w.Server)), http.NewServeMux()
				ending.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
					if r.URL.Path != "/api/v2/issues/"+newer {
						routes.ServeHTTP(out, r)
						return
					}
					if tag, err := w.Db.Pool.Exec(t.Context(), end.change, apitest.CommandWitnessAlice); err != nil || tag.RowsAffected() != 1 {
						t.Errorf("end alice's sign-in: %s (%v)", tag, err)
					}
					if order.lasting {
						core.WriteJSON(out, apicode.ParentStatusConflict.Status(), core.ErrorBodyForTest{Code: apicode.ParentStatusConflict.Name(), Error: "the write was refused"})
						return
					}
					routes.ServeHTTP(out, r)
				})
				(*api.ServerGoingWritesForTest(w.Server)) = ending

				res := apitest.ReverseCommand(w.Alice, path)
				if code, told := testserver.RefusalOf(t, res); res.Code != http.StatusConflict || code != apicode.GoingPlanChanged.Name() || told != "your sign-in ended" {
					t.Errorf("the Undo whose sign-in ended answers HTTP %d %s, want 409 %s that says the sign-in ended", res.Code, res.Body, apicode.GoingPlanChanged.Name())
				}
				var kept []int32
				if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(array_agg(l.row order by l.row), '{}') from going_plan_landings l
					where l.run_id = $1::uuid and l.reversal is not null`, strings.TrimPrefix(path, apitest.CommandBarRuns+"/")).Scan(&kept); err != nil || len(kept) != 0 {
					t.Errorf("the Undo whose sign-in ended stored the reversal of changes %v (%v), want none", kept, err)
				}

				(*api.ServerGoingWritesForTest(w.Server)) = routes
				again := testserver.NewCookieCommandWitness(t, w.Db, false)
				undone := again.Undo(t, path, http.StatusOK)
				requireUndoField(t, undoLineOf(t, undone, 1), "title", true, "reversed")
				requireUndoField(t, undoLineOf(t, undone, 0), "title", true, "reversed")
				apitest.E4IssueTitle(t, again.Alice, newer, "", "Original ferry work")
				apitest.E4IssueTitle(t, again.Alice, older, "", "Original harbour work")
			})
		}
	}
}

func readCommandRun(t *testing.T, w testserver.CommandWitness, path string) api.GoingRunWithPlanForTest {
	t.Helper()
	res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, "")
	apitest.RequireCommandStatus(t, "read the run", res, http.StatusOK)
	return apitest.DecodeBody[api.GoingRunWithPlanForTest](t, res)
}

func TestTheReadOfARunGivesWhatItsUndoReversedAndOffersUndoWhileAChangeIsNotReversed(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	older := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original harbour work")
	newer := w.FileIssue(t, "Original ferry work")
	path := w.CarryOutAll(t, "rename the harbour work and the ferry work",
		apitest.E4Rename(t, older, "Renamed harbour work"), apitest.E4Rename(t, newer, "Renamed ferry work"))
	if run := readCommandRun(t, w, path); !run.Undoable || len(run.Reversals) != 0 {
		t.Fatalf("control: before any Undo the run reads undoable %t with the reversals %+v, want undoable and none", run.Undoable, run.Reversals)
	}
	routes := *api.ServerGoingWritesForTest(w.Server)
	w.AnswerWritesTo(newer, apicode.ParentStatusConflict.Status(), core.ErrorBodyForTest{Code: apicode.ParentStatusConflict.Name(), Error: "the write was refused"})
	first := w.Undo(t, path, http.StatusOK)
	requireUndoField(t, undoLineOf(t, first, 0), "title", true, "reversed")
	run := readCommandRun(t, w, path)
	if want := []goingplan.UndoLine{undoLineOf(t, first, 0)}; !run.Undoable || !reflect.DeepEqual(run.Reversals, want) {
		t.Errorf("after an Undo that Dispatch refused for the ferry work the run reads undoable %t with the reversals %+v, want undoable with %+v",
			run.Undoable, run.Reversals, want)
	}
	*api.ServerGoingWritesForTest(w.Server) = routes
	second := w.Undo(t, path, http.StatusOK)
	if run := readCommandRun(t, w, path); run.Undoable || !reflect.DeepEqual(run.Reversals, second.Lines) {
		t.Errorf("after the second Undo the run reads undoable %t with the reversals %+v, want no Undo and the lines %+v of the Undo",
			run.Undoable, run.Reversals, second.Lines)
	}
}

func TestARunWhosePlanIsWithheldOffersTheUndoOfEachChangeItsReaderMaySee(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue, private := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work"), w.VaultIssue(t)
	path := w.CarryOutAll(t, "rename the ferry work and the vault work",
		apitest.E4Rename(t, issue, "Renamed ferry work"), apitest.E4Rename(t, private, "Renamed vault work"))
	w.LeaveVault(t, private)
	run := readCommandRun(t, w, path)
	if run.Plan != nil {
		t.Fatalf("control: after alice lost VAULT the run still gives its plan %+v", run.Plan)
	}
	if !run.Undoable {
		t.Errorf("after alice lost VAULT the run offers no Undo, though she still reads %s, whose change is not reversed", issue)
	}
	undone := w.Undo(t, path, http.StatusOK)
	if len(undone.Lines) != 1 {
		t.Fatalf("the Undo answers %+v, want one line, for %s", undone, issue)
	}
	requireUndoField(t, undoLineOf(t, undone, 0), "title", true, "reversed")
	apitest.E4IssueTitle(t, w.Alice, issue, "", "Original ferry work")
	if run := readCommandRun(t, w, path); run.Undoable || !reflect.DeepEqual(run.Reversals, undone.Lines) {
		t.Errorf("after the Undo the run reads undoable %t with the reversals %+v, want no Undo and the lines %+v of the Undo", run.Undoable, run.Reversals, undone.Lines)
	}
}
