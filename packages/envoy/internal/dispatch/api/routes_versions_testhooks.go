//go:build testhooks

package api

import "strings"

func (s *server) testHookRoutesOf(hook routeDecl) []apiRoute {
	if !s.deps.TestHooks.Enabled {
		return nil
	}
	return testHookRoutes(s, hook)
}

func testHookV2Pattern(pattern string) string {
	rest := strings.TrimPrefix(pattern, "/api/v1")
	rest = strings.Replace(rest, "/_test", "", 1)
	return "/api/v2/_test" + rest
}

func testHookRoutes(s *server, hook routeDecl) []apiRoute {
	atV1 := v1Route(s, hook, nil)
	atV2 := atV1
	atV2.Pattern = testHookV2Pattern(hook.Pattern)
	atV2.Version = apiV2
	atV1.Successor = successor{Method: hook.Method, Pattern: strings.TrimPrefix(atV2.Pattern, "/api/v2")}
	return []apiRoute{atV1, atV2}
}
