package routes_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

var judgeProbe = &analysis.Analyzer{
	Name: "judges",
	Doc:  "reports what ReadJudges reads of each declareCapabilityJudge call and what failed in each it cannot read",
	Run: func(pass *analysis.Pass) (any, error) {
		judged, faults := routes.ReadJudges(pass, pass.Files)
		for _, each := range judged {
			read := ""
			if each.BodyTargets != nil {
				read = " reading " + each.BodyTargets.Name()
			}
			report.Reportf(pass, each.At, "judged %s by %s%s", each.Route, each.Judge.Name(), read)
		}
		kinds := map[routes.JudgeFaultKind]string{routes.JudgeArguments: "arguments", routes.JudgeRoute: "route", routes.JudgeFunc: "judge",
			routes.JudgeSecond: "second", routes.JudgeOption: "option"}
		for _, each := range faults {
			report.Reportf(pass, each.At, "fault %s %q", kinds[each.Kind], each.Route)
		}
		return nil, nil
	},
}

func TestEachJudgeDeclarationTheReaderCannotReadNamesWhatFailed(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "judges"), judgeProbe, routes.APIPackage)
}
