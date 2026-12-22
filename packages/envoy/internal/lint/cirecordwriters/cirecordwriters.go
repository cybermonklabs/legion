// Package cirecordwriters holds the rule that only Dispatch's CI intake writes its CI record.
//
// The intake applies each copy of the GitHub lane under one hold, records the claim of each
// delivery it applies, and keeps the stream position its gap watch reads. A repair or backfill
// answer reaches the record only as a message on the lane that the intake applies
// (internal/dispatch/lanerepair), so the record is never written out of that order or around
// those claims. The operator's purge command writes gap rows before it purges, so a purge that
// removes unread copies leaves a record of them.
//
// The rule reads each statement as package sqltext folds it, in every non-test file of the
// module, and the table a pgx.Identifier names for a CopyFrom. A test seeds these tables on
// purpose, so test files are outside it. The migrations are SQL, which no Go analyzer reads:
// internal/dispatch/api's TestNoMigrationOrScriptWritesTheCIRecord reads them. Writers names each
// file allowed a write and the tables it writes, so a write that moves out of the fold's reach is
// reported rather than passing unseen.
package cirecordwriters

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

// Analyzer reports each write of a table of Tables outside the files Writers names for it, and
// each file of Writers whose writes the fold can see are other tables than its entry says.
var Analyzer = &analysis.Analyzer{
	Name:     "cirecordwriters",
	Doc:      "reports a write of a table of Dispatch's CI record (cirecordwriters.Tables) in a non-test file that cirecordwriters.Writers does not name for that table, and a file of cirecordwriters.Writers whose writes the fold can see are other tables than its entry says",
	Requires: []*analysis.Analyzer{sqltext.Analyzer},
	Run:      run,
}

// Tables is each table of Dispatch's CI record and of its intake, sorted.
var Tables = []string{"ci_check_runs", "ci_check_suites", "ci_commit_statuses", "ci_event_gaps", "ci_event_held", "ci_event_parked", "ci_event_positions", "ci_event_projections", "ci_lane_controls", "ci_lane_covers", "ci_lane_head_holds", "ci_workflow_jobs", "ci_workflow_runs"}

// Writers is each non-test file of the module allowed to write a table of Tables, by its path
// within packages/envoy, with the tables it writes, sorted. Package cievents applies each copy and
// keeps the record; the intake's own files in package delivery keep its position, its gaps and its
// pending held claims; the purge command writes the gaps a purge makes.
var Writers = map[string][]string{
	"cmd/dispatch/ci_purge.go":                           {"ci_event_gaps"},
	"internal/dispatch/cievents/apply.go":                {"ci_event_held", "ci_event_parked", "ci_event_positions"},
	"internal/dispatch/cievents/handlers.go":             {"ci_event_parked", "ci_event_projections"},
	"internal/dispatch/cievents/jobs.go":                 {"ci_workflow_jobs"},
	"internal/dispatch/cievents/lanestart.go":            {"ci_lane_controls", "ci_lane_covers", "ci_lane_head_holds"},
	"internal/dispatch/cievents/record.go":               {"ci_check_runs", "ci_check_suites", "ci_commit_statuses", "ci_workflow_runs"},
	"internal/dispatch/cievents/runs.go":                 {"ci_check_runs"},
	"internal/dispatch/cievents/statuses.go":             {"ci_commit_statuses"},
	"internal/dispatch/cievents/suites.go":               {"ci_check_suites"},
	"internal/dispatch/cievents/workflow_runs.go":        {"ci_workflow_runs"},
	"internal/dispatch/delivery/ci_event_intake.go":      {"ci_event_held"},
	"internal/dispatch/delivery/ci_event_intake_gaps.go": {"ci_event_gaps", "ci_event_positions"},

	// The test-support writer records the lane's activation long before a test's facts, which
	// cievents.LaneControlHandler cannot: it stamps the activation with clock_timestamp().
	"internal/dispatch/cievents/cieventstest/cieventstest.go": {"ci_lane_controls"},
}

// write finds each write in a statement: an insert, an update, a delete, a merge, a copy or a
// truncate, with the table it names (a truncate's whole list of them), each name bare or quoted
// and with or without its schema.
var write = regexp.MustCompile(`\b(?:insert into|update|delete from|merge into|copy|truncate)\s+(?:(?:table|only)\s+)*` +
	`(` + tableName + `(?:\s*,\s*` + tableName + `)*)`)

// tableName is one table name as a statement spells it: an identifier, quoted or not, after an
// optional schema, quoted or not.
const tableName = `(?:"?public"?\.)?"?[a-z_][a-z0-9_]*"?`

// WritesIn is each table of Tables that statement, lower-cased with its whitespace collapsed,
// writes.
func WritesIn(statement string) []string {
	var tables []string
	for _, match := range write.FindAllStringSubmatch(statement, -1) {
		for name := range strings.SplitSeq(match[1], ",") {
			name = strings.ReplaceAll(strings.TrimSpace(name), `"`, "")
			if table := strings.TrimPrefix(name, "public."); slices.Contains(Tables, table) {
				tables = append(tables, table)
			}
		}
	}
	return tables
}

// copyTargets is the position of each element of a pgx.Identifier composite literal in file: the
// table a CopyFrom writes, which the statement there names bare.
func copyTargets(file *ast.File) map[token.Pos]bool {
	targets := map[token.Pos]bool{}
	ast.Inspect(file, func(node ast.Node) bool {
		literal, ok := node.(*ast.CompositeLit)
		if !ok {
			return true
		}
		if selector, ok := literal.Type.(*ast.SelectorExpr); ok && selector.Sel.Name == "Identifier" {
			for _, element := range literal.Elts {
				targets[element.Pos()] = true
			}
		}
		return true
	})
	return targets
}

func run(pass *analysis.Pass) (any, error) {
	folded := pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
	held := map[string]map[string]bool{}
	writers := map[string]sqltext.File{}
	for _, file := range folded.Files {
		if file.Test {
			continue
		}
		site, ok := report.SiteOf(pass, file.Syntax.Package)
		if !ok {
			continue
		}
		allowed, writer := Writers[site.Path]
		if writer {
			writers[site.Path] = file
			held[site.Path] = map[string]bool{}
		}
		targets := copyTargets(file.Syntax)
		for _, statement := range file.Statements() {
			tables := WritesIn(statement.Text)
			if targets[statement.Expr.Pos()] && slices.Contains(Tables, statement.Text) {
				tables = append(tables, statement.Text)
			}
			for _, table := range tables {
				if slices.Contains(allowed, table) {
					held[site.Path][table] = true
					continue
				}
				report.Reportf(pass, statement.Expr.Pos(), "a write of %s, a table of Dispatch's CI record, in %s, which cirecordwriters.Writers does not name for it: %q. "+
					"Publish the answer on the GitHub lane as a repair message (internal/dispatch/lanerepair) and let the CI intake apply it: "+
					"a write of its own would skip the order, the claims and the position the intake keeps",
					table, site.Path, statement.Text)
			}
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
			report.Absence(pass, token.NoPos, "%s, which cirecordwriters.Writers names as a writer of %s, is gone from its package: move its entry with its writes, or drop the entry with them",
				writer, strings.Join(Writers[writer], ", "))
			continue
		}
		if seen := slices.Sorted(maps.Keys(held[writer])); !slices.Equal(seen, Writers[writer]) {
			report.Absence(pass, file.Syntax.Package, "%s writes [%s] as the fold sees it, and cirecordwriters.Writers says [%s]: "+
				"a write that moved, went, or was written around a value the fold cannot resolve would leave this rule seeing nothing, so update the entry to match",
				writer, strings.Join(seen, ", "), strings.Join(Writers[writer], ", "))
		}
	}
	return nil, nil
}
