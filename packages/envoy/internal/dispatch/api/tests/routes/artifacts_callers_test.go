//go:build testhooks

package routes_test

import (
	"cmp"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

type formerArtifactRoute struct{ mount, owner string }

var formerArtifactRoutes = []formerArtifactRoute{
	{"GET /api/v2/issues/{key}/artifacts", "issue"},
	{"GET /api/v2/projects/{key}/artifacts", "project"},
	{"GET /api/v2/agents/{session_id}/artifacts", "agent"},
}

func (former formerArtifactRoute) atTheOneAddress(t *testing.T, send callerSend) callerSend {
	t.Helper()
	target, err := url.Parse(send.target)
	if err != nil {
		t.Fatalf("read the address %q: %v", send.target, err)
	}
	query := target.Query()
	query.Set(former.owner, strings.Split(target.Path, "/")[4])
	send.target = "/api/v2/artifacts?" + query.Encode()
	return send
}

func callerArtifactCases(t *testing.T, requests map[string]callerRequest) map[string]callerRequest {
	t.Helper()
	cases := map[string]callerRequest{
		"GET /api/v2/artifacts (ids)": callerGET(apitest.RowDrive{Target: "/api/v2/listed-artifacts?ids=$notes"}),
	}
	for name, from := range map[string]string{
		"GET /api/v2/artifacts (issue)":   "GET /api/v2/issues/{key}/artifacts",
		"GET /api/v2/artifacts (project)": "GET /api/v2/projects/{key}/artifacts",
		"GET /api/v2/artifacts (agent)":   "GET /api/v2/agents/{session_id}/artifacts",
	} {
		former, held := requests[from]
		if !held {
			t.Fatalf("callerRequests holds no request for %s", from)
		}
		cases[name] = func(t *testing.T, w *callerWorld, mount callerMount) func(t *testing.T) callerBuilt {
			build := former(t, w, mount)
			return func(t *testing.T) callerBuilt {
				built := build(t)
				path, search, asked := strings.Cut(built.send.target, "?")
				built.send.target = path[:strings.LastIndex(path, "/")+1] + "listed-artifacts"
				if asked {
					built.send.target += "?" + search
				}
				return built
			}
		}
	}
	return cases
}

func mountsInTheTable(mounts ...string) map[string]callerMount {
	found := map[string]callerMount{}
	for _, route := range apptest.ReadOnlyTable() {
		if mount := (callerMount{method: route.Method, pattern: route.Pattern, route: route}); slices.Contains(mounts, mount.Name()) {
			found[mount.Name()] = mount
		}
	}
	return found
}

// Each kind of caller is answered at /api/v2/artifacts, in a public project and in a private one, as
// the table of callers records for the address that the case takes the place of. One answer differs: a
// conversation is read at a past time here, so a token that carries one is told which form of the list
// has no past, and not that the address has none.
func TestEveryCallerIsAnsweredAtTheOneAddressOfArtifactsAsAtTheOldOnes(t *testing.T) {
	if *captureCallerAnswers {
		t.Skip("a capture is the walk of the test that captures")
	}
	service, iap := apitest.NewServiceTokenIssuer(t), newCallerIAP(t)
	run := &callerRun{switched: true, want: readCallerAnswers(t).byRow(t), held: map[callerRow]bool{},
		failures: map[string][]string{}, counts: map[string]map[string]int{}, reached: map[callerReach]bool{}}
	differs := 0
	for row, answer := range run.want {
		if row.method == http.MethodGet && strings.HasSuffix(row.pattern, "/api/v2/agents/{session_id}/artifacts") && row.caller == "read-only-cut" {
			answer.Status, answer.Code = http.StatusBadRequest, "AS_OF_NOT_SERVED"
			run.want[row] = answer
			differs++
		}
	}
	if differs == 0 {
		t.Error("the table records no answer to a token with a past time at a conversation's list")
	}
	var names []string
	for _, former := range formerArtifactRoutes {
		names = append(names, former.mount)
	}
	mounts := mountsInTheTable(names...)
	servers := []callerServer{{}, {public: true}}
	for _, server := range servers {
		t.Run(cmp.Or(server.projectsSetting(), "private"), func(t *testing.T) {
			reads := newCallerReads(t, server, service, iap, callerQuiet)
			for _, former := range formerArtifactRoutes {
				mount, mounted := mounts[former.mount]
				if !mounted {
					t.Fatalf("the server mounts no %s", former.mount)
				}
				build := callerGET(testserver.ReadRowDrives[former.mount])(t, reads, mount)
				run.Answers(t, reads, mount, func(t *testing.T) callerBuilt {
					built := build(t)
					built.send = former.atTheOneAddress(t, built.send)
					return built
				})
			}
		})
	}
	if held, all := len(run.held), len(servers)*len(formerArtifactRoutes)*20; held < all {
		t.Errorf("%d answers of callers were held to the table, want at least %d", held, all)
	}
	for _, pass := range slices.Sorted(maps.Keys(run.failures)) {
		for _, failure := range slices.Sorted(slices.Values(run.failures[pass])) {
			t.Errorf("%s: %s", pass, failure)
		}
	}
}
