//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/platform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/processes"
)

func getDashboardBuildsAs(t *testing.T, handler http.Handler, credential string) (int, platform.DashboardBuildsForTest, string) {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/dashboard/builds", nil)
	switch credential {
	case "cookie":
		request.Header.Set("X-Dispatch-User", "alice")
	case "bearer":
		request.Header.Set("Authorization", "Bearer agent-token")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	var body platform.DashboardBuildsForTest
	var raw struct {
		Live json.RawMessage `json:"live"`
	}
	if response.Code == http.StatusOK {
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode %s: %v", response.Body.String(), err)
		}
		if err := json.Unmarshal(response.Body.Bytes(), &raw); err != nil {
			t.Fatalf("decode %s: %v", response.Body.String(), err)
		}
	}
	return response.Code, body, string(raw.Live)
}

func TestDashboardBuildsNamesTheEntryChunksOfTheLiveProcesses(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{DashboardEntry: "/assets/index-a.js"})
	apitest.PublishBuild(t, database, "build-a", "/assets/index-a.js")
	apitest.PublishBuild(t, database, "build-b", "/assets/index-b.js")
	apitest.PublishBuild(t, database, "build-old", "/assets/index-old.js")
	apitest.PublishBuild(t, database, "build-no-entry", "")
	b := apitest.RegisterProcess(t, database, "build-b", 0)
	apitest.RegisterProcess(t, database, "build-a", 0)
	apitest.RegisterProcess(t, database, "build-a", 1)
	apitest.RegisterProcess(t, database, "build-old", processes.LiveWindow.Seconds()+60)
	apitest.RegisterProcess(t, database, "build-never-published", 0)
	apitest.RegisterProcess(t, database, "build-no-entry", 0)
	apitest.RegisterProcess(t, database, "", 0)

	for _, credential := range []string{"cookie", "bearer"} {
		code, body, _ := getDashboardBuildsAs(t, handler, credential)
		if want := []string{"/assets/index-a.js", "/assets/index-b.js"}; code != http.StatusOK || body.Serving != "/assets/index-a.js" || !slices.Equal(body.Live, want) {
			t.Fatalf("as %s: %d %+v, want 200 serving /assets/index-a.js and live %q", credential, code, body, want)
		}
	}

	if _, err := database.Pool.Exec(context.Background(), `
		update server_processes set heartbeat_at = now() - make_interval(secs => $2) where instance = $1::uuid`,
		b, processes.LiveWindow.Seconds()+1); err != nil {
		t.Fatal(err)
	}
	if code, body, _ := getDashboardBuildsAs(t, handler, "cookie"); code != http.StatusOK || !slices.Equal(body.Live, []string{"/assets/index-a.js"}) {
		t.Fatalf("after B aged out: %d %+v, want live [/assets/index-a.js]", code, body)
	}
}

func TestDashboardBuildsWithNothingLive(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.PublishBuild(t, database, "build-a", "/assets/index-a.js")
	if code, body, live := getDashboardBuildsAs(t, handler, "cookie"); code != http.StatusOK || body.Serving != "" || live != "[]" {
		t.Fatalf("nothing live: %d %+v (live %s), want 200 with serving \"\" and live []", code, body, live)
	}
	if code, _, _ := getDashboardBuildsAs(t, handler, "anonymous"); code != http.StatusUnauthorized {
		t.Fatalf("anonymous: %d, want 401", code)
	}
}
