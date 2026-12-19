// Package deletedwriters holds the rule that the two writers of a second copy of an ask's answer
// stay undeclared, and that the two functions kept beside them stay declared.
//
// An answer is held once, on the ask node (cmd/dispatch/one_answer_test.go,
// TestAnAnswerIsHeldOnceOnTheAskNode, holds a whole release of it end to end). No function holds a
// second copy of it on the ask's block, so neither package internal/dispatch/docs nor
// internal/dispatch/pmdoc declares a function or method named setAskServerAttributes or
// IsAnswerAttribute, the two writers that held one. Two functions stay beside them:
// rollWindowAskAttributes (internal/dispatch/docs/ask_roll_window.go), which keeps the block's
// copy in step with the asks row while two builds serve, so it opens with its fleet guard,
// `if !<ident> { return nil }`, and returns nothing on a fleet of one build; and
// restoresApprovedText (internal/dispatch/docs/approval_carry.go). Either may be declared in docs
// or in pmdoc.
//
// The rule reads the non-test files of the two packages. Package pmdoc gives the pass of docs,
// which imports it, the kept functions it declares as a fact, so the pass of docs judges whether
// either package declares each.
package deletedwriters

import (
	"go/ast"
	"go/token"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Analyzer reports a declaration of a deleted writer of an ask's answer in docs or pmdoc, a
// rollWindowAskAttributes that does not open with its fleet guard, and a kept function neither
// package declares.
var Analyzer = &analysis.Analyzer{
	Name:      "deletedwriters",
	Doc:       "reports a declaration of setAskServerAttributes or IsAnswerAttribute in a non-test file of internal/dispatch/docs or internal/dispatch/pmdoc, a rollWindowAskAttributes that does not open with `if !<ident> { return nil }`, and a rollWindowAskAttributes or restoresApprovedText that neither package declares",
	Run:       run,
	FactTypes: []analysis.Fact{new(keptFunctions)},
}

const (
	// docsPackage and pmdocPackage are the two packages the rule reads; docs imports pmdoc.
	docsPackage  = "github.com/sjawhar/envoy/internal/dispatch/docs"
	pmdocPackage = "github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	// rollWindow is the kept roll-window helper, which opens with its fleet guard, and
	// approvedText the other kept function.
	rollWindow   = "rollWindowAskAttributes"
	approvedText = "restoresApprovedText"
)

// deleted are the two writers of an ask's answer that docs and pmdoc no longer declare.
var deleted = []string{"setAskServerAttributes", "IsAnswerAttribute"}

// keptFunctions is the fact package pmdoc exports when it declares a kept function: their names,
// sorted.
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

// opensWithFleetGuard is whether function's first statement is `if !<ident> { return nil }`.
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
