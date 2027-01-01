//go:build testhooks

package routes_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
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
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type mountedCase struct {
	route core.ApiRouteForTest
	entry core.CaseEntry
}

func (at *mountedCase) name() string { return at.entry.Title() }

func callerMountsOf(route core.ApiRouteForTest) []callerMount {
	if !route.HasCases() {
		return []callerMount{{method: route.Method, pattern: route.Pattern, route: route}}
	}
	var mounts []callerMount
	for _, entry := range route.Entries {
		mounts = append(mounts, callerMount{method: entry.Route.Method, pattern: entry.Route.Pattern, route: entry.Route, whole: true, at: &mountedCase{route, entry}})
	}
	return mounts
}

func (mount callerMount) servedBy(routes []core.ApiRouteForTest) (callerMount, bool) {
	for _, route := range routes {
		for _, served := range callerMountsOf(route) {
			if served.Name() == mount.Name() {
				mount.route, mount.at = served.route, served.at
				return mount, true
			}
		}
	}
	return callerMount{}, false
}

// The server of another sign-in builds each route again. A mount keeps there what it was dealt, so the
// callers of that sign-in too are judged on a malformed request to a route that every caller is sent.
func TestAMountKeepsWhatItWasDealtOnAnotherServer(t *testing.T) {
	t.Parallel()
	table, whole := apptest.ReadOnlyTable(), 0
	for _, mount := range append(deployedCallerMounts(callerMounts(t)), callerHoldMounts(t, &core.Server{})...) {
		if mount.socket {
			continue
		}
		routes := table
		if mount.at != nil {
			routes = []core.ApiRouteForTest{mount.at.route}
		}
		served, ok := mount.servedBy(routes)
		if !ok || served.Name() != mount.Name() || served.whole != mount.whole || served.hook != mount.hook || (served.at == nil) != (mount.at == nil) {
			t.Errorf("%s, sent every caller %v, is found %v on another server as %s, sent every caller %v", mount.Name(), mount.whole, ok, served.Name(), served.whole)
		}
		if mount.whole && mount.at == nil {
			whole++
		}
	}
	if whole == 0 {
		t.Fatal("no route without cases is sent every caller")
	}
}

func (request callerRequest) toItsCase() callerRequest {
	return func(t *testing.T, w *callerWorld, mount callerMount) func(t *testing.T) callerBuilt {
		build := request(t, w, mount)
		return func(t *testing.T) callerBuilt {
			built := build(t)
			built.send.at = mount.at
			return built
		}
	}
}

// A tour step writes to an address and names no case, so a case is sent the write of its entry.
func TestACaseOfAWriteIsSentTheWriteOfItsEntry(t *testing.T) {
	t.Parallel()
	written := testserver.RegisteredRow(&core.Server{}, http.MethodPost, "/issues/{key}/handoffs")
	row := core.RouteRowForTest{
		Method: http.MethodPost, Pattern: "/made-up-handoffs", Versions: written.Versions, Body: written.Body,
		Shape: written.Shape, Refusals: written.Refusals, RefusalForm: written.RefusalForm,
		Cases: core.Cases{"issue": {Entry: written, Path: map[string]string{"key": "issue"}}},
	}
	cases := callerMountsOf(requestkit.MountRowForTest(row)[0])
	requests := callerRequests(t, append(callerMounts(t), cases...))
	if len(cases) != 1 || requests["POST /api/v2/made-up-handoffs (issue)"] == nil {
		t.Errorf("the mounts %v of a write with one case have no request", cases)
	}
}

func writesOfADaemon(table []core.ApiRouteForTest) []callerMount {
	var writes []callerMount
	for _, route := range table {
		if !testserver.Toured(route) {
			continue
		}
		for _, mount := range callerMountsOf(route) {
			found := mount.at != nil && slices.Contains(route.By.Finds, mount.at.entry.Path["key"])
			if testserver.JudgesItsWriterByBody(mount.route.Caller.Kind) && core.PatternNames(mount.pattern, "key") && !found {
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

func writesOnNoIssue(t *testing.T, tour *testserver.RouteTour, steps []testserver.TourStep, mount callerMount) (writes []writeOnNoIssue, unjudged []string) {
	t.Helper()
	for _, step := range steps {
		route, field, keys := mount.route, "key", []string(nil)
		if mount.at != nil && step.Route() == mount.at.route.Method+" "+mount.at.route.Pattern {
			route, field, keys = mount.at.route, mount.at.entry.Path["key"], []string{"NOPE-404"}
		} else if step.Route() == mount.method+" "+mount.pattern {
			for _, missing := range step.Missing {
				if missing.Param == "key" {
					keys = append(keys, missing.Value)
				}
			}
		}
		for _, key := range keys {
			tour, request := step.SetupMethod(t, tour)
			if request.As != testserver.TourBearer("agent-token") {
				continue
			}
			request = request.With(t, route, field, key)
			if !route.Ref.Entry && mount.at != nil {
				chosen, judged := request.Chooses(t, tour, route, mount.at.entry)
				if !judged {
					unjudged = append(unjudged, step.NameMethod())
				}
				if !chosen {
					continue
				}
			}
			writes = append(writes, writeOnNoIssue{step.NameMethod(), tour, route, request})
		}
	}
	return writes, unjudged
}

// A daemon's write that is a case of a route is sent a key of no issue by the steps whose words
// choose that case, read with that key. Where no step does, nothing is sent, and the walk names the
// case. It names one too whose choice reads the store, since no words of a step tell its case. A choice
// that finds the key itself reads none of the request, so there the walk asks for nothing.
func TestADaemonsWriteThatIsACaseIsSentAKeyOfNoIssue(t *testing.T) {
	t.Parallel()
	entry := func(pattern string, rule core.CallerKindForTest) core.Case {
		return core.Case{Path: map[string]string{"key": "issue"}, Entry: core.RouteRowForTest{
			Method: http.MethodPost, Pattern: pattern, Versions: core.OnlyV2ForAPI, Caller: core.CallerRuleForTest{Kind: rule}}}
	}
	table := requestkit.MountRowForTest(core.RouteRowForTest{
		Method: http.MethodPost, Pattern: "/made-up-comments", Versions: core.OnlyV2ForAPI, Shape: core.RouteShape{Status: http.StatusCreated, Response: core.ClaimAnswer{}},
		By: core.CaseChoice{Value: "kind"}, RefusalForm: core.RefusalProblem,
		Cases: core.Cases{
			"note":   entry("/issues/{key}/made-up-comments", core.CallerSignedInForTest),
			"notice": entry("/issues/{key}/made-up-notices", core.CallerLegionDaemonForTest),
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
	sent, unjudged := writesOnNoIssue(t, tour, steps, writes[0])
	want := map[string]any{"kind": "notice", "issue": "NOPE-404", "body": "x"}
	if len(unjudged) != 0 || len(sent) != 1 || sent[0].step != steps[1].NameMethod() || sent[0].route.Pattern != table[0].Pattern || !reflect.DeepEqual(sent[0].request.Body, want) {
		t.Errorf("the case is sent %+v, want the one step of it by another writer with the body %v", sent, want)
	}
	if sent, unjudged := writesOnNoIssue(t, tour, steps[:1], writes[0]); len(sent)+len(unjudged) != 0 {
		t.Errorf("a case that no step sends is sent %+v and is not judged for %q", sent, unjudged)
	}
	byTheKey := writes[0]
	route := byTheKey.at.route
	route.By = core.CaseChoice{Fields: []string{"issue"}, Pick: func(_ *http.Request, sent *core.CaseFields, _ func() (model.Viewer, error)) (string, error) {
		return map[string]string{"TEST-1": "notice", "NOPE-404": "note"}[sent.Text("issue")], nil
	}}
	byTheKey.at = &mountedCase{route: route, entry: byTheKey.at.entry}
	if sent, unjudged := writesOnNoIssue(t, tour, steps, byTheKey); len(sent)+len(unjudged) != 0 {
		t.Errorf("a case that the key of no issue does not choose is sent %+v and is not judged for %q", sent, unjudged)
	}
	for name, by := range map[string]core.CaseChoice{
		"finds another field": {Fields: []string{"kind"}, Finds: []string{"id"}, Pick: route.By.Pick},
		"asks for its viewer": {Fields: []string{"kind"}, Pick: func(_ *http.Request, _ *core.CaseFields, viewer func() (model.Viewer, error)) (string, error) {
			_, err := viewer()
			return "notice", err
		}},
	} {
		route.By = by
		byTheKey.at = &mountedCase{route: route, entry: byTheKey.at.entry}
		if sent, unjudged := writesOnNoIssue(t, tour, steps, byTheKey); len(sent) != 0 || !slices.Equal(unjudged, []string{steps[0].NameMethod(), steps[1].NameMethod()}) {
			t.Errorf("where the choice %s, the case is sent %+v and is not judged for %q, want the two steps of another writer not judged", name, sent, unjudged)
		}
	}
	table[0].By.Finds = []string{"issue"}
	if writes := writesOfADaemon(table); len(writes) != 0 {
		t.Errorf("the writes of a daemon are %v where the choice finds the key, want none", writes)
	}
}

// A dry run is for the case whose own query takes dry_run, and for the dry run that a case states
// beside it. It is for no other case.
func TestADryRunOfAStepIsForTheCaseThatTakesIt(t *testing.T) {
	t.Parallel()
	type dryRun struct {
		DryRun *bool `query:"dry_run"`
	}
	entry := func(pattern string, query any) core.Case {
		return core.Case{Path: map[string]string{"key": "issue"}, Entry: core.RouteRowForTest{
			Method: http.MethodPost, Pattern: pattern, Versions: core.OnlyV2ForAPI, Query: query}}
	}
	served := requestkit.MountRowForTest(core.RouteRowForTest{
		Method: http.MethodPost, Pattern: "/made-up-comments", Versions: core.OnlyV2ForAPI, Query: dryRun{}, By: core.CaseChoice{Value: "kind"},
		Cases:  core.Cases{"note": entry("/issues/{key}/made-up-notes", dryRun{}), "notice": entry("/issues/{key}/made-up-notices", nil), "split": entry("/issues/{key}/made-up-splits", nil)},
		DryRun: core.Cases{"split": entry("/issues/{key}/made-up-split-checks", nil)},
	})[0]
	tour := &testserver.RouteTour{}
	for _, kind := range []string{"note", "notice", "split"} {
		for _, dry := range []string{"", "true"} {
			request := testserver.TourRequest{Body: map[string]any{"kind": kind, "issue": "TEST-1"}}
			if dry != "" {
				request.Query = url.Values{"dry_run": {dry}}
			}
			var chosen []string
			for _, entry := range served.Entries {
				if isFor, _ := request.Chooses(t, tour, served, entry); isFor {
					chosen = append(chosen, entry.Title())
				}
			}
			want := map[string][]string{"note": {"note"}, "note true": {"note"}, "notice": {"notice"}, "split": {"split"}, "split true": {"split, dry run"}}[strings.TrimSpace(kind+" "+dry)]
			if !slices.Equal(chosen, want) {
				t.Errorf("a step for %s with dry_run %q is for %q, want %q", kind, dry, chosen, want)
			}
		}
	}
}

func (s callerSend) atEntry() callerSend {
	s.at = nil
	return s
}

func (s callerSend) atItsCase(t *testing.T) callerSend {
	t.Helper()
	if s.at == nil {
		return s
	}
	asked, members := testserver.AtCase(t, s.at.route, s.at.entry, s.target)
	moved := s
	moved.at, moved.method, moved.target = nil, asked.Method, asked.Target
	encoded := s.raw
	if encoded == nil && s.body != nil {
		var err error
		if encoded, err = json.Marshal(s.body); err != nil {
			t.Fatalf("encode the body of %s %s: %v", s.method, s.target, err)
		}
	}
	body := map[string]any{}
	if len(encoded) > 0 && json.Unmarshal(encoded, &body) != nil {
		return moved
	}
	maps.Copy(body, members)
	if len(members) > 0 {
		moved.raw, moved.body = nil, body
	}
	asked.Body = body
	testserver.RequireCase(t, s.at.route, s.at.entry, asked)
	return moved
}

func (recording callerRecording) misplacedCases(mounts []callerMount) []string {
	file := map[string]string{}
	for _, fragment := range recording {
		for _, mount := range fragment.Mounts {
			file[mount.mounted().mount] = fragment.path
		}
	}
	var misplaced []string
	for _, mount := range mounts {
		if mount.at == nil {
			continue
		}
		entry := callerMountName(mount.method, mount.pattern, "")
		if want, got := file[entry], file[mount.Name()]; want != "" && got != "" && want != got {
			misplaced = append(misplaced, fmt.Sprintf("%s holds %s, and a case belongs to the file of its entry, %s, which is %s", got, mount.Name(), entry, want))
		}
	}
	return misplaced
}

func callerHoldMounts(t *testing.T, s *core.Server) []callerMount {
	t.Helper()
	return callerMountsOf(requestkit.MountRowForTest(listedHoldRow(s))[0])
}

// Each case is a mount of its own and is sent every caller, because a caller that the choice lets
// through to the wrong case may be one that no list names.
func TestEachCaseOfARouteIsAMountOfTheCallers(t *testing.T) {
	t.Parallel()
	row := listedHoldRow(&core.Server{})
	tried := row.Cases["claim"]
	tried.Entry.Method, tried.Entry.Pattern = http.MethodPost, "/issues/{key}/claim/dry-run"
	tried.Entry.Caller = core.CallerRule{Kind: core.CallerPersonForAPI}
	row.DryRun = core.Cases{"claim": tried}
	kinds := map[string]core.CallerKindForTest{}
	for _, mount := range callerMountsOf(requestkit.MountRowForTest(row)[0]) {
		kinds[mount.Name()] = mount.rule().Kind
	}
	if want := map[string]core.CallerKindForTest{
		"DELETE /api/v2/made-up-holds (claim)":          core.CallerSignedInForTest,
		"DELETE /api/v2/made-up-holds (subscription)":   core.CallerSubscriptionRemoverForAPI,
		"DELETE /api/v2/made-up-holds (claim, dry run)": core.CallerPersonForAPI,
	}; !maps.Equal(kinds, want) {
		t.Errorf("the mounts of a route with two cases and a dry run have the rules %v, want %v", kinds, want)
	}
}

func callerTableAt(cases []callerMount) (whole map[callerRow]callerAnswer, about func(want map[callerRow]callerAnswer) []string) {
	whole = map[callerRow]callerAnswer{}
	for _, server := range callerServers {
		for _, mount := range cases {
			if !server.sends(mount) {
				continue
			}
			for _, kind := range capturedCallers() {
				if kind.only == nil || slices.Contains(kind.only, mount.Name()) {
					answer := mount.answer(server, kind.id)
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
	stray := cases[0].answer(callerServers[0], "nobody")
	with[stray.row()] = stray
	if problems := about(with); len(problems) != 1 || !strings.HasPrefix(problems[0], callerAnswersPath+" holds a row that no part sends, "+stray.mounted().mount+" as ") {
		t.Errorf("a row of a caller that no part sends is refused with %q, want the row named", problems)
	}
	for _, left := range []string{"lease", ""} {
		with := maps.Clone(whole)
		answer := cases[0].answer(callerServers[0], capturedCallers()[0].id)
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
	mounts := callerMountsOf(requestkit.MountRowForTest(row)[0])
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
	cases := callerMountsOf(requestkit.MountRowForTest(row)[0])
	whole, about := callerTableAt(cases)
	at := slices.IndexFunc(cases, func(mount callerMount) bool { return mount.at.name() == "claim" })
	delete(whole, cases[at].answer(callerServer{}, "restricted").row())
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

	claim := callerAnswer{Method: http.MethodDelete, Pattern: "/api/v2/made-up-holds", Case: "claim", Hooks: callerSetting(false), Caller: capturedCallers()[0].id, Status: http.StatusUnauthorized}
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
	entry := callerMountAnswers{Method: http.MethodDelete, Pattern: "/api/v2/issues/{key}/claim", Hooks: callerSetting(false)}
	claim := callerMountAnswers{Method: http.MethodDelete, Pattern: "/api/v2/made-up-holds", Case: "claim", Hooks: callerSetting(false)}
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
	service, iap := apitest.NewServiceTokenIssuer(t), newCallerIAP(t)
	run := &callerRun{want: map[callerRow]callerAnswer{}, held: map[callerRow]bool{},
		failures: map[string][]string{}, counts: map[string]map[string]int{}, reached: map[callerReach]bool{}}
	for _, asked := range []struct{ name, public, renamed string }{
		{"claim", "/made-up-holds", ""}, {"subscription", "/made-up-holds", ""}, {"claim", "/made-up-moves", "/issues/{key}/made-up-claim"},
	} {
		t.Run(asked.name+" at "+asked.public, func(t *testing.T) {
			world := newCallerWrites(t, callerServer{}, service, iap, callerQuiet)
			row := listedHoldRow(world.served.Server)
			held := row.Cases[asked.name]
			own := callerMount{method: held.Entry.Method, pattern: "/api/v2" + held.Entry.Pattern}
			held.Entry.Pattern = cmp.Or(asked.renamed, held.Entry.Pattern)
			row.Pattern, row.Cases[asked.name] = asked.public, held
			route := requestkit.MountRowForTest(row)[0]
			mounts := callerMountsOf(route)
			mount := mounts[slices.IndexFunc(mounts, func(mount callerMount) bool { return mount.at.name() == asked.name })]
			mount.whole = listed[slices.IndexFunc(listed, func(mount callerMount) bool { return mount.Name() == own.Name() })].whole
			world.beside = []core.ApiRouteForTest{route}
			mux := http.NewServeMux()
			mux.HandleFunc(route.Method+" "+route.Pattern, api.ServerRouteHandlerForTest(world.served, route))
			mux.Handle("/", world.handler)
			world.handler = mux
			for _, want := range recorded {
				if want.mounted() == (callerMounted{world.server, own.Name()}) {
					want.Method, want.Pattern, want.Case = mount.address()
					run.want[want.row()] = want
				}
			}
			request := callerRequest(func(t *testing.T, w *callerWorld, mount callerMount) func(t *testing.T) callerBuilt {
				build := requests[own.Name()](t, w, mount)
				return func(t *testing.T) callerBuilt {
					built := build(t)
					if asked.renamed != "" {
						built.send.target = strings.Replace(built.send.target, "/claim", "/made-up-claim", 1)
					}
					return built
				}
			})
			run.Answers(t, world, mount, request.toItsCase()(t, world, mount))
		})
	}
	restricted := callerAnswer{Method: http.MethodDelete, Pattern: "/api/v2/made-up-moves", Case: "claim", Hooks: callerSetting(false), Caller: "restricted"}.row()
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
