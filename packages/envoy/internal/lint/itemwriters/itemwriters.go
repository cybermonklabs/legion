package itemwriters

import (
	"go/ast"
	"go/token"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

var Analyzer = &analysis.Analyzer{
	Name:     "itemwriters",
	Doc:      "reports a function of a non-test file that writes a comment, a message, an ask or one of their block-state rows, or a table the rule cannot read, and that its package's itemwriters_exemptions.go does not name, an entry of that table that is invalid, repeated or ambiguous or whose function writes none, and a store CursorFill of a non-test file whose table itemwriters.CursorFillTables does not name, or a table of that list no CursorFill names",
	Requires: []*analysis.Analyzer{sqltext.Analyzer},
	Run:      run,
}

var itemRowTables = []string{
	"comments", "messages", "asks",
	"comment_block_state", "message_block_state", "ask_block_state",
}

var (
	itemRowWrite = regexp.MustCompile(
		`\b(?:insert\s+into|update|delete\s+from)\s+(?:` + strings.Join(itemRowTables, "|") + `)\b`)
	formattedTableWrite = regexp.MustCompile(
		`\b(?:insert\s+into|delete\s+from)\s+%[sq]\b|\bupdate\s+%[sq]\b[^%]*\bset\b`)
	writeKeywordTail = regexp.MustCompile(`\b(?:insert\s+into|update|delete\s+from)\s+$`)
)

const itemOwnerLockRule = "Every writer of a comment, a message, an ask or one of their block-state rows takes that item's " +
	"owner lock first - its issue's, or the document a comment or an ask on a document hangs on " +
	"(store.LockOwner, through refs.LockItemOwner, api's lockedComment and lockCommentOwner, docs' " +
	"lockArtifactOwner) - and reads what it writes in a statement after that lock, never in the same " +
	"one. The lock is advisory, so it excludes exactly the writers that take it: main's row lock on " +
	"the item row also excluded a writer that took no owner lock, and this one does not. " +
	"Take the owner's lock, then add the function to itemwriters_exemptions.go with the lock it takes - and, where the " +
	"writer is one a server runs, add a row to the table that holds it behind a lock somebody else " +
	"holds (TestEveryWriterOnTheLockTableWaitsForTheOwnerLockOfTheRowItWrites, " +
	"item_row_owner_lock_test.go). This census reads names; that test reads locks"

// exemptionFile is a package's census of the functions of its non-test files that write an item
// row: each //itemwriters:exempt row names a file of the package, a function declared there and
// the owner lock it takes, or why it takes none.
const (
	exemptionFile      = "itemwriters_exemptions.go"
	exemptionDirective = "//itemwriters:exempt"
)

var CursorFillTables = []string{"priority_members_fill", "priority_members_fields_fill", "priority_members_order_fill", "issue_resolved_fill"}

const cursorFillPackage = report.ModulePath + "/internal/dispatch/store"

type located struct {
	at        token.Pos
	function  string
	statement string
}

func run(pass *analysis.Pass) (any, error) {
	folded := pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
	files := map[string]*ast.File{}
	var sources []*ast.File
	var folds []*sqltext.File
	var sites []string
	for index := range folded.Files {
		file := &folded.Files[index]
		if file.Test {
			continue
		}
		site, ok := report.SiteOf(pass, file.Syntax.Package)
		if !ok {
			continue
		}
		files[site.Path] = file.Syntax
		sources = append(sources, file.Syntax)
		folds = append(folds, file)
		sites = append(sites, site.Path)
	}
	within, inModule := strings.CutPrefix(pass.Pkg.Path(), report.ModulePath+"/")
	var census map[string]map[string]bool
	if inModule {
		census = packageCensus(pass, within, files)
	}
	answered := map[string]map[string]bool{}
	for index, file := range sources {
		site := sites[index]
		var writes []located
		for _, statement := range folds[index].Statements() {
			if writesAnItemRow(statement.Text) {
				writes = append(writes, located{at: statement.Expr.Pos(), function: ownName(statement.Function), statement: statement.Text})
			}
		}
		writes = append(writes, unspelledTableWrites(folded, file)...)
		for _, write := range writes {
			if write.function == "" {
				continue
			}
			if !census[site][write.function] {
				report.Reportf(pass, write.at, "%s %s writes an item row, or a table the rule cannot read, and is on no census entry (%s): %q. %s",
					site, write.function, exemptionFile, write.statement, itemOwnerLockRule)
				continue
			}
			if answered[site] == nil {
				answered[site] = map[string]bool{}
			}
			answered[site][write.function] = true
		}
	}
	if pass.Pkg.Path() == cursorFillPackage {
		reportCursorFills(pass, sources)
	}
	for _, file := range slices.Sorted(maps.Keys(census)) {
		for _, function := range slices.Sorted(maps.Keys(census[file])) {
			if answered[file][function] {
				continue
			}
			report.Absence(pass, astread.DeclarationOf(files[file], function), "%s %s is an entry of %s that answers no writer of an item row, so it says nothing: "+
				"delete it, or name the function that writes the row now", file, function, exemptionFile)
		}
	}
	return nil, nil
}

// packageCensus reads the package's exemptionFile into the functions it names, by module-relative
// file. It reports each row that names no non-test Go file of the package or no Go identifier,
// repeats another, or names a function more than one declaration of its file has.
func packageCensus(pass *analysis.Pass, within string, files map[string]*ast.File) map[string]map[string]bool {
	rows := astread.PackageTable(pass, exemptionFile, exemptionDirective, 3)
	if len(rows) == 0 {
		return nil
	}
	if site, ok := report.SiteOf(pass, rows[0].At); !ok || site.Path != path.Join(within, exemptionFile) {
		report.Reportf(pass, rows[0].At, "%s must be in its owning package directory", exemptionFile)
		return nil
	}
	census := map[string]map[string]bool{}
	seen := map[[2]string]bool{}
	for _, row := range rows {
		name, function := row.Fields[0], row.Fields[1]
		if !strings.HasSuffix(name, ".go") || name == ".go" || strings.HasSuffix(name, "_test.go") || strings.ContainsAny(name, `/\`) || name == exemptionFile {
			report.Reportf(pass, row.At, "an itemwriters exemption must name a non-test .go basename, not %q", name)
			continue
		}
		if !token.IsIdentifier(function) {
			report.Reportf(pass, row.At, "an itemwriters exemption must name a Go identifier, not %q", function)
			continue
		}
		if seen[[2]string{name, function}] {
			report.Reportf(pass, row.At, "duplicate itemwriters exemption for %s %s", name, function)
			continue
		}
		seen[[2]string{name, function}] = true
		file := path.Join(within, name)
		syntax := files[file]
		if syntax == nil {
			report.Reportf(pass, row.At, "itemwriters exemption for %s %s names no production file in this package", name, function)
			continue
		}
		declarations := 0
		for _, declared := range syntax.Decls {
			if fn, ok := declared.(*ast.FuncDecl); ok && fn.Name.Name == function {
				declarations++
			}
		}
		if declarations > 1 {
			report.Reportf(pass, row.At, "itemwriters exemption for %s %s is ambiguous: more than one declaration in the file has that name", name, function)
			continue
		}
		if census[file] == nil {
			census[file] = map[string]bool{}
		}
		census[file][function] = true
	}
	return census
}

const cursorFillRule = "CursorFill.batch updates its fill's progress row by a table it names at run time, which no rule reads, " +
	"so itemwriters and projectionwrites admit it for the fills itemwriters.CursorFillTables declares alone. Name the table " +
	"there once its progress row and the tables its recompute and last statements write are shown to be no item row " +
	"(the reason store's itemwriters_exemptions.go gives for cursor_fill.go batch) and no projected table (projectionwrites.RuntimeTableSites)"

func reportCursorFills(pass *analysis.Pass, files []*ast.File) {
	declared := map[string]bool{}
	for _, file := range files {
		ast.Inspect(file, func(node ast.Node) bool {
			literal, ok := node.(*ast.CompositeLit)
			if !ok || literal.Type == nil {
				return true
			}
			for _, fill := range cursorFillLiterals(literal, literal.Type) {
				table, spelled := cursorFillTable(fill)
				switch {
				case !spelled:
					report.Reportf(pass, fill.Pos(), "a CursorFill whose table is no string literal. %s", cursorFillRule)
				case !slices.Contains(CursorFillTables, table):
					report.Reportf(pass, fill.Pos(), "a CursorFill on table %q, which itemwriters.CursorFillTables does not declare. %s", table, cursorFillRule)
				default:
					declared[table] = true
				}
			}
			return true
		})
	}
	for _, table := range CursorFillTables {
		if !declared[table] {
			report.Absence(pass, token.NoPos, "itemwriters.CursorFillTables names %s, and no CursorFill of internal/dispatch/store declares it: take it out of the list", table)
		}
	}
}

func cursorFillLiterals(literal *ast.CompositeLit, typ ast.Expr) []*ast.CompositeLit {
	if namesCursorFill(typ) {
		return []*ast.CompositeLit{literal}
	}
	var fills []*ast.CompositeLit
	elided := func(element, elementType ast.Expr) {
		if inner, ok := element.(*ast.CompositeLit); ok && inner.Type == nil {
			fills = append(fills, cursorFillLiterals(inner, elementType)...)
		}
	}
	for _, element := range literal.Elts {
		pair, keyed := element.(*ast.KeyValueExpr)
		switch typ := typ.(type) {
		case *ast.ArrayType:
			if keyed {
				element = pair.Value
			}
			elided(element, typ.Elt)
		case *ast.MapType:
			if keyed {
				elided(pair.Key, typ.Key)
				elided(pair.Value, typ.Value)
			}
		}
	}
	return fills
}

func namesCursorFill(typ ast.Expr) bool {
	if pointer, ok := typ.(*ast.StarExpr); ok {
		typ = pointer.X
	}
	name, ok := typ.(*ast.Ident)
	return ok && name.Name == "CursorFill"
}

func cursorFillTable(literal *ast.CompositeLit) (string, bool) {
	for _, element := range literal.Elts {
		field, ok := element.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if key, ok := field.Key.(*ast.Ident); !ok || key.Name != "table" {
			continue
		}
		value, ok := field.Value.(*ast.BasicLit)
		if !ok || value.Kind != token.STRING {
			return "", false
		}
		table, err := strconv.Unquote(value.Value)
		return table, err == nil
	}
	return "", false
}

func ownName(function string) string {
	return function[strings.LastIndex(function, ".")+1:]
}

func writesAnItemRow(statement string) bool {
	return itemRowWrite.MatchString(statement) || formattedTableWrite.MatchString(statement)
}

func unspelledTableWrites(folded *sqltext.Result, file *ast.File) []located {
	var writes []located
	for _, declared := range file.Decls {
		fn, ok := declared.(*ast.FuncDecl)
		if !ok {
			continue
		}
		function := fn.Name.Name
		ast.Inspect(fn, func(node ast.Node) bool {
			chain, ok := node.(*ast.BinaryExpr)
			if !ok || chain.Op != token.ADD {
				return true
			}
			if _, ok := folded.Text(chain.Y); ok {
				return true
			}
			text, ok := folded.Text(chain.X)
			if !ok {
				return true
			}
			left := sqltext.Collapse(text)
			if !writeKeywordTail.MatchString(left) {
				return true
			}
			writes = append(writes, located{at: chain.Pos(), function: function, statement: left + "<a table the rule cannot read>"})
			return true
		})
	}
	return writes
}
