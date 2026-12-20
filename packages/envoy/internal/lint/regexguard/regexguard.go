// Package regexguard holds the rule that every regular expression of package
// internal/dispatch/specform is built through its guard, wordRegexp
// (internal/dispatch/specform/rules.go).
//
// The reference rules of the spec form read each form of a name as a whole word, and a word only
// as wordClass reads one: a letter, a mark, a decimal digit or connector punctuation of any script.
// The notions of a word of the regular expressions themselves (\w, \b, [:word:]) read ASCII only,
// so a form that held one would join "x" to an ASCII word and not to a word of another script.
// wordRegexp refuses a pattern that holds such a notion; a pattern built anywhere else is never
// read by it. So no non-test file of specform calls, or names as a value, a function of package
// regexp that takes a pattern (Compile, CompilePOSIX, MustCompile, MustCompilePOSIX, Match,
// MatchReader, MatchString) outside wordRegexp, and none imports regexp into its own names (a dot
// import), since a call through it names no package. A function of regexp that takes text and
// makes no pattern, such as QuoteMeta, is not one. A file is read by the name it gives the
// package: regexp, or the name its import declares.
//
// wordRegexp itself must call one, or the rule reads no guard: a package whose wordRegexp calls
// none, or that has no wordRegexp, is reported too.
package regexguard

import (
	"go/ast"
	"go/token"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Analyzer reports each use of a function of package regexp that takes a pattern outside
// wordRegexp in a non-test file of specform, each dot import of regexp there, and a wordRegexp
// that calls none.
var Analyzer = &analysis.Analyzer{
	Name: "regexguard",
	Doc:  "reports, in a non-test file of internal/dispatch/specform, a use of a function of regexp that takes a pattern outside wordRegexp, a dot import of regexp, and a wordRegexp that builds no pattern",
	Run:  run,
}

const (
	// specformPackage is the package whose files the rule reads.
	specformPackage = "github.com/sjawhar/envoy/internal/dispatch/specform"
	// guard is the one function that builds the package's patterns.
	guard = "wordRegexp"
)

// patternFunctions is each function of package regexp that takes a pattern. QuoteMeta takes text
// and makes none, so it is not one.
var patternFunctions = []string{"Compile", "CompilePOSIX", "MustCompile", "MustCompilePOSIX", "Match", "MatchReader", "MatchString"}

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() != specformPackage {
		return nil, nil
	}
	inside := 0
	guardAt := token.NoPos
	read := false
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			continue
		}
		read = true
		for _, declaration := range file.Decls {
			if function, ok := declaration.(*ast.FuncDecl); ok && function.Recv == nil && function.Name.Name == guard {
				guardAt = function.Pos()
			}
		}
		name, dot := regexpName(file)
		if dot != nil {
			report.Reportf(pass, dot.Pos(), `import . "regexp" builds a pattern through a name of no package, which the guard cannot read: import regexp under its name and build each pattern through %s`, guard)
			continue
		}
		if name == "" {
			continue
		}
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			isGuard := ok && function.Recv == nil && function.Name.Name == guard
			ast.Inspect(declaration, func(node ast.Node) bool {
				selector, ok := node.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if qualifier, ok := selector.X.(*ast.Ident); !ok || qualifier.Name != name || !slices.Contains(patternFunctions, selector.Sel.Name) {
					return true
				}
				if isGuard {
					inside++
				} else {
					report.Reportf(pass, selector.Pos(), "%s.%s builds a pattern outside %s, which refuses a notion of a word other than wordClass: build each pattern through %s",
						name, selector.Sel.Name, guard, guard)
				}
				return true
			})
		}
	}
	if read && inside == 0 {
		report.Absence(pass, guardAt, "%s builds no pattern through a function of package regexp, so the rule reads no guard: each regular expression of the package is built through %s, which calls regexp.MustCompile", guard, guard)
	}
	return nil, nil
}

// regexpName is the name file gives package regexp: regexp, or the name its import declares, or
// "" where it does not import it. dot is the first import of regexp into the file's own names,
// where it has one.
func regexpName(file *ast.File) (name string, dot *ast.ImportSpec) {
	for _, spec := range file.Imports {
		if spec.Path.Value != `"regexp"` {
			continue
		}
		name = "regexp"
		if spec.Name != nil {
			name = spec.Name.Name
		}
		if name == "." {
			return "", spec
		}
	}
	return name, nil
}
