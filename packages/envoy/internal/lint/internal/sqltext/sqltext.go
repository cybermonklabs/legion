// Package sqltext folds the text of each string expression of a package of the module, as the
// code rules that read SQL read a statement: a string literal, or a + chain of literals,
// constants and package-level string variables, lower-cased with each run of whitespace
// collapsed to one space, so a clause written across several lines of a raw string, or split
// between constants, reads as one statement. It is the module scan the Dispatch server's deleted
// source guards shared (internal/dispatch/api/module_source_test.go: literalText, stringConstants,
// sqlStatementsIn, sqlStatementsByFunction and literalsWithin), read per package: a constant's
// value comes from go/types, of whichever package of the module declares it, and a package-level
// variable of another package from the fact its own package's pass exports.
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
)

// modulePath is the import path of the module whose text the fold reads, packages/envoy. The
// module scan read the module's own files and nothing else, so a package of another module
// gives the fold no text: its constants and variables are no part of a statement's known text.
const modulePath = "github.com/sjawhar/envoy"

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
	// Test is whether Name ends _test.go. The module scan read no test file, so a rule that
	// judges what it judged passes over every statement of a test file.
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
	// statement, its function literals included, by its name, or as "Recv.Name" for a method;
	// empty outside any function.
	Function string
	// Value is the name of the package-level constant or variable whose declaration holds the
	// statement outside any function, the names of a declaration of several comma-joined where its
	// values are not one per name (`a, b = f()`); empty in a function and in no value (an import
	// path, a struct tag).
	Value string
	// Text is the expression's text, lower-cased, each run of whitespace one space.
	Text string
}

// Text is the text of expression as the fold reads it, neither lower-cased nor collapsed (the
// module scan's literalText). A string literal is its text. A name is the value of the
// package-level constant or string variable of the module it names, bare in its own package or
// qualified by its package. A + chain is its operands' texts joined, where at least one operand
// has text: an operand that has none (a call, a runtime value) is replaced by the string literals
// within it (literalsWithin), padded with a space on each side, so a clause a runtime value is
// built around is still read, and no fragment welds itself to the operand beyond it. Nothing is
// inserted between two operands that both have text, so a keyword split across a + ("for upd" +
// "ate") reads as one word. Anything else has no text, and ok is false.
func (r *Result) Text(expression ast.Expr) (text string, ok bool) {
	return r.fold.text(expression)
}

// In is every statement under node, a declaration, a function body or one expression of a file
// of the pass (the module scan's sqlStatementsIn): each outermost expression that has text. Its
// statements carry no Function and no Value.
func (r *Result) In(node ast.Node) []Statement {
	return r.fold.statementsIn(node, "", "")
}

// whitespace is a run of whitespace, which a statement's text collapses to one space.
var whitespace = regexp.MustCompile(`\s+`)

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
		// module: the module scan read the module's .go files alone.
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
	return pkg != nil && (pkg.Path() == modulePath || strings.HasPrefix(pkg.Path(), modulePath+"/"))
}

// settle reads the text of each package-level variable of the package that is declared one name
// to one value, as the module scan's stringConstants read every constant and variable. A variable
// is routinely written from another (a row shape's columns, then its select), so the texts are
// read to a fixpoint: every declaration is read again against the previous round's texts until a
// round changes nothing. A variable read before the one it names has settled holds a gap where
// that one's text goes, so a round can change a text already read, and the iteration is bounded
// by the number of declarations and fails rather than spinning. The module scan keyed a name by
// its package's name and dropped a name two packages of one name declared with different values;
// a name here is its types.Object, which no other declaration shares, so none is dropped.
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
// whose declaration holds it (the module scan's sqlStatementsByFunction).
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
				function = functionName(fn)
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

// functionName is the name a statement's Function gives fn: its own, or "Recv.Name" for a
// method, Recv its receiver's type name.
func functionName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	receiver := fn.Recv.List[0].Type
	for {
		switch x := receiver.(type) {
		case *ast.StarExpr:
			receiver = x.X
			continue
		case *ast.ParenExpr:
			receiver = x.X
			continue
		case *ast.IndexExpr:
			receiver = x.X
			continue
		case *ast.IndexListExpr:
			receiver = x.X
			continue
		case *ast.Ident:
			return x.Name + "." + fn.Name.Name
		}
		return fn.Name.Name
	}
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
			Text:     whitespace.ReplaceAllString(strings.ToLower(text), " "),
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
			left = " " + literalsWithin(node.X) + " "
		}
		if !rightOK {
			right = " " + literalsWithin(node.Y) + " "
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

// literalsWithin is every string literal inside an expression that has no text, joined by a
// space, so the words of a clause built at run time still reach the statement. It is loose on
// purpose: a literal that never reaches the query still lands in the text, and a rule's finding
// built from one reads as a word the statement did not spell.
func literalsWithin(expression ast.Expr) string {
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
