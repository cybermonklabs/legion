//go:build testhooks

package access_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestStepAndPlanRecordedEventsFollowTheirIssue: each kind of writer that the route of a step or of a plan admits writes
// one event of an issue, whose project then turns private. Only a reader of the issue reads it. In the control the event
// has no issue to follow, so the writer's own place decides, and a reader outside gets the events of two writers.
func TestStepAndPlanRecordedEventsFollowTheirIssue(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	runTable := func(t *testing.T, controlWithoutParent bool) {
		t.Helper()
		rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
		privateIssue := rig.Issue(t, apitest.PrivateTestProject, "Private workflow record subject", map[string]any{"assignee": apitest.BrokerTestPerson})
		testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")

		if controlWithoutParent {
			classes := maps.Clone(store.RowSecurityClasses)
			eventsTable := classes["events"]
			eventsTable.Parents = slices.DeleteFunc(slices.Clone(eventsTable.Parents), func(edge store.RowSecurityParent) bool {
				return strings.Contains(edge.On, "step.recorded")
			})
			classes["events"] = eventsTable
			rendered, err := store.RowSecurityStampsForTest(classes, []string{"events"})
			if err != nil {
				t.Fatalf("render control events stamp: %v", err)
			}
			const startMarker = "create or replace function public.events_row_security_stamp() returns trigger"
			const endMarker = "revoke all on function public.events_row_security_stamp() from public;"
			_, afterStart, ok := strings.Cut(rendered, startMarker)
			if !ok {
				t.Fatal("control renderer did not produce events_row_security_stamp")
			}
			body, _, ok := strings.Cut(afterStart, endMarker)
			if !ok {
				t.Fatal("control renderer did not produce events_row_security_stamp revoke boundary")
			}
			apitest.SeedExec(t, rig.Database, "install control events_row_security_stamp without record issue parent",
				startMarker+body+endMarker)
		}

		const ownDaemon, otherDaemon = "a-token-of-the-issues-daemon", "a-token-of-another-projects-daemon"
		rig.Broker.Says(ownDaemon, testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.PrivateTestProject))
		rig.Broker.Says(otherDaemon, testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.BrokerTestProject))
		type put func(path string, body map[string]any) *httptest.ResponseRecorder
		under := func(token string) put {
			return func(path string, body map[string]any) *httptest.ResponseRecorder {
				return rig.Send(t, token, http.MethodPut, path, body)
			}
		}
		withoutProject := func(path string, body map[string]any) *httptest.ResponseRecorder {
			return apitest.SessionRequest(t, rig.Handler, http.MethodPut, path, body)
		}
		person := func(path string, body map[string]any) *httptest.ResponseRecorder {
			return rig.AsPerson(t, http.MethodPut, path, body)
		}
		step := func(actor map[string]any) map[string]any {
			return map[string]any{"actor": actor, "task": "default", "step": 1, "kind": "step", "role": "implementer", "generation": 1}
		}
		agent := map[string]any{"kind": "session", "id": apitest.BrokerTestSession}

		after := apitest.EventHead(t, rig.Database)
		type written struct {
			name     string
			id       int64
			byWriter *string
		}
		var events []written
		for _, write := range []struct {
			name, records string
			put           put
			body          map[string]any
			refused       bool
			byWriter      *string
		}{
			{name: "a step of an agent without a project", records: "steps", put: withoutProject, body: step(apitest.DaemonSessionOf(apitest.PrivateTestProject))},
			{name: "a plan of an agent without a project", records: "plans", put: withoutProject, body: apitest.DefaultPlanBody(apitest.DaemonSessionOf(apitest.PrivateTestProject), 1)},
			{name: "a step of the issue's daemon", records: "steps", put: under(ownDaemon), body: step(apitest.DaemonSessionOf(apitest.PrivateTestProject))},
			{name: "a plan of the issue's daemon", records: "plans", put: under(ownDaemon), body: apitest.DefaultPlanBody(apitest.DaemonSessionOf(apitest.PrivateTestProject), 1)},
			{name: "a step of another project's daemon", records: "steps", put: under(otherDaemon), body: step(apitest.DaemonSessionOf(apitest.BrokerTestProject)), byWriter: new(apitest.BrokerTestProject)},
			{name: "a plan of another project's daemon", records: "plans", put: under(otherDaemon), body: apitest.DefaultPlanBody(apitest.DaemonSessionOf(apitest.BrokerTestProject), 1), byWriter: new(apitest.BrokerTestProject)},
			{name: "the assignee's acceptance", records: "steps", put: person, body: map[string]any{
				"task": "default", "step": 4, "kind": "step", "role": "acceptance", "generation": 1,
				"result": "passed", "ended_at": apitest.StepEnd, "repo": "acme/widgets", "pull_request": 12,
			}, byWriter: new("")},
			{name: "a plan of a person", records: "plans", put: person, body: apitest.DefaultPlanBody(nil, 1), refused: true},
			{name: "a step of an agent that is no daemon", records: "steps", put: under(apitest.NamingToken), body: step(agent), refused: true},
			{name: "a plan of an agent that is no daemon", records: "plans", put: under(apitest.NamingToken), body: apitest.DefaultPlanBody(agent, 1), refused: true},
		} {
			head := apitest.EventHead(t, rig.Database)
			response := write.put("/api/v1/issues/"+privateIssue+"/"+write.records+"/"+uuid.NewString(), write.body)
			if write.refused {
				recorded := apitest.CountRows(t, rig.Database, `select count(*) from events where id > $1 and type like '%.recorded'`, head)
				if response.Code != http.StatusForbidden || apitest.ResponseCode(t, response) != apicode.StepWriter.V1Name() || recorded != 0 {
					t.Errorf("%s: %d %s with %d events, want 403 %s and none", write.name, response.Code, response.Body, recorded, apicode.StepWriter.V1Name())
				}
				continue
			}
			apitest.RequireTaken(t, write.name, response, http.StatusOK)
			eventType := model.StepRecordedEventType
			if write.records == "plans" {
				eventType = model.PlanRecordedEventType
			}
			events = append(events, written{write.name, eventAfter(t, rig.Database, head, eventType), write.byWriter})
		}
		head := apitest.EventHead(t, rig.Database)
		apitest.RequireTaken(t, "edit the issue", rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+privateIssue,
			map[string]any{"title": "Private workflow record subject, edited"}), http.StatusOK)
		events = append(events, written{name: "an edit of the issue", id: eventAfter(t, rig.Database, head, "issue.updated")})

		rig.MakePrivate(t)
		testserver.SettleServed(t, rig.Served)

		logged := func(login string) map[int64]bool {
			t.Helper()
			response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, fmt.Sprintf("/api/v1/events/log?after=%d&limit=1000", after), nil, login)
			apitest.RequireTaken(t, "read the event log as "+login, response, http.StatusOK)
			seen := map[int64]bool{}
			for _, row := range apitest.DecodeBody[[]apitest.EventLogRow](t, response) {
				seen[row.ID] = true
			}
			return seen
		}
		outsiderHTTP, ownerHTTP := logged("bob"), logged(apitest.BrokerTestPerson)

		ids := make([]int64, len(events))
		for index, event := range events {
			ids[index] = event.id
		}
		outsiderSQL := map[int64]bool{}
		if err := pgx.BeginFunc(ctx, rig.Database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
				return err
			}
			if err := store.SetViewer(ctx, tx, store.Viewer{Sees: []string{apitest.BrokerTestProject}, Person: "bob", Open: true}); err != nil {
				return err
			}
			rows, err := tx.Query(ctx, `select id from events where id = any($1::bigint[])`, ids)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var id int64
				if err := rows.Scan(&id); err != nil {
					return err
				}
				outsiderSQL[id] = true
			}
			return rows.Err()
		}); err != nil {
			t.Fatalf("read events as dispatch_app outsider: %v", err)
		}

		for _, event := range events {
			var stored string
			if err := rig.Database.Pool.QueryRow(ctx, `select coalesce(subject_project, '') from events where id = $1`, event.id).Scan(&stored); err != nil {
				t.Fatalf("read the project of %s: %v", event.name, err)
			}
			if outsiderHTTP[event.id] {
				t.Errorf("%s: a reader outside gets the event in /api/v1/events/log", event.name)
			}
			if !ownerHTTP[event.id] {
				t.Errorf("%s: the project's owner does not get the event", event.name)
			}
			want, outside := apitest.PrivateTestProject, false
			if controlWithoutParent {
				if event.byWriter == nil {
					continue
				}
				want, outside = *event.byWriter, true
			}
			if stored != want || outsiderSQL[event.id] != outside {
				t.Errorf("%s: stored in project %q, and a reader outside reads it by SQL: %t; want %q and %t", event.name, stored, outsiderSQL[event.id], want, outside)
			}
		}
	}

	t.Run("with_issue_parent", func(t *testing.T) {
		t.Parallel()
		runTable(t, false)
	})

	t.Run("control_without_issue_parent", func(t *testing.T) {
		t.Parallel()
		runTable(t, true)
	})
}

func eventAfter(t *testing.T, database *store.Store, head int64, eventType string) int64 {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(t.Context(), `select id from events where id > $1 and type = $2 order by id limit 1`, head, eventType).Scan(&id); err != nil {
		t.Fatalf("read the event %s that the write made: %v", eventType, err)
	}
	return id
}

func TestStepRecordedBlanksUnreadablePullRequest(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	publicIssue := rig.Issue(t, apitest.BrokerTestProject, "Visible issue with step pull requests", nil)
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")

	apitest.SeedExec(t, rig.Database, "stored pull request 42", `
		insert into delivery_pull_requests (repo, number, title, url, author, created_at)
		values ('acme/widgets', 42, 'Visible PR', 'https://github.com/acme/widgets/pull/42', 'alice', now())
	`)

	after := apitest.EventHead(t, rig.Database)
	recordStep := func(t *testing.T, repo string, pullRequest int) int64 {
		t.Helper()
		body := map[string]any{"actor": apitest.DaemonSessionOf(apitest.BrokerTestProject), "task": "default", "step": 1, "kind": "step", "role": "implementer", "generation": 1}
		if repo != "" {
			body["repo"], body["pull_request"] = repo, pullRequest
		}
		head := apitest.EventHead(t, rig.Database)
		apitest.RequireTaken(t, "record a step", apitest.SessionRequest(t, rig.Handler, http.MethodPut,
			"/api/v1/issues/"+publicIssue+"/steps/"+uuid.NewString(), body), http.StatusOK)
		return eventAfter(t, rig.Database, head, model.StepRecordedEventType)
	}

	storedPRID := recordStep(t, "acme/widgets", 42)
	mixedCasePRID := recordStep(t, "ACME/Widgets", 42)
	unstoredPRID := recordStep(t, "acme/widgets", 99)
	noPRID := recordStep(t, "", 0)
	testserver.SettleServed(t, rig.Served)

	readStepFields := func(t *testing.T, login string) map[int64]map[string]any {
		t.Helper()
		resp := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, fmt.Sprintf("/api/v1/events/log?after=%d&limit=1000", after), nil, login)
		apitest.RequireTaken(t, "read events log as "+login, resp, http.StatusOK)
		rows := apitest.DecodeBody[[]struct {
			ID      int64           `json:"id"`
			Payload json.RawMessage `json:"payload"`
		}](t, resp)
		out := map[int64]map[string]any{}
		for _, row := range rows {
			var fields map[string]any
			if err := json.Unmarshal(row.Payload, &fields); err != nil {
				t.Fatalf("decode payload of %d: %v", row.ID, err)
			}
			out[row.ID] = fields
		}
		return out
	}

	allPublicFields := readStepFields(t, "bob")
	if got := allPublicFields[unstoredPRID]; got["repo"] != "acme/widgets" || got["pull_request"] != float64(99) {
		t.Errorf("everyRow reader before private project = repo:%v pr:%v, want acme/widgets / 99", got["repo"], got["pull_request"])
	}

	rig.MakePrivate(t)
	testserver.SettleServed(t, rig.Served)

	bobFields := readStepFields(t, "bob")
	if got := bobFields[storedPRID]; got["repo"] != "acme/widgets" || got["pull_request"] != float64(42) {
		t.Errorf("stored PR for non-everyRow reader = repo:%v pr:%v, want acme/widgets / 42", got["repo"], got["pull_request"])
	}
	if got := bobFields[mixedCasePRID]; got["repo"] != "ACME/Widgets" || got["pull_request"] != float64(42) {
		t.Errorf("mixed-case stored PR for non-everyRow reader = repo:%v pr:%v, want ACME/Widgets / 42", got["repo"], got["pull_request"])
	}
	if got := bobFields[unstoredPRID]; got["repo"] != "acme/widgets" || got["pull_request"] != nil {
		t.Errorf("unstored PR for non-everyRow reader = repo:%v pr:%v, want acme/widgets / nil", got["repo"], got["pull_request"])
	}
	if got := bobFields[noPRID]; got["repo"] != nil || got["pull_request"] != nil {
		t.Errorf("step with no PR = repo:%v pr:%v, want nil / nil", got["repo"], got["pull_request"])
	}

	var storedNumber int
	if err := rig.Database.Pool.QueryRow(ctx, `select (payload->>'pull_request')::int from events where id = $1`, unstoredPRID).Scan(&storedNumber); err != nil || storedNumber != 99 {
		t.Fatalf("stored pull_request mutated to %d (%v), want 99", storedNumber, err)
	}

	apitest.SeedExec(t, rig.Database, "stored pull request 99 control", `
		insert into delivery_pull_requests (repo, number, title, url, author, created_at)
		values ('acme/widgets', 99, 'Now visible PR', 'https://github.com/acme/widgets/pull/99', 'alice', now())
	`)
	bobAfter := readStepFields(t, "bob")
	if got := bobAfter[unstoredPRID]; got["repo"] != "acme/widgets" || got["pull_request"] != float64(99) {
		t.Errorf("control: PR #99 after insertion = repo:%v pr:%v, want acme/widgets / 99", got["repo"], got["pull_request"])
	}
}
