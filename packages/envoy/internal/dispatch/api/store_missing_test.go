package api

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// databaseUnavailableReferences names the function of each reference a Go file makes to
// apicode.DatabaseUnavailable, "" for one outside every function.
func databaseUnavailableReferences(t *testing.T, fset *token.FileSet, file *ast.File) []string {
	t.Helper()
	// The name the file gives the apicode package, which an import may rename.
	local := ""
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			t.Fatalf("%s: read an import path: %v", fset.Position(spec.Pos()), err)
		}
		if !strings.HasSuffix(path, "/internal/dispatch/api/apicode") {
			continue
		}
		local = "apicode"
		if spec.Name != nil {
			local = spec.Name.Name
		}
	}
	if local == "" {
		return nil
	}
	var found []string
	for _, declaration := range file.Decls {
		name := ""
		if function, ok := declaration.(*ast.FuncDecl); ok {
			name = function.Name.Name
		}
		ast.Inspect(declaration, func(node ast.Node) bool {
			selector, ok := node.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if pkg, ok := selector.X.(*ast.Ident); ok && pkg.Name == local && selector.Sel.Name == "DatabaseUnavailable" {
				found = append(found, name)
			}
			return true
		})
	}
	return found
}

// Only the store-unavailable layer makes DATABASE_UNAVAILABLE: no handler or helper of a route
// writes it or returns it as a refusal, since a handler is held to what its row declares and no row
// declares it. A store helper returns errDatabaseUnavailable, writeHandlerError leaves the answer to
// the layer outside the handler (answerStoreMissing), and the code is named in two places of the
// package's non-test files: writeDatabaseUnavailable, which every answer of it is written by, and
// apiRoute.layerRefusalCodes, the list of what a layer may write.
func TestOnlyTheStoreHelperMakesDatabaseUnavailable(t *testing.T) {
	t.Parallel()
	allowed := []string{"writeDatabaseUnavailable", "layerRefusalCodes"}

	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	checked, named := 0, 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		checked++
		for _, function := range databaseUnavailableReferences(t, fset, file) {
			named++
			if !slices.Contains(allowed, function) {
				where := function
				if where == "" {
					where = "a declaration outside any function"
				}
				t.Errorf("%s names apicode.DatabaseUnavailable in %s: return errDatabaseUnavailable from a store helper, and leave the answer to the layer (answerStoreMissing)", name, where)
			}
		}
	}
	if checked == 0 || named != len(allowed) {
		t.Errorf("the %d non-test files name apicode.DatabaseUnavailable %d times, want the %d places %v", checked, named, len(allowed), allowed)
	}

	// The check finds a reference in a function it does not allow, and one a file renames the
	// package to write.
	for _, source := range []string{
		"package api\nimport \"github.com/sjawhar/envoy/internal/dispatch/api/apicode\"\nfunc handler() error { return errorf(apicode.DatabaseUnavailable, \"x\") }\n",
		"package api\nimport codes \"github.com/sjawhar/envoy/internal/dispatch/api/apicode\"\nfunc handler() error { return errorf(codes.DatabaseUnavailable, \"x\") }\n",
	} {
		file, err := parser.ParseFile(fset, "control.go", source, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		if got := databaseUnavailableReferences(t, fset, file); !slices.Equal(got, []string{"handler"}) {
			t.Errorf("the check found %q in a handler that names the code, want [handler]:\n%s", got, source)
		}
	}
}

// A server built with no store answers DATABASE_UNAVAILABLE as a layer, and no route that reads no
// store is refused for it: the index answers 200, and each route whose store read goes through a
// store helper answers 503 from the layer outside its handler, with no violation of its route's
// declared set. Each helper construction a request of a server with no store reaches first has a
// route of its own, and the one an earlier guard stops every such request before is held by a call of its
// own. A handler that writes the code itself, not through writeHandlerError, is a violation.
func TestAStoreLessServerAnswersDatabaseUnavailableAsALayer(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	served := register(mux, t.Context(), Deps{AgentTokens: sharedAgentTokens(t, "agent-token")})
	testcleanup.Add(t, func() { waitBackgroundOf(t, served) })

	// The /api/v2 rows are bound by the rules of /api/v2, so they answer it as a problem.
	const unavailable = `{"code":"DATABASE_UNAVAILABLE","error":"database unavailable"}` + "\n"
	const unavailableProblem = `{"type":"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#database_unavailable",` +
		`"title":"Service Unavailable","status":503,"detail":"database unavailable",` +
		`"code":"DATABASE_UNAVAILABLE","error":"database unavailable"}` + "\n"

	t.Run("the index answers 200 with its printed routes", func(t *testing.T) {
		t.Parallel()
		var printed strings.Builder
		if err := WriteRouteIndex(&printed, int(apiV2)); err != nil {
			t.Fatal(err)
		}
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v2", nil))
		if response.Code != http.StatusOK || response.Body.String() != printed.String() {
			t.Errorf("GET /api/v2 on a server with no store answered %d, want 200 and the printed index", response.Code)
		}
	})

	// Each row names the helper its route reaches first, which returns errDatabaseUnavailable on a
	// server with no store.
	for _, row := range []struct {
		name, helper, method, target string
		body                         any
		route                        string
	}{
		{"deploys", "currentDeploysIn", http.MethodGet, "/api/v2/deploys?repo=acme/widgets", nil,
			"GET /api/v2/deploys"},
		{"a deploy", "recordDeploy", http.MethodPost, "/api/v2/deploys",
			map[string]any{"repo": "acme/widgets", "program": "web", "commit": strings.Repeat("a", 40)},
			"POST /api/v2/deploys"},
		{"near-copy checks", "readyPool", http.MethodGet, "/api/v2/projects/ACME/near-copy-checks", nil,
			"GET /api/v2/projects/{key}/near-copy-checks"},
		{"a comment", "begin", http.MethodPost, "/api/v1/issues/ACME-1/comments",
			map[string]any{"body": "A comment.", "actor": map[string]any{"kind": "session", "id": "session-a"}},
			"POST /api/v1/issues/{key}/comments"},
		{"a comment that mentions", "refuseOwnerBeforeResolving", http.MethodPost, "/api/v1/issues/ACME-1/comments",
			map[string]any{
				"body": "A comment that names a session.", "actor": map[string]any{"kind": "session", "id": "session-a"},
				"mentions": []map[string]string{{"target": "session:session-b"}},
			},
			"POST /api/v1/issues/{key}/comments"},
		{"coverage", "requireIssueExists", http.MethodGet, "/api/v1/issues/ACME-1/coverage", nil,
			"GET /api/v1/issues/{key}/coverage"},
	} {
		t.Run(row.name+" reaches "+row.helper, func(t *testing.T) {
			t.Parallel()
			response := tokenRequest(t, mux, row.method, row.target, row.body, "agent-token", "")
			want := unavailable
			if strings.HasPrefix(row.target, "/api/v2/") {
				want = unavailableProblem
			}
			if response.Code != http.StatusServiceUnavailable || response.Body.String() != want {
				t.Errorf("%s %s on a server with no store answered %d %s, want 503 %s",
					row.method, row.target, response.Code, response.Body.String(), want)
			}
			// Only a /api/v2 row has a route policy to record a violation (refusalPolicy is nil
			// for a /api/v1 mount), so the check holds for those rows alone.
			if !strings.HasPrefix(row.target, "/api/v2/") {
				return
			}
			if got := routePolicyViolationsOf(row.route); len(got) != 0 {
				t.Errorf("%s: the layer's answer of the missing store recorded %+v, want none", row.route, got)
			}
		})
	}

	t.Run("readCommentRoutes returns the helper's error", func(t *testing.T) {
		t.Parallel()
		// A comment create reaches readCommentRoutes only after refuseOwnerBeforeResolving has
		// passed, and a server with no store never passes it, so the helper is held by a call.
		_, _, err := directServer(Deps{}).readCommentRoutes(t.Context(), issueOwner("ACME-1"), nil)
		if !errors.Is(err, errDatabaseUnavailable) {
			t.Errorf("readCommentRoutes on a server with no store returned %v, want errDatabaseUnavailable", err)
		}
	})

	t.Run("an issue upload is refused by the upload gate before the handler", func(t *testing.T) {
		t.Parallel()
		// The one row that refuses an upload to a closed issue (RefusesClosedOwner) meets the helper
		// in the gate, which wraps the keyed layer and the handler, and writes the answer itself.
		const route = "POST /api/v2/issues/{key}/artifacts"
		response := tokenRequest(t, mux, http.MethodPost, "/api/v2/issues/ACME-1/artifacts", map[string]any{"name": "notes.md"},
			"agent-token", "upload-to-a-store-less-server")
		if response.Code != http.StatusServiceUnavailable || response.Body.String() != unavailableProblem {
			t.Errorf("POST /api/v2/issues/ACME-1/artifacts on a server with no store answered %d %s, want 503 %s",
				response.Code, response.Body.String(), unavailableProblem)
		}
		if got := routePolicyViolationsOf(route); len(got) != 0 {
			t.Errorf("%s: the upload gate's answer of the missing store recorded %+v, want none", route, got)
		}
	})

	t.Run("a handler that writes the code itself is a violation", func(t *testing.T) {
		t.Parallel()
		// The handler takes the helper's error and writes DATABASE_UNAVAILABLE through the writer,
		// not through writeHandlerError's note: it is an undeclared handler write whatever error it
		// started from.
		row := madeUpRow()
		route, probe := probeRoute(t, row, "a-handler-writing-the-missing-store", func(w http.ResponseWriter, r *http.Request) {
			if _, err := (&server{}).begin(r.Context()); errors.Is(err, errDatabaseUnavailable) {
				writeError(w, r, apicode.DatabaseUnavailable, "database unavailable")
			}
		})
		response := tokenRequest(t, probe, http.MethodGet, "/api/v2/probe-a-handler-writing-the-missing-store", nil, "agent-token", "")
		if response.Code != http.StatusServiceUnavailable || response.Body.String() != unavailableProblem {
			t.Errorf("the probe answered %d %s, want the unchanged 503 %s", response.Code, response.Body.String(), unavailableProblem)
		}
		want := []apirefusal.Violation{{
			Route: route, Scope: apirefusal.ScopeHandler, Code: apicode.DatabaseUnavailable,
			Detail: "the code is not declared by its route",
		}}
		if got := takeRoutePolicyViolations(route); !slices.Equal(got, want) {
			t.Errorf("the probe recorded %+v, want %+v", got, want)
		}
	})
}

// readFromRecorder is a response writer with a ReadFrom of its own, as net/http's has, that counts
// the bodies it is handed through it.
type readFromRecorder struct {
	*httptest.ResponseRecorder
	reads int
}

func (w *readFromRecorder) ReadFrom(body io.Reader) (int64, error) {
	w.reads++
	return io.Copy(writeOnly{w.ResponseRecorder}, body)
}

// A body an artifact download copies with io.Copy into the writer answerStoreMissing gives the
// handler is handed on to the writer below it where that has a ReadFrom, so the download still
// streams with no buffer of its own, and the layer notes that the handler answered.
func TestAnAnsweredWriterKeepsReadFrom(t *testing.T) {
	t.Parallel()
	t.Run("a writer below that reads from a body is handed it", func(t *testing.T) {
		t.Parallel()
		below := &readFromRecorder{ResponseRecorder: httptest.NewRecorder()}
		answered := &answeredWriter{ResponseWriter: below}
		// A LimitedReader has no WriteTo, so io.Copy asks the writer for its ReadFrom.
		copied, err := io.Copy(answered, io.LimitReader(strings.NewReader("document"), 8))
		if err != nil || copied != 8 {
			t.Fatalf("io.Copy into the answered writer = %d, %v, want 8 bytes", copied, err)
		}
		if below.reads != 1 || below.Body.String() != "document" || !answered.wrote {
			t.Errorf("the writer below was handed %d bodies and holds %q, and the layer noted wrote = %t; want one body, %q and true",
				below.reads, below.Body.String(), answered.wrote, "document")
		}
	})
	t.Run("a writer below that has none is written to", func(t *testing.T) {
		t.Parallel()
		below := httptest.NewRecorder()
		answered := &answeredWriter{ResponseWriter: below}
		copied, err := io.Copy(answered, io.LimitReader(strings.NewReader("document"), 8))
		if err != nil || copied != 8 {
			t.Fatalf("io.Copy into the answered writer = %d, %v, want 8 bytes", copied, err)
		}
		if below.Body.String() != "document" || !answered.wrote {
			t.Errorf("the writer below holds %q and the layer noted wrote = %t; want %q and true", below.Body.String(), answered.wrote, "document")
		}
	})
}
