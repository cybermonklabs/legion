//go:build testhooks

package legion_test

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
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const taskTextWork = "Work on task work.\n\n### Task instructions\n\nBuild it — with \"quotes\", a\ttab and ✓."

func requireTextRefusal(t *testing.T, what string, response *httptest.ResponseRecorder, want apicode.Code) {
	t.Helper()
	if code, text := testserver.RefusalOf(t, response); response.Code != want.Status() || code != want.Name() {
		t.Fatalf("%s: got %d %s (%s), want %d %s", what, response.Code, code, text, want.Status(), want.Name())
	}
}

func TestATaskTextIsSavedWithItsLaunchAndReadByItsWorker(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskTextRig(t)
	if none := rig.Saved(t, "confirm the launch before its text exists", "", nil); none != (report.SavedTaskText{}) {
		t.Fatalf("a launch with no text answered %+v, want an empty object", none)
	}
	rig.Saved(t, "bind the worker without a text", rig.Bound.Token, nil)
	requireTextRefusal(t, "read a launch that has no text", rig.Read(t, rig.Bound), apicode.TaskTextMissing)
	if state := rig.Eligibility(t); !state.Eligible || state.TaskText == nil || *state.TaskText != (report.SavedTaskText{}) {
		t.Fatalf("the daemon's check of a launch with no text answered %+v, want eligible and an empty text object", state)
	}

	before := time.Now().Add(-time.Second)
	given := map[string]any{"text": taskTextWork, "plan_id": rig.PlanID(t)}
	first := rig.Saved(t, "save the text", rig.Bound.Token, given)
	if first.Text != taskTextWork || first.BoundAt == nil || first.BoundAt.Before(before) || first.ReadAt != nil {
		t.Fatalf("saving the text answered %+v, want the text, its time and no read", first)
	}
	repeated := rig.Saved(t, "send the same text again", rig.Bound.Token, given)
	if repeated.Text != taskTextWork || !repeated.BoundAt.Equal(*first.BoundAt) || repeated.ReadAt != nil {
		t.Fatalf("the repeat answered %+v, want the first answer %+v", repeated, first)
	}

	type answer struct {
		Text   string    `json:"text"`
		ReadAt time.Time `json:"read_at"`
	}
	opened := apitest.WantStatus(t, "the bound worker reads its text", rig.Read(t, rig.Bound), http.StatusOK)
	got := apitest.DecodeBody[answer](t, opened)
	if got.Text != taskTextWork || got.ReadAt.Before(*first.BoundAt) {
		t.Fatalf("the worker read %+v, want the exact saved text and the time of this read", got)
	}
	again := apitest.WantStatus(t, "the worker reads again after a lost answer", rig.Read(t, rig.Bound), http.StatusOK)
	if again.Body.String() != opened.Body.String() {
		t.Fatalf("the second read answered %s, want the first answer's bytes %s", again.Body.String(), opened.Body.String())
	}

	seen := rig.Eligibility(t)
	if !seen.Eligible || seen.TaskText == nil || seen.TaskText.Text != "" || seen.TaskText.BoundAt == nil || !seen.TaskText.BoundAt.Equal(*first.BoundAt) ||
		seen.TaskText.ReadAt == nil || !seen.TaskText.ReadAt.Equal(got.ReadAt) {
		t.Fatalf("the daemon's check answered %+v, want the two times and no text", seen.TaskText)
	}
	recovered := rig.Saved(t, "a restarted daemon confirms without a text", rig.Bound.Token, nil)
	if recovered.Text != taskTextWork || !recovered.BoundAt.Equal(*first.BoundAt) || recovered.ReadAt == nil || !recovered.ReadAt.Equal(got.ReadAt) {
		t.Fatalf("a confirmation without a text answered %+v, want the saved text and both times", recovered)
	}
	if rows := rig.SavedRows(t); rows != 1 {
		t.Fatalf("Dispatch holds %d texts, want one", rows)
	}
}

func TestASavedTaskTextStandsAgainstAnotherTextAndAPlanEdit(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskTextRig(t)
	plan := rig.PlanID(t)
	first := rig.Saved(t, "save the text", rig.Bound.Token, map[string]any{"text": taskTextWork, "plan_id": plan})

	requireSaved := func(what string, given map[string]any) {
		t.Helper()
		kept := rig.Saved(t, what, rig.Bound.Token, given)
		if kept.Text != taskTextWork || !kept.BoundAt.Equal(*first.BoundAt) {
			t.Fatalf("%s: got %+v, want the saved text %+v", what, kept, first)
		}
	}
	requireSaved("send another text on the same plan", map[string]any{"text": "Another text.", "plan_id": plan})

	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer", "text": "Build something else."})
	edited := rig.PlanID(t)
	if edited == plan {
		t.Fatal("premise: the plan edit kept the plan's ID")
	}
	requireSaved("send the text of the edited plan", map[string]any{"text": "Build something else.", "plan_id": edited})
	requireSaved("send the first text again after the edit", map[string]any{"text": taskTextWork, "plan_id": plan})
	read := apitest.DecodeBody[report.SavedTaskText](t, apitest.WantStatus(t, "read after the plan edit", rig.Read(t, rig.Bound), http.StatusOK))
	if read.Text != taskTextWork {
		t.Fatalf("the worker read %q, want the saved text", read.Text)
	}
}

func TestATaskTextOfOldInputsIsRefusedAndNotSaved(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskTextRig(t)
	old := rig.PlanID(t)
	rig.Saved(t, "confirm the launch", "", nil)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer", "text": "Build something else."})
	current := rig.PlanID(t)
	for what, given := range map[string]map[string]any{
		"a text of the earlier plan":         {"text": taskTextWork, "plan_id": old},
		"a text that names no plan":          {"text": taskTextWork},
		"a text of another plan version":     {"text": taskTextWork, "plan_id": current, "plan_version": 7},
		"a text of another review base":      {"text": taskTextWork, "plan_id": current, "review_base": apitest.TaskWorkflowHead},
		"a text of another review comparing": {"text": taskTextWork, "plan_id": current, "review_comparison": map[string]any{"repository": "acme/widgets", "pull_request": 7, "head": apitest.TaskWorkflowHead, "state": "unavailable"}},
	} {
		requireTextRefusal(t, what, rig.LaunchWith(t, rig.Bound.Token, given), apicode.RunReportConflict)
	}
	requireTextRefusal(t, "an empty text", rig.LaunchWith(t, rig.Bound.Token, map[string]any{"text": "", "plan_id": current}), apicode.RunReportInput)
	if rows := rig.SavedRows(t); rows != 0 {
		t.Fatalf("a refused text left %d rows", rows)
	}
	var session string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select session from workflow_run_launches where issue_key = $1 and run_id = $2`, rig.Issue.Key, rig.Attempt).Scan(&session); err != nil || session != "" {
		t.Fatalf("a refused text bound session %q (%v), want nothing of the request saved", session, err)
	}
	rig.Saved(t, "a text of the current plan", rig.Bound.Token, map[string]any{"text": "Build something else.", "plan_id": current})
}

func TestTwoTextsAtOnceSaveOne(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskTextRig(t)
	plan := rig.PlanID(t)
	rig.Saved(t, "bind the worker", rig.Bound.Token, nil)
	requests := make([]*http.Request, 0, 6)
	for _, text := range []string{"one", "two", "one", "two", "one", "two"} {
		requests = append(requests, rig.RequestFor(t, http.MethodPut, "/runs/"+rig.Attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon, map[string]any{
			"team_run": rig.Team, "binding_id": rig.Binding, "session": rig.Bound.Token, "readiness_revision": rig.LaunchRevision(t, rig.Attempt),
			"task_text": map[string]any{"text": text, "plan_id": plan},
		}))
	}
	answers := make(chan *httptest.ResponseRecorder, len(requests))
	for _, request := range requests {
		go func() { answers <- rig.Serve(request) }()
	}
	texts := map[string]bool{}
	for range requests {
		confirmation := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "one of the confirmations at once", <-answers, http.StatusOK))
		texts[confirmation.TaskText.Text] = true
	}
	if len(texts) != 1 || rig.SavedRows(t) != 1 {
		t.Fatalf("confirmations at once answered %v and left %d rows, want one text for all", texts, rig.SavedRows(t))
	}
	read := apitest.DecodeBody[report.SavedTaskText](t, apitest.WantStatus(t, "read the text that stands", rig.Read(t, rig.Bound), http.StatusOK))
	if !texts[read.Text] {
		t.Fatalf("the worker read %q, and the daemon was told %v", read.Text, texts)
	}
}

func TestATaskTextLongerThanTheUsualRequestLimitIsSaved(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskTextRig(t)
	long := strings.Repeat("An input report with \"quotes\" and a line.\n", 60_000)
	if len(long) <= int(core.MaxJSONRequestBytesForTest) {
		t.Fatal("premise: the text fits the usual limit")
	}
	rig.Saved(t, "save a long text", rig.Bound.Token, map[string]any{"text": long, "plan_id": rig.PlanID(t)})
	read := apitest.DecodeBody[report.SavedTaskText](t, apitest.WantStatus(t, "read the long text", rig.Read(t, rig.Bound), http.StatusOK))
	if read.Text != long {
		t.Fatalf("the worker read %d bytes, want the exact %d", len(read.Text), len(long))
	}
}

func TestOnlyTheBoundWorkerReadsItsTaskText(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskTextRig(t)
	rig.Saved(t, "save the text before a session is bound", "", map[string]any{"text": taskTextWork, "plan_id": rig.PlanID(t)})
	requireTextRefusal(t, "no session is bound yet", rig.Read(t, rig.Bound), apicode.RunReportForbidden)
	rig.Saved(t, "bind the worker", rig.Bound.Token, nil)
	for what, caller := range map[string]testserver.TourCaller{
		"another worker of the project": rig.Worker(t, "session-another-worker"),
		"the daemon":                    rig.Daemon,
		"a person":                      testserver.TourPerson("alice"),
	} {
		requireTextRefusal(t, what, rig.Read(t, caller), apicode.RunReportForbidden)
	}
	if state := rig.Eligibility(t); state.TaskText.ReadAt != nil {
		t.Fatalf("a refused read was recorded at %s", state.TaskText.ReadAt)
	}
	apitest.WantStatus(t, "the bound worker", rig.Read(t, rig.Bound), http.StatusOK)
}

func TestALaunchThatMayNotWorkGivesNoTaskText(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(t *testing.T, rig testserver.TaskTextRig){
		"stopped": func(t *testing.T, rig testserver.TaskTextRig) {
			apitest.SetIssueStatus(t, rig.Handler, rig.Issue.Key, "backlog")
			apitest.SetIssueStatus(t, rig.Handler, rig.Issue.Key, "todo")
		},
		"closed": func(t *testing.T, rig testserver.TaskTextRig) {
			apitest.WantStatus(t, "close the task", rig.Call(t, http.MethodPost, "/tasks/work/release/close", rig.Daemon,
				map[string]string{"team_run": rig.Team, "attempt": rig.Attempt}), http.StatusOK)
		},
		"cancelled by a plan edit": func(t *testing.T, rig testserver.TaskTextRig) {
			rig.SetPlan(t, map[string]any{"id": "other", "role": "implementer"})
		},
		"retired": func(t *testing.T, rig testserver.TaskTextRig) {
			apitest.WantStatus(t, "retire the launch", rig.Call(t, http.MethodDelete, "/runs/"+rig.Attempt+"/launches/1?cancel=true", rig.Daemon, nil), http.StatusOK)
		},
		"reported": func(t *testing.T, rig testserver.TaskTextRig) {
			apitest.WantStatus(t, "report the work", rig.Submit(t, rig.Attempt, rig.Binding, rig.Bound,
				report.Facts{Summary: "Done", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskTextRig(t)
			rig.Saved(t, "save the text", rig.Bound.Token, map[string]any{"text": taskTextWork, "plan_id": rig.PlanID(t)})
			end(t, rig)
			requireTextRefusal(t, "read after the launch lost its right to work", rig.Read(t, rig.Bound), apicode.RunReportConflict)
			var read *time.Time
			if err := rig.Database.Pool.QueryRow(t.Context(), `select read_at from workflow_launch_task_texts where issue_key = $1`, rig.Issue.Key).Scan(&read); err != nil || read != nil {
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
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "after", "role": "reviewer", "needs": []string{"work"}},
		map[string]any{"id": "review", "role": "reviewer", "needs": []string{"work"}, "attests": []string{"work"}})
	team := uuid.NewString()
	work, author := rig.Take(t, "work", team), rig.Worker(t, "session-author")
	apitest.WantStatus(t, "record the work", rig.Submit(t, work, rig.Confirm(t, work, team, author), author,
		report.Facts{Summary: "Finished", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK)
	after := testserver.TaskTextRig{TaskWorkflowRig: rig, Attempt: rig.Take(t, "after", team), Team: team, Binding: uuid.NewString(), Bound: rig.Worker(t, "session-after")}
	review, reviewer := rig.Take(t, "review", team), rig.Worker(t, "session-review")
	reviewBinding := rig.Confirm(t, review, team, reviewer)
	after.Saved(t, "save the text of the task after the work", after.Bound.Token, map[string]any{"text": taskTextWork, "plan_id": after.PlanID(t)})
	rig.RequireLaunchReady(t, after.Attempt, true)
	apitest.WantStatus(t, "the review rejects the work", rig.Submit(t, review, reviewBinding, reviewer,
		report.Facts{Summary: "Needs a fix", Verdict: "fail", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK)
	rig.RequireLaunchReady(t, after.Attempt, false)
	apitest.WantStatus(t, "the worker still hears about its launch", rig.Call(t, http.MethodGet, "/runs/"+after.Attempt+"/launches/1?task=after", after.Bound, nil), http.StatusOK)
	requireTextRefusal(t, "a launch that is not ready", after.Read(t, after.Bound), apicode.RunReportConflict)
}

// TestAConfirmationKeepsTheAnswerThatTodaysDaemonReads drives the requests of a daemon that knows
// no task text. Every request is accepted as before, and each answer has the fields that daemon
// reads; the new one stands beside them.
func TestAConfirmationKeepsTheAnswerThatTodaysDaemonReads(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskTextRig(t)
	for _, session := range []string{"", rig.Bound.Token, rig.Bound.Token} {
		response := apitest.WantStatus(t, "confirm as today's daemon", rig.LaunchWith(t, session, nil), http.StatusOK)
		var members map[string]json.RawMessage
		if err := json.Unmarshal(response.Body.Bytes(), &members); err != nil {
			t.Fatal(err)
		}
		if string(members["task_text"]) != "{}" || string(members["report_write_route"]) != `"reports"` || members["placement"] == nil {
			t.Fatalf("the confirmation answered %s, want the placement, the report route and an empty task_text", response.Body.String())
		}
	}
	if state := rig.Eligibility(t); !state.Eligible {
		t.Fatal("the launch of today's daemon is not eligible")
	}
	apitest.WantStatus(t, "the report of a launch with no saved text", rig.Submit(t, rig.Attempt, rig.Binding, rig.Bound,
		report.Facts{Summary: "Done", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK)
}

func confirmTaskTextWorkerKey(t *testing.T, rig testserver.TaskTextRig, session string, key *string, text *report.TaskText) *httptest.ResponseRecorder {
	t.Helper()
	return rig.Call(t, http.MethodPut, "/runs/"+rig.Attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon,
		report.Binding{Session: session, TeamRun: rig.Team, BindingID: rig.Binding,
			ReadinessRevision: rig.LaunchRevision(t, rig.Attempt), WorkerKey: key, TaskText: text})
}

func replacementTaskTextCaller(t *testing.T, rig testserver.TaskTextRig) testserver.TourCaller {
	t.Helper()
	key := testserver.NewBrokerCaller(t)
	token := "later-key-" + uuid.NewString()
	claims := apitest.LiveNamedToken(key.Jkt)
	claims.Session, claims.Projects = rig.Bound.Token, []string{core.LegionProjectOfForTest(rig.Issue.Key)}
	rig.BrokerSays(token, claims)
	return testserver.TourCaller{Token: token, Broker: key}
}

func TestAReplacementKeyCannotReadTheOriginalTaskTextFirst(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"new launch", "sessionless reservation"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskTextRig(t)
			taskText := &report.TaskText{Text: taskTextWork, PlanID: rig.PlanID(t)}
			if name == "sessionless reservation" {
				apitest.WantStatus(t, "reserve the launch without a session or key",
					confirmTaskTextWorkerKey(t, rig, "", nil, taskText), http.StatusOK)
				requireTextRefusal(t, "a launch without a session cannot release text", rig.Read(t, rig.Bound), apicode.RunReportForbidden)
				taskText = nil
			}

			key := rig.Bound.Broker.Jkt
			bound := apitest.WantStatus(t, "bind the session and its worker key",
				confirmTaskTextWorkerKey(t, rig, rig.Bound.Token, &key, taskText), http.StatusOK)
			workflow := apitest.WantStatus(t, "read the workflow",
				rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK)
			if strings.Contains(bound.Body.String(), key) || strings.Contains(workflow.Body.String(), key) {
				t.Fatal("the confirmation or workflow revealed the worker key thumbprint")
			}
			again := apitest.WantStatus(t, "repeat the exact confirmation",
				confirmTaskTextWorkerKey(t, rig, rig.Bound.Token, &key, taskText), http.StatusOK)
			if again.Body.String() != bound.Body.String() {
				t.Fatal("the repeat changed the confirmation answer")
			}
			replacement := replacementTaskTextCaller(t, rig)
			requireTextRefusal(t, "a confirmation cannot replace the fixed key",
				confirmTaskTextWorkerKey(t, rig, rig.Bound.Token, &replacement.Broker.Jkt, nil), apicode.RunReportConflict)
			apitest.WantStatus(t, "a delayed reservation leaves the fixed key in place",
				confirmTaskTextWorkerKey(t, rig, "", nil, nil), http.StatusOK)

			requireTextRefusal(t, "a replacement key for the same session cannot read the text first",
				rig.Read(t, replacement), apicode.RunReportForbidden)
			if seen := rig.Eligibility(t); seen.TaskText == nil || seen.TaskText.BoundAt == nil || seen.TaskText.ReadAt != nil {
				t.Fatalf("a refusal changed the saved text or its first read: %+v", seen.TaskText)
			}
			first := apitest.WantStatus(t, "the original worker reads the text", rig.Read(t, rig.Bound), http.StatusOK)
			repeated := apitest.WantStatus(t, "the original worker repeats a lost read", rig.Read(t, rig.Bound), http.StatusOK)
			got := apitest.DecodeBody[report.TaskTextRead](t, first)
			if got.Text != taskTextWork || got.ReadAt.IsZero() || first.Body.String() != repeated.Body.String() {
				t.Fatal("the original worker did not get the saved text and first read time on both calls")
			}
			requireTextRefusal(t, "a replacement key cannot replay the read", rig.Read(t, replacement), apicode.RunReportForbidden)
		})
	}
}

func TestAReplacementKeyCannotReadRetiredTaskText(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskTextRig(t)
	const savedText = "The original worker’s saved task text."
	key := rig.Bound.Broker.Jkt
	apitest.WantStatus(t, "bind the worker and save its text",
		confirmTaskTextWorkerKey(t, rig, rig.Bound.Token, &key, &report.TaskText{Text: savedText, PlanID: rig.PlanID(t)}), http.StatusOK)
	apitest.WantStatus(t, "retire the bound launch", rig.Call(t, http.MethodDelete,
		"/runs/"+rig.Attempt+"/launches/1?cancel=true", rig.Daemon, nil), http.StatusOK)

	var retired bool
	var boundKey *string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select retired, worker_key_thumbprint from workflow_run_launches
		where issue_key = $1 and run_id = $2 and launch = 1`, rig.Issue.Key, rig.Attempt).Scan(&retired, &boundKey); err != nil {
		t.Fatal(err)
	}
	if !retired || boundKey == nil || *boundKey != key {
		t.Fatal("premise: launch 1 must be retired and retain its original worker key")
	}

	replacement := rig.Read(t, replacementTaskTextCaller(t, rig))
	original := rig.Read(t, rig.Bound)
	requireTextRefusal(t, "the original key still gets a stale response", original, apicode.RunReportConflict)
	var read *time.Time
	if err := rig.Database.Pool.QueryRow(t.Context(), `select read_at from workflow_launch_task_texts
		where issue_key = $1 and run_id = $2 and launch = 1`, rig.Issue.Key, rig.Attempt).Scan(&read); err != nil || read != nil {
		t.Fatalf("a refused read was recorded at %v (%v)", read, err)
	}
	if strings.Contains(replacement.Body.String(), savedText) || strings.Contains(original.Body.String(), savedText) {
		t.Fatal("a refused read returned the saved text")
	}
	requireTextRefusal(t, "a replacement key for the same session cannot read a retired launch", replacement, apicode.RunReportForbidden)
}

func TestALegacyTaskLaunchKeepsItsSessionOnlyAuthorization(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskTextRig(t)
	rig.Saved(t, "bind the session without a worker key", rig.Bound.Token, map[string]any{"text": taskTextWork, "plan_id": rig.PlanID(t)})
	apitest.WantStatus(t, "a later handshake succeeds without replacing the legacy association",
		confirmTaskTextWorkerKey(t, rig, rig.Bound.Token, &rig.Bound.Broker.Jkt, nil), http.StatusOK)
	replacement := replacementTaskTextCaller(t, rig)
	read := apitest.WantStatus(t, "the legacy launch still authorizes by proven session",
		rig.Read(t, replacement), http.StatusOK)
	if got := apitest.DecodeBody[report.TaskTextRead](t, read); got.Text != taskTextWork || got.ReadAt.IsZero() {
		t.Fatal("the legacy launch did not return its saved text and first read time")
	}
}

func TestATaskWorkerKeyRequiresASessionAndCanonicalThumbprint(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskTextRig(t)
	rig.Saved(t, "reserve the launch without a worker key", "", nil)
	requireTextRefusal(t, "a worker key cannot be confirmed before its session",
		confirmTaskTextWorkerKey(t, rig, "", &rig.Bound.Broker.Jkt, nil), apicode.RunReportInput)
	noncanonical := strings.Repeat("A", 42) + "B"
	requireTextRefusal(t, "a thumbprint with nonzero trailing bits is refused",
		confirmTaskTextWorkerKey(t, rig, rig.Bound.Token, &noncanonical, nil), apicode.RunReportInput)
	empty := ""
	requireTextRefusal(t, "a supplied thumbprint must be nonempty",
		confirmTaskTextWorkerKey(t, rig, rig.Bound.Token, &empty, nil), apicode.RunReportInput)
	var session string
	var key *string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select session, worker_key_thumbprint from workflow_run_launches
		where issue_key = $1 and run_id = $2 and launch = 1`, rig.Issue.Key, rig.Attempt).Scan(&session, &key); err != nil {
		t.Fatal(err)
	}
	if session != "" || key != nil {
		t.Fatal("a refused confirmation bound a session or a worker key")
	}
}
