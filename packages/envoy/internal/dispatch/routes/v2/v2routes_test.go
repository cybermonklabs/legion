//go:build testhooks

package v2routes

import (
	"strings"
	"testing"
	"testing/fstest"
)

func TestARouteFollowsTheCasesUnlessAFolderHasAFileForIt(t *testing.T) {
	t.Parallel()
	for route, want := range map[string]bool{
		"GET /api/v2/asks/{id}":                        true,
		"GET /api/v2/priorities":                       false,
		"GET /api/v2/artifacts/{id}/versions/{number}": false,
		"GET /api/v2/widgets":                          true,
	} {
		if FollowsTheCases(route) != want {
			t.Errorf("%s follows the cases: %t, want %t", route, !want, want)
		}
	}
	for route := range going {
		if FollowsTheCases(route) {
			t.Errorf("%s has a file in going/ and follows the cases", route)
		}
	}
	for route, lines := range RefusalFaults() {
		if !strings.Contains(route, " /api/v2") || len(lines) == 0 {
			t.Errorf("the file of %q holds the lines %q, want a route of /api/v2 and a line at least", route, lines)
		}
		if FollowsTheCases(route) {
			t.Errorf("%s has a file in refusalfaults/ and follows the cases", route)
		}
	}

	t.Run("a name that is no route's escaped name stops the start", func(t *testing.T) {
		t.Parallel()
		defer func() {
			if words, _ := recover().(string); !strings.Contains(words, "GET%20%2fapi") {
				t.Errorf("read the file with %q, want a panic that names it", words)
			}
		}()
		filesByRoute(fstest.MapFS{"going/GET%20%2fapi%2fv2%2Fwidgets": {}}, "going")
	})
}
