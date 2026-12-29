package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

const taskTextWork = "Work on task work.\n\n### Task instructions\n\nBuild it — with \"quotes\", a\ttab and ✓."

type taskTextRig struct {
	taskWorkflowRig
	attempt, team, binding string
	bound                  tourCaller
}

func newTaskTextRig(t *testing.T) taskTextRig {
	t.Helper()
	rig := newTaskWorkflowRig(t)
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer", "text": "Build it."})
	team := uuid.NewString()
	return taskTextRig{taskWorkflowRig: rig, team: team, attempt: rig.take(t, "work", team), binding: uuid.NewString(),
		bound: rig.worker(t, "session-0123456789abcdef")}
}

func (rig taskTextRig) planID(t *testing.T) string {
	t.Helper()
	return decodeBody[struct {
		Plan struct {
			ID string `json:"id"`
		} `json:"plan"`
	}](t, wantStatus(t, "read the selected plan", rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK)).Plan.ID
}

func (rig taskTextRig) launchWith(t *testing.T, session string, given map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{"team_run": rig.team, "binding_id": rig.binding, "readiness_revision": rig.launchRevision(t, rig.attempt)}
	if session != "" {
		body["session"] = session
	}
	if given != nil {
		body["task_text"] = given
	}
	return rig.call(t, http.MethodPut, "/runs/"+rig.attempt+"/launches/1"+durableReportBind, rig.daemon, body)
}

func (rig taskTextRig) saved(t *testing.T, what, session string, given map[string]any) report.SavedTaskText {
	t.Helper()
	confirmation := decodeBody[report.Confirmation](t, wantStatus(t, what, rig.launchWith(t, session, given), http.StatusOK))
	if confirmation.TaskText == nil {
		t.Fatalf("%s: the confirmation does not say whether the launch has its text", what)
	}
	return *confirmation.TaskText
}

func (rig taskTextRig) read(t *testing.T, caller tourCaller) *httptest.ResponseRecorder {
	t.Helper()
	return rig.call(t, http.MethodPost, "/runs/"+rig.attempt+"/launches/1/task-text", caller, nil)
}

func (rig taskTextRig) eligibility(t *testing.T) report.TaskLaunchEligibility {
	t.Helper()
	request := rig.requestFor(t, http.MethodGet, "/runs/"+rig.attempt+"/launches/1?task=work", rig.daemon, nil)
	request.Header.Set("X-Dispatch-Task-Session", rig.bound.Token)
	request.Header.Set("X-Dispatch-Task-Team", rig.team)
	request.Header.Set("X-Dispatch-Task-Binding", rig.binding)
	return decodeBody[report.TaskLaunchEligibility](t, wantStatus(t, "check the launch as its daemon", rig.serve(request), http.StatusOK))
}

func (rig taskTextRig) savedRows(t *testing.T) int {
	t.Helper()
	var rows int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from workflow_launch_task_texts where issue_key = $1`, rig.issue.Key).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

func requireTextRefusal(t *testing.T, what string, response *httptest.ResponseRecorder, want apicode.Code) {
	t.Helper()
	if code, text := refusalOf(t, response); response.Code != want.Status() || code != want.Name() {
		t.Fatalf("%s: got %d %s (%s), want %d %s", what, response.Code, code, text, want.Status(), want.Name())
	}
}

func TestATaskTextIsSavedWithItsLaunchAndReadByItsWorker(t *testing.T) {
	t.Parallel()
	rig := newTaskTextRig(t)
	if none := rig.saved(t, "confirm the launch before its text exists", "", nil); none != (report.SavedTaskText{}) {
		t.Fatalf("a launch with no text answered %+v, want an empty object", none)
	}
	rig.saved(t, "bind the worker without a text", rig.bound.Token, nil)
	requireTextRefusal(t, "read a launch that has no text", rig.read(t, rig.bound), apicode.TaskTextMissing)
	if state := rig.eligibility(t); !state.Eligible || state.TaskText == nil || *state.TaskText != (report.SavedTaskText{}) {
		t.Fatalf("the daemon's check of a launch with no text answered %+v, want eligible and an empty text object", state)
	}

	before := time.Now().Add(-time.Second)
	given := map[string]any{"text": taskTextWork, "plan_id": rig.planID(t)}
	first := rig.saved(t, "save the text", rig.bound.Token, given)
	if first.Text != taskTextWork || first.BoundAt == nil || first.BoundAt.Before(before) || first.ReadAt != nil {
		t.Fatalf("saving the text answered %+v, want the text, its time and no read", first)
	}
	repeated := rig.saved(t, "send the same text again", rig.bound.Token, given)
	if repeated.Text != taskTextWork || !repeated.BoundAt.Equal(*first.BoundAt) || repeated.ReadAt != nil {
		t.Fatalf("the repeat answered %+v, want the first answer %+v", repeated, first)
	}

	type answer struct {
		Text   string    `json:"text"`
		ReadAt time.Time `json:"read_at"`
	}
	opened := wantStatus(t, "the bound worker reads its text", rig.read(t, rig.bound), http.StatusOK)
	got := decodeBody[answer](t, opened)
	if got.Text != taskTextWork || got.ReadAt.Before(*first.BoundAt) {
		t.Fatalf("the worker read %+v, want the exact saved text and the time of this read", got)
	}
	again := wantStatus(t, "the worker reads again after a lost answer", rig.read(t, rig.bound), http.StatusOK)
	if again.Body.String() != opened.Body.String() {
		t.Fatalf("the second read answered %s, want the first answer's bytes %s", again.Body.String(), opened.Body.String())
	}

	seen := rig.eligibility(t)
	if !seen.Eligible || seen.TaskText == nil || seen.TaskText.Text != "" || seen.TaskText.BoundAt == nil || !seen.TaskText.BoundAt.Equal(*first.BoundAt) ||
		seen.TaskText.ReadAt == nil || !seen.TaskText.ReadAt.Equal(got.ReadAt) {
		t.Fatalf("the daemon's check answered %+v, want the two times and no text", seen.TaskText)
	}
	recovered := rig.saved(t, "a restarted daemon confirms without a text", rig.bound.Token, nil)
	if recovered.Text != taskTextWork || !recovered.BoundAt.Equal(*first.BoundAt) || recovered.ReadAt == nil || !recovered.ReadAt.Equal(got.ReadAt) {
		t.Fatalf("a confirmation without a text answered %+v, want the saved text and both times", recovered)
	}
	if rows := rig.savedRows(t); rows != 1 {
		t.Fatalf("Dispatch holds %d texts, want one", rows)
	}
}

func TestASavedTaskTextStandsAgainstAnotherTextAndAPlanEdit(t *testing.T) {
	t.Parallel()
	rig := newTaskTextRig(t)
	plan := rig.planID(t)
	first := rig.saved(t, "save the text", rig.bound.Token, map[string]any{"text": taskTextWork, "plan_id": plan})

	requireSaved := func(what string, given map[string]any) {
		t.Helper()
		kept := rig.saved(t, what, rig.bound.Token, given)
		if kept.Text != taskTextWork || !kept.BoundAt.Equal(*first.BoundAt) {
			t.Fatalf("%s: got %+v, want the saved text %+v", what, kept, first)
		}
	}
	requireSaved("send another text on the same plan", map[string]any{"text": "Another text.", "plan_id": plan})

	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer", "text": "Build something else."})
	edited := rig.planID(t)
	if edited == plan {
		t.Fatal("premise: the plan edit kept the plan's ID")
	}
	requireSaved("send the text of the edited plan", map[string]any{"text": "Build something else.", "plan_id": edited})
	requireSaved("send the first text again after the edit", map[string]any{"text": taskTextWork, "plan_id": plan})
	read := decodeBody[report.SavedTaskText](t, wantStatus(t, "read after the plan edit", rig.read(t, rig.bound), http.StatusOK))
	if read.Text != taskTextWork {
		t.Fatalf("the worker read %q, want the saved text", read.Text)
	}
}

func TestATaskTextOfOldInputsIsRefusedAndNotSaved(t *testing.T) {
	t.Parallel()
	rig := newTaskTextRig(t)
	old := rig.planID(t)
	rig.saved(t, "confirm the launch", "", nil)
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer", "text": "Build something else."})
	current := rig.planID(t)
	for what, given := range map[string]map[string]any{
		"a text of the earlier plan":         {"text": taskTextWork, "plan_id": old},
		"a text that names no plan":          {"text": taskTextWork},
		"a text of another plan version":     {"text": taskTextWork, "plan_id": current, "plan_version": 7},
		"a text of another review base":      {"text": taskTextWork, "plan_id": current, "review_base": taskWorkflowHead},
		"a text of another review comparing": {"text": taskTextWork, "plan_id": current, "review_comparison": map[string]any{"repository": "acme/widgets", "pull_request": 7, "head": taskWorkflowHead, "state": "unavailable"}},
	} {
		requireTextRefusal(t, what, rig.launchWith(t, rig.bound.Token, given), apicode.RunReportConflict)
	}
	requireTextRefusal(t, "an empty text", rig.launchWith(t, rig.bound.Token, map[string]any{"text": "", "plan_id": current}), apicode.RunReportInput)
	if rows := rig.savedRows(t); rows != 0 {
		t.Fatalf("a refused text left %d rows", rows)
	}
	var session string
	if err := rig.database.Pool.QueryRow(t.Context(), `select session from workflow_run_launches where issue_key = $1 and run_id = $2`, rig.issue.Key, rig.attempt).Scan(&session); err != nil || session != "" {
		t.Fatalf("a refused text bound session %q (%v), want nothing of the request saved", session, err)
	}
	rig.saved(t, "a text of the current plan", rig.bound.Token, map[string]any{"text": "Build something else.", "plan_id": current})
}

func TestTwoTextsAtOnceSaveOne(t *testing.T) {
	t.Parallel()
	rig := newTaskTextRig(t)
	plan := rig.planID(t)
	rig.saved(t, "bind the worker", rig.bound.Token, nil)
	requests := make([]*http.Request, 0, 6)
	for _, text := range []string{"one", "two", "one", "two", "one", "two"} {
		requests = append(requests, rig.requestFor(t, http.MethodPut, "/runs/"+rig.attempt+"/launches/1"+durableReportBind, rig.daemon, map[string]any{
			"team_run": rig.team, "binding_id": rig.binding, "session": rig.bound.Token, "readiness_revision": rig.launchRevision(t, rig.attempt),
			"task_text": map[string]any{"text": text, "plan_id": plan},
		}))
	}
	answers := make(chan *httptest.ResponseRecorder, len(requests))
	for _, request := range requests {
		go func() { answers <- rig.serve(request) }()
	}
	texts := map[string]bool{}
	for range requests {
		confirmation := decodeBody[report.Confirmation](t, wantStatus(t, "one of the confirmations at once", <-answers, http.StatusOK))
		texts[confirmation.TaskText.Text] = true
	}
	if len(texts) != 1 || rig.savedRows(t) != 1 {
		t.Fatalf("confirmations at once answered %v and left %d rows, want one text for all", texts, rig.savedRows(t))
	}
	read := decodeBody[report.SavedTaskText](t, wantStatus(t, "read the text that stands", rig.read(t, rig.bound), http.StatusOK))
	if !texts[read.Text] {
		t.Fatalf("the worker read %q, and the daemon was told %v", read.Text, texts)
	}
}

func TestATaskTextLongerThanTheUsualRequestLimitIsSaved(t *testing.T) {
	t.Parallel()
	rig := newTaskTextRig(t)
	long := strings.Repeat("An input report with \"quotes\" and a line.\n", 60_000)
	if len(long) <= int(maxJSONRequestBytes) {
		t.Fatal("premise: the text fits the usual limit")
	}
	rig.saved(t, "save a long text", rig.bound.Token, map[string]any{"text": long, "plan_id": rig.planID(t)})
	read := decodeBody[report.SavedTaskText](t, wantStatus(t, "read the long text", rig.read(t, rig.bound), http.StatusOK))
	if read.Text != long {
		t.Fatalf("the worker read %d bytes, want the exact %d", len(read.Text), len(long))
	}
}

func TestOnlyTheBoundWorkerReadsItsTaskText(t *testing.T) {
	t.Parallel()
	rig := newTaskTextRig(t)
	rig.saved(t, "save the text before a session is bound", "", map[string]any{"text": taskTextWork, "plan_id": rig.planID(t)})
	requireTextRefusal(t, "no session is bound yet", rig.read(t, rig.bound), apicode.RunReportForbidden)
	rig.saved(t, "bind the worker", rig.bound.Token, nil)
	for what, caller := range map[string]tourCaller{
		"another worker of the project": rig.worker(t, "session-another-worker"),
		"the daemon":                    rig.daemon,
		"a person":                      tourPerson("alice"),
	} {
		requireTextRefusal(t, what, rig.read(t, caller), apicode.RunReportForbidden)
	}
	if state := rig.eligibility(t); state.TaskText.ReadAt != nil {
		t.Fatalf("a refused read was recorded at %s", state.TaskText.ReadAt)
	}
	wantStatus(t, "the bound worker", rig.read(t, rig.bound), http.StatusOK)
}

func TestALaunchThatMayNotWorkGivesNoTaskText(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(t *testing.T, rig taskTextRig){
		"stopped": func(t *testing.T, rig taskTextRig) {
			setIssueStatus(t, rig.handler, rig.issue.Key, "backlog")
			setIssueStatus(t, rig.handler, rig.issue.Key, "todo")
		},
		"closed": func(t *testing.T, rig taskTextRig) {
			wantStatus(t, "close the task", rig.call(t, http.MethodPost, "/tasks/work/release/close", rig.daemon,
				map[string]string{"team_run": rig.team, "attempt": rig.attempt}), http.StatusOK)
		},
		"cancelled by a plan edit": func(t *testing.T, rig taskTextRig) {
			rig.setPlan(t, map[string]any{"id": "other", "role": "implementer"})
		},
		"retired": func(t *testing.T, rig taskTextRig) {
			wantStatus(t, "retire the launch", rig.call(t, http.MethodDelete, "/runs/"+rig.attempt+"/launches/1?cancel=true", rig.daemon, nil), http.StatusOK)
		},
		"reported": func(t *testing.T, rig taskTextRig) {
			wantStatus(t, "report the work", rig.submit(t, rig.attempt, rig.binding, rig.bound,
				report.Facts{Summary: "Done", Commit: taskWorkflowHead, Body: "{}"}), http.StatusOK)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskTextRig(t)
			rig.saved(t, "save the text", rig.bound.Token, map[string]any{"text": taskTextWork, "plan_id": rig.planID(t)})
			end(t, rig)
			requireTextRefusal(t, "read after the launch lost its right to work", rig.read(t, rig.bound), apicode.RunReportConflict)
			var read *time.Time
			if err := rig.database.Pool.QueryRow(t.Context(), `select read_at from workflow_launch_task_texts where issue_key = $1`, rig.issue.Key).Scan(&read); err != nil || read != nil {
				t.Fatalf("a refused read was recorded at %v (%v)", read, err)
			}
		})
	}
}

// TestARejectedInputHoldsTheTaskText gives a task its text, and then a review rejects the work that
// the task needs. The task's launch is still the current one, but it may not start: its worker
// still hears of changes, and its text is refused.
func TestARejectedInputHoldsTheTaskText(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "after", "role": "reviewer", "needs": []string{"work"}},
		map[string]any{"id": "review", "role": "reviewer", "needs": []string{"work"}, "attests": []string{"work"}})
	team := uuid.NewString()
	work, author := rig.take(t, "work", team), rig.worker(t, "session-author")
	wantStatus(t, "record the work", rig.submit(t, work, rig.confirm(t, work, team, author), author,
		report.Facts{Summary: "Finished", Commit: taskWorkflowHead, Body: "{}"}), http.StatusOK)
	after := taskTextRig{taskWorkflowRig: rig, attempt: rig.take(t, "after", team), team: team, binding: uuid.NewString(), bound: rig.worker(t, "session-after")}
	review, reviewer := rig.take(t, "review", team), rig.worker(t, "session-review")
	reviewBinding := rig.confirm(t, review, team, reviewer)
	after.saved(t, "save the text of the task after the work", after.bound.Token, map[string]any{"text": taskTextWork, "plan_id": after.planID(t)})
	rig.requireLaunchReady(t, after.attempt, true)
	wantStatus(t, "the review rejects the work", rig.submit(t, review, reviewBinding, reviewer,
		report.Facts{Summary: "Needs a fix", Verdict: "fail", Commit: taskWorkflowHead, Body: "{}"}), http.StatusOK)
	rig.requireLaunchReady(t, after.attempt, false)
	wantStatus(t, "the worker still hears about its launch", rig.call(t, http.MethodGet, "/runs/"+after.attempt+"/launches/1?task=after", after.bound, nil), http.StatusOK)
	requireTextRefusal(t, "a launch that is not ready", after.read(t, after.bound), apicode.RunReportConflict)
}

// TestAConfirmationKeepsTheAnswerThatTodaysDaemonReads drives the requests of a daemon that knows
// no task text. Every request is accepted as before, and each answer has the fields that daemon
// reads; the new one stands beside them.
func TestAConfirmationKeepsTheAnswerThatTodaysDaemonReads(t *testing.T) {
	t.Parallel()
	rig := newTaskTextRig(t)
	for _, session := range []string{"", rig.bound.Token, rig.bound.Token} {
		response := wantStatus(t, "confirm as today's daemon", rig.launchWith(t, session, nil), http.StatusOK)
		var members map[string]json.RawMessage
		if err := json.Unmarshal(response.Body.Bytes(), &members); err != nil {
			t.Fatal(err)
		}
		if string(members["task_text"]) != "{}" || string(members["report_write_route"]) != `"reports"` || members["placement"] == nil {
			t.Fatalf("the confirmation answered %s, want the placement, the report route and an empty task_text", response.Body.String())
		}
	}
	if state := rig.eligibility(t); !state.Eligible {
		t.Fatal("the launch of today's daemon is not eligible")
	}
	wantStatus(t, "the report of a launch with no saved text", rig.submit(t, rig.attempt, rig.binding, rig.bound,
		report.Facts{Summary: "Done", Commit: taskWorkflowHead, Body: "{}"}), http.StatusOK)
}
