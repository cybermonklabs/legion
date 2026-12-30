//go:build testhooks

package asks_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func planRead(t *testing.T, handler http.Handler, project, issue string) model.PlanRecord {
	t.Helper()
	for _, finished := range apitest.ReadPlans(t, handler, project, "").Issues {
		if finished.Issue == issue && finished.Plan != nil {
			return *finished.Plan
		}
	}
	t.Fatalf("the plans read of %s lists no plan of %s", project, issue)
	return model.PlanRecord{}
}

// Each plan write that sets a field appends one plan.recorded about its issue, as a row no issue
// owns, under the daemon's session and waking nobody, carrying the plan as the project's plans
// read lists it after the write and the fields it set; a write sent again, and one of a version
// at or below the one the plan holds, set nothing and append nothing. So the default plan, the
// owner's version 2 that replaces it, and that version sent again with the default after it are
// two events. A default plan states its document and version empty, so the first write names them
// among the fields it set. The issue is closed first, as a closed issue takes a plan write, so the
// plans read, which lists finished issues, lists it.
func TestAPlanWriteAppendsItsEvent(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A planned run")
	apitest.CloseIssue(t, handler, issue)
	daemon := apitest.DaemonSessionOf("LEG")
	const id, document = "3b2a1c0d-4e5f-4a6b-8c7d-8e9f0a1b2c3d", "4c3b2a1d-5f6e-4b7a-9d8c-9f0e1a2b3c4d"

	apitest.PutPlanRecordOK(t, handler, issue, id, apitest.DefaultPlanBody(daemon, 1))
	recorded := apitest.PlanEventsOf(t, database, issue)
	if len(recorded) != 1 {
		t.Fatalf("the first plan write appended %d plan.recorded events, want one", len(recorded))
	}
	made := recorded[0]
	if made.Actor.Kind != "session" || made.Actor.ID != core.LegionDaemonSessionOfForTest(issue) || made.Notify {
		t.Fatalf("the plan's event is by %+v, notify %t, want the daemon's session and no wake", made.Actor, made.Notify)
	}
	if read := planRead(t, handler, "LEG", issue); !reflect.DeepEqual(made.Record.PlanRecord, read) {
		t.Fatalf("the plan's event carries %+v, want the plan the project's plans read lists, %+v", made.Record.PlanRecord, read)
	}
	if plan := made.Record.PlanRecord; plan.ID != id || plan.Issue != issue || plan.Generation != 1 || plan.Source != "default" ||
		plan.ArtifactID != nil || plan.Version != nil || len(plan.Tasks) != 1 || plan.Tasks[0].ID != "default" ||
		!slices.Equal(plan.Tasks[0].Steps, apitest.DefaultStepLine) {
		t.Fatalf("the plan's event carries %+v, want node %s of %s: generation 1, source default, no document, one task default of %v",
			plan, id, issue, apitest.DefaultStepLine)
	}
	if want := []string{"issue", "generation", "source", "artifact_id", "version", "tasks"}; !slices.Equal(made.Record.Changed, want) {
		t.Fatalf("the plan's event names %v changed, want %v", made.Record.Changed, want)
	}

	apitest.PutPlanRecordOK(t, handler, issue, id, apitest.DefaultPlanBody(daemon, 1))
	if again := apitest.PlanEventsOf(t, database, issue); len(again) != 1 {
		t.Fatalf("the plan sent again left %d plan.recorded events, want the one the first write appended", len(again))
	}

	owners := apitest.WithFields(apitest.DefaultPlanBody(daemon, 1), map[string]any{
		"source": "owner", "artifact_id": document, "version": 2,
		"tasks": []map[string]any{{"id": "default", "steps": []string{"implementer", "tester"}}},
	})
	apitest.PutPlanRecordOK(t, handler, issue, id, owners)
	recorded = apitest.PlanEventsOf(t, database, issue)
	if len(recorded) != 2 {
		t.Fatalf("the owner's version 2 left %d plan.recorded events, want the default's and its own", len(recorded))
	}
	replaced := recorded[1].Record
	if read := planRead(t, handler, "LEG", issue); !reflect.DeepEqual(replaced.PlanRecord, read) || read.Version == nil || *read.Version != 2 {
		t.Fatalf("the owner's event carries %+v, want version 2 as the project's plans read lists it, %+v", replaced.PlanRecord, read)
	}
	if plan := replaced.PlanRecord; plan.Source != "owner" || plan.ArtifactID == nil || *plan.ArtifactID != document ||
		plan.Version == nil || *plan.Version != 2 || len(plan.Tasks) != 1 || !slices.Equal(plan.Tasks[0].Steps, []string{"implementer", "tester"}) {
		t.Fatalf("the owner's event carries %+v, want source owner, document %s at version 2, one task of implementer and tester", plan, document)
	}
	if want := []string{"source", "artifact_id", "version", "tasks"}; !slices.Equal(replaced.Changed, want) {
		t.Fatalf("the owner's event names %v changed, want %v", replaced.Changed, want)
	}

	apitest.PutPlanRecordOK(t, handler, issue, id, owners)
	apitest.PutPlanRecordOK(t, handler, issue, id, apitest.DefaultPlanBody(daemon, 1))
	if after := apitest.PlanEventsOf(t, database, issue); len(after) != 2 {
		t.Fatalf("version 2 sent again and the default after it left %d plan.recorded events, want two", len(after))
	}
	apitest.OwnedByNoIssue(t, issue, apitest.PlanEventsOf(t, database, issue))
}

// A plan written with no attesters and then at the same version with them is filled: that write
// sets the plan's version and tasks again (workflowstore.PutPlan), so it appends one more
// plan.recorded, carrying the attesters as the project's plans read lists them and naming version
// and tasks changed. The attesters write sent again sets nothing and appends nothing.
func TestAPlanWriteThatFillsItsAttestersAppendsItsEvent(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A planned run with attesters")
	apitest.CloseIssue(t, handler, issue)
	daemon := apitest.DaemonSessionOf("LEG")
	const id = "5d4c3b2a-6f7e-4c8b-9a0d-1e2f3a4b5c6d"

	apitest.PutPlanRecordOK(t, handler, issue, id, apitest.DefaultPlanBody(daemon, 1))
	attested := apitest.WithFields(apitest.DefaultPlanBody(daemon, 1), map[string]any{
		"tasks": []map[string]any{{"id": "default", "steps": apitest.DefaultStepLine, "attesters": []map[string]any{{"task": "default", "place": 3}}}},
	})
	apitest.PutPlanRecordOK(t, handler, issue, id, attested)
	recorded := apitest.PlanEventsOf(t, database, issue)
	if len(recorded) != 2 {
		t.Fatalf("the plan and its attesters left %d plan.recorded events, want the plan's and the fill's", len(recorded))
	}
	filled := recorded[1].Record
	if read := planRead(t, handler, "LEG", issue); !reflect.DeepEqual(filled.PlanRecord, read) {
		t.Fatalf("the fill's event carries %+v, want the plan the project's plans read lists, %+v", filled.PlanRecord, read)
	}
	want := []model.PlanAttester{{Task: "default", Place: 3}}
	if tasks := filled.PlanRecord.Tasks; len(tasks) != 1 || tasks[0].Attesters == nil || !slices.Equal(*tasks[0].Attesters, want) {
		t.Fatalf("the fill's event carries the tasks %+v, want the one task attested by %+v", tasks, want)
	}
	if changed := []string{"version", "tasks"}; !slices.Equal(filled.Changed, changed) {
		t.Fatalf("the fill's event names %v changed, want %v", filled.Changed, changed)
	}

	apitest.PutPlanRecordOK(t, handler, issue, id, attested)
	if after := apitest.PlanEventsOf(t, database, issue); len(after) != 2 {
		t.Fatalf("the attesters sent again left %d plan.recorded events, want two", len(after))
	}
	apitest.OwnedByNoIssue(t, issue, apitest.PlanEventsOf(t, database, issue))
}

func TestWorkflowSnapshotAnswersForHiddenIssueAsForMissing(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.PrivateTestProject, "Private workflow snapshot", nil)
	plan := writePlanSightControl(t, rig, apitest.PrivateTestProject, issue, "v2", []map[string]any{{"id": "private-snapshot-work", "role": "implementer"}})
	rig.MakePrivate(t)
	path := "/api/v2/issues/" + issue + "/workflow"
	for _, control := range []*httptest.ResponseRecorder{
		rig.AsPerson(t, http.MethodGet, path, nil),
		rig.Send(t, apitest.NamingToken, http.MethodGet, path, nil),
	} {
		apitest.RequireTaken(t, "read the private issue's workflow with access", control, http.StatusOK)
		for _, value := range []string{issue, plan, "private-snapshot-work"} {
			if !strings.Contains(control.Body.String(), value) {
				t.Fatalf("the authorized workflow omits %q: %s", value, control.Body)
			}
		}
	}
	hidden := rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)
	missing := rig.Send(t, apitest.ScopedToken, http.MethodGet, "/api/v2/issues/"+apitest.PrivateTestProject+"-1999999999/workflow", nil)
	if hidden.Code != http.StatusNotFound || hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() ||
		!apitest.SightSameHeaders(hidden.Header(), apitest.SightCall{}, missing.Header(), apitest.SightCall{}) {
		t.Fatalf("private workflow %d %v %s, missing workflow %d %v %s; want the same 404", hidden.Code, hidden.Header(), hidden.Body, missing.Code, missing.Header(), missing.Body)
	}
}

func writePlanSightControl(t *testing.T, rig *testserver.PrivateProjectRig, project, issue, version string, tasks []map[string]any) string {
	t.Helper()
	id := uuid.NewString()
	token := "plan-event-daemon-" + project
	rig.Broker.Says(token, testserver.LiveDaemonTokenOf(rig.Caller.Jkt, project))
	path := "/api/" + version + "/issues/" + issue + "/plans/" + id
	response := rig.Send(t, token, http.MethodPut, path, map[string]any{
		"generation": 1, "source": "default", "actor": apitest.DaemonSessionOf(project), "tasks": tasks,
	})
	apitest.RequireTaken(t, "record a plan through its own daemon", response, http.StatusOK)
	if read := apitest.DecodeBody[model.PlanRecord](t, response); read.ID != id || read.Issue != issue || len(read.Tasks) != len(tasks) {
		t.Fatalf("plan write returned %+v, want plan %s of %s with %d tasks", read, id, issue, len(tasks))
	}
	return id
}

func TestPlanRecordEventsFollowTheirIssueVisibility(t *testing.T) {
	t.Parallel()
	published := &apitest.RecordingOutboxPublisher{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Lifetime: t.Context(), Relay: true, OutboxPublisher: published})
	privateLegacy := rig.Issue(t, apitest.PrivateTestProject, "Private legacy plan", nil)
	privateTask := rig.Issue(t, apitest.PrivateTestProject, "Private task plan", nil)
	publicLegacy := rig.Issue(t, apitest.BrokerTestProject, "Public legacy plan", nil)
	publicTask := rig.Issue(t, apitest.BrokerTestProject, "Public task plan", nil)
	rig.MakePrivate(t)
	apitest.RequireTaken(t, "full-member scoped token cannot read the private issue",
		rig.Send(t, apitest.ScopedToken, http.MethodGet, "/api/v2/issues/"+privateTask, nil), http.StatusNotFound)
	apitest.RequireTaken(t, "the same person's token naming the private project can read the issue",
		rig.Send(t, apitest.NamingToken, http.MethodGet, "/api/v2/issues/"+privateTask, nil), http.StatusOK)

	server := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, server.Close)
	dial := func(t *testing.T, token string) *testserver.SocketClient {
		t.Helper()
		header := rig.Caller.Presenting(t, http.MethodGet, "/ws/live", token, nil).Header
		return testserver.OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=plan-sight", header).
			ServedBy(rig.Database).Read()
	}
	inside, outside := dial(t, apitest.NamingToken), dial(t, apitest.ScopedToken)
	insideAfter := testserver.SubscribeEvents(t, inside, "events", nil)
	outsideAfter := testserver.SubscribeEvents(t, outside, "events", nil)
	issueSequence := func(issue string) int64 {
		t.Helper()
		var seq int64
		if err := rig.Database.Pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, issue).Scan(&seq); err != nil {
			t.Fatalf("read the sequence of %s: %v", issue, err)
		}
		return seq
	}
	before := map[string]int64{
		privateLegacy: issueSequence(privateLegacy), privateTask: issueSequence(privateTask),
		publicLegacy: issueSequence(publicLegacy), publicTask: issueSequence(publicTask),
	}
	legacy := []map[string]any{{"id": "default", "steps": []string{"implementer"}}}
	tasks := []map[string]any{{"id": "work", "role": "implementer"}}
	privateLegacyPlan := writePlanSightControl(t, rig, apitest.PrivateTestProject, privateLegacy, "v1", legacy)
	privateTaskPlan := writePlanSightControl(t, rig, apitest.PrivateTestProject, privateTask, "v2", tasks)
	publicLegacyPlan := writePlanSightControl(t, rig, apitest.BrokerTestProject, publicLegacy, "v1", legacy)
	publicTaskPlan := writePlanSightControl(t, rig, apitest.BrokerTestProject, publicTask, "v2", tasks)
	const markerTitle = "End of the plan event visibility control"
	marker := rig.Issue(t, apitest.BrokerTestProject, markerTitle, nil)
	for _, issue := range []struct{ key, id string }{
		{privateLegacy, privateLegacyPlan}, {privateTask, privateTaskPlan},
		{publicLegacy, publicLegacyPlan}, {publicTask, publicTaskPlan},
	} {
		if after := issueSequence(issue.key); after != before[issue.key] {
			t.Errorf("recording plan %s moved issue %s from sequence %d to %d", issue.id, issue.key, before[issue.key], after)
		}
		rows := apitest.PlanEventsOf(t, rig.Database, issue.key)
		if len(rows) != 1 || rows[0].Record.ID != issue.id {
			t.Fatalf("expected one plan.recorded for %s, got %+v", issue.key, rows)
		}
		if row := rows[0]; row.IssueKey != nil || row.Seq != 0 || row.Notify {
			t.Errorf("plan.recorded for %s is not an ownerless, quiet record at sequence zero: %+v", issue.key, row)
		}
	}

	assert := func(t *testing.T, body string, approved bool) {
		t.Helper()
		for _, id := range []string{publicLegacyPlan, publicTaskPlan} {
			if !strings.Contains(body, id) {
				t.Errorf("public plan %s is missing for approved=%t", id, approved)
			}
		}
		for _, private := range []struct{ form, issue, plan string }{
			{"legacy", privateLegacy, privateLegacyPlan}, {"task", privateTask, privateTaskPlan},
		} {
			if strings.Contains(body, private.plan) != approved || strings.Contains(body, private.issue) != approved {
				t.Errorf("%s plan.recorded for %s exposes plan or issue to the wrong reader (approved=%t)", private.form, private.issue, approved)
			}
		}
	}
	readSocket := func(t *testing.T, client *testserver.SocketClient, after int64) string {
		t.Helper()
		var plans strings.Builder
		for range 64 {
			frame, event := testserver.NextEvent(t, client, "events")
			if event.ID <= after {
				t.Fatalf("event position moved backward from %d to %d", after, event.ID)
			}
			after = event.ID
			if event.IssueKey != nil && *event.IssueKey == marker && event.Type == "issue.created" {
				return plans.String()
			}
			if event.Type == model.PlanRecordedEventType {
				plans.Write(frame.Event)
			}
		}
		t.Fatal("visible marker was not reached")
		return ""
	}
	t.Run("live", func(t *testing.T) {
		assert(t, readSocket(t, inside, insideAfter), true)
		assert(t, readSocket(t, outside, outsideAfter), false)
	})
	t.Run("replay", func(t *testing.T) {
		for _, reader := range []struct {
			token string
			after int64
		}{{apitest.NamingToken, insideAfter}, {apitest.ScopedToken, outsideAfter}} {
			client := dial(t, reader.token)
			if start := testserver.SubscribeEventsStart(t, client, "events", &reader.after); !start.ReplayComplete {
				t.Fatalf("resume did not include the plan writes: %+v", start)
			}
			assert(t, readSocket(t, client, reader.after), reader.token == apitest.NamingToken)
		}
	})
	for _, base := range []string{"/api/v1/events/log", "/api/v2/events"} {
		t.Run(base, func(t *testing.T) {
			path := fmt.Sprintf("%s?after=%d", base, min(insideAfter, outsideAfter))
			for _, token := range []string{apitest.NamingToken, apitest.ScopedToken} {
				body := apitest.AwaitHorizonRead(t, rig.Database, path, func() string {
					response := rig.Send(t, token, http.MethodGet, path, nil)
					apitest.RequireTaken(t, path, response, http.StatusOK)
					return response.Body.String()
				}, func(body string) bool { return strings.Contains(body, markerTitle) }, func(body string) string { return body })
				assert(t, body, token == apitest.NamingToken)
			}
		})
	}
	t.Run("record family", func(t *testing.T) {
		for _, plan := range []struct{ project, issue, id string }{
			{apitest.PrivateTestProject, privateLegacy, privateLegacyPlan}, {apitest.PrivateTestProject, privateTask, privateTaskPlan},
			{apitest.BrokerTestProject, publicLegacy, publicLegacyPlan}, {apitest.BrokerTestProject, publicTask, publicTaskPlan},
		} {
			event := apitest.PlanEventsOf(t, rig.Database, plan.issue)[0]
			testwait.Until(t, "the outbox to publish plan "+plan.id, func() (bool, bool) {
				var done bool
				if err := rig.Database.Pool.QueryRow(t.Context(), `select published_at is not null from events where id = $1`, event.ID).Scan(&done); err != nil {
					t.Fatalf("read publication of plan %s: %v", plan.id, err)
				}
				return done, done
			})
			topic := "notifications.dispatch.record." + plan.project + "." + plan.issue + ".plan.recorded"
			copies := published.CopiesOf(t, "plan.recorded", plan.id)
			item, onRecordFamily := copies[topic]
			if len(copies) != 1 || !onRecordFamily {
				t.Errorf("plan %s was published on %v, want only %s", plan.id, published.QuietOf(t, event.ID), topic)
				continue
			}
			var envelope struct {
				IssueKey string `json:"issue_key"`
				Project  string `json:"project"`
				Quiet    bool   `json:"quiet"`
			}
			if err := json.Unmarshal([]byte(item.Payload), &envelope); err != nil {
				t.Fatal(err)
			}
			if envelope.IssueKey != plan.issue || envelope.Project != plan.project || !envelope.Quiet {
				t.Errorf("plan %s envelope is %+v, want a quiet record about %s in %s", plan.id, envelope, plan.issue, plan.project)
			}
		}
	})
}

func TestAPageOfRecordedPlansFiltersTheirReferencesWithOneRead(t *testing.T) {
	t.Parallel()
	sent := &testserver.RoundTrips{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Store: apitest.TracePublicSocketStore(t, storetest.Open(t), sent)})
	source := rig.Issue(t, apitest.BrokerTestProject, "The issue of the plans", nil)
	seen := rig.Issue(t, apitest.BrokerTestProject, "A seen issue", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "A hidden issue", nil)
	rig.MakePrivate(t)
	first := apitest.EventHead(t, rig.Database) + 1
	record := func(actor, tasks string) {
		t.Helper()
		payload := fmt.Sprintf(`{"issue": %q%s}`, source, strings.NewReplacer("HIDDEN", hidden, "SEEN", seen).Replace(tasks))
		apitest.SeedExec(t, rig.Database, "a recorded plan", `
			insert into events (seq, type, actor, payload, notify) values (0, $1, $2::text::jsonb, $3::text::jsonb, false)
		`, model.PlanRecordedEventType, actor, payload)
	}
	shapes := []struct {
		tasks string
		loses bool
	}{
		{`, "tasks": [{"id": "a", "needs": [], "child_issue": "HIDDEN"}]`, true},
		{`, "tasks": [{"id": "a", "needs": [], "child_issue": "SEEN"}]`, false},
		{`, "tasks": [{"id": "a", "needs": ["HIDDEN#x", "SEEN#x"], "qualified_needs": [
			{"issue": "HIDDEN", "reference": "HIDDEN#x"}, {"issue": "SEEN", "reference": "SEEN#x"}]}]`, true},
		{`, "tasks": [{"id": "a", "needs": ["SEEN#x"], "qualified_needs": [{"issue": "SEEN", "reference": "SEEN#x"}]}]`, false},
		{`, "tasks": [{"id": "a", "dependency_inputs": [{"issue": "HIDDEN", "evidence": "1"}, {"issue": "SEEN", "evidence": "2"}]}]`, true},
		{`, "tasks": [{"id": "a", "dependency_inputs": [{"issue": "SEEN", "evidence": "2"}]}]`, false},
		{`, "tasks": [{"id": "a", "child_issue": "SEEN"}, {"id": "b", "needs": ["HIDDEN#x"], "child_issue": "HIDDEN",
			"qualified_needs": [{"issue": "HIDDEN", "reference": "HIDDEN#x"}], "dependency_inputs": [{"issue": "HIDDEN"}]}]`, true},
		{`, "tasks": [{"id": "a", "needs": ["b"]}, {"id": "b", "needs": []}]`, false},
		{`, "tasks": null`, false},
		{``, false},
	}
	for _, actor := range []string{`{"kind": "user", "id": "alice"}`, `{"kind": "session", "id": "legion-daemon:` + apitest.PrivateTestProject + `"}`} {
		for _, shape := range shapes {
			record(actor, shape.tasks)
		}
	}

	request := testserver.WithAdmittedCaller(t, rig.Served, rig.Caller.Presenting(t, http.MethodGet, "/api/v1/events/log", apitest.ScopedToken, nil))
	who := api.ServerRequestReaderForTest(rig.Served, request)
	ctx := core.WithRequestViewerForTest(context.WithValue(api.ServerRequestContextForTest(rig.Served, request.Context()), apitest.CountedRead{}, true), who)
	viewer, err := api.ServerRequestViewerForTest(rig.Served, ctx)
	if err != nil {
		t.Fatalf("resolve what the reader sees: %v", err)
	}
	stored, err := api.ServerReadEventsAfterIDForTest(rig.Served, core.AsServerForTest(store.WithSystemWork(ctx)), model.Actor{}, first-1, first+100, core.MaxEventReplayForTest)
	if err != nil || len(stored) != 2*len(shapes) {
		t.Fatalf("the log holds %d plans, want %d: %v", len(stored), 2*len(shapes), err)
	}
	alone := func(event *model.Event) error {
		_, err := api.ServerProjectEventRelationshipsForTest(rig.Served, ctx, event, viewer, func() bool { return false })
		return err
	}
	want := slices.Clone(stored)
	for index := range want {
		if err := alone(&want[index]); err != nil {
			t.Fatalf("filter plan %d alone: %v", index, err)
		}
		before, after := string(stored[index].Payload.(json.RawMessage)), string(want[index].Payload.(json.RawMessage))
		if loses := shapes[index%len(shapes)].loses; (before != after) != loses || strings.Contains(after, hidden) {
			t.Fatalf("plan %d alone reads %s, stored as %s; want a change: %t", index, after, before, loses)
		}
	}
	if want[0].Actor != stored[0].Actor || want[len(shapes)].Actor == stored[len(shapes)].Actor {
		t.Fatalf("the actors read %+v and %+v, want the hidden project's daemon hidden alone", want[0].Actor, want[len(shapes)].Actor)
	}

	page := func(after int64, plans []model.Event) []string {
		t.Helper()
		sent.Take()
		events, err := api.ServerReadEventsAfterIDForTest(rig.Served, ctx, who, after, first+100, len(plans))
		statements := sent.Take()
		if err != nil || len(events) != len(plans) {
			t.Fatalf("a page of %d plans after event %d holds %d: %v", len(plans), after, len(events), err)
		}
		for index, event := range events {
			if !reflect.DeepEqual(event, plans[index]) {
				t.Errorf("plan %d of a page of %d reads %s by %+v, want it as it reads alone, %s by %+v",
					index, len(plans), event.Payload, event.Actor, plans[index].Payload, plans[index].Actor)
			}
		}
		return statements
	}
	one := page(first-1, want[:1])
	const readOfTheAgentsThatWrote = 1
	for plans, more := range map[int]int{2: 0, len(shapes) + 1: readOfTheAgentsThatWrote, len(want): readOfTheAgentsThatWrote} {
		if statements := page(first-1, want[:plans]); len(statements) != len(one)+more {
			t.Errorf("a page of %d plans sends %d statements, and a page of one sends %d; want %d more:\n%s",
				plans, len(statements), len(one), more, strings.Join(statements, "\n"))
		}
	}
	if statements := page(want[6].ID, want[7:10]); len(statements) != len(one)-1 {
		t.Errorf("a page of plans that name no issue sends %d statements, want no read of the issues beside the page's %d:\n%s",
			len(statements), len(one)-1, strings.Join(statements, "\n"))
	}

	record(`{"kind": "user", "id": "alice"}`, `, "tasks": "no list"`)
	broken := model.Event{ID: apitest.EventHead(t, rig.Database), Type: model.PlanRecordedEventType, Payload: json.RawMessage(`{"tasks": "no list"}`)}
	fault := alone(&broken)
	if _, err := api.ServerReadEventsAfterIDForTest(rig.Served, ctx, who, first-1, first+100, core.MaxEventReplayForTest); fault == nil || err == nil || err.Error() != fault.Error() {
		t.Errorf("a page with a plan whose tasks are no list fails with %v, want %v", err, fault)
	}
}
