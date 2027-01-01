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
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
)

type mountedCase struct {
	route core.ApiRouteForTest
	entry core.CaseEntry
}

func (at *mountedCase) name() string {
	if at.entry.DryRun {
		return at.entry.Name + ", dry run"
	}
	return at.entry.Name
}

func callerMountsOf(route core.ApiRouteForTest) []callerMount {
	if !route.HasCases() {
		return []callerMount{{method: route.Method, pattern: route.Pattern, route: route}}
	}
	var mounts []callerMount
	for _, entry := range route.Entries {
		mounts = append(mounts, callerMount{method: entry.Route.Method, pattern: entry.Route.Pattern, route: entry.Route, at: &mountedCase{route, entry}})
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

func (s callerSend) atEntry() callerSend {
	s.at = nil
	return s
}

func (s callerSend) atItsCase(t *testing.T) callerSend {
	t.Helper()
	if s.at == nil {
		return s
	}
	route, entry := s.at.route, s.at.entry
	values := callerMount{pattern: entry.Route.Pattern}.pathValues(s.target)
	fields := map[string]string{}
	for wildcard, field := range entry.Path {
		fields[field] = values[wildcard]
	}
	if route.By.Value != "" {
		fields[route.By.Value] = entry.Name
	}
	declared, err := core.V2QuerySchemaFor(reflect.TypeOf(route.Query))
	if err != nil {
		t.Fatalf("read the query of %s %s: %v", route.Method, route.Pattern, err)
	}
	target, added, members := route.Pattern, url.Values{}, map[string]any{}
	if entry.DryRun {
		added.Set("dry_run", "true")
	}
	for field, value := range fields {
		_, parameter := declared.Field(field)
		switch {
		case core.PatternNames(route.Pattern, field):
			target = strings.Replace(target, "{"+field+"}", url.PathEscape(value), 1)
		case parameter:
			added.Set(field, value)
		default:
			members[field] = value
		}
	}
	_, search, _ := strings.Cut(s.target, "?")
	if search = strings.Trim(search+"&"+added.Encode(), "&"); search != "" {
		target += "?" + search
	}
	moved := s
	moved.at, moved.method, moved.target = nil, route.Method, target
	if len(members) == 0 {
		return moved
	}
	encoded := s.raw
	if encoded == nil && s.body != nil {
		if encoded, err = json.Marshal(s.body); err != nil {
			t.Fatalf("encode the body of %s %s: %v", s.method, s.target, err)
		}
	}
	body := map[string]any{}
	if len(encoded) > 0 && json.Unmarshal(encoded, &body) != nil {
		return moved
	}
	maps.Copy(body, members)
	moved.raw, moved.body = nil, body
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
			for _, kind := range capturedCallers {
				if kind.sentTo(server, mount) {
					answer := mount.answer(server, kind.id)
					whole[answer.row()] = answer
				}
			}
		}
	}
	var dealt []callerDealt
	for _, server := range callerServers {
		for _, deal := range []callerDeal{callerReadsTogether, callerReadsAlone, callerWritesAlone} {
			part := callerPart{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit, server, deal, 1, 1}
			if sent := part.sends(cases); len(sent) > 0 {
				dealt = append(dealt, callerDealt{part, sent})
			}
		}
	}
	return whole, func(want map[callerRow]callerAnswer) []string {
		return slices.DeleteFunc(callerPartitionProblems("TestTheRouter", dealt, cases, want, nil), func(problem string) bool {
			return strings.HasPrefix(problem, "callerParts lists ")
		})
	}
}

// The table of the callers holds each caller's answer at each case, and no answer at a case that
// the route does not have.
func TestCallerPartitionNamesTheCaseWithoutRowsAndTheRowWithoutACase(t *testing.T) {
	t.Parallel()
	cases := callerHoldMounts(t, &core.Server{})
	whole, about := callerTableAt(cases)
	if problems := about(whole); len(problems) > 0 {
		t.Fatalf("a table with each caller's answer at each case is refused: %q", problems)
	}
	without := maps.Clone(whole)
	maps.DeleteFunc(without, func(row callerRow, _ callerAnswer) bool { return row.caseName == "subscription" })
	problems := about(without)
	if len(problems) != len(whole)-len(without) {
		t.Errorf("a case without rows is refused with %d problems, want one for each of its %d answers", len(problems), len(whole)-len(without))
	}
	for _, problem := range problems {
		if !strings.HasPrefix(problem, callerAnswersPath+" holds no row for DELETE /api/v2/made-up-holds (subscription) on ") {
			t.Errorf("a case without rows is refused with %q, want the case named", problem)
		}
	}
	for _, stray := range []string{"lease", ""} {
		with := maps.Clone(whole)
		answer := cases[0].answer(callerServers[0], capturedCallers[0].id)
		answer.Case = stray
		with[answer.row()] = answer
		if problems := about(with); len(problems) != 1 || !strings.HasPrefix(problems[0], callerAnswersPath+" holds a row that no part sends, "+answer.mounted().mount+" as ") {
			t.Errorf("a row with the case %q, which the route does not have, is refused with %q, want the row named", stray, problems)
		}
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
	if problems := about(whole); len(problems) != 1 || !strings.HasPrefix(problems[0], callerAnswersPath+" holds no row for DELETE /api/v2/made-up-holds (claim) on ") ||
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

	claim := callerAnswer{Method: http.MethodDelete, Pattern: "/api/v2/made-up-holds", Case: "claim", Hooks: callerSetting(false), Caller: capturedCallers[0].id, Status: http.StatusUnauthorized}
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
// judged there by the rule of that case. The callers that it is sent tell that rule from each other one.
func TestEachCallerIsSentTheRequestOfTheCase(t *testing.T) {
	if *captureCallerAnswers {
		t.Skip("a capture is the walk of the test that captures")
	}
	deployed, requests, recorded := sharedCallerParts(t)
	service, iap := apitest.NewServiceTokenIssuer(t), newCallerIAP(t)
	run := &callerRun{want: map[callerRow]callerAnswer{}, held: map[callerRow]bool{},
		failures: map[string][]string{}, counts: map[string]map[string]int{}, reached: map[callerReach]bool{}, told: map[callerKinds]string{}}
	sent := 0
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
			world.beside = []core.ApiRouteForTest{route}
			mux := http.NewServeMux()
			mux.HandleFunc(route.Method+" "+route.Pattern, api.ServerRouteHandlerForTest(world.served, route))
			mux.Handle("/", world.handler)
			world.handler = mux
			for _, kind := range capturedCallers {
				if !kind.sentTo(world.server, mount) {
					continue
				}
				sent++
				if want, held := recorded[own.answer(world.server, kind.id).row()]; held {
					want.Method, want.Pattern, want.Case = mount.address()
					run.want[want.row()] = want
				}
			}
			run.rules = nil
			if asked.name == "subscription" {
				run.rules = callerRulesOf(deployed)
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
	if len(run.want) != sent || len(run.held) != sent {
		t.Errorf("%d callers were sent, and %d answers were held to the %d of the table, want one of each for a caller", sent, len(run.held), len(run.want))
	}
	if !slices.ContainsFunc(slices.Collect(maps.Keys(run.counts[passTold])), func(label string) bool {
		return strings.HasPrefix(label, "told by ") && !strings.HasPrefix(label, "told by no caller")
	}) {
		t.Errorf("no caller told the rule of a case from another one: %v", run.counts[passTold])
	}
	for _, pass := range slices.Sorted(maps.Keys(run.failures)) {
		for _, failure := range slices.Sorted(slices.Values(run.failures[pass])) {
			t.Errorf("%s: %s", pass, failure)
		}
	}
}
