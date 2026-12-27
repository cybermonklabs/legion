package routes

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// unreadable reports each unreadable entry of the table at its place, as a rule that reads the
// table does.
var unreadable = &analysis.Analyzer{
	Name:     "unreadable",
	Doc:      "reports each unreadable entry of the route table",
	Requires: []*analysis.Analyzer{Analyzer},
	Run: func(pass *analysis.Pass) (any, error) {
		for unread := range pass.ResultOf[Analyzer].(*Result).Table.Unread() {
			report.Absence(pass, unread.Pos(), "%s", unread.Why)
		}
		return nil, nil
	},
}

func TestExemptionTable(t *testing.T) {
	const api = "internal/dispatch/api: internal/dispatch/api/"
	got := linttest.Reported(t, analysistest.TestData(), unreadable, linttest.Unmatched, APIPackage)
	linttest.Expect(t, got,
		api+"routes_exemptions.go:4: unreadable: routes_exemptions.go repeats its row for routeDecl's field Auth",
		api+"routes_exemptions.go:5: unreadable: a row of routes_exemptions.go names routeDecl's field Gone, which package api's routeDecl does not declare",
		api+"routes_exemptions.go:6: unreadable: a row of routes_exemptions.go names routeDecl's field Method, which the route reader reads",
		api+"routes_exemptions.go:7: unreadable: a row of routes_exemptions.go names \"routeStruct\", which is neither routeDecl nor routeRow",
		api+"routes_table.go:7: unreadable: routeDecl's field Note is one the route reader neither reads nor names in routes_exemptions.go",
	)
	excluded := linttest.Reported(t, filepath.Join(analysistest.TestData(), "excluded"), unreadable, linttest.Unmatched, APIPackage)
	linttest.Expect(t, excluded,
		api+"routes_table.go:12: unreadable: routeRow's field Kind is one the route reader neither reads nor names in routes_exemptions.go",
		api+"routes_table.go:1: unreadable: routes_exemptions.go is outside the typed Go build",
		api+"routes_table.go:6: unreadable: routeDecl's field Auth is one the route reader neither reads nor names in routes_exemptions.go",
		api+"routes_table.go:7: unreadable: routeDecl's field Note is one the route reader neither reads nor names in routes_exemptions.go",
	)
}
