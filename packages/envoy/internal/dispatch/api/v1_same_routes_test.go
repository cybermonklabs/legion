package api

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const v1SameRoutesPath = "testdata/v1-same-routes.txt"

// v1SameRouteEntry is one parsed record from testdata/v1-same-routes.txt: either an included
// route with its declared comparison variants, or an excluded route with the reason it is left
// out.
type v1SameRouteEntry struct {
	route    string
	excluded bool
	reason   string
	trees    []string
	asOf     string
	forms    []string
	versions []string
	kinds    []string
}

// isV1IssueOrDocumentRead reports whether route is a /api/v1 GET route whose pattern holds an
// issue {key} or reads an artifact (/artifacts, or an {id} that names one, as
// GET /api/v1/me/documents/{id}/read does): the superset of /api/v1 reads of an issue or a
// document held by R4 (check c-v1-same).
func isV1IssueOrDocumentRead(route apiRoute) bool {
	if route.Method != http.MethodGet || !strings.HasPrefix(route.Pattern, "/api/v1/") {
		return false
	}
	readsArtifactID := route.IDs != nil && route.IDs.Kind == "artifact"
	return strings.Contains(route.Pattern, "/issues/{key}") || strings.Contains(route.Pattern, "/artifacts") || readsArtifactID
}

// parseV1SameRoutes parses testdata/v1-same-routes.txt. Blank lines and `#` comment lines are
// ignored. Each non-comment line is either:
//
//	GET <pattern> | trees=0,1 | as_of=answers|refuses|undeclared | forms=<csv> [| versions=<csv> | kinds=<csv>]
//	exclude | GET <pattern> | <reason>
func parseV1SameRoutes(t *testing.T, data []byte) map[string]v1SameRouteEntry {
	t.Helper()
	entries := map[string]v1SameRouteEntry{}
	for lineNumber, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.Split(line, "|")
		for index := range parts {
			parts[index] = strings.TrimSpace(parts[index])
		}
		var entry v1SameRouteEntry
		if parts[0] == "exclude" {
			if len(parts) != 3 {
				t.Fatalf("%s:%d: exclude line must be `exclude | METHOD /path | reason`, got %q", v1SameRoutesPath, lineNumber+1, line)
			}
			entry = v1SameRouteEntry{
				route:    parts[1],
				excluded: true,
				reason:   parts[2],
			}
		} else {
			if len(parts) < 4 {
				t.Fatalf("%s:%d: route line must carry route, trees=, as_of=, and forms=, got %q", v1SameRoutesPath, lineNumber+1, line)
			}
			entry.route = parts[0]
			for _, field := range parts[1:] {
				key, value, ok := strings.Cut(field, "=")
				if !ok || value == "" {
					t.Fatalf("%s:%d: field %q is not key=value", v1SameRoutesPath, lineNumber+1, field)
				}
				switch key {
				case "trees":
					entry.trees = splitCSV(value)
				case "as_of":
					entry.asOf = value
				case "forms":
					entry.forms = splitCSV(value)
				case "versions":
					entry.versions = splitCSV(value)
				case "kinds":
					entry.kinds = splitCSV(value)
				default:
					t.Fatalf("%s:%d: unknown field %q in %q", v1SameRoutesPath, lineNumber+1, key, line)
				}
			}
		}
		if _, dup := entries[entry.route]; dup {
			t.Fatalf("%s:%d: duplicate route %q", v1SameRoutesPath, lineNumber+1, entry.route)
		}
		entries[entry.route] = entry
	}
	return entries
}

func splitCSV(value string) []string {
	raw := strings.Split(value, ",")
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// TestTheV1SameListNamesEveryV1IssueAndDocumentRead holds the inventory of R4's class (check
// c-v1-same): every /api/v1 GET route whose pattern holds an issue {key} or reads an artifact
// (/artifacts) must be named in testdata/v1-same-routes.txt, either with its comparison variants
// (with and without Dispatch-Trees: 1, at a cut by apiRoute.decoded and readEntry.AsOf, for
// version routes its JSON, download and blocks=true forms of newest and older versions of
// documents and files, and for the project document list its plain and unlinked=true forms)
// or explicitly excluded with a reason.
func TestTheV1SameListNamesEveryV1IssueAndDocumentRead(t *testing.T) {
	t.Parallel()
	routes := (&server{deps: Deps{TestHooksEnabled: true}}).routes()
	matched := map[string]apiRoute{}
	var matchedNames []string
	for _, route := range routes {
		if !isV1IssueOrDocumentRead(route) {
			continue
		}
		name := route.Method + " " + route.Pattern
		matched[name] = route
		matchedNames = append(matchedNames, name)
	}
	slices.Sort(matchedNames)
	if len(matchedNames) == 0 {
		t.Fatal("the route table matched no /api/v1 issue or artifact GET route")
	}

	raw, err := os.ReadFile(filepath.FromSlash(v1SameRoutesPath))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			for _, name := range matchedNames {
				t.Errorf("unlisted /api/v1 issue or document read: %s (as_of=%s)", name, asOfKindName(matched[name].Read.AsOf))
			}
			t.Fatalf("%s does not exist: %d route(s) unlisted", v1SameRoutesPath, len(matchedNames))
		}
		t.Fatalf("read %s: %v", v1SameRoutesPath, err)
	}

	entries := parseV1SameRoutes(t, raw)

	for _, name := range matchedNames {
		route := matched[name]
		entry, ok := entries[name]
		if !ok {
			t.Errorf("route %s (as_of=%s) is neither named nor excluded in %s", name, asOfKindName(route.Read.AsOf), v1SameRoutesPath)
			continue
		}
		if entry.excluded {
			if strings.TrimSpace(entry.reason) == "" {
				t.Errorf("excluded route %s in %s states no reason", name, v1SameRoutesPath)
			}
			continue
		}
		if strings.Contains(route.Pattern, "/_test/") || strings.Contains(route.Pattern, "/~test/") {
			t.Errorf("test hook route %s is listed as included rather than excluded in %s", name, v1SameRoutesPath)
		}
		if !slices.Equal(entry.trees, []string{"0", "1"}) {
			t.Errorf("route %s in %s has trees=%v, want [0 1] (without and with Dispatch-Trees: 1)", name, v1SameRoutesPath, entry.trees)
		}
		wantAsOf := "refuses"
		if route.decoded() {
			wantAsOf = "undeclared"
		} else if route.Read.AsOf == asOfAnswers {
			wantAsOf = "answers"
		}
		if entry.asOf != wantAsOf {
			t.Errorf("route %s in %s has as_of=%q, want %q (route.decoded()=%t, route.Read.AsOf=%s)", name, v1SameRoutesPath, entry.asOf, wantAsOf, route.decoded(), asOfKindName(route.Read.AsOf))
		}
		if len(entry.forms) == 0 {
			t.Errorf("route %s in %s names no forms", name, v1SameRoutesPath)
		}
		if strings.HasSuffix(route.Pattern, "/versions/{number}") {
			for _, form := range []string{"json", "download", "blocks"} {
				if !slices.Contains(entry.forms, form) {
					t.Errorf("version route %s in %s lacks form %q in forms=%v", name, v1SameRoutesPath, form, entry.forms)
				}
			}
			for _, ver := range []string{"newest", "older"} {
				if !slices.Contains(entry.versions, ver) {
					t.Errorf("version route %s in %s lacks version %q in versions=%v", name, v1SameRoutesPath, ver, entry.versions)
				}
			}
			wantKinds := []string{"doc", "file"}
			if strings.HasPrefix(route.Pattern, "/api/v1/agents/") {
				// Agent conversations hold files and images only, never documents.
				wantKinds = []string{"file"}
			}
			for _, kind := range wantKinds {
				if !slices.Contains(entry.kinds, kind) {
					t.Errorf("version route %s in %s lacks kind %q in kinds=%v", name, v1SameRoutesPath, kind, entry.kinds)
				}
			}
		}
		if route.Pattern == "/api/v1/projects/{key}/artifacts" {
			for _, form := range []string{"plain", "unlinked"} {
				if !slices.Contains(entry.forms, form) {
					t.Errorf("the project document list %s in %s lacks form %q in forms=%v", name, v1SameRoutesPath, form, entry.forms)
				}
			}
		}
	}

	for name := range entries {
		if _, ok := matched[name]; !ok {
			t.Errorf("%s names %s, which is not a matching /api/v1 GET route in the server's route table", v1SameRoutesPath, name)
		}
	}
}

// asOfKindName is kind as a failure names it.
func asOfKindName(kind asOfKind) string {
	switch kind {
	case asOfUnset:
		return "asOfUnset"
	case asOfAnswers:
		return "asOfAnswers"
	case asOfNoHistory:
		return "asOfNoHistory"
	case asOfCaller:
		return "asOfCaller"
	case asOfMemberReads:
		return "asOfMemberReads"
	}
	return fmt.Sprintf("asOfKind(%d), which is no kind", int(kind))
}
