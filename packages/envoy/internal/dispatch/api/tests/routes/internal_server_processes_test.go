//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
)

type pagedServerProcess struct {
	ID     string `json:"id"`
	Commit string `json:"commit"`
	Entry  string `json:"entry"`
}

func TestTheInternalServerProcessesNameTheBuildOfEachPage(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	const served, next, gone = "/assets/index-served00.js", "/assets/index-next0000.js", "/assets/index-gone0000.js"
	apitest.PublishBuild(t, database, "served", served)
	apitest.PublishBuild(t, database, "next", next)
	apitest.PublishBuild(t, database, "gone", gone)
	apitest.PublishBuild(t, database, "no-page", "")
	register := func(build, commit string, startedAgo, heartbeat time.Duration) string {
		id := registerServerProcess(t, database, commit, startedAgo, heartbeat)
		apitest.SeedExec(t, database, "the page build of "+id, `update server_processes set dashboard_build = $2 where instance = $1::uuid`, id, build)
		return id
	}
	register("gone", "expired", 9*time.Minute, -processes.LiveWindow-time.Minute)
	want := []pagedServerProcess{
		{register("served", "one", 6*time.Minute, apitest.PastTheRun), "one", served},
		{register("next", "two", 5*time.Minute, apitest.PastTheRun), "two", next},
		{register("served", "one", 4*time.Minute, apitest.PastTheRun), "one", served},
		{register("no-page", "two", 3*time.Minute, apitest.PastTheRun), "two", ""},
		{register("never-published", "two", 2*time.Minute, apitest.PastTheRun), "two", ""},
		{register("", "", time.Minute, apitest.PastTheRun), "", ""},
	}
	ask := func(path string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	}
	response := ask("/api/internal/server-processes")
	if response.Code != http.StatusOK {
		t.Fatalf("the server processes answered %d %s", response.Code, response.Body.String())
	}
	page := apitest.DecodeStrict[core.PageForTest[pagedServerProcess]](t, response)
	if !slices.Equal(page.Items, want) {
		t.Errorf("the server processes are %+v, want %+v", page.Items, want)
	}

	public := apitest.DecodeBody[core.PageForTest[platform.ServerProcessForTest]](t, ask("/api/v2/server-processes"))
	if len(public.Items) != len(page.Items) || public.Total != page.Total || public.Limit != page.Limit || public.Offset != page.Offset {
		t.Fatalf("the public list is %+v, want the same servers as %+v", public, page)
	}
	for at, process := range public.Items {
		if process.ID != page.Items[at].ID || process.Commit != page.Items[at].Commit {
			t.Errorf("server %d is %+v, want %+v of the public list", at, page.Items[at], process)
		}
	}
	entries := []string{}
	for _, process := range page.Items {
		if process.Entry != "" && !slices.Contains(entries, process.Entry) {
			entries = append(entries, process.Entry)
		}
	}
	slices.Sort(entries)
	builds := []string{}
	for _, build := range apitest.DecodeBody[core.PageForTest[struct{ Entry string }]](t, ask("/api/v2/dashboard-builds")).Items {
		builds = append(builds, build.Entry)
	}
	if !slices.Equal(entries, builds) {
		t.Errorf("the servers serve the pages %v, want the builds of the public list: %v", entries, builds)
	}

	bounded := apitest.DecodeBody[core.PageForTest[pagedServerProcess]](t, ask("/api/internal/server-processes?limit=2&offset=1"))
	if !slices.Equal(bounded.Items, want[1:3]) || bounded.Total != len(want) || bounded.Limit != 2 || bounded.Offset != 1 {
		t.Errorf("limit 2 after 1 gives %+v, want %+v", bounded, want[1:3])
	}
}

func TestTheInternalServerProcessesAnswerWhoeverThePublicListsAnswer(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	rig.Broker.Says("daemon", testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.BrokerTestProject))
	rig.Broker.Says("another-daemon", testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.PrivateTestProject))
	rig.Broker.Says("read-only", apitest.ReadOnlyToken(rig.Caller.Jkt))
	rig.Broker.Says("no-person", apitest.ServiceOnlyToken(rig.Caller.Jkt))
	rig.MakePrivate(t)
	const restricted = "restricted@other.example"
	testserver.SeedMember(t, rig.Database, rig.Deps, restricted, string(model.MemberRestricted), "")
	apitest.PublishBuild(t, rig.Database, "served", "/assets/index-served00.js")
	apitest.RegisterProcess(t, rig.Database, "served", 0)
	asPerson := func(login string) func(string) *httptest.ResponseRecorder {
		return func(path string) *httptest.ResponseRecorder {
			request := apitest.BrokerRequest(t, http.MethodGet, path, nil, "", "")
			if login != "" {
				request = apitest.WithPerson(request, login)
			}
			return rig.Serve(request)
		}
	}
	withToken := func(token string) func(string) *httptest.ResponseRecorder {
		return func(path string) *httptest.ResponseRecorder { return rig.Send(t, token, http.MethodGet, path, nil) }
	}
	for name, sent := range map[string]struct {
		ask    func(string) *httptest.ResponseRecorder
		status int
		code   string
	}{
		"a daemon":                 {withToken("daemon"), http.StatusOK, ""},
		"another project's daemon": {withToken("another-daemon"), http.StatusOK, ""},
		"a read-only token":        {withToken("read-only"), http.StatusOK, ""},
		"a service with no person": {withToken("no-person"), http.StatusOK, ""},
		"a person":                 {asPerson(apitest.BrokerTestPerson), http.StatusOK, ""},
		"a restricted member":      {asPerson(restricted), http.StatusOK, ""},
		"nobody":                   {asPerson(""), http.StatusUnauthorized, apicode.NoIdentity.Name()},
	} {
		internal := sent.ask("/api/internal/server-processes")
		if internal.Code != sent.status || (sent.code != "" && apitest.GateRefusalOf(internal).Code != sent.code) {
			t.Errorf("%s: the server processes answered %d %s, want %d %s", name, internal.Code, internal.Body.String(), sent.status, sent.code)
		}
		for _, path := range []string{"/api/v2/server-processes", "/api/v2/dashboard-builds"} {
			public := sent.ask(path)
			if public.Code != internal.Code || (internal.Code != http.StatusOK && public.Body.String() != internal.Body.String()) {
				t.Errorf("%s: %s answered %d %s, and the internal address %d %s", name, path, public.Code, public.Body.String(), internal.Code, internal.Body.String())
			}
		}
	}
	if refused := asPerson(apitest.BrokerTestPerson)("/api/internal/server-processes?serving=true"); refused.Code != http.StatusBadRequest ||
		apitest.GateRefusalOf(refused).Code != apicode.QueryKeyUnknown.Name() {
		t.Errorf("an unknown key answered %d %s, want %s", refused.Code, refused.Body.String(), apicode.QueryKeyUnknown.Name())
	}
}
