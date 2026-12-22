// Package issuecolumns holds every write of an issue's status, labels or parent to the writers
// Writers names. R24, the parent-status rule, judges each write of an issue's status or parent
// through parentStatusConflictOf (internal/dispatch/api/parent_status_rule.go), so the rule holds
// only while every such write goes through that check or judges the rule itself: a route or a job
// that writes one of the columns past the check can leave a parent's status out of line with its
// children's.
//
// The rule reads every non-test file of the module, in three shapes: a statement as package
// sqltext folds it that writes one of the three columns (an update that sets one, an insert or a
// copy that lists one, and a fragment that assigns one, the shape of the pieces the PATCH builds
// its update from); a call set("status" | "labels" | "parent_key", ...), the way the PATCH names
// a column of the update it builds; and a CopyFrom into pgx.Identifier{"issues"} whose column
// list names one of the three, or is no literal the rule can read. It reports:
//
//   - a write outside the writers Writers names;
//   - a named writer in which the rule finds no write, because a rule that finds nothing proves
//     nothing;
//   - the judged writer, internal/dispatch/api/issue_patch.go, calling parentStatusConflictOf
//     nowhere, by a plain call or through a selector.
//
// A test writes rows directly on purpose, so test files are outside it. The migrations are SQL,
// and a migration runs once, at the boot of the release that brings it, and no caller's request
// runs it, so it makes no call for the rule to judge. A new writer belongs behind the check: make
// it call parentStatusConflictOf before its first write, then name it in Writers.
package issuecolumns

import (
	"go/ast"
	"go/token"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
	"github.com/sjawhar/envoy/internal/lint/issueroute"
)

// Analyzer reports each write of an issue's status, labels or parent outside Writers, each writer
// of Writers in which it finds none, and a judged writer that does not call the plan's check.
var Analyzer = &analysis.Analyzer{
	Name:     "issuecolumns",
	Doc:      "reports a write of an issue's status, labels or parent in a non-test file outside the writers issuecolumns.Writers names, a named writer that writes none, and a PATCH that does not call parentStatusConflictOf, R24's check of its plan",
	Requires: []*analysis.Analyzer{sqltext.Analyzer},
	Run:      run,
}

// judgedIssueWriter is the source file whose writes of an issue's status, labels and parent go
// through the one check of a write's plan: the PATCH's write core (writeIssue). It calls
// issueWritePlanCheck before its first write.
const judgedIssueWriter = "internal/dispatch/api/issue_patch.go"

// issueWritePlanCheck is the one check of a write's plan, which a judged writer calls before its
// first write: R24's judgement of the plan (parent_status_rule.go).
const issueWritePlanCheck = "parentStatusConflictOf"

// Writer is a place of the module that may write an issue's status, labels or parent: a file by
// its path within packages/envoy, or, where Path ends in a slash, a directory, every Go file under
// which is that writer, with the reason it may. ServerImportsNone marks a writer that no request
// reaches only because no package of the server imports its package, which the code-rule analyzer
// fixtureimports (internal/lint/fixtureimports) holds to the server's own packages; its Reason
// says so for the reader.
type Writer struct {
	Path, Reason      string
	ServerImportsNone bool
}

// Writers is every place of the module that may write an issue's status, labels or parent.
var Writers = []Writer{
	{Path: judgedIssueWriter, Reason: "the PATCH's write core: it calls " + issueWritePlanCheck + ", which judges R24, before its first write"},
	{Path: "internal/dispatch/api/issue_create.go", Reason: "the creation of an issue, which judges R24 itself (createParentConflict): it writes the new issue's parent and labels, and no status"},
	{Path: "cmd/dispatch-seed/", Reason: "the seeding tool, which fills an empty database before a server runs on it, and which no request reaches"},
	{Path: "going/eval/write.go", Reason: "the evaluation seed inserts the historical issue rows before the server starts",
		ServerImportsNone: true},
	{Path: "internal/dispatch/delivery/deliveryseed/deliveryseed.go", Reason: "the delivery history fixture: it seeds synthetic issues, with their statuses, into a database that tests (through deliverytest.Seed) write for a check to count over, and which no request reaches: no package of the server imports it",
		ServerImportsNone: true},
	{Path: "internal/dispatch/legion/legiontest/legiontest.go", Reason: "the Legion test fixture: it seeds synthetic issues, with their statuses and parents, into a test database for the tests that import it. It is no _test.go file only because Go cannot share test-only code across packages; no non-test file imports it and no request reaches it"},
	{Path: "internal/dispatch/mergewindow/mergewindowtest/harness.go", Reason: "the merge window test fixture: it seeds synthetic issues, with their statuses, into a test database for the tests that import it. It is no _test.go file only because Go cannot share test-only code across packages; no non-test file imports it and no request reaches it"},
	{Path: "internal/dispatch/store/storetest/listseed/listseed.go", Reason: "the lists' corpus fixture: it seeds synthetic issues, with their statuses, into the database of a list-page test or of the load stack's seed, before the reads they measure, and which no request reaches: no package of the server imports it",
		ServerImportsNone: true},
	{Path: "internal/dispatch/store/storetest/issuelistseed/issuelistseed.go", Reason: "the issue list's corpus fixture: it seeds synthetic issues, with their statuses, labels and parents, into the database of an issue-list test or of the load stack's seed, before the reads they measure, and which no request reaches: no package of the server imports it",
		ServerImportsNone: true},
}

// judgedIssueColumns is the three columns of Dispatch's issues table whose writes the rule holds
// to the writers it names, as the alternation of a regular expression.
const judgedIssueColumns = "status|labels|parent_key"

// statusLabelsOrParentWrite matches a statement, lower-cased with its whitespace collapsed, that
// writes the status, labels or parent_key column of Dispatch's issues table: an update that sets
// one, an insert or a copy that lists one (issueroute.ColumnWrites), and a fragment that assigns
// one, which is the shape of the pieces the PATCH builds its update from ("status = "+placeholder).
// The update's pattern also matches an update that only compares such a column after its set
// list. That can add a finding, and it never hides one. The words of the fragment's pattern are
// apart by \s+, which on a folded statement reads the one space between them.
var statusLabelsOrParentWrite = append(issueroute.ColumnWrites("("+judgedIssueColumns+")"),
	regexp.MustCompile(`^\s?(`+judgedIssueColumns+`)\s+=\s+`))

func run(pass *analysis.Pass) (any, error) {
	folded := pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
	within, inModule := strings.CutPrefix(pass.Pkg.Path(), report.ModulePath+"/")
	found := make([]int, len(Writers))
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
		writer, allowed := writerOf(site.Path)
		for _, write := range writesIn(file) {
			if allowed {
				found[writer]++
				continue
			}
			report.Reportf(pass, write.at, "%s writes an issue's status, labels or parent (%s) outside the writers issuecolumns.Writers names. "+
				"Make the writer call %s before its first write, so that R24 judges it, and name it in issuecolumns.Writers",
				site.Path, write.what, issueWritePlanCheck)
		}
	}
	if !inModule {
		return nil, nil
	}
	for index, writer := range Writers {
		if found[index] > 0 || writerPackage(writer) != within {
			continue
		}
		at := token.NoPos
		if file, ok := files[writer.Path]; ok {
			at = file.Package
		}
		report.Absence(pass, at, "the rule finds no write of an issue's status, labels or parent in %s, which issuecolumns.Writers names, so it proves nothing there: "+
			"if the write moved or changed its shape, teach the rule to find it again, or drop the entry", writer.Path)
	}
	if within != path.Dir(judgedIssueWriter) {
		return nil, nil
	}
	if file, ok := files[judgedIssueWriter]; !ok {
		report.Absence(pass, token.NoPos, "the rule did not read %s, the judged writer", judgedIssueWriter)
	} else if !callsFunction(file, issueWritePlanCheck) {
		report.Absence(pass, file.Package, "%s writes an issue's status, labels and parent and does not call %s, so R24 does not judge its writes",
			judgedIssueWriter, issueWritePlanCheck)
	}
	return nil, nil
}

// writerOf answers the index in Writers of the writer that path, a path within the module, belongs
// to, and false for a path of no such writer.
func writerOf(path string) (int, bool) {
	for index, writer := range Writers {
		if path == writer.Path || (strings.HasSuffix(writer.Path, "/") && strings.HasPrefix(path, writer.Path)) {
			return index, true
		}
	}
	return 0, false
}

// writerPackage is the directory, within the module, of the package whose pass judges that the
// rule finds a write in writer: the file's own, or the directory a directory's entry names.
func writerPackage(writer Writer) string {
	if dir, ok := strings.CutSuffix(writer.Path, "/"); ok {
		return dir
	}
	return path.Dir(writer.Path)
}

// write is one write of an issue's status, labels or parent: where it is, and what it is.
type write struct {
	at   token.Pos
	what string
}

// writesIn is every write of an issue's status, labels or parent in file, in three shapes:
//
//   - a statement of the fold that writes one (statusLabelsOrParentWrite);
//   - a call set("status" | "labels" | "parent_key", ...), the way the PATCH names a column of the
//     update it builds;
//   - a CopyFrom into pgx.Identifier{"issues"} whose column list names one of the three, the way
//     cmd/dispatch-seed writes its issues. A column list that is no literal the rule can read
//     counts as a write, because the rule cannot tell which columns it names.
func writesIn(file sqltext.File) []write {
	var found []write
	for _, statement := range file.Statements() {
		if slices.ContainsFunc(statusLabelsOrParentWrite, func(pattern *regexp.Regexp) bool {
			return pattern.MatchString(statement.Text)
		}) {
			found = append(found, write{at: statement.Expr.Pos(), what: strconv.Quote(statement.Text)})
		}
	}
	ast.Inspect(file.Syntax, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch callee := call.Fun.(type) {
		case *ast.Ident:
			if callee.Name != "set" || len(call.Args) == 0 {
				return true
			}
			if column, ok := goStringLiteral(call.Args[0]); ok && judgedIssueColumn(column) {
				found = append(found, write{at: call.Pos(), what: "set(" + strconv.Quote(column) + ", ...)"})
			}
		case *ast.SelectorExpr:
			if callee.Sel.Name != "CopyFrom" || len(call.Args) < 3 || !namesTheIssuesTable(call.Args[1]) {
				return true
			}
			if columns, read := goStringLiterals(call.Args[2]); !read || slices.ContainsFunc(columns, judgedIssueColumn) {
				found = append(found, write{at: call.Pos(), what: "a CopyFrom into issues"})
			}
		}
		return true
	})
	return found
}

// judgedIssueColumn says whether column is one of the three columns whose write the guard judges.
func judgedIssueColumn(column string) bool {
	return slices.Contains(strings.Split(judgedIssueColumns, "|"), column)
}

// goStringLiteral is the value of expression when it is a string literal.
func goStringLiteral(expression ast.Expr) (string, bool) {
	literal, ok := expression.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return "", false
	}
	value, err := strconv.Unquote(literal.Value)
	return value, err == nil
}

// goStringLiterals is the values of expression when it is a composite literal of string literals
// alone, such as []string{"key", "status"}.
func goStringLiterals(expression ast.Expr) ([]string, bool) {
	composite, ok := expression.(*ast.CompositeLit)
	if !ok {
		return nil, false
	}
	values := make([]string, 0, len(composite.Elts))
	for _, element := range composite.Elts {
		value, ok := goStringLiteral(element)
		if !ok {
			return nil, false
		}
		values = append(values, value)
	}
	return values, true
}

// namesTheIssuesTable says whether expression is an identifier of the issues table:
// pgx.Identifier{"issues"}, or the same with a schema before the table's name.
func namesTheIssuesTable(expression ast.Expr) bool {
	composite, ok := expression.(*ast.CompositeLit)
	if !ok {
		return false
	}
	if kind, ok := composite.Type.(*ast.SelectorExpr); !ok || kind.Sel.Name != "Identifier" {
		return false
	}
	names, ok := goStringLiterals(composite)
	return ok && len(names) > 0 && names[len(names)-1] == "issues"
}

// callsFunction says whether file calls the function name, as a function or as a method.
func callsFunction(file *ast.File, name string) bool {
	called := false
	ast.Inspect(file, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok && astread.CalledName(call.Fun) == name {
			called = true
		}
		return !called
	})
	return called
}
