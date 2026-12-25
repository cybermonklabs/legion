package paralleltest

import (
	"go/ast"
	"go/types"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

var Packages = []string{"internal/dispatch/mergebot"}

var Analyzer = &analysis.Analyzer{
	Name: "paralleltest",
	Doc: "reports, in a test file of a package that paralleltest.Packages lists or of its external _test package, each top-level test that neither calls t.Parallel() " +
		"as the first statement of its body nor states why it runs alone, in //nolint:paralleltest // <reason> immediately above its func line or in // Not parallel: <reason> " +
		"inside a body that calls t.Setenv or t.Chdir as a statement; a //nolint:paralleltest with no reason; and a test with either marker that calls Parallel on its own *testing.T anywhere in its body",
	Run: run,
}

func run(pass *analysis.Pass) (any, error) {
	if !listed(pass.Pkg.Path()) {
		return nil, nil
	}
	for _, file := range pass.Files {
		if !strings.HasSuffix(pass.Fset.Position(file.Package).Filename, "_test.go") {
			continue
		}
		for _, declaration := range file.Decls {
			fn, ok := declaration.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || fn.Body == nil || !testName(fn.Name.Name) {
				continue
			}
			t, ok := testingT(pass.TypesInfo, fn.Type.Params)
			if !ok {
				continue
			}
			if message := finding(pass.TypesInfo, file, fn, t); message != "" {
				report.Reportf(pass, fn.Name.Pos(), "%s %s", fn.Name.Name, message)
			}
		}
	}
	return nil, nil
}

func listed(path string) bool {
	path = strings.TrimSuffix(path, "_test")
	return slices.ContainsFunc(Packages, func(listed string) bool { return path == report.ModulePath+"/"+listed })
}

func testName(name string) bool {
	rest, ok := strings.CutPrefix(name, "Test")
	if !ok {
		return false
	}
	first, _ := utf8.DecodeRuneInString(rest)
	return rest == "" || !unicode.IsLower(first)
}

func testingT(info *types.Info, params *ast.FieldList) (t types.Object, ok bool) {
	if len(params.List) != 1 || len(params.List[0].Names) > 1 {
		return nil, false
	}
	param := params.List[0]
	pointer, isPointer := types.Unalias(info.TypeOf(param.Type)).(*types.Pointer)
	if !isPointer {
		return nil, false
	}
	named, isNamed := types.Unalias(pointer.Elem()).(*types.Named)
	if !isNamed || named.Obj().Pkg() == nil || named.Obj().Pkg().Path() != "testing" || named.Obj().Name() != "T" {
		return nil, false
	}
	if len(param.Names) == 0 {
		return nil, true
	}
	return info.Defs[param.Names[0]], true
}

func finding(info *types.Info, file *ast.File, fn *ast.FuncDecl, t types.Object) string {
	directive, reason := nolint(fn.Doc)
	note, noteReason := notParallel(file, fn.Body)
	first := fn.Body.List[:min(1, len(fn.Body.List))]
	switch {
	case (directive || note) && callsAnywhere(info, fn.Body, t, "Parallel"):
		return "says it runs alone and calls t.Parallel() on its own *testing.T, which a guard or a closure does not exempt: drop the call, or drop the marker if the test can run beside the others"
	case directive && reason == "":
		return "carries //nolint:paralleltest with no reason: write //nolint:paralleltest // <reason>, naming the call or the bound that makes the test serial"
	case directive,
		callsAsStatement(info, first, t, "Parallel"),
		note && noteReason != "" && callsAsStatement(info, fn.Body.List, t, "Setenv", "Chdir"):
		return ""
	case callsAsStatement(info, fn.Body.List, t, "Parallel"):
		return "calls t.Parallel() after another statement, so what comes before the call runs before every parallel test of the package, one at a time: " +
			"make t.Parallel() the first statement of its body (docs/testing/a-test-in-a-package-whose-tests-run-beside-each-other.md)"
	default:
		return "neither calls t.Parallel() nor states why it runs alone, so go test runs it before every parallel test of the package, one at a time: " +
			"call t.Parallel() as the first statement of its body, or put //nolint:paralleltest // <reason> immediately above its func line, " +
			"or keep // Not parallel: <reason> inside a body that calls t.Setenv or t.Chdir as a statement (docs/testing/a-test-in-a-package-whose-tests-run-beside-each-other.md)"
	}
}

func nolint(doc *ast.CommentGroup) (marked bool, reason string) {
	if doc == nil {
		return false, ""
	}
	for _, comment := range doc.List {
		directive, ok := strings.CutPrefix(comment.Text, "//nolint:")
		if !ok {
			continue
		}
		linters, explanation, _ := strings.Cut(directive, "//")
		for linter := range strings.SplitSeq(linters, ",") {
			if strings.TrimSpace(linter) == "paralleltest" {
				return true, strings.TrimSpace(explanation)
			}
		}
	}
	return false, ""
}

func notParallel(file *ast.File, body *ast.BlockStmt) (noted bool, reason string) {
	for _, group := range file.Comments {
		if group.Pos() > body.Rbrace {
			break
		}
		for _, comment := range group.List {
			if comment.Pos() < body.Lbrace || comment.End() > body.Rbrace {
				continue
			}
			if text, ok := strings.CutPrefix(comment.Text, "// Not parallel:"); ok {
				return true, strings.TrimSpace(text)
			}
		}
	}
	return false, ""
}

func callsAsStatement(info *types.Info, statements []ast.Stmt, t types.Object, methods ...string) bool {
	return slices.ContainsFunc(statements, func(statement ast.Stmt) bool {
		expression, ok := statement.(*ast.ExprStmt)
		return ok && callOn(info, expression.X, t, methods...)
	})
}

func callsAnywhere(info *types.Info, body *ast.BlockStmt, t types.Object, methods ...string) bool {
	found := false
	ast.Inspect(body, func(node ast.Node) bool {
		found = found || callOn(info, node, t, methods...)
		return !found
	})
	return found
}

func callOn(info *types.Info, node ast.Node, t types.Object, methods ...string) bool {
	call, ok := node.(*ast.CallExpr)
	if !ok || t == nil {
		return false
	}
	selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok || !slices.Contains(methods, selector.Sel.Name) {
		return false
	}
	receiver, ok := ast.Unparen(selector.X).(*ast.Ident)
	return ok && info.Uses[receiver] == t
}
