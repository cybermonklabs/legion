// Package sourcetest shares the module's Go AST and SQL-string reader between source inventories.
// It parses nothing until a test asks, and has no race build tag: callers run on both sides of one.
package sourcetest

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"maps"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// SQLWhitespace collapses the whitespace of a statement assembled across lines.
var SQLWhitespace = regexp.MustCompile(`\s+`)

// Source is a parsed Go file, with the positions that name each node's line.
type Source struct {
	Path      string
	File      *ast.File
	Positions *token.FileSet
}

// ModuleRoot is the Envoy module's root from a Dispatch package's test directory.
const ModuleRoot = "../../.."

// CachedModuleSources preserves a scan failure as well as its ASTs for non-testing helpers.
var CachedModuleSources = sync.OnceValues(func() ([]Source, error) { return ScanModuleSources(ModuleRoot) })

// ModuleSources reads every non-test Go file of the module once per test binary, including
// helper packages and testdata. Test controls use .go.txt so they are not production sources.
func ModuleSources(t *testing.T) []Source {
	t.Helper()
	sources, err := CachedModuleSources()
	if err != nil {
		t.Fatalf("scan dispatch sources: %v", err)
	}
	return sources
}

// ScanModuleSources parses each non-test Go file under root.
func ScanModuleSources(root string) ([]Source, error) {
	var sources []Source
	err := visitSources(root, false, func(source Source) { sources = append(sources, source) })
	return sources, err
}

// VisitTestSources parses one test file at a time and releases its AST after visit returns.
// Both production and test inventories use visitSources; only the file selection differs.
func VisitTestSources(t *testing.T, root string, visit func(Source)) {
	t.Helper()
	if err := visitSources(root, true, visit); err != nil {
		t.Fatal(err)
	}
}

func visitSources(root string, tests bool, visit func(Source)) error {
	positions := token.NewFileSet()
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if tests && entry.IsDir() && entry.Name() == "testdata" {
			return filepath.SkipDir
		}
		// This package is the scan itself, imported by tests alone: its strings are patterns and
		// messages, not statements, as they were while it was a _test.go file of package api.
		if !tests && entry.IsDir() && strings.HasSuffix(filepath.ToSlash(path), "/internal/dispatch/sourcetest") {
			return filepath.SkipDir
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") != tests {
			return nil
		}
		file, err := parser.ParseFile(positions, path, nil, 0)
		if err != nil {
			return err
		}
		visit(Source{Path: path, File: file, Positions: positions})
		return nil
	})
}

// StringConstants maps every package-level string constant of the module - and every `var` bound
// to the same shapes - to its value, keyed `<package>.<name>`, so a statement assembled from a
// shared row shape (`select ` + askRowColumns + askRowFrom + ...) is scanned with those pieces in
// place. The key carries the package because two packages may declare the same name over
// different SQL, and welding their values together would fabricate a statement that exists in
// neither.
//
// A constant is routinely written from another one - api's askRowColumns is docs.AskColumns plus
// its own columns - so the map is resolved to a fixpoint rather than in one pass: every
// declaration is re-read against the previous pass's map until a pass changes nothing. Resolving
// once would leave the inner constant a gap and drop its text from every statement built on the
// outer one. Dropping an ambiguous key can unresolve a chain that named it, so a pass takes keys
// away as well as adding them and the iteration is not monotone; it is bounded by the number of
// declarations and fails rather than spinning. It returns its error rather than failing a test, so
// the copy-lock guard's graph, built once for the test binary, can keep it.
func StringConstants(sources []Source, knownCalls ...map[string]string) (map[string]string, error) {
	return stringConstants(sources, LiteralText, knownCalls...)
}

// ExactStringConstants never promotes a partially assembled fragment into a known value:
// a caller that consumes it as executable SQL must still report the unresolved operand.
func ExactStringConstants(sources []Source, knownCalls ...map[string]string) (map[string]string, error) {
	builders := StringBuilders(sources)
	return stringConstants(sources, func(expression ast.Expr, pkg string, constants map[string]string) (string, bool) {
		text, err := StringText(expression, pkg, constants, builders)
		return text, err == nil
	}, knownCalls...)
}

func stringConstants(sources []Source, render func(ast.Expr, string, map[string]string) (string, bool), knownCalls ...map[string]string) (map[string]string, error) {
	type declaration struct {
		pkg   string
		key   string
		value ast.Expr
	}
	var declarations []declaration
	for _, source := range sources {
		file := source.File
		for _, declared := range file.Decls {
			general, ok := declared.(*ast.GenDecl)
			if !ok || (general.Tok != token.CONST && general.Tok != token.VAR) {
				continue
			}
			for _, spec := range general.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok || len(value.Names) != len(value.Values) {
					continue
				}
				for index, name := range value.Names {
					declarations = append(declarations, declaration{
						pkg:   file.Name.Name,
						key:   file.Name.Name + "." + name.Name,
						value: value.Values[index],
					})
				}
			}
		}
	}
	seeds := map[string]string{}
	for _, calls := range knownCalls {
		for key, value := range calls {
			seeds[key] = value
		}
	}
	constants := maps.Clone(seeds)
	for pass := 0; pass <= len(declarations); pass++ {
		resolved := maps.Clone(seeds)
		dropped := map[string]struct{}{}
		for _, declared := range declarations {
			if _, supplied := seeds[declared.key]; supplied {
				continue
			}
			text, ok := render(declared.value, declared.pkg, constants)
			if !ok {
				continue
			}
			if existing, clash := resolved[declared.key]; clash && existing != text {
				// Several directories declare a package of the same name (main,
				// config, store), so this key is not unique. Two different values
				// under it mean the name cannot be resolved: drop it and let it
				// render as a gap.
				dropped[declared.key] = struct{}{}
				delete(resolved, declared.key)
				continue
			}
			if _, gone := dropped[declared.key]; gone {
				continue
			}
			resolved[declared.key] = text
		}
		if maps.Equal(resolved, constants) {
			return constants, nil
		}
		constants = resolved
	}
	return nil, fmt.Errorf("string constants did not settle in %d passes", len(declarations)+1)
}

// SQLStatements returns every string expression in a parsed Go file - a literal or a
// concatenation of literals and known constants - lowercased with its whitespace collapsed, so
// a clause split across lines or constants reads as one statement.
func SQLStatements(file *ast.File, constants map[string]string) []string {
	located := SQLStatementsByFunction(file, constants)
	statements := make([]string, len(located))
	for index, statement := range located {
		statements[index] = statement.Statement
	}
	return statements
}

// SQLStatementsIn is SQLStatements over one node of a file of package pkg: a declaration, a
// function body or one expression, which the census of the writers that open an ask names by the
// declaration that holds it (askOpeningWriters).
func SQLStatementsIn(node ast.Node, pkg string, constants map[string]string) []string {
	var statements []string
	VisitSQLExpressions(node, pkg, constants, func(_ ast.Expr, text string) { statements = append(statements, text) })
	return statements
}

// VisitSQLExpressions is the shared expression walk, with each expression's AST position
// retained for inventories that compare statements' order.
func VisitSQLExpressions(node ast.Node, pkg string, constants map[string]string, visit func(ast.Expr, string)) {
	ast.Inspect(node, func(visited ast.Node) bool {
		expression, ok := visited.(ast.Expr)
		if !ok {
			return true
		}
		text, ok := LiteralText(expression, pkg, constants)
		if !ok {
			return true
		}
		visit(expression, SQLWhitespace.ReplaceAllString(strings.ToLower(text), " "))
		// The whole concatenation is one statement; its parts are not statements of their own.
		return false
	})
}

// LocatedStatement is one statement SQLStatements finds, with where it is declared. Function is
// the name of the function declared at the top level of the file that holds it, its function
// literals included, and empty for one outside any function, such as a constant's value. Value is
// the name of the package-level constant or variable whose declaration holds one outside any
// function - the names of a declaration of several, comma-joined, where its values are not one per
// name (`a, b = f()`) - and empty for one in a function or in no value (an import path, a struct
// tag).
type LocatedStatement struct {
	Function  string
	Value     string
	Statement string
}

// SQLStatementsByFunction is SQLStatements with the function, or the package-level value, each
// statement is in.
func SQLStatementsByFunction(file *ast.File, constants map[string]string) []LocatedStatement {
	var statements []LocatedStatement
	// locate adds the statements under node (sqlStatementsIn), which is in function or, outside
	// any function, in the package-level value named value.
	locate := func(node ast.Node, function, value string) {
		for _, statement := range SQLStatementsIn(node, file.Name.Name, constants) {
			statements = append(statements, LocatedStatement{Function: function, Value: value, Statement: statement})
		}
	}
	for _, declared := range file.Decls {
		general, ok := declared.(*ast.GenDecl)
		if !ok {
			function := ""
			if fn, ok := declared.(*ast.FuncDecl); ok {
				function = fn.Name.Name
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

// LiteralText renders a string literal, or a `+` chain of literals and constants, as its text.
// A bare identifier resolves in pkg, its own package; a qualified one (docs.AskColumns) resolves
// in the package it names. Inside a `+` chain an operand that resolves to nothing renders as a
// gap, so a query built around a runtime value is still scanned for the parts that are known;
// on its own it is not text at all, so the expression holding it keeps being walked.
func LiteralText(expression ast.Expr, pkg string, constants map[string]string) (string, bool) {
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
		text, known := constants[pkg+"."+node.Name]
		return text, known
	case *ast.SelectorExpr:
		qualifier, ok := node.X.(*ast.Ident)
		if !ok {
			// A method call on an expression (tx.QueryRow(...).Scan) is not text, and
			// reporting it as text would prune the call holding the statement.
			return "", false
		}
		text, known := constants[qualifier.Name+"."+node.Sel.Name]
		return text, known
	case *ast.CallExpr:
		text, known := constants[CallKey(pkg, node)]
		return text, known
	case *ast.BinaryExpr:
		if node.Op != token.ADD {
			return "", false
		}
		left, leftOK := LiteralText(node.X, pkg, constants)
		right, rightOK := LiteralText(node.Y, pkg, constants)
		if !leftOK && !rightOK {
			return "", false
		}
		// An operand that resolves to nothing - a call, a runtime value, a constant whose
		// name is ambiguous - contributes its own string literals instead, joined by a
		// space, so a clause they spell is still part of the statement rather than a gap
		// that hides it: strings.Join([]string{"for update"}, "") reds, and so does
		// []string{"for", "update"}, which no single literal spells.
		// A spliced gap is padded on both sides, so a fragment can never weld itself to the
		// operand beyond it. Nothing is inserted when both operands resolve, so a keyword
		// split across a concatenation ("for upd" + "ate") stays one word and is refused.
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

// CallKey names a pure string-builder call whose value an inventory can evaluate with this
// build's real helper. Ordinary scans supply no such keys and retain their original semantics.
func CallKey(pkg string, expression ast.Expr) string {
	return pkg + ".call:" + types.ExprString(expression)
}

// ExpressionKey keeps compiler-evaluated local constants separate from same-named values
// in other scopes.
func ExpressionKey(pkg string, expression ast.Expr) string {
	return pkg + ".expr:" + strconv.Itoa(int(expression.Pos())) + ":" + types.ExprString(expression)
}

// literalsWithin renders every string literal inside an expression the scan could not resolve,
// so the words of a clause built at runtime still reach the statement. It is deliberately loose,
// a literal that never reaches the query still lands in the scanned text, so it can supply either
// half of a match - the keyword or an owner table's name. Such a red is told apart the way that
// test's doc describes it: it reads as a word the statement did not spell.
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

type StringBuilder struct {
	body        *ast.BlockStmt
	pkg         string
	parameters  []string
	results     []string
	receiver    string
	mutable     *ast.FuncDecl
	variadic    bool
	value       ast.Expr
	valueIndex  int
	declaration *ast.Ident
	function    *ast.FuncDecl
	literal     *ast.FuncLit
	unsupported bool
	resolve     func(...string) string
}

// sqlDeclarationKey files a declaration that builds no string apart from every builder key, so only
// a flow interpreting a call's effects reads it.
func sqlDeclarationKey(key string) string {
	return "\x00declaration:" + key
}

func sqlPackageWrites(body *ast.BlockStmt, info *types.Info) bool {
	if info == nil {
		return false
	}
	writes := false
	var check func(ast.Expr)
	check = func(expression ast.Expr) {
		var object types.Object
		switch expression := ast.Unparen(expression).(type) {
		case *ast.Ident:
			object = info.ObjectOf(expression)
		case *ast.SelectorExpr:
			if info.Selections[expression] == nil {
				object = info.ObjectOf(expression.Sel)
			} else {
				check(expression.X)
			}
		case *ast.IndexExpr:
			check(expression.X)
		case *ast.SliceExpr:
			check(expression.X)
		case *ast.StarExpr:
			check(expression.X)
		}
		if variable, ok := object.(*types.Var); ok &&
			variable.Pkg() != nil && variable.Parent() == variable.Pkg().Scope() {
			writes = true
		}
	}
	ast.Inspect(body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.AssignStmt:
			for _, left := range node.Lhs {
				check(left)
			}
		case *ast.IncDecStmt:
			check(node.X)
		}
		return !writes
	})
	return writes
}

func pureStringBody(body *ast.BlockStmt) bool {
	pure := true
	ast.Inspect(body, func(node ast.Node) bool {
		if !pure {
			return false
		}
		switch node := node.(type) {
		case *ast.FuncLit:
			pure = false
		case *ast.AssignStmt:
			if node.Tok != token.DEFINE && node.Tok != token.ASSIGN && node.Tok != token.ADD_ASSIGN {
				pure = false
			}
			for _, left := range node.Lhs {
				switch left.(type) {
				case *ast.Ident, *ast.SelectorExpr, *ast.IndexExpr:
				default:
					pure = false
				}
			}
		case ast.Stmt:
			switch node.(type) {
			case *ast.BlockStmt, *ast.IfStmt, *ast.SwitchStmt, *ast.CaseClause, *ast.ReturnStmt, *ast.DeclStmt, *ast.EmptyStmt, *ast.RangeStmt, *ast.ExprStmt, *ast.BranchStmt:
			default:
				pure = false
			}
		}
		return pure
	})
	return pure
}

func queryArgsMethod(fn *ast.FuncDecl, pkg string) bool {
	if pkg != "refs" || fn.Recv == nil || len(fn.Recv.List) != 1 {
		return false
	}
	pointer, ok := fn.Recv.List[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	receiver, ok := pointer.X.(*ast.Ident)
	if !ok || receiver.Name != "queryArgs" {
		return false
	}
	switch fn.Name.Name {
	case "param", "visible", "andVisible":
		return true
	}
	return false
}

func localSQLMethod(fn *ast.FuncDecl) bool {
	if fn.Recv == nil || len(fn.Recv.List) != 1 || len(fn.Recv.List[0].Names) != 1 {
		return false
	}
	if _, pointer := fn.Recv.List[0].Type.(*ast.StarExpr); !pointer {
		return false
	}
	receiver := fn.Recv.List[0].Names[0].Name
	pure := true
	mutated := false
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncLit:
			pure = false
		case *ast.AssignStmt:
			if node.Tok != token.DEFINE && node.Tok != token.ASSIGN && node.Tok != token.ADD_ASSIGN {
				pure = false
			}
			for _, left := range node.Lhs {
				if _, local := left.(*ast.Ident); local {
					continue
				}
				field, ok := left.(*ast.SelectorExpr)
				if !ok {
					pure = false
					continue
				}
				root, ok := field.X.(*ast.Ident)
				pure = pure && ok && root.Name == receiver
				mutated = true
			}
		case ast.Stmt:
			switch node.(type) {
			case *ast.BlockStmt, *ast.IfStmt, *ast.SwitchStmt, *ast.CaseClause, *ast.ReturnStmt, *ast.DeclStmt, *ast.EmptyStmt:
			default:
				pure = false
			}
		}
		return pure
	})
	return pure && mutated
}

func sqlReferenceType(t types.Type) bool {
	if t == nil {
		return false
	}
	switch kind := t.Underlying().(type) {
	case *types.Map, *types.Slice, *types.Pointer, *types.Interface, *types.Chan:
		return true
	case *types.Basic:
		return kind.Kind() == types.UnsafePointer
	case *types.Array:
		return sqlReferenceType(kind.Elem())
	case *types.Struct:
		for index := range kind.NumFields() {
			if sqlReferenceType(kind.Field(index).Type()) {
				return true
			}
		}
	}
	return false
}

// String-return bodies are templates, not executions. Only finite local control flow is
// interpreted; a database result or an unsupported builder still fails at its executable use.
func StringBuilders(sources []Source, typed ...*types.Info) map[string]StringBuilder {
	builders := map[string]StringBuilder{}
	ambiguous := map[string]bool{}
	var info *types.Info
	if len(typed) > 0 {
		info = typed[0]
	}
	mutated := map[types.Object]int{}
	initializers := map[types.Object]ast.Expr{}
	if info != nil {
		var storage func(ast.Expr)
		storage = func(expression ast.Expr) {
			var object types.Object
			switch expression := ast.Unparen(expression).(type) {
			case *ast.Ident:
				object = info.ObjectOf(expression)
			case *ast.SelectorExpr:
				if info.Selections[expression] == nil {
					object = info.ObjectOf(expression.Sel)
				} else {
					storage(expression.X)
				}
			case *ast.IndexExpr:
				storage(expression.X)
			case *ast.SliceExpr:
				storage(expression.X)
			case *ast.StarExpr:
				storage(expression.X)
			}
			if variable, ok := object.(*types.Var); ok && variable.Pkg() != nil && variable.Parent() == variable.Pkg().Scope() {
				mutated[variable]++
			}
		}
		var escape func(ast.Expr)
		escape = func(expression ast.Expr) {
			expression = ast.Unparen(expression)
			if method, ok := expression.(*ast.SelectorExpr); ok {
				if selection := info.Selections[method]; selection != nil && selection.Kind() == types.MethodVal {
					signature, ok := selection.Obj().Type().(*types.Signature)
					if ok && signature.Recv() != nil {
						if _, pointer := signature.Recv().Type().(*types.Pointer); pointer {
							storage(method.X)
						} else {
							escape(method.X)
						}
					}
					return
				}
			}
			if !sqlReferenceType(info.TypeOf(expression)) {
				return
			}
			switch expression := expression.(type) {
			case *ast.Ident:
				storage(expression)
			case *ast.SelectorExpr:
				if info.Selections[expression] == nil {
					storage(expression)
				} else {
					escape(expression.X)
				}
			case *ast.IndexExpr:
				escape(expression.X)
			case *ast.SliceExpr:
				storage(expression.X)
			case *ast.StarExpr:
				escape(expression.X)
			case *ast.UnaryExpr:
				if expression.Op == token.AND {
					storage(expression.X)
					escape(expression.X)
				}
			case *ast.TypeAssertExpr:
				escape(expression.X)
			case *ast.CompositeLit:
				for _, element := range expression.Elts {
					if pair, ok := element.(*ast.KeyValueExpr); ok {
						escape(pair.Key)
						escape(pair.Value)
					} else {
						escape(element)
					}
				}
			case *ast.CallExpr:
				if selector, ok := expression.Fun.(*ast.SelectorExpr); ok {
					if function, ok := info.ObjectOf(selector.Sel).(*types.Func); ok && function.Pkg() != nil && function.Name() == "Clone" && len(expression.Args) == 1 {
						switch function.Pkg().Path() {
						case "slices":
							if sequence, ok := info.TypeOf(expression).Underlying().(*types.Slice); ok && !sqlReferenceType(sequence.Elem()) {
								return
							}
						case "maps":
							if mapped, ok := info.TypeOf(expression).Underlying().(*types.Map); ok && !sqlReferenceType(mapped.Key()) && !sqlReferenceType(mapped.Elem()) {
								return
							}
						}
					}
				}
				for _, argument := range expression.Args {
					escape(argument)
				}
				escape(expression.Fun)
			}
		}
		for _, source := range sources {
			for _, declared := range source.File.Decls {
				fn, ok := declared.(*ast.FuncDecl)
				if !ok || fn.Name.Name != "init" || fn.Body == nil {
					continue
				}
				for _, statement := range fn.Body.List {
					assignment, ok := statement.(*ast.AssignStmt)
					if !ok || assignment.Tok != token.ASSIGN || len(assignment.Lhs) != 1 || len(assignment.Rhs) != 1 {
						continue
					}
					name, named := assignment.Lhs[0].(*ast.Ident)
					if _, literal := assignment.Rhs[0].(*ast.CompositeLit); named && literal {
						object := info.ObjectOf(name)
						if object != nil && object.Pkg() != nil && object.Parent() == object.Pkg().Scope() {
							initializers[object] = assignment.Rhs[0]
						}
					}
				}
			}
			ast.Inspect(source.File, func(node ast.Node) bool {
				var target ast.Expr
				switch node := node.(type) {
				case *ast.AssignStmt:
					for _, value := range node.Rhs {
						escape(value)
					}
					for _, left := range node.Lhs {
						ast.Inspect(left, func(node ast.Node) bool {
							if name, ok := node.(*ast.Ident); ok {
								mutated[info.ObjectOf(name)]++
							}
							return true
						})
					}
				case *ast.ValueSpec:
					for _, value := range node.Values {
						escape(value)
					}
				case *ast.ReturnStmt:
					for _, value := range node.Results {
						escape(value)
					}
				case *ast.IncDecStmt:
					target = node.X
				case *ast.UnaryExpr:
					if node.Op == token.AND {
						target = node.X
					}
				case *ast.CallExpr:
					escape(node.Fun)
					name := ""
					if selector, ok := node.Fun.(*ast.SelectorExpr); ok {
						if function, ok := info.ObjectOf(selector.Sel).(*types.Func); ok && function.Pkg() != nil {
							name = function.Pkg().Path() + "." + function.Name()
						}
					}
					arguments := node.Args
					if identifier, ok := node.Fun.(*ast.Ident); ok {
						if builtin, ok := info.Uses[identifier].(*types.Builtin); ok {
							switch builtin.Name() {
							case "len", "cap":
								return true
							case "append":
								arguments = arguments[:min(len(arguments), 1)]
							}
						}
					}
					if name == "maps.Keys" || name == "slices.Clone" || name == "strings.Join" {
						break
					}
					for _, argument := range arguments {
						escape(argument)
					}
				}
				if target != nil {
					ast.Inspect(target, func(node ast.Node) bool {
						if name, ok := node.(*ast.Ident); ok {
							mutated[info.ObjectOf(name)]++
						}
						return true
					})
				}
				return true
			})
		}
	}
	for _, source := range sources {
		for _, declared := range source.File.Decls {
			if general, ok := declared.(*ast.GenDecl); ok && general.Tok == token.VAR && info != nil {
				for _, spec := range general.Specs {
					value, ok := spec.(*ast.ValueSpec)
					if !ok || len(value.Values) != 0 && len(value.Values) != len(value.Names) && len(value.Values) != 1 {
						continue
					}
					for index, name := range value.Names {
						object := info.Defs[name]
						if object == nil {
							continue
						}
						var expression ast.Expr
						part := -1
						if len(value.Values) == 0 {
							if mutated[object] != 1 || initializers[object] == nil {
								continue
							}
							expression = initializers[object]
						} else {
							if mutated[object] != 0 {
								continue
							}
							expression, part = value.Values[0], index
							if len(value.Values) == len(value.Names) {
								expression, part = value.Values[index], -1
							}
						}
						key := "\x00value:" + source.File.Name.Name + "." + name.Name
						if _, exists := builders[key]; exists {
							ambiguous[key] = true
							delete(builders, key)
						} else if !ambiguous[key] {
							builders[key] = StringBuilder{pkg: source.File.Name.Name, value: expression, valueIndex: part, declaration: name}
						}
					}
				}
			}
			fn, ok := declared.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			// A function that returns nothing builds no string. Its declaration is kept apart from the
			// builders, so a flow can read a call's effects from it but never call it as one.
			void := fn.Type.Results == nil && !localSQLMethod(fn)
			builder := StringBuilder{body: fn.Body, pkg: source.File.Name.Name, function: fn}
			supported := pureStringBody(fn.Body)
			if !void && (queryArgsMethod(fn, builder.pkg) || localSQLMethod(fn)) {
				builder.mutable = fn
				supported = true
			}
			var results []*ast.Field
			if fn.Type.Results != nil {
				results = fn.Type.Results.List
			}
			for _, field := range results {
				if len(field.Names) == 0 {
					builder.results = append(builder.results, "")
				} else {
					for _, name := range field.Names {
						builder.results = append(builder.results, name.Name)
					}
				}
			}
			for _, field := range fn.Type.Params.List {
				if _, variadic := field.Type.(*ast.Ellipsis); variadic {
					builder.variadic = true
				}
				if len(field.Names) == 0 {
					builder.parameters = append(builder.parameters, "")
				} else {
					for _, name := range field.Names {
						builder.parameters = append(builder.parameters, name.Name)
					}
				}
			}
			builder.unsupported = !supported
			void = void || len(builder.results) == 0 && builder.mutable == nil
			key := builder.pkg + "." + fn.Name.Name
			if fn.Recv != nil {
				if len(fn.Recv.List) != 1 || len(fn.Recv.List[0].Names) != 1 {
					continue
				}
				receiver := fn.Recv.List[0]
				kind := receiver.Type
				if pointer, ok := kind.(*ast.StarExpr); ok {
					kind = pointer.X
				}
				name, ok := kind.(*ast.Ident)
				if !ok {
					continue
				}
				builder.receiver = receiver.Names[0].Name
				key = builder.pkg + "." + name.Name + "." + fn.Name.Name
			}
			if void {
				builder.body = nil
				key = sqlDeclarationKey(key)
			}
			if _, exists := builders[key]; exists {
				ambiguous[key] = true
			}
			if !ambiguous[key] {
				builders[key] = builder
			} else {
				delete(builders, key)
			}
		}
		ast.Inspect(source.File, func(node ast.Node) bool {
			var signature *ast.FuncType
			var body *ast.BlockStmt
			switch function := node.(type) {
			case *ast.FuncDecl:
				signature, body = function.Type, function.Body
			case *ast.FuncLit:
				signature, body = function.Type, function.Body
			default:
				return true
			}
			if body != nil && signature.Results != nil && len(signature.Results.List) > 0 {
				if result, ok := signature.Results.List[0].Type.(*ast.Ident); ok && result.Name == "string" {
					key := "\x00template:" + source.Path + ":" + strconv.Itoa(int(body.Pos()))
					builders[key] = StringBuilder{body: body, pkg: source.File.Name.Name}
				}
			}
			return true
		})
	}
	packageEffects := map[*ast.FuncDecl]bool{}
	for _, builder := range builders {
		if builder.function != nil {
			packageEffects[builder.function] = sqlPackageWrites(builder.function.Body, info)
		}
	}
	for changed := true; changed; {
		changed = false
		for _, builder := range builders {
			if builder.function == nil || packageEffects[builder.function] {
				continue
			}
			ast.Inspect(builder.function.Body, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok {
					key := SQLCallName(call, builder.pkg, info)
					callee, found := builders[key]
					if !found {
						callee = builders[sqlDeclarationKey(key)]
					}
					if callee.function != nil && packageEffects[callee.function] {
						packageEffects[builder.function], changed = true, true
						return false
					}
				}
				return !packageEffects[builder.function]
			})
		}
	}
	for key, builder := range builders {
		if builder.function != nil && packageEffects[builder.function] {
			builder.unsupported = true
			builders[key] = builder
		}
	}
	return builders
}

// BindStringBuilder uses the real producer only after its source arguments resolve completely.
// It cannot turn bound data or an unknown SQL operand into a sampled value.
func BindStringBuilder(builders map[string]StringBuilder, name string, resolve func(...string) string) error {
	builder, found := builders[name]
	if !found || builder.function == nil || builder.receiver != "" || builder.variadic || builder.mutable != nil || builder.function.Type.Results == nil {
		return fmt.Errorf("no source string producer %s", name)
	}
	for _, field := range builder.function.Type.Params.List {
		kind, ok := field.Type.(*ast.Ident)
		if !ok || kind.Name != "string" {
			return fmt.Errorf("source producer %s has a non-string parameter", name)
		}
	}
	results := builder.function.Type.Results.List
	if len(results) != 1 || len(results[0].Names) > 1 {
		return fmt.Errorf("source producer %s has multiple results", name)
	}
	kind, ok := results[0].Type.(*ast.Ident)
	if !ok || kind.Name != "string" {
		return fmt.Errorf("source producer %s does not return a string", name)
	}
	builder.resolve = resolve
	builders[name] = builder
	return nil
}

func stringBuilderKey(expression ast.Expr, pkg string) string {
	switch expression := ast.Unparen(expression).(type) {
	case *ast.Ident:
		return pkg + "." + expression.Name
	case *ast.SelectorExpr:
		if qualifier, ok := expression.X.(*ast.Ident); ok {
			return qualifier.Name + "." + expression.Sel.Name
		}
	}
	return ""
}

// StringText retains an unresolved operand as an error even when its surrounding SQL parses.
// LiteralText's loose word inventory cannot establish an executable candidate's row semantics.
func StringText(expression ast.Expr, pkg string, constants map[string]string, builders map[string]StringBuilder) (string, error) {
	return stringText(expression, pkg, constants, builders, nil)
}

func stringText(expression ast.Expr, pkg string, constants map[string]string, builders map[string]StringBuilder, locals map[string]sqlFlowValue) (string, error) {
	evaluator := sqlStringEvaluator{constants: constants, builders: builders, active: map[string]bool{}}
	value := evaluator.evaluate(expression, pkg, locals)
	choices := sqlFlowChoices(value)
	first := choices[0]
	for _, choice := range choices {
		if choice.err != nil {
			return choice.text, choice.err
		}
		if !choice.known || len(choice.tuple) != 0 || choice.text != first.text {
			return first.text, fmt.Errorf("string expression %s has no single resolved value", types.ExprString(expression))
		}
	}
	return first.text, nil
}

type SQLCandidate struct {
	SQL    string
	Err    error
	Call   *ast.CallExpr
	Arg    ast.Expr
	Family *SQLFamily
}

func isTemplateBody(node ast.Node, builders map[string]StringBuilder) bool {
	for _, builder := range builders {
		if node == builder.body {
			return true
		}
	}
	return false
}

// SQLCandidatesIn visits this function's own expressions. A closure has its own execution
// context, and a builder's return has SQL semantics only after its caller supplies the arguments.
func SQLCandidatesIn(node ast.Node, pkg string, constants map[string]string, builders map[string]StringBuilder, typed ...*types.Info) []SQLCandidate {
	template := isTemplateBody(node, builders)
	var candidates []SQLCandidate
	var info *types.Info
	if len(typed) > 0 {
		info = typed[0]
	}
	var capture func(*ast.CallExpr, int)
	var executions func(ast.Node)
	executions = func(node ast.Node) {
		ast.Inspect(node, func(node ast.Node) bool {
			if _, closure := node.(*ast.FuncLit); closure {
				return false
			}
			if call, ok := node.(*ast.CallExpr); ok {
				if index := sqlArgument(call, info); index >= 0 {
					capture(call, index)
					return false
				}
			}
			return true
		})
	}
	capture = func(call *ast.CallExpr, index int) {
		text, err := StringText(call.Args[index], pkg, constants, builders)
		candidates = append(candidates, SQLCandidate{
			SQL:  text,
			Err:  err,
			Call: call,
			Arg:  call.Args[index],
		})
		executions(call.Fun)
		for argument, value := range call.Args {
			if argument != index {
				executions(value)
			}
		}
	}
	if template {
		executions(node)
		return candidates
	}
	ast.Inspect(node, func(node ast.Node) bool {
		if _, closure := node.(*ast.FuncLit); closure {
			return false
		}
		if call, ok := node.(*ast.CallExpr); ok {
			if index := sqlArgument(call, info); index >= 0 {
				capture(call, index)
				return false
			}
		}
		expression, ok := node.(ast.Expr)
		if !ok {
			return true
		}
		switch expression := ast.Unparen(expression).(type) {
		case *ast.BasicLit, *ast.Ident, *ast.CallExpr:
		case *ast.SelectorExpr:
			if _, qualified := expression.X.(*ast.Ident); !qualified {
				return true
			}
		case *ast.BinaryExpr:
			if expression.Op != token.ADD {
				return true
			}
		default:
			return true
		}
		if call, ok := expression.(*ast.CallExpr); ok {
			_, supplied := constants[CallKey(pkg, call)]
			_, builder := builders[stringBuilderKey(call.Fun, pkg)]
			if !supplied && !builder {
				return true
			}
		}
		text, known := LiteralText(expression, pkg, constants)
		templated := false
		ast.Inspect(expression, func(node ast.Node) bool {
			if _, closure := node.(*ast.FuncLit); closure {
				return false
			}
			if call, ok := node.(*ast.CallExpr); ok {
				if _, builder := builders[stringBuilderKey(call.Fun, pkg)]; builder {
					templated = true
				}
			}
			return !templated
		})
		var err error
		if templated {
			text, err = StringText(expression, pkg, constants, builders)
		} else if !known {
			return true
		}
		if !SQLStart.MatchString(text) {
			return err != nil
		}
		candidates = append(candidates, SQLCandidate{SQL: text, Err: err})
		return false
	})
	return candidates
}

func sqlArgument(call *ast.CallExpr, info *types.Info, extra ...map[string]int) int {
	if info == nil {
		return -1
	}
	if len(extra) > 0 && extra[0] != nil {
		if index, ok := extra[0][SQLCallName(call, "", info)]; ok && index < len(call.Args) {
			return index
		}
	}
	name := ""
	switch function := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		name = function.Name
	case *ast.SelectorExpr:
		name = function.Sel.Name
	}
	conventional := name == "Query" || name == "QueryRow" || name == "Exec" || name == "Queue" || name == "QueueBuilt"
	if !conventional {
		return -1
	}
	signature, ok := info.TypeOf(call.Fun).(*types.Signature)
	if !ok {
		return -1
	}
	index := -1
	namedSQL := -1
	for parameter := range signature.Params().Len() {
		value := signature.Params().At(parameter)
		if basic, ok := value.Type().Underlying().(*types.Basic); ok && basic.Info()&types.IsString != 0 {
			index = parameter
			switch value.Name() {
			case "sql", "query", "statement":
				namedSQL = parameter
			}
		}
	}
	if namedSQL >= 0 {
		index = namedSQL
	}
	if index < 0 || index >= len(call.Args) {
		return -1
	}
	if namedSQL < 0 && !sqlDatabaseResults(signature) {
		return -1
	}
	return index
}

func sqlDatabaseResults(t types.Type) bool {
	signature, ok := t.(*types.Signature)
	if !ok {
		return false
	}
	for result := range signature.Results().Len() {
		kind := types.Unalias(signature.Results().At(result).Type())
		if pointer, ok := kind.(*types.Pointer); ok {
			kind = types.Unalias(pointer.Elem())
		}
		if named, ok := kind.(*types.Named); ok && named.Obj().Pkg() != nil {
			path := named.Obj().Pkg().Path()
			if path == "database/sql" || path == "github.com/jackc/pgx/v5" || path == "github.com/jackc/pgx/v5/pgconn" ||
				path == "github.com/sjawhar/envoy/internal/dispatch/store" && named.Obj().Name() == "Queued" {
				return true
			}
		}
	}
	return false
}
