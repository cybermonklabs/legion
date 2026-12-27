package sessiontopics

import (
	"go/ast"
	"go/token"
	"path/filepath"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

type retainedForm struct {
	builder   string
	argument  string
	remaining int
	owner     string
}

var retainedForms = map[string][]retainedForm{
	"internal/dispatch/api/subscribers.go:issueSubscriberBase":        {{"LegacyDispatchIssueSubject", "key", 1, "subscriber read"}},
	"internal/dispatch/api/message_queue_publish.go:queuedEnvelope":   {{"AgentSendEnvelope", "input.TargetSession", 1, "INFRA-9529"}},
	"cmd/dispatch-seed/write_deliveries.go:writeDeliveries":           {{"LegacyAgentSubject", "session", 1, "INFRA-9529"}},
	"internal/dispatch/sessionanswers/sessionanswers.go:sessionForms": {{"LegacyAgentSubject", "session", 1, "recorded-name reader"}},
	"internal/dispatch/subjectnames/subjectnames.go:AgentForms":       {{"LegacyAgentSubject", "session", 1, "recorded-name reader"}},
}

func projectForms(pass *analysis.Pass) {
	pkg := pass.Pkg.Path()
	if !strings.HasPrefix(pkg, report.ModulePath+"/internal/dispatch/") && pkg != report.ModulePath+"/cmd/dispatch" && pkg != report.ModulePath+"/cmd/dispatch-seed" {
		return
	}
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.Position(file.Pos()).Filename, "_test.go") {
			continue
		}
		for _, decl := range file.Decls {
			function := ""
			if fn, ok := decl.(*ast.FuncDecl); ok {
				function = fn.Name.Name
			}
			relative := strings.TrimPrefix(pkg, report.ModulePath+"/") + "/" + filepath.Base(pass.Fset.Position(file.Pos()).Filename)
			site := relative + ":" + function
			allowances := append([]retainedForm(nil), retainedForms[site]...)
			ast.Inspect(decl, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok {
					for index := range allowances {
						allowed := &allowances[index]
						if allowed.remaining > 0 && len(call.Args) > 0 && selectorPath(call.Args[0]) == allowed.argument &&
							symbolNamed(pass, call.Fun, contractsPath, allowed.builder) {
							allowed.remaining--
							return false
						}
					}
				}
				if id, ok := node.(*ast.Ident); ok {
					switch {
					case symbolNamed(pass, id, contractsPath, "LegacyDispatchIssueSubject"):
						report.Reportf(pass, id.Pos(), "use the project-token issue builder for publication")
					case symbolNamed(pass, id, contractsPath, "AgentSendEnvelope"):
						report.Reportf(pass, id.Pos(), "retain AgentSendEnvelope only at the INFRA-9529 queued publication site")
					case pkg != outbox && symbolNamed(pass, id, contractsPath, "LegacyAgentSubject"):
						report.Reportf(pass, id.Pos(), "retain LegacyAgentSubject only at inventoried readers, matching keys and INFRA-9529 publication sites")
					}
				}
				if binary, ok := node.(*ast.BinaryExpr); ok && binary.Op == token.ADD && !retainedRoleKey(site) &&
					(symbolNamed(pass, binary.X, contractsPath, "RoleTopicPrefix") || rolePrefix(pass, binary.X)) {
					report.Reportf(pass, binary.Pos(), "use the project-token role builder for publication")
					return false
				}
				return true
			})
		}
	}
}

func retainedRoleKey(site string) bool {
	switch site {
	case "internal/dispatch/outbox/intents.go:intentKey",
		"internal/dispatch/outbox/publisher.go:owedKeys",
		"internal/dispatch/subjectnames/subjectnames.go:OldForm",
		"internal/dispatch/subjectnames/subjectnames.go:RoleForms":
		return true
	}
	return false
}

func rolePrefix(pass *analysis.Pass, expr ast.Expr) bool {
	value, ok := astread.StringValue(pass, expr)
	return ok && value == "notifications.role."
}
