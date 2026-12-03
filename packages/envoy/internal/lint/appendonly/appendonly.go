// Package appendonly holds the store to append-only (R1 of internal/dispatch/graphstore): no
// string a non-test Go file of the module holds or builds takes a row out of graph_nodes or
// graph_tuples. Since the erase left, nothing takes a row out of either: a relation that ends is
// a second tuple with Asserted false, appended after the one that stated it, so every fact the
// store was told stays and a read as of any moment answers what was true then. A statement that
// deleted a row would rewrite that history.
//
// The rule reports each delete from, truncate or drop table that names graph_nodes or
// graph_tuples (storeRowRemoval), at the line of its verb. A statement whose table name is built
// at run time counts too, where the analyzer can see the table the name holds: the strings a file
// builds with +, with constants, with a function's local variables and with fmt's formatting
// functions are each read as every statement they may make (evaluation). A package-level
// variable may be assigned in any file of its package, so it is read as a name that stands for
// any table. Tests delete the fixture rows they wrote, so no _test.go file is read. A drop
// trigger on graph_nodes drops a trigger and no row, so it is no such statement. The store's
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
	"unicode/utf8"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// Analyzer reports each statement a non-test file holds or builds that takes a row out of
// graph_nodes or graph_tuples.
var Analyzer = &analysis.Analyzer{
	Name: "appendonly",
	Doc:  "reports a statement a non-test Go file holds or builds that deletes, truncates or drops rows of graph_nodes or graph_tuples, which the store keeps append-only",
	Run:  run,
}

// sqlIdentifier matches one SQL identifier: a bare one, or a quoted one, inside which a doubled
// quote stands for one.
const sqlIdentifier = `(?:[a-z_][a-z0-9_$]*|"(?:[^"]|"")+")`

// removalName is one name a statement writes: a SQL identifier, or the placeholder the analyzer
// writes for a Go name whose value it cannot see.
const removalName = `(?:` + sqlIdentifier + `|«[^«»]*»)`

// removalTable is a table as a statement names it, under its schema and its database where it
// names them, with a space or none round each dot.
const removalTable = removalName + `(?:\s*\.\s*` + removalName + `){0,2}`

// storeTables is the store's two tables, as storeRowRemoval and storeTableName match them.
const storeTables = `graph_(?:nodes|tuples)`

// storeRowRemoval matches one statement that takes rows out of the store, in any case and over
// any whitespace: a delete from graph_nodes or graph_tuples, and a truncate or a drop table whose
// list of tables holds one of them. A table is named bare, quoted or under its schema; a quoted
// name is matched in its own case, as Postgres reads it. The name must end where the match does,
// so graph_nodes_x, and graph_nodes as the schema of another table, are not it. Group 1 is the
// clause, from its verb to the store's table. A drop trigger on graph_nodes, an insert into
// graph_tuples and an update of graph_nodes take no row out and are not matched. Its words are
// apart by \s+, so this source folds to no removal of its own.
var storeRowRemoval = regexp.MustCompile(`(?i)\b(` +
	`(?:delete\s+from\s+(?:only\s+)?` +
	`|truncate\s+(?:table\s+)?(?:(?:only\s+)?` + removalTable + `(?:\s*\*)?\s*,\s*)*(?:only\s+)?` +
	`|drop\s+table\s+(?:if\s+exists\s+)?(?:` + removalTable + `\s*,\s*)*)` +
	`(?:` + removalName + `\s*\.\s*){0,2}(?:` + storeTables + `|(?-i:"` + storeTables + `"))` +
	`)(?:\s*(?:[^a-z0-9_$.\s]|\z)|\s+[^.\s])`)

// storeTableName is the run of text every statement storeRowRemoval matches holds: graph_nodes or
// graph_tuples, in any case, as storeRowRemoval reads them (storeTables).
var storeTableName = regexp.MustCompile(`(?i)` + storeTables)

func run(pass *analysis.Pass) (any, error) {
	var files []*ast.File
	for _, file := range pass.Files {
		// A file the go command generates, such as a test binary's main, is no source of the
		// module, and a test deletes the fixture rows it wrote.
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

// segment is one piece of a string the analyzer read, with where the source holds it.
type segment struct {
	text string
	// line is the line of the file the piece starts on, and pos the place in the file it was
	// read from, where that is on line.
	line int
	pos  token.Pos
	// multiline is whether text's line breaks are the source's own, as a raw string's are, so
	// a piece after one is on a later line than line.
	multiline bool
	// borrowed is whether text is what a constant, a variable or a formatted argument holds,
	// which the analyzer reads on its own where that is written: a statement wholly inside it is
	// found there, and is not found a second time where it is used.
	borrowed bool
}

// built is one string the analyzer read, as the pieces it is built from.
type built []segment

// text is the string itself.
func (b built) text() string {
	var text strings.Builder
	for _, piece := range b {
		text.WriteString(piece.text)
	}
	return text.String()
}

// slice is the part of piece from byte from to byte to, on the line that part starts on.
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

// removal is one statement found that takes rows out of the store: the line its verb is on, and
// the clause as the analyzer read it.
type removal struct {
	line   int
	clause string
}

// removalsIn is every statement of value that takes rows out of the store, once its SQL comments
// are gone, each on the line of the piece its verb is in, with the place that piece was read
// from. A statement wholly inside a borrowed piece is left to the read of the place that piece is
// written.
func removalsIn(value built) map[removal]token.Pos {
	text := value.text()
	// A removal names graph_nodes or graph_tuples (storeTableName) in the text that
	// pgmigrate.WithoutComments leaves. WithoutComments only turns the bytes of a comment into
	// spaces, and no space is part of that run, so it cannot make the run where text holds none:
	// a text that does not hold it holds no removal, and is not read further.
	if !storeTableName.MatchString(text) {
		return nil
	}
	starts := make([]int, len(value))
	length := 0
	for i, piece := range value {
		starts[i] = length
		length += len(piece.text)
	}
	// pgmigrate.WithoutComments blanks each comment byte for byte, a line break kept, so an offset
	// into statement is one into the pieces, and reads a dollar quote's body as SQL too.
	statement := pgmigrate.WithoutComments(text)
	removals := map[removal]token.Pos{}
	for _, match := range storeRowRemoval.FindAllStringSubmatchIndex(statement, -1) {
		start, end := match[2], match[3]
		// The pieces lie in order, so the first that ends past start holds it.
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

// valueLimit is how many strings the analyzer follows for one expression. A name that may hold
// more, and a + whose two sides would make more, are read as a placeholder past it, as a name the
// analyzer cannot see is, so its work never grows as the product of every name in a statement.
const valueLimit = 256

// scan reads the non-test files of one package for statements that take rows out of the store.
type scan struct {
	pass *analysis.Pass
	// locals is what each local variable may hold, read once; a value still being read is one
	// that names itself, which the analyzer cannot see.
	locals map[*types.Var]*readValue
	// assigned is what each local variable of the files is given.
	assigned map[*types.Var]*localSources
}

// readValue is what one name may hold, and whether the analyzer is still reading it.
type readValue struct {
	values  []built
	reading bool
}

// localSources is what one local variable is given: each expression it is assigned or declared
// with, whether its zero string is one of its values, and whether it is given anything the
// analyzer cannot read as an expression, such as a parameter's argument or one result of a call.
type localSources struct {
	values []ast.Expr
	zero   bool
	unseen bool
}

// scanFile tests every string the file holds or builds: each string literal, each + and each
// call of a formatting function of fmt. A part read into a larger string is not read again on
// its own, so a statement is found once, in the whole it is part of. It answers each removal with
// the place its verb's piece was read from.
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

// buildsAString is whether expression is one the analyzer reads a string from as a whole.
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

// printfFormats is the argument each formatting function of fmt takes its format at.
var printfFormats = map[string]int{"Sprintf": 0, "Errorf": 0, "Printf": 0, "Fprintf": 1, "Appendf": 1}

// formatAt is the argument call takes its format at, when call is one of printfFormats, called
// through the name the file imports fmt under.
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

// assignments is what each local variable of files is given, read from the files once: each
// assignment and declaration of it, each value a range over a composite literal gives it, and
// whether it is ever given anything else, or has its address taken and may be written through
// it.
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

// local is every string the local variable may hold: what each expression it is given may
// hold, its zero string where it is declared without one, and a placeholder where it is also
// given something the analyzer cannot see (a parameter is given its argument), read once.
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

// placeholder is the string the analyzer reads a name it cannot see as: one that stands for any
// table, and is neither graph_nodes nor graph_tuples.
func placeholder(name string) []built {
	return []built{{{text: "«" + name + "»"}}}
}

// distinct is values without a string read twice from the same pieces.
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

// joined is every string a + b may be: each of a's followed by each of b's, with their pieces.
// Past valueLimit of them, b is read as fallback after each of a's, and each of b's is read
// alone besides, so a statement written wholly inside b is still found.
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

// evaluation reads the strings an expression of the package may hold.
type evaluation struct {
	scan *scan
	// consumed is where an expression read in place marks each part it reads, so the analyzer
	// does not read that part again on its own; nil for one read where it is borrowed.
	consumed map[ast.Node]bool
}

// value is every string expression may hold. A string literal holds its own; a + holds each of
// its left's followed by each of its right's; a name holds what its constant or its local
// variable may (named), and a qualified name the value of a constant of the module; a
// conversion to string holds what its argument does; a call of a formatting function of fmt
// holds its format with its arguments in it (formatted). Anything else is a placeholder.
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

// conversion is whether a call of fun with one argument is a conversion to string, which holds
// what its argument does.
func (e evaluation) conversion(fun ast.Expr) bool {
	name, ok := ast.Unparen(fun).(*ast.Ident)
	return ok && e.scan.pass.TypesInfo.Uses[name] == types.Universe.Lookup("string")
}

// named is every string the name may hold: the value of the constant it names, of the package
// or of its function, or what the local variable it names may hold. A variable of the package's
// level may be assigned in any of its files, and anything else is no string, so either is a
// placeholder.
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

// stringValue is the value of a string constant, from go/types.
func stringValue(object *types.Const) (string, bool) {
	if object.Val().Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(object.Val()), true
}

// formatted is every string a call of a formatting function of fmt may make: its format, with
// each %s and %v replaced by what the argument it takes may hold, each %q by that quoted, and
// each other verb by a placeholder, since a number or an error names no table. An argument is
// borrowed: the analyzer reads it where it is written, as the string it holds alone.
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
		next := 0
		for _, piece := range format {
			from := 0
			for i := 0; i < len(piece.text); i++ {
				if piece.text[i] != '%' {
					continue
				}
				verb, end, stars, explicit := printfVerb(piece.text, i)
				made = joined(made, []built{{piece.slice(from, i)}}, nil)
				next += stars
				if explicit >= 0 {
					next = explicit
				}
				var substituted []built
				switch verb {
				case '%':
					substituted = []built{{piece.slice(i+1, end)}}
				case 's', 'v':
					substituted = argument(next)
					next++
				case 'q':
					for _, value := range argument(next) {
						substituted = append(substituted, built{{text: strconv.Quote(value.text()), line: e.line(call), pos: call.Pos(), borrowed: true}})
					}
					next++
				default:
					substituted = e.unseen(call)
					next++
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

// printfVerb reads the directive of a format that starts at text[at], a '%': the verb that ends
// it, where the text after it starts, how many arguments a * of its width and precision take,
// and the argument an explicit [n] makes it take, -1 where it names none.
func printfVerb(text string, at int) (verb rune, end, stars, explicit int) {
	explicit = -1
	i := at + 1
	index := func() {
		if i < len(text) && text[i] == '[' {
			if closing := strings.IndexByte(text[i:], ']'); closing > 0 {
				if n, err := strconv.Atoi(text[i+1 : i+closing]); err == nil {
					explicit = n - 1
				}
				i += closing + 1
			}
		}
	}
	number := func() {
		if i < len(text) && text[i] == '*' {
			stars++
			i++
			return
		}
		for i < len(text) && '0' <= text[i] && text[i] <= '9' {
			i++
		}
	}
	for i < len(text) && strings.IndexByte("+-# 0", text[i]) >= 0 {
		i++
	}
	index()
	number()
	if i < len(text) && text[i] == '.' {
		i++
		index()
		number()
	}
	index()
	if i >= len(text) {
		return 0, i, stars, explicit
	}
	verb, size := utf8.DecodeRuneInString(text[i:])
	return verb, i + size, stars, explicit
}

// borrowed is values, each read as one borrowed piece on the line of at, where it is used.
func (e evaluation) borrowed(at ast.Expr, values []built) []built {
	answer := make([]built, 0, len(values))
	for _, value := range values {
		answer = append(answer, built{{text: value.text(), line: e.line(at), pos: at.Pos(), borrowed: true}})
	}
	return distinct(answer)
}

// unseen is the placeholder for expression, named by it where it is a name or a selector of
// names, on its line.
func (e evaluation) unseen(expression ast.Expr) []built {
	answer := placeholder(unseenName(expression))
	answer[0][0].line = e.line(expression)
	answer[0][0].pos = expression.Pos()
	return answer
}

// unseenName is the name a placeholder carries: the expression's own where it is a name or a
// selector of names, which is what a failure reads best, and ? for any other.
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

// consume marks node as read into the expression being read in place.
func (e evaluation) consume(node ast.Node) {
	if e.consumed != nil {
		e.consumed[node] = true
	}
}

// line is the line of the file node starts on, its own, not one a //line directive gives it.
func (e evaluation) line(node ast.Node) int {
	return e.scan.pass.Fset.PositionFor(node.Pos(), false).Line
}
