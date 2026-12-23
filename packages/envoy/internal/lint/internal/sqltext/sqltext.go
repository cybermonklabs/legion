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

type varText struct {
	Text string
}

func (*varText) AFact() {}

func (f *varText) String() string { return strconv.Quote(f.Text) }

// Result is the fold of one package's pass.
type Result struct {
	Files []File
	fold  *folder
}

// File is one file of the pass and the statements it holds.
type File struct {
	Syntax     *ast.File
	Name       string
	Test       bool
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
	Expr     ast.Expr
	Function string
	Value    string
	Text     string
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

type folder struct {
	pass *analysis.Pass
	vars map[*types.Var]string
}

func run(pass *analysis.Pass) (any, error) {
	fold := &folder{pass: pass, vars: map[*types.Var]string{}}
	result := &Result{fold: fold}
	if !inModule(pass.Pkg) {
		return result, nil
	}
	for _, file := range pass.Files {
		if name := pass.Fset.File(file.Pos()).Name(); strings.HasSuffix(name, ".go") {
			result.Files = append(result.Files, File{Syntax: file, Name: name, Test: strings.HasSuffix(name, "_test.go")})
		}
	}
	if err := fold.settle(result.Files); err != nil {
		return nil, err
	}
	for object, text := range fold.vars {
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

func inModule(pkg *types.Package) bool {
	return pkg != nil && report.InModule(pkg.Path())
}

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

func (f *folder) statementsOf(file *ast.File) []Statement {
	var statements []Statement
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
		return false
	})
	return statements
}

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
