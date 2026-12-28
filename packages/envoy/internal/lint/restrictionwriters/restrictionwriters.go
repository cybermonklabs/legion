package restrictionwriters

import (
	"go/ast"
	"go/token"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

var Analyzer = &analysis.Analyzer{
	Name:     "restrictionwriters",
	Doc:      "reports a statement of a non-test file that writes a project's visibility or a person's member kind in a function that does not call store.RequireRowSecurity, where restrictionwriters.Exempt does not name the file, and an entry of Exempt whose file holds no such statement",
	Requires: []*analysis.Analyzer{sqltext.Analyzer},
	Run:      run,
}

// Exempt names the files that write one of the two columns without asking whether row security is on, each with why
// nothing is hidden from somebody too early by it.
var Exempt = map[string]string{
	"cmd/dispatch-seed/write_core.go":                                  "it seeds a database that serves nobody yet",
	"internal/dispatch/store/storetest/issuelistseed/issuelistseed.go": "it seeds a test's database",
	"internal/dispatch/store/storetest/request_calls.go":               "it seeds a test's database",
	"internal/dispatch/store/storetest/request_plans.go":               "it seeds a test's database",
	"loadtest/seedissuelists.go":                                       "it seeds the database of a load test",
}

const asks = "RequireRowSecurity"

// An insert that names no columns fills them all.
var writes = regexp.MustCompile(writesOf("projects", "visibility") + `|` + writesOf("people", "member_kind"))

func writesOf(table, column string) string {
	named := sqltext.TablePattern(table)
	return `\binsert\s+into\s+` + named + `(?:\s+as\s+\w+)?\s*(?:\([^)]*\b` + column + `\b|(?:select|values|table)\b)` +
		`|\bupdate\s+(?:only\s+)?` + named + `(?:\s+(?:as\s+)?\w+)?\s+set\b(?:.*,)?\s*` + column + `\s*=`
}

func run(pass *analysis.Pass) (any, error) {
	folded := pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
	held := map[string]bool{}
	for _, file := range folded.Files {
		if file.Test {
			continue
		}
		site, ok := report.SiteOf(pass, file.Syntax.Package)
		if !ok {
			continue
		}
		for _, statement := range file.Statements() {
			if !writes.MatchString(statement.Text) {
				continue
			}
			if _, exempt := Exempt[site.Path]; exempt {
				held[site.Path] = true
				continue
			}
			if !asksAround(file.Syntax, statement.Expr.Pos()) {
				report.Reportf(pass, statement.Expr.Pos(), "a write of a project's visibility or a person's member kind in a function that does not call store.%s: %q. "+
					"A project that is created or made private, or a person who is limited, while a request can still run without the row policies stays readable to that request: "+
					"ask in the same function, before any other lock, or name the file in restrictionwriters.Exempt with the reason", asks, statement.Text)
			}
		}
	}
	within, ok := strings.CutPrefix(pass.Pkg.Path(), report.ModulePath+"/")
	if !ok {
		return nil, nil
	}
	for _, exempt := range slices.Sorted(maps.Keys(Exempt)) {
		if path.Dir(exempt) == within && !held[exempt] {
			report.Absence(pass, token.NoPos, "%s, which restrictionwriters.Exempt names, writes neither column that the rule can see: drop the entry, or move it with the statement", exempt)
		}
	}
	return nil, nil
}

func asksAround(file *ast.File, at token.Pos) bool {
	for _, declared := range file.Decls {
		function, ok := declared.(*ast.FuncDecl)
		if !ok || at < function.Pos() || at >= function.End() {
			continue
		}
		found := false
		ast.Inspect(function, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok {
				switch called := call.Fun.(type) {
				case *ast.Ident:
					found = found || called.Name == asks
				case *ast.SelectorExpr:
					found = found || called.Sel.Name == asks
				}
			}
			return !found
		})
		return found
	}
	return false
}
