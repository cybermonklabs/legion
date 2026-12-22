// Package sqltext folds the text of each string expression of a package of the module, as the
// code rules that read SQL read a statement: a string literal, or a + chain of literals,
// constants and package-level string variables, lower-cased but for what Postgres reads by its
// case, with each run of whitespace collapsed to one space (Collapse), so a clause written across
// several lines of a raw string, or split between constants, reads as one statement. A
// constant's value comes from go/types, of whichever package of the module declares it, and a
// package-level variable of another package from the fact its own package's pass exports. Only
// the module's own files are read, so a package of another module gives the fold no text: its
// constants and variables are no part of a statement's known text. Printf reads the directives of
// a printf format as package fmt does, for the rules that read a statement a formatting function
// of fmt builds, and TablePattern names a table in the patterns the rules read a statement with.
//
// Analyzer holds no rule and reports nothing. The rules that read folded text require it and
// read its Result; it stays out of lint.Analyzers, and the multichecker runs it because they
// require it.
package sqltext

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Analyzer folds the string expressions of each package of the module and gives the rules that
// require it the statements of the package's files (Result).
var Analyzer = &analysis.Analyzer{
	Name:       "sqltext",
	Doc:        "folds the text of each string expression of a package of the module for the code rules that read SQL; it holds no rule and reports nothing",
	Run:        run,
	FactTypes:  []analysis.Fact{new(varText)},
	ResultType: reflect.TypeFor[*Result](),
}

// varText is the text of a package-level variable of the module, as its own package's fold reads
// its value, so the pass of a package that names the variable folds it into a statement.
type varText struct {
	Text string
}

func (*varText) AFact() {}

func (f *varText) String() string { return strconv.Quote(f.Text) }

// Result is the fold of one package's pass.
type Result struct {
	// Files is each file of the pass, in the pass's order, with its statements. A package of
	// another module has none.
	Files []File
	fold  *folder
}

// File is one file of the pass and the statements it holds.
type File struct {
	Syntax *ast.File
	// Name is the file's own name, not one a //line directive gives it.
	Name string
	// Test is whether Name ends _test.go. The rules that read SQL judge the non-test files alone,
	// so each passes over every statement of a test file.
	Test bool
	// statements folds the file's statements the first time Statements is called.
	statements func() []Statement
}

// Statements is each statement of the file, in the order a walk of the file finds them. The file
// is folded the first time a rule asks, once however many of the pass's analyzers ask at the same
// time, so a pass whose rules read no statement of the file (a test file, go vet's facts-only
// pass) never folds it.
func (f File) Statements() []Statement {
	return f.statements()
}

// Statement is one string expression the fold reads as text.
type Statement struct {
	// Expr is the expression, the whole of a + chain: its operands are not statements of their
	// own.
	Expr ast.Expr
	// Function is the function declared at the top level of the file whose declaration holds the
	// statement, its function literals included, by the name it goes by in its package
	// (astread.FuncName: "F", or "Recv.Name" for a method); empty outside any function.
	Function string
	// Value is the name of the package-level constant or variable whose declaration holds the
	// statement outside any function, the names of a declaration of several comma-joined where its
	// values are not one per name (`a, b = f()`); empty in a function and in no value (an import
	// path, a struct tag).
	Value string
	// Text is the expression's text, lower-cased, each run of whitespace one space.
	Text string
}

// Text is the text of expression as the fold reads it, neither lower-cased nor collapsed. A
// string literal is its text. A name is the value of the package-level constant or string
// variable of the module it names, bare in its own package or qualified by its package. A + chain
// is its operands' texts joined, where at least one operand has text: an operand that has none (a
// call, a runtime value) is replaced by the string literals within it (LiteralsWithin), padded
// with a space on each side, so a clause a runtime value is built around is still read, and no
// fragment welds itself to the operand beyond it. Nothing is inserted between two operands that
// both have text, so a keyword split across a + ("for upd" + "ate") reads as one word. Anything
// else has no text, and ok is false.
func (r *Result) Text(expression ast.Expr) (text string, ok bool) {
	return r.fold.text(expression)
}

// In is every statement under node, a declaration, a function body or one expression of a file
// of the pass: each outermost expression that has text. Its statements carry no Function and no
// Value.
func (r *Result) In(node ast.Node) []Statement {
	return r.fold.statementsIn(node, "", "")
}

// whitespace is a run of whitespace, which a statement's text collapses to one space.
var whitespace = regexp.MustCompile(`\s+`)

// Collapse is text as a statement's Text reads it: each run of whitespace one space, and
// lower-cased but for a double-quoted identifier and a dollar quote's tag, which Postgres reads by
// their case (caseKept), so a quoted "NOW" stays a name other than now.
func Collapse(text string) string {
	return whitespace.ReplaceAllString(caseKept(text), " ")
}

// caseKept is text lower-cased but for each double-quoted identifier and each dollar quote's tag,
// read as Postgres's scanner reads text from a statement's start: past comments, which nest, and
// string literals, whose escape form an E before the quote marks, a quote within neither starts an
// identifier, and a $ that no identifier's character comes before starts a dollar quote where a
// tag follows it, which only the same tag ends.
func caseKept(text string) string {
	var out strings.Builder
	lowered := 0
	keep := func(from, to int) {
		out.WriteString(strings.ToLower(text[lowered:from]))
		out.WriteString(text[from:to])
		lowered = to
	}
	for at := 0; at < len(text); {
		switch rest := text[at:]; {
		case strings.HasPrefix(rest, "--"):
			end := strings.IndexByte(rest, '\n')
			if end < 0 {
				end = len(rest)
			}
			at += end
		case strings.HasPrefix(rest, "/*"):
			at += blockCommentLength(rest)
		case rest[0] == '\'':
			escaped := at > 0 && (text[at-1] == 'e' || text[at-1] == 'E') && (at == 1 || !identifierByte(text[at-2]))
			at += literalLength(rest, '\'', escaped)
		case rest[0] == '"':
			end := at + literalLength(rest, '"', false)
			keep(at, end)
			at = end
		case rest[0] == '$' && (at == 0 || !identifierByte(text[at-1])) && dollarTag(rest) != "":
			tag := dollarTag(rest)
			keep(at, at+len(tag))
			at += len(tag)
			if closing := strings.Index(text[at:], tag); closing >= 0 {
				at += closing
				keep(at, at+len(tag))
				at += len(tag)
			} else {
				at = len(text)
			}
		default:
			at++
		}
	}
	out.WriteString(strings.ToLower(text[lowered:]))
	return out.String()
}

// blockCommentLength is the length of the block comment text starts with, the comments nested in
// it included, or of text where it does not end.
func blockCommentLength(text string) int {
	depth := 0
	for at := 0; at+1 < len(text); at++ {
		switch text[at : at+2] {
		case "/*":
			depth++
			at++
		case "*/":
			depth--
			at++
			if depth == 0 {
				return at + 1
			}
		}
	}
	return len(text)
}

// literalLength is the length of the literal text starts with, quoted by quote, which a doubled
// quote does not end, nor, where escaped, a quote after a backslash; or of text where it does not
// end.
func literalLength(text string, quote byte, escaped bool) int {
	for at := 1; at < len(text); at++ {
		switch {
		case escaped && text[at] == '\\':
			at++
		case text[at] == quote && at+1 < len(text) && text[at+1] == quote:
			at++
		case text[at] == quote:
			return at + 1
		}
	}
	return len(text)
}

// dollarTag is the tag text starts with, "$$" or "$" with an identifier and a "$" after it, as
// Postgres's scanner reads a dollar quote's delimiter; "" where text starts with none.
func dollarTag(text string) string {
	for at := 1; at < len(text); at++ {
		switch b := text[at]; {
		case b == '$':
			return text[:at+1]
		case b == '_' || b >= 0x80 || 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z' || at > 1 && '0' <= b && b <= '9':
		default:
			return ""
		}
	}
	return ""
}

// identifierByte reports whether b can be a byte of an identifier Postgres reads past its first.
func identifierByte(b byte) bool {
	return b == '_' || b == '$' || b >= 0x80 || 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z' || '0' <= b && b <= '9'
}

// TablePattern is the source of a regular expression that matches table as a statement names it:
// bare, qualified by schema public, quoted, or both, and not as the start of a longer name. What
// may stand before it, such as a from, is each rule's own pattern to match.
func TablePattern(table string) string {
	name := regexp.QuoteMeta(table)
	return `(?:"?public"?\.)?(?:"` + name + `"|` + name + `\b)`
}

// folder folds the expressions of one pass.
type folder struct {
	pass *analysis.Pass
	// vars is the text of each package-level variable of the pass's package whose value has
	// text.
	vars map[*types.Var]string
}

func run(pass *analysis.Pass) (any, error) {
	fold := &folder{pass: pass, vars: map[*types.Var]string{}}
	result := &Result{fold: fold}
	if !inModule(pass.Pkg) {
		return result, nil
	}
	for _, file := range pass.Files {
		// A file the go command generates, such as a test binary's main, is no source of the
		// module: the fold reads the module's .go files alone.
		if name := pass.Fset.File(file.Pos()).Name(); strings.HasSuffix(name, ".go") {
			result.Files = append(result.Files, File{Syntax: file, Name: name, Test: strings.HasSuffix(name, "_test.go")})
		}
	}
	if err := fold.settle(result.Files); err != nil {
		return nil, err
	}
	for object, text := range fold.vars {
		// Only an exported variable can be named by another package, the reader of the fact; the
		// package's own pass reads every variable from fold.vars.
		if object.Exported() {
			pass.ExportObjectFact(object, &varText{Text: text})
		}
	}
	for index := range result.Files {
		syntax := result.Files[index].Syntax
		result.Files[index].statements = sync.OnceValue(func() []Statement { return fold.statementsOf(syntax) })
	}
	return result, nil
}

// inModule is whether pkg is a package of the module.
func inModule(pkg *types.Package) bool {
	return pkg != nil && report.InModule(pkg.Path())
}

// settle reads the text of each package-level variable of the package that is declared one name
// to one value. A variable is routinely written from another (a row shape's columns, then its
// select), so the texts are read to a fixpoint: every declaration is read again against the
// previous round's texts until a round changes nothing. A variable read before the one it names
// has settled holds a gap where that one's text goes, so a round can change a text already read,
// and the iteration is bounded by the number of declarations and fails rather than spinning. A
// name is its types.Object, which no other declaration shares, so two packages of one name that
// declare a name with different values are told apart.
func (f *folder) settle(files []File) error {
	type declaration struct {
		object *types.Var
		value  ast.Expr
	}
	var declarations []declaration
	for _, file := range files {
		for _, declared := range file.Syntax.Decls {
			general, ok := declared.(*ast.GenDecl)
			if !ok || general.Tok != token.VAR {
				continue
			}
			for _, spec := range general.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok || len(value.Names) != len(value.Values) {
					continue
				}
				for index, name := range value.Names {
					if object, ok := f.pass.TypesInfo.Defs[name].(*types.Var); ok && name.Name != "_" {
						declarations = append(declarations, declaration{object: object, value: value.Values[index]})
					}
				}
			}
		}
	}
	for range len(declarations) + 1 {
		resolved := make(map[*types.Var]string, len(f.vars))
		for _, declared := range declarations {
			if text, ok := f.text(declared.value); ok {
				resolved[declared.object] = text
			}
		}
		if maps.Equal(resolved, f.vars) {
			return nil
		}
		f.vars = resolved
	}
	return fmt.Errorf("sqltext: the package-level variables of %s did not settle in %d rounds", f.pass.Pkg.Path(), len(declarations)+1)
}

// statementsOf is every statement of file, each with the function or the package-level value
// whose declaration holds it.
func (f *folder) statementsOf(file *ast.File) []Statement {
	var statements []Statement
	// locate adds the statements under node, which is in function or, outside any function, in
	// the package-level value named value.
	locate := func(node ast.Node, function, value string) {
		statements = append(statements, f.statementsIn(node, function, value)...)
	}
	for _, declared := range file.Decls {
		general, ok := declared.(*ast.GenDecl)
		if !ok {
			function := ""
			if fn, ok := declared.(*ast.FuncDecl); ok {
				function = astread.FuncName(fn)
			}
			locate(declared, function, "")
			continue
		}
		for _, spec := range general.Specs {
			values, ok := spec.(*ast.ValueSpec)
			if !ok {
				locate(spec, "", "")
				continue
			}
			// Each part of the spec is walked in the order ast.Walk takes it, so the statements
			// come out as a walk of the whole spec finds them: the names, the type, the values.
			// A name and, one per name, its value are in that name; the rest is in all of them.
			names := make([]string, len(values.Names))
			for index, name := range values.Names {
				names[index] = name.Name
				locate(name, "", name.Name)
			}
			every := strings.Join(names, ", ")
			if values.Type != nil {
				locate(values.Type, "", every)
			}
			for index, value := range values.Values {
				if len(values.Values) == len(values.Names) {
					locate(value, "", names[index])
				} else {
					locate(value, "", every)
				}
			}
		}
	}
	return statements
}

// statementsIn is every statement under node, each in function or value: each outermost
// expression that has text, lower-cased with its whitespace collapsed.
func (f *folder) statementsIn(node ast.Node, function, value string) []Statement {
	var statements []Statement
	ast.Inspect(node, func(visited ast.Node) bool {
		expression, ok := visited.(ast.Expr)
		if !ok {
			return true
		}
		text, ok := f.text(expression)
		if !ok {
			return true
		}
		statements = append(statements, Statement{
			Expr:     expression,
			Function: function,
			Value:    value,
			Text:     Collapse(text),
		})
		// The whole concatenation is one statement; its parts are not statements of their own.
		return false
	})
	return statements
}

// text is Result.Text.
func (f *folder) text(expression ast.Expr) (string, bool) {
	switch node := expression.(type) {
	case *ast.BasicLit:
		if node.Kind != token.STRING {
			return "", false
		}
		text, err := strconv.Unquote(node.Value)
		if err != nil {
			return "", false
		}
		return text, true
	case *ast.Ident:
		return f.named(node)
	case *ast.SelectorExpr:
		if _, ok := node.X.(*ast.Ident); !ok {
			// A method call on an expression (tx.QueryRow(...).Scan) is not text, and reading it
			// as text would prune the call holding the statement.
			return "", false
		}
		return f.named(node.Sel)
	case *ast.BinaryExpr:
		if node.Op != token.ADD {
			return "", false
		}
		left, leftOK := f.text(node.X)
		right, rightOK := f.text(node.Y)
		if !leftOK && !rightOK {
			return "", false
		}
		// An operand that has no text contributes its own string literals instead, joined by a
		// space, so a clause they spell is still part of the statement rather than a gap that
		// hides it: strings.Join([]string{"for", "update"}, " ") is read, though no one literal
		// spells the clause. The splice is padded on both sides, so a fragment can never weld
		// itself to the operand beyond it.
		if !leftOK {
			left = " " + LiteralsWithin(node.X) + " "
		}
		if !rightOK {
			right = " " + LiteralsWithin(node.Y) + " "
		}
		return left + right, true
	}
	return "", false
}

// named is the text of the package-level constant or variable of the module that name names: a
// constant's string value through go/types, a variable of this package from the fixpoint
// (settle), and one of another package from the fact its package exports. A local name, a
// parameter, a field, a function and a constant that is not a string have none.
func (f *folder) named(name *ast.Ident) (string, bool) {
	switch object := f.pass.TypesInfo.ObjectOf(name).(type) {
	case *types.Const:
		if !packageLevel(object) || !inModule(object.Pkg()) || object.Val().Kind() != constant.String {
			return "", false
		}
		return constant.StringVal(object.Val()), true
	case *types.Var:
		if !packageLevel(object) {
			return "", false
		}
		if object.Pkg() == f.pass.Pkg {
			text, ok := f.vars[object]
			return text, ok
		}
		var fact varText
		if f.pass.ImportObjectFact(object, &fact) {
			return fact.Text, true
		}
	}
	return "", false
}

// packageLevel is whether object is declared at its package's level. The blank identifier
// declares no object of a scope, so it names nothing.
func packageLevel(object types.Object) bool {
	return object.Pkg() != nil && object.Parent() == object.Pkg().Scope()
}

// LiteralsWithin is every string literal inside an expression, joined by a space, so the words of
// a clause built at run time still reach the statement. It is loose on purpose: a literal that
// never reaches the query still lands in the text, and a rule's finding built from one reads as a
// word the statement did not spell.
func LiteralsWithin(expression ast.Expr) string {
	var parts []string
	ast.Inspect(expression, func(node ast.Node) bool {
		literal, ok := node.(*ast.BasicLit)
		if ok && literal.Kind == token.STRING {
			if text, err := strconv.Unquote(literal.Value); err == nil {
				parts = append(parts, text)
			}
		}
		return true
	})
	return strings.Join(parts, " ")
}
