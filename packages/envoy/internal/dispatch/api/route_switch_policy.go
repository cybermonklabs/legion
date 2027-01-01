package api

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"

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

var perCase = []string{"x-auth", "x-write-scope", "x-oauth-scopes", "x-oauth-alternative", "x-authorities"}

func caseExtensions(route core.ApiRoute, extensions map[string]any) map[string]any {
	cases := map[string]map[string]any{}
	for _, entry := range route.Entries {
		stated := Extensions(mountedPolicy(entry.Route), routeFactsOf(entry.Route))
		maps.DeleteFunc(stated, func(name string, _ any) bool { return !slices.Contains(perCase, name) })
		switch held, both := cases[entry.Name]; {
		case !entry.DryRun:
			cases[entry.Name] = stated
		case !both || !reflect.DeepEqual(held, stated):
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
