//go:build testhooks

package routes_test

import (
	"bytes"
	"cmp"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The server of another sign-in builds each route again. A mount keeps there what it was dealt, so the
// callers of that sign-in too are judged on a malformed request to a route that every caller is sent.
func TestAMountKeepsWhatItWasDealtOnAnotherServer(t *testing.T) {
	t.Parallel()
	table, whole := apptest.ReadOnlyTable(), 0
	for _, mount := range append(deployedCallerMounts(callerfixture.CallerMounts(t)), callerHoldMounts(t, &core.Server{})...) {
		if mount.Socket {
			continue
		}
		routes := table
		if mount.At != nil {
			routes = []core.ApiRouteForTest{mount.At.Route}
		}
		served, ok := mount.ServedBy(routes)
		if !ok || served.Name() != mount.Name() || served.Whole != mount.Whole || served.Hook != mount.Hook || (served.At == nil) != (mount.At == nil) {
			t.Errorf("%s, sent every caller %v, is found %v on another server as %s, sent every caller %v", mount.Name(), mount.Whole, ok, served.Name(), served.Whole)
		}
		if mount.Whole && mount.At == nil {
			whole++
		}
	}
	if whole == 0 {
		t.Fatal("no route without cases is sent every caller")
	}
}

// A mount is probed under the caller rule that it holds, an operation's too, and the world of another
// sign-in takes the mount's hooks from its own server, not from the one that it was made of.
func TestAProbeKeepsTheRuleAndTheServerOfItsMount(t *testing.T) {
	if *captureCallerAnswers {
		t.Skip("a capture is the walk of the test that captures")
	}
	t.Parallel()
	listed, requests, _ := sharedCallerParts(t)
	world := callerfixture.NewCallerWrites(t, callerfixture.CallerServer{}, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), callerfixture.CallerQuiet)
	mountOf := func(name string) callerfixture.CallerMount {
		return listed[slices.IndexFunc(listed, func(mount callerfixture.CallerMount) bool { return mount.Name() == name })]
	}
	callerOf := func(id string) callerfixture.CapturedCaller {
		callers := callerfixture.CapturedCallers()
		return callers[slices.IndexFunc(callers, func(kind callerfixture.CapturedCaller) bool { return kind.Id == id })]
	}
	const admitted = "its handler's"
	for _, name := range []string{"GET /api/v1/priorities", "GET /api/v2/priorities"} {
		mount := mountOf(name)
		built := callerfixture.CallerBuilt{Send: callerfixture.CallerSend{Method: mount.Method, Target: mount.Pattern}}
		if answer := callerAnswersUnder(t, world, mount, callerMountRule(mount), callerOf("shared"), built); answer != admitted {
			t.Errorf("%s answers the shared token under its own rule with %s, want %s", name, answer, admitted)
		}
		if answer := callerAnswersUnder(t, world, mount, routing.Caller{Kind: routing.CallerAdmin}, callerOf("shared"), built); answer == admitted {
			t.Errorf("%s answers the shared token under the rule of an admin with %s, want a refusal", name, answer)
		}
	}

	review := mountOf("PUT /api/v2/going-runs/{id}/plan-review")
	built := requests[review.Name()](t, world, review)(t)
	deps := api.ServerDepsForTest(world.Served)
	own := deps.Store
	deps.Store = storetest.Open(t)
	answer := callerAnswersUnder(t, world, review, callerMountRule(review), callerOf("iap"), built)
	deps.Store = own
	if answer != admitted {
		t.Errorf("%s answers the owner of the run on the server of another sign-in with %s, want %s: its key check read the store of the first server", review.Name(), answer, admitted)
	}
}

// A tour step writes to an address and names no case, so a case is sent the write of its entry.
func TestACaseOfAWriteIsSentTheWriteOfItsEntry(t *testing.T) {
	t.Parallel()
	written := testserver.RegisteredRow(&core.Server{}, http.MethodPost, "/issues/{key}/handoffs")
	row := core.RouteRowForTest{
		Method: http.MethodPost, Pattern: "/made-up-handoffs", Versions: written.Versions, Body: written.Body,
		Shape: written.Shape, Refusals: written.Refusals,
		Cases: core.Cases{"issue": {Entry: written, Path: map[string]string{"key": "issue"}}},
	}
	cases := callerfixture.CallerMountsOf(requestkit.MountRowForTest(row)[0])
	requests := callerfixture.CallerRequests(t, append(callerfixture.CallerMounts(t), cases...))
	if len(cases) != 1 || requests["POST /api/v2/made-up-handoffs (issue)"] == nil {
		t.Errorf("the mounts %v of a write with one case have no request", cases)
	}
}

// A request that stands under the name of an entry is the one of its case, also where no address serves
// that entry. A name that neither a mount nor an entry has is a stray.
func TestARequestUnderTheNameOfAnEntryIsNoStray(t *testing.T) {
	t.Parallel()
	request := callerfixture.CallerRequest(func(*testing.T, *callerfixture.CallerWorld, callerfixture.CallerMount) func(*testing.T) callerfixture.CallerBuilt {
		return nil
	})
	requests := map[string]callerfixture.CallerRequest{"DELETE /api/v2/issues/{key}/claim": request, "DELETE /api/v2/issues/{key}/claims": request}
	missing, stray := callerfixture.DealCallerRequests(requests, callerHoldMounts(t, &core.Server{}))
	if requests["DELETE /api/v2/made-up-holds (claim)"] == nil || !slices.Equal(missing, []string{"DELETE /api/v2/made-up-holds (subscription)"}) {
		t.Errorf("the mounts %q have no request, want the case subscription alone: no request stands under its entry's name", missing)
	}
	if !slices.Equal(stray, []string{"DELETE /api/v2/issues/{key}/claims"}) {
		t.Errorf("the strays are %q, want the one name that no entry has", stray)
	}
}

func writesOfADaemon(table []core.ApiRouteForTest) []callerfixture.CallerMount {
	var writes []callerfixture.CallerMount
	for _, route := range table {
		if !testserver.Toured(route) {
			continue
		}
		for _, mount := range callerfixture.CallerMountsOf(route) {
			found := mount.At != nil && slices.Contains(route.By.Finds, mount.At.Entry.Path["key"])
			if testserver.JudgesItsWriterByBody(mount.Route.Caller.Kind) && core.PatternNames(mount.Pattern, "key") && !found {
				writes = append(writes, mount)
			}
		}
	}
	return writes
}

type writeOnNoIssue struct {
	step    string
	tour    *testserver.RouteTour
	route   core.ApiRouteForTest
	request testserver.TourRequest
}

func writesOnNoIssue(t *testing.T, tour *testserver.RouteTour, steps []testserver.TourStep, mount callerfixture.CallerMount) []writeOnNoIssue {
	t.Helper()
	var writes []writeOnNoIssue
	for _, step := range steps {
		route, field, keys := mount.Route, "key", []string(nil)
		if mount.At != nil && step.Route() == mount.At.Route.Method+" "+mount.At.Route.Pattern {
			route, field, keys = mount.At.Route, mount.At.Entry.Path["key"], []string{"NOPE-404"}
		} else if step.Route() == mount.Method+" "+mount.Pattern {
			for _, missing := range step.Missing {
				if missing.Param == "key" {
					keys = append(keys, missing.Value)
				}
			}
		}
		for _, key := range keys {
			tour, request := step.SetupMethod(t, tour)
			if request.As != testserver.TourBearer("agent-token") || !route.Ref.Entry && mount.At != nil && !request.Chooses(t, tour, route, mount.At.Entry) {
				continue
			}
			writes = append(writes, writeOnNoIssue{step.NameMethod(), tour, route, request.With(t, route, field, key)})
		}
	}
	return writes
}

// A daemon's write that is a case of a route is sent a key of no issue by the steps whose words
// choose that case. Where no step does, nothing is sent, and the walk names the case. A choice that
// finds the key itself reads none of the request, so there the walk asks for nothing.
func TestADaemonsWriteThatIsACaseIsSentAKeyOfNoIssue(t *testing.T) {
	t.Parallel()
	entry := func(pattern string, rule routing.CallerKind) core.Case {
		return core.Case{Path: map[string]string{"key": "issue"}, Entry: core.RouteRowForTest{
			Method: http.MethodPost, Pattern: pattern, Versions: core.OnlyV2ForAPI, Caller: routing.Caller{Kind: rule}}}
	}
	table := requestkit.MountRowForTest(core.RouteRowForTest{
		Method: http.MethodPost, Pattern: "/made-up-comments", Versions: core.OnlyV2ForAPI, Shape: core.RouteShape{Status: http.StatusCreated, Response: core.ClaimAnswer{}},
		By: core.CaseChoice{Value: "kind"},
		Cases: core.Cases{
			"note":   entry("/issues/{key}/made-up-comments", routing.CallerSignedIn),
			"notice": entry("/issues/{key}/made-up-notices", routing.CallerLegionDaemon),
		},
	})
	step := func(kind, token string) testserver.TourStep {
		return testserver.TourStep{Method: http.MethodPost, Pattern: "/made-up-comments", Name: kind + " by " + token, Setup: func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
			return testserver.TourRequest{As: testserver.TourBearer(token), Body: map[string]any{"kind": kind, "issue": "TEST-1", "body": "x"}}
		}}
	}
	writes := writesOfADaemon(table)
	if len(writes) != 1 || writes[0].Name() != "POST /api/v2/made-up-comments (notice)" {
		t.Fatalf("the writes of a daemon are %v, want the case notice alone", writes)
	}
	tour := &testserver.RouteTour{}
	steps := []testserver.TourStep{step("note", "agent-token"), step("notice", "agent-token"), step("notice", "daemon-token")}
	sent := writesOnNoIssue(t, tour, steps, writes[0])
	want := map[string]any{"kind": "notice", "issue": "NOPE-404", "body": "x"}
	if len(sent) != 1 || sent[0].step != steps[1].NameMethod() || sent[0].route.Pattern != table[0].Pattern || !reflect.DeepEqual(sent[0].request.Body, want) {
		t.Errorf("the case is sent %+v, want the one step of it by another writer with the body %v", sent, want)
	}
	if sent := writesOnNoIssue(t, tour, steps[:1], writes[0]); len(sent) != 0 {
		t.Errorf("a case that no step sends is sent %+v", sent)
	}
	table[0].By.Finds = []string{"issue"}
	if writes := writesOfADaemon(table); len(writes) != 0 {
		t.Errorf("the writes of a daemon are %v where the choice finds the key, want none", writes)
	}
}

func (recording callerRecording) misplacedCases(mounts []callerfixture.CallerMount) []string {
	file := map[string]string{}
	for _, fragment := range recording {
		for _, mount := range fragment.Mounts {
			file[mount.mounted().mount] = fragment.path
		}
	}
	var misplaced []string
	for _, mount := range mounts {
		if mount.At == nil {
			continue
		}
		entry := callerfixture.CallerMountName(mount.Method, mount.Pattern, "")
		if want, got := file[entry], file[mount.Name()]; want != "" && got != "" && want != got {
			misplaced = append(misplaced, fmt.Sprintf("%s holds %s, and a case belongs to the file of its entry, %s, which is %s", got, mount.Name(), entry, want))
		}
	}
	return misplaced
}

func callerHoldMounts(t *testing.T, s *core.Server) []callerfixture.CallerMount {
	t.Helper()
	return callerfixture.CallerMountsOf(requestkit.MountRowForTest(listedHoldRow(s))[0])
}

// Each case is a mount of its own and is sent every caller, because a caller that the choice lets
// through to the wrong case may be one that no list names.
func TestEachCaseOfARouteIsAMountOfTheCallers(t *testing.T) {
	t.Parallel()
	row := listedHoldRow(&core.Server{})
	tried := row.Cases["claim"]
	tried.Entry.Method, tried.Entry.Pattern = http.MethodPost, "/issues/{key}/claim/dry-run"
	tried.Entry.Caller = core.CallerRule{Kind: routing.CallerPerson}
	row.DryRun = core.Cases{"claim": tried}
	kinds := map[string]routing.CallerKind{}
	for _, mount := range callerfixture.CallerMountsOf(requestkit.MountRowForTest(row)[0]) {
		kinds[mount.Name()] = callerMountRule(mount).Kind
	}
	if want := map[string]routing.CallerKind{
		"DELETE /api/v2/made-up-holds (claim)":          routing.CallerSignedIn,
		"DELETE /api/v2/made-up-holds (subscription)":   routing.CallerSubscriptionRemover,
		"DELETE /api/v2/made-up-holds (claim, dry run)": routing.CallerPerson,
	}; !maps.Equal(kinds, want) {
		t.Errorf("the mounts of a route with two cases and a dry run have the rules %v, want %v", kinds, want)
	}
}

func callerTableAt(cases []callerfixture.CallerMount) (whole map[callerRow]callerAnswer, about func(want map[callerRow]callerAnswer) []string) {
	whole = map[callerRow]callerAnswer{}
	for _, server := range callerServers {
		for _, mount := range cases {
			if !callerServerSends(server, mount) {
				continue
			}
			for _, kind := range callerfixture.CapturedCallers() {
				if kind.Only == nil || slices.Contains(kind.Only, mount.Name()) {
					answer := callerMountAnswer(mount, server, kind.Id)
					whole[answer.row()] = answer
				}
			}
		}
	}
	first := callerPart{test: TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit, lane: 1, lanes: 1}
	var dealt []callerDealt
	for _, server := range callerServers {
		for _, deal := range []callerDeal{callerReadsTogether, callerReadsAlone, callerWritesAlone} {
			first.server, first.deal = server, deal
			if sent := first.sends(cases); len(sent) > 0 {
				dealt = append(dealt, callerDealt{first, sent})
			}
		}
	}
	return whole, func(want map[callerRow]callerAnswer) []string {
		return slices.DeleteFunc(callerPartitionProblems("TestTheRouter", dealt, cases, want, nil), func(problem string) bool {
			return strings.HasPrefix(problem, "callerParts lists ")
		})
	}
}

// The table of the callers holds each caller's answer at each case, and none of a caller that no part
// sends there. An answer at a case that is gone is judged no more than one at a route that is gone.
func TestCallerPartitionNamesTheCaseWithoutRowsAndTheRowWithoutACaller(t *testing.T) {
	t.Parallel()
	cases := callerHoldMounts(t, &core.Server{})
	whole, about := callerTableAt(cases)
	if problems := about(whole); len(problems) > 0 {
		t.Fatalf("a table with each caller's answer at each case is refused: %q", problems)
	}
	without := maps.Clone(whole)
	maps.DeleteFunc(without, func(row callerRow, _ callerAnswer) bool { return row.caseName == "subscription" })
	const lacking = "DELETE /api/v2/made-up-holds (subscription)"
	problems, gone := about(without), len(whole)-len(without)
	if len(problems) != gone+1 || problems[gone] != "1 mounts lack rows"+callerRowsCommand([]string{lacking}) {
		t.Fatalf("a case without rows is refused with %q, want a problem for each of its %d answers and the command that records them", problems, gone)
	}
	for _, problem := range problems[:gone] {
		if !strings.HasPrefix(problem, callerAnswersPath+" holds no row for "+lacking+" on ") {
			t.Errorf("a case without rows is refused with %q, want the case named", problem)
		}
	}
	with := maps.Clone(whole)
	stray := callerMountAnswer(cases[0], callerServers[0], "nobody")
	with[stray.row()] = stray
	if problems := about(with); len(problems) != 1 || !strings.HasPrefix(problems[0], callerAnswersPath+" holds a row that no part sends, "+stray.mounted().mount+" as ") {
		t.Errorf("a row of a caller that no part sends is refused with %q, want the row named", problems)
	}
	for _, left := range []string{"lease", ""} {
		with := maps.Clone(whole)
		answer := callerMountAnswer(cases[0], callerServers[0], callerfixture.CapturedCallers()[0].Id)
		answer.Case = left
		with[answer.row()] = answer
		if problems := about(with); len(problems) > 0 {
			t.Errorf("a row with the case %q, which is gone, is refused with %q, want none", left, problems)
		}
	}
}

// A capture names its mounts parted by commas, and the name of a dry run holds one.
func TestACaptureNamesACaseAndItsDryRun(t *testing.T) {
	t.Parallel()
	row := listedHoldRow(&core.Server{})
	row.DryRun = core.Cases{"claim": row.Cases["claim"]}
	mounts := callerfixture.CallerMountsOf(requestkit.MountRowForTest(row)[0])
	const claim, tried = "DELETE /api/v2/made-up-holds (claim)", "DELETE /api/v2/made-up-holds (claim, dry run)"
	named, err := namedCallerMounts(mounts, tried+","+claim)
	if err != nil || len(named) != 2 || named[0].Name() != tried || named[1].Name() != claim {
		t.Errorf("the names of a dry run and of its case give %v (%v), want both mounts", named, err)
	}
	if _, err := namedCallerMounts(mounts, claim+",DELETE /api/v2/made-up-holds (lease)"); err == nil || !strings.Contains(err.Error(), "(lease)") {
		t.Errorf("the name of a case that the route does not have is answered %v, want it refused by name", err)
	}
}

// The server compares an entry with the row of its own address when it starts, and one with a name
// that no address had with none. So the table holds what a restricted member is answered there.
func TestTheTableHoldsARestrictedMemberAtAnEntryWithANewName(t *testing.T) {
	t.Parallel()
	row := listedHoldRow(&core.Server{})
	opened := row.Cases["claim"]
	opened.Entry.Pattern, opened.Entry.Sight = "/issues/{key}/made-up-claim", core.SightFilteredForAPI
	row.Cases["claim"] = opened
	cases := callerfixture.CallerMountsOf(requestkit.MountRowForTest(row)[0])
	whole, about := callerTableAt(cases)
	at := slices.IndexFunc(cases, func(mount callerfixture.CallerMount) bool { return mount.At.Name() == "claim" })
	delete(whole, callerMountAnswer(cases[at], callerfixture.CallerServer{}, "restricted").row())
	if problems := about(whole); len(problems) != 2 || !strings.HasPrefix(problems[0], callerAnswersPath+" holds no row for DELETE /api/v2/made-up-holds (claim) on ") ||
		!strings.Contains(problems[0], " as restricted: ") {
		t.Errorf("a table without the restricted member's answer at an entry with a new name is refused with %q, want the case and the caller named", problems)
	}
}

// A file of answers names the case of a route beside its address and, for a route without cases,
// holds what it held before there were any.
func TestACallerFragmentNamesTheCaseAlone(t *testing.T) {
	t.Parallel()
	entries, err := os.ReadDir(callerAnswersPath)
	if err != nil {
		t.Fatal(err)
	}
	recording := readCallerAnswers(t)
	for at, entry := range entries {
		held, err := os.ReadFile(filepath.Join(callerAnswersPath, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if written := recording[at].encoded(t); !bytes.Equal(written, held) {
			t.Errorf("%s is written with other bytes than it holds", entry.Name())
		}
	}

	claim := callerAnswer{Method: http.MethodDelete, Pattern: "/api/v2/made-up-holds", Case: "claim", Hooks: callerfixture.CallerSetting(false), Caller: callerfixture.CapturedCallers()[0].Id, Status: http.StatusUnauthorized}
	subscription := claim
	subscription.Case, subscription.Status = "subscription", http.StatusForbidden
	table := callerTableOf([]callerAnswer{subscription, claim})
	folder := callerFragmentFolder(t, map[string]callerAnswers{"issues.json": callerFragmentOf(table.Mounts...)})
	raw, err := os.ReadFile(filepath.Join(folder, "issues.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{
		`{"method":"DELETE","pattern":"/api/v2/made-up-holds","case":"claim","hooks":"off","answers":{"none":"401"}},`,
		`{"method":"DELETE","pattern":"/api/v2/made-up-holds","case":"subscription","hooks":"off","answers":{"none":"403"}}`,
	} {
		if !bytes.Contains(raw, []byte(line+"\n")) {
			t.Errorf("the file holds\n%s\nwant the line\n%s", raw, line)
		}
	}
	if got := mustReadCallerFragments(t, folder).byRow(t); got[claim.row()] != claim || got[subscription.row()] != subscription || len(got) != 2 {
		t.Errorf("the file is read as %+v, want the answers at the two cases", got)
	}
}

func TestACaseStandsInTheFileOfItsEntry(t *testing.T) {
	t.Parallel()
	mounts := callerHoldMounts(t, &core.Server{})
	entry := callerMountAnswers{Method: http.MethodDelete, Pattern: "/api/v2/issues/{key}/claim", Hooks: callerfixture.CallerSetting(false)}
	claim := callerMountAnswers{Method: http.MethodDelete, Pattern: "/api/v2/made-up-holds", Case: "claim", Hooks: callerfixture.CallerSetting(false)}
	for _, row := range []struct {
		name          string
		issues, posts []callerMountAnswers
		want          string
	}{
		{"with its entry", []callerMountAnswers{entry, claim}, nil, ""},
		{"alone, its entry's address gone", nil, []callerMountAnswers{claim}, ""},
		{"apart from its entry", []callerMountAnswers{entry}, []callerMountAnswers{claim},
			"posts.json holds DELETE /api/v2/made-up-holds (claim), and a case belongs to the file of its entry, DELETE /api/v2/issues/{key}/claim, which is issues.json"},
	} {
		recording := callerRecording{{"issues.json", callerAnswers{Mounts: row.issues}}, {"posts.json", callerAnswers{Mounts: row.posts}}}
		if got := strings.Join(recording.misplacedCases(mounts), "; "); got != row.want {
			t.Errorf("a case %s is refused with %q, want %q", row.name, got, row.want)
		}
	}
}

// Each caller is sent the request of each case to the one address, and is answered, observed and
// judged there by the rule of that case.
func TestEachCallerIsSentTheRequestOfTheCase(t *testing.T) {
	if *captureCallerAnswers {
		t.Skip("a capture is the walk of the test that captures")
	}
	listed, requests, recorded := sharedCallerParts(t)
	service, iap := apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t)
	run := &callerRun{want: map[callerRow]callerAnswer{}, held: map[callerRow]bool{},
		failures: map[string][]string{}, counts: map[string]map[string]int{}, reached: map[callerReach]bool{}}
	for _, asked := range []struct{ name, public, renamed string }{
		{"claim", "/made-up-holds", ""}, {"subscription", "/made-up-holds", ""}, {"claim", "/made-up-moves", "/issues/{key}/made-up-claim"},
	} {
		t.Run(asked.name+" at "+asked.public, func(t *testing.T) {
			world := callerfixture.NewCallerWrites(t, callerfixture.CallerServer{}, service, iap, callerfixture.CallerQuiet)
			row := listedHoldRow(world.Served.Server)
			held := row.Cases[asked.name]
			own := callerfixture.CallerMount{Method: held.Entry.Method, Pattern: "/api/v2" + held.Entry.Pattern}
			held.Entry.Pattern = cmp.Or(asked.renamed, held.Entry.Pattern)
			row.Pattern, row.Cases[asked.name] = asked.public, held
			route := requestkit.MountRowForTest(row)[0]
			mounts := callerfixture.CallerMountsOf(route)
			mount := mounts[slices.IndexFunc(mounts, func(mount callerfixture.CallerMount) bool { return mount.At.Name() == asked.name })]
			mount.Whole = listed[slices.IndexFunc(listed, func(mount callerfixture.CallerMount) bool { return mount.Name() == own.Name() })].Whole
			world.Beside = []core.ApiRouteForTest{route}
			mux := http.NewServeMux()
			mux.HandleFunc(route.Method+" "+route.Pattern, api.ServerRouteHandlerForTest(world.Served, route))
			mux.Handle("/", world.Handler)
			world.Handler = mux
			for _, want := range recorded {
				if want.mounted() == (callerMounted{world.Server, own.Name()}) {
					want.Method, want.Pattern, want.Case = mount.Address()
					run.want[want.row()] = want
				}
			}
			request := callerfixture.CallerRequest(func(t *testing.T, w *callerfixture.CallerWorld, mount callerfixture.CallerMount) func(t *testing.T) callerfixture.CallerBuilt {
				build := requests[own.Name()](t, w, mount)
				return func(t *testing.T) callerfixture.CallerBuilt {
					built := build(t)
					if asked.renamed != "" {
						built.Send.Target = strings.Replace(built.Send.Target, "/claim", "/made-up-claim", 1)
					}
					return built
				}
			})
			run.Answers(t, world, mount, request.ToItsCase()(t, world, mount))
		})
	}
	restricted := callerAnswer{Method: http.MethodDelete, Pattern: "/api/v2/made-up-moves", Case: "claim", Hooks: callerfixture.CallerSetting(false), Caller: "restricted"}.row()
	if !run.held[restricted] || run.want[restricted].Status < http.StatusBadRequest {
		t.Errorf("a restricted member at an entry with a new name was held to %+v, want the refusal of the address that it takes the place of", run.want[restricted])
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
