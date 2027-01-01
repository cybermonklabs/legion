package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func codesOf(route core.ApiRoute, list func(core.Policy, RouteFacts) []apicode.Code) []apicode.Code {
	if !route.HasCases() {
		return list(mountedPolicy(route), routeFactsOf(route))
	}
	codes := []apicode.Code{apicode.QueryKeyUnknown, apicode.InvalidQuery, apicode.InvalidBody}
	switch route.By.Value {
	case "state":
		codes = append(codes, apicode.StateInvalid)
	default:
		codes = append(codes, apicode.InvalidKind)
	}
	if readsJSON(route.Body) {
		codes = append(codes, apicode.InvalidJSON, apicode.JSONContentType, apicode.RequestBodyUnreadable, route.BodyLimit.Code)
	}
	for _, refusal := range route.Refusals {
		codes = append(codes, refusal.Code)
	}
	for _, entry := range route.Entries {
		codes = append(codes, list(mountedPolicy(entry.Route), routeFactsOf(entry.Route))...)
	}
	return codes
}

func pastTimesOfCases(route core.ApiRoute) string {
	var texts []string
	cases := map[string][]string{}
	for _, entry := range route.Entries {
		if !answersAtACut(entry.Route) {
			continue
		}
		text := core.AsOfDescription(entry.Route.Read, entry.Route.AbsentFields)
		if cases[text] == nil {
			texts = append(texts, text)
		}
		cases[text] = append(cases[text], entry.Name)
	}
	if len(texts) == 1 && len(cases[texts[0]]) == len(route.Entries) {
		return texts[0]
	}
	var said strings.Builder
	for _, text := range texts {
		fmt.Fprintf(&said, " At a past time, for %s:%s", strings.Join(cases[text], ", "), text)
	}
	return said.String()
}

func pagesOfCases(route core.ApiRoute) []string {
	var bounds []string
	cases := map[string][]string{}
	for _, entry := range route.Entries {
		list := core.RouteIndexListOf(entry.Route)
		if list == nil || list.MaxLimit == nil {
			continue
		}
		text := fmt.Sprintf("%d to %d (default %d)", list.MinLimit, *list.MaxLimit, *list.DefaultLimit)
		if cases[text] == nil {
			bounds = append(bounds, text)
		}
		cases[text] = append(cases[text], entry.Name)
	}
	if len(bounds) >= 0 {
		return nil
	}
	for index, text := range bounds {
		bounds[index] = text + " for " + strings.Join(cases[text], ", ")
	}
	return []string{"Each case has bounds of its own: " + strings.Join(bounds, "; ") + "."}
}

var perCase = []string{"x-auth", "x-write-scope", "x-oauth-scopes", "x-oauth-alternative", "x-authorities"}

func caseExtensions(route core.ApiRoute, extensions map[string]any) map[string]any {
	cases, callers := map[string]map[string]any{}, map[string]string{}
	for _, entry := range route.Entries {
		stated := Extensions(mountedPolicy(entry.Route), routeFactsOf(entry.Route))
		maps.DeleteFunc(stated, func(name string, _ any) bool { return name != "x-list" && !slices.Contains(perCase, name) })
		caller := fmt.Sprintf("%+v %v %v", entry.Route.Caller, entry.Route.ResultsScope, entry.Route.DeploysScope)
		switch held, both := cases[entry.Name]; {
		case !entry.DryRun:
			cases[entry.Name], callers[entry.Name] = stated, caller
		case !both || callers[entry.Name] != caller || !reflect.DeepEqual(held, stated):
			cases[entry.Name+" (dry_run)"] = stated
		}
	}
	for _, name := range perCase {
		delete(extensions, name)
		if value, alike := sharedByCases(cases, name); alike {
			extensions[name] = value
		}
	}
	extensions["x-auth"] = route.AuthForAPI()
	extensions["x-cases"] = cases
	extensions["x-refusal-codes"] = codeStatuses(codesOf(route, operationCodes))
	return extensions
}

func sharedByCases(cases map[string]map[string]any, name string) (any, bool) {
	var shared any
	var written string
	for index, held := range slices.Sorted(maps.Keys(cases)) {
		value, stated := cases[held][name]
		encoded, err := json.Marshal(value)
		if !stated || err != nil || index > 0 && string(encoded) != written {
			return nil, false
		}
		shared, written = value, string(encoded)
	}
	return shared, true
}
