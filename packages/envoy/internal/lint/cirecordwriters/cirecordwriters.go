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

var Analyzer = &analysis.Analyzer{
	Name:     "cirecordwriters",
	Doc:      "reports a write of a table of Dispatch's CI record (cirecordwriters.Tables) in a non-test file that cirecordwriters.Writers does not name for that table, and a file of cirecordwriters.Writers whose writes the fold can see are other tables than its entry says",
	Requires: []*analysis.Analyzer{sqltext.Analyzer},
	Run:      run,
}

var Tables = []string{"ci_check_runs", "ci_check_suites", "ci_commit_statuses", "ci_event_gaps", "ci_event_held", "ci_event_parked", "ci_event_positions", "ci_event_projections", "ci_lane_controls", "ci_lane_covers", "ci_lane_head_holds", "ci_workflow_jobs", "ci_workflow_runs"}

var Writers = map[string][]string{
	"cmd/dispatch/ci_purge.go":                           {"ci_event_gaps"},
	"internal/dispatch/cievents/apply.go":                {"ci_event_held", "ci_event_parked", "ci_event_positions"},
	"internal/dispatch/cievents/handlers.go":             {"ci_event_parked", "ci_event_projections"},
	"internal/dispatch/cievents/jobs.go":                 {"ci_workflow_jobs"},
	"internal/dispatch/cievents/lanestart.go":            {"ci_lane_controls", "ci_lane_covers", "ci_lane_head_holds"},
	"internal/dispatch/cievents/record.go":               {"ci_check_runs", "ci_check_suites", "ci_commit_statuses", "ci_workflow_runs"},
	"internal/dispatch/cievents/runs.go":                 {"ci_check_runs"},
	"internal/dispatch/cievents/serving.go":              {"ci_lane_controls"},
	"internal/dispatch/cievents/statuses.go":             {"ci_commit_statuses"},
	"internal/dispatch/cievents/suites.go":               {"ci_check_suites"},
	"internal/dispatch/cievents/workflow_runs.go":        {"ci_workflow_runs"},
	"internal/dispatch/delivery/ci_event_intake.go":      {"ci_event_held"},
	"internal/dispatch/delivery/ci_event_intake_gaps.go": {"ci_event_gaps", "ci_event_positions"},

	"internal/dispatch/cievents/cieventstest/cieventstest.go": {"ci_lane_controls"},
	"internal/dispatch/store/storedrowstest/relations.go":     {"ci_check_runs", "ci_check_suites", "ci_commit_statuses", "ci_workflow_jobs", "ci_workflow_runs"},
	"internal/dispatch/store/storetest/request_calls.go":      {"ci_event_held", "ci_lane_controls", "ci_lane_covers"},
}

var write = regexp.MustCompile(`\b(?:insert into|update|delete from|merge into|copy|truncate)\s+(?:(?:table|only)\s+)*` +
	`(` + tableName + `(?:\s*,\s*` + tableName + `)*)`)

const tableName = `(?:"?public"?\.)?"?[a-z_][a-z0-9_]*"?`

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
