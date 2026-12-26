// Package codeliterals holds the rule that no production file of internal/dispatch outside package
// apicode spells a refusal's code as a string: a const or var whose value holds a wire name apicode
// declares, a comparison with one (== or !=) and a case of one are each a second declaration of a
// code, which a rename of the code in apicode would leave behind. A refusal is written, and a
// refusal's code compared, as the apicode.Code that declares it, through Name, V1Name, ServerName
// or FrameName for its spelling. A word outside apicode that equals a wire name and is no refusal
// of Dispatch's is listed with its reason (allowed).
//
// The analyzer reads the wire names from apicode itself, which it links, rather than from a fact:
// a fact reaches only the packages that import apicode, and a package that does not, as
// githubapp does not, can still spell a code.
package codeliterals

import (
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Analyzer reports each string literal of a production file of internal/dispatch outside apicode
// that spells a wire name apicode declares where a refusal's code is spelled.
var Analyzer = &analysis.Analyzer{
	Name: "codeliterals",
	Doc:  "reports a string literal of a non-test file of internal/dispatch outside apicode that equals a wire name apicode declares and stands as the value of a const or var, an operand of == or !=, or a case of a switch, and an entry of the rule's allow list whose file holds no such literal",
	Run:  run,
}

// allowed lists the string literals of internal/dispatch's production code that equal a wire
// name apicode declares and are no refusal of Dispatch's, by file (its slash-separated path under
// internal/dispatch) and literal, each with its reason. A Dispatch refusal's code is never listed:
// it is written as the apicode.Code that declares it. An entry whose file holds no such literal
// where a code is spelled is reported at that file's package clause, so the list holds no word
// that has left the code.
var allowed = map[string]map[string]string{
	"api/going_grant.go": {
		"TOKEN_EXPIRED": "a reason a run's grant no longer names its person, one of the reasons a run stops with, and no refusal of Dispatch's",
		"TOKEN_REVOKED": "a reason a run's grant no longer names its person, one of the reasons a run stops with, and no refusal of Dispatch's",
	},
	"delivery/window_reconcile.go": {
		"NOT_FOUND": "the type of an entry of a GitHub GraphQL answer's errors, GitHub's own word and no refusal of Dispatch's",
	},
	"githubapp/file_at.go": {
		"NOT_FOUND": "the type of an entry of a GitHub GraphQL answer's errors, GitHub's own word and no refusal of Dispatch's",
	},
	"githubapp/repository_authority.go": {
		"NOT_FOUND": "the type of an entry of a GitHub GraphQL answer's errors, GitHub's own word and no refusal of Dispatch's",
	},
	"githubauthority/authority.go": {
		"INTERNAL": "a repository visibility GitHub answers, GitHub's own word and no refusal of Dispatch's",
	},
}

// wireNames is every wire name apicode declares, under every spelling a code has: the name /api/v2
// answers, the name /api/v1 answers, a server code's name and a frame code's.
var wireNames = func() map[string]bool {
	names := map[string]bool{}
	for _, code := range apicode.All() {
		for _, name := range []string{code.Name(), code.V1Name(), code.ServerName(), code.FrameName()} {
			if name != "" {
				names[name] = true
			}
		}
	}
	return names
}()

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() == report.ModulePath+"/going/agentwire" {
		for _, file := range pass.Files {
			if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
				continue
			}
			for _, decl := range file.Decls {
				group, ok := decl.(*ast.GenDecl)
				if !ok || group.Tok != token.CONST && group.Tok != token.VAR {
					continue
				}
				for _, spec := range group.Specs {
					value := spec.(*ast.ValueSpec)
					for _, name := range value.Names {
						obj := pass.TypesInfo.Defs[name]
						if obj == nil || !strings.HasPrefix(name.Name, "Code") {
							continue
						}
						basic, ok := obj.Type().Underlying().(*types.Basic)
						if ok && basic.Info()&types.IsString != 0 {
							report.Reportf(pass, name.Pos(), "agentwire.%s declares a refusal code outside apicode: use the apicode.Code that declares it", name.Name)
						}
					}
				}
			}
		}
		return nil, nil
	}
	dir, ok := judgedDir(pass.Pkg.Path())
	if !ok {
		return nil, nil
	}
	for _, file := range pass.Files {
		name := filepath.Base(pass.Fset.File(file.Pos()).Name())
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		rel := path.Join(dir, name)
		listed := allowed[rel]
		used := map[string]bool{}
		for _, spelled := range spellings(pass, file) {
			if _, ok := listed[spelled.name]; ok {
				used[spelled.name] = true
				continue
			}
			report.Reportf(pass, spelled.at, "the string %q, a wire name apicode declares, is %s outside apicode: use the apicode.Code that declares it (Name, V1Name, ServerName or FrameName for its spelling)",
				spelled.name, spelled.where)
		}
		for _, literal := range slices.Sorted(maps.Keys(listed)) {
			if !used[literal] {
				report.Reportf(pass, file.Package, "the allow list names %q in %s, which holds no such literal where a code is spelled: remove the entry", literal, rel)
			}
		}
	}
	return nil, nil
}

// judgedDir is the slash-separated directory under internal/dispatch of the package at pkgPath,
// and whether the rule judges it: every package of internal/dispatch but apicode, which declares
// the codes.
func judgedDir(pkgPath string) (string, bool) {
	if pkgPath == report.APICodePackage || strings.HasPrefix(pkgPath, report.APICodePackage+"/") {
		return "", false
	}
	dir, ok := strings.CutPrefix(pkgPath+"/", report.DispatchPrefix)
	return strings.TrimSuffix(dir, "/"), ok
}

// spelling is a string literal that holds a wire name where a refusal's code is spelled.
type spelling struct {
	at    token.Pos
	name  string
	where string
}

// spellings is each string literal of file that equals a wire name and stands as a value of a
// const or var declaration, a short one (:=) included (declaredValues), as an operand of == or !=,
// or as a case of a switch.
func spellings(pass *analysis.Pass, file *ast.File) []spelling {
	var found []spelling
	note := func(expr ast.Expr, where string) {
		lit, ok := ast.Unparen(expr).(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return
		}
		if name, err := strconv.Unquote(lit.Value); err == nil && wireNames[name] {
			found = append(found, spelling{at: lit.Pos(), name: name, where: where})
		}
	}
	ast.Inspect(file, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.ValueSpec:
			for _, value := range node.Values {
				declaredValues(pass, value, func(expr ast.Expr) { note(expr, "the value of a const or var declaration") })
			}
		case *ast.AssignStmt:
			if node.Tok == token.DEFINE {
				for _, value := range node.Rhs {
					declaredValues(pass, value, func(expr ast.Expr) { note(expr, "the value of a const or var declaration") })
				}
			}
		case *ast.BinaryExpr:
			if node.Op == token.EQL || node.Op == token.NEQ {
				note(node.X, "an operand of "+node.Op.String())
				note(node.Y, "an operand of "+node.Op.String())
			}
		case *ast.CaseClause:
			for _, expr := range node.List {
				note(expr, "a case of a switch")
			}
		}
		return true
	})
	return found
}

// declaredValues calls note with each expression that is the value a const or var declaration
// holds: the value itself, an operand of a unary operator, each element and key of a composite
// literal, and the operand of a conversion. A literal that is the argument of a call is that
// call's business, not the declaration's value, so the route table's descriptions, which name
// codes through replyQuoteDescription("reply_to_block", "INVALID_COMMENT"), are no spelling of
// one. What a func literal holds is judged where its statements stand.
func declaredValues(pass *analysis.Pass, expr ast.Expr, note func(ast.Expr)) {
	switch expr := ast.Unparen(expr).(type) {
	case *ast.BasicLit:
		note(expr)
	case *ast.UnaryExpr:
		declaredValues(pass, expr.X, note)
	case *ast.CompositeLit:
		for _, element := range expr.Elts {
			if pair, ok := element.(*ast.KeyValueExpr); ok {
				declaredValues(pass, pair.Key, note)
				declaredValues(pass, pair.Value, note)
				continue
			}
			declaredValues(pass, element, note)
		}
	case *ast.CallExpr:
		if len(expr.Args) == 1 && pass.TypesInfo.Types[expr.Fun].IsType() {
			declaredValues(pass, expr.Args[0], note)
		}
	}
}
