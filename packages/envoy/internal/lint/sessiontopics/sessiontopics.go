// Package sessiontopics keeps direct session subject construction behind the outbox's token check.
package sessiontopics

import (
	"go/ast"
	"go/constant"
	"go/token"
	"path/filepath"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

const (
	outbox    = "github.com/sjawhar/envoy/internal/dispatch/outbox"
	contracts = "github.com/sjawhar/envoy/internal/contracts"
	prefix    = "notifications.agent."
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
			if fn, ok := decl.(*ast.FuncDecl); ok && allowed(name, fn.Name.Name) {
				continue
			}
			ast.Inspect(decl, func(node ast.Node) bool {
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

func allowed(file, function string) bool {
	switch file + ":" + function {
	case "publisher.go:addDirectSession", "mentions.go:routeTopic", "mentions.go:ofASessionsOwnTopic",
		"batch.go:key", "role.go:forward":
		return true
	}
	return false
}

func buildsAgentSubject(pass *analysis.Pass, node ast.Node) bool {
	switch expr := node.(type) {
	case *ast.Ident:
		obj := pass.TypesInfo.Uses[expr]
		return obj != nil && obj.Pkg() != nil && obj.Pkg().Path() == contracts &&
			(obj.Name() == "AgentSubject" || obj.Name() == "LegacyAgentSubject")
	case *ast.BinaryExpr:
		return expr.Op == token.ADD && constantStartsWithPrefix(pass, expr.X)
	case *ast.BasicLit:
		return expr.Kind == token.STRING && constantStartsWithPrefix(pass, expr)
	}
	return false
}

func constantStartsWithPrefix(pass *analysis.Pass, expr ast.Expr) bool {
	value := pass.TypesInfo.Types[expr].Value
	return value != nil && value.Kind() == constant.String && strings.HasPrefix(constant.StringVal(value), prefix)
}
