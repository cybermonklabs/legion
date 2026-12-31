//go:build testhooks

package routes_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/platform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/processes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func registerServerProcess(t *testing.T, database *store.Store, commit string, startedAgo, heartbeatOffset time.Duration) string {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(t.Context(), `
		insert into server_processes (instance, commit, dashboard_build, signing_keys, started_at, heartbeat_at,
			schema_version, schema_creatable, embedder_identity, file_store, owner_lock_protocol)
		values (gen_random_uuid(), $1, 'dashboard-build', '{fingerprint}', now() - make_interval(secs => $2),
			now() + make_interval(secs => $3), $4, $5, 'embedder', true, $6)
		returning instance::text`, commit, startedAgo.Seconds(), heartbeatOffset.Seconds(),
		pmdoc.SchemaVersion(), pmdoc.SchemaCreatable(), store.OwnerLockProtocol).Scan(&id); err != nil {
		t.Fatalf("register a server process on commit %q: %v", commit, err)
	}
	return id
}

func TestServerProcessesListsOnlyLiveRowsOldestFirst(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	expired := registerServerProcess(t, database, "expired", 4*time.Minute, -processes.LiveWindow-time.Minute)
	newest := registerServerProcess(t, database, "", time.Minute, apitest.PastTheRun)
	oldest := registerServerProcess(t, database, "same-commit", 3*time.Minute, apitest.PastTheRun)
	middle := registerServerProcess(t, database, "same-commit", 2*time.Minute, apitest.PastTheRun)
	want := []platform.ServerProcessForTest{{ID: oldest, Commit: "same-commit"}, {ID: middle, Commit: "same-commit"}, {ID: newest, Commit: ""}}

	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			target := "/api/" + version + "/server-processes"
			response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s: %d %s", target, response.Code, response.Body.String())
			}
			body := apitest.DecodeBody[core.PageForTest[platform.ServerProcessForTest]](t, response)
			if !slices.Equal(body.Items, want) || body.Total != len(want) || body.Limit != len(want) || body.Offset != 0 {
				t.Fatalf("GET %s: %+v, want all three live processes oldest first: %+v", target, body, want)
			}
			for _, item := range apitest.DecodeBody[core.PageForTest[map[string]json.RawMessage]](t, response).Items {
				if len(item) != 2 || item["id"] == nil || item["commit"] == nil {
					t.Fatalf("GET %s exposed %v, want only id and commit", target, item)
				}
			}
		})
	}

	var remains bool
	if err := database.Pool.QueryRow(t.Context(), `select exists (select from server_processes where instance = $1::uuid)`, expired).Scan(&remains); err != nil || !remains {
		t.Fatalf("expired row %s is gone (exists %v, error %v); want it kept in the table and left out of the answer", expired, remains, err)
	}
}

func TestServerProcessesHonorsExplicitPageBounds(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	oldest := registerServerProcess(t, database, "oldest", 2*time.Minute, apitest.PastTheRun)
	newest := registerServerProcess(t, database, "newest", time.Minute, apitest.PastTheRun)
	for _, version := range []string{"v1", "v2"} {
		for _, row := range []struct {
			query  string
			items  []platform.ServerProcessForTest
			limit  int
			offset int
		}{
			{"?limit=1", []platform.ServerProcessForTest{{ID: oldest, Commit: "oldest"}}, 1, 0},
			{"?limit=1&offset=1", []platform.ServerProcessForTest{{ID: newest, Commit: "newest"}}, 1, 1},
			{"?offset=1", []platform.ServerProcessForTest{{ID: newest, Commit: "newest"}}, 2, 1},
			{"?limit=100000&offset=2", []platform.ServerProcessForTest{}, 100000, 2},
		} {
			t.Run(version+row.query, func(t *testing.T) {
				target := "/api/" + version + "/server-processes" + row.query
				response := apitest.BearerRequest(t, handler, http.MethodGet, target, nil)
				if response.Code != http.StatusOK {
					t.Fatalf("GET %s: %d %s", target, response.Code, response.Body.String())
				}
				body := apitest.DecodeBody[core.PageForTest[platform.ServerProcessForTest]](t, response)
				if body.Items == nil || !slices.Equal(body.Items, row.items) || body.Total != 2 || body.Limit != row.limit || body.Offset != row.offset {
					t.Fatalf("GET %s: %+v, want items %+v, total 2, limit %d, offset %d", target, body, row.items, row.limit, row.offset)
				}
			})
		}
	}
}

func TestServerProcessesWithNothingLiveRequiresACredential(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			target := "/api/" + version + "/server-processes"
			if response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, ""); response.Code != http.StatusUnauthorized {
				t.Fatalf("GET %s without a credential: %d %s, want 401", target, response.Code, response.Body.String())
			}
			response := apitest.BearerRequest(t, handler, http.MethodGet, target, nil)
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s with a bearer: %d %s, want 200", target, response.Code, response.Body.String())
			}
			body := apitest.DecodeBody[core.PageForTest[platform.ServerProcessForTest]](t, response)
			if body.Items == nil || len(body.Items) != 0 || body.Total != 0 || body.Limit != 0 || body.Offset != 0 {
				t.Fatalf("GET %s: %+v, want items [], total 0, limit 0, offset 0", target, body)
			}
			if items := apitest.DecodeBody[struct {
				Items json.RawMessage `json:"items"`
			}](t, response).Items; string(items) != "[]" {
				t.Fatalf("GET %s: items %s, want []", target, items)
			}
		})
	}
}
