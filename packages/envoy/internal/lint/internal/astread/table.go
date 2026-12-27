package astread

import (
	"encoding/json"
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

// PackageTable reads directives from an untagged source file in the typed package.
// A missing file declares no rows. An excluded or malformed file reports a finding.
func PackageTable(pass *analysis.Pass, filename, directive string, fields int) []TableRow {
	for _, ignored := range pass.IgnoredFiles {
		if filepath.Base(ignored) == filename {
			report.Absence(pass, token.NoPos, "%s is outside the typed Go build", filename)
			return nil
		}
	}
	var table *ast.File
	for _, file := range pass.Files {
		if filepath.Base(pass.Fset.PositionFor(file.Package, false).Filename) != filename {
			continue
		}
		if table != nil {
			report.Reportf(pass, file.Package, "more than one source file is named %s", filename)
			return nil
		}
		table = file
	}
	if table == nil {
		return nil
	}
	if len(table.Decls) != 0 {
		report.Reportf(pass, table.Decls[0].Pos(), "%s must contain only its package declaration and %s rows", filename, directive)
		return nil
	}
	var rows []TableRow
	for _, group := range table.Comments {
		for _, comment := range group.List {
			if strings.HasPrefix(comment.Text, "//go:build") || strings.HasPrefix(comment.Text, "// +build") {
				report.Reportf(pass, comment.Pos(), "%s must be untagged", filename)
				return nil
			}
			encoded, ok := strings.CutPrefix(comment.Text, directive+" ")
			if !ok {
				report.Reportf(pass, comment.Pos(), "%s must contain only its package declaration and %s rows", filename, directive)
				return nil
			}
			var values []string
			if err := json.Unmarshal([]byte(encoded), &values); err != nil {
				report.Reportf(pass, comment.Pos(), "%s row must be a JSON array of strings: %v", directive, err)
				return nil
			}
			valid := len(values) == fields
			for _, value := range values {
				valid = valid && strings.TrimSpace(value) != ""
			}
			if !valid {
				report.Reportf(pass, comment.Pos(), "%s row must hold %d nonempty strings", directive, fields)
				return nil
			}
			rows = append(rows, TableRow{At: comment.Pos(), Fields: values})
		}
	}
	return rows
}
