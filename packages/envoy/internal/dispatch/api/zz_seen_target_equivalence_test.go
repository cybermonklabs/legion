package api

import (
	"net/http"
	"strings"
	"testing"
)

func TestZZSeenTargetMatchesThePatterns(t *testing.T) {
	old := func(route apiRoute) (string, bool) {
		switch {
		case route.Method == http.MethodPost && strings.HasSuffix(route.Pattern, "/issues/{key}/comments"):
			return "issue", false
		case route.IDs != nil && route.IDs.Kind == "ask", holdsSegments(route.Pattern, "/me/threads/{id}"):
			return "ask", route.IDs != nil && route.IDs.NoNotFound || holdsSegments(route.Pattern, "/me/threads/{id}")
		case holdsSegments(route.Pattern, "/marks/{kind}/{id}"):
			return "marked", false
		}
		return "", false
	}
	now := func(route apiRoute) (string, bool) {
		nothing := route.SeenTarget == SeenThread || route.IDs != nil && route.IDs.NoNotFound
		switch route.SeenTarget {
		case SeenCommentIssue:
			return "issue", false
		case SeenAsk, SeenThread:
			return "ask", nothing
		case SeenMarkedAsk:
			return "marked", false
		}
		return "", false
	}
	held := 0
	for _, s := range []*server{{}, {deps: Deps{TestHooksEnabled: true}}} {
		for _, route := range s.routes() {
			ok, oe := old(route)
			nk, ne := now(route)
			if ok != nk || (ok != "" && ok != "issue" && oe != ne) {
				t.Errorf("%s %s: patterns %q/%v, declared %q/%v", route.Method, route.Pattern, ok, oe, nk, ne)
			}
			if ok != "" {
				held++
			}
		}
	}
	t.Logf("routes held: %d", held)
}
