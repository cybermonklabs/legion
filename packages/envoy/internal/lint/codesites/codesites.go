// Package codesites holds the rule that each code package apicode declares is declared where the
// page of problem types reads its meaning: a package-level var of one name whose value is a call
// of a constructor, a function of the package that calls declare, in a file apicode embeds
// (declarationFiles' //go:embed directive). declare records the line its constructor was called
// from, and ProblemTypes reads the doc comment of the var that spans that line from the embedded
// file, so a code declared anywhere else has no meaning there, or another code's.
package codesites

import (
	"go/ast"
	"go/token"
	"go/types"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

// Analyzer reports each call or other naming of declare or of a constructor of package apicode
// outside the one form a code's declaration takes.
var Analyzer = &analysis.Analyzer{
	Name: "codesites",
	Doc:  "reports a call or other naming of a code's constructor in internal/dispatch/api/apicode (a function that calls declare) that is not the value of a package-level var of one name in a file declarationFiles embeds, and a call of declare outside a constructor",
	Run:  run,
}

const (
	apicodePackage = routes.APIPackage + "/apicode"
	// declareName is the function that records each code and the line its constructor was
	// called from.
	declareName = "declare"
	// embedName is the variable whose //go:embed directive names the files ProblemTypes reads a
	// code's meaning from.
	embedName = "declarationFiles"
)

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() != apicodePackage {
		return nil, nil
	}
	declare, _ := pass.Pkg.Scope().Lookup(declareName).(*types.Func)
	if declare == nil {
		report.Absence(pass, token.NoPos, "package apicode declares no function %s, so the rule cannot find where a code is declared", declareName)
		return nil, nil
	}
	patterns, ok := embedPatterns(pass.Files)
	if !ok {
		report.Absence(pass, token.NoPos, "package apicode declares no var %s with a //go:embed directive, so the rule cannot read which files the page of problem types reads a code's meaning from", embedName)
		return nil, nil
	}

	constructors := map[types.Object]bool{}
	for _, file := range pass.Files {
		for _, declaration := range file.Decls {
			fn, ok := declaration.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok && callee(pass, call) == declare {
					constructors[pass.TypesInfo.Defs[fn.Name]] = true
				}
				return true
			})
		}
	}
	if len(constructors) == 0 {
		report.Absence(pass, token.NoPos, "no function of package apicode calls %s, so the rule finds no constructor of a code", declareName)
		return nil, nil
	}
	var names []string
	for constructor := range constructors {
		names = append(names, constructor.Name())
	}
	slices.Sort(names)
	listed := strings.Join(names, ", ")

	// The names of declare and of a constructor that stand where a code is declared: declare's
	// call in a constructor's body, and a constructor's call that is the value of a package-level
	// var of one name.
	declaring := map[*ast.Ident]bool{}
	for _, file := range pass.Files {
		embedded := embeds(patterns, filepath.Base(pass.Fset.File(file.Pos()).Name()))
		for _, declaration := range file.Decls {
			switch declaration := declaration.(type) {
			case *ast.FuncDecl:
				if !constructors[pass.TypesInfo.Defs[declaration.Name]] {
					continue
				}
				ast.Inspect(declaration.Body, func(node ast.Node) bool {
					if call, ok := node.(*ast.CallExpr); ok && callee(pass, call) == declare {
						declaring[call.Fun.(*ast.Ident)] = true
					}
					return true
				})
			case *ast.GenDecl:
				if declaration.Tok != token.VAR {
					continue
				}
				for _, spec := range declaration.Specs {
					value := spec.(*ast.ValueSpec)
					if len(value.Names) != 1 || len(value.Values) != 1 {
						continue
					}
					call, ok := value.Values[0].(*ast.CallExpr)
					if !ok || !constructors[callee(pass, call)] {
						continue
					}
					declaring[call.Fun.(*ast.Ident)] = true
					if !embedded {
						report.Reportf(pass, value.Names[0].Pos(), "%s is declared in %s, which %s does not embed (//go:embed %s), so the page of problem types cannot read its meaning: declare it in a file of those",
							value.Names[0].Name, filepath.Base(pass.Fset.File(file.Pos()).Name()), embedName, strings.Join(patterns, " "))
					}
				}
			}
		}
	}

	for _, file := range pass.Files {
		ast.Inspect(file, func(node ast.Node) bool {
			ident, ok := node.(*ast.Ident)
			if !ok || declaring[ident] {
				return true
			}
			switch object := pass.TypesInfo.Uses[ident]; {
			case object == declare:
				report.Reportf(pass, ident.Pos(), "%s is named outside a constructor's call of it, so the line it records is no code's declaration: declare a code as a package-level var of one name whose value is a call of a constructor (%s)",
					declareName, listed)
			case constructors[object]:
				report.Reportf(pass, ident.Pos(), "%s, a constructor of a code, is named outside the value of a package-level var of one name, so the line %s records is no such var's and the page of problem types cannot read the code's meaning: declare the code as a package-level var of one name whose value is its call",
					ident.Name, declareName)
			}
			return true
		})
	}
	return nil, nil
}

// callee is the package-level function a call's function names by a plain identifier, or nil.
func callee(pass *analysis.Pass, call *ast.CallExpr) types.Object {
	ident, ok := call.Fun.(*ast.Ident)
	if !ok {
		return nil
	}
	fn, ok := pass.TypesInfo.Uses[ident].(*types.Func)
	if !ok || fn.Parent() != pass.Pkg.Scope() {
		return nil
	}
	return fn
}

// embedPatterns is the patterns of the //go:embed directives of the package-level var embedName,
// and whether files declare it with one.
func embedPatterns(files []*ast.File) ([]string, bool) {
	for _, file := range files {
		for _, declaration := range file.Decls {
			general, ok := declaration.(*ast.GenDecl)
			if !ok || general.Tok != token.VAR {
				continue
			}
			for _, spec := range general.Specs {
				value := spec.(*ast.ValueSpec)
				if !slices.ContainsFunc(value.Names, func(name *ast.Ident) bool { return name.Name == embedName }) {
					continue
				}
				patterns := directivePatterns(value.Doc)
				if !general.Lparen.IsValid() {
					patterns = append(patterns, directivePatterns(general.Doc)...)
				}
				return patterns, len(patterns) > 0
			}
		}
	}
	return nil, false
}

// directivePatterns is the patterns of each //go:embed line of doc, each unquoted where it is
// quoted.
func directivePatterns(doc *ast.CommentGroup) []string {
	if doc == nil {
		return nil
	}
	var patterns []string
	for _, comment := range doc.List {
		directive, ok := strings.CutPrefix(comment.Text, "//go:embed ")
		if !ok {
			continue
		}
		for _, pattern := range strings.Fields(directive) {
			if unquoted, err := strconv.Unquote(pattern); err == nil {
				pattern = unquoted
			}
			patterns = append(patterns, pattern)
		}
	}
	return patterns
}

// embeds reports whether one of patterns matches name, the base name of a file of the package.
func embeds(patterns []string, name string) bool {
	return slices.ContainsFunc(patterns, func(pattern string) bool {
		matched, err := path.Match(pattern, name)
		return err == nil && matched
	})
}
