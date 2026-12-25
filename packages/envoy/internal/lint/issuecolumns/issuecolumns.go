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
	Doc:      "reports a write of an issue's status, labels or parent in a non-test file outside the writers issuecolumns.Writers names, a named writer that writes none, a PATCH that does not call parentStatusConflictOf, R24's check of its plan, and any non-test write that changes an existing issue's key or project_key",
	Requires: []*analysis.Analyzer{sqltext.Analyzer},
	Run:      run,
}

const judgedIssueWriter = "internal/dispatch/api/issue_patch.go"

const issueWritePlanCheck = "parentStatusConflictOf"

type Writer struct {
	Path, Reason      string
	ServerImportsNone bool
}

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

const judgedIssueColumns = "status|labels|parent_key"

var statusLabelsOrParentWrite = append(issueroute.ColumnWrites("("+judgedIssueColumns+")"),
	regexp.MustCompile(`^\s?(`+judgedIssueColumns+`)\s+=\s+`))

var issueUpdateSets = []*regexp.Regexp{
	regexp.MustCompile(`\bupdate\s+(only\s+)?(public\.)?issues\b(\s+(as\s+)?\w+)?\s+set\b`),
	regexp.MustCompile(`\binsert\s+into\s+(public\.)?issues\b[^;]*?\bdo\s+update\s+set\b`),
}

var setListEnd = regexp.MustCompile(`^(where|from|returning)\b`)

var identityColumns = []string{"key", "project_key"}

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
		for _, write := range identityWritesIn(file) {
			report.Reportf(pass, write.at, "%s changes an existing issue's key or project_key (%s). An issue's key is its project's key, a hyphen and its number "+
				"for as long as the issue lives, since the /api/v2 issue list's roots= reads a parent's project from its key (issueBoardRootsArmV2 in internal/dispatch/api)",
				site.Path, write.what)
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

func identityWritesIn(file sqltext.File) []write {
	var found []write
	for _, statement := range file.Statements() {
		for _, pattern := range issueUpdateSets {
			for _, at := range pattern.FindAllStringIndex(statement.Text, -1) {
				if slices.ContainsFunc(setTargets(statement.Text[at[1]:]), identityColumn) {
					found = append(found, write{at: statement.Expr.Pos(), what: strconv.Quote(statement.Text)})
					break
				}
			}
		}
	}
	ast.Inspect(file.Syntax, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		if callee, ok := call.Fun.(*ast.Ident); !ok || callee.Name != "set" {
			return true
		}
		if column, ok := goStringLiteral(call.Args[0]); ok && identityColumn(column) {
			found = append(found, write{at: call.Pos(), what: "set(" + strconv.Quote(column) + ", ...)"})
		}
		return true
	})
	return found
}

func setTargets(list string) []string {
	var targets []string
	depth, start := 0, 0
	take := func(end int) {
		target, _, assigned := strings.Cut(list[start:end], "=")
		if !assigned {
			return
		}
		target = strings.TrimSpace(target)
		if inner, grouped := strings.CutPrefix(target, "("); grouped {
			target = strings.TrimSuffix(inner, ")")
		}
		for _, column := range strings.Split(target, ",") {
			column = strings.Trim(strings.TrimSpace(column), `"`)
			if dot := strings.LastIndexByte(column, '.'); dot >= 0 {
				column = column[dot+1:]
			}
			targets = append(targets, strings.Trim(column, `"`))
		}
	}
	for index := 0; index < len(list); index++ {
		switch char := list[index]; {
		case char == '\'':
			closing := strings.IndexByte(list[index+1:], '\'')
			if closing < 0 {
				index = len(list)
			} else {
				index += closing + 1
			}
		case char == '(':
			depth++
		case char == ')':
			depth--
			if depth < 0 {
				take(index)
				return targets
			}
		case depth == 0 && char == ',':
			take(index)
			start = index + 1
		case depth == 0 && char == ';',
			depth == 0 && (index == 0 || !wordByte(list[index-1])) && setListEnd.MatchString(list[index:]):
			take(index)
			return targets
		}
	}
	take(len(list))
	return targets
}

func wordByte(char byte) bool {
	return char == '_' || char == '.' || '0' <= char && char <= '9' || 'a' <= char && char <= 'z' || 'A' <= char && char <= 'Z'
}

func identityColumn(column string) bool {
	return slices.Contains(identityColumns, column)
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
