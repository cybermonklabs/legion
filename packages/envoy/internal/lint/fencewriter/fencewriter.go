// Package fencewriter holds the rule that only legion.RaiseFence writes a row of legion_fences,
// since a write anywhere else could move a fence past the raise's wait for the transactions of an
// older epoch and past its refusal beside a build that does not check the fence.
package fencewriter

import (
	"go/ast"
	"go/token"
	"path"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// Analyzer reports each write of legion_fences outside Writer, and a Writer that holds another
// number of distinct writes of the table than WriterWrites.
var Analyzer = &analysis.Analyzer{
	Name:     "fencewriter",
	Doc:      "reports a write of legion_fences in a non-test file outside legion.RaiseFence's file, internal/dispatch/legion/fence.go, and that file holding another number of writes of the table than the rule's one",
	Requires: []*analysis.Analyzer{sqltext.Analyzer},
	Run:      run,
}

// Writer is the one file of the module allowed to write a row of legion_fences, by its path
// within packages/envoy, and WriterWrites is the writes of the table it holds: RaiseFence's
// insert. A count the fold sees change (a statement moved, or was written around a value the fold
// cannot resolve) is reported, so the rule never passes by seeing nothing.
const (
	Writer       = "internal/dispatch/legion/fence.go"
	WriterWrites = 1
)

var fenceTable = sqltext.TablePattern("legion_fences")

var fenceWrite = regexp.MustCompile(`(?i)\b(?:(?:insert\s+into|merge\s+into(?:\s+only)?|copy|update(?:\s+only)?|delete\s+from(?:\s+only)?)\s+` + fenceTable +
	`|truncate\s+(?:table\s+)?(?:(?:only\s+)?[\w."]+(?:\s*\*)?\s*,\s*)*(?:only\s+)?` + fenceTable + `)`)

func run(pass *analysis.Pass) (any, error) {
	folded := pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
	writes := map[string]bool{}
	var writer *ast.File
	for _, file := range folded.Files {
		if file.Test {
			continue
		}
		site, ok := report.SiteOf(pass, file.Syntax.Package)
		if !ok {
			continue
		}
		isWriter := site.Path == Writer
		if isWriter {
			writer = file.Syntax
		}
		names := false
		for _, statement := range file.Statements() {
			if !strings.Contains(strings.ToLower(statement.Text), "legion_fences") {
				continue
			}
			names = true
			if !fenceWrite.MatchString(statement.Text) {
				continue
			}
			if isWriter {
				writes[statement.Text] = true
				continue
			}
			report.Reportf(pass, statement.Expr.Pos(), "a write of legion_fences outside legion.RaiseFence (%s): %q. %s", Writer, statement.Text, raiseThroughRaiseFence)
		}
		if !isWriter && names {
			for _, literal := range fenceTableIdentifiers(file.Syntax) {
				report.Reportf(pass, literal.Pos(), "a pgx.Identifier naming legion_fences, which a CopyFrom writes rows into, outside legion.RaiseFence (%s). %s", Writer, raiseThroughRaiseFence)
			}
		}
	}
	if within, ok := strings.CutPrefix(pass.Pkg.Path(), report.ModulePath+"/"); !ok || within != path.Dir(Writer) {
		return nil, nil
	}
	at := token.NoPos
	if writer != nil {
		at = writer.Package
	}
	if len(writes) != WriterWrites {
		report.Absence(pass, at, "%s holds %d writes of legion_fences that the fold can see, want %d: "+
			"if RaiseFence's statement moved or was written around a value the fold cannot resolve, this rule now passes by seeing nothing",
			Writer, len(writes), WriterWrites)
	}
	return nil, nil
}

const raiseThroughRaiseFence = "Raise a fence through legion.RaiseFence instead. It waits on the fence's gate for every transaction of an older epoch " +
	"and refuses beside a process that does not check the fence, and a write anywhere else moves the fence past both"

func fenceTableIdentifiers(file *ast.File) []*ast.CompositeLit {
	var literals []*ast.CompositeLit
	ast.Inspect(file, func(node ast.Node) bool {
		literal, ok := node.(*ast.CompositeLit)
		if !ok {
			return true
		}
		selector, ok := literal.Type.(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != "Identifier" {
			return true
		}
		for _, element := range literal.Elts {
			value, ok := element.(*ast.BasicLit)
			if !ok || value.Kind != token.STRING {
				continue
			}
			if name, err := strconv.Unquote(value.Value); err == nil && name == "legion_fences" {
				literals = append(literals, literal)
			}
		}
		return true
	})
	return literals
}
