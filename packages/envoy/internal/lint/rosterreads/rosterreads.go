// Package rosterreads holds the rule that keeps the listener's stored session list from a new reader. The one row of
// route_roster holds the title and the directory of every live session, and its row security lets every request read it. So
// each statement that reads it has to leave out the sessions that its caller may not see, and Readers says how.
package rosterreads

import (
	"go/ast"
	"go/token"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

var Analyzer = &analysis.Analyzer{
	Name:     "rosterreads",
	Doc:      "reports a statement of a non-test file that reads route_roster and whose file rosterreads.Readers does not name, and a file of rosterreads.Readers that reads it no more",
	Requires: []*analysis.Analyzer{sqltext.Analyzer},
	Run:      run,
}

// Readers are the files whose statements read route_roster, each with what keeps a hidden session out of what it gives.
var Readers = map[string]string{
	"internal/dispatch/api/agents.go":             "visibleSessionTitlesOn gives a listed title only where access.SessionContentClause admits the session",
	"internal/dispatch/api/agents_known.go":       "knownSessionsStatement gives a row only where access.SessionClause admits the session, and its title by access.SessionContentClause",
	"internal/dispatch/api/issue_route_status.go": "readShownRoster keeps the sessions that projectVisibleSessions admits",
	"internal/dispatch/embedqueue/coverage.go":    "it gives the number of the listed sessions alone",
}

var read = regexp.MustCompile(`\b(?:from|join|using|table)\s+(?:(?:only|lateral)\s+)*(?:"?public"?\s*\.\s*)?"?route_roster(?:"|\b)`)

func Reads(statement string) bool { return read.MatchString(statement) }

// inDescription says whether a position lies in a field Description of file: a sentence there can name the table.
func inDescription(file *ast.File) func(token.Pos) bool {
	var descriptions []*ast.KeyValueExpr
	ast.Inspect(file, func(node ast.Node) bool {
		if field, ok := node.(*ast.KeyValueExpr); ok {
			if key, ok := field.Key.(*ast.Ident); ok && key.Name == "Description" {
				descriptions = append(descriptions, field)
			}
		}
		return true
	})
	return func(at token.Pos) bool {
		return slices.ContainsFunc(descriptions, func(field *ast.KeyValueExpr) bool {
			return field.Pos() <= at && at < field.End()
		})
	}
}

func run(pass *analysis.Pass) (any, error) {
	folded := pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
	reads := map[string]bool{}
	for _, file := range folded.Files {
		if file.Test {
			continue
		}
		site, ok := report.SiteOf(pass, file.Syntax.Package)
		if !ok {
			continue
		}
		_, named := Readers[site.Path]
		described := inDescription(file.Syntax)
		for _, statement := range file.Statements() {
			// A declaration comes twice, as its name and as its text.
			if name, ok := statement.Expr.(*ast.Ident); ok && pass.TypesInfo.Defs[name] != nil {
				continue
			}
			if !Reads(statement.Text) || described(statement.Expr.Pos()) {
				continue
			}
			reads[site.Path] = true
			if !named {
				report.Reportf(pass, statement.Expr.Pos(), "a read of route_roster in %s, which rosterreads.Readers does not name: %q. "+
					"Its row holds the title and the directory of every live session, and every request may read it: "+
					"leave out each session that the caller may not see, then name the file with what does that",
					site.Path, statement.Text)
			}
		}
	}
	within, ok := strings.CutPrefix(pass.Pkg.Path(), report.ModulePath+"/")
	if !ok {
		return nil, nil
	}
	for _, reader := range slices.Sorted(maps.Keys(Readers)) {
		if path.Dir(reader) == within && !reads[reader] {
			report.Absence(pass, token.NoPos, "%s, which rosterreads.Readers names, reads route_roster in no statement that this rule sees: "+
				"move its entry with the read, or drop it", reader)
		}
	}
	return nil, nil
}
