// Package routefacts holds the rule that no table outside the route files of the Dispatch
// server's package api is keyed by an /api/v2 route: no key of a composite literal in a non-test
// file of internal/dispatch/api that is no route file (internal/dispatch/routefile.Is) reads as
// "<method> /api/v2", alone or with a path after it, for the method GET, POST, PUT, PATCH or
// DELETE.
//
// Every fact of an /api/v2 route is a field of its own row file, route_api_v2_<path>+<method>.go,
// so two changes that add different routes edit no line in common, where a table outside the row
// files keyed by route is one every route addition edits. A key is read by its value, as package
// sqltext folds a string expression: a literal, a constant or a package-level string variable of
// the module, or a + of them, with the string literals of an operand it cannot read in that
// operand's place; and beside them the Method constants of net/http that a key of the package is
// spelled with (http.MethodGet + " /api/v2/asks"), which are no constants of the module. A
// variable of another package of the module written from one is read through the fact its own
// package's pass exports of it, as the deleted test read every package's constants and variables
// with those methods among them.
package routefacts

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/dispatch/routefile"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// Analyzer reports each key of a table outside the route files of package api that names an
// /api/v2 route.
var Analyzer = &analysis.Analyzer{
	Name:      "routefacts",
	Doc:       "reports a key of a composite literal in a file of internal/dispatch/api that is no route file, whose value names an /api/v2 route",
	Requires:  []*analysis.Analyzer{sqltext.Analyzer},
	Run:       run,
	FactTypes: []analysis.Fact{new(methodText)},
}

// modulePath is the import path of the module whose packages export methodText.
const modulePath = "github.com/sjawhar/envoy"

// methodText is the text of an exported package-level variable of the module as a key reads it,
// where that differs from the text package sqltext gives it because the value reads a Method
// constant of net/http: a key of package api that names the variable is read through it.
type methodText struct {
	Text string
}

func (*methodText) AFact() {}

func (f *methodText) String() string { return strconv.Quote(f.Text) }

// v2RouteKey is a key that names an /api/v2 route the way a table of routes keys one.
var v2RouteKey = regexp.MustCompile(`^(GET|POST|PUT|PATCH|DELETE) /api/v2(/|$)`)

// httpMethods are the constants of net/http a key of the package is spelled with.
var httpMethods = map[string]bool{"MethodGet": true, "MethodPost": true, "MethodPut": true, "MethodPatch": true, "MethodDelete": true}

func run(pass *analysis.Pass) (any, error) {
	if path := pass.Pkg.Path(); path != modulePath && !strings.HasPrefix(path, modulePath+"/") {
		return nil, nil
	}
	keys := &keyReader{pass: pass, folded: pass.ResultOf[sqltext.Analyzer].(*sqltext.Result), values: map[*types.Var]ast.Expr{}}
	var declared []*types.Var
	for _, file := range pass.Files {
		for _, declaration := range file.Decls {
			general, ok := declaration.(*ast.GenDecl)
			if !ok || general.Tok != token.VAR {
				continue
			}
			for _, spec := range general.Specs {
				value := spec.(*ast.ValueSpec)
				if len(value.Names) != len(value.Values) {
					continue
				}
				for index, name := range value.Names {
					if object, ok := pass.TypesInfo.Defs[name].(*types.Var); ok {
						keys.values[object] = value.Values[index]
						declared = append(declared, object)
					}
				}
			}
		}
	}
	// Another package can name only an exported variable, and reads it as sqltext folds it unless
	// a fact says otherwise.
	for _, object := range declared {
		if !object.Exported() {
			continue
		}
		text, ok := keys.text(keys.values[object])
		if !ok {
			continue
		}
		if folded, ok := keys.folded.Text(keys.values[object]); !ok || folded != text {
			pass.ExportObjectFact(object, &methodText{Text: text})
		}
	}
	if pass.Pkg.Path() != routes.APIPackage {
		return nil, nil
	}
	for _, file := range keys.folded.Files {
		if file.Test || routefile.Is(filepath.Base(file.Name)) {
			continue
		}
		ast.Inspect(file.Syntax, func(node ast.Node) bool {
			pair, ok := node.(*ast.KeyValueExpr)
			if !ok {
				return true
			}
			if key, ok := keys.text(pair.Key); ok && v2RouteKey.MatchString(key) {
				report.Reportf(pass, pair.Key.Pos(), "a key of a table outside the route files names the /api/v2 route %q: move the fact into a field of its route's row, in its row file", key)
			}
			return true
		})
	}
	return nil, nil
}

// keyReader reads the value of a key.
type keyReader struct {
	pass   *analysis.Pass
	folded *sqltext.Result
	// values is the value of each package-level variable of the package declared one name to one
	// value, which a key's value is read through where it names one.
	values map[*types.Var]ast.Expr
}

// text is the value of key: a Method constant of net/http by its value, a package-level variable
// of the package by the text of its value, one of another package by the text its fact carries,
// a + chain by its operands' texts (an operand with none replaced by the string literals within
// it, padded with a space on each side), and any other expression as package sqltext folds it. Go
// refuses a package-level variable whose value reads itself, so the read of a variable's value
// ends.
func (k *keyReader) text(key ast.Expr) (string, bool) {
	switch node := key.(type) {
	case *ast.Ident:
		if text, ok := k.named(node); ok {
			return text, true
		}
	case *ast.SelectorExpr:
		if _, qualified := node.X.(*ast.Ident); qualified {
			if text, ok := k.named(node.Sel); ok {
				return text, true
			}
		}
	case *ast.BinaryExpr:
		if node.Op != token.ADD {
			return "", false
		}
		left, leftOK := k.text(node.X)
		right, rightOK := k.text(node.Y)
		if !leftOK && !rightOK {
			return "", false
		}
		if !leftOK {
			left = " " + literalsWithin(node.X) + " "
		}
		if !rightOK {
			right = " " + literalsWithin(node.Y) + " "
		}
		return left + right, true
	}
	return k.folded.Text(key)
}

// named is the value of a Method constant of net/http, the text of a package-level variable of the
// package's own, or the text of another package's variable that its methodText fact carries; false
// for any other name, which package sqltext reads.
func (k *keyReader) named(name *ast.Ident) (string, bool) {
	switch object := k.pass.TypesInfo.Uses[name].(type) {
	case *types.Const:
		if object.Pkg() != nil && object.Pkg().Path() == "net/http" && httpMethods[object.Name()] && object.Val().Kind() == constant.String {
			return constant.StringVal(object.Val()), true
		}
	case *types.Var:
		if value, ok := k.values[object]; ok {
			return k.text(value)
		}
		var fact methodText
		if k.pass.ImportObjectFact(object, &fact) {
			return fact.Text, true
		}
	}
	return "", false
}

// literalsWithin is every string literal inside an expression that has no text, joined by a
// space, as package sqltext splices it into a + chain.
func literalsWithin(expression ast.Expr) string {
	var parts []string
	ast.Inspect(expression, func(node ast.Node) bool {
		literal, ok := node.(*ast.BasicLit)
		if ok && literal.Kind == token.STRING {
			if text, err := strconv.Unquote(literal.Value); err == nil {
				parts = append(parts, text)
			}
		}
		return true
	})
	return strings.Join(parts, " ")
}
