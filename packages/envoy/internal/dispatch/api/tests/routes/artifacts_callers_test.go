//go:build testhooks

package routes_test

import (
	"cmp"
	"encoding/json"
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
	{"POST /api/v2/issues/{key}/artifacts", "issue"},
	{"POST /api/v2/projects/{key}/artifacts", "project"},
	{"POST /api/v2/agents/{session_id}/artifacts", "agent"},
	{"POST /api/v2/markdown-round-trips", ""},
	{"POST /api/v2/markdown-file-round-trips", ""},
}

func (former formerArtifactRoute) request(t *testing.T, steps map[string]testserver.TourStep) callerRequest {
	t.Helper()
	if drive, read := testserver.ReadRowDrives[former.mount]; read {
		return callerGET(drive)
	}
	step, toured := steps[former.mount]
	if !toured {
		t.Fatalf("the tour of /api/v2 takes no step at %s", former.mount)
	}
	return callerTourWrite(step, former.mount)
}

func (former formerArtifactRoute) atTheOneAddress(t *testing.T, send callerSend) callerSend {
	t.Helper()
	target, err := url.Parse(send.target)
	if err != nil {
		t.Fatalf("read the address %q: %v", send.target, err)
	}
	query := target.Query()
	if former.owner == "" {
		query.Set("dry_run", "true")
		send = dryRunOf(t, send)
	} else {
		query.Set(former.owner, strings.Split(target.Path, "/")[4])
	}
	send.target = "/api/v2/artifacts?" + query.Encode()
	return send
}

func dryRunOf(t *testing.T, send callerSend) callerSend {
	t.Helper()
	encoded, err := json.Marshal(send.body)
	if err != nil {
		t.Fatalf("encode the body of %s: %v", send.target, err)
	}
	var text struct {
		Markdown *string
		File     []byte
	}
	if err := json.Unmarshal(encoded, &text); err != nil {
		t.Fatalf("read the body of %s: %v", send.target, err)
	}
	if text.Markdown != nil {
		send.body = map[string]any{"content": *text.Markdown}
		return send
	}
	body, contentType, err := apitest.MultipartUpload(map[string]string{}, "notes.md", "text/markdown", text.File)
	if err != nil {
		t.Fatal(err)
	}
	send.body, send.raw, send.contentType = nil, body.Bytes(), contentType
	return send
}

func callerArtifactCases(t *testing.T, requests map[string]callerRequest) map[string]callerRequest {
	t.Helper()
	cases := map[string]callerRequest{
		"GET /api/v2/artifacts (ids)": callerGET(apitest.RowDrive{Target: "/api/v2/listed-artifacts?ids=$notes"}),
	}
	for name, at := range map[string]struct{ former, resource string }{
		"GET /api/v2/artifacts (issue)":             {"GET /api/v2/issues/{key}/artifacts", "listed-artifacts"},
		"GET /api/v2/artifacts (project)":           {"GET /api/v2/projects/{key}/artifacts", "listed-artifacts"},
		"GET /api/v2/artifacts (agent)":             {"GET /api/v2/agents/{session_id}/artifacts", "listed-artifacts"},
		"POST /api/v2/artifacts (issue)":            {"POST /api/v2/issues/{key}/artifacts", "artifacts"},
		"POST /api/v2/artifacts (project)":          {"POST /api/v2/projects/{key}/artifacts", "artifacts"},
		"POST /api/v2/artifacts (agent)":            {"POST /api/v2/agents/{session_id}/artifacts", "uploaded-artifacts"},
		"POST /api/v2/artifacts (issue, dry run)":   {"POST /api/v2/issues/{key}/artifacts", "artifact-dry-runs"},
		"POST /api/v2/artifacts (project, dry run)": {"POST /api/v2/projects/{key}/artifacts", "artifact-dry-runs"},
		"POST /api/v2/artifacts (agent, dry run)":   {"POST /api/v2/agents/{session_id}/artifacts", "artifact-dry-runs"},
		"POST /api/v2/artifacts (none, dry run)":    {"POST /api/v2/markdown-round-trips", "artifact-dry-runs"},
	} {
		former, held := requests[at.former]
		if !held {
			t.Fatalf("callerRequests holds no request for %s", at.former)
		}
		cases[name] = func(t *testing.T, w *callerWorld, mount callerMount) func(t *testing.T) callerBuilt {
			build := former(t, w, mount)
			return func(t *testing.T) callerBuilt {
				built := build(t)
				if mount.at.entry.DryRun && mount.at.entry.Name == "none" {
					built.send = dryRunOf(t, built.send)
				}
				path, search, asked := strings.Cut(built.send.target, "?")
				built.send.target = path[:strings.LastIndex(path, "/")+1] + at.resource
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
	service, iap, steps := apitest.NewServiceTokenIssuer(t), newCallerIAP(t), callerTourWrites(testserver.TourSteps())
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
			writes := newCallerWrites(t, server, service, iap, callerQuiet)
			for _, former := range formerArtifactRoutes {
				mount, mounted := mounts[former.mount]
				if !mounted {
					t.Fatalf("the server mounts no %s", former.mount)
				}
				world := writes
				if mount.method == http.MethodGet {
					world = reads
				}
				build := former.request(t, steps)(t, world, mount)
				run.Answers(t, world, mount, func(t *testing.T) callerBuilt {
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
