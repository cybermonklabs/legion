// Package fencewriter holds the rule that only legion.RaiseFence writes a row of legion_fences:
// only its file, internal/dispatch/legion/fence.go (Writer), inserts, merges, copies, updates,
// deletes or truncates the table or names it in a pgx.Identifier, and it holds one write of it,
// the raise's insert (its on conflict arm moves an existing fence).
//
// The fence's guarantee rests on it: RaiseFence takes the fence's gate exclusively, so it waits
// for every daemon write's transaction that passed its check under an older epoch, and it refuses
// beside a server process of a build that does not check the fence. A write of the table anywhere
// else would move a fence past both, and a deposed daemon's write in flight could commit after
// the new leader saw its raise return.
//
// The rule reads each statement as package sqltext folds it, in every non-test file of the module.
// It matches a write of the table, by the verb forms fenceWrite lists, then the table bare,
// qualified by schema public or quoted (sqltext.TablePattern); and each pgx.Identifier composite
// literal whose element is the string literal "legion_fences" (fenceTableIdentifiers), which a
// CopyFrom takes. Any other spelling is beyond it, such as a table name built at run time, an SQL
// comment between the verb and the table, a quoted name right after the verb with no space, a
// schema name written apart from the table, a database-qualified name, a U&"..." name, the table
// after a truncate list's entry that is not a plain name (truncate "audit log", legion_fences), or
// an Identifier element that is a constant. A test writes the fence directly on purpose, to seed a
// state, so test files are outside it, as are the migrations, which no Go analyzer reads.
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

// fenceWrite matches a write of the table: `insert into` or `copy`; `merge into`, `update` or
// `delete from`, each with an optional `only`; or `truncate`, with an optional `table`, then the
// names of its list before the table, each with an optional `only` and `*`, separated by commas,
// and the table's own optional `only`. Its words are apart by \s+ so this source folds to no write
// of its own.
var fenceWrite = regexp.MustCompile(`(?i)\b(?:(?:insert\s+into|merge\s+into(?:\s+only)?|copy|update(?:\s+only)?|delete\s+from(?:\s+only)?)\s+` + fenceTable +
	`|truncate\s+(?:table\s+)?(?:(?:only\s+)?[\w."]+(?:\s*\*)?\s*,\s*)*(?:only\s+)?` + fenceTable + `)`)

func run(pass *analysis.Pass) (any, error) {
	folded := pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
	// writes is each write of the table the writer's file holds, by its text: the fold reads a
	// constant's statement at its declaration and again at each name of it.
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
		// names is whether a statement of the file holds the table's name: every write the
		// pattern matches does, and so does each element of a pgx.Identifier, a statement of its
		// own.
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

// raiseThroughRaiseFence is what a write outside Writer does instead.
const raiseThroughRaiseFence = "Raise a fence through legion.RaiseFence instead. It waits on the fence's gate for every transaction of an older epoch " +
	"and refuses beside a process that does not check the fence, and a write anywhere else moves the fence past both"

// fenceTableIdentifiers is every pgx.Identifier literal in file that names legion_fences, which
// pgx's CopyFrom writes rows into: a composite literal of a type named Identifier of a package,
// one of whose elements is the string literal legion_fences.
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
