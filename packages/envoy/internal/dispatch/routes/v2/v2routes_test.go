//go:build testhooks

package v2routes

import (
	"net/url"
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

func TestARouteFollowsTheCasesUnlessAFolderHasAFileForIt(t *testing.T) {
	t.Parallel()
	if !FollowsTheCases("GET /api/v2/widgets") {
		t.Error("a route without a file is an old one")
	}
	for _, folder := range []string{"going", "refusalfaults"} {
		listed, err := os.ReadDir(folder)
		if err != nil || len(listed) == 0 {
			t.Fatalf("read %d files of %s/: %v", len(listed), folder, err)
		}
		for _, file := range listed {
			route, err := url.PathUnescape(file.Name())
			if err != nil || url.PathEscape(route) != file.Name() {
				t.Errorf("%s/%s is not the escaped name of a route, such as %s", folder, file.Name(), url.PathEscape("GET /api/v2/widgets/{id}"))
			}
			if FollowsTheCases(route) {
				t.Errorf("%s has a file in %s/ and follows the cases", route, folder)
			}
		}
	}
	for route, lines := range RefusalFaults() {
		if !strings.Contains(route, " /api/v2") || len(lines) == 0 {
			t.Errorf("the file of %q holds the lines %q, want a route of /api/v2 and a line at least", route, lines)
		}
	}
	for route, line := range Successors() {
		if line == "" || strings.Contains(line, "\n") {
			t.Errorf("the file of %q in going/ holds %q, want one line", route, line)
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
