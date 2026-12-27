package report_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

const source = `package named

var listed = made()

//line ../../elsewhere/other.go:40
var renamed = made()
`

type reported struct {
	at      token.Position
	message string
}

type rig struct {
	pass    *analysis.Pass
	file    *ast.File
	reports []reported
}

func newRig(t *testing.T, path, dir string) *rig {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filepath.Join(dir, "named.go"), source, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{file: file}
	r.pass = &analysis.Pass{Analyzer: &analysis.Analyzer{Name: "rule"}, Fset: fset, Files: []*ast.File{file}, Pkg: types.NewPackage(path, "named"),
		Report: func(d analysis.Diagnostic) {
			r.reports = append(r.reports, reported{fset.Position(d.Pos), d.Message})
		}}
	return r
}

func (r *rig) value(i int) ast.Expr {
	return r.file.Decls[i].(*ast.GenDecl).Specs[0].(*ast.ValueSpec).Values[0]
}

func (r *rig) files() int {
	n := 0
	r.pass.Fset.Iterate(func(*token.File) bool { n++; return true })
	return n
}

// A report names the file and line that hold it on disk where a //line directive in a file of the
// module renames them. Every other position stays as it is: one with no directive over it, which
// also adds no file to the set, one outside the module's files, and no position.
func TestAReportNamesItsPlaceOnDisk(t *testing.T) {
	t.Parallel()
	const path = report.ModulePath + "/internal/named"
	dir := filepath.Join(string(filepath.Separator), "module", "internal", "named")
	onDisk := filepath.Join(dir, "named.go")
	elsewhere := filepath.Join(string(filepath.Separator), "module", "elsewhere", "other.go")
	at := func(file string, line, column int) token.Position {
		return token.Position{Filename: file, Line: line, Column: column}
	}
	for _, row := range []struct {
		name      string
		path      string
		report    func(*rig)
		want      reported
		addedFile int
	}{
		{"no directive over it", path, func(r *rig) { report.Reportf(r.pass, r.value(0).Pos(), "says %d", 1) },
			reported{at(onDisk, 3, 14), "rule: says 1"}, 0},
		{"under a directive", path, func(r *rig) { report.Reportf(r.pass, r.value(1).Pos(), "says %d", 2) },
			reported{at(onDisk, 6, 15), "rule: says 2"}, 1},
		{"under a directive, by the shared composite check", path, func(r *rig) { astread.Composite(r.pass, r.value(1), "renamed", "its elements") },
			reported{at(onDisk, 6, 15), "rule: renamed is no composite literal, so the rule cannot read its elements"}, 1},
		{"under a directive, as an absence", path, func(r *rig) { report.Absence(r.pass, r.value(1).Pos(), "says %d", 3) },
			reported{at(onDisk, 6, 15), "rule: says 3"}, 1},
		{"an absence with no place", path, func(r *rig) { report.Absence(r.pass, token.NoPos, "says %d", 4) },
			reported{at(onDisk, 1, 1), "rule: says 4"}, 0},
		{"at a site", path, func(r *rig) {
			if err := report.At(r.pass, report.Site{Path: "internal/named/named.go", Line: 6, Column: 5}, "says %d", 5); err != nil {
				t.Errorf("report at a site: %v", err)
			}
		}, reported{at(onDisk, 6, 5), "rule: says 5"}, 1},
		{"under a directive, in a package of another module", "example.com/other/internal/named", func(r *rig) { report.Reportf(r.pass, r.value(1).Pos(), "says %d", 6) },
			reported{at(elsewhere, 40, 0), "rule: says 6"}, 0},
		{"no place", path, func(r *rig) { report.Reportf(r.pass, token.NoPos, "says %d", 7) }, reported{token.Position{}, "rule: says 7"}, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, row.path, dir)
			before := r.files()
			row.report(r)
			if len(r.reports) != 1 {
				t.Fatalf("it reported %+v, want one report", r.reports)
			}
			got := r.reports[0]
			if got.at.Offset = 0; got != row.want {
				t.Errorf("it reported %q at %s, want %q at %s", got.message, got.at, row.want.message, row.want.at)
			}
			if added := r.files() - before; added != row.addedFile {
				t.Errorf("it added %d files to the file set, want %d", added, row.addedFile)
			}
		})
	}
}
