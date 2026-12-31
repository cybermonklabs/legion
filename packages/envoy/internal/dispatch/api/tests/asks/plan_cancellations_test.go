//go:build testhooks

package asks_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestTaskPlanCancellationReplaysTheFirstAnswer(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			keep := map[string]any{"id": "keep", "role": "implementer"}
			drop := map[string]any{"id": "drop", "role": "implementer"}
			rig.SetPlan(t, keep, drop)
			// A plan event is a row no issue owns (plan_recorded_test.go), so it is found by the
			// issue its payload names.
			planEvents := func() []apitest.RecordedEvent[model.PlanRecordedEventPayload] {
				t.Helper()
				testserver.AwaitBackgroundWrites(t, rig.Served)
				return apitest.PlanEventsOf(t, rig.Database, rig.Issue.Key)
			}
			planned := len(planEvents())
			plan := uuid.NewString()
			const reason = "The work is outside this issue's scope."
			removal := map[string]any{"source": "default", "generation": 2, "tasks": []any{keep},
				"cancellations": []map[string]string{{"task": "drop", "reason": reason}}}
			putWithKey := func(body map[string]any, key string) *httptest.ResponseRecorder {
				route := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPut, Pattern: "/api/" + version + "/issues/" + rig.Issue.Key + "/plans/" + plan}})
				return rig.Serve(rig.Request(t, route, testserver.TourRequest{As: rig.Daemon, Body: body, Key: key}, ""))
			}
			put := func(body map[string]any) *httptest.ResponseRecorder { return putWithKey(body, "") }
			response := apitest.WantStatus(t, "remove the task with its reason", put(removal), http.StatusOK)
			first := response.Body.String()
			wantPlanMembers(t, version+" plan route answer to the cancellation", response.Body.Bytes(), planAnswerMembers, defaultPlanTaskMembers)
			before := planEvents()
			if len(before) != planned+1 {
				t.Fatalf("the removal left %d plan events about the issue, want the %d before it and its own", len(before), planned)
			}
			want := fmt.Sprintf(`{"id":%q,"issue":%q,"generation":2,"source":"default","artifact_id":null,"version":null,`+
				`"tasks":[{"id":"keep","needs":null,"attesters":null,"role":"implementer","guidance":{"skills":"","docs":""},"role_prompt":null}],`+
				`"write_recipients":{"known":false,"items":[],"event_ids":[%d]}}`+"\n", plan, rig.Issue.Key, before[planned].ID)
			if first != want {
				t.Errorf("%s cancellation returned %s, want existing plan answer %s", version, first, want)
			}
			for _, event := range before {
				if event.IssueKey != nil || event.Seq != 0 || event.Notify {
					t.Errorf("plan event %d has issue_key %v, seq %d and notify %t, want a row no issue owns, seq 0, waking nobody",
						event.ID, event.IssueKey, event.Seq, event.Notify)
				}
			}
			if removed := before[planned].Record; removed.ID != plan || removed.Generation != 2 || len(removed.Tasks) != 1 ||
				removed.Tasks[0].ID != "keep" || len(removed.Changed) == 0 {
				t.Errorf("the removal's plan event records plan %s generation %d with %d tasks, changing %v; want plan %s generation 2 holding keep alone",
					removed.ID, removed.Generation, len(removed.Tasks), removed.Changed, plan)
			}
			assertReplay := func() {
				t.Helper()
				again := put(removal)
				if again.Code != http.StatusOK || again.Body.String() != first {
					t.Errorf("an identical cancellation replay answered %d %s, want 200 %s", again.Code, again.Body.String(), first)
				}
			}
			assertReplay()
			if version == "v2" {
				key := uuid.NewString()
				apitest.WantStatus(t, "write the exact cancellation with a request key", putWithKey(removal, key), http.StatusOK)
				keyed := apitest.WantStatus(t, "replay cancellation through its request key", putWithKey(removal, key), http.StatusOK)
				if !apitest.Replayed(keyed) || keyed.Body.String() != first {
					t.Errorf("the ordinary keyed cancellation lost its original receipt: %v %s", keyed.Header(), keyed.Body)
				}
			}
			for _, cancellations := range []any{[]map[string]string{{"task": "drop", "reason": "A different reason."}}, nil} {
				changed := map[string]any{"source": "default", "generation": 2, "tasks": []any{keep}}
				if cancellations != nil {
					changed["cancellations"] = cancellations
				}
				answer := put(changed)
				if answer.Code != http.StatusBadRequest || apitest.DecodeBody[core.ErrorBodyForTest](t, answer).Code != apicode.PlanInput.Name() {
					t.Errorf("a replay with cancellations %v answered %d %s, want 400 PLAN_INPUT", cancellations, answer.Code, answer.Body.String())
				}
			}
			var stored string
			if err := rig.Database.Pool.QueryRow(t.Context(), `select cancel_reason from workflow_task_slots
				where issue_key = $1 and task_id = 'drop' and cancelled`, rig.Issue.Key).Scan(&stored); err != nil || stored != reason {
				t.Fatalf("the removed slot holds reason %q (%v), want %q", stored, err, reason)
			}
			if after := planEvents(); len(after) != len(before) {
				t.Errorf("replays left %d plan events, want the original %d", len(after), len(before))
			}
			const blocks = ":::plan_task{#keep}\nKeep the work.\n:::\n\n:::plan_task{#drop}\nReview the work.\n:::\n"
			document := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md", blocks, blocks+"\nSecond selection.\n")
			apitest.WantStatus(t, "select the owner's plan under the same plan id and restore the task", put(map[string]any{
				"source": "owner", "generation": 2, "artifact_id": document, "version": 1, "tasks": []any{keep, drop},
			}), http.StatusOK)
			assertReplay()
			const ownerReason = "The owner's plan no longer needs the review."
			apitest.WantStatus(t, "cancel the task again on the owner's plan", put(map[string]any{
				"source": "owner", "generation": 2, "artifact_id": document, "version": 2, "tasks": []any{keep},
				"cancellations": []core.PlanTaskCancellationForTest{{Task: "drop", Reason: ownerReason}},
			}), http.StatusOK)
			answer := apitest.WantStatus(t, "read cancellation history after the plan source changes",
				rig.Call(t, http.MethodGet, "/workflow/cancellations", testserver.TourPerson("alice"), nil), http.StatusOK)
			history := apitest.DecodeBody[legion.PlanCancellationHistoryForTest](t, answer)
			expected := []legion.PlanCancellationRecordForTest{
				{PlanID: plan, Source: "default", Generation: 2, Version: 0, Task: "drop", Reason: new(reason)},
				{PlanID: plan, Source: "owner", Generation: 2, Version: 2, Task: "drop", Reason: new(ownerReason)},
			}
			if got, want := historyText(t, history.Cancellations), historyText(t, expected); got != want {
				t.Errorf("history after the plan source changes = %s, want %s", got, want)
			}
		})
	}
}

func TestPlanCancellationHistorySurvivesRestore(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, source string
		two, retry   bool
	}{
		{name: "default", source: "default"},
		{name: "owner", source: "owner"},
		{name: "two tasks", source: "owner", two: true},
		{name: "retry", source: "default", retry: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			plans := [3]string{uuid.NewString(), uuid.NewString(), uuid.NewString()}
			var document string
			if test.source == "owner" {
				plans[1], plans[2] = plans[0], plans[0]
				const blocks = ":::plan_task{#keep}\nKeep the work.\n:::\n\n" +
					":::plan_task{#drop}\nUpdate the index.\n:::\n\n" +
					":::plan_task{#extra}\nUpdate the appendix.\n:::\n"
				document = apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md",
					blocks, blocks+"\nSecond selection.\n", blocks+"\nThird selection.\n")
			}
			keep := map[string]any{"id": "keep", "role": "implementer"}
			all := []map[string]any{keep, {"id": "drop", "role": "implementer"}}
			cancellations := []core.PlanTaskCancellationForTest{{Task: "drop", Reason: "Another task now updates the index.\nKeep its test coverage."}}
			if test.two {
				all = append(all, map[string]any{"id": "extra", "role": "implementer"})
				cancellations = append(cancellations, core.PlanTaskCancellationForTest{Task: "extra", Reason: "The appendix is out of scope."})
			}
			selectPlan := func(position int, tasks []map[string]any, removed []core.PlanTaskCancellationForTest) string {
				t.Helper()
				body := map[string]any{"source": test.source, "generation": position, "tasks": tasks}
				taskMembers := defaultPlanTaskMembers
				if document != "" {
					body["generation"], body["artifact_id"], body["version"] = 1, document, position
					taskMembers = ownerPlanTaskMembers
				}
				if len(removed) > 0 {
					inWriteOrder := slices.Clone(removed)
					slices.Reverse(inWriteOrder)
					body["cancellations"] = inWriteOrder
				}
				answer := apitest.WantStatus(t, fmt.Sprintf("select plan %d", position),
					rig.Call(t, http.MethodPut, "/plans/"+plans[position-1], rig.Daemon, body), http.StatusOK).Body
				wantPlanMembers(t, fmt.Sprintf("v2 plan route answer to selection %d", position), answer.Bytes(), planAnswerMembers, taskMembers)
				return answer.String()
			}
			type slot struct {
				workflowstore.TaskSlot
				Reason json.RawMessage `json:"cancel_reason"`
			}
			dropSlot := func() slot {
				t.Helper()
				response := apitest.WantStatus(t, "read the workflow snapshot",
					rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK)
				snapshot := apitest.DecodeBody[struct {
					Tasks []slot `json:"tasks"`
				}](t, response)
				for _, task := range snapshot.Tasks {
					if task.ID == "drop" {
						return task
					}
				}
				t.Fatal("workflow snapshot has no drop task")
				return slot{}
			}

			selectPlan(1, all, nil)
			original := dropSlot()
			first := selectPlan(2, []map[string]any{keep}, cancellations)
			removed := dropSlot()
			var reason string
			if err := json.Unmarshal(removed.Reason, &reason); err != nil {
				t.Fatalf("read the removed slot's reason: %v", err)
			}
			if removed.Key != original.Key || !removed.Cancelled || reason != cancellations[0].Reason {
				t.Fatalf("removed slot %s was cancelled=%t with reason %s, want original slot %s cancelled with its exact reason",
					removed.Key, removed.Cancelled, removed.Reason, original.Key)
			}
			selectPlan(3, all, nil)
			restored := dropSlot()
			if restored.Key != original.Key || restored.Cancelled || string(restored.Reason) != "null" {
				t.Fatalf("restored slot %s was cancelled=%t with reason %s, want original slot %s active with a null reason",
					restored.Key, restored.Cancelled, restored.Reason, original.Key)
			}
			if test.retry {
				if again := selectPlan(2, []map[string]any{keep}, cancellations); again != first {
					t.Errorf("identical retry returned %s, want first answer %s", again, first)
				}
			}
			reply := apitest.WantStatus(t, "read the issue's cancellation history",
				rig.Call(t, http.MethodGet, "/workflow/cancellations", testserver.TourPerson("alice"), nil), http.StatusOK)
			history := apitest.DecodeBody[legion.PlanCancellationHistoryForTest](t, reply)
			generation, version := int64(2), int64(0)
			if document != "" {
				generation, version = 1, 2
			}
			record := func(cancellation core.PlanTaskCancellationForTest) legion.PlanCancellationRecordForTest {
				return legion.PlanCancellationRecordForTest{
					PlanID: plans[1], Source: test.source, Generation: generation, Version: version,
					Task: cancellation.Task, Reason: new(cancellation.Reason),
				}
			}
			want := []legion.PlanCancellationRecordForTest{record(cancellations[0])}
			if test.two {
				want = append(want, record(cancellations[1]))
			}
			if got, wanted := historyText(t, history.Cancellations), historyText(t, want); got != wanted {
				t.Errorf("cancellation history = %s, want %s", got, wanted)
			}
			if document == "" && len(history.Cancellations) == 1 {
				wire := apitest.DecodeBody[struct {
					Cancellations []struct {
						Version json.RawMessage `json:"version"`
					} `json:"cancellations"`
				}](t, reply)
				if got := string(wire.Cancellations[0].Version); got != "0" {
					t.Errorf("default plan history has version %q, want the JSON number 0", got)
				}
			}

			marker := rig.RouteTour.Issue(t)
			taskMembers := defaultPlanTaskMembers
			if document != "" {
				taskMembers = ownerPlanTaskMembers
			}
			for _, path := range []string{"/api/v1/events/log?limit=1000", "/api/v2/events?limit=1000"} {
				t.Run(path, func(t *testing.T) {
					events := readPlanCancellationLog(t, rig, path, marker.Key)
					if len(events) != 3 {
						t.Fatalf("event log has %d plan.recorded events for the issue, want exactly three (%s, %s, %s)", len(events), plans[0], plans[1], plans[2])
					}
					for i, event := range events {
						if event.Plan.ID != plans[i] || event.Plan.Source != test.source {
							t.Fatalf("plan.recorded at selection %d has the wrong plan identity: %+v", i+1, event.Plan)
						}
						wantPlanMembers(t, fmt.Sprintf("%s plan.recorded payload at selection %d", path, i+1), event.Payload,
							planRecordedMembers, taskMembers)
					}
				})
			}
		})
	}
}

// TestPlanCancellationHistoryKeepsARemovalWithoutAReasonThatALaterPlanRestored removes two tasks
// on one plan version and restores both on the next, with no read between the two writes. A task
// that the removal names with no reason is listed with a null reason: alone, where the write named
// no cancellation at all and so saved no answer, and beside a task that the same write cancelled
// with a reason. After the restore no slot names a cancellation, so the history keeps both
// cancellations whatever the slots now hold.
func TestPlanCancellationHistoryKeepsARemovalWithoutAReasonThatALaterPlanRestored(t *testing.T) {
	t.Parallel()
	const reason = "The appendix is out of scope."
	for _, test := range []struct {
		name, source string
		named        bool
	}{
		{name: "default plan without any reason", source: "default"},
		{name: "owner plan with one reason of two", source: "owner", named: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			plans := [3]string{uuid.NewString(), uuid.NewString(), uuid.NewString()}
			var document string
			if test.source == "owner" {
				plans[1], plans[2] = plans[0], plans[0]
				const blocks = ":::plan_task{#keep}\nKeep the work.\n:::\n\n" +
					":::plan_task{#drop}\nUpdate the index.\n:::\n\n" +
					":::plan_task{#named}\nUpdate the appendix.\n:::\n"
				document = apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md",
					blocks, blocks+"\nSecond selection.\n", blocks+"\nThird selection.\n")
			}
			keep := map[string]any{"id": "keep", "role": "implementer"}
			all := []map[string]any{keep, {"id": "drop", "role": "implementer"}, {"id": "named", "role": "implementer"}}
			generation, version := int64(2), int64(0)
			if document != "" {
				generation, version = 1, 2
			}
			selectPlan := func(position int, tasks []map[string]any, cancellations []core.PlanTaskCancellationForTest) {
				t.Helper()
				body := map[string]any{"source": test.source, "generation": position, "tasks": tasks}
				if document != "" {
					body["generation"], body["artifact_id"], body["version"] = 1, document, position
				}
				if len(cancellations) > 0 {
					body["cancellations"] = cancellations
				}
				apitest.WantStatus(t, fmt.Sprintf("select plan %d", position),
					rig.Call(t, http.MethodPut, "/plans/"+plans[position-1], rig.Daemon, body), http.StatusOK)
			}
			slots := func() map[string]report.TaskSlot {
				t.Helper()
				snapshot := apitest.DecodeBody[struct {
					Tasks []report.TaskSlot `json:"tasks"`
				}](t, apitest.WantStatus(t, "read the workflow snapshot",
					rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
				held := map[string]report.TaskSlot{}
				for _, slot := range snapshot.Tasks {
					held[slot.ID] = slot
				}
				return held
			}

			selectPlan(1, all, nil)
			var named []core.PlanTaskCancellationForTest
			if test.named {
				named = []core.PlanTaskCancellationForTest{{Task: "named", Reason: reason}}
			}
			selectPlan(2, []map[string]any{keep}, named)
			removed := slots()
			if slot := removed["drop"]; !slot.Cancelled || slot.CancelReason != nil || slot.Cancellation == nil ||
				slot.Cancellation.PlanID != plans[1] || slot.Cancellation.Version != version {
				t.Fatalf("after the removal the drop slot reads cancelled=%t reason %v cancellation %+v, want it cancelled with no reason by version %d of plan %s",
					slot.Cancelled, slot.CancelReason, slot.Cancellation, version, plans[1])
			}
			var answers int
			if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from workflow_plan_cancellation_answers where plan_id = $1`,
				plans[1]).Scan(&answers); err != nil {
				t.Fatal(err)
			}
			if want := map[bool]int{false: 0, true: 1}[test.named]; answers != want {
				t.Fatalf("the removal saved %d cancellation answers, want %d: an answer is saved only for a write that names a cancellation", answers, want)
			}
			selectPlan(3, all, nil)
			for id, slot := range slots() {
				if slot.Cancelled || slot.CancelReason != nil || slot.Cancellation != nil {
					t.Fatalf("after the restore the %s slot reads cancelled=%t reason %v cancellation %+v, want it active and naming no cancellation",
						id, slot.Cancelled, slot.CancelReason, slot.Cancellation)
				}
			}

			reply := apitest.WantStatus(t, "read the issue's cancellation history",
				rig.Call(t, http.MethodGet, "/workflow/cancellations", testserver.TourPerson("alice"), nil), http.StatusOK)
			history := apitest.DecodeBody[legion.PlanCancellationHistoryForTest](t, reply)
			want := []legion.PlanCancellationRecordForTest{
				{PlanID: plans[1], Source: test.source, Generation: generation, Version: version, Task: "drop"},
				{PlanID: plans[1], Source: test.source, Generation: generation, Version: version, Task: "named"},
			}
			if test.named {
				want[1].Reason = new(reason)
			}
			if got, wanted := historyText(t, history.Cancellations), historyText(t, want); got != wanted {
				t.Fatalf("cancellation history after the restore = %s, want %s", got, wanted)
			}
			wire := apitest.DecodeBody[struct {
				Cancellations []map[string]json.RawMessage `json:"cancellations"`
			}](t, reply)
			if got, held := wire.Cancellations[0]["reason"]; !held || string(got) != "null" {
				t.Errorf("the drop row answers reason %q (present=%t), want the member reason as JSON null", got, held)
			}
		})
	}
}

// historyText spells records as the route's answer spells them, so two histories compare by that
// JSON, and a null reason differs from an empty one.
func historyText(t *testing.T, records []legion.PlanCancellationRecordForTest) string {
	t.Helper()
	text, err := json.Marshal(records)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

func TestPlanCancellationHistoryAnswersForHiddenIssueAsForMissing(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.PrivateTestProject, "Private plan history", nil)
	public := rig.Issue(t, apitest.BrokerTestProject, "Public issue without cancellations", nil)
	keep := map[string]any{"id": "keep", "role": "implementer"}
	drop := map[string]any{"id": "drop", "role": "implementer"}
	writePlanSightControl(t, rig, apitest.PrivateTestProject, issue, "v2", []map[string]any{keep, drop})
	plan := uuid.NewString()
	const reason = "The private rollout no longer needs this task."
	apitest.RequireTaken(t, "write a cancellation on the private issue",
		rig.Send(t, "plan-event-daemon-"+apitest.PrivateTestProject, http.MethodPut, "/api/v2/issues/"+issue+"/plans/"+plan, map[string]any{
			"source": "default", "generation": 2, "tasks": []map[string]any{keep},
			"cancellations": []core.PlanTaskCancellationForTest{{Task: "drop", Reason: reason}},
		}), http.StatusOK)
	rig.MakePrivate(t)

	path := func(key string) string { return "/api/v2/issues/" + key + "/workflow/cancellations" }
	allowed := rig.Send(t, apitest.NamingToken, http.MethodGet, path(issue), nil)
	apitest.RequireTaken(t, "read the private history with access", allowed, http.StatusOK)
	records := apitest.DecodeBody[legion.PlanCancellationHistoryForTest](t, allowed).Cancellations
	if len(records) != 1 || records[0].PlanID != plan || records[0].Task != "drop" || records[0].Reason == nil || *records[0].Reason != reason {
		t.Fatalf("the authorized history = %s, want the private cancellation and its reason", historyText(t, records))
	}
	publicAnswer := rig.Send(t, apitest.NamingToken, http.MethodGet, path(public), nil)
	apitest.RequireTaken(t, "read an empty history with the same credential that can see the private cancellation", publicAnswer, http.StatusOK)
	if records := apitest.DecodeBody[legion.PlanCancellationHistoryForTest](t, publicAnswer).Cancellations; records == nil || len(records) != 0 {
		t.Errorf("visible issue's history = %#v, want an empty array", records)
	}
	hidden := rig.Send(t, apitest.ScopedToken, http.MethodGet, path(issue), nil)
	missing := rig.Send(t, apitest.ScopedToken, http.MethodGet, path(apitest.PrivateTestProject+"-1999999999"), nil)
	if hidden.Code != http.StatusNotFound || hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
		t.Errorf("private history %d %s, missing history %d %s; want the same 404",
			hidden.Code, hidden.Body, missing.Code, missing.Body)
	}
	if differ := headersThatDiffer(hidden.Header(), missing.Header()); len(differ) > 0 {
		t.Errorf("private history 404 and missing history 404 differ on headers %q (private %v, missing %v); "+
			"a header only the private issue's answer carries tells the reader the issue exists", differ, hidden.Header(), missing.Header())
	}
	session := rig.Send(t, apitest.NamingToken, http.MethodGet, path(issue)+"?session=another-session", nil)
	apitest.RequireTaken(t, "refuse a session selector", session, http.StatusBadRequest)
	if refusal := apitest.DecodeBody[core.ErrorBodyForTest](t, session); refusal.Code != apicode.QueryKeyUnknown.Name() {
		t.Errorf("history with a session selector answered %+v, want QUERY_KEY_UNKNOWN", refusal)
	}
}

// The members a plan route answer, a plan.recorded payload and each of their tasks held before
// cancellation history existed, and hold on v1 and v2 alike. v1 stays as it was: a cancellation is
// read from GET /api/v2/issues/{key}/workflow/cancellations alone, so neither the answer nor the
// payload gains a member under any name, or loses one.
var (
	planAnswerMembers      = []string{"id", "issue", "generation", "source", "artifact_id", "version", "tasks", "write_recipients"}
	planRecordedMembers    = []string{"id", "issue", "generation", "source", "artifact_id", "version", "tasks", "changed"}
	defaultPlanTaskMembers = []string{"id", "needs", "attesters", "role", "guidance", "role_prompt"}
	ownerPlanTaskMembers   = []string{"id", "block_id", "needs", "attesters", "role", "text", "guidance", "role_prompt"}
)

// wantPlanMembers fails, naming them, on each member plan holds beyond members or lacks from them,
// and on each member one of its tasks holds beyond taskMembers or lacks from them.
func wantPlanMembers(t *testing.T, what string, plan json.RawMessage, members, taskMembers []string) {
	t.Helper()
	wantExactMembers(t, what, plan, members)
	var held struct {
		Tasks []json.RawMessage `json:"tasks"`
	}
	if err := json.Unmarshal(plan, &held); err != nil {
		t.Fatalf("%s has no task list: %v: %s", what, err, plan)
	}
	for i, task := range held.Tasks {
		wantExactMembers(t, fmt.Sprintf("%s task %d", what, i+1), task, taskMembers)
	}
}

func wantExactMembers(t *testing.T, what string, object json.RawMessage, want []string) {
	t.Helper()
	var members map[string]json.RawMessage
	if err := json.Unmarshal(object, &members); err != nil {
		t.Fatalf("%s is not a JSON object: %v: %s", what, err, object)
	}
	var unexpected, missing []string
	for _, name := range slices.Sorted(maps.Keys(members)) {
		if !slices.Contains(want, name) {
			unexpected = append(unexpected, name)
		}
	}
	for _, name := range want {
		if _, found := members[name]; !found {
			missing = append(missing, name)
		}
	}
	if len(unexpected) > 0 || len(missing) > 0 {
		t.Errorf("%s has unexpected members %q and lacks members %q, want exactly %q: %s", what, unexpected, missing, want, object)
	}
}

// headersThatDiffer names each header a and b do not hold alike. Date, X-Request-Id and
// Server-Timing compare by presence and count alone: no handler on this route sets one today
// (and httptest.ResponseRecorder adds no Date), so each compares as absent, but by definition
// each value is the response's own (a clock reading, a per-request ID, measured durations), and
// would differ between two answers that tell the reader the same. Every other header compares
// by its exact values, Content-Length too: the two bodies must be equal, so their lengths must be.
func headersThatDiffer(a, b http.Header) []string {
	names := slices.Collect(maps.Keys(a))
	for name := range b {
		if _, found := a[name]; !found {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	var differ []string
	for _, name := range names {
		switch name {
		case "Date", "X-Request-Id", "Server-Timing":
			if len(a[name]) != len(b[name]) {
				differ = append(differ, name)
			}
		default:
			if !slices.Equal(a[name], b[name]) {
				differ = append(differ, name)
			}
		}
	}
	return differ
}

// recordedPlan is one plan.recorded event of an issue: its plan, and its payload as the log sent it.
type recordedPlan struct {
	Plan    model.PlanRecord
	Payload json.RawMessage
}

func readPlanCancellationLog(t *testing.T, rig testserver.TaskWorkflowRig, path, marker string) []recordedPlan {
	t.Helper()
	type row struct {
		apitest.EventLogRow
		Payload json.RawMessage `json:"payload"`
	}
	rows := apitest.AwaitHorizonRead(t, rig.Database, path, func() []row {
		answer := apitest.WantStatus(t, "read the event log", apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, "alice"), http.StatusOK)
		if path == "/api/v2/events?limit=1000" {
			return apitest.DecodeBody[core.LogPage[row]](t, answer).Items
		}
		return apitest.DecodeBody[[]row](t, answer)
	}, func(rows []row) bool {
		return slices.ContainsFunc(rows, func(r row) bool {
			return r.Type == "issue.created" && r.IssueKey != nil && *r.IssueKey == marker
		})
	}, func(rows []row) string { return fmt.Sprintf("%d events", len(rows)) })
	var records []recordedPlan
	for _, row := range rows {
		if row.Type != model.PlanRecordedEventType {
			continue
		}
		record := recordedPlan{Payload: row.Payload}
		if err := json.Unmarshal(row.Payload, &record.Plan); err != nil {
			t.Fatal(err)
		}
		if record.Plan.Issue == rig.Issue.Key {
			records = append(records, record)
		}
	}
	return records
}

func TestTaskPlanCancellationNotifiesOnlyTheCancelledLaunch(t *testing.T) {
	testTask := map[string]any{"id": "test", "role": "tester", "attests": []string{"join"}}
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("review"), testTask)
	join := f.Take(t, "join", f.Team)
	f.ReportJoin(t, join, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
	reviewer := f.Worker(t, apitest.TourRecipient)
	tester := f.Worker(t, "session-retained-tester")
	architect := f.Worker(t, "session-uninvolved-architect")
	review, test := f.Take(t, "review", f.Team), f.Take(t, "test", f.Team)
	reviewBinding := f.ConfirmAt(t, review, reviewer, apitest.TaskWorkflowHead)
	f.ConfirmAt(t, test, tester, apitest.TaskWorkflowHead)
	plan := uuid.NewString()
	const reason = "Independent testing supplies the remaining evidence.\nRetire this review."
	input := map[string]any{"source": "default", "generation": 2, "tasks": []map[string]any{apitest.JoinedTask(), testTask},
		"cancellations": []map[string]string{{"task": "review", "reason": reason}}}
	put := func(body map[string]any) *httptest.ResponseRecorder {
		return f.Call(t, http.MethodPut, "/plans/"+plan, f.Daemon, body)
	}
	countNotices := func() int {
		t.Helper()
		var count int
		if err := f.Database.Pool.QueryRow(t.Context(), `select count(*) from messages where strpos(body, $1) <> 0`, reason).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	apitest.WantStatus(t, "refuse a reason naming the retained tester", put(apitest.WithFields(input, map[string]any{
		"cancellations": []map[string]string{{"task": "test", "reason": reason}},
	})), http.StatusBadRequest)
	if count := countNotices(); count != 0 {
		t.Fatalf("the refused cancellation wrote %d notices", count)
	}
	firstResponse := apitest.WantStatus(t, "select the plan cancelling the reviewer", put(input), http.StatusOK)
	first := firstResponse.Body.String()
	metadata := apitest.DecodeBody[core.WriteRecipientFieldsForTest](t, firstResponse)
	if replay := apitest.WantStatus(t, "replay the accepted cancellation", put(input), http.StatusOK).Body.String(); replay != first {
		t.Fatalf("cancellation replay = %s, want original %s", replay, first)
	}
	if metadata.Recipients == nil || len(metadata.Recipients.EventIDs) != 2 {
		t.Fatalf("the accepted cancellation named %+v, want its plan event and its notice event", metadata.Recipients)
	}
	planEvents := f.EventCount(t, f.Issue.Key, model.PlanRecordedEventType)
	replay := apitest.DecodeBody[core.WriteRecipientFieldsForTest](t, apitest.WantStatus(t, "replay the cancellation for its committed ids", put(input), http.StatusOK))
	if replay.Recipients == nil || !slices.Equal(replay.Recipients.EventIDs, metadata.Recipients.EventIDs) {
		t.Fatalf("the replay named %+v, want the accepted write's %+v", replay.Recipients, metadata.Recipients)
	}
	if _, err := f.Database.Pool.Exec(t.Context(),
		`update workflow_plan_cancellation_answers set event_ids = '{}' where plan_id = $1`, plan); err != nil {
		t.Fatal(err)
	}
	single := apitest.DecodeBody[core.WriteRecipientFieldsForTest](t, apitest.WantStatus(t, "replay an answer stored before event_ids", put(input), http.StatusOK))
	if single.Recipients == nil || !slices.Equal(single.Recipients.EventIDs, metadata.Recipients.EventIDs[:1]) {
		t.Fatalf("the replay of a single-id answer named %+v, want only the plan event %v", single.Recipients, metadata.Recipients.EventIDs[:1])
	}
	if again := f.EventCount(t, f.Issue.Key, model.PlanRecordedEventType); again != planEvents {
		t.Fatalf("the replays left %d plan events, want the accepted write's %d", again, planEvents)
	}
	if notices := countNotices(); notices != 1 {
		t.Fatalf("the replays left %d reason notices, want one", notices)
	}
	if slot := apitest.TaskSlotIn(t, f.Workflow(t), "review"); !slot.Cancelled || slot.CancelReason == nil || *slot.CancelReason != reason {
		t.Fatalf("cancelled slot = %+v, want its exact reason", slot)
	}
	facts := report.Facts{Summary: "A review after cancellation", Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: "{}"}
	late := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "record the cancelled reviewer's late report",
		f.Submit(t, review, reviewBinding, reviewer, facts), http.StatusOK))
	if late.Status != report.Historical {
		t.Fatalf("late review = %+v, want a historical receipt", late)
	}
	if kept := apitest.TaskAttemptIn(t, f.Workflow(t), test); !kept.Current || kept.LatestLaunch() == nil ||
		kept.LatestLaunch().Retired || kept.LatestLaunch().Session != tester.Token {
		t.Fatalf("retained tester = %+v, want its original active launch", kept)
	}
	if count := countNotices(); count != 1 {
		t.Fatalf("cancellation wrote %d reason notices, want one", count)
	}
	var messageID, target string
	var original, cause, noticeEvent int64
	if err := f.Database.Pool.QueryRow(t.Context(), `
		select m.id::text, m.target, g.source_event, e.id, a.event_id
		from messages m
		join graph_nodes g on g.kind = 'message' and g.id = m.id::text
		join events e on e.type = 'message.created' and e.payload->>'id' = m.id::text
		cross join workflow_plan_cancellation_answers a
		where a.plan_id = $1 and a.plan_version = 0 and m.issue_key is null and strpos(m.body, $2) <> 0
	`, plan, reason).Scan(&messageID, &target, &cause, &noticeEvent, &original); err != nil || original <= 0 || cause != original ||
		target != "session:"+reviewer.Token {
		t.Fatalf("notice = %s to %s, caused by event %d, want reviewer %s and cancellation event %d: %v",
			messageID, target, cause, reviewer.Token, original, err)
	}
	if metadata.Recipients == nil || len(metadata.Recipients.EventIDs) != 2 ||
		metadata.Recipients.EventIDs[0] != original || metadata.Recipients.EventIDs[1] != noticeEvent {
		t.Errorf("cancellation-response-events: got %+v, want plan event %d and notice event %d", metadata.Recipients, original, noticeEvent)
	}
	route := f.RequireMounted(t, http.MethodGet, "/messages/{id}")
	read := func(caller testserver.TourCaller) *httptest.ResponseRecorder {
		return f.Serve(f.Request(t, route, testserver.TourRequest{
			Path: map[string]string{"id": messageID}, Query: url.Values{"session": {caller.Token}}, As: caller,
		}, ""))
	}
	message := apitest.DecodeBody[model.Message](t, apitest.WantStatus(t, "read the committed notice as the reviewer", read(reviewer), http.StatusOK))
	if message.ID != messageID || message.Target == nil || *message.Target != target ||
		message.Body != "Task `review` was cancelled. Reason: "+reason {
		t.Fatalf("reviewer's direct notice = %+v", message)
	}
	for _, other := range []testserver.TourCaller{tester, architect} {
		answer := read(other)
		if answer.Code != http.StatusNotFound && answer.Code != http.StatusForbidden {
			t.Fatalf("unaddressed session %s read the cancellation notice: %d %s", other.Token, answer.Code, answer.Body.String())
		}
	}
}

func TestCancelAllTaskPlanAllowsVerifiedCloseWithAnAgreedPass(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCloseRig(t, "VCLCAP")
	prepareCancelAllClose(t, rig)
	rig.Record(t, "k1", "pass", apitest.HeadCommit)
	rig.PassStands(t, "k1", model.PassStandsYes)
	selectCancelAllPlan(t, rig)
	testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
	if mark := rig.ClosedMark(t); mark == nil || mark.Disposition != model.IssueCloseVerified {
		t.Fatalf("issue.closed mark = %+v, want verified delivery after cancellation", mark)
	}
}

func TestCancelAllTaskPlanKeepsAnAgreedPendingCheckOpen(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCloseRig(t, "VCLCAQ")
	prepareCancelAllClose(t, rig)
	selectCancelAllPlan(t, rig)
	testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.CloseCheckPending, "k1")
	if rig.Status(t) == "done" || rig.Events(t, "issue.closed") != 0 {
		t.Fatal("the cancellation closed the issue with an agreed check still pending")
	}
}

func prepareCancelAllClose(t *testing.T, rig testserver.CloseRig) {
	t.Helper()
	rig.ApproveVerification(t, apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, "The command exits successfully."))
	rig.ProtectedMerge(t, 70)
	rig.SeedAttempt(t, "delivered", uuid.NewString(), uuid.NewString(), `{"repository":"`+apitest.CloseRepo+`","number":70}`)
}

func selectCancelAllPlan(t *testing.T, rig testserver.CloseRig) {
	t.Helper()
	prior, plan := uuid.NewString(), uuid.NewString()
	apitest.WantStatus(t, "select the two remaining tasks", rig.PutPlan(t, prior, map[string]any{
		"tasks": []any{apitest.CloseTask("keep", nil), apitest.CloseTask("drop", nil)},
	}), http.StatusOK)
	cancellations := []core.PlanTaskCancellationForTest{
		{Task: "keep", Reason: "The protected merge already delivers the change."},
		{Task: "drop", Reason: "The agreed check still applies without this task."},
	}
	eventsBefore := len(apitest.PlanEventsOf(t, rig.Database, rig.Issue))
	for _, invalid := range []struct {
		name string
		body map[string]any
	}{
		{"omitted tasks", map[string]any{"cancellations": cancellations}},
		{"null tasks", map[string]any{"tasks": nil, "cancellations": cancellations}},
		{"positional steps", map[string]any{"tasks": []any{map[string]any{"id": "keep", "steps": []string{"implementer"}}}, "cancellations": cancellations}},
		{"missing cancellation", map[string]any{"tasks": []any{}, "cancellations": cancellations[:1]}},
	} {
		apitest.WantStatus(t, invalid.name, rig.PutPlan(t, plan, invalid.body), http.StatusBadRequest)
	}
	if selected, err := workflowstore.NewestPlan(t.Context(), rig.Database.Pool, rig.Issue); err != nil || selected == nil || selected.ID != prior ||
		len(apitest.PlanEventsOf(t, rig.Database, rig.Issue)) != eventsBefore {
		t.Fatalf("refused amendments changed the selected plan or wrote an event: %+v, %v", selected, err)
	}
	input := map[string]any{"tasks": []any{}, "cancellations": cancellations}
	first := apitest.WantStatus(t, "select the explicit empty plan", rig.PutPlan(t, plan, input), http.StatusOK)
	if record := apitest.DecodeBody[model.PlanRecord](t, first); record.ID != plan || record.Tasks == nil || len(record.Tasks) != 0 {
		t.Fatalf("cancel-all returned %+v, want plan %s with an empty tasks array", record, plan)
	}
	if replay := apitest.WantStatus(t, "repeat the cancellation", rig.PutPlan(t, plan, input), http.StatusOK); replay.Body.String() != first.Body.String() {
		t.Fatalf("cancellation replay = %s, want the original %s", replay.Body, first.Body)
	}
	if after := len(apitest.PlanEventsOf(t, rig.Database, rig.Issue)); after != eventsBefore+1 {
		t.Fatalf("cancel-all and replay wrote %d plan events, want one", after-eventsBefore)
	}
	selected, err := workflowstore.NewestPlan(t.Context(), rig.Database.Pool, rig.Issue)
	if err != nil || !selected.TaskForm() || selected.ID != plan || selected.Tasks == nil || len(selected.Tasks) != 0 {
		t.Fatalf("stored selection = %+v (%v), want native plan %s with an empty tasks array", selected, err, plan)
	}
	route := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: "/api/v2/issues/" + rig.Issue + "/workflow"}})
	snapshot := apitest.DecodeBody[core.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the selected workflow",
		rig.Serve(rig.Request(t, route, testserver.TourRequest{As: rig.Daemon}, "")), http.StatusOK))
	if snapshot.Plan == nil || snapshot.Plan.ID != plan || snapshot.Plan.Tasks == nil || len(snapshot.Plan.Tasks) != 0 {
		t.Fatalf("workflow has plan %+v, want plan %s with an empty tasks array", snapshot.Plan, plan)
	}
	for _, cancellation := range cancellations {
		slot := apitest.TaskSlotIn(t, *snapshot.TaskWorkflow, cancellation.Task)
		if !slot.Cancelled || slot.CancelReason == nil || *slot.CancelReason != cancellation.Reason || slot.Ready || slot.LaunchReady {
			t.Fatalf("task %s = %+v, want a cancelled slot with its original reason and no work ready", cancellation.Task, slot)
		}
	}
	if len(snapshot.Attempts) != 1 || snapshot.Attempts[0].Task != "delivered" || len(snapshot.PullRequests) != 1 ||
		snapshot.PullRequests[0].Number != 70 || !snapshot.PullRequests[0].Protected {
		t.Fatalf("cancel-all changed prior delivery or added work: attempts %+v, pull requests %+v", snapshot.Attempts, snapshot.PullRequests)
	}
}
