//go:build testhooks

package api

import "strings"

// testHookRoutesOf is hook's two routes (testHookRoutes) on a server with Deps.TestHooks.Enabled,
// and none on one without: routes() mounts each test hook's declaration through it. The production
// build's twin answers none.
func (s *server) testHookRoutesOf(hook routeDecl) []apiRoute {
	if !s.deps.TestHooks.Enabled {
		return nil
	}
	return testHookRoutes(s, hook)
}

// testHookV2Pattern is the /api/v2 path of a hook at pattern: /api/v2/_test/ and the hook's v1
// path without /api/v1 and without its /_test segment, so POST
// /api/v1/artifacts/{id}/_test/outside-schema also answers POST
// /api/v2/_test/artifacts/{id}/outside-schema.
func testHookV2Pattern(pattern string) string {
	rest := strings.TrimPrefix(pattern, "/api/v1")
	rest = strings.Replace(rest, "/_test", "", 1)
	return "/api/v2/_test" + rest
}

// testHookRoutes is a hook's two routes: at its /api/v1 path, whose successor is the other, and
// at its /api/v2/_test path with the same facts, its declaration's.
func testHookRoutes(s *server, hook routeDecl) []apiRoute {
	atV1 := v1Route(s, hook, nil)
	atV2 := atV1
	atV2.Pattern = testHookV2Pattern(hook.Pattern)
	atV2.Version = apiV2
	atV1.Successor = successor{Method: hook.Method, Pattern: strings.TrimPrefix(atV2.Pattern, "/api/v2")}
	return []apiRoute{atV1, atV2}
}
