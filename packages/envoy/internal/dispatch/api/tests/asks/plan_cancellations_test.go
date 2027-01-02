//go:build testhooks

package asks_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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
				if answer.Code != http.StatusBadRequest || apitest.DecodeBody[apitest.RefusalAnswer](t, answer).Code != apicode.PlanInput.Name() {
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
			document := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md", blocks)
			apitest.WantStatus(t, "select the owner's plan under the same plan id and restore the task", put(map[string]any{
				"source": "owner", "generation": 2, "artifact_id": document, "version": 1, "tasks": []any{keep, drop},
			}), http.StatusOK)
			assertReplay()
		})
	}
}

//nolint:paralleltest // the document writer's staged schema setting is process-wide.
func TestAuthoredCancellationReplaysAcrossDaemonRelayVersions(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	for _, tc := range []struct {
		name  string
		hints [2]string
	}{
		{name: "old daemon writes, new daemon retries", hints: [2]string{"", "session-architect"}},
		{name: "new daemon writes, old daemon retries", hints: [2]string{"session-architect", ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := testserver.NewTaskWorkflowRig(t)
			testserver.ActivateTaskTeamIssue(t, rig)
			const keepBlock = ":::plan_task{#keep role=\"implementer\" merges=\"false\"}\nKeep the work.\n:::\n"
			const blocks = keepBlock + "\n" + ":::plan_task{#drop role=\"implementer\" merges=\"false\"}\nDrop the work.\n:::\n"
			artifact := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md", blocks, keepBlock+"\nKeep the source text.\n")
			path := "/plans/" + uuid.NewString()
			keep, drop := apitest.GraphTask("keep"), apitest.GraphTask("drop")
			apitest.WantStatus(t, "select the authored plan before custody",
				rig.Call(t, http.MethodPut, path, rig.Daemon, map[string]any{
					"source": "owner", "generation": 1, "artifact_id": artifact, "version": 1, "tasks": []any{keep, drop},
				}), http.StatusOK)
			put := func(hint, reason string) *httptest.ResponseRecorder {
				request := rig.RequestFor(t, http.MethodPut, path, rig.Daemon, map[string]any{
					"source": "owner", "generation": 1, "artifact_id": artifact, "version": 2, "tasks": []any{keep},
					"cancellations": []report.PlanTaskCancellation{{Task: "drop", Reason: reason}},
				})
				if hint != "" {
					request.Header.Set("Legion-Plan-Relay-Architect", hint)
				}
				return rig.Serve(request)
			}
			const reason = "The removed work is no longer required."
			head := apitest.EventHead(t, rig.Database)
			first := apitest.WantStatus(t, "cancel one task", put(tc.hints[0], reason), http.StatusOK)
			before := apitest.PlanEventsOf(t, rig.Database, rig.Issue.Key)
			var cancelled []int64
			for _, event := range before {
				if event.ID > head {
					cancelled = append(cancelled, event.ID)
				}
			}
			if len(cancelled) != 1 {
				t.Fatalf("the cancellation wrote %d plan events, want one", len(cancelled))
			}
			requireSelector := func(when string) {
				t.Helper()
				selector, found := apitest.AuthorizedPlanSelector(t, rig.Handler, rig.Database, head, cancelled[0])
				if found != (tc.hints[0] != "") || selector != tc.hints[0] {
					t.Fatalf("%s, the authorized log names selector %q (present %t), want %q", when, selector, found, tc.hints[0])
				}
			}
			requireSelector("before the replay")
			replay := apitest.WantStatus(t, "replay using the other daemon's request", put(tc.hints[1], reason), http.StatusOK)
			after := apitest.PlanEventsOf(t, rig.Database, rig.Issue.Key)
			if first.Body.String() != replay.Body.String() || !reflect.DeepEqual(before, after) {
				t.Fatal("the change in relay version replaced the cancellation answer or appended an event")
			}
			requireSelector("after the replay")
			apitest.RequireRefused(t, put(tc.hints[1], "A different reason."), http.StatusBadRequest, apicode.PlanInput.Name())
		})
	}
}

func TestARemovedTaskKeepsItsSlotAndReasonWhenALaterPlanRestoresIt(t *testing.T) {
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
			cancellations := []report.PlanTaskCancellation{{Task: "drop", Reason: "Another task now updates the index.\nKeep its test coverage."}}
			if test.two {
				all = append(all, map[string]any{"id": "extra", "role": "implementer"})
				cancellations = append(cancellations, report.PlanTaskCancellation{Task: "extra", Reason: "The appendix is out of scope."})
			}
			selectPlan := func(position int, tasks []map[string]any, removed []report.PlanTaskCancellation) string {
				t.Helper()
				body := map[string]any{"source": test.source, "generation": position, "tasks": tasks}
				taskMembers := defaultPlanTaskMembers
				if document != "" {
					body["generation"], body["artifact_id"], body["version"] = 1, document, position
					taskMembers = ownerPlanTaskMembers
				}
				if len(removed) > 0 {
					body["cancellations"] = removed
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
			var kept *string
			if err := json.Unmarshal(restored.Reason, &kept); err != nil {
				t.Fatalf("read the restored slot's reason: %v", err)
			}
			if restored.Key != original.Key || restored.Cancelled || kept == nil || *kept != cancellations[0].Reason {
				t.Fatalf("restored slot %s was cancelled=%t with reason %s, want original slot %s active, keeping the exact reason %q of its cancellation",
					restored.Key, restored.Cancelled, restored.Reason, original.Key, cancellations[0].Reason)
			}
			if test.retry {
				if again := selectPlan(2, []map[string]any{keep}, cancellations); again != first {
					t.Errorf("identical retry returned %s, want first answer %s", again, first)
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

// TestARemovalWithoutAReasonNamesItsWriteUntilALaterPlanRestoresIt removes two tasks on one plan
// version and restores both on the next. A task that the removal takes out with no reason is
// cancelled with a null reason and names the removal's write: alone, where the write named no
// cancellation at all and so saved no answer, and beside a task that the same write cancelled
// with a reason. After the restore no slot names a cancellation, and each keeps the reason of its
// last cancellation: the task cancelled with a reason keeps it, and every other slot holds none.
func TestARemovalWithoutAReasonNamesItsWriteUntilALaterPlanRestoresIt(t *testing.T) {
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
			version := int64(0)
			if document != "" {
				version = 2
			}
			selectPlan := func(position int, tasks []map[string]any, cancellations []report.PlanTaskCancellation) {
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
			var named []report.PlanTaskCancellation
			if test.named {
				named = []report.PlanTaskCancellation{{Task: "named", Reason: reason}}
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
			restored := slots()
			if _, held := restored["named"]; !held {
				t.Fatalf("after the restore the workflow holds no named slot: %+v", restored)
			}
			for id, slot := range restored {
				want := reasonText(nil)
				if id == "named" && test.named {
					want = reasonText(new(reason))
				}
				if slot.Cancelled || slot.Cancellation != nil || reasonText(slot.CancelReason) != want {
					t.Fatalf("after the restore the %s slot reads cancelled=%t reason %s cancellation %+v, want it active, naming no cancellation and holding reason %s",
						id, slot.Cancelled, reasonText(slot.CancelReason), slot.Cancellation, want)
				}
			}
		})
	}
}

// The members a plan route answer, a plan.recorded payload and each of their tasks hold on v1 and
// v2 alike. v1 stays as it was: a cancellation is read from the task slots of
// GET /api/v2/issues/{key}/workflow alone, so neither the answer nor the payload gains a member
// under any name, or loses one.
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
		if err := f.Database.Pool.QueryRow(t.Context(), `select count(*) from comments where strpos(body, $1) <> 0`, reason).Scan(&count); err != nil {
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
		select c.id::text, 'session:' || c.direct_session_id, g.source_event, e.id, a.event_id
		from comments c
		join graph_nodes g on g.kind = 'comment' and g.id = c.id::text
		join events e on e.type = 'comment.created' and e.payload->>'id' = c.id::text
		cross join workflow_plan_cancellation_answers a
		where a.plan_id = $1 and a.plan_version = 0 and c.issue_key is null and strpos(c.body, $2) <> 0
	`, plan, reason).Scan(&messageID, &target, &cause, &noticeEvent, &original); err != nil || original <= 0 || cause != original ||
		target != "session:"+reviewer.Token {
		t.Fatalf("notice = %s to %s, caused by event %d, want reviewer %s and cancellation event %d: %v",
			messageID, target, cause, reviewer.Token, original, err)
	}
	if parties, err := graphstore.History(t.Context(), f.Database.Pool, graphstore.KindComment, messageID, graphstore.AttributeParties); err != nil ||
		len(parties) != 1 || parties[0].ToID != target || parties[0].SourceEvent != original {
		t.Errorf("the notice's node states the parties %+v (%v), want %s once, caused by event %d", parties, err, target, original)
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

func TestRestoredTaskKeepsItsCancellationReason(t *testing.T) {
	t.Parallel()
	for _, branch := range []string{"finish and close", "cancel again"} {
		t.Run(branch, func(t *testing.T) {
			t.Parallel()
			keep := apitest.CloseTask("notes", map[string]any{"merges": false})
			work := apitest.CloseTask("work", map[string]any{"merges": true})
			tasks := []map[string]any{keep, work}
			rig := testserver.NewTaskWorkflowRig(t)
			rig.HoldSettlementRepository(t)
			rig.SetPlan(t, tasks...)
			f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
			worker := f.Worker(t, "session-original-work")
			old := f.Take(t, "work", f.Team)
			binding := f.Confirm(t, old, f.Team, worker)
			selectPlan := func(generation int, tasks []map[string]any, reason string) {
				t.Helper()
				body := map[string]any{"source": "default", "generation": generation, "tasks": tasks}
				if reason != "" {
					body["cancellations"] = []report.PlanTaskCancellation{{Task: "work", Reason: reason}}
				}
				apitest.WantStatus(t, "select the next plan", f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, body), http.StatusOK)
			}
			checkSlot := func(step string, cancelled bool, reason string) workflowstore.TaskSlot {
				t.Helper()
				slot := apitest.TaskSlotIn(t, f.Workflow(t), "work")
				if got := slot.CancelReason; slot.Key != "default/work" || slot.Cancelled != cancelled || got == nil || *got != reason {
					t.Fatalf("%s: slot %q cancelled=%t cancel_reason=%v, want default/work cancelled=%t cancel_reason=%q",
						step, slot.Key, slot.Cancelled, got, cancelled, reason)
				}
				return slot
			}
			const reasonA = "The work has moved to another change."
			const reasonB = "The new work is no longer needed."
			noticeIDs := func() []string {
				t.Helper()
				var ids []string
				if err := f.Database.Pool.QueryRow(t.Context(), `select array(
					select id::text from comments where strpos(body, $1) > 0 or strpos(body, $2) > 0)`, reasonA, reasonB).Scan(&ids); err != nil {
					t.Fatal(err)
				}
				return ids
			}
			readNotice := func(id string, recipient testserver.TourCaller, reason string) {
				t.Helper()
				route := f.RequireMounted(t, http.MethodGet, "/messages/{id}")
				response := f.Serve(f.Request(t, route, testserver.TourRequest{
					Path: map[string]string{"id": id}, Query: url.Values{"session": {recipient.Token}}, As: recipient,
				}, ""))
				message := apitest.DecodeBody[model.Message](t, apitest.WantStatus(t, "read the notice as its recipient", response, http.StatusOK))
				if message.Target == nil || *message.Target != "session:"+recipient.Token ||
					message.Body != "Task `work` was cancelled. Reason: "+reason {
					t.Fatalf("cancellation notice = %+v, want %q sent to %s", message, reason, recipient.Token)
				}
			}
			selectPlan(2, tasks[:1], reasonA)
			checkSlot("first cancellation", true, reasonA)
			first := noticeIDs()
			if len(first) != 1 {
				t.Fatalf("first cancellation wrote %d notices, want one", len(first))
			}
			readNotice(first[0], worker, reasonA)

			apitest.WantStatus(t, "record the original launch's end", f.Call(t, http.MethodPut, "/runs/"+old+"/launches/1/execution", f.Daemon,
				report.LaunchExecution{BindingID: binding, TeamRun: f.Team, EndedAt: new(time.Now().UTC())}), http.StatusOK)
			selectPlan(3, tasks, "")
			restored := checkSlot("restored task", false, reasonA)
			if !restored.Ready || restored.Attempt != "" {
				t.Fatalf("restored task = %+v, want ready for fresh custody", restored)
			}
			fresh := f.Take(t, "work", f.Team)
			if fresh == old {
				t.Fatalf("restored task reused attempt %s", old)
			}
			nextWorker := f.Worker(t, "session-restored-work")
			nextBinding := f.Confirm(t, fresh, f.Team, nextWorker)
			if ids := noticeIDs(); !slices.Equal(ids, first) {
				t.Fatalf("restoring and launching the task left notices %v, want %v", ids, first)
			}

			if branch == "cancel again" {
				selectPlan(4, tasks[:1], reasonB)
				checkSlot("second cancellation", true, reasonB)
				ids := noticeIDs()
				if len(ids) != 2 || !slices.Contains(ids, first[0]) {
					t.Fatalf("second cancellation left notices %v, want %s and one more", ids, first[0])
				}
				for _, id := range ids {
					if id != first[0] {
						readNotice(id, nextWorker, reasonB)
					}
				}
				return
			}

			close := testserver.CloseRig{RouteTour: f.RouteTour, Issue: f.Issue.Key, Daemon: f.Daemon}
			testserver.WantCloseRefused(t, close.Close(t, f.Daemon, uuid.NewString(), close.Revision(t)), apicode.CloseDeliveryMissing)
			if blockers := close.CloseState(t, f.Daemon).Blockers; len(blockers) != 1 ||
				blockers[0].Rule != apicode.CloseDeliveryMissing.Name() || !slices.Equal(blockers[0].Keys, []string{"work"}) {
				t.Fatalf("before delivery the close has blockers %+v, want the restored task to hold it", blockers)
			}
			apitest.SeedExec(t, f.Database, "record the default branch", `insert into merge_window_repositories
				(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', $2, '{}', now())`,
				apitest.SettlementRepo, apitest.TaskWorkflowHead)
			apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, "open", f.Issue.Key)
			apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
			apitest.SeedExec(t, f.Database, "complete the pull request's attribution", `update pull_request_heads
				set attribution_complete = true where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
			f.ReportFor(t, fresh, nextBinding, nextWorker, report.Facts{
				Summary: "Finished the restored work", Body: "{}", Commit: apitest.TaskWorkflowHead,
				PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull},
			})
			apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead,
				f.Issue.Key, "main", apitest.MergeCommit)
			apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
			testserver.WantClosed(t, close.Close(t, f.Daemon, uuid.NewString(), close.Revision(t)), core.CloseOutcomeClosedForTest)
			if state := close.CloseState(t, f.Daemon); state.Disposition == nil || *state.Disposition != model.IssueCloseVerified {
				t.Fatalf("restored task's issue closed with %+v, want verified delivery", state)
			}
			checkSlot("verified close", false, reasonA)
			if ids := noticeIDs(); !slices.Equal(ids, first) {
				t.Fatalf("completing and closing left notices %v, want %v", ids, first)
			}
		})
	}
}

// TestOnlyThePlanHolderCancelsTheLastTaskAndAnEarlierVersionKeepsTheEmptySelection holds Dispatch's
// half of the stale write: an earlier version answers the newer empty selection unchanged, and the
// daemon refuses that mismatch with 409 (TestRegisterPlanNamesTheTasksItsVersionAdds).
func TestOnlyThePlanHolderCancelsTheLastTaskAndAnEarlierVersionKeepsTheEmptySelection(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	rig := testserver.NewTaskWorkflowRig(t)
	rig.ServeRepositoryRead(apitest.DispositionRepo)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), apitest.DispositionRepo)
	doc := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md",
		":::plan_task{#work role=\"implementer\"}\nImplement the obsolete guard.\n:::\n")
	testserver.UploadIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md", "No task is left.\n")
	testserver.AwaitSettled(t, rig.Database, doc.ID)
	origin := mergewindowtest.NewOrigin(t)
	checkout := origin.Clone(t)
	base := origin.SHA("main")
	head := origin.Commit(t, checkout, base, "Prepare the guard", map[string]string{"guard.txt": "guard\n"})
	sibling := origin.Commit(t, checkout, base, "Unrelated work", map[string]string{"other.txt": "other\n"})
	tip := origin.Commit(t, checkout, head, "Retain the guard", map[string]string{"archive.txt": "guard archived\n"})
	const siblingTag, archiveTag = "sibling-revision", "retained-guard"
	const siblingRef, archiveRef = "refs/tags/" + siblingTag, "refs/tags/" + archiveTag
	origin.Git(t, checkout, "push", "origin", sibling+":"+siblingRef, tip+":"+archiveRef)
	verifyRemoteArchive := func() {
		t.Helper()
		if got := origin.Git(t, checkout, "ls-remote", "--exit-code", "--refs", "origin", archiveRef); got != tip+"\t"+archiveRef {
			t.Fatalf("remote archive %s = %q, want %s at %s", archiveRef, got, archiveRef, tip)
		}
		if common := origin.Git(t, checkout, "merge-base", head, tip); common != head {
			t.Fatalf("remote archive at %s has merge base %s with the report, want %s", tip, common, head)
		}
	}
	verifyRemoteArchive()
	document := doc.ID
	plan, importID, team := uuid.NewString(), uuid.NewString(), uuid.NewString()
	attempt, binding := uuid.NewString(), uuid.NewString()
	worker := rig.Worker(t, "session-implementer")
	work := map[string]any{"id": "work", "block_id": doc.RefKey + "#work@1", "role": "implementer"}
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
		"import_id": importID,
		"plan":      map[string]any{"id": plan, "source": "owner", "generation": 1, "artifact_id": document, "version": 1, "tasks": []any{work}},
		"attempts": []map[string]any{{"id": attempt, "task": "work", "team_run": team, "current": true,
			"launches": []map[string]any{{"number": 1, "session": worker.Token, "agent_key": worker.Token, "binding_id": binding,
				"placement": map[string]any{"workspace": "issue", "place_key": rig.Issue.Key,
					"repository": apitest.DispositionRepo, "revision": head}}}}},
	}), importID, plan, 1)
	testserver.ActivateTaskTeamRun(t, rig, team)
	read := func(label string) legionkit.IssueWorkflowSnapshotForTest {
		t.Helper()
		return apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, label,
			rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	}
	imported := read("read the imported selection before the holder writes it")
	custody := imported.PlanCustody
	if custody == nil || custody.Attempt == "" || imported.Plan == nil || imported.Plan.ID != plan ||
		imported.Plan.Version == nil || *imported.Plan.Version != 1 ||
		imported.Plan.ArtifactID == nil || *imported.Plan.ArtifactID != document ||
		len(imported.Plan.Tasks) != 1 || imported.Plan.Tasks[0].ID != "work" {
		t.Fatalf("import did not restore the sole authored task at version 1: plan %+v custody %+v", imported.Plan, custody)
	}
	running := apitest.TaskAttemptIn(t, *imported.TaskWorkflow, attempt)
	if !running.Current || running.Report != nil || len(running.Launches) != 1 || running.Launches[0].Session != worker.Token ||
		running.Launches[0].Placement == nil || running.Launches[0].Placement.Revision != head ||
		apitest.TaskSlotIn(t, *imported.TaskWorkflow, "work").Attempt != attempt {
		t.Fatalf("import did not restore the original running attempt and launch: %+v", running)
	}
	const holder, reason = "session-architect", "The guard is no longer needed."
	relay := func(session string, version int, tasks []any, cancellations any) map[string]any {
		body := map[string]any{"source": "owner", "generation": 1, "artifact_id": document, "version": version,
			"plan_attempt": custody.Attempt, "architect_session": session, "tasks": tasks}
		if cancellations != nil {
			body["cancellations"] = cancellations
		}
		return body
	}
	apitest.WantStatus(t, "the holder replays the selected single-task plan", rig.Call(t, http.MethodPut, "/plans/"+plan, rig.Daemon,
		relay(holder, 1, []any{work}, nil)), http.StatusOK)
	f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig}
	receipt := f.ReportFor(t, attempt, binding, worker, report.Facts{
		Summary: "Prepared the guard", Body: "{}", Commit: head, Verdict: "pass",
	})
	selected := read("read the selected task")
	workSlot := apitest.TaskSlotIn(t, *selected.TaskWorkflow, "work")
	original := apitest.TaskAttemptIn(t, *selected.TaskWorkflow, attempt)
	if selected.Plan == nil || selected.Plan.ID != plan || len(selected.Plan.Tasks) != 1 || workSlot.Attempt != attempt ||
		original.Report == nil || original.Report.ID != receipt.ID || original.Report.Commit != head ||
		original.Delivered || original.LatestLaunch() == nil || original.LatestLaunch().Session != worker.Token {
		t.Fatalf("the sole imported task must retain its first launch and unmerged report: slot %+v attempt %+v", workSlot, original)
	}
	cancellation := []map[string]string{{"task": "work", "reason": reason}}
	planEvents := func() int {
		t.Helper()
		testserver.AwaitBackgroundWrites(t, rig.Served)
		return len(apitest.PlanEventsOf(t, rig.Database, rig.Issue.Key))
	}
	eventsBefore := planEvents()
	requireUnchanged := func() {
		t.Helper()
		after := read("read after the refused amendment")
		if !reflect.DeepEqual(after.Plan, selected.Plan) || !reflect.DeepEqual(after.Tasks, selected.Tasks) ||
			!reflect.DeepEqual(after.Attempts, selected.Attempts) || planEvents() != eventsBefore {
			t.Fatalf("the refused cancellation changed the selection, slots or attempts: %+v, %+v, %+v", after.Plan, after.Tasks, after.Attempts)
		}
	}
	put := func(body map[string]any) *httptest.ResponseRecorder {
		return rig.Call(t, http.MethodPut, "/plans/"+plan, rig.Daemon, body)
	}
	undisposed := put(relay(holder, 2, []any{}, nil))
	apitest.RequireRefused(t, undisposed, http.StatusBadRequest, apicode.PlanInput.Name())
	if _, reason := testserver.RefusalOf(t, undisposed); !strings.Contains(reason, "a positional plan cannot replace the selected task workflow of "+rig.Issue.Key) {
		t.Fatalf("removal without a disposition refused with %q, want the selected task workflow to be named", reason)
	}
	requireUnchanged()
	input := relay(holder, 2, []any{}, cancellation)
	missingArchive := put(input)
	apitest.RequireRefused(t, missingArchive, http.StatusBadRequest, apicode.PlanInput.Name())
	if _, reason := testserver.RefusalOf(t, missingArchive); !strings.Contains(reason, "needs its verified remote archive") {
		t.Fatalf("missing archive refusal = %q, want the required archive to be named", reason)
	}
	requireUnchanged()
	serveArchive := func(tag, revision string) *atomic.Int32 {
		t.Helper()
		testserver.ServeDispositionArchive(t, rig, tag, revision)
		common := origin.Git(t, checkout, "merge-base", head, revision)
		comparisons := new(atomic.Int32)
		rig.Github.Answer(http.MethodGet, "/repos/"+apitest.DispositionRepo+"/compare/"+head+"..."+revision,
			func(w http.ResponseWriter, _ *http.Request) {
				comparisons.Add(1)
				fmt.Fprintf(w, `{"merge_base_commit":{"sha":%q}}`, common)
			})
		return comparisons
	}
	siblingComparisons := serveArchive(siblingTag, sibling)
	archive := workflowstore.TaskArchive{Task: workSlot.Key, Repository: apitest.DispositionRepo, Tag: siblingTag, Commit: head}
	wrongArchive := put(apitest.WithFields(input, map[string]any{"archives": []workflowstore.TaskArchive{archive}}))
	apitest.RequireRefused(t, wrongArchive, http.StatusBadRequest, apicode.PlanInput.Name())
	if _, reason := testserver.RefusalOf(t, wrongArchive); siblingComparisons.Load() == 0 || !strings.Contains(reason, "does not reach task") {
		t.Fatalf("sibling archive refusal = %q after %d comparisons, want a comparison and a refusal identifying the unreachable revision",
			reason, siblingComparisons.Load())
	}
	requireUnchanged()
	serveArchive(archiveTag, tip)
	archive.Tag = archiveTag
	input["archives"] = []workflowstore.TaskArchive{archive}
	nonholder := apitest.WithFields(input, map[string]any{"architect_session": worker.Token})
	apitest.RequireRefused(t, put(nonholder), http.StatusForbidden, apicode.RunReportForbidden.Name())
	requireUnchanged()
	first := apitest.WantStatus(t, "the holder cancels the last task", put(input), http.StatusOK)
	checkCancelled := func() {
		t.Helper()
		verifyRemoteArchive()
		if events := planEvents(); events != eventsBefore+1 {
			t.Fatalf("cancellation and its replays recorded %d plan events, want one", events-eventsBefore)
		}
		cancelled := read("read the empty selection")
		slot := apitest.TaskSlotIn(t, *cancelled.TaskWorkflow, "work")
		if cancelled.Plan == nil || cancelled.Plan.ID != plan || cancelled.Plan.Version == nil || *cancelled.Plan.Version != 2 ||
			cancelled.Plan.Tasks == nil || len(cancelled.Plan.Tasks) != 0 || slot.Key != workSlot.Key || slot.Attempt != attempt ||
			!slot.Cancelled || slot.CancelReason == nil || *slot.CancelReason != reason || slot.Archive == nil || *slot.Archive != archive {
			t.Fatalf("want version 2 with no tasks and the original slot carrying its reason and archive: plan %+v slot %+v", cancelled.Plan, slot)
		}
		retained := apitest.TaskAttemptIn(t, *cancelled.TaskWorkflow, attempt)
		if len(cancelled.Attempts) != len(selected.Attempts) || retained.Delivered || retained.PassStands || retained.Current ||
			!reflect.DeepEqual(retained.Report, original.Report) || !reflect.DeepEqual(retained.Launches, original.Launches) {
			t.Fatalf("cancellation changed the original launch, report or delivery: before %+v, after %+v", original, retained)
		}
	}
	checkCancelled()
	replay := apitest.WantStatus(t, "the holder replays the last cancellation", put(input), http.StatusOK)
	if replay.Body.String() != first.Body.String() {
		t.Fatalf("cancellation replay = %s, want original answer %s", replay.Body, first.Body)
	}
	checkCancelled()
	stale := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "relay the earlier version",
		rig.Call(t, http.MethodPut, "/plans/"+plan, rig.Daemon, relay(holder, 1, []any{work}, nil)), http.StatusOK))
	if stale.Version == nil || *stale.Version != 2 || len(stale.Tasks) != 0 {
		t.Fatalf("the earlier version answered %+v, want the selected version 2 with no tasks", stale)
	}
	checkCancelled()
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
	cancellations := []report.PlanTaskCancellation{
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
	snapshot := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the selected workflow",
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

func TestAPlanVersionStartsItsAddedAndChangedTasksAndLeavesRunningAttemptsAlone(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	task := func(id, model string) map[string]any {
		return map[string]any{"id": id, "role": "implementer", "model": model}
	}
	rig.SetPlan(t, task("a", "model-one"), task("unrelated", "model-one"), task("g", "model-one"), task("k", "model-one"))
	team := uuid.NewString()
	running := map[string]testserver.TourCaller{}
	attempts := map[string]string{}
	for _, id := range []string{"a", "unrelated"} {
		attempts[id] = rig.Take(t, id, team)
		running[id] = rig.Worker(t, "session-running-"+id)
		rig.Confirm(t, attempts[id], team, running[id])
	}
	before := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the first version",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	apitest.WantStatus(t, "select the version that adds f, changes g and removes k", rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon,
		map[string]any{"source": "default", "generation": 2, "tasks": []any{
			task("a", "model-one"), task("unrelated", "model-one"), task("g", "model-two"), task("f", "model-one"),
		}}), http.StatusOK)
	after := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the second version",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	for _, id := range []string{"a", "unrelated"} {
		was, is := apitest.TaskAttemptIn(t, *before.TaskWorkflow, attempts[id]), apitest.TaskAttemptIn(t, *after.TaskWorkflow, attempts[id])
		if !is.Current || !reflect.DeepEqual(is.Launches, was.Launches) || !reflect.DeepEqual(is.Definition, was.Definition) {
			t.Fatalf("running %s = %+v, want its attempt as before %+v", id, is, was)
		}
	}
	if slices.ContainsFunc(after.Tasks, func(slot workflowstore.TaskSlot) bool { return slot.ID == "k" && !slot.Cancelled }) {
		t.Fatal("the removed unstarted task k is still selected")
	}
	apitest.WantStatus(t, "take the removed task k", rig.Call(t, http.MethodPost, "/tasks/k/take", rig.Daemon,
		apitest.TakeTaskBody(team, uuid.NewString(), rig.Revision(t, "f"))), http.StatusNotFound)
	for _, id := range []string{"f", "g"} {
		attempt := rig.Take(t, id, team)
		granted := apitest.TaskAttemptIn(t, apitest.DecodeBody[workflowstore.TaskWorkflow](t, apitest.WantStatus(t, "read the started "+id,
			rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK)), attempt)
		if want := map[string]string{"f": "model-one", "g": "model-two"}[id]; granted.Definition.Model != want {
			t.Fatalf("task %s started with %+v, want model %s", id, granted.Definition, want)
		}
	}
	var notices int
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select count(*) from comments c join comment_mentions m on m.comment_id = c.id where m.target = any($1)`,
		[]string{"session:" + running["a"].Token, "session:" + running["unrelated"].Token}).Scan(&notices); err != nil || notices != 0 {
		t.Fatalf("the running workers received %d messages (%v), want none", notices, err)
	}
}
