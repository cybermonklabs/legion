package astread

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/token"
	"path/filepath"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// TableRow is a literal row and its position in a package-owned analyzer input.
type TableRow struct {
	At     token.Pos
	Fields []string
}

// AnalysisTables are the tables a package owns for the code-rule analyzers, the names
// packages/envoy/source_checks.bzl's _ANALYSIS_TABLES requires in the owning library's srcs, and
// TestAnalysisTablesAreTheBazelGuardsTables holds the two lists to each other. A rule that reads a
// file's text skips them: their rows quote the text other rules look for.
var AnalysisTables = []string{
	"approvalreaders_exemptions.go",
	"headcuts_exemptions.go",
	"itemwriters_exemptions.go",
	"lockwaits_exemptions.go",
	"routes_exemptions.go",
}

// TableProblem is why a package-owned table declares no rows: a finding at At, or at the package
// as a whole where At is token.NoPos.
type TableProblem struct {
	At      token.Pos
	Message string
}

// PackageTable reads directives from an untagged source file in the typed package.
// A missing file declares no rows. An excluded or malformed file reports a finding.
func PackageTable(pass *analysis.Pass, filename, directive string, fields int) []TableRow {
	rows, problem := ReadPackageTable(pass, filename, directive, fields)
	if problem != nil {
		report.Absence(pass, problem.At, "%s", problem.Message)
	}
	return rows
}

// ReadPackageTable is PackageTable for an analyzer whose findings other analyzers report: it
// returns the finding PackageTable reports rather than reporting it.
func ReadPackageTable(pass *analysis.Pass, filename, directive string, fields int) ([]TableRow, *TableProblem) {
	for _, ignored := range pass.IgnoredFiles {
		if filepath.Base(ignored) == filename {
			return nil, &TableProblem{token.NoPos, fmt.Sprintf("%s is outside the typed Go build", filename)}
		}
	}
	var table *ast.File
	for _, file := range pass.Files {
		if filepath.Base(pass.Fset.PositionFor(file.Package, false).Filename) != filename {
			continue
		}
		if table != nil {
			return nil, &TableProblem{file.Package, fmt.Sprintf("more than one source file is named %s", filename)}
		}
		table = file
	}
	if table == nil {
		return nil, nil
	}
	if len(table.Decls) != 0 {
		return nil, &TableProblem{table.Decls[0].Pos(), fmt.Sprintf("%s must contain only its package declaration and %s rows", filename, directive)}
	}
	var rows []TableRow
	for _, group := range table.Comments {
		for _, comment := range group.List {
			if strings.HasPrefix(comment.Text, "//go:build") || strings.HasPrefix(comment.Text, "// +build") {
				return nil, &TableProblem{comment.Pos(), fmt.Sprintf("%s must be untagged", filename)}
			}
			encoded, ok := strings.CutPrefix(comment.Text, directive+" ")
			if !ok {
				return nil, &TableProblem{comment.Pos(), fmt.Sprintf("%s must contain only its package declaration and %s rows", filename, directive)}
			}
			var values []string
			if err := json.Unmarshal([]byte(encoded), &values); err != nil {
				return nil, &TableProblem{comment.Pos(), fmt.Sprintf("%s row must be a JSON array of strings: %v", directive, err)}
			}
			valid := len(values) == fields
			for _, value := range values {
				valid = valid && strings.TrimSpace(value) != ""
			}
			if !valid {
				return nil, &TableProblem{comment.Pos(), fmt.Sprintf("%s row must hold %d nonempty strings", directive, fields)}
			}
			rows = append(rows, TableRow{At: comment.Pos(), Fields: values})
		}
	}
	return rows, nil
}
