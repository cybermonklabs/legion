package api

import (
	"slices"
	"strings"
)

// testHookNames is every route the table mounts only with Deps.TestHooksEnabled, by its name at
// its /api/v1 path.
var testHookNames = []string{}

// AddTestHookNames adds entries to testHookNames, each from the module file of its route (addToSlice).
func AddTestHookNames(entries []string) struct{} {
	return addToSlice("testHookNames", &testHookNames, entries, keyedAsItself, testHookServedAt)
}

// testHookServedAt is the served routes of the hook name names at its /api/v1 path: that path and
// its /api/v2/_test path (testHookV2Pattern).
func testHookServedAt(name string) []string {
	method, pattern, _ := strings.Cut(name, " ")
	return []string{name, method + " " + testHookV2Pattern(pattern)}
}

// testHookNamesAt is each hook of testHookNames by its name where version mounts it: at its
// /api/v1 path, or at its /api/v2/_test path (testHookV2Pattern).
func testHookNamesAt(version apiVersion) []string {
	names := slices.Clone(testHookNames)
	if version == apiV1 {
		return names
	}
	for index, name := range names {
		method, pattern, _ := strings.Cut(name, " ")
		names[index] = method + " " + testHookV2Pattern(pattern)
	}
	return names
}
