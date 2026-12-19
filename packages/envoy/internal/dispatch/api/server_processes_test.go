package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// registerServerProcess writes a process's registry row with its start and heartbeat relative to
// the database's clock, registered at this build's schema versions. A positive heartbeatOffset
// past the run keeps a live fixture live without a heartbeat loop; a negative one past
// processes.LiveWindow makes it expired without pruning it.
func registerServerProcess(t *testing.T, database *store.Store, commit string, startedAgo, heartbeatOffset time.Duration) string {
	t.Helper()
	return registerServerProcessAt(t, database, commit, startedAgo, heartbeatOffset, pmdoc.SchemaVersion(), pmdoc.SchemaCreatable())
}

// registerServerProcessAt is registerServerProcess with the schema versions the process registers.
func registerServerProcessAt(t *testing.T, database *store.Store, commit string, startedAgo, heartbeatOffset time.Duration, schemaVersion, schemaCreatable int) string {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(t.Context(), `
		insert into server_processes (instance, commit, dashboard_build, signing_keys, started_at, heartbeat_at,
			schema_version, schema_creatable, embedder_identity, file_store, owner_lock_protocol)
		values (gen_random_uuid(), $1, 'dashboard-build', '{fingerprint}', now() - make_interval(secs => $2),
			now() + make_interval(secs => $3), $4, $5, 'embedder', true, $6)
		returning instance::text`, commit, startedAgo.Seconds(), heartbeatOffset.Seconds(),
		schemaVersion, schemaCreatable, store.OwnerLockProtocol).Scan(&id); err != nil {
		t.Fatalf("register a server process on commit %q: %v", commit, err)
	}
	return id
}

// thisBuild is a serverProcess registered at this build's schema versions, as registerServerProcess
// registers it.
func thisBuild(id, commit string) serverProcess {
	return serverProcess{ID: id, Commit: commit, SchemaVersion: pmdoc.SchemaVersion(), SchemaCreatable: pmdoc.SchemaCreatable()}
}

// Both API versions list each live process, not each distinct commit, oldest first. The registry
// read filters an expired row even before pruning, and the wire answer exposes only id, commit and
// the two schema versions.
func TestServerProcessesListsOnlyLiveRowsOldestFirst(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	expired := registerServerProcess(t, database, "expired", 4*time.Minute, -processes.LiveWindow-time.Minute)
	newest := registerServerProcess(t, database, "", time.Minute, pastTheRun)
	oldest := registerServerProcess(t, database, "same-commit", 3*time.Minute, pastTheRun)
	middle := registerServerProcess(t, database, "same-commit", 2*time.Minute, pastTheRun)
	want := []serverProcess{thisBuild(oldest, "same-commit"), thisBuild(middle, "same-commit"), thisBuild(newest, "")}

	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			target := "/api/" + version + "/server-processes"
			response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s: %d %s", target, response.Code, response.Body.String())
			}
			body := decodeBody[page[serverProcess]](t, response)
			if !slices.Equal(body.Items, want) || body.Total != len(want) || body.Limit != len(want) || body.Offset != 0 {
				t.Fatalf("GET %s: %+v, want all three live processes oldest first: %+v", target, body, want)
			}
			for _, item := range decodeBody[page[map[string]json.RawMessage]](t, response).Items {
				if len(item) != 4 || item["id"] == nil || item["commit"] == nil || item["schema_version"] == nil || item["schema_creatable"] == nil {
					t.Fatalf("GET %s exposed %v, want only id, commit, schema_version and schema_creatable", target, item)
				}
			}
		})
	}

	var remains bool
	if err := database.Pool.QueryRow(t.Context(), `select exists (select from server_processes where instance = $1::uuid)`, expired).Scan(&remains); err != nil || !remains {
		t.Fatalf("expired row %s is gone (exists %v, error %v); want it kept in the table and left out of the answer", expired, remains, err)
	}
}

// A check after a deploy reads from this route whether every live process reads a given schema
// version, so each process is answered with the versions it registered, not this build's: two
// processes of the fleet registered at different versions answer different versions.
func TestServerProcessesAnswerEachProcessSchemaVersions(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	earlier := registerServerProcessAt(t, database, "earlier", 2*time.Minute, pastTheRun, 18, 16)
	later := registerServerProcessAt(t, database, "later", time.Minute, pastTheRun, 19, 16)
	want := []serverProcess{
		{ID: earlier, Commit: "earlier", SchemaVersion: 18, SchemaCreatable: 16},
		{ID: later, Commit: "later", SchemaVersion: 19, SchemaCreatable: 16},
	}
	for _, version := range []string{"v1", "v2"} {
		target := "/api/" + version + "/server-processes"
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", target, response.Code, response.Body.String())
		}
		if body := decodeBody[page[serverProcess]](t, response); !slices.Equal(body.Items, want) {
			t.Errorf("GET %s answered %+v, want each process at the versions it registered: %+v", target, body.Items, want)
		}
	}
}

// With Whole list bounds, an explicit limit and offset still select that page; an offset alone
// reads the rest, and an offset past the end answers an empty array with the whole list's total.
func TestServerProcessesHonorsExplicitPageBounds(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	oldest := registerServerProcess(t, database, "oldest", 2*time.Minute, pastTheRun)
	newest := registerServerProcess(t, database, "newest", time.Minute, pastTheRun)
	for _, version := range []string{"v1", "v2"} {
		for _, row := range []struct {
			query  string
			items  []serverProcess
			limit  int
			offset int
		}{
			{"?limit=1", []serverProcess{thisBuild(oldest, "oldest")}, 1, 0},
			{"?limit=1&offset=1", []serverProcess{thisBuild(newest, "newest")}, 1, 1},
			{"?offset=1", []serverProcess{thisBuild(newest, "newest")}, 2, 1},
			{"?limit=100000&offset=2", []serverProcess{}, 100000, 2},
		} {
			t.Run(version+row.query, func(t *testing.T) {
				target := "/api/" + version + "/server-processes" + row.query
				response := bearerRequest(t, handler, http.MethodGet, target, nil)
				if response.Code != http.StatusOK {
					t.Fatalf("GET %s: %d %s", target, response.Code, response.Body.String())
				}
				body := decodeBody[page[serverProcess]](t, response)
				if body.Items == nil || !slices.Equal(body.Items, row.items) || body.Total != 2 || body.Limit != row.limit || body.Offset != row.offset {
					t.Fatalf("GET %s: %+v, want items %+v, total 2, limit %d, offset %d", target, body, row.items, row.limit, row.offset)
				}
			})
		}
	}
}

// An empty registry is an empty array, not null, under both versions. Authentication is required,
// and the shared agent bearer is enough: the route needs no person scope.
func TestServerProcessesWithNothingLiveRequiresACredential(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			target := "/api/" + version + "/server-processes"
			if response := dispatchRequest(t, handler, http.MethodGet, target, nil, ""); response.Code != http.StatusUnauthorized {
				t.Fatalf("GET %s without a credential: %d %s, want 401", target, response.Code, response.Body.String())
			}
			response := bearerRequest(t, handler, http.MethodGet, target, nil)
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s with a bearer: %d %s, want 200", target, response.Code, response.Body.String())
			}
			body := decodeBody[page[serverProcess]](t, response)
			if body.Items == nil || len(body.Items) != 0 || body.Total != 0 || body.Limit != 0 || body.Offset != 0 {
				t.Fatalf("GET %s: %+v, want items [], total 0, limit 0, offset 0", target, body)
			}
			if items := decodeBody[struct {
				Items json.RawMessage `json:"items"`
			}](t, response).Items; string(items) != "[]" {
				t.Fatalf("GET %s: items %s, want []", target, items)
			}
		})
	}
}
