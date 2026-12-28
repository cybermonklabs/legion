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

	"github.com/sjawhar/envoy/internal/lint/fixtureimports/fixtures"
	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
	"github.com/sjawhar/envoy/internal/lint/issueroute"
	"github.com/sjawhar/envoy/internal/pgmigrate"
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
	{Path: "internal/dispatch/store/storetest/request_calls.go", Reason: "the rows of the owner function proofs: it seeds synthetic issues, one with a parent, into a transaction of a test database that is rolled back, and which no request reaches: no package of the server imports it",
		ServerImportsNone: true},
}

const judgedIssueColumns = "status|labels|parent_key"

var statusLabelsOrParentWrite = append(issueroute.ColumnWrites("("+judgedIssueColumns+")"),
	regexp.MustCompile(`^\s?(`+judgedIssueColumns+`)\s+=\s+`))

var identityColumns = []string{"key", "project_key"}

func run(pass *analysis.Pass) (any, error) {
	if fixtures.TestOnly(pass.Pkg.Path()) {
		return nil, nil
	}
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
		for _, write := range identityWritesIn(folded, file) {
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
	for _, set := range issueroute.SetCalls(file.Syntax) {
		if judgedIssueColumn(set.Column) {
			found = append(found, write{at: set.Call.Pos(), what: "set(" + strconv.Quote(set.Written) + ", ...)"})
		}
	}
	ast.Inspect(file.Syntax, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		callee, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || callee.Sel.Name != "CopyFrom" || len(call.Args) < 3 || !namesTheIssuesTable(call.Args[1]) {
			return true
		}
		if columns, read := goStringLiterals(call.Args[2]); !read || slices.ContainsFunc(columns, judgedIssueColumn) {
			found = append(found, write{at: call.Pos(), what: "a CopyFrom into issues"})
		}
		return true
	})
	return found
}

func identityWritesIn(folded *sqltext.Result, file sqltext.File) []write {
	var found []write
	for _, statement := range file.Statements() {
		if !strings.Contains(statement.Text, "issues") {
			continue
		}
		if text, ok := folded.Text(statement.Expr); ok && setsAnIdentityColumn(text) {
			found = append(found, write{at: statement.Expr.Pos(), what: strconv.Quote(statement.Text)})
		}
	}
	for _, set := range issueroute.SetCalls(file.Syntax) {
		if identityColumn(set.Column) {
			found = append(found, write{at: set.Call.Pos(), what: "set(" + strconv.Quote(set.Written) + ", ...)"})
		}
	}
	return found
}

func setsAnIdentityColumn(text string) bool {
	var tokens []pgmigrate.Token
	reader := pgmigrate.Tokens(text)
	for token := reader.Next(); token.Kind != pgmigrate.TokenEnd; token = reader.Next() {
		tokens = append(tokens, token)
	}
	read := sqlReader{text: text, tokens: tokens}
	for at := range tokens {
		if list, ok := read.issueSetList(at); ok && read.assignsAnIdentityColumn(list) {
			return true
		}
	}
	return false
}

type sqlReader struct {
	text   string
	tokens []pgmigrate.Token
}

func (r sqlReader) word(at int, words ...string) bool {
	if at >= len(r.tokens) || r.tokens[at].Kind != pgmigrate.TokenWord {
		return false
	}
	token := r.tokens[at]
	return slices.ContainsFunc(words, func(word string) bool { return strings.EqualFold(r.text[token.Start:token.End], word) })
}

func (r sqlReader) punctuation(at int, marks ...string) bool {
	if at >= len(r.tokens) {
		return false
	}
	switch token := r.tokens[at]; token.Kind {
	case pgmigrate.TokenWord, pgmigrate.TokenQuoted, pgmigrate.TokenString:
		return false
	default:
		return slices.Contains(marks, r.text[token.Start:token.End])
	}
}

func (r sqlReader) name(at int) (string, bool) {
	if at >= len(r.tokens) {
		return "", false
	}
	return r.tokens[at].Name(r.text)
}

func (r sqlReader) issuesTable(at int) (int, bool) {
	if schema, ok := r.name(at); ok && schema == "public" && r.punctuation(at+1, ".") {
		at += 2
	}
	if table, ok := r.name(at); ok && table == "issues" {
		return at + 1, true
	}
	return 0, false
}

func (r sqlReader) issueSetList(at int) (int, bool) {
	switch {
	case r.word(at, "update"):
		if r.word(at+1, "only") {
			at++
		}
		next, ok := r.issuesTable(at + 1)
		if !ok {
			return 0, false
		}
		if r.word(next, "as") {
			next += 2
		} else if _, alias := r.name(next); alias && !r.word(next, "set") {
			next++
		}
		return next + 1, r.word(next, "set")
	case r.word(at, "insert") && r.word(at+1, "into"):
		next, ok := r.issuesTable(at + 2)
		if !ok {
			return 0, false
		}
		next = r.boundary(next, len(r.tokens), "", "do", "returning")
		return next + 3, r.word(next, "do") && r.word(next+1, "update") && r.word(next+2, "set")
	}
	return 0, false
}

func (r sqlReader) assignsAnIdentityColumn(at int) bool {
	for {
		end := r.boundary(at, len(r.tokens), ",", "from", "where", "returning")
		if equals := r.boundary(at, end, "="); equals < end && r.identityTarget(at, equals) {
			return true
		}
		if !r.punctuation(end, ",") {
			return false
		}
		at = end + 1
	}
}

func (r sqlReader) boundary(at, to int, mark string, words ...string) int {
	depth := 0
	for ; at < to; at++ {
		switch {
		case r.punctuation(at, "(", "["):
			depth++
		case r.punctuation(at, ")", "]"):
			if depth == 0 {
				return at
			}
			depth--
		case depth == 0 && (r.punctuation(at, ";", mark) || r.word(at, words...)):
			return at
		}
	}
	return at
}

func (r sqlReader) identityTarget(at, to int) bool {
	row := r.punctuation(at, "(")
	if row {
		if !r.punctuation(to-1, ")") {
			return true
		}
		at++
		to--
	}
	for {
		column, ok := r.name(at)
		if !ok || identityColumn(column) {
			return true
		}
		at++
		for at < to && !r.punctuation(at, ",") {
			switch {
			case r.punctuation(at, "."):
				if _, ok := r.name(at + 1); !ok {
					return true
				}
				at += 2
			case r.punctuation(at, "["):
				end := r.boundary(at+1, to, "")
				if !r.punctuation(end, "]") {
					return true
				}
				at = end + 1
			default:
				return true
			}
		}
		if at == to {
			return false
		}
		if !row {
			return true
		}
		at++
	}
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
