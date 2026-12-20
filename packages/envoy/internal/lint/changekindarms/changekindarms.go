// Package changekindarms holds the rule that the live hub's classifier of a delivery change has an
// arm of its own for every kind of change: each constant of package internal/dispatch/delivery
// whose name starts ChangeKind (internal/dispatch/delivery/changes.go) is named by a case of a
// switch on <x>.Kind among the top-level statements of touchedBy or touchedByDeliveryRow in
// internal/dispatch/api/delivery_live_hub_intake.go.
//
// The two classifiers decide which open views a change in the delivery log wakes. They may share
// an arm among kinds, but a kind that neither names falls to the arm for a kind nobody declared,
// which wakes every view that reads the delivery rows: a new kind would then recompute views it
// cannot move, or, if the fallback changes, leave stale the views it can, and nothing would say
// so. The rule reports:
//
//   - each such constant that no case names, at the declaration of touchedBy, or at the package
//     clause of the package's first file where that file declares no touchedBy;
//   - an import of delivery that declares no such constant, since the rule then holds nothing.
//
// The constants are read from the scope of the delivery package the pass imports, and a case
// names one where it is a selector whose name go/types resolves to that constant: a string literal
// of the same value names none. The classifiers are the methods and plain functions of those names
// that delivery_live_hub_intake.go declares, and only a switch statement of their body's own list
// counts, not one nested in another statement. The rule is judged in package api's own pass.
package changekindarms

import (
	"go/ast"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

// Analyzer reports each ChangeKind constant of delivery that no top-level switch on a change's
// Kind in touchedBy or touchedByDeliveryRow names, and a delivery with no such constant.
var Analyzer = &analysis.Analyzer{
	Name: "changekindarms",
	Doc:  "reports a ChangeKind constant of internal/dispatch/delivery that no case of a top-level switch on <x>.Kind in touchedBy or touchedByDeliveryRow (internal/dispatch/api/delivery_live_hub_intake.go) names, and a delivery package that declares no such constant",
	Run:  run,
}

const (
	// apiPackage is the package whose classifiers the rule reads, and deliveryPackage the package
	// whose kinds they must name.
	apiPackage      = routes.APIPackage
	deliveryPackage = "github.com/sjawhar/envoy/internal/dispatch/delivery"
	// kindPrefix starts the name of each kind of change.
	kindPrefix = "ChangeKind"
	// classifierFile is the file of package api that declares the two classifiers, and
	// classifier and rowClassifier their names.
	classifierFile = "delivery_live_hub_intake.go"
	classifier     = "touchedBy"
	rowClassifier  = "touchedByDeliveryRow"
	// kindField is the field of a change whose switch the cases are read from.
	kindField = "Kind"
)

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() != apiPackage {
		return nil, nil
	}
	named := map[*types.Const]bool{}
	at := token.NoPos
	if file := astread.FileNamed(pass, classifierFile); file != nil {
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Body == nil || (function.Name.Name != classifier && function.Name.Name != rowClassifier) {
				continue
			}
			if function.Name.Name == classifier && !at.IsValid() {
				at = function.Pos()
			}
			for _, statement := range function.Body.List {
				for _, kind := range casesOnKind(pass, statement) {
					named[kind] = true
				}
			}
		}
	}

	kinds := changeKinds(pass.Pkg)
	if len(kinds) == 0 {
		report.Absence(pass, at, "package api imports no constant of %s whose name starts %s, so the rule holds %s and %s to no kind of change",
			deliveryPackage, kindPrefix, classifier, rowClassifier)
		return nil, nil
	}
	for _, kind := range kinds {
		if !named[kind] {
			report.Absence(pass, at, "delivery.%s has no explicit case in %s or %s (%s): give it an arm of a switch on the change's %s, so a new kind never falls to the arm for a kind nobody declared",
				kind.Name(), classifier, rowClassifier, classifierFile, kindField)
		}
	}
	return nil, nil
}

// casesOnKind is each constant of delivery that a case of statement names, where statement is a
// switch on <x>.Kind.
func casesOnKind(pass *analysis.Pass, statement ast.Stmt) []*types.Const {
	switchOn, ok := statement.(*ast.SwitchStmt)
	if !ok {
		return nil
	}
	tag, ok := switchOn.Tag.(*ast.SelectorExpr)
	if !ok || tag.Sel.Name != kindField {
		return nil
	}
	var kinds []*types.Const
	for _, clause := range switchOn.Body.List {
		for _, expression := range clause.(*ast.CaseClause).List {
			selector, ok := expression.(*ast.SelectorExpr)
			if !ok {
				continue
			}
			if _, qualified := selector.X.(*ast.Ident); !qualified {
				continue
			}
			kind, ok := pass.TypesInfo.Uses[selector.Sel].(*types.Const)
			if ok && kind.Pkg() != nil && kind.Pkg().Path() == deliveryPackage {
				kinds = append(kinds, kind)
			}
		}
	}
	return kinds
}

// changeKinds is each constant whose name starts ChangeKind in the scope of the delivery package
// pkg imports, sorted by name, or nil where it imports none.
func changeKinds(pkg *types.Package) []*types.Const {
	for _, imported := range pkg.Imports() {
		if imported.Path() != deliveryPackage {
			continue
		}
		var kinds []*types.Const
		for _, name := range imported.Scope().Names() {
			if kind, ok := imported.Scope().Lookup(name).(*types.Const); ok && strings.HasPrefix(name, kindPrefix) {
				kinds = append(kinds, kind)
			}
		}
		return kinds
	}
	return nil
}
