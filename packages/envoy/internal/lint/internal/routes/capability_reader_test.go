package routes_test

import (
	"path/filepath"
	"slices"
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
			report.Reportf(pass, each.At, "judged %s by %s", each.Route, each.Judge.Name())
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

type discardedErrors struct{}

func (discardedErrors) Errorf(string, ...any) {}

func TestTheTableListsTheJudgeOfEachDeclaration(t *testing.T) {
	t.Parallel()
	var listed []string
	for _, result := range analysistest.Run(discardedErrors{}, filepath.Join(analysistest.TestData(), "judges"), routes.Analyzer, routes.APIPackage) {
		if read, ok := result.Result.(*routes.Result); ok {
			listed = append(listed, read.Table.Judges...)
		}
	}
	judge := func(name string) string { return "(*" + routes.APIPackage + ".server)." + name }
	if want := []string{judge("judgeA"), judge("judgeB"), judge("judgeA")}; !slices.Equal(listed, want) {
		t.Errorf("the table lists the judges %q, want %q", listed, want)
	}
}
