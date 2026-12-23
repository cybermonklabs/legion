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

func TestALayerTableBuiltByACallIsReported(t *testing.T) {
	t.Parallel()
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "layertableunread"), newAnalyzer(held(t, Census{StatusAnswerers: answerers}, "layertableunread")), linttest.Unmatched, apiTree),
		reported(layerTableFile, 14, "layers", layerTableName, "routeLayerTable is no composite literal"),
	)
}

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

func TestACallHandedAnotherValueThanItsCallsIsReported(t *testing.T) {
	t.Parallel()
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "layerargs"), newAnalyzer(held(t, Census{StatusAnswerers: answerers}, "layerargs")), linttest.Unmatched, apiTree),
		reported(census, 115, "layers", "api.server.judgeStep", ""),
		reported(census, 119, "layers", "api.server.judgeStep", ""),
		reported(census, 97, "layers", "api.server.routeLayers", ""),
	)
}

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
