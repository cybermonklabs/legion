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

var Analyzer = &analysis.Analyzer{
	Name:     "issuecolumns",
	Doc:      "reports writes of issue status, labels or parent outside the registered writers, stale writer entries, and missing parent-status checks at issue PATCH and engine close",
	Requires: []*analysis.Analyzer{sqltext.Analyzer},
	Run:      run,
}

const judgedIssueWriter = "internal/dispatch/api/issue_patch.go"

const issueWritePlanCheck = "parentStatusConflictOf"

const engineCloseGuard = "engineOpenChildren"

type Writer struct {
	Path, Reason      string
	ServerImportsNone bool
}

var Writers = []Writer{
	{Path: judgedIssueWriter, Reason: "the PATCH's write core: it calls " + issueWritePlanCheck + ", which judges R24, before its first write"},
	{Path: "internal/dispatch/api/issue_close_core.go", Reason: "the shared issue-row writer: PATCH judges its write plan and the engine close request refuses open descendants before calling it"},
	{Path: "internal/dispatch/api/issue_create.go", Reason: "the creation of an issue, which judges R24 itself (createParentConflict): it writes the new issue's parent and labels, and no status"},
	{Path: "cmd/dispatch-seed/", Reason: "the seeding tool, which fills an empty database before a server runs on it, and which no request reaches"},
	{Path: "going/eval/write.go", Reason: "the evaluation seed inserts the historical issue rows before the server starts",
		ServerImportsNone: true},
	{Path: "internal/dispatch/delivery/deliveryseed/deliveryseed.go", Reason: "the delivery history fixture: it seeds synthetic issues, with their statuses, into a database that tests (through deliverytest.Seed) write for a check to count over, and which no request reaches: no package of the server imports it",
		ServerImportsNone: true},
	{Path: "internal/dispatch/legion/legiontest/legiontest.go", Reason: "the Legion test fixture: it seeds synthetic issues, with their statuses and parents, into a test database for the tests that import it. It is no _test.go file only because Go cannot share test-only code across packages; no non-test file imports it and no request reaches it"},
	{Path: "internal/dispatch/mergewindow/mergewindowtest/harness.go", Reason: "the merge window test fixture: it seeds synthetic issues, with their statuses, into a test database for the tests that import it. It is no _test.go file only because Go cannot share test-only code across packages; no non-test file imports it and no request reaches it"},
}

const judgedIssueColumns = "status|labels|parent_key"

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
	for _, guard := range []struct{ path, check string }{
		{judgedIssueWriter, issueWritePlanCheck},
		{"internal/dispatch/api/close_requests.go", engineCloseGuard},
	} {
		if file, ok := files[guard.path]; !ok {
			report.Absence(pass, token.NoPos, "the rule did not read %s, which checks the parent-status rule before writing", guard.path)
		} else if !callsFunction(file, guard.check) {
			report.Absence(pass, file.Package, "%s does not call %s, its parent-status check before writing", guard.path, guard.check)
		}
	}
	return nil, nil
}

func writerOf(path string) (int, bool) {
	for index, writer := range Writers {
		if path == writer.Path || (strings.HasSuffix(writer.Path, "/") && strings.HasPrefix(path, writer.Path)) {
			return index, true
		}
	}
	return 0, false
}

func writerPackage(writer Writer) string {
	if dir, ok := strings.CutSuffix(writer.Path, "/"); ok {
		return dir
	}
	return path.Dir(writer.Path)
}

type write struct {
	at   token.Pos
	what string
}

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

func judgedIssueColumn(column string) bool {
	return slices.Contains(strings.Split(judgedIssueColumns, "|"), column)
}

func goStringLiteral(expression ast.Expr) (string, bool) {
	literal, ok := expression.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return "", false
	}
	value, err := strconv.Unquote(literal.Value)
	return value, err == nil
}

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
