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
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
)

type formerArtifactRoute struct{ mount, owner string }

var formerArtifactRoutes = []formerArtifactRoute{
	{"GET /api/v2/issues/{key}/artifacts", "issue"},
	{"GET /api/v2/projects/{key}/artifacts", "project"},
	{"GET /api/v2/agents/{session_id}/artifacts", "agent"},
	{"POST /api/v2/issues/{key}/artifacts", "issue"},
	{"POST /api/v2/projects/{key}/artifacts", "project"},
	{"POST /api/v2/agents/{session_id}/artifacts", "agent"},
}

func (former formerArtifactRoute) atTheOneAddress(t *testing.T, send callerfixture.CallerSend) callerfixture.CallerSend {
	t.Helper()
	target, err := url.Parse(send.Target)
	if err != nil {
		t.Fatalf("read the address %q: %v", send.Target, err)
	}
	query := target.Query()
	query.Set(former.owner, strings.Split(target.Path, "/")[4])
	send.Target = "/api/v2/artifacts?" + query.Encode()
	return send
}

// Each kind of caller is answered at /api/v2/artifacts, in a public project and in a private one, as
// the table of callers records for the address that the case takes the place of.
func TestEveryCallerIsAnsweredAtTheOneAddressOfArtifactsAsAtTheOldOnes(t *testing.T) {
	if *captureCallerAnswers {
		t.Skip("a capture is the walk of the test that captures")
	}
	listed, requests, recorded := sharedCallerParts(t)
	service, iap := apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t)
	run := &callerRun{switched: true, want: map[callerRow]callerAnswer{}, held: map[callerRow]bool{},
		failures: map[string][]string{}, counts: map[string]map[string]int{}, reached: map[callerReach]bool{}}
	for _, server := range []callerfixture.CallerServer{{}, {Public: true}} {
		t.Run(cmp.Or(callerServerProjectsSetting(server), "private"), func(t *testing.T) {
			reads := callerfixture.NewCallerReads(t, server, service, iap, callerfixture.CallerQuiet)
			writes := callerfixture.NewCallerWrites(t, server, service, iap, callerfixture.CallerQuiet)
			for _, former := range formerArtifactRoutes {
				at := slices.IndexFunc(listed, func(mount callerfixture.CallerMount) bool { return mount.Name() == former.mount })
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
				world := writes
				if mount.Method == http.MethodGet {
					world = reads
				}
				build := requests[former.mount](t, world, mount)
				run.Answers(t, world, mount, func(t *testing.T) callerfixture.CallerBuilt {
					built := build(t)
					built.Send = former.atTheOneAddress(t, built.Send)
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
