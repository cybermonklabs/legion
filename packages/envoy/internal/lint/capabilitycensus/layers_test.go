package capabilitycensus

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

const (
	layerTableFile = "internal/dispatch/api/route_layers.go"
	layerRowsFile  = "internal/dispatch/api/rows.go"
)

// The census reads routeLayerTable row by row (testdata/layertable): a row not keyed, one that
// names no judge and one that names its judge by a variable are reported at the table, and so are
// a read of the table outside the loops of routeLayers and judgeStep, a read of a row's wrap but
// to call it, and judgeStep's use of its row but to call the row's fields. A loop that skips a row
// the call meets is reported: routeLayers' branch on the row's index before its wrap, and
// judgeStep's loop from the table's second row; and so is routeLayers' wrap handed a route other
// than the one it wraps. A loop's call through a row's wrap runs the rows' wraps alone, never
// wrapStray, which a row no table holds names. A rule a row's wrap makes that no judge reaches is
// reported once, as a rule from routeLayers (wrapUnjudged). A function that assigns the next layer
// its callers pass it a value read from a map is reported (relay, which wrapRelay hands its own
// next layer); one that assigns it a declared function is not (wrapNamedNext). One whose calls the
// census cannot all list, taken as a value besides its row (wrapTaken) or called with another
// handler than routeLayers' (wrapDirect), is no next layer, and its call of the value it reads
// from a map is one the walk cannot follow (unread). A next layer a wrap hands to a function that
// a mount beside routeLayers also calls runs no handler of the mount's (wrapShared, mountShared's
// socketOnly).
func TestTheLayerTableIsReadRowByRow(t *testing.T) {
	t.Parallel()
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "layertable"), newAnalyzer(held(t, Census{StatusAnswerers: answerers}, "layertable")), linttest.Unmatched, apiTree),
		reported(census, 100, "layers", "api.server.routeLayers", ""),
		reported(census, 109, "layers", "api.server.judgeStep", ""),
		reported(census, 114, "layers", "api.server.judgeStep", "layer holds a row of routeLayerTable, and is used here but to call the row's applies, wrap or judge"),
		reported(census, 96, "layers", "api.server.routeLayers", ""),
		reported(layerTableFile, 18, "layers", layerTableName, "this row of routeLayerTable is not keyed"),
		reported(layerTableFile, 19, "layers", layerTableName, "this row of routeLayerTable names no judge"),
		reported(layerTableFile, 20, "layers", layerTableName, "this row's judge names no function the census can read"),
		reported(layerRowsFile, 103, checkUnread, "api.server.wrapDirect", "it calls next, a func value the census cannot follow"),
		reported(layerRowsFile, 114, "rule", "api.server.wrapUnjudged", "each covered route: the function literal #1 in api.server.wrapUnjudged (internal/dispatch/api/rows.go:114) "+
			"409 PARENT_CONTENDED, from routeLayers, is not reached from judgeStep"),
		reported(layerRowsFile, 124, "layers", layerTableName, "routeLayerTable is used here, outside the loops of routeLayers and judgeStep"),
		reported(layerRowsFile, 128, "layers", layerTableName, "a row's wrap is read here but to call it"),
		reported(layerRowsFile, 81, "layers", "api.server.relay", "it calls next, the parameter each of its callers passes the next layer in, which it assigns at internal/dispatch/api/rows.go:79"),
		reported(layerRowsFile, 93, checkUnread, "api.server.wrapTaken", "it calls next, a func value the census cannot follow"),
	)
}

// A routeLayerTable the census cannot read as a literal is reported (testdata/layertableunread).
func TestALayerTableBuiltByACallIsReported(t *testing.T) {
	t.Parallel()
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "layertableunread"), newAnalyzer(held(t, Census{StatusAnswerers: answerers}, "layertableunread")), linttest.Unmatched, apiTree),
		reported(layerTableFile, 14, "layers", layerTableName, "routeLayerTable is no composite literal"),
	)
}

// The census holds routeLayers and judgeStep to routeLayerTable's loop (testdata/layercalls). A
// loop that skips a row the call meets is reported: routeLayers' loop from the table's second row
// from the end, judgeStep's branch on a parameter before the row's applies guard, and its return
// on a parameter after the row's judge, which no answer of the judge decides; its return where the
// judge answers an error is not. So is judgeStep's guard handed a route other than the one it
// judges, and its row's judge handed a step other than the one it judges. A layer routeLayers
// wraps the handler in after the loop, by an assignment (refuseNewThing) or in its return
// (varyOnNewThing), is reported. So is each call judgeStep makes, but the loop's applies and judge
// and the route's judge, of a function Census.JudgeStepCalls does not name by the full name the
// type checker gives it: a predicate (shortcutRefusal), and one in the body of a literal bound to
// a name the list once held (inputRefused's bypassStep). A call of a local bound to a method
// value, under another name the list once held (refused), and of a row's judge outside the loop
// (first, whose read of the table is reported too) names no declared function, and is reported;
// the walk reports the call of refused as one of a func value it cannot follow as well. The
// literals' calls of the functions the list names, and the call of the route's judge, are not
// reported; an entry of the list that judgeStep does not call (refuseNewThing) is.
func TestACallOutsideTheLayerTablesLoopIsReported(t *testing.T) {
	t.Parallel()
	stepCalls := map[string]string{
		"errors.Is":             "a test entry",
		"fmt.Errorf":            "a test entry",
		apiTree + ".deniedStep": "a test entry",
		"(*" + apiTree + ".server).refuseNewThing": "an entry judgeStep does not call",
	}
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "layercalls"), newAnalyzer(held(t, Census{StatusAnswerers: answerers, JudgeStepCalls: stepCalls}, "layercalls")), linttest.Unmatched, apiTree),
		reported(census, 103, "layers", "api.server.routeLayers", "it assigns handler from s.refuseNewThing(handler), which is no row's wrap in routeLayerTable's loop"),
		reported(census, 104, "layers", "api.server.routeLayers", "it returns s.varyOnNewThing(handler), not the handler routeLayerTable's loop wraps"),
		reported(census, 134, "layers", "api.server.judgeStep", "Census.JudgeStepCalls names (*"+apiTree+".server).refuseNewThing"),
		reported(census, 141, "layers", "api.server.judgeStep", "it calls "+apiTree+".bypassStep outside routeLayerTable's loop, which Census.JudgeStepCalls does not name"),
		reported(census, 144, "layers", "api.server.judgeStep", ""),
		reported(census, 147, "layers", "api.server.judgeStep", ""),
		reported(census, 150, "layers", "api.server.judgeStep", ""),
		reported(census, 154, "layers", "api.server.judgeStep", ""),
		reported(census, 157, "layers", layerTableName, "routeLayerTable is used here, outside the loops of routeLayers and judgeStep"),
		reported(census, 158, "layers", "api.server.judgeStep", "it calls first.judge, a func value that names no declared function"),
		reported(census, 161, "layers", "api.server.judgeStep", "it calls "+apiTree+".shortcutRefusal outside routeLayerTable's loop, which Census.JudgeStepCalls does not name"),
		reported(census, 166, "layers", "api.server.judgeStep", "it calls refused, a func value that names no declared function"),
		reported(census, 166, checkUnread, "api.server.judgeStep", "it calls refused"),
		reported(census, 97, "layers", "api.server.routeLayers", ""),
	)
}

// The census holds the calls routeLayers and judgeStep make for a route to the values of that one
// call (testdata/layerargs): routeLayers' wrap handed the route's own handler in place of the
// handler its loop wraps, judgeStep's row judge handed another receiver than judgeStep's own, and
// its route's judge handed a step it builds in place of the one it judges are reported; the row's
// judge handed that one step is not.
func TestACallHandedAnotherValueThanItsCallsIsReported(t *testing.T) {
	t.Parallel()
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "layerargs"), newAnalyzer(held(t, Census{StatusAnswerers: answerers}, "layerargs")), linttest.Unmatched, apiTree),
		reported(census, 115, "layers", "api.server.judgeStep", ""),
		reported(census, 119, "layers", "api.server.judgeStep", ""),
		reported(census, 97, "layers", "api.server.routeLayers", ""),
	)
}

// The census holds how routeLayers and judgeStep leave routeLayerTable's loop
// (testdata/layerverdicts). judgeStep's returns after a row's judge where the judge's error or an
// answer Census.LayerVerdicts names decides them are not reported, and its returns where the judge
// marks the step for the layers after it (marked) or reads the step's target only inside the
// handler (unreadInHandler) are: both let the step go on. So is its fallthrough from a case of a
// marked step into the refusal's case. judgeStep's deferred recover, the defer and the recover
// each, and its panic in the loop are reported, and so is a LayerVerdicts entry that names no
// field of the judge's answer. routeLayers' loop, which steps its index in its body as well, is no
// loop of the form the census reads.
func TestALoopLeftWhereNoVerdictDecidesIsReported(t *testing.T) {
	t.Parallel()
	verdicts := map[string]string{
		"api.layerJudgement.refusal":      "a test entry",
		"api.layerJudgement.inputRefusal": "a test entry",
		"api.layerJudgement.unreadable":   "a test entry",
		"api.layerJudgement.atCall":       "a test entry",
		"api.layerJudgement.gone":         "an entry that names no field",
	}
	table := Census{StatusAnswerers: answerers, LayerVerdicts: verdicts, Results: map[SiteKey]ResultCarry{
		{Function: "api.server.judgeStep", Form: "layer.judge", Ordinal: 1}: {Reason: "judgeStep answers each part of the layer's answer in a case of its own, " +
			"but for the case of a marked step on an input of \"fall\", which falls through into the refusal's", Code: "ed3ef8021b963421"},
	}}
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "layerverdicts"), newAnalyzer(held(t, table, "layerverdicts")), linttest.Unmatched, apiTree),
		reported(census, 113, "layers", "api.server.judgeStep", "Census.LayerVerdicts names api.layerJudgement.gone"),
		reported(census, 114, "layers", "api.server.judgeStep", ""),
		reported(census, 114, "layers", "api.server.judgeStep", ""),
		reported(census, 125, "layers", "api.server.judgeStep", ""),
		reported(census, 135, "layers", "api.server.judgeStep", ""),
		reported(census, 137, "layers", "api.server.judgeStep", ""),
		reported(census, 140, "layers", "api.server.judgeStep", ""),
		reported(census, 93, "layers", "api.server.routeLayers", ""),
	)
}
