package searchlabel

import (
	"cmp"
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

var Analyzer = newAnalyzer(Allowed)

func newAnalyzer(allowed map[string]string) *analysis.Analyzer {
	return &analysis.Analyzer{
		Name:     "searchlabel",
		Doc:      "reports, in a non-test file, a statement that updates a column that decides the project label of an item of search_items (searchlabel.Columns) outside searchlabel.Allowed and a set(...) call whose first argument names such a column, a statement that updates a column of a document's address (searchlabel.Address), and an entry of searchlabel.Allowed that writes none",
		Requires: []*analysis.Analyzer{sqltext.Analyzer},
		Run:      func(pass *analysis.Pass) (any, error) { return nil, run(pass, allowed) },
	}
}

var Columns = map[string][]string{
	"issues":    {"project_key", "key"},
	"artifacts": {"project_key", "session_id"},
	"comments":  {"issue_key", "artifact_id"},
	"asks":      {"issue_key", "artifact_id", "block_artifact_id"},
	"messages":  {"issue_key"},
	"projects":  {"key"},
}

// Address is the columns a document's address is made of. No entry of Allowed exempts a write of one.
var Address = map[string][]string{
	"artifacts": {"issue_key", "slug"},
}

var Allowed = map[string]string{
	"internal/dispatch/docs/decision_restore.go: issueRestore.moveRows": "an ask moves to a block of its own issue's spec",
}

var (
	update = regexp.MustCompile(`\bupdate\s+(?:only\s+)?(?:public\.)?"?(\w+)"?(?:\s+(?:as\s+)?\w+)?\s+set\s+`)
	// branch is the update of an upsert or a merge, whose table the insert or merge before it names.
	branch  = regexp.MustCompile(`\b(?:do|then)\s+update\s+set\s+`)
	into    = regexp.MustCompile(`\b(?:insert|merge)\s+into\s+(?:only\s+)?(?:public\.)?"?(\w+)`)
	setEnd  = regexp.MustCompile(`^(?:where|from|returning)\b`)
	guarded = func() map[string]bool {
		names := map[string]bool{}
		for _, columns := range Columns {
			for _, column := range columns {
				names[column] = true
			}
		}
		return names
	}()
)

func Moves(statement string) bool { return sets(statement, Columns) }

func sets(statement string, guarded map[string][]string) bool {
	writes := func(table, list string) bool {
		return slices.ContainsFunc(setColumns(list), func(column string) bool { return slices.Contains(guarded[table], column) })
	}
	for _, at := range update.FindAllStringSubmatchIndex(statement, -1) {
		if writes(statement[at[2]:at[3]], statement[at[1]:]) {
			return true
		}
	}
	for _, at := range branch.FindAllStringIndex(statement, -1) {
		tables := into.FindAllStringSubmatch(statement[:at[0]], -1)
		if len(tables) > 0 && writes(tables[len(tables)-1][1], statement[at[1]:]) {
			return true
		}
	}
	return false
}

// setColumns is each column the set list at the start of list sets, alone or in a tuple, up to the
// end of the list outside every parenthesis and string.
func setColumns(list string) []string {
	var columns []string
	depth, start, valued, quoted, word := 0, 0, false, false, false
	for at := range len(list) {
		c, inWord := list[at], word
		word = c == '_' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9'
		switch {
		case c == '\'':
			quoted = !quoted
		case quoted:
		case c == '(':
			depth++
		case c == ')':
			if depth--; depth < 0 {
				return columns
			}
		case depth > 0:
		case c == ';' || !inWord && setEnd.MatchString(list[at:]):
			return columns
		case c == ',':
			start, valued = at+1, false
		case c == '=' && !valued:
			valued = true
			for column := range strings.SplitSeq(strings.Trim(list[start:at], " ()"), ",") {
				columns = append(columns, strings.Trim(column[strings.LastIndexByte(column, '.')+1:], ` "`))
			}
		}
	}
	return columns
}

const relabel = "a search scoped to a project tests the item's project label first, so a move that leaves the label behind hides the item from its new project's searches. " +
	"Write a row of search_items_queue for each moved item in the move's transaction, which the worker takes under the search items lock and relabels from: " +
	"a relabel of search_items in the move would write it in a person's write, outside that lock. Then name the writer in searchlabel.Allowed with the reason"

const address = "a document keeps its issue and its slug for as long as it lives: its blocks are keyed by both, " +
	"so a change of either leaves them at the old address, where another document can come to hold a block of its own"

func run(pass *analysis.Pass, allowed map[string]string) error {
	folded := pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
	seen := map[string]bool{}
	files := map[string]*ast.File{}
	directory := ""
	for _, file := range folded.Files {
		if file.Test {
			continue
		}
		site, ok := report.SiteOf(pass, file.Syntax.Package)
		if !ok {
			continue
		}
		files[site.Path] = file.Syntax
		directory = path.Dir(site.Path)
		for _, statement := range file.Statements() {
			where := site.Path + ": " + cmp.Or(statement.Function, statement.Value)
			if sets(statement.Text, Address) {
				report.Reportf(pass, statement.Expr.Pos(), "%s gives a document another address: %q. %s", where, statement.Text, address)
			}
			if !Moves(statement.Text) {
				continue
			}
			if _, ok := allowed[where]; ok {
				seen[where] = true
				continue
			}
			report.Reportf(pass, statement.Expr.Pos(), "%s moves an item search_items holds, or its owner, to another owner: %q. %s", where, statement.Text, relabel)
		}
		for _, call := range setCalls(file.Syntax) {
			report.Reportf(pass, call.Pos(), "%s names the column %s in a set(...) call, the set list of an update that moves an item search_items holds, or its owner, to another owner. %s",
				site.Path, call.Args[0].(*ast.BasicLit).Value, relabel)
		}
	}
	if directory == "" {
		return nil
	}
	for _, where := range slices.Sorted(maps.Keys(allowed)) {
		file, holder, _ := strings.Cut(where, ": ")
		if path.Dir(file) != directory || seen[where] {
			continue
		}
		function := holder
		if dot := strings.LastIndex(holder, "."); dot >= 0 {
			function = holder[dot+1:]
		}
		report.Absence(pass, astread.DeclarationOf(files[file], function), "%s is an entry of searchlabel.Allowed, and the rule no longer sees it write a column of searchlabel.Columns: take it off the list", where)
	}
	return nil
}

func setCalls(file *ast.File) []*ast.CallExpr {
	var calls []*ast.CallExpr
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		name, ok := call.Fun.(*ast.Ident)
		if !ok || name.Name != "set" {
			return true
		}
		if literal, ok := call.Args[0].(*ast.BasicLit); ok && literal.Kind == token.STRING {
			if value, err := strconv.Unquote(literal.Value); err == nil && guarded[value] {
				calls = append(calls, call)
			}
		}
		return true
	})
	return calls
}
