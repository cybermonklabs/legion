//go:build testhooks

package conversations_test

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var postRouteSegments = []string{"comments", "notice-comments", "messages", "broadcasts", "replies", "reply", "direct-replies", "deliveries", "interrupts"}

func postRoutes(reads bool) []string {
	var selected []string
	for _, route := range testserver.NoteModules("post_writers", api.ServerRoutesForTest((&api.ServerForTest{Server: &core.Server{}}))) {
		if (route.Method == http.MethodGet) != reads {
			continue
		}
		if namesAPost(route) {
			selected = append(selected, route.Method+" "+route.Pattern)
		}
	}
	slices.Sort(selected)
	return slices.Compact(selected)
}

func namesAPost(route core.ApiRouteForTest) bool {
	if route.IDs != nil && (route.IDs.Kind == "comment" || route.IDs.Kind == "message") {
		return true
	}
	return slices.ContainsFunc(strings.Split(route.Pattern, "/"), func(segment string) bool {
		return slices.Contains(postRouteSegments, segment)
	})
}

func servedRoutes() map[string]bool {
	served := map[string]bool{}
	for _, route := range testserver.NoteModules("post_writers", api.ServerRoutesForTest((&api.ServerForTest{Server: &core.Server{}}))) {
		served[route.Method+" "+route.Pattern] = true
	}
	return served
}

// TestEveryPostWriterIsInTheReleaseOneCapture fails on each route that writes a post or its
// attempts (postRoutes) that postWriters leaves out, so TestReleaseOneWritesNoMessage drives
// every one, and on an entry that names a route the table does not serve or names one twice.
func TestEveryPostWriterIsInTheReleaseOneCapture(t *testing.T) {
	t.Parallel()
	requireEveryPostRouteDriven(t)
}

func requireEveryPostRouteDriven(t *testing.T) {
	t.Helper()
	served := servedRoutes()
	listed := map[string]int{}
	for _, writer := range testserver.PostWriters {
		if writer.Method == "" {
			continue
		}
		listed[writer.Name()]++
		if !served[writer.Name()] {
			t.Errorf("postWriters drives %s, which the route table does not serve", writer.Name())
		}
	}
	for _, name := range slices.Sorted(maps.Keys(listed)) {
		if listed[name] > 1 {
			t.Errorf("postWriters drives %s %d times", name, listed[name])
		}
	}
	for _, route := range postRoutes(false) {
		if listed[route] == 0 {
			t.Errorf("%s writes a post or its attempts, and postWriters leaves it out", route)
		}
	}
}
