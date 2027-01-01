//go:build testhooks

package routes_test

import (
	"cmp"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	v2routes "github.com/sjawhar/envoy/internal/dispatch/routes/v2"
)

const (
	followTheCases = ". Change the answer to the code of the case, and declare the case's condition with it, as `shared` in internal/dispatch/api/apicode states them. " +
		"A code that old addresses answer too names the code of the case as its partner, where it is declared (apicode.Code.Partner), and the row's IDs name the code of their kind"
	orNameItInTheFile = ". Or, as this is an old route that does not follow yet, give its file a line with the code and the condition: internal/dispatch/routes/v2/refusalfaults/"
	noSuchRefusal     = " has no such refusal any longer: delete internal/dispatch/routes/v2/refusalfaults/"
	withTheOldForm    = ", and the route's line of testdata/v2-old-forms-that-stay.txt, in the change that replaces the old form there. Until then " +
		"its file holds the one line \"shared layers\""
)

var v2RefusalFaults = routeList{dir: "../../../routes/v2/refusalfaults", root: "/api/v2"}

func refusalLines(t *testing.T, file string) []string {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for line := range strings.Lines(string(data)) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			lines = append(lines, line)
		}
	}
	return lines
}

func listedRefusalFaults(t *testing.T) map[string][]string {
	t.Helper()
	listed := v2routes.RefusalFaults()
	for route := range listed {
		if _, example := v2RefusalFaults.route(url.PathEscape(route)); example != "" {
			t.Errorf("%s/%s is not the escaped name of a route of %s, such as %s", v2RefusalFaults.folder(), url.PathEscape(route), v2RefusalFaults.root, example)
		}
	}
	return listed
}

func followsNoCase(status int) bool {
	return status == http.StatusUnauthorized || status == http.StatusUnsupportedMediaType ||
		status == http.StatusTooManyRequests || status >= http.StatusInternalServerError
}

type routeAnswers struct {
	form   refusalform.Form
	layers []apicode.Code
}

func decodedAnswers(route core.ApiRouteForTest) routeAnswers {
	if !route.Decoded() {
		return routeAnswers{form: core.ApiRouteRefusalFormForTest(route)}
	}
	return routeAnswers{core.ApiRouteRefusalFormForTest(route), api.SharedLayerCodesForTest(route)}
}

func routesAndCases(routes []core.ApiRouteForTest) []core.ApiRouteForTest {
	judged := slices.Clone(routes)
	for _, route := range routes {
		for _, entry := range route.Entries {
			judged = append(judged, entry.Route)
		}
	}
	return judged
}

func refusalFaults(cases, pairs []apicode.Refusal, beside, going []string, listed map[string][]string, routes []core.ApiRouteForTest, answersOf func(core.ApiRouteForTest) routeAnswers) []string {
	codeOf, conditionOf := map[apicode.Condition]string{}, map[string]apicode.Condition{}
	for _, held := range cases {
		code := held.Code.Name()
		codeOf[held.Condition], conditionOf[code] = code, held.Condition
	}
	pairCodeOf := map[apicode.Condition]string{}
	for _, held := range pairs {
		if held.Condition != (apicode.Condition{}) {
			pairCodeOf[held.Condition] = held.Code.Name()
		}
	}
	ofNoCase := func(code apicode.Code) string {
		if followsNoCase(code.Status()) || slices.Contains(beside, code.Name()) {
			return ""
		}
		return "this is the code of no case, and testdata/v2-refusal-codes-beside/ has no file of its name"
	}
	why := func(refusal apicode.Refusal) string {
		condition, code := refusal.Condition, refusal.Code.Name()
		switch {
		case !refusal.Code.InV2():
			return refusal.Code.V1Name() + " is a code that /api/v2 never answers"
		case codeOf[condition] == code:
			return ""
		case codeOf[condition] != "":
			return "the one code of this condition is " + codeOf[condition]
		case pairCodeOf[condition] == code:
			return "an old route alone answers so"
		case conditionOf[code] == apicode.ThingMissing:
			return fmt.Sprintf("the one condition of this code is %q, for a request that names no kind; "+
				"one that names the kind is answered with the code of that kind, and a new kind declares one", conditionOf[code])
		case conditionOf[code].String() != "":
			return fmt.Sprintf("the one condition of this code is %q", conditionOf[code])
		case pairCodeOf[condition] != "":
			return "the shared layers of an old route answer this condition with " + pairCodeOf[condition]
		}
		return ofNoCase(refusal.Code)
	}
	whyOfTheCodeAlone := func(code apicode.Code) string {
		switch {
		case code == apicode.NotFound:
			return "the route names the kind of the thing, and each kind has a code of its own"
		case conditionOf[code.Name()].String() != "":
			return ""
		}
		return ofNoCase(code)
	}

	var faults, codes []string
	answered, kept := map[apicode.Condition][]string{}, make([]bool, len(pairs))
	for _, route := range routes {
		method, pattern := route.CalledAddress()
		if route.Version != core.ApiV2ForTest || strings.HasPrefix(pattern, core.InternalPrefix) {
			continue
		}
		name, answers := method+" "+pattern, answersOf(route)
		lines, hasFile := listed[name]
		goes, underAPair := slices.Contains(going, name), false
		old := hasFile || goes
		var unlisted, met []string
		heldByAPair := func(ofThePair func(apicode.Refusal) bool) bool {
			at := slices.IndexFunc(pairs, ofThePair)
			if at < 0 || !old {
				return false
			}
			kept[at], underAPair = true, true
			return true
		}
		judge := func(line, reason string) {
			switch {
			case reason == "" || slices.Contains(met, line):
			case slices.Contains(lines, line):
				met = append(met, line)
			default:
				unlisted = append(unlisted, line+" ("+reason+")")
			}
		}
		for _, refusal := range route.Refusals {
			if partner := apirefusal.CodeIn(answers.form, refusal.Code); partner != refusal.Code {
				codes = append(codes, partner.Name())
				judge(fmt.Sprintf("%s %s", partner.Name(), refusal.Condition), whyOfTheCodeAlone(partner))
				continue
			}
			code := refusal.Code.Name()
			if !slices.Contains(answered[refusal.Condition], code) {
				answered[refusal.Condition] = append(answered[refusal.Condition], code)
			}
			codes = append(codes, code)
			if heldByAPair(func(held apicode.Refusal) bool { return held == refusal }) {
				continue
			}
			judge(fmt.Sprintf("%s %s", code, refusal.Condition), why(refusal))
		}
		for _, declared := range answers.layers {
			code := apirefusal.CodeIn(answers.form, declared)
			codes = append(codes, code.Name())
			if reason := whyOfTheCodeAlone(code); reason != "" && !heldByAPair(func(held apicode.Refusal) bool { return held.Code == code }) {
				unlisted = append(unlisted, code.Name()+" "+v2routes.SharedLayers+" ("+reason+")")
			}
		}
		if !goes && underAPair && len(met) == 0 && slices.Contains(lines, v2routes.SharedLayers) {
			met = append(met, v2routes.SharedLayers)
		}
		if len(unlisted) > 0 {
			slices.Sort(unlisted)
			fault := name + " has refusals of its own for the cases that many routes meet: " + strings.Join(slices.Compact(unlisted), ", ") + followTheCases
			if old {
				fault += orNameItInTheFile + url.PathEscape(name)
			}
			faults = append(faults, fault)
		}
		if hasFile && len(met) == 0 {
			fault := name + noSuchRefusal + url.PathEscape(name)
			if !goes && underAPair {
				fault += withTheOldForm
			}
			faults = append(faults, fault)
			continue
		}
		for _, line := range lines {
			if !slices.Contains(met, line) {
				faults = append(faults, fmt.Sprintf("%s needs no line %q: delete it from internal/dispatch/routes/v2/refusalfaults/%s", name, line, url.PathEscape(name)))
			}
		}
	}
	for at, held := range pairs {
		code := held.Code.Name()
		pair := strings.TrimSpace(code + " " + held.Condition.String())
		switch {
		case codeOf[held.Condition] != "":
			faults = append(faults, fmt.Sprintf("v2routes.SharedLayerRefusals names %q, whose condition is a case with the one code %s", pair, codeOf[held.Condition]))
		case held.Condition != (apicode.Condition{}) && conditionOf[code].String() != "":
			faults = append(faults, fmt.Sprintf("v2routes.SharedLayerRefusals names %q, whose code belongs to the case %q", pair, conditionOf[code]))
		case !kept[at]:
			faults = append(faults, fmt.Sprintf("no old route declares or answers %q: delete it from v2routes.SharedLayerRefusals", pair))
		}
	}
	for _, code := range beside {
		switch {
		case conditionOf[code].String() != "":
			faults = append(faults, fmt.Sprintf("testdata/v2-refusal-codes-beside/ has a file %s, the code of the case %q: delete that file", code, conditionOf[code]))
		case !slices.Contains(codes, code):
			faults = append(faults, fmt.Sprintf("testdata/v2-refusal-codes-beside/ has a file %s, which no /api/v2 route answers: delete that file", code))
		}
	}
	for condition, given := range answered {
		if codeOf[condition] == "" && len(given) > 1 {
			slices.Sort(given)
			faults = append(faults, fmt.Sprintf("the condition %q has more than one code: %s", condition, strings.Join(given, ", ")))
		}
	}
	slices.Sort(faults)
	return faults
}

// TestEachRefusalOfAV2RouteFollowsTheCases holds every /api/v2 route to one condition and one code
// for each case that many routes meet (apicode.SharedRefusals), and every other condition to one
// code. It judges what the route's row declares and what the layers that every route shares answer
// before the handler, each code as it goes out at the route's address (apirefusal.CodeIn): where the
// route follows the cases, a code that has a partner is judged as the partner, and one without fails
// where it is no case's.
// The entry of a case (RouteRow.Cases) is judged so at the address that is called, and a file under the
// entry's own address says nothing of it.
// testdata/v2-refusal-codes-beside/ has a file for each code that stands beside the cases
// (TestEachCodeBesideTheCasesHasAFileInAGroup), and some route answers each of them. A code of 401, 415,
// 429 or a 5xx status, which says who calls, in which form, how often or what failed on the server's
// side, needs no file there.
//
// An old route is one with a file in routes/v2/going/ or in routes/v2/refusalfaults/. Its layers answer the
// codes of v2routes.SharedLayerRefusals, and its row can declare them. For each other refusal that does not
// follow yet, its file in routes/v2/refusalfaults/, named as the files of routes/v2/going/ are, has a line
// with the code and the condition. A new route gets none. Once every refusal of the row follows, delete the
// file; where the address stays, each code then goes out as its partner (core.ApiRoute.FollowsTheCases). A
// file whose route is no longer served is no fault, so a pull request that takes a route away leaves the
// list alone.
//
// The test says nothing of two kinds of route. An address under /api/internal is left out: a code there
// goes out as its partner too, and one that has none goes out as it is, since a call for our own
// programs promises no other client anything. For a row that the decoder does not read (RouteRow.OfINFRA979),
// it judges the declared refusals alone: most of these rows declare none and have no file, and their
// layers keep their codes.
func TestEachRefusalOfAV2RouteFollowsTheCases(t *testing.T) {
	t.Parallel()
	beside, _ := codesBeside(t, os.DirFS("../../testdata"))
	for _, fault := range refusalFaults(apicode.SharedRefusals(), v2routes.SharedLayerRefusals, beside, listedRoutes(t, v2Going), listedRefusalFaults(t), routesAndCases(apptest.Table(false)), decodedAnswers) {
		t.Error(fault)
	}

	const scratch = "GET%20%2Fapi%2Fv2%2Fscratch"
	cases := []apicode.Refusal{
		{Condition: apicode.AskMissing, Code: apicode.AskNotFound}, {Condition: apicode.ThingMissing, Code: apicode.NotFound},
		{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown}, {Condition: apicode.ActingSessionMismatch, Code: apicode.ActorSessionMismatch},
		{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
	}
	for _, control := range []struct {
		name     string
		pattern  string
		called   core.RowAddress
		refusals []apicode.Refusal
		layers   []apicode.Code
		pairs    []apicode.Refusal
		going    bool
		plain    bool
		beside   []string
		listed   map[string][]string
		want     []string
	}{
		{
			name:     "the case's own condition with its own code passes",
			refusals: []apicode.Refusal{{Condition: apicode.AskMissing, Code: apicode.AskNotFound}},
		},
		{
			name:     "a second condition for a case fails",
			refusals: []apicode.Refusal{{Condition: apicode.MergeBotUnconfigured, Code: apicode.AskNotFound}},
			want: []string{"GET /api/v2/scratch has refusals of its own for the cases that many routes meet: " +
				`ASK_NOT_FOUND merge bot unconfigured (the one condition of this code is "ask missing")` + followTheCases},
		},
		{
			name:     "a second code for a case's condition fails",
			refusals: []apicode.Refusal{{Condition: apicode.AskMissing, Code: apicode.NotFound}},
			want: []string{"GET /api/v2/scratch has refusals of its own for the cases that many routes meet: " +
				"NOT_FOUND ask missing (the one code of this condition is ASK_NOT_FOUND)" + followTheCases},
		},
		{
			name:     "a pair of the shared layers with the condition of a case fails",
			going:    true,
			refusals: []apicode.Refusal{{Condition: apicode.AskMissing, Code: apicode.InvalidLimit}},
			pairs:    []apicode.Refusal{{Condition: apicode.AskMissing, Code: apicode.InvalidLimit}},
			want:     []string{`v2routes.SharedLayerRefusals names "INVALID_LIMIT ask missing", whose condition is a case with the one code ASK_NOT_FOUND`},
		},
		{
			name:     "a pair of the shared layers with the code of a case fails",
			going:    true,
			refusals: []apicode.Refusal{{Condition: apicode.MergeBotUnconfigured, Code: apicode.AskNotFound}},
			pairs:    []apicode.Refusal{{Condition: apicode.MergeBotUnconfigured, Code: apicode.AskNotFound}},
			want:     []string{`v2routes.SharedLayerRefusals names "ASK_NOT_FOUND merge bot unconfigured", whose code belongs to the case "ask missing"`},
		},
		{
			name: "a second code for a condition that is no case fails",
			refusals: []apicode.Refusal{
				{Condition: apicode.MergeBotUnconfigured, Code: apicode.PushOff},
				{Condition: apicode.MergeBotUnconfigured, Code: apicode.FeatureOff},
			},
			beside: []string{"FEATURE_OFF", "PUSH_OFF"},
			want:   []string{`the condition "merge bot unconfigured" has more than one code: FEATURE_OFF, PUSH_OFF`},
		},
		{
			name:     "a new route with a code of its own and no file fails",
			refusals: []apicode.Refusal{{Condition: apicode.MergeBotUnconfigured, Code: apicode.FeatureOff}},
			want: []string{"GET /api/v2/scratch has refusals of its own for the cases that many routes meet: " +
				"FEATURE_OFF merge bot unconfigured (this is the code of no case, and testdata/v2-refusal-codes-beside/ has no file of its name)" +
				followTheCases},
		},
		{
			name:     "a code of its own under a status that no case has fails",
			refusals: []apicode.Refusal{{Condition: apicode.MergeBotUnconfigured, Code: apicode.MapTooLarge}},
			want: []string{"GET /api/v2/scratch has refusals of its own for the cases that many routes meet: " +
				"MAP_TOO_LARGE merge bot unconfigured (this is the code of no case, and testdata/v2-refusal-codes-beside/ has no file of its name)" +
				followTheCases},
		},
		{
			name: "a code of a status that follows no case passes",
			refusals: []apicode.Refusal{
				{Condition: apicode.MergeBotUnconfigured, Code: apicode.NoIdentity},
				{Condition: apicode.JSONBodyInvalid, Code: apicode.JSONContentType},
				{Condition: apicode.ProjectKeyHeld, Code: apicode.EditQueueFull},
				{Condition: apicode.NodePostMissing, Code: apicode.InternalError},
			},
		},
		{
			name:     "a refusal that the route's file names passes",
			refusals: []apicode.Refusal{{Condition: apicode.AskMissing, Code: apicode.NotFound}},
			listed:   map[string][]string{"GET /api/v2/scratch": {"NOT_FOUND ask missing"}},
		},
		{
			name:     "a refusal that the route's file does not name fails, and an old route may name it there",
			refusals: []apicode.Refusal{{Condition: apicode.AskMissing, Code: apicode.NotFound}},
			layers:   []apicode.Code{apicode.InvalidQuery},
			listed:   map[string][]string{"GET /api/v2/scratch": {"shared layers"}},
			pairs:    []apicode.Refusal{{Code: apicode.InvalidQuery}},
			want: []string{"GET /api/v2/scratch has refusals of its own for the cases that many routes meet: " +
				"NOT_FOUND ask missing (the one code of this condition is ASK_NOT_FOUND)" + followTheCases + orNameItInTheFile + scratch},
		},
		{
			name:     "a file of a route that follows the cases fails",
			refusals: []apicode.Refusal{{Condition: apicode.AskMissing, Code: apicode.AskNotFound}},
			listed:   map[string][]string{"GET /api/v2/scratch": {"NOT_FOUND ask missing"}},
			want:     []string{"GET /api/v2/scratch has no such refusal any longer: delete internal/dispatch/routes/v2/refusalfaults/" + scratch},
		},
		{
			name:     "a line that the route no longer declares fails",
			refusals: []apicode.Refusal{{Condition: apicode.AskMissing, Code: apicode.NotFound}},
			listed:   map[string][]string{"GET /api/v2/scratch": {"FEATURE_OFF merge bot unconfigured", "NOT_FOUND ask missing"}},
			want: []string{`GET /api/v2/scratch needs no line "FEATURE_OFF merge bot unconfigured": ` +
				"delete it from internal/dispatch/routes/v2/refusalfaults/" + scratch},
		},
		{
			name:     "a code goes out as its partner where the route follows the cases, and passes there, declared or answered by a layer",
			refusals: []apicode.Refusal{core.LimitRefusal},
			layers:   []apicode.Code{apicode.InvalidLimit, apicode.InvalidQuery, apicode.SessionScope},
		},
		{
			name:     "a partner that is the code of no case fails",
			refusals: []apicode.Refusal{{Condition: apicode.MergeBotUnconfigured, Code: apicode.ThreadForbidden}},
			layers:   []apicode.Code{apicode.ThreadForbidden},
			want: []string{"GET /api/v2/scratch has refusals of its own for the cases that many routes meet: " +
				"COMMENT_NOT_FOUND merge bot unconfigured (this is the code of no case, and testdata/v2-refusal-codes-beside/ has no file of its name), " +
				"COMMENT_NOT_FOUND shared layers (this is the code of no case, and testdata/v2-refusal-codes-beside/ has no file of its name)" + followTheCases},
		},
		{
			name:   "a code of no case and without a partner fails where the route follows the cases, from a layer too",
			layers: []apicode.Code{apicode.OwnerInvalid, apicode.AskNotFound, apicode.Unauthorized},
			want: []string{"GET /api/v2/scratch has refusals of its own for the cases that many routes meet: " +
				"OWNER_INVALID shared layers (this is the code of no case, and testdata/v2-refusal-codes-beside/ has no file of its name)" + followTheCases},
		},
		{
			name:     "an old form at an address that stays passes with each pair of the shared layers, declared or answered by a layer",
			refusals: []apicode.Refusal{core.LimitRefusal},
			layers:   []apicode.Code{apicode.InvalidLimit, apicode.InvalidQuery},
			pairs:    []apicode.Refusal{core.LimitRefusal, {Code: apicode.InvalidQuery}},
			listed:   map[string][]string{"GET /api/v2/scratch": {"shared layers"}},
		},
		{
			name:     "a pair of the shared layers fails at a route of no folder whose answers have the plain form",
			plain:    true,
			refusals: []apicode.Refusal{core.LimitRefusal},
			layers:   []apicode.Code{apicode.InvalidLimit},
			pairs:    []apicode.Refusal{core.LimitRefusal},
			want: []string{
				"GET /api/v2/scratch has refusals of its own for the cases that many routes meet: " +
					"INVALID_LIMIT limit out of bounds (an old route alone answers so), " +
					"INVALID_LIMIT shared layers (this is the code of no case, and testdata/v2-refusal-codes-beside/ has no file of its name)" + followTheCases,
				`no old route declares or answers "INVALID_LIMIT limit out of bounds": delete it from v2routes.SharedLayerRefusals`,
			},
		},
		{
			name:   "a shared layer's old code that the pairs do not hold fails, also at an old route",
			layers: []apicode.Code{apicode.InvalidLimit, apicode.InvalidQuery},
			pairs:  []apicode.Refusal{{Code: apicode.InvalidQuery}},
			listed: map[string][]string{"GET /api/v2/scratch": {"shared layers"}},
			want: []string{"GET /api/v2/scratch has refusals of its own for the cases that many routes meet: " +
				"INVALID_LIMIT shared layers (this is the code of no case, and testdata/v2-refusal-codes-beside/ has no file of its name)" +
				followTheCases + orNameItInTheFile + scratch},
		},
		{
			name:     "a pair that no old route declares or answers fails",
			refusals: []apicode.Refusal{core.LimitRefusal},
			pairs:    []apicode.Refusal{core.LimitRefusal, core.OffsetRefusal},
			listed:   map[string][]string{"GET /api/v2/scratch": {"shared layers"}},
			want:     []string{`no old route declares or answers "INVALID_OFFSET offset out of bounds": delete it from v2routes.SharedLayerRefusals`},
		},
		{
			name:     "a second code for a condition of a pair fails, also one that stands beside the cases",
			refusals: []apicode.Refusal{core.LimitRefusal, {Condition: apicode.LimitOutOfBounds, Code: apicode.FeatureOff}},
			pairs:    []apicode.Refusal{core.LimitRefusal},
			beside:   []string{"FEATURE_OFF"},
			listed:   map[string][]string{"GET /api/v2/scratch": {"shared layers"}},
			want: []string{
				"GET /api/v2/scratch has refusals of its own for the cases that many routes meet: " +
					"FEATURE_OFF limit out of bounds (the shared layers of an old route answer this condition with INVALID_LIMIT)" +
					followTheCases + orNameItInTheFile + scratch,
				`the condition "limit out of bounds" has more than one code: FEATURE_OFF, INVALID_LIMIT`,
			},
		},
		{
			name:     "a second condition for the code of a pair fails",
			refusals: []apicode.Refusal{core.LimitRefusal, {Condition: apicode.MergeBotUnconfigured, Code: apicode.InvalidLimit}},
			pairs:    []apicode.Refusal{core.LimitRefusal},
			listed:   map[string][]string{"GET /api/v2/scratch": {"shared layers"}},
			want: []string{"GET /api/v2/scratch has refusals of its own for the cases that many routes meet: " +
				"INVALID_LIMIT merge bot unconfigured (this is the code of no case, and testdata/v2-refusal-codes-beside/ has no file of its name)" +
				followTheCases + orNameItInTheFile + scratch},
		},
		{
			name:     "a line of its own for a pair fails",
			refusals: []apicode.Refusal{core.LimitRefusal},
			pairs:    []apicode.Refusal{core.LimitRefusal},
			listed:   map[string][]string{"GET /api/v2/scratch": {"INVALID_LIMIT limit out of bounds", "shared layers"}},
			want: []string{`GET /api/v2/scratch needs no line "INVALID_LIMIT limit out of bounds": ` +
				"delete it from internal/dispatch/routes/v2/refusalfaults/" + scratch},
		},
		{
			name:     "a condition of its own with NOT_FOUND fails, and is told of the code of the kind",
			refusals: []apicode.Refusal{{Condition: apicode.NodePostMissing, Code: apicode.NotFound}},
			want: []string{"GET /api/v2/scratch has refusals of its own for the cases that many routes meet: NOT_FOUND " + apicode.NodePostMissing.String() +
				fmt.Sprintf(" (the one condition of this code is %q, for a request that names no kind; ", apicode.ThingMissing) +
				"one that names the kind is answered with the code of that kind, and a new kind declares one)" + followTheCases},
		},
		{
			name:   "a shared layer's code that stands beside the cases passes",
			layers: []apicode.Code{apicode.ReadOnlyToken},
			beside: []string{"READ_ONLY_TOKEN"},
		},
		{
			name:     "a code that /api/v2 never answers fails",
			refusals: []apicode.Refusal{{Condition: apicode.NodePostMissing, Code: apicode.CheckRunNotShown}},
			want: []string{"GET /api/v2/scratch has refusals of its own for the cases that many routes meet:  " + apicode.NodePostMissing.String() +
				" (CHECK_RUN_NOT_SHOWN is a code that /api/v2 never answers)" + followTheCases},
		},
		{
			name:     "a route that goes passes with each pair, and needs no file of its refusals",
			refusals: []apicode.Refusal{core.LimitRefusal},
			layers:   []apicode.Code{apicode.InvalidLimit, apicode.InvalidQuery},
			pairs:    []apicode.Refusal{core.LimitRefusal, {Code: apicode.InvalidQuery}},
			going:    true,
		},
		{
			name:   "the line of a route that goes fails",
			layers: []apicode.Code{apicode.InvalidQuery},
			pairs:  []apicode.Refusal{{Code: apicode.InvalidQuery}},
			going:  true,
			listed: map[string][]string{"GET /api/v2/scratch": {"shared layers"}},
			want:   []string{"GET /api/v2/scratch" + noSuchRefusal + scratch},
		},
		{
			name:     "the line beside a refusal that the file lists fails",
			refusals: []apicode.Refusal{core.LimitRefusal, {Condition: apicode.AskMissing, Code: apicode.NotFound}},
			pairs:    []apicode.Refusal{core.LimitRefusal},
			listed:   map[string][]string{"GET /api/v2/scratch": {"NOT_FOUND ask missing", "shared layers"}},
			want: []string{`GET /api/v2/scratch needs no line "shared layers": ` +
				"delete it from internal/dispatch/routes/v2/refusalfaults/" + scratch},
		},
		{
			name:     "a file at an address that stays fails once its refusals all follow, and is told when it goes",
			refusals: []apicode.Refusal{{Condition: apicode.AskMissing, Code: apicode.AskNotFound}},
			layers:   []apicode.Code{apicode.InvalidQuery},
			pairs:    []apicode.Refusal{{Code: apicode.InvalidQuery}},
			listed:   map[string][]string{"GET /api/v2/scratch": {"NOT_FOUND ask missing"}},
			want:     []string{"GET /api/v2/scratch" + noSuchRefusal + scratch + withTheOldForm},
		},
		{
			name:     "the line of a route whose layers answer no old code fails",
			refusals: []apicode.Refusal{{Condition: apicode.AskMissing, Code: apicode.NotFound}},
			listed:   map[string][]string{"GET /api/v2/scratch": {"NOT_FOUND ask missing", "shared layers"}},
			want: []string{`GET /api/v2/scratch needs no line "shared layers": ` +
				"delete it from internal/dispatch/routes/v2/refusalfaults/" + scratch},
		},
		{
			name:     "a shared layer's NOT_FOUND fails, also where a case has that code",
			refusals: []apicode.Refusal{{Condition: apicode.ThingMissing, Code: apicode.NotFound}},
			layers:   []apicode.Code{apicode.NotFound},
			want: []string{"GET /api/v2/scratch has refusals of its own for the cases that many routes meet: " +
				"NOT_FOUND shared layers (the route names the kind of the thing, and each kind has a code of its own)" + followTheCases},
		},
		{
			name:     "a code beside the cases that no route answers fails",
			refusals: []apicode.Refusal{{Condition: apicode.MergeBotUnconfigured, Code: apicode.FeatureOff}},
			beside:   []string{"FEATURE_OFF", "PUSH_OFF"},
			want:     []string{"testdata/v2-refusal-codes-beside/ has a file PUSH_OFF, which no /api/v2 route answers: delete that file"},
		},
		{
			name:     "a code beside the cases that is the code of a case fails",
			refusals: []apicode.Refusal{{Condition: apicode.AskMissing, Code: apicode.AskNotFound}},
			beside:   []string{"ASK_NOT_FOUND"},
			want:     []string{`testdata/v2-refusal-codes-beside/ has a file ASK_NOT_FOUND, the code of the case "ask missing": delete that file`},
		},
		{
			name:     "a file of a route that is not served passes",
			refusals: []apicode.Refusal{{Condition: apicode.AskMissing, Code: apicode.AskNotFound}},
			listed:   map[string][]string{"GET /api/v2/ended": {"NOT_FOUND ask missing"}},
		},
		{
			name:     "a case is judged at the address called, and the file of its entry does not excuse it",
			pattern:  "/api/v2/ended",
			called:   core.RowAddress{Method: http.MethodGet, Pattern: "/api/v2/scratch"},
			refusals: []apicode.Refusal{{Condition: apicode.AskMissing, Code: apicode.NotFound}, core.LimitRefusal},
			listed:   map[string][]string{"GET /api/v2/ended": {"NOT_FOUND ask missing"}},
			want: []string{"GET /api/v2/scratch has refusals of its own for the cases that many routes meet: " +
				"NOT_FOUND ask missing (the one code of this condition is ASK_NOT_FOUND)" + followTheCases},
		},
		{
			name:     "a case at an address under /api/internal passes",
			called:   core.RowAddress{Method: http.MethodGet, Pattern: core.InternalPrefix + "/scratch"},
			refusals: []apicode.Refusal{{Condition: apicode.AskMissing, Code: apicode.NotFound}},
		},
		{
			name:     "a refusal at an address under /api/internal passes",
			pattern:  core.InternalPrefix + "/scratch",
			refusals: []apicode.Refusal{{Condition: apicode.AskMissing, Code: apicode.NotFound}},
		},
	} {
		t.Run(control.name, func(t *testing.T) {
			t.Parallel()
			route := core.ApiRouteForTest{Method: http.MethodGet, Pattern: cmp.Or(control.pattern, "/api/v2/scratch"), Version: core.ApiV2ForTest, Refusals: control.refusals, Called: control.called}
			var going []string
			if control.going {
				going = []string{"GET /api/v2/scratch"}
			}
			answers := routeAnswers{refusalform.V2Cases, control.layers}
			switch {
			case control.plain:
				answers.form = refusalform.V2
			case control.going || control.listed["GET /api/v2/scratch"] != nil:
				answers.form = refusalform.V2Problem
			}
			faults := refusalFaults(cases, control.pairs, control.beside, going, control.listed, []core.ApiRouteForTest{route}, func(core.ApiRouteForTest) routeAnswers { return answers })
			if !slices.Equal(faults, control.want) {
				t.Errorf("faults %q, want %q", faults, control.want)
			}
		})
	}
}
