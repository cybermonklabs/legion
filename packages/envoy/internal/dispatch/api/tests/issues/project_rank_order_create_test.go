//go:build testhooks

package issues_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAProjectCreateInsertsItsRankOrderRow(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	routes := []struct{ path, suffix string }{{"/api/v1/projects", "1"}, {"/api/v2/projects", "2"}}

	created := func(path, key string, stored *string) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, path, map[string]string{"key": key, "name": key}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %s at %s: status=%d body=%s", key, path, response.Code, response.Body.String())
		}
		var rows int
		var setting *string
		if err := database.Pool.QueryRow(t.Context(), `
			select count(*), max(rank_order) from project_rank_orders where project_key = $1
		`, key).Scan(&rows, &setting); err != nil {
			t.Fatalf("read %s's row of project_rank_orders: %v", key, err)
		}
		if rows != 1 || (setting == nil) != (stored == nil) || (setting != nil && *setting != *stored) {
			t.Errorf("create %s at %s left %d rows of project_rank_orders holding %q (null: %t), want one holding %q (null: %t)",
				key, path, rows, core.DerefForTest(setting), setting == nil, core.DerefForTest(stored), stored == nil)
		}
		var events int
		if err := database.Pool.QueryRow(t.Context(), `
			select count(*) from events where project_key = $1 and type = 'project.created'
		`, key).Scan(&events); err != nil {
			t.Fatalf("read %s's project.created: %v", key, err)
		}
		if events != 1 {
			t.Errorf("create %s at %s appended %d project.created events, want one", key, path, events)
		}
	}

	for _, route := range routes {
		created(route.path, "PLAIN"+route.suffix, nil)
	}

	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	committed, err := api.DeliveryRankCutover(deps, "6648664866486648664866486648664866486648")(t.Context(), tx)
	if err != nil {
		t.Fatalf("make the delivery-rank cutover: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit the delivery-rank cutover: %v", err)
	}
	if committed != nil {
		committed()
	}
	oneBoardOrder := "one_board_order"
	for _, route := range routes {
		created(route.path, "AFTER"+route.suffix, &oneBoardOrder)
	}

	for _, route := range routes {
		key := "HELD" + route.suffix
		apitest.SeedExec(t, database, "a row for a key no project holds", `insert into project_rank_orders (project_key, rank_order) values ($1, 'board_rank_alone')`, key)
		response := apitest.DispatchRequest(t, handler, http.MethodPost, route.path, map[string]string{"key": key, "name": key}, "alice")
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusConflict || code != "PROJECT_EXISTS" {
			t.Errorf("create %s at %s over a stored row: status=%d body=%s, want 409 PROJECT_EXISTS", key, route.path, response.Code, response.Body.String())
		}
		var projects, events int
		if err := database.Pool.QueryRow(t.Context(), `
			select (select count(*) from projects where key = $1),
				(select count(*) from events where project_key = $1 and type = 'project.created')
		`, key).Scan(&projects, &events); err != nil {
			t.Fatalf("read what the refused create of %s left: %v", key, err)
		}
		if projects != 0 || events != 0 {
			t.Errorf("the refused create of %s at %s left %d projects rows and %d project.created events, want none", key, route.path, projects, events)
		}
	}
}

func TestAProjectCreateCarriesItsVisibilityOnItsEvent(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	routes := []struct{ path, suffix string }{{"/api/v1/projects", "1"}, {"/api/v2/projects", "2"}}
	created := func(path, key, want string) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, path, map[string]string{"key": key, "name": key}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %s at %s: status=%d body=%s", key, path, response.Code, response.Body.String())
		}
		if answered, ok := apitest.DecodeBody[map[string]json.RawMessage](t, response)["visibility"]; ok {
			t.Errorf("create %s at %s answered visibility %s, which a project read does not answer", key, path, answered)
		}
		var carried string
		if err := database.Pool.QueryRow(t.Context(), `
			select coalesce(payload->>'visibility', 'no visibility') from events where project_key = $1 and type = 'project.created'
		`, key).Scan(&carried); err != nil {
			t.Fatalf("read %s's project.created: %v", key, err)
		}
		if carried != want {
			t.Errorf("create %s at %s appended project.created carrying %q, want visibility %s", key, path, carried, want)
		}
	}
	for _, route := range routes {
		created(route.path, "OPEN"+route.suffix, model.ProjectPublic)
	}
	apitest.SeedExec(t, database, "a default of private", `alter table projects alter column visibility set default 'private'`)
	for _, route := range routes {
		created(route.path, "SHUT"+route.suffix, model.ProjectPrivate)
	}
}

// A person creates a project while a private one is hidden from them: the answer, the stored rows and the event are those
// of a create while every project is public, and they read the new project. A key that a hidden project or a stored
// delivery-rank setting holds is still taken.
func TestAProjectIsCreatedWhileAnotherIsPrivate(t *testing.T) {
	t.Parallel()
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{})
	f.Project(t, "HIDDEN")
	routes := []struct{ path, suffix string }{{"/api/v1/projects", "1"}, {"/api/v2/projects", "2"}}
	send := func(path, key string) *httptest.ResponseRecorder {
		t.Helper()
		return f.Send(t, http.MethodPost, path, map[string]string{"key": key, "name": key}, apitest.AccessFull)
	}
	ownEvent := func(key string) string {
		t.Helper()
		var id int64
		if err := f.Database.Pool.QueryRow(t.Context(), `select id from events where project_key = $1 and type = 'project.created'`, key).Scan(&id); err != nil {
			t.Fatalf("read the event of the create of %s: %v", key, err)
		}
		return fmt.Sprintf(`"event_ids":[%d]`, id)
	}
	stored := func(key string) (projects, settings, events int) {
		t.Helper()
		if err := f.Database.Pool.QueryRow(t.Context(), `
			select (select count(*) from projects where key = $1 and owner = $2),
				(select count(*) from project_rank_orders where project_key = $1),
				(select count(*) from events where project_key = $1 and type = 'project.created')
		`, key, apitest.AccessFull).Scan(&projects, &settings, &events); err != nil {
			t.Fatalf("read what the create of %s stored: %v", key, err)
		}
		return projects, settings, events
	}
	create := func(path, key string) string {
		t.Helper()
		response := send(path, key)
		apitest.RequireTaken(t, "create "+key+" at "+path, response, http.StatusCreated)
		if projects, settings, events := stored(key); projects != 1 || settings != 1 || events != 1 {
			t.Errorf("create %s at %s stored %d projects, %d delivery-rank settings and %d project.created events, want one of each",
				key, path, projects, settings, events)
		}
		access := f.Send(t, http.MethodGet, "/api/v2/projects/"+key+"/access", nil, apitest.AccessFull)
		apitest.RequireTaken(t, "the creator reads "+key, access, http.StatusOK)
		answer := apitest.DecodeBody[map[string]any](t, response)
		delete(answer, "created_at")
		encoded := strings.ReplaceAll(apitest.AsJSON(t, answer), key, "<key>")
		return strings.Replace(encoded, ownEvent(key), `"event_ids":["its own"]`, 1)
	}

	public := map[string]string{}
	for _, route := range routes {
		public[route.path] = create(route.path, "OPEN"+route.suffix)
	}
	f.MakePrivate(t, "HIDDEN")
	apitest.SeedExec(t, f.Database, "a row for a key no project holds", `insert into project_rank_orders (project_key) values ('KEPTRANK')`)
	for _, route := range routes {
		if answer := create(route.path, "NEXT"+route.suffix); answer != public[route.path] {
			t.Errorf("a create at %s while HIDDEN is private answers %s, want %s as while it was public", route.path, answer, public[route.path])
		}
		for _, key := range []string{"HIDDEN", "KEPTRANK"} {
			_, settingsBefore, eventsBefore := stored(key)
			apitest.WantAccess(t, "create "+key+" at "+route.path, send(route.path, key), http.StatusConflict, apicode.ProjectExists)
			if projects, settings, events := stored(key); projects != 0 || settings != settingsBefore || events != eventsBefore {
				t.Errorf("the refused create of %s at %s left %d projects of its caller, %d settings and %d events, want 0, %d and %d",
					key, route.path, projects, settings, events, settingsBefore, eventsBefore)
			}
		}
	}
}
