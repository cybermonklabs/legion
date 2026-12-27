package astread

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
)

func TestPackageTableReadsOnlyTypedLiteralRows(t *testing.T) {
	t.Parallel()
	const valid = `//rule:exempt ["file.go", "a reason"]`
	for _, test := range []struct {
		name      string
		source    string
		ignored   bool
		wantRows  int
		wantError string
	}{
		{name: "valid", source: "package owner\n" + valid, wantRows: 1},
		{name: "missing"},
		{name: "untyped", ignored: true, wantError: "outside the typed Go build"},
		{name: "tagged", source: "//go:build linux\n\npackage owner\n" + valid, wantError: "must be untagged"},
		{name: "legacy tag", source: "// +build linux\n\npackage owner\n" + valid, wantError: "must be untagged"},
		{name: "runtime declaration", source: "package owner\nconst query = `select 1`\n" + valid, wantError: "must contain only its package declaration and"},
		{name: "malformed after valid", source: "package owner\n" + valid + "\n//rule:exempt [\"file.go\",\n", wantError: "must be a JSON array"},
		{name: "wrong count", source: `package owner
//rule:exempt ["file.go"]`, wantError: "must hold 2 nonempty strings"},
		{name: "wrong type", source: `package owner
//rule:exempt ["file.go", 1]`, wantError: "must be a JSON array"},
		{name: "null field", source: `package owner
//rule:exempt ["file.go", null]`, wantError: "must hold 2 nonempty strings"},
		{name: "blank field", source: `package owner
//rule:exempt ["file.go", "  "]`, wantError: "must hold 2 nonempty strings"},
		{name: "extra value", source: `package owner
//rule:exempt ["file.go", "why"] []`, wantError: "must be a JSON array"},
		{name: "unknown directive", source: `package owner
//rule:except ["file.go", "why"]`, wantError: "must contain only its package declaration and"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			fset := token.NewFileSet()
			owner := parseTableSource(t, fset, "/src/owner/file.go", "package owner")
			var messages []string
			pass := &analysis.Pass{
				Fset:     fset,
				Files:    []*ast.File{owner},
				Analyzer: &analysis.Analyzer{Name: "fixture"},
				Report:   func(d analysis.Diagnostic) { messages = append(messages, d.Message) },
			}
			if test.ignored {
				pass.IgnoredFiles = []string{"/src/owner/rule_exemptions.go"}
			} else if test.source != "" {
				pass.Files = append(pass.Files, parseTableSource(t, fset, "/src/owner/rule_exemptions.go", test.source))
			}
			rows := PackageTable(pass, "rule_exemptions.go", "//rule:exempt", 2)
			if len(rows) != test.wantRows {
				t.Fatalf("read %d rows, want %d; diagnostics %q", len(rows), test.wantRows, messages)
			}
			if test.wantError == "" {
				if len(messages) != 0 {
					t.Fatalf("unexpected diagnostics: %q", messages)
				}
			} else if len(messages) != 1 || !strings.Contains(messages[0], test.wantError) {
				t.Fatalf("diagnostics %q, want one containing %q", messages, test.wantError)
			}
			if len(rows) == 1 && (!slices.Equal(rows[0].Fields, []string{"file.go", "a reason"}) || !rows[0].At.IsValid()) {
				t.Fatalf("row = %+v, want source position and literal fields", rows[0])
			}
		})
	}
}

func TestPackageTableRejectsTwoSourceOwners(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	const source = `package owner
//rule:exempt ["file.go", "a reason"]`
	var messages []string
	pass := &analysis.Pass{
		Fset: fset,
		Files: []*ast.File{
			parseTableSource(t, fset, "/src/one/rule_exemptions.go", source),
			parseTableSource(t, fset, "/src/two/rule_exemptions.go", source),
		},
		Analyzer: &analysis.Analyzer{Name: "fixture"},
		Report:   func(d analysis.Diagnostic) { messages = append(messages, d.Message) },
	}
	if rows := PackageTable(pass, "rule_exemptions.go", "//rule:exempt", 2); len(rows) != 0 || len(messages) != 1 || !strings.Contains(messages[0], "more than one") {
		t.Fatalf("rows %+v, diagnostics %q; want duplicate owner refusal", rows, messages)
	}
}

func parseTableSource(t *testing.T, fset *token.FileSet, name, source string) *ast.File {
	t.Helper()
	file, err := parser.ParseFile(fset, name, source, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	return file
}
