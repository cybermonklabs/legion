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
			var allowance [2]string
			if fn, ok := decl.(*ast.FuncDecl); ok {
				allowance = allowedArguments(name, fn.Name.Name)
			}
			var visit func(ast.Node) bool
			visit = func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok && allowance != [2]string{} &&
					symbolNamed(pass, call.Fun, contractsPath, "LegacyAgentSubject") && len(call.Args) == 1 {
					path := selectorPath(call.Args[0])
					for i, argument := range allowance {
						if argument != "" && argument == path {
							allowance[i] = ""
							return false
						}
					}
				}
				if call, ok := node.(*ast.CallExpr); ok && readsAgentPrefix(pass, call) {
					ast.Inspect(call.Args[0], visit)
					return false
				}
				if buildsAgentSubject(pass, node) {
					report.Reportf(pass, node.Pos(), "build direct agent subjects through addDirectSession")
					return false
				}
				return true
			}
			ast.Inspect(decl, visit)
		}
	}
	return nil, nil
}

func allowedArguments(file, function string) [2]string {
	switch file + ":" + function {
	case "publisher.go:addDirectSession":
		return [2]string{"sessionID", "sessionID"}
	case "mentions.go:routeTopic":
		return [2]string{"parsed.ID"}
	case "mentions.go:ofASessionsOwnTopic":
		return [2]string{"c.key"}
	case "batch.go:key":
		return [2]string{"d.forward.holder"}
	case "role.go:forward":
		return [2]string{"f.holder"}
	case "intents.go:intentKey":
		// These keys order intent relays; neither is used as a publish subject.
		return [2]string{"roleHolder", "intent.Addressee"}
	}
	return [2]string{}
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

func symbolNamed(pass *analysis.Pass, expr ast.Expr, pkg, name string) bool {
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

func readsAgentPrefix(pass *analysis.Pass, call *ast.CallExpr) bool {
	return len(call.Args) == 2 && symbolNamed(pass, call.Args[1], contractsPath, "AgentTopicPrefix") &&
		(symbolNamed(pass, call.Fun, "strings", "CutPrefix") ||
			symbolNamed(pass, call.Fun, "strings", "TrimPrefix") ||
			symbolNamed(pass, call.Fun, "strings", "HasPrefix"))
}

func buildsAgentSubject(pass *analysis.Pass, node ast.Node) bool {
	switch expr := node.(type) {
	case *ast.Ident:
		return symbolNamed(pass, expr, contractsPath, "AgentSubject") ||
			symbolNamed(pass, expr, contractsPath, "LegacyAgentSubject") ||
			symbolNamed(pass, expr, contractsPath, "AgentTopicPrefix")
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
