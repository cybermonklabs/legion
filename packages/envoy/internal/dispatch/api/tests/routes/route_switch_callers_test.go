//go:build testhooks

package routes_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/checks"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type switchedQuery struct {
	DryRun bool `query:"dry_run"`
}

type switchedCheckResult struct {
	Kind  string `json:"kind" enum:"check"`
	Issue string `json:"issue"`
	checkkit.CheckResultInput
}

type switchedCarry struct {
	Kind  string `json:"kind" enum:"carry"`
	Issue string `json:"issue"`
	checkkit.CarryCheckResultInput
}

type switchedSpecResult struct {
	Kind    string `json:"kind" enum:"spec_check"`
	Project string `json:"project"`
	checks.SpecCheckResultInputForTest
}

type switchedResult struct {
	kind, owner, entry string
	dryRun             bool
}

var switchedResults = []switchedResult{
	{kind: "check", owner: "issue", entry: "/issues/{key}/results"},
	{kind: "carry", owner: "issue", entry: "/issues/{key}/result-carries"},
	{kind: "spec_check", owner: "project", entry: "/projects/{key}/spec-check-results"},
	{kind: "check", owner: "issue", entry: "/issues/{key}/results/dry-run", dryRun: true},
	{kind: "carry", owner: "issue", entry: "/issues/{key}/result-carries/dry-run", dryRun: true},
}

func switchedResultsRow(t *testing.T, served *api.ServerForTest) core.RouteRowForTest {
	t.Helper()
	return resultsRowOf(served.Server, func(pattern string) core.RouteRowForTest {
		return testserver.ServedRow(t, served, http.MethodPost, pattern)
	})
}

// resultsRowOf is the route of the writes of results. The entry of each case is the row that entry finds, but
// for the write that is an operation: package checks makes a row of that one.
func resultsRowOf(s *core.Server, entry func(pattern string) core.RouteRowForTest) core.RouteRowForTest {
	row := core.RouteRowForTest{
		Method: http.MethodPost, Pattern: "/results", Versions: routing.OnlyV2,
		Description: "Record one result of one check.",
		Resource:    "results", Kind: routing.KindCollection, Key: "{id}",
		By: core.CaseChoice{Value: "kind"}, Cases: core.Cases{}, DryRun: core.Cases{},
		Query: switchedQuery{},
		Body: routing.RequestBody{Kind: routing.BodyKindUnion, Arms: map[string]reflect.Type{
			"check": reflect.TypeFor[switchedCheckResult](), "carry": reflect.TypeFor[switchedCarry](), "spec_check": reflect.TypeFor[switchedSpecResult](),
		}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: model.SpecCheckResult{}},
	}
	specCheck := checks.SpecCheckResultRowForTest(s)
	for _, result := range switchedResults {
		written := specCheck
		if result.entry != specCheck.Pattern {
			written = entry(result.entry)
		}
		stated := core.Case{Entry: written, Path: map[string]string{"key": result.owner}}
		if result.dryRun {
			row.DryRun[result.kind] = stated
		} else {
			row.Cases[result.kind] = stated
		}
	}
	return row
}

func (result switchedResult) mount() string { return "POST /api/v2" + result.entry }

func (result switchedResult) atTheSwitch(t *testing.T, send callerfixture.CallerSend) callerfixture.CallerSend {
	t.Helper()
	encoded := send.Raw
	if encoded == nil {
		var err error
		if encoded, err = json.Marshal(send.Body); err != nil {
			t.Fatalf("encode the body of %s: %v", result.mount(), err)
		}
	}
	var body map[string]any
	if err := json.Unmarshal(encoded, &body); err != nil {
		t.Fatalf("read the body of %s: %v", result.mount(), err)
	}
	body["kind"], body[result.owner] = result.kind, strings.Split(send.Target, "/")[4]
	send.Raw, send.Body, send.Target = nil, body, "/api/v2/results"
	if result.dryRun {
		send.Target += "?dry_run=true"
	}
	return send
}

// Each kind of caller gets at the one address, for each case and for its dry run, the answer that
// the table of callers holds for the route of that case, and is observed as there. So no case has
// the rule of another.
func TestEveryCallerIsAnsweredAtASwitchAsAtTheRouteOfTheCase(t *testing.T) {
	if *captureCallerAnswers {
		t.Skip("a capture is the walk of the test that captures")
	}
	mounts, requests, want := sharedCallerParts(t)
	service, iap := apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t)
	run := &callerRun{switched: true, want: want, held: map[callerRow]bool{},
		failures: map[string][]string{}, counts: map[string]map[string]int{}, reached: map[callerReach]bool{}}
	for _, result := range switchedResults {
		t.Run(result.mount(), func(t *testing.T) {
			at := slices.IndexFunc(mounts, func(mount callerfixture.CallerMount) bool { return mount.Name() == result.mount() })
			if at < 0 {
				t.Fatalf("the server mounts no %s", result.mount())
			}
			world := callerfixture.NewCallerWrites(t, callerfixture.CallerServer{}, service, iap, callerfixture.CallerQuiet)
			world.Handler = testserver.BesideRows(world.Served, world.Handler, switchedResultsRow(t, world.Served))
			build := requests[result.mount()](t, world, mounts[at])
			run.Answers(t, world, mounts[at], func(t *testing.T) callerfixture.CallerBuilt {
				built := build(t)
				built.Send = result.atTheSwitch(t, built.Send)
				return built
			})
		})
	}
	for row, answer := range want {
		atACase := slices.ContainsFunc(switchedResults, func(result switchedResult) bool { return result.mount() == row.method+" "+row.pattern })
		if atACase && row.hooks == callerfixture.CallerSetting(false) && row.issueCreateScope == "" && row.projects == "" && !run.held[row] {
			t.Errorf("%s: the table holds %s, and the switch was not asked", answer.where(), answer.Reply())
		}
	}
	for _, pass := range slices.Sorted(maps.Keys(run.failures)) {
		for _, failure := range slices.Sorted(slices.Values(run.failures[pass])) {
			t.Errorf("%s: %s", pass, failure)
		}
	}
}
