//go:build testhooks

package projects_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model/payloadcases"
)

func TestAProjectCreateInsertsItsRankOrderRow(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	routes := []struct{ path, suffix string }{{"/api/v1/projects", "1"}, {"/api/v2/projects", "2"}}
	contract, v2Route := testserver.NewTourContract(t), testserver.TableRoute(t, "POST /api/v2/projects")

	created := func(path, key string, stored *string) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, path, map[string]string{"key": key, "name": key}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %s at %s: status=%d body=%s", key, path, response.Code, response.Body.String())
		}
		if path == v2Route.Pattern {
			contract.Hold(t, v2Route, response)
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
	committed, err := issues.DeliveryRankCutover(deps, "6648664866486648664866486648664866486648")(t.Context(), tx)
	if err != nil {
		t.Fatalf("make the delivery-rank cutover: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit the delivery-rank cutover: %v", err)
	}
	if committed != nil {
		committed()
	}
	apitest.RequireProjectUpdateRecorded(t, database, "PLAIN2")
	oneBoardOrder := "one_board_order"
	for _, route := range routes {
		created(route.path, "AFTER"+route.suffix, &oneBoardOrder)
	}

	for _, route := range routes {
		key := "HELD" + route.suffix
		apitest.SeedExec(t, database, "a row for a key no project holds", `insert into project_rank_orders (project_key, rank_order) values ($1, 'board_rank_alone')`, key)
		response := apitest.DispatchRequest(t, handler, http.MethodPost, route.path, map[string]string{"key": key, "name": key}, "alice")
		if route.path == v2Route.Pattern {
			contract.HoldStatusOrDefault(t, v2Route, response)
		}
		if refusal := apitest.DecodeBody[core.ErrorBodyForTest](t, response); response.Code != http.StatusConflict || refusal.Code != "PROJECT_EXISTS" {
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
	contract, v2Route := testserver.NewTourContract(t), testserver.TableRoute(t, "POST /api/v2/projects")
	created := func(path, key, want string) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, path, map[string]string{"key": key, "name": key}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %s at %s: status=%d body=%s", key, path, response.Code, response.Body.String())
		}
		if path == v2Route.Pattern {
			contract.Hold(t, v2Route, response)
			if answer := apitest.DecodeBody[access.ProjectV2ForTest](t, response); answer.Key != key || answer.Name != key {
				t.Errorf("create %s at %s answered %+v, want the created project", key, path, answer)
			}
		} else if answer := apitest.DecodeBody[access.CreatedProjectForTest](t, response); answer.Key != key || answer.Name != key {
			t.Errorf("create %s at %s answered %+v, want the created project", key, path, answer)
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
		payloadcases.RequireNewest(t, database.Pool, apitest.RecordedPayloads+"project.created-writer.json",
			apitest.RecordedProject(t, database, key, map[string]any{"visibility": want}))
	}
	for _, route := range routes {
		created(route.path, "OPEN"+route.suffix, model.ProjectPublic)
	}
	apitest.SeedExec(t, database, "a default of private", `alter table projects alter column visibility set default 'private'`)
	for _, route := range routes {
		created(route.path, "SHUT"+route.suffix, model.ProjectPrivate)
	}
}
