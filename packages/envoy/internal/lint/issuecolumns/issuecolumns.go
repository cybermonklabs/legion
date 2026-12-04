// Package issuecolumns holds the Legion status guard, the guard of a Legion issue's status, labels
// and parent, to every write it judges: only the writers Writers names write an issue's status,
// labels or parent.
//
// The guard refuses a write of a Legion issue's status, the removal of the legion label and a
// move of a Legion issue out from under every labelled issue, from a credential that holds
// neither the person scope nor the legion-status scope
// (internal/dispatch/api/legion_status_scope.go). The rule holds only while every write of an
// issue's status, labels or parent goes through its guard: a route or a job that writes one of
// the three columns past the guard writes a Legion issue's status for any caller.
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
//   - the judged writer, internal/dispatch/api/issue_patch.go, not calling refuseIssueWritePlan;
//   - the first statement of refuseIssueWritePlan (internal/dispatch/api/parent_status_rule.go)
//     not being the guard, refuseLegionStatusWrite, with its refusal returned.
//
// A test writes rows directly on purpose, so test files are outside it. The migrations are SQL,
// and a migration runs once, at the boot of the release that brings it, and no caller's request
// runs it, so it makes no call for the guard to judge. A new writer belongs behind the guard:
// make it call refuseIssueWritePlan before its first write, then name it in Writers.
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
// of Writers in which it finds none, and a judged writer whose writes the guard does not judge
// first.
var Analyzer = &analysis.Analyzer{
	Name:     "issuecolumns",
	Doc:      "reports a write of an issue's status, labels or parent outside the writers issuecolumns.Writers names, a named writer that writes none, and a PATCH whose writes R26's guard does not judge first",
	Requires: []*analysis.Analyzer{sqltext.Analyzer},
	Run:      run,
}

// judgedIssueWriter is the source file whose writes of an issue's status, labels and parent the
// guard judges: the PATCH's write core (writeIssue). It calls issueWritePlanCheck before its first
// write.
const judgedIssueWriter = "internal/dispatch/api/issue_patch.go"

// issueWritePlanCheck is the one check of a write's plan, which a judged writer calls before its
// first write. Its first statement is legionStatusGuard, and the parent status rule's checks
// (parent_status_rule.go) come after it.
const issueWritePlanCheck = "refuseIssueWritePlan"

// issueWritePlanCheckSource is the source file that declares issueWritePlanCheck.
const issueWritePlanCheckSource = "internal/dispatch/api/parent_status_rule.go"

// legionStatusGuard is the guard, the function that judges a write of an issue's status, labels or
// parent (legion_status_scope.go).
const legionStatusGuard = "refuseLegionStatusWrite"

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
	{Path: judgedIssueWriter, Reason: "the PATCH's write core, whose every write R26 judges: it calls " + issueWritePlanCheck + ", which opens with " + legionStatusGuard + ", before its first write"},
	{Path: "internal/dispatch/api/issue_create.go", Reason: "the creation of an issue, which R26 never refuses: it writes the new issue's parent and labels, and no status"},
	{Path: "cmd/dispatch-seed/", Reason: "the seeding tool, which fills an empty database before a server runs on it, and which no request reaches"},
	{Path: "internal/dispatch/delivery/deliveryseed/deliveryseed.go", Reason: "the delivery history fixture: it seeds synthetic issues, with their statuses, into a database that tests (through deliverytest.Seed) write for a check to count over, and which no request reaches: no package of the server imports it",
		ServerImportsNone: true},
	{Path: "internal/dispatch/legion/legiontest/legiontest.go", Reason: "the Legion test fixture: it seeds synthetic issues, with their statuses and parents, into a test database for the tests that import it. It is no _test.go file only because Go cannot share test-only code across packages; no non-test file imports it and no request reaches it"},
	{Path: "internal/dispatch/mergewindow/mergewindowtest/harness.go", Reason: "the merge window test fixture: it seeds synthetic issues, with their statuses, into a test database for the tests that import it. It is no _test.go file only because Go cannot share test-only code across packages; no non-test file imports it and no request reaches it"},
}

// judgedIssueColumns is the three columns of Dispatch's issues table whose write the guard
// judges, as the alternation of a regular expression.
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
				"Make the writer call %s before its first write, so that R26 judges it, and name it in issuecolumns.Writers",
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
		report.Absence(pass, file.Package, "%s writes an issue's status, labels and parent and does not call %s, so neither R26 nor R24 judges its writes",
			judgedIssueWriter, issueWritePlanCheck)
	}
	if file, ok := files[issueWritePlanCheckSource]; !ok {
		report.Absence(pass, token.NoPos, "the rule did not read %s, which declares %s", issueWritePlanCheckSource, issueWritePlanCheck)
	} else if at, missing := legionStatusGuardMissing(file, issueWritePlanCheck); missing != "" {
		report.Absence(pass, at, "%s: %s, so R26 does not judge first each write that %s judges", issueWritePlanCheckSource, missing, issueWritePlanCheck)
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

// legionStatusGuardMissing says what is missing, and where, when the function check, which file
// declares, does not open with the guard in the shape that refuseIssueWritePlan writes:
//
//	if err := refuseLegionStatusWrite(...); err != nil {
//		return ..., err
//	}
//
// It answers the empty string when the function opens with the guard. A guard after another
// statement can come after a check that answers first. A guard that does not return its error
// refuses nothing. The place is the function's first statement, or the function where its body
// is empty, and the file's package clause where it declares no such function.
func legionStatusGuardMissing(file *ast.File, check string) (token.Pos, string) {
	for _, declared := range file.Decls {
		function, ok := declared.(*ast.FuncDecl)
		if !ok || function.Name.Name != check || function.Body == nil {
			continue
		}
		if len(function.Body.List) > 0 && isLegionStatusGuard(function.Body.List[0]) {
			return token.NoPos, ""
		}
		at := function.Pos()
		if len(function.Body.List) > 0 {
			at = function.Body.List[0].Pos()
		}
		return at, "the first statement of " + check + " is not R26's guard, if err := " + legionStatusGuard + "(...); err != nil { return ..., err }"
	}
	return file.Package, "it declares no function " + check
}

// isLegionStatusGuard says whether statement is an if whose init assigns the result of a call of
// legionStatusGuard to one variable, whose condition is that variable != nil, and whose body
// returns that variable as its last result.
func isLegionStatusGuard(statement ast.Stmt) bool {
	named := func(expression ast.Expr, name string) bool {
		identifier, ok := expression.(*ast.Ident)
		return ok && identifier.Name == name
	}
	guard, ok := statement.(*ast.IfStmt)
	if !ok {
		return false
	}
	init, ok := guard.Init.(*ast.AssignStmt)
	if !ok || len(init.Lhs) != 1 || len(init.Rhs) != 1 {
		return false
	}
	refusal, ok := init.Lhs[0].(*ast.Ident)
	if !ok {
		return false
	}
	if call, ok := init.Rhs[0].(*ast.CallExpr); !ok || astread.CalledName(call.Fun) != legionStatusGuard {
		return false
	}
	condition, ok := guard.Cond.(*ast.BinaryExpr)
	if !ok || condition.Op != token.NEQ || !named(condition.X, refusal.Name) || !named(condition.Y, "nil") {
		return false
	}
	if len(guard.Body.List) != 1 {
		return false
	}
	answer, ok := guard.Body.List[0].(*ast.ReturnStmt)
	return ok && len(answer.Results) > 0 && named(answer.Results[len(answer.Results)-1], refusal.Name)
}
