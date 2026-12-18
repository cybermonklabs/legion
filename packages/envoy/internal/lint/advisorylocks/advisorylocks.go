// Package advisorylocks holds the rule that every Dispatch advisory lock is taken through the
// advisory lock registry (internal/dispatch/store/advisorystore): its row names the lock's class
// in the lock order, its keys and their capture, and its take times the wait and the hold, so a
// lock taken around it is unordered, untimed and unrecorded.
//
// In a non-test Go file of the Dispatch server (internal/dispatch and cmd/dispatch, test support
// such as storetest included) outside the registry, the rule reports a string literal that names
// a Postgres advisory lock function (pg_advisory_*, pg_try_advisory_*, in any case) or calls a
// SQL function of the migrations that takes an advisory lock (SQLFunctions), whose take the
// registry's row lists in advisorystore.SQLFunctions. It reads literals, not whole expressions:
// a literal in a concatenation or a fmt.Sprintf argument is read where it stands, and a name
// split in the middle of a word is a review matter. A comment is no literal, and a test file of
// the server holds its own fixtures' locks.
package advisorylocks

import (
	"go/ast"
	"go/token"
	"path"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Analyzer reports each string literal of a non-test file of the Dispatch server outside the
// registry that spells an advisory lock.
var Analyzer = &analysis.Analyzer{
	Name: "advisorylocks",
	Doc:  "reports a string literal of a non-test Go file of internal/dispatch or cmd/dispatch, outside the advisory lock registry internal/dispatch/store/advisorystore, that names a pg_advisory or pg_try_advisory function or calls a SQL function that takes an advisory lock (advisorylocks.SQLFunctions)",
	Run:  run,
}

// SQLFunctions is every SQL function the migrations define that takes an advisory lock, sorted:
// the keys of advisorystore.SQLFunctions, which the registry's
// TestTheAdvisoryLocksAnalyzerListsEachSQLFunction holds this list to. go vet gives an analyzer
// no file of another package, so the rule reads the names here.
var SQLFunctions = []string{
	"delivery_change_log",
	"delivery_changes_drain",
	"meaning_vectors_embedding_clear_stmt",
	"meaning_vectors_embedding_delete_stmt",
	"meaning_vectors_fill_batch",
	"meaning_vectors_sync",
	"owner_lock",
	"owner_lock_fleet",
	"owner_lock_legacy_arrival",
	"owner_lock_legacy_registration",
	"priority_members_lock",
	"priority_members_lock_shared",
}

// spelling matches an advisory lock function of Postgres, or a call of a function of SQLFunctions.
var spelling = regexp.MustCompile(`(?i)pg_(?:try_)?advisory|\b(?:` + strings.Join(SQLFunctions, "|") + `)\s*\(`)

// Spells reports whether text names an advisory lock function of Postgres or calls a function of
// SQLFunctions.
func Spells(text string) bool { return spelling.MatchString(text) }

// registry is the advisory lock registry, the one package whose files may spell a lock.
const registry = "internal/dispatch/store/advisorystore"

// inScope reports whether rel, a module-relative path of a non-test Go file, is one the rule reads:
// a file of the Dispatch server outside the registry.
func inScope(rel string) bool {
	return (strings.HasPrefix(rel, "internal/dispatch/") || strings.HasPrefix(rel, "cmd/dispatch/")) && path.Dir(rel) != registry
}

func run(pass *analysis.Pass) (any, error) {
	for _, file := range pass.Files {
		at, ok := report.SiteOf(pass, file.Package)
		if !ok || strings.HasSuffix(at.Path, "_test.go") || !inScope(at.Path) {
			continue
		}
		for _, declaration := range file.Decls {
			switch declaration := declaration.(type) {
			case *ast.FuncDecl:
				scan(pass, declaration, declaration.Name.Name)
			case *ast.GenDecl:
				for _, spec := range declaration.Specs {
					switch spec := spec.(type) {
					case *ast.ValueSpec:
						scanValue(pass, spec)
					case *ast.TypeSpec:
						scan(pass, spec, spec.Name.Name)
					default:
						scan(pass, spec, "package "+pass.Pkg.Name())
					}
				}
			}
		}
	}
	return nil, nil
}

// scanValue scans a package-level value: each value under its own name where each name has one,
// and a type, or a single value given to several names, under every name it applies to.
func scanValue(pass *analysis.Pass, spec *ast.ValueSpec) {
	names := make([]string, len(spec.Names))
	for index, name := range spec.Names {
		names[index] = name.Name
	}
	enclosing := strings.Join(names, ", ")
	if len(spec.Values) != len(spec.Names) {
		scan(pass, spec, enclosing)
		return
	}
	for index, value := range spec.Values {
		scan(pass, value, names[index])
	}
	if spec.Type != nil {
		scan(pass, spec.Type, enclosing)
	}
}

// scan reports each string literal under node that spells an advisory lock, naming enclosing, the
// declaration that holds it: at the match itself in a raw literal, whose text is its source, and
// at the literal in any other.
func scan(pass *analysis.Pass, node ast.Node, enclosing string) {
	ast.Inspect(node, func(visited ast.Node) bool {
		literal, ok := visited.(*ast.BasicLit)
		if !ok || literal.Kind != token.STRING {
			return true
		}
		text, err := strconv.Unquote(literal.Value)
		if err != nil {
			return false
		}
		match := spelling.FindStringIndex(text)
		if match == nil {
			return false
		}
		at := literal.Pos()
		if strings.HasPrefix(literal.Value, "`") {
			at += token.Pos(1 + match[0])
		}
		report.Reportf(pass, at, "%s spells an advisory lock outside the registry (%s): %q. Take the lock through its row's take in the registry, adding a row where none takes it",
			enclosing, registry, text)
		return false
	})
}
