package eventinsert

import (
	"go/token"
	"maps"
	"path"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

var Analyzer = &analysis.Analyzer{
	Name:     "eventinsert",
	Doc:      "reports event inserts in non-test files outside eventinsert.Writers and files whose number of detected inserts differs from the census",
	Requires: []*analysis.Analyzer{sqltext.Analyzer},
	Run:      run,
}

var Writers = map[string]int{
	"going/eval/write.go":                                              1,
	"internal/dispatch/events/broker.go":                               1,
	"internal/dispatch/legion/legiontest/legiontest.go":                1,
	"internal/dispatch/store/storedrowstest/events.go":                 1,
	"internal/dispatch/store/storetest/issuelistseed/issuelistseed.go": 4,
	"internal/dispatch/store/storetest/listseed/listseed.go":           9,
}

func run(pass *analysis.Pass) (any, error) {
	folded := pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
	held := map[string]int{}
	writers := map[string]sqltext.File{}
	for _, file := range folded.Files {
		if file.Test {
			continue
		}
		site, ok := report.SiteOf(pass, file.Syntax.Package)
		if !ok {
			continue
		}
		_, writer := Writers[site.Path]
		if writer {
			writers[site.Path] = file
		}
		for _, statement := range file.Statements() {
			if !strings.Contains(statement.Text, "into events") || !program.EventInsertStatement.MatchString(statement.Text) {
				continue
			}
			if writer {
				held[site.Path]++
				continue
			}
			report.Reportf(pass, statement.Expr.Pos(), "an insert of a row of events outside eventinsert.Writers: %q. "+
				"Append the event through events.Broker.Append, which takes its transaction id before the insert draws the event's id, as the safe horizon every reader of the log by id needs (events/horizon.go), "+
				"and allocates the owner's seq under the owner's row lock", statement.Text)
		}
	}
	within, ok := strings.CutPrefix(pass.Pkg.Path(), report.ModulePath+"/")
	if !ok {
		return nil, nil
	}
	for _, writer := range slices.Sorted(maps.Keys(Writers)) {
		if path.Dir(writer) != within {
			continue
		}
		file, ok := writers[writer]
		if !ok {
			report.Absence(pass, token.NoPos, "%s, which eventinsert.Writers names with %d inserts of a row of events, is gone from its package: move its entry with its insert, or drop the entry with it",
				writer, Writers[writer])
			continue
		}
		if held[writer] != Writers[writer] {
			report.Absence(pass, file.Syntax.Package, "%s holds %d inserts of a row of events that the fold can see, and eventinsert.Writers says %d: "+
				"an insert that moved, grew, went, or was written around a value the fold cannot resolve would leave this rule seeing nothing, so update the entry to match",
				writer, held[writer], Writers[writer])
		}
	}
	return nil, nil
}
