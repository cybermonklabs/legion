//go:build testhooks

package routes_test

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
)

const finalRoutesPath = "../../../routes/v2/final"

type ownerFilter struct{ route, parameter string }

var judgedOwnerFilters = map[ownerFilter]string{
	{"GET /api/v2/me/inbox", "issue"}:    "the inbox reads only the rows that its person sees, so a hidden issue is answered as one with nothing in it",
	{"GET /api/v2/me/inbox", "artifact"}: "the inbox reads only the rows that its person sees, so a hidden document is answered as one with nothing in it",
}

func finalRoutesIn(folder string) ([]string, error) {
	files, err := os.ReadDir(folder)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var final []string
	for _, file := range files {
		name, err := url.PathUnescape(file.Name())
		if err != nil {
			return nil, fmt.Errorf("read the route that %s/%s names: %w", folder, file.Name(), err)
		}
		final = append(final, name)
	}
	return final, nil
}

func finalOwnerFaults(routes []core.ApiRouteForTest, final []string, judged map[ownerFilter]string) ([]string, error) {
	var faults []string
	met := map[ownerFilter]bool{}
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		if route.HasCases() || route.Query == nil || !slices.Contains(final, name) {
			continue
		}
		query, err := core.V2QuerySchemaFor(reflect.TypeOf(route.Query))
		if err != nil {
			return nil, fmt.Errorf("read the query of %s: %w", name, err)
		}
		for _, target := range []string{"artifact", "issue", "project"} {
			parameter, declared := query.Field(target)
			if !declared {
				continue
			}
			filter := ownerFilter{name, target}
			met[filter] = true
			if route.Sight == core.SightUnset {
				faults = append(faults, fmt.Sprintf("%s takes %s in its query, and its row states no Sight of its own", name, target))
			}
			several := parameter.Comma || parameter.Kind == core.QueryList
			leavesOut := route.Sight == core.SightFilteredForAPI || route.Sight == core.SightOpenOnlyForAPI
			if route.Scope != core.ScopeProjectInBodyForAPI && (!several || !leavesOut) && judged[filter] == "" {
				faults = append(faults, fmt.Sprintf("%s takes %s in its query, where no rule refuses a hidden one: give it Cases, or say in judgedOwnerFilters what judges it", name, target))
			}
		}
	}
	for _, filter := range slices.SortedFunc(maps.Keys(judged), func(a, b ownerFilter) int {
		return strings.Compare(a.route+a.parameter, b.route+b.parameter)
	}) {
		if slices.Contains(final, filter.route) && !met[filter] {
			faults = append(faults, fmt.Sprintf("judgedOwnerFilters has %s of %s, which takes no such parameter: take its line out", filter.parameter, filter.route))
		}
	}
	return faults, nil
}

func statedV2Routes() []core.ApiRouteForTest {
	var routes []core.ApiRouteForTest
	for _, build := range core.RouteRegistryRowBuildersForTest(core.ApiRegistryForTest) {
		for _, route := range requestkit.MountRowForTest(build(&core.Server{})) {
			if route.Version == core.ApiV2ForTest {
				routes = append(routes, route)
			}
		}
	}
	return routes
}

// A route that is meant to stay and takes an issue, a project or a document in its query has no case
// whose entry would judge that one, so its own row says what does.
func TestEachFinalRouteSaysWhatJudgesTheOwnerInItsQuery(t *testing.T) {
	t.Parallel()
	final, err := finalRoutesIn(finalRoutesPath)
	if err != nil {
		t.Fatal(err)
	}
	faults, err := finalOwnerFaults(statedV2Routes(), final, judgedOwnerFilters)
	if err != nil {
		t.Fatal(err)
	}
	for _, fault := range faults {
		t.Error(fault)
	}
}

func TestAFinalRouteThatSaysNotWhatJudgesAnOwnerIsNamed(t *testing.T) {
	t.Parallel()
	type one struct {
		Issue string `query:"issue"`
	}
	type several struct {
		Project []string `query:"project"`
	}
	type other struct {
		State string `query:"state"`
	}
	const name = "GET /api/v2/made-up-lists"
	folder := t.TempDir()
	for _, file := range []string{name, "GET /api/v2/me/inbox"} {
		if err := os.WriteFile(folder+"/"+url.PathEscape(file), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	final, err := finalRoutesIn(folder)
	if err != nil || !slices.Contains(final, name) {
		t.Fatalf("the folder holds the routes %q and the error %v, want %s", final, err, name)
	}
	unjudged := name + " takes issue in its query, where no rule refuses a hidden one"
	for _, row := range []struct {
		name   string
		stated core.RouteRow
		final  []string
		judged map[ownerFilter]string
		want   []string
	}{
		{"a list of several that leaves out what is hidden", core.RouteRow{Query: several{}, Sight: core.SightFilteredForAPI}, final, nil, nil},
		{"a list of several that states no sight", core.RouteRow{Query: several{}}, final, nil,
			[]string{name + " takes project in its query, and its row states no Sight", name + " takes project in its query, where no rule"}},
		{"one issue", core.RouteRow{Query: one{}, Sight: core.SightOpenOnlyForAPI}, final, nil, []string{unjudged}},
		{"one issue, and what judges it", core.RouteRow{Query: one{}, Sight: core.SightOpenOnlyForAPI}, final, map[ownerFilter]string{{name, "issue"}: "made up"}, nil},
		{"one issue, which the handler gives the project check", core.RouteRow{Query: one{}, Sight: core.SightOpenOnlyForAPI, Scope: core.ScopeProjectInBodyForAPI}, final, nil, nil},
		{"one issue at a route that goes", core.RouteRow{Query: one{}, Sight: core.SightOpenOnlyForAPI}, nil, nil, nil},
		{"no owner", core.RouteRow{Query: other{}}, final, nil, nil},
		{"no owner, and a line about one", core.RouteRow{Query: other{}}, final, map[ownerFilter]string{{name, "issue"}: "made up"},
			[]string{"judgedOwnerFilters has issue of " + name}},
	} {
		row.stated.Method, row.stated.Pattern = http.MethodGet, "/api/v2/made-up-lists"
		faults, err := finalOwnerFaults([]core.ApiRouteForTest{{RouteRow: row.stated, Version: core.ApiV2ForTest}}, row.final, row.judged)
		if err != nil || !slices.EqualFunc(faults, row.want, strings.HasPrefix) {
			t.Errorf("%s: the faults are %q and the error %v, want %q", row.name, faults, err, row.want)
		}
	}
	served := statedV2Routes()
	at := slices.IndexFunc(served, func(route core.ApiRouteForTest) bool { return route.Method+" "+route.Pattern == "GET /api/v2/me/inbox" })
	if at < 0 {
		t.Fatal("the table has no GET /api/v2/me/inbox")
	}
	faults, err := finalOwnerFaults(served[at:at+1], final, nil)
	if want := []string{"GET /api/v2/me/inbox takes artifact", "GET /api/v2/me/inbox takes issue"}; err != nil || !slices.EqualFunc(faults, want, strings.HasPrefix) {
		t.Errorf("the inbox with nothing said about it has the faults %q and the error %v, want %q", faults, err, want)
	}
}
