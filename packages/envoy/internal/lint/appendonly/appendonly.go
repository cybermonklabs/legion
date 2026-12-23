// Package appendonly holds the store, internal/dispatch/graphstore, to append-only: no
// string a non-test Go file of the module holds or builds takes a row out of graph_nodes or
// graph_tuples. Since the erase left, nothing takes a row out of either: a relation that ends is
// a second tuple with Asserted false, appended after the one that stated it, so every fact the
// store was told stays and a read as of any moment answers what was true then. A statement that
// deleted a row would rewrite that history.
//
// The rule reports each delete from, truncate or drop table that names graph_nodes or
// graph_tuples (storeRowRemoval), at the line of its verb. A statement whose table name is built
// at run time counts too, where the analyzer can see the table the name holds: the strings a file
// builds with +, with constants, with a function's local variables and with fmt's Sprintf, Errorf,
// Printf, Fprintf and Appendf are each read as every statement they may make (evaluation). A
// package-level variable may be assigned in any file of its package, so it is read as a name that
// stands for any table. Tests delete the fixture rows they wrote, so no _test.go file is read. A
// drop trigger on graph_nodes drops a trigger and no row, so it is no such statement. The store's
// migrations are SQL files, which no Go analyzer reads: graphstore's
// TestNoMigrationDeletesANodeOrATuple reads them.
package appendonly

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// Analyzer reports each statement a non-test file holds or builds that takes a row out of
// graph_nodes or graph_tuples.
var Analyzer = &analysis.Analyzer{
	Name: "appendonly",
	Doc:  "reports a statement a non-test Go file holds or builds that deletes, truncates or drops rows of graph_nodes or graph_tuples, which the store keeps append-only",
	Run:  run,
}

const sqlIdentifier = `(?:[a-z_][a-z0-9_$]*|"(?:[^"]|"")+")`

const removalName = `(?:` + sqlIdentifier + `|«[^«»]*»)`

const removalTable = removalName + `(?:\s*\.\s*` + removalName + `){0,2}`

const storeTables = `graph_(?:nodes|tuples)`

var storeRowRemoval = regexp.MustCompile(`(?i)\b(` +
	`(?:delete\s+from\s+(?:only\s+)?` +
	`|truncate\s+(?:table\s+)?(?:(?:only\s+)?` + removalTable + `(?:\s*\*)?\s*,\s*)*(?:only\s+)?` +
	`|drop\s+table\s+(?:if\s+exists\s+)?(?:` + removalTable + `\s*,\s*)*)` +
	`(?:` + removalName + `\s*\.\s*){0,2}(?:` + storeTables + `|(?-i:"` + storeTables + `"))` +
	`)(?:\s*(?:[^a-z0-9_$.\s]|\z)|\s+[^.\s])`)

var storeTableName = regexp.MustCompile(`(?i)` + storeTables)

func run(pass *analysis.Pass) (any, error) {
	var files []*ast.File
	for _, file := range pass.Files {
		if name := pass.Fset.File(file.Pos()).Name(); strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") {
			files = append(files, file)
		}
	}
	reading := &scan{pass: pass, locals: map[*types.Var]*readValue{}, assigned: assignments(pass, files)}
	for _, file := range files {
		found := reading.scanFile(file)
		for _, removal := range slices.SortedFunc(maps.Keys(found), func(a, b removal) int {
			return cmp.Or(cmp.Compare(a.line, b.line), strings.Compare(a.clause, b.clause))
		}) {
			at := found[removal]
			if !at.IsValid() || pass.Fset.PositionFor(at, false).Line != removal.line {
				at = pass.Fset.File(file.Pos()).LineStart(removal.line)
			}
			report.Reportf(pass, at, "%s: the store is append-only, so no statement takes a node or a tuple out of it; a relation that ends is a tuple with Asserted false appended after the one that stated it",
				removal.clause)
		}
	}
	return nil, nil
}

type segment struct {
	text      string
	line      int
	pos       token.Pos
	multiline bool
	borrowed  bool
}

type built []segment

func (b built) text() string {
	var text strings.Builder
	for _, piece := range b {
		text.WriteString(piece.text)
	}
	return text.String()
}

func (piece segment) slice(from, to int) segment {
	part := piece
	part.text = piece.text[from:to]
	if piece.multiline {
		if lines := strings.Count(piece.text[:from], "\n"); lines > 0 {
			part.line += lines
			part.pos = token.NoPos
		}
	}
	return part
}

type removal struct {
	line   int
	clause string
}

func removalsIn(value built) map[removal]token.Pos {
	text := value.text()
	if !storeTableName.MatchString(text) {
		return nil
	}
	starts := make([]int, len(value))
	length := 0
	for i, piece := range value {
		starts[i] = length
		length += len(piece.text)
	}
	statement := pgmigrate.WithoutComments(text)
	removals := map[removal]token.Pos{}
	for _, match := range storeRowRemoval.FindAllStringSubmatchIndex(statement, -1) {
		start, end := match[2], match[3]
		at := 0
		for start >= starts[at]+len(value[at].text) {
			at++
		}
		piece := value[at]
		if piece.borrowed && end <= starts[at]+len(piece.text) {
			continue
		}
		verb := piece.slice(start-starts[at], start-starts[at])
		found := removal{line: verb.line, clause: strings.Join(strings.Fields(statement[start:end]), " ")}
		if _, ok := removals[found]; !ok {
			removals[found] = verb.pos
		}
	}
	return removals
}

// Removal is one statement of a SQL text that takes rows out of the store: the line its verb is
// on, counted from 1, and the clause from its verb to the store's table, its whitespace
// collapsed.
type Removal struct {
	Line   int
	Clause string
}

// Removals is each statement of text, a SQL text a file holds whole (a migration), that takes
// rows out of the store once its SQL comments are gone, each once, sorted by line and then by
// clause: the rule the analyzer holds each string of the module's Go to.
func Removals(text string) []Removal {
	found := removalsIn(built{{text: text, line: 1, multiline: true}})
	removals := make([]Removal, 0, len(found))
	for removal := range found {
		removals = append(removals, Removal{Line: removal.line, Clause: removal.clause})
	}
	slices.SortFunc(removals, func(a, b Removal) int {
		return cmp.Or(cmp.Compare(a.Line, b.Line), strings.Compare(a.Clause, b.Clause))
	})
	return removals
}

const valueLimit = 256

type scan struct {
	pass     *analysis.Pass
	locals   map[*types.Var]*readValue
	assigned map[*types.Var]*localSources
}

type readValue struct {
	values  []built
	reading bool
}

type localSources struct {
	values []ast.Expr
	zero   bool
	unseen bool
}

func (s *scan) scanFile(file *ast.File) map[removal]token.Pos {
	consumed := map[ast.Node]bool{}
	found := map[removal]token.Pos{}
	ast.Inspect(file, func(node ast.Node) bool {
		expression, ok := node.(ast.Expr)
		if !ok || consumed[node] || !s.buildsAString(expression) {
			return true
		}
		reading := evaluation{scan: s, consumed: consumed}
		for _, value := range reading.value(expression) {
			for removal, at := range removalsIn(value) {
				if _, ok := found[removal]; !ok {
					found[removal] = at
				}
			}
		}
		return true
	})
	return found
}

func (s *scan) buildsAString(expression ast.Expr) bool {
	switch x := expression.(type) {
	case *ast.BasicLit:
		return x.Kind == token.STRING
	case *ast.BinaryExpr:
		return x.Op == token.ADD
	case *ast.CallExpr:
		_, formats := s.formatAt(x)
		return formats
	}
	return false
}

var printfFormats = map[string]int{"Sprintf": 0, "Errorf": 0, "Printf": 0, "Fprintf": 1, "Appendf": 1}

func (s *scan) formatAt(call *ast.CallExpr) (int, bool) {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return 0, false
	}
	qualifier, ok := selector.X.(*ast.Ident)
	if !ok {
		return 0, false
	}
	if imported, ok := s.pass.TypesInfo.Uses[qualifier].(*types.PkgName); !ok || imported.Imported().Path() != "fmt" {
		return 0, false
	}
	at, ok := printfFormats[selector.Sel.Name]
	return at, ok && at < len(call.Args)
}

func assignments(pass *analysis.Pass, files []*ast.File) map[*types.Var]*localSources {
	assigned := map[*types.Var]*localSources{}
	of := func(name ast.Expr) *localSources {
		ident, ok := name.(*ast.Ident)
		if !ok {
			return nil
		}
		variable, ok := pass.TypesInfo.ObjectOf(ident).(*types.Var)
		if !ok || variable.IsField() {
			return nil
		}
		held := assigned[variable]
		if held == nil {
			held = &localSources{}
			assigned[variable] = held
		}
		return held
	}
	for _, file := range files {
		ast.Inspect(file, func(node ast.Node) bool {
			switch x := node.(type) {
			case *ast.AssignStmt:
				for i, target := range x.Lhs {
					if held := of(target); held != nil {
						if (x.Tok == token.DEFINE || x.Tok == token.ASSIGN) && len(x.Rhs) == len(x.Lhs) {
							held.values = append(held.values, x.Rhs[i])
						} else {
							held.unseen = true
						}
					}
				}
			case *ast.RangeStmt:
				if held := of(x.Key); held != nil {
					held.unseen = true
				}
				if held := of(x.Value); held != nil {
					literal, ok := ast.Unparen(x.X).(*ast.CompositeLit)
					if !ok {
						held.unseen = true
						break
					}
					for _, element := range literal.Elts {
						if pair, ok := element.(*ast.KeyValueExpr); ok {
							element = pair.Value
						}
						held.values = append(held.values, element)
					}
				}
			case *ast.ValueSpec:
				for i, name := range x.Names {
					if held := of(name); held != nil {
						switch {
						case len(x.Values) == len(x.Names):
							held.values = append(held.values, x.Values[i])
						case len(x.Values) == 0 && x.Type != nil && types.Identical(pass.TypesInfo.TypeOf(x.Type), types.Typ[types.String]):
							held.zero = true
						default:
							held.unseen = true
						}
					}
				}
			case *ast.UnaryExpr:
				if held := of(x.X); x.Op == token.AND && held != nil {
					held.unseen = true
				}
			}
			return true
		})
	}
	return assigned
}

func (s *scan) local(variable *types.Var) []built {
	if held := s.locals[variable]; held != nil {
		if held.reading {
			return placeholder(variable.Name())
		}
		return held.values
	}
	held := &readValue{reading: true}
	s.locals[variable] = held
	sources := s.assigned[variable]
	parameter := variable.Kind() == types.ParamVar || variable.Kind() == types.ResultVar || variable.Kind() == types.RecvVar
	var values []built
	unseen := sources == nil || sources.unseen || parameter
	if sources != nil {
		if sources.zero {
			values = append(values, built{})
		}
		reading := evaluation{scan: s}
		for _, source := range sources.values {
			values = append(values, reading.value(source)...)
		}
	}
	if unseen || len(values) == 0 {
		values = append(values, placeholder(variable.Name())...)
	}
	if values = distinct(values); len(values) > valueLimit {
		values = placeholder(variable.Name())
	}
	held.values, held.reading = values, false
	return values
}

func placeholder(name string) []built {
	return []built{{{text: "«" + name + "»"}}}
}

func distinct(values []built) []built {
	if len(values) <= 1 {
		return values
	}
	seen := map[string]bool{}
	var answer []built
	for _, value := range values {
		var key strings.Builder
		for _, piece := range value {
			fmt.Fprintf(&key, "%d %t %t %q;", piece.line, piece.multiline, piece.borrowed, piece.text)
		}
		if !seen[key.String()] {
			seen[key.String()] = true
			answer = append(answer, value)
		}
	}
	return answer
}

func joined(a, b, fallback []built) []built {
	var alone []built
	if len(b) > 1 && len(a)*len(b) > valueLimit {
		b, alone = fallback, b
	}
	answer := make([]built, 0, len(a)*len(b)+len(alone))
	for _, left := range a {
		for _, right := range b {
			answer = append(answer, append(slices.Clip(left), right...))
		}
	}
	return append(answer, alone...)
}

type evaluation struct {
	scan     *scan
	consumed map[ast.Node]bool
}

func (e evaluation) value(expression ast.Expr) []built {
	switch x := expression.(type) {
	case *ast.BasicLit:
		e.consume(x)
		text, err := strconv.Unquote(x.Value)
		if x.Kind != token.STRING || err != nil {
			return e.unseen(x)
		}
		return []built{{{text: text, line: e.line(x), pos: x.Pos(), multiline: strings.HasPrefix(x.Value, "`")}}}
	case *ast.ParenExpr:
		return e.value(x.X)
	case *ast.BinaryExpr:
		if x.Op != token.ADD {
			return e.unseen(x)
		}
		e.consume(x)
		return joined(e.value(x.X), e.value(x.Y), e.unseen(x.Y))
	case *ast.CallExpr:
		if at, ok := e.scan.formatAt(x); ok {
			e.consume(x)
			return e.formatted(x, at)
		}
		if len(x.Args) == 1 && !x.Ellipsis.IsValid() && e.conversion(x.Fun) {
			return e.value(x.Args[0])
		}
	case *ast.Ident:
		return e.named(x)
	case *ast.SelectorExpr:
		if object, ok := e.scan.pass.TypesInfo.Uses[x.Sel].(*types.Const); ok && object.Pkg() != nil &&
			report.InModule(object.Pkg().Path()) {
			if text, ok := stringValue(object); ok {
				return e.borrowed(x, []built{{{text: text}}})
			}
		}
	}
	return e.unseen(expression)
}

func (e evaluation) conversion(fun ast.Expr) bool {
	name, ok := ast.Unparen(fun).(*ast.Ident)
	return ok && e.scan.pass.TypesInfo.Uses[name] == types.Universe.Lookup("string")
}

func (e evaluation) named(name *ast.Ident) []built {
	switch object := e.scan.pass.TypesInfo.ObjectOf(name).(type) {
	case *types.Const:
		if text, ok := stringValue(object); ok {
			return e.borrowed(name, []built{{{text: text}}})
		}
	case *types.Var:
		switch object.Kind() {
		case types.LocalVar, types.ParamVar, types.ResultVar, types.RecvVar:
			return e.borrowed(name, e.scan.local(object))
		}
	}
	return e.unseen(name)
}

func stringValue(object *types.Const) (string, bool) {
	if object.Val().Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(object.Val()), true
}

func (e evaluation) formatted(call *ast.CallExpr, at int) []built {
	arguments := call.Args[at+1:]
	if call.Ellipsis.IsValid() {
		arguments = nil
	}
	argument := func(index int) []built {
		if index < 0 || index >= len(arguments) {
			return e.unseen(call)
		}
		return e.borrowed(arguments[index], evaluation{scan: e.scan}.value(arguments[index]))
	}
	var answer []built
	for _, format := range e.value(call.Args[at]) {
		made := []built{nil}
		var reading sqltext.Printf
		if !call.Ellipsis.IsValid() {
			reading = sqltext.NewPrintf(len(arguments))
		}
		for _, piece := range format {
			from := 0
			for i := 0; i < len(piece.text); i++ {
				if piece.text[i] != '%' {
					continue
				}
				verb, end, taken := reading.Directive(piece.text, i)
				made = joined(made, []built{{piece.slice(from, i)}}, nil)
				var substituted []built
				switch verb {
				case '%':
					substituted = []built{{piece.slice(i+1, end)}}
				case 's', 'v':
					substituted = argument(taken)
				case 'q':
					for _, value := range argument(taken) {
						substituted = append(substituted, built{{text: strconv.Quote(value.text()), line: e.line(call), pos: call.Pos(), borrowed: true}})
					}
				default:
					substituted = e.unseen(call)
				}
				made = joined(made, substituted, e.unseen(call))
				from, i = end, end-1
			}
			made = joined(made, []built{{piece.slice(from, len(piece.text))}}, nil)
		}
		answer = append(answer, made...)
	}
	return distinct(answer)
}

func (e evaluation) borrowed(at ast.Expr, values []built) []built {
	answer := make([]built, 0, len(values))
	for _, value := range values {
		answer = append(answer, built{{text: value.text(), line: e.line(at), pos: at.Pos(), borrowed: true}})
	}
	return distinct(answer)
}

func (e evaluation) unseen(expression ast.Expr) []built {
	answer := placeholder(unseenName(expression))
	answer[0][0].line = e.line(expression)
	answer[0][0].pos = expression.Pos()
	return answer
}

func unseenName(expression ast.Expr) string {
	switch x := expression.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		if base := unseenName(x.X); base != "?" {
			return base + "." + x.Sel.Name
		}
	case *ast.ParenExpr:
		return unseenName(x.X)
	}
	return "?"
}

func (e evaluation) consume(node ast.Node) {
	if e.consumed != nil {
		e.consumed[node] = true
	}
}

func (e evaluation) line(node ast.Node) int {
	return e.scan.pass.Fset.PositionFor(node.Pos(), false).Line
}
