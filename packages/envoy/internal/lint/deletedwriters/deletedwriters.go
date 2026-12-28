package deletedwriters

import (
	"go/ast"
	"go/token"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/internal/report"
)

var Analyzer = &analysis.Analyzer{
	Name:      "deletedwriters",
	Doc:       "reports a declaration of setAskServerAttributes or IsAnswerAttribute in a non-test file of internal/dispatch/docs or internal/dispatch/pmdoc, a rollWindowAskAttributes that does not open with `if !<ident> { return nil }`, and a rollWindowAskAttributes or restoresApprovedText that neither package declares",
	Run:       run,
	FactTypes: []analysis.Fact{new(keptFunctions)},
}

const (
	docsPackage  = "github.com/sjawhar/envoy/internal/dispatch/docs"
	pmdocPackage = "github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	rollWindow   = "rollWindowAskAttributes"
	approvedText = "restoresApprovedText"
)

var deleted = []string{"setAskServerAttributes", "IsAnswerAttribute"}

type keptFunctions struct {
	Names []string
}

func (*keptFunctions) AFact() {}

func (k *keptFunctions) String() string { return "kept " + strings.Join(k.Names, ", ") }

func run(pass *analysis.Pass) (any, error) {
	path := pass.Pkg.Path()
	if path != docsPackage && path != pmdocPackage {
		return nil, nil
	}
	var kept []string
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			continue
		}
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok {
				continue
			}
			name := function.Name.Name
			switch {
			case slices.Contains(deleted, name):
				report.Reportf(pass, function.Name.Pos(), "%s declares %s, a writer of a second copy of an ask's answer that dispatch://INFRA-5570 deleted: an answer is held once, on the ask node",
					pass.Pkg.Name(), name)
			case name == rollWindow:
				kept = append(kept, name)
				if !opensWithFleetGuard(function) {
					report.Reportf(pass, function.Name.Pos(), "%s does not open with its fleet guard, `if !<ident> { return nil }`: the roll-window helper keeps the copy in step with the asks row while two builds serve, and returns nothing on a fleet of one build",
						name)
				}
			case name == approvedText:
				kept = append(kept, name)
			}
		}
	}
	slices.Sort(kept)
	kept = slices.Compact(kept)
	if path == pmdocPackage {
		if len(kept) > 0 {
			pass.ExportPackageFact(&keptFunctions{Names: kept})
		}
		return nil, nil
	}
	for _, imported := range pass.Pkg.Imports() {
		var fact keptFunctions
		if imported.Path() == pmdocPackage && pass.ImportPackageFact(imported, &fact) {
			kept = append(kept, fact.Names...)
		}
	}
	if !slices.Contains(kept, rollWindow) {
		report.Absence(pass, token.NoPos, "neither docs nor pmdoc declares %s, the roll-window helper that keeps the copy in step with the asks row while two builds serve and returns nothing on a fleet of one build",
			rollWindow)
	}
	if !slices.Contains(kept, approvedText) {
		report.Absence(pass, token.NoPos, "neither docs nor pmdoc declares %s, which dispatch://INFRA-5570 kept", approvedText)
	}
	return nil, nil
}

func opensWithFleetGuard(function *ast.FuncDecl) bool {
	if function.Body == nil || len(function.Body.List) == 0 {
		return false
	}
	guard, ok := function.Body.List[0].(*ast.IfStmt)
	if !ok || len(guard.Body.List) != 1 {
		return false
	}
	not, ok := guard.Cond.(*ast.UnaryExpr)
	if !ok || not.Op != token.NOT {
		return false
	}
	if _, ok := not.X.(*ast.Ident); !ok {
		return false
	}
	returned, ok := guard.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(returned.Results) != 1 {
		return false
	}
	nothing, ok := returned.Results[0].(*ast.Ident)
	return ok && nothing.Name == "nil"
}
