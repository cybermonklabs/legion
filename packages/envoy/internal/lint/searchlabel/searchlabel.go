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
		Doc:      "reports, in a non-test file, a statement that updates a column that decides the project label of an item of search_items (searchlabel.Columns) outside searchlabel.Allowed and a set(...) call whose first argument names such a column, and an entry of searchlabel.Allowed that writes none",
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

var Allowed = map[string]string{
	"internal/dispatch/docs/decision_restore.go: issueRestore.moveRows": "an ask moves to a block of its own issue's spec",
}

var (
	update      = regexp.MustCompile(`\bupdate\s+(?:only\s+)?(?:public\.)?(` + strings.Join(slices.Sorted(maps.Keys(Columns)), "|") + `)\b(?:\s+(?:as\s+)?\w+)?\s+set\s+`)
	setEnd      = regexp.MustCompile(`\b(?:where|from|returning)\b|;`)
	columnWrite = func() map[string]*regexp.Regexp {
		writes := make(map[string]*regexp.Regexp, len(Columns))
		for table, columns := range Columns {
			writes[table] = regexp.MustCompile(`(?:^|,\s?)(?:\w+\.)?(?:` + strings.Join(columns, "|") + `)\s?=`)
		}
		return writes
	}()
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

func Moves(statement string) bool {
	for _, at := range update.FindAllStringSubmatchIndex(statement, -1) {
		list := statement[at[1]:]
		if end := setEnd.FindStringIndex(list); end != nil {
			list = list[:end[0]]
		}
		if columnWrite[statement[at[2]:at[3]]].MatchString(list) {
			return true
		}
	}
	return false
}

const relabel = "a search scoped to a project tests the item's project label first, so a move that leaves the label behind hides the item from its new project's searches. " +
	"Write a row of search_items_queue for each moved item in the move's transaction, which the worker takes under the search items lock and relabels from, " +
	"or have every reader of the label read the moved items live, as the term picker reads a queued item's row live (pickRelatedTerms): " +
	"a relabel of search_items in the move would write it in a person's write, outside that lock. Then name the writer in searchlabel.Allowed with the reason"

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
			if !Moves(statement.Text) {
				continue
			}
			where := site.Path + ": " + cmp.Or(statement.Function, statement.Value)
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
