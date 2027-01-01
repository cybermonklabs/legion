//go:build testhooks

package legion_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

// daemonDirectReplies is the one route that the client writes to and Dispatch does not serve. It needs
// a row once Dispatch does.
const daemonDirectReplies = "POST /api/v2/comments/{id}/direct-replies"

// daemonClientWrites is each route that the Legion daemon's client sends a write to. It reads the
// routes of documentedCalls, where the daemon's own tests hold each method of the client to the
// requests that it sends and to Dispatch's document.
func daemonClientWrites(t *testing.T) map[string]bool {
	t.Helper()
	const source = "../../../../../../daemon/internal/dispatch/api_calls_test.go"
	file, err := parser.ParseFile(token.NewFileSet(), source, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("read the calls of the daemon's client: %v", err)
	}
	writes := map[string]bool{}
	ast.Inspect(file, func(node ast.Node) bool {
		field, _ := node.(*ast.KeyValueExpr)
		if field == nil {
			return true
		}
		name, _ := field.Key.(*ast.Ident)
		routes, listed := field.Value.(*ast.CompositeLit)
		if name == nil || name.Name != "routes" || !listed {
			return true
		}
		for _, element := range routes.Elts {
			literal, plain := element.(*ast.BasicLit)
			if !plain {
				t.Fatalf("%s names a route by another expression than a string", source)
			}
			route, err := strconv.Unquote(literal.Value)
			if err != nil {
				t.Fatalf("read the route %s: %v", literal.Value, err)
			}
			if !strings.HasPrefix(route, http.MethodGet+" ") {
				writes[route] = true
			}
		}
		return false
	})
	if len(writes) == 0 {
		t.Fatalf("%s names no route that the daemon's client writes to", source)
	}
	return writes
}
