//go:build testhooks

package requests_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchops/deployment"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

	const target = "/api/v2/server-processes"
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
		t.Run("v2"+row.query, func(t *testing.T) {
			target := "/api/v2/server-processes" + row.query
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

func TestServerProcessesWithNothingLiveRequiresACredential(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	const target = "/api/v2/server-processes"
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
}

// The program's list answers each live process once over the pages that next names, the earliest started
// first and equal times by id, with the entry of the dashboard build that the process serves. Two builds
// are both there while both run, and a process leaves with its heartbeat.
func TestTheInternalListOfServerProcessesNamesTheBuildOfEachLiveProcess(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	apitest.PublishBuild(t, database, "build-a", "/assets/index-a.js")
	apitest.PublishBuild(t, database, "build-b", "/assets/index-b.js")
	apitest.PublishBuild(t, database, "build-old", "/assets/index-old.js")
	apitest.PublishBuild(t, database, "build-no-entry", "")
	entries := map[string]string{"build-a": "/assets/index-a.js", "build-b": "/assets/index-b.js", "build-no-entry": "", "build-never-published": "", "": ""}
	want := map[string]string{}
	register := func(build string) string {
		id := apitest.RegisterProcess(t, database, build, 0)
		want[id] = entries[build]
		return id
	}
	later := register("build-b")
	for _, build := range []string{"build-a", "build-a", "build-no-entry", "build-never-published", ""} {
		register(build)
	}
	apitest.RegisterProcess(t, database, "build-old", processes.LiveWindow.Seconds()+60)
	if _, err := database.Pool.Exec(t.Context(), `
		update server_processes set started_at = date_trunc('hour', now()) + case when instance = $1::uuid then interval '1 second' else interval '0' end`, later); err != nil {
		t.Fatal(err)
	}

	read := func(t *testing.T, limit string) []deployment.RunningProcess {
		t.Helper()
		target, got := "/api/internal/server-processes", []deployment.RunningProcess{}
		if limit != "" {
			target += "?limit=" + limit
		}
		for pages := 0; target != ""; {
			if pages++; pages > len(want)+1 {
				t.Fatalf("limit %q: %d pages and a next, want the end: %v", limit, pages, got)
			}
			response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("limit %q: GET %s answered %d %s", limit, target, response.Code, response.Body)
			}
			page := apitest.DecodeBody[dispatchwire.List[deployment.RunningProcess]](t, response)
			if page.Total != len(want) {
				t.Errorf("limit %q, page %d: total %d, want the %d live processes", limit, pages, page.Total, len(want))
			}
			got, target = append(got, page.Items...), ""
			if page.Next != nil {
				target = *page.Next
			}
		}
		return got
	}
	for _, limit := range []string{"", "1", "2", "5", "200"} {
		got := read(t, limit)
		ids := make([]string, len(got))
		for index, process := range got {
			ids[index] = process.ID
			if entry, live := want[process.ID]; !live || entry != process.DashboardEntry {
				t.Errorf("limit %q: %+v, want a live process with the entry %q", limit, process, entry)
			}
		}
		if len(ids) != len(want) || ids[len(ids)-1] != later || !slices.IsSorted(ids[:len(ids)-1]) {
			t.Errorf("limit %q: the processes %v, want each of %d once, the equal times by id and %s last", limit, ids, len(want), later)
		}
	}

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/internal/server-processes?limit=201", nil, "alice")
	if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != apicode.InvalidInput.Name() {
		t.Errorf("limit=201 answered %d %s, want 400 %s", response.Code, response.Body, apicode.InvalidInput.Name())
	}

	if _, err := database.Pool.Exec(t.Context(), `
		update server_processes set heartbeat_at = now() - make_interval(secs => $2) where instance = $1::uuid`, later, processes.LiveWindow.Seconds()+1); err != nil {
		t.Fatal(err)
	}
	delete(want, later)
	for _, process := range read(t, "") {
		if process.ID == later || process.DashboardEntry == "/assets/index-b.js" {
			t.Errorf("%+v is still on the list, and its heartbeat is over", process)
		}
	}
}
