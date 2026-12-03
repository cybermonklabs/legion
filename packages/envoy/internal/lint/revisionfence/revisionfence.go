// Package revisionfence holds the rule that one writer asserts a document's revision: every
// statement of the non-test Go files of internal/dispatch and cmd that writes a revision into the
// version column of document_block_versions is the revision fence's statement,
// RevisionFenceStatement (internal/dispatch/refs/block_stand.go), which BlockIndexing.queueStand
// queues on a block-index pass's write phase only where the pass won the fence; and the item block
// pass, refs.IndexOwedItemBlocks (internal/dispatch/refs/item_blocks.go), which the fence reads as
// a writer outside it, carries no revision test.
//
// The fence decides, under the document's owner, whether a pass indexing a version may assert it,
// against the revision the row already holds; a backfill or a repair that wrote a revision of its
// own would assert one the fence never decided, and a writer outside the fence that compared a
// revision it does not own would refuse a write the fence never meant to refuse, or claim the
// fence's row for a set it does not compute. TestAStaleWriteCannotAssertAParentANewerEditReplaced
// (internal/dispatch/docs/block_index_fence_test.go) proves the fence against Postgres.
//
// A statement is read as package sqltext reads it, its text as written, and each insert or update
// of document_block_versions in it is held part by part (writesTheRevision): an insert writes a
// revision where its column list names version, or it has no list the rule can read; an update's
// set, and an insert's `on conflict ... do update set`, write one in each assignment to version of
// anything but the literal null, and where a set or a parenthesized target list cannot be read. A
// statement that sets version to null owes the document an index and asserts nothing, and one that
// sets other columns alone asserts nothing either, so either may live anywhere. The fence's
// statement is RevisionFenceStatement's declaration, an expression that names it, and a statement
// written in BlockIndexing.queueStand itself; any other statement that writes a revision is
// reported at its expression. In refs, a queueStand that queues no statement writing a revision is
// reported at its declaration, a revision test in IndexOwedItemBlocks at its expression (a statement
// that names document_block_versions, a call of queueStand or of IndexBlocks), and either function
// gone at its file's package clause.
package revisionfence

import (
	"go/ast"
	"go/token"
	"go/types"
	"path"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// Analyzer reports each statement that writes a revision into document_block_versions outside the
// revision fence, a fence that queues no such statement, and a revision test in the item block pass.
var Analyzer = &analysis.Analyzer{
	Name:     "revisionfence",
	Doc:      "reports a statement of internal/dispatch or cmd that writes a revision into the version column of document_block_versions and is not refs.RevisionFenceStatement, a BlockIndexing.queueStand that queues none, and a revision test in refs.IndexOwedItemBlocks",
	Requires: []*analysis.Analyzer{sqltext.Analyzer},
	Run:      run,
}

const (
	// module is the prefix of every import path of this module.
	module = "github.com/sjawhar/envoy/"
	// refsPackage holds the fence and the writer outside it.
	refsPackage = module + "internal/dispatch/refs"
	// fenceFile declares the fence's statement and the writer that queues it.
	fenceFile = "internal/dispatch/refs/block_stand.go"
	// fenceStatement is the fence's statement, and fenceWriter the method of BlockIndexing that
	// queues it, as sqltext names a statement's function.
	fenceStatement = "RevisionFenceStatement"
	fenceWriter    = "BlockIndexing.queueStand"
	// outsideFile declares the writer the fence reads as outside it, outsideWriter.
	outsideFile   = "internal/dispatch/refs/item_blocks.go"
	outsideWriter = "IndexOwedItemBlocks"
)

// judged are the directories of the module, each with every package below it, whose non-test
// files the rule reads: the Dispatch tree and the commands that write to it.
var judged = []string{"internal/dispatch", "cmd"}

// The texts the rule reads, their words apart by \s+ so this source folds to none of them.
var (
	// owedRowWrite matches an insert or an update of document_block_versions in a statement's
	// text, in any case and over any whitespace.
	owedRowWrite = regexp.MustCompile(`(?is)(?:insert\s+into|update)\s+document_block_versions\b`)
	// revisionRow matches a statement that names document_block_versions, the row that holds a
	// document's revision: a read or a write of it is what a revision test is made of.
	revisionRow = regexp.MustCompile(`\bdocument_block_versions\b`)
	// sqlInsertAlias is the alias an insert may give its table before its column list.
	sqlInsertAlias = regexp.MustCompile(`^\s*as\s+\w+`)
)

// revisionCalls are the calls a revision test is made of beside a statement: the fence that
// compares a revision, and the pass that runs that fence.
var revisionCalls = []string{"queueStand", "IndexBlocks"}

func run(pass *analysis.Pass) (any, error) {
	within, ok := strings.CutPrefix(pass.Pkg.Path(), module)
	if !ok || !slices.ContainsFunc(judged, func(dir string) bool { return within == dir || strings.HasPrefix(within, dir+"/") }) {
		return nil, nil
	}
	folded := pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
	fenced := false
	files := map[string]*ast.File{}
	for _, file := range folded.Files {
		if file.Test {
			continue
		}
		site, ok := report.SiteOf(pass, file.Syntax.Package)
		if !ok {
			continue
		}
		files[site.Path] = file.Syntax
		for _, statement := range file.Statements() {
			// A declared name is no statement of its own: its value is, read once where it is
			// written.
			if name, ok := statement.Expr.(*ast.Ident); ok && pass.TypesInfo.Defs[name] != nil {
				continue
			}
			// A write of the table names it, and the lower-cased text holds the name too. The
			// needle stops before the s, which owedRowWrite's (?i) also matches as ſ.
			if !strings.Contains(statement.Text, "document_block_ver") {
				continue
			}
			text, ok := folded.Text(statement.Expr)
			if !ok {
				continue
			}
			writes := false
			for _, match := range owedRowWrite.FindAllStringIndex(text, -1) {
				if writesTheRevision(text[match[0]:]) {
					writes = true
				}
			}
			if !writes {
				continue
			}
			if site.Path == fenceFile && statement.Function == fenceWriter {
				fenced = true
				continue
			}
			if site.Path == fenceFile && statement.Value == fenceStatement || namesTheFence(pass, statement.Expr) {
				continue
			}
			report.Reportf(pass, statement.Expr.Pos(), "%s writes a revision into document_block_versions in %s, outside the fenced writer (refs' %s, which %s queues in %s only where its pass won the fence): %q. "+
				"A statement that only owes a document an index sets version to null or sets no version at all; one that asserts a revision is the fence's",
				site.Path, declaration(statement), fenceStatement, fenceWriter, fenceFile, statement.Text)
		}
	}
	if pass.Pkg.Path() == refsPackage {
		judgeRefs(pass, folded, files, fenced)
	}
	return nil, nil
}

// declaration names where a statement is declared, for a message.
func declaration(statement sqltext.Statement) string {
	switch {
	case statement.Function != "":
		return "func " + statement.Function
	case statement.Value != "":
		return "the package-level value " + statement.Value
	}
	return "a package-level declaration"
}

// namesTheFence is whether expression is a name of the fence's statement, refs'
// RevisionFenceStatement, bare in refs or qualified by its package.
func namesTheFence(pass *analysis.Pass, expression ast.Expr) bool {
	var name *ast.Ident
	switch node := expression.(type) {
	case *ast.Ident:
		name = node
	case *ast.SelectorExpr:
		name = node.Sel
	default:
		return false
	}
	variable, ok := pass.TypesInfo.Uses[name].(*types.Var)
	return ok && variable.Name() == fenceStatement && variable.Pkg() != nil && variable.Pkg().Path() == refsPackage &&
		variable.Parent() == variable.Pkg().Scope()
}

// judgeRefs reports, in refs' pass, a fence that queues no statement writing a revision, and a
// revision test in the writer outside the fence.
func judgeRefs(pass *analysis.Pass, folded *sqltext.Result, files map[string]*ast.File, fenced bool) {
	if !fenced {
		report.Absence(pass, declarationOf(files[fenceFile], "queueStand"), "%s queues no statement that writes a revision into document_block_versions, so no pass is fenced: it queues %s, the revision fence's statement, which asserts a revision only where the pass won the fence",
			fenceWriter, fenceStatement)
	}
	file := files[outsideFile]
	var writer *ast.FuncDecl
	if file != nil {
		for _, declared := range file.Decls {
			if function, ok := declared.(*ast.FuncDecl); ok && function.Recv == nil && function.Name.Name == outsideWriter && function.Body != nil {
				writer = function
			}
		}
	}
	if writer == nil {
		at := token.NoPos
		if file != nil {
			at = file.Package
		}
		report.Absence(pass, at, "%s holds no func %s: the item block pass, which the revision fence reads as a writer outside it, is not where the rule looks", path.Base(outsideFile), outsideWriter)
		return
	}
	for _, statement := range folded.In(writer.Body) {
		if found := revisionRow.FindString(statement.Text); found != "" {
			report.Reportf(pass, statement.Expr.Pos(), "%s carries a revision test (%q): the item block pass is a writer outside the revision fence, which compares no revision it does not own", outsideWriter, found)
		}
	}
	ast.Inspect(writer.Body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		var name *ast.Ident
		switch callee := call.Fun.(type) {
		case *ast.Ident:
			name = callee
		case *ast.SelectorExpr:
			name = callee.Sel
		}
		if name != nil && slices.Contains(revisionCalls, name.Name) {
			report.Reportf(pass, call.Pos(), "%s carries a revision test (a call of %s): the item block pass is a writer outside the revision fence, which compares no revision it does not own", outsideWriter, name.Name)
		}
		return true
	})
}

// declarationOf is where a missing fence is reported: the declaration of the function or method
// named function in file, else file's package clause, else nowhere (token.NoPos), for a file gone
// from its package.
func declarationOf(file *ast.File, function string) token.Pos {
	if file == nil {
		return token.NoPos
	}
	for _, declared := range file.Decls {
		if fn, ok := declared.(*ast.FuncDecl); ok && fn.Name.Name == function {
			return fn.Pos()
		}
	}
	return file.Package
}

// writesTheRevision reports whether a statement of document_block_versions, its text from the
// insert or the update on, writes a revision into its version column, reading each part of the
// statement on its own; the statement writes one where any part does. version is that column
// alone: store_version, windows_owed_at and the row's other columns write none.
//
//   - An insert writes one where its column list names version, whatever value fills it; its
//     values and its select list are not read. An insert with no column list, which fills every
//     column by position, or whose list cannot be read, is held to write one.
//   - An update's set, and an insert's `on conflict ... do update set`, write one in each
//     assignment to version of anything but the literal null. A parenthesized target list that
//     names version writes one whatever it assigns, and a set or an assignment that cannot be read
//     is held to write one.
func writesTheRevision(statement string) bool {
	lowered := strings.ToLower(statement)
	rest := lowered[strings.Index(lowered, "document_block_versions")+len("document_block_versions"):]
	if !strings.HasPrefix(lowered, "insert") {
		set, found := sqlTopLevel(rest, "set")
		return !found || setWritesTheRevision(rest[set+len("set"):])
	}
	columns, listed := sqlParenthesized(rest[len(sqlInsertAlias.FindString(rest)):])
	if !listed || slices.ContainsFunc(sqlList(columns), isVersionColumn) {
		return true
	}
	conflict, found := sqlTopLevel(rest, "conflict")
	if !found {
		return false
	}
	rest = rest[conflict:]
	arm, found := sqlTopLevel(rest, "set", "nothing")
	if !found {
		return true
	}
	return strings.HasPrefix(rest[arm:], "set") && setWritesTheRevision(rest[arm+len("set"):])
}

// setWritesTheRevision reports whether the assignments of a set, s being the lowered statement
// after its set and the list running to its from, where or returning, write a revision
// (writesTheRevision).
func setWritesTheRevision(s string) bool {
	for _, assignment := range sqlList(s, "from", "where", "returning") {
		target, value, found := strings.Cut(assignment, "=")
		if !found {
			return true
		}
		target = strings.TrimSpace(target)
		if !strings.HasPrefix(target, "(") {
			if isVersionColumn(target) && strings.TrimSpace(value) != "null" {
				return true
			}
			continue
		}
		names, listed := sqlParenthesized(target)
		if !listed || slices.ContainsFunc(sqlList(names), isVersionColumn) {
			return true
		}
	}
	return false
}

// isVersionColumn reports whether name, trimmed, is the column version.
func isVersionColumn(name string) bool {
	return strings.Trim(name, `"`) == "version"
}

// sqlParenthesized is the inside of the parenthesis s opens, after any spaces, or false where s
// opens none or the parenthesis does not close.
func sqlParenthesized(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "(") {
		return "", false
	}
	end, _ := sqlTopLevel(s[1:])
	if 1+end == len(s) || s[1+end] != ')' {
		return "", false
	}
	return s[1 : 1+end], true
}

// sqlList is the items of the list s begins with, split at its top-level commas and each trimmed.
// The list runs to the first of ends at its top level, or to where s ends (sqlTopLevel).
func sqlList(s string, ends ...string) []string {
	end, _ := sqlTopLevel(s, ends...)
	s = s[:end]
	var items []string
	for {
		comma, found := sqlTopLevel(s, ",")
		items = append(items, strings.TrimSpace(s[:comma]))
		if !found {
			return items
		}
		s = s[comma+1:]
	}
}

// sqlTopLevel returns the offset in s of the first of words that stands at the top level of s -
// outside parentheses, quotes and -- comments, and as a whole word where it is one - and true.
// Where none does before s ends, at a ;, at a ) that closes a parenthesis opened before s, or at
// the end of s, it returns the offset of that end and false.
func sqlTopLevel(s string, words ...string) (int, bool) {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\'' || c == '"':
			end := strings.IndexByte(s[i+1:], c)
			if end < 0 {
				return len(s), false
			}
			i += end + 1
		case strings.HasPrefix(s[i:], "--"):
			end := strings.IndexByte(s[i:], '\n')
			if end < 0 {
				return len(s), false
			}
			i += end
		case c == '(':
			depth++
		case depth == 0 && (c == ')' || c == ';'):
			return i, false
		case c == ')':
			depth--
		case depth == 0:
			for _, word := range words {
				if sqlWordAt(s, i, word) {
					return i, true
				}
			}
		}
	}
	return len(s), false
}

// sqlWordAt reports whether word stands at offset i of s, not run into a word before or after it
// where word itself starts or ends with a word character.
func sqlWordAt(s string, i int, word string) bool {
	if !strings.HasPrefix(s[i:], word) {
		return false
	}
	if sqlWordByte(word[0]) && i > 0 && sqlWordByte(s[i-1]) {
		return false
	}
	end := i + len(word)
	return !sqlWordByte(word[len(word)-1]) || end == len(s) || !sqlWordByte(s[end])
}

// sqlWordByte reports whether c can be part of an SQL word: a letter, a digit, _ or $.
func sqlWordByte(c byte) bool {
	return c == '_' || c == '$' || '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}
