//go:build testhooks

package routes_test

import (
	"cmp"
	"maps"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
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

// Each kind of caller is answered at /api/v2/artifacts, in a public project and in a private one, as
// the table of callers records for the address that the case takes the place of.
func TestEveryCallerIsAnsweredAtTheOneAddressOfArtifactsAsAtTheOldOnes(t *testing.T) {
	if *captureCallerAnswers {
		t.Skip("a capture is the walk of the test that captures")
	}
	listed, requests, recorded := sharedCallerParts(t)
	service, iap := apitest.NewServiceTokenIssuer(t), newCallerIAP(t)
	run := &callerRun{switched: true, want: map[callerRow]callerAnswer{}, held: map[callerRow]bool{},
		failures: map[string][]string{}, counts: map[string]map[string]int{}, reached: map[callerReach]bool{}}
	for _, server := range []callerServer{{}, {public: true}} {
		t.Run(cmp.Or(server.projectsSetting(), "private"), func(t *testing.T) {
			reads := newCallerReads(t, server, service, iap, callerQuiet)
			for _, former := range formerArtifactRoutes {
				at := slices.IndexFunc(listed, func(mount callerMount) bool { return mount.Name() == former.mount })
				if at < 0 {
					t.Fatalf("the server mounts no %s", former.mount)
				}
				mount, rows := listed[at], 0
				for row, want := range recorded {
					if want.mounted() == (callerMounted{server, former.mount}) {
						run.want[row] = want
						rows++
					}
				}
				if rows == 0 {
					t.Errorf("the table records no answer of %s", former.mount)
				}
				build := requests[former.mount](t, reads, mount)
				run.Answers(t, reads, mount, func(t *testing.T) callerBuilt {
					built := build(t)
					built.send = former.atTheOneAddress(t, built.send)
					return built
				})
			}
		})
	}
	for row, want := range run.want {
		if !run.held[row] {
			t.Errorf("no caller was held to the table's answer %s", want.where())
		}
	}
	for _, pass := range slices.Sorted(maps.Keys(run.failures)) {
		for _, failure := range slices.Sorted(slices.Values(run.failures[pass])) {
			t.Errorf("%s: %s", pass, failure)
		}
	}
}
