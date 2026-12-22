// Package judgelayers holds the rule that the capability route's judgeStep
// (internal/dispatch/api/capability_judge.go) calls the predicate of each wrapper routeLayers
// (internal/dispatch/api/server.go) applies, in the order a request meets the wrappers, and then
// the route's judge: a step is judged by what the write's own layers judge it by, in their order.
//
// routeLayers wraps the route's handler by one assignment of handler after another, so a request
// meets the last wrapper first; the rule reads each wrapper as the name the assignment calls, and
// each call of judgeStep's body whose name is a predicate LayerPredicates holds, or that ends in
// Refusal, as a predicate it calls. It reports a wrapper LayerPredicates holds no row for, a stop
// that gives no reason, a call of a predicate it holds no row for, and predicates called in
// another order than the wrappers'. The rule reads package api's non-test files.
package judgelayers

import (
	"go/ast"
	"go/token"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

// Analyzer reports, in package api, where judgeStep does not follow routeLayers.
var Analyzer = newAnalyzer(LayerPredicates)

func newAnalyzer(census map[string]LayerPredicate) *analysis.Analyzer {
	return &analysis.Analyzer{
		Name: "judgelayers",
		Doc: "reports, in internal/dispatch/api, a wrapper routeLayers applies that judgelayers.LayerPredicates holds no row for, a stop of it with no reason, " +
			"a predicate judgeStep calls that it holds no row for, and judgeStep calling the wrappers' predicates in another order than a request meets the wrappers",
		Run: func(pass *analysis.Pass) (any, error) { return nil, run(pass, census) },
	}
}

// LayerPredicate is what judgeStep calls in place of one wrapper of routeLayers: the predicate,
// or, for a wrapper that judges nothing a step can be asked, the reason it is a stop.
type LayerPredicate struct {
	Predicate, Stop string
}

// LayerPredicates maps each wrapper routeLayers applies to the predicate judgeStep calls in its
// place, or, for a wrapper that judges nothing a step can be asked, to the reason it is a stop.
// The route's handler, inside every wrapper, is judgeStep's judge.
var LayerPredicates = map[string]LayerPredicate{
	"drainBeforeAnswer":            {Stop: "it reads off the connection what an earlier answer left of the body; the body's bound is decodeV2Body's"},
	"varyOnDisplayTrees":           {Stop: "it adds a Vary header and refuses nothing"},
	"refuseLimitedToken":           {Predicate: "limitedTokenRefusal"},
	"asOfGate":                     {Stop: "it reads the as_of query, which the going call never sends"},
	"gateRouteScopes":              {Predicate: "routeScopeRefusal"},
	"readV2Query":                  {Stop: "it decodes the query, which the going call never sends"},
	"refuseUnstorableParameters":   {Stop: "the capability request's decoder refuses a U+0000 in any string it holds, so no step's path value holds one"},
	"resolveIDPrefixes":            {Predicate: "resolveStepPrefixes"},
	"withinSeenTarget":             {Predicate: "seenStepTarget"},
	"refuseChangedLogin":           {Stop: "it reads the Dispatch-Login header, which the going call never sends"},
	"writeNeedsASignedInPerson":    {Predicate: "signInRefusal"},
	"withinSessionScope":           {Predicate: "sessionScopeRefusal"},
	"withinProjectScope":           {Predicate: "projectScopeRefusal"},
	"gateDelegatedWrite":           {Predicate: "delegatedWriteRefusal"},
	"withinGoingRun":               {Stop: "a step is judged as the call made for no going run"},
	"readV2Body":                   {Predicate: "decodeV2Body"},
	"gateCredentialCreationStates": {Predicate: "credentialCreationStateRefusal"},
	"gateApproveOnlyStates":        {Predicate: "approveOnlyStateRefusal"},
	"gateV2Authorities":            {Predicate: "authorityRefusal"},
	"refuseUploadToAClosedIssue":   {Predicate: "closedOwnerRefusal"},
	"gateApproveOnlyAskAnswer":     {Predicate: "approveOnlyAskAnswerRefusal"},
	"keyedWrites":                  {Stop: "it reads the Idempotency-Key, which the going call never sends"},
	"readV2Upload":                 {Predicate: "decodeV2Body"},
	"nameWriteRecipients":          {Stop: "it names the write's recipients in its answer and refuses nothing"},
	"varyOnAsks":                   {Stop: "it adds a Vary header and refuses nothing"},
	"withinSeenDocument":           {Predicate: "readStepTargets"},
}

const (
	layersName = "server.routeLayers"
	judgeName  = "server.judgeStep"
	// judge is the route's judge, which judgeStep calls once every layer's predicate has passed.
	judge = "judge"
)

func run(pass *analysis.Pass, census map[string]LayerPredicate) error {
	if pass.Pkg.Path() != routes.APIPackage {
		return nil
	}
	var layers, judgeStep *ast.FuncDecl
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			continue
		}
		for _, declared := range file.Decls {
			fn, ok := declared.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			switch astread.FuncName(fn) {
			case layersName:
				layers = fn
			case judgeName:
				judgeStep = fn
			}
		}
	}
	if layers == nil || judgeStep == nil {
		report.Absence(pass, token.NoPos, "package api declares no %s or no %s, so the rule cannot tell that a step is judged as the route's layers judge its request: point the rule at the functions that apply the layers and judge a step", layersName, judgeName)
		return nil
	}
	type wrapper struct {
		name string
		at   token.Pos
	}
	var wrappers []wrapper
	ast.Inspect(layers.Body, func(visited ast.Node) bool {
		assign, ok := visited.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 {
			return true
		}
		if target, ok := assign.Lhs[0].(*ast.Ident); !ok || target.Name != "handler" {
			return true
		}
		if call, ok := assign.Rhs[0].(*ast.CallExpr); ok {
			wrappers = append(wrappers, wrapper{name: astread.CalledName(call.Fun), at: call.Pos()})
		}
		return true
	})
	// Each assignment wraps the handler so far, so a request meets the last one first.
	slices.Reverse(wrappers)
	predicates := map[string]bool{judge: true}
	var want []string
	for _, each := range wrappers {
		row, held := census[each.name]
		switch {
		case !held:
			report.Reportf(pass, each.at, "routeLayers applies %s, which judgelayers.LayerPredicates holds no row for: name the predicate judgeStep calls in its place, or why it judges nothing a step can be asked", each.name)
		case row.Predicate != "":
			want = append(want, row.Predicate)
			predicates[row.Predicate] = true
		case row.Stop == "":
			report.Reportf(pass, each.at, "judgelayers.LayerPredicates holds %s as a stop with no reason: name why it judges nothing a step can be asked", each.name)
		}
	}
	want = append(want, judge)
	var got []string
	ast.Inspect(judgeStep.Body, func(visited ast.Node) bool {
		call, ok := visited.(*ast.CallExpr)
		if !ok {
			return true
		}
		name := astread.CalledName(call.Fun)
		switch {
		case predicates[name]:
			got = append(got, name)
		case strings.HasSuffix(name, "Refusal"):
			report.Reportf(pass, call.Pos(), "judgeStep calls %s, which judgelayers.LayerPredicates holds no row for: name the wrapper of routeLayers it judges in place of", name)
		}
		return true
	})
	if !slices.Equal(got, want) {
		report.Reportf(pass, judgeStep.Name.Pos(), "judgeStep calls the predicates %s; routeLayers' wrappers want %s: call each wrapper's predicate in the order a request meets the wrappers, and then the judge",
			strings.Join(got, ", "), strings.Join(want, ", "))
	}
	return nil
}
