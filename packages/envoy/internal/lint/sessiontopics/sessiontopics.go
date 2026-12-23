package sessiontopics

import (
	"go/ast"
	"go/token"
	"path/filepath"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

const (
	outbox        = report.ModulePath + "/internal/dispatch/outbox"
	contractsPath = report.ModulePath + "/internal/contracts"
)

// Analyzer reports agent subject construction outside the guarded builder and the paths
// that compare subjects, parse routes or forward to a registered holder.
var Analyzer = &analysis.Analyzer{
	Name: "sessiontopics",
	Doc:  "reports direct agent subject construction outside the outbox's guarded builder",
	Run:  run,
}

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() != outbox {
		return nil, nil
	}
	for _, file := range pass.Files {
		name := filepath.Base(pass.Fset.Position(file.Pos()).Filename)
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		for _, decl := range file.Decls {
			var allowance string
			var remaining int
			if fn, ok := decl.(*ast.FuncDecl); ok {
				allowance, remaining = allowedArgument(name, fn.Name.Name)
			}
			ast.Inspect(decl, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok && remaining > 0 &&
					functionNamed(pass, call.Fun, contractsPath, "LegacyAgentSubject") &&
					len(call.Args) == 1 && selectorPath(call.Args[0]) == allowance {
					remaining--
					return false
				}
				if buildsAgentSubject(pass, node) {
					report.Reportf(pass, node.Pos(), "build direct agent subjects through addDirectSession")
					return false
				}
				return true
			})
		}
	}
	return nil, nil
}

func allowedArgument(file, function string) (string, int) {
	switch file + ":" + function {
	case "publisher.go:addDirectSession":
		return "sessionID", 2
	case "mentions.go:routeTopic":
		return "parsed.ID", 1
	case "mentions.go:ofASessionsOwnTopic":
		return "c.key", 1
	case "batch.go:key":
		return "d.forward.holder", 1
	case "role.go:forward":
		return "f.holder", 1
	}
	return "", 0
}

func selectorPath(expr ast.Expr) string {
	switch x := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		if parent := selectorPath(x.X); parent != "" {
			return parent + "." + x.Sel.Name
		}
	}
	return ""
}

func functionNamed(pass *analysis.Pass, expr ast.Expr, pkg, name string) bool {
	var id *ast.Ident
	switch x := ast.Unparen(expr).(type) {
	case *ast.Ident:
		id = x
	case *ast.SelectorExpr:
		id = x.Sel
	}
	obj := pass.TypesInfo.Uses[id]
	return obj != nil && obj.Pkg() != nil && obj.Pkg().Path() == pkg && obj.Name() == name
}

func buildsAgentSubject(pass *analysis.Pass, node ast.Node) bool {
	switch expr := node.(type) {
	case *ast.Ident:
		return functionNamed(pass, expr, contractsPath, "AgentSubject") ||
			functionNamed(pass, expr, contractsPath, "LegacyAgentSubject")
	case *ast.CallExpr:
		if functionNamed(pass, expr.Fun, "fmt", "Sprintf") {
			for _, arg := range expr.Args {
				if constantStartsWithPrefix(pass, arg) {
					return true
				}
			}
		}
	case *ast.BinaryExpr:
		return expr.Op == token.ADD && constantStartsWithPrefix(pass, expr.X)
	case *ast.BasicLit:
		return expr.Kind == token.STRING && constantStartsWithPrefix(pass, expr)
	}
	return false
}

func constantStartsWithPrefix(pass *analysis.Pass, expr ast.Expr) bool {
	value, ok := astread.StringValue(pass, expr)
	return ok && strings.HasPrefix(value, contracts.AgentTopicPrefix)
}
