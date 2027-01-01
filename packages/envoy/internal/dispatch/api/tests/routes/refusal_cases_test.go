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

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

const (
	v2CodesBesideFile = "../../testdata/v2-refusal-codes-beside.txt"
	followTheCases    = ". Declare the case's condition with the case's one code, as `shared` in internal/dispatch/api/apicode states them. " +
		"For an old route alone, name each refusal, code and condition, on a line of internal/dispatch/routes/v2/refusalfaults/"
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
	listed := map[string][]string{}
	for _, route := range listedRoutes(t, v2RefusalFaults) {
		listed[route] = refusalLines(t, v2RefusalFaults.dir+"/"+url.PathEscape(route))
	}
	return listed
}

func followsNoCase(status int) bool {
	return status == http.StatusUnauthorized || status == http.StatusUnsupportedMediaType ||
		status == http.StatusTooManyRequests || status >= http.StatusInternalServerError
}

func refusalFaults(cases []apicode.Refusal, beside []string, listed map[string][]string, routes []core.ApiRouteForTest) []string {
	codeOf, conditionOf := map[apicode.Condition]string{}, map[string]apicode.Condition{}
	for _, held := range cases {
		code := held.Code.Name()
		codeOf[held.Condition], conditionOf[code] = code, held.Condition
	}
	why := func(refusal apicode.Refusal) string {
		condition, code := refusal.Condition, refusal.Code.Name()
		switch {
		case codeOf[condition] == code:
			return ""
		case codeOf[condition] != "":
			return "the one code of this condition is " + codeOf[condition]
		case conditionOf[code].String() != "":
			return fmt.Sprintf("the one condition of this code is %q", conditionOf[code])
		case followsNoCase(refusal.Code.Status()) || slices.Contains(beside, code):
			return ""
		}
		return "this is the code of no case, and testdata/v2-refusal-codes-beside.txt does not name it"
	}

	var faults []string
	answered := map[apicode.Condition][]string{}
	for _, route := range routes {
		if route.Version != core.ApiV2ForTest || route.AtInternal() {
			continue
		}
		name := apptest.RouteName(route)
		lines, hasFile := listed[name]
		var unlisted, met []string
		for _, refusal := range route.Refusals {
			if code := refusal.Code.Name(); !slices.Contains(answered[refusal.Condition], code) {
				answered[refusal.Condition] = append(answered[refusal.Condition], code)
			}
			reason := why(refusal)
			if reason == "" {
				continue
			}
			if line := fmt.Sprintf("%s %s", refusal.Code.Name(), refusal.Condition); slices.Contains(lines, line) {
				met = append(met, line)
			} else {
				unlisted = append(unlisted, line+" ("+reason+")")
			}
		}
		if len(unlisted) > 0 {
			faults = append(faults, name+" has refusals of its own for the cases that many routes meet: "+strings.Join(unlisted, ", ")+followTheCases+url.PathEscape(name))
		}
		if hasFile && len(met) == 0 {
			faults = append(faults, name+" has no such refusal any longer: delete internal/dispatch/routes/v2/refusalfaults/"+url.PathEscape(name))
			continue
		}
		for _, line := range lines {
			if !slices.Contains(met, line) {
				faults = append(faults, fmt.Sprintf("%s does not declare %q any longer: delete that line of internal/dispatch/routes/v2/refusalfaults/%s", name, line, url.PathEscape(name)))
			}
		}
	}
	for condition, codes := range answered {
		if codeOf[condition] == "" && len(codes) > 1 {
			slices.Sort(codes)
			faults = append(faults, fmt.Sprintf("the condition %q has more than one code: %s", condition, strings.Join(codes, ", ")))
		}
	}
	slices.Sort(faults)
	return faults
}

// TestEachRefusalOfAV2RouteFollowsTheCases holds every /api/v2 route to one condition and one code
// for each case that many routes meet (apicode.SharedRefusals), and every other condition to one
// code. testdata/v2-refusal-codes-beside.txt names the codes that stand beside the cases; a code of
// 401, 415, 429 or a 5xx status, which says who calls, in which form, how often or what failed on the
// server's side, needs no line there. Each old route that does not follow yet has a file in
// routes/v2/refusalfaults/, named as the files of routes/v2/going/ are, with a line for each of those
// refusals: its code and its condition. A new route gets none. A file whose route is no longer served
// is no fault, so a pull request that takes a route away leaves the list alone. An address under
// /api/internal is left out: where its row has a public address too, the refusals are judged there,
// and a call for our own programs alone promises no other client anything.
func TestEachRefusalOfAV2RouteFollowsTheCases(t *testing.T) {
	t.Parallel()
	for _, fault := range refusalFaults(apicode.SharedRefusals(), refusalLines(t, v2CodesBesideFile), listedRefusalFaults(t), apptest.Table(false)) {
		t.Error(fault)
	}

	const scratch = "GET%20%2Fapi%2Fv2%2Fscratch"
	cases := []apicode.Refusal{{Condition: apicode.AskMissing, Code: apicode.AskNotFound}}
	for _, control := range []struct {
		name     string
		pattern  string
		refusals []apicode.Refusal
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
				`ASK_NOT_FOUND merge bot unconfigured (the one condition of this code is "ask missing")` + followTheCases + scratch},
		},
		{
			name:     "a second code for a case's condition fails",
			refusals: []apicode.Refusal{{Condition: apicode.AskMissing, Code: apicode.NotFound}},
			want: []string{"GET /api/v2/scratch has refusals of its own for the cases that many routes meet: " +
				"NOT_FOUND ask missing (the one code of this condition is ASK_NOT_FOUND)" + followTheCases + scratch},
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
				"FEATURE_OFF merge bot unconfigured (this is the code of no case, and testdata/v2-refusal-codes-beside.txt does not name it)" +
				followTheCases + scratch},
		},
		{
			name:     "a code of its own under a status that no case has fails",
			refusals: []apicode.Refusal{{Condition: apicode.MergeBotUnconfigured, Code: apicode.MapTooLarge}},
			want: []string{"GET /api/v2/scratch has refusals of its own for the cases that many routes meet: " +
				"MAP_TOO_LARGE merge bot unconfigured (this is the code of no case, and testdata/v2-refusal-codes-beside.txt does not name it)" +
				followTheCases + scratch},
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
			name:     "a file of a route that follows the cases fails",
			refusals: []apicode.Refusal{{Condition: apicode.AskMissing, Code: apicode.AskNotFound}},
			listed:   map[string][]string{"GET /api/v2/scratch": {"NOT_FOUND ask missing"}},
			want:     []string{"GET /api/v2/scratch has no such refusal any longer: delete internal/dispatch/routes/v2/refusalfaults/" + scratch},
		},
		{
			name:     "a line that the route no longer declares fails",
			refusals: []apicode.Refusal{{Condition: apicode.AskMissing, Code: apicode.NotFound}},
			listed:   map[string][]string{"GET /api/v2/scratch": {"FEATURE_OFF merge bot unconfigured", "NOT_FOUND ask missing"}},
			want: []string{`GET /api/v2/scratch does not declare "FEATURE_OFF merge bot unconfigured" any longer: ` +
				"delete that line of internal/dispatch/routes/v2/refusalfaults/" + scratch},
		},
		{
			name:     "a file of a route that is not served passes",
			refusals: []apicode.Refusal{{Condition: apicode.AskMissing, Code: apicode.AskNotFound}},
			listed:   map[string][]string{"GET /api/v2/ended": {"NOT_FOUND ask missing"}},
		},
		{
			name:     "a refusal at an address under /api/internal passes",
			pattern:  core.InternalPrefix + "/scratch",
			refusals: []apicode.Refusal{{Condition: apicode.AskMissing, Code: apicode.NotFound}},
		},
	} {
		t.Run(control.name, func(t *testing.T) {
			t.Parallel()
			route := core.ApiRouteForTest{Method: http.MethodGet, Pattern: cmp.Or(control.pattern, "/api/v2/scratch"), Version: core.ApiV2ForTest, Refusals: control.refusals}
			if faults := refusalFaults(cases, control.beside, control.listed, []core.ApiRouteForTest{route}); !slices.Equal(faults, control.want) {
				t.Errorf("faults %q, want %q", faults, control.want)
			}
		})
	}
}
