//go:build testhooks

package projects_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/model/payloadcases"
)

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
