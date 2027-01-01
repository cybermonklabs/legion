package api

import (
	"encoding/json"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// codesOf are the codes of a route by one of the lists of codes, and for a route with cases those
// of each entry and those by which the switch refuses a request that it has no case for.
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

// perCase are the extensions of an operation that its caller's rule and scope decide, so each case
// of a route has its own.
var perCase = []string{"x-auth", "x-write-scope", "x-oauth-scopes", "x-oauth-alternative", "x-authorities"}

// caseExtensions describe a route with cases: x-cases holds what each case asks of its caller, and
// the operation itself repeats what every case asks alike.
func caseExtensions(route core.ApiRoute, extensions map[string]any) map[string]any {
	cases := map[string]map[string]any{}
	for _, entry := range route.Entries {
		if entry.DryRun {
			continue
		}
		stated := Extensions(mountedPolicy(entry.Route), routeFactsOf(entry.Route))
		maps.DeleteFunc(stated, func(name string, _ any) bool { return !slices.Contains(perCase, name) })
		cases[entry.Name] = stated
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
