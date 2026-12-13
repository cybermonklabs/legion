// Package sourcetest shares the module's Go AST and SQL-string reader between source inventories.
// It parses nothing until a test asks, and has no race build tag: callers run on both sides of one.
package sourcetest

import (
	"errors"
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
			text, ok := LiteralText(declared.value, declared.pkg, constants)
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
	body       *ast.BlockStmt
	pkg        string
	parameters []string
	value      ast.Expr
}

// StringBuilders keeps only direct string returns: their parameters must be bound at the
// callsite, never erased to turn a template into a purported executable statement.
func StringBuilders(sources []Source) map[string]StringBuilder {
	builders := map[string]StringBuilder{}
	ambiguous := map[string]bool{}
	for _, source := range sources {
		for _, declared := range source.File.Decls {
			fn, ok := declared.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || fn.Body == nil || len(fn.Body.List) != 1 || fn.Type.Results == nil || len(fn.Type.Results.List) != 1 {
				continue
			}
			result, ok := fn.Type.Results.List[0].Type.(*ast.Ident)
			if !ok || result.Name != "string" {
				continue
			}
			returned, ok := fn.Body.List[0].(*ast.ReturnStmt)
			if !ok || len(returned.Results) != 1 {
				continue
			}
			builder := StringBuilder{body: fn.Body, pkg: source.File.Name.Name, value: returned.Results[0]}
			stringsOnly := true
			for _, parameter := range fn.Type.Params.List {
				kind, ok := parameter.Type.(*ast.Ident)
				if !ok || kind.Name != "string" {
					stringsOnly = false
					break
				}
				for _, name := range parameter.Names {
					builder.parameters = append(builder.parameters, name.Name)
				}
			}
			if !stringsOnly {
				continue
			}
			key := builder.pkg + "." + fn.Name.Name
			if _, exists := builders[key]; exists {
				ambiguous[key] = true
			}
			if !ambiguous[key] {
				builders[key] = builder
			} else {
				delete(builders, key)
			}
		}
	}
	return builders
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
	active := map[string]bool{}
	var expand func(ast.Expr, string, map[string]string) (string, error)
	expand = func(expression ast.Expr, pkg string, parameters map[string]string) (string, error) {
		expression = ast.Unparen(expression)
		switch node := expression.(type) {
		case *ast.BasicLit, *ast.SelectorExpr:
			if text, known := LiteralText(expression, pkg, constants); known {
				return text, nil
			}
		case *ast.Ident:
			if text, known := parameters[node.Name]; known {
				return text, nil
			}
			if text, known := constants[pkg+"."+node.Name]; known {
				return text, nil
			}
		case *ast.BinaryExpr:
			if node.Op == token.ADD {
				left, leftErr := expand(node.X, pkg, parameters)
				right, rightErr := expand(node.Y, pkg, parameters)
				return left + right, errors.Join(leftErr, rightErr)
			}
		case *ast.CallExpr:
			if text, known := constants[CallKey(pkg, node)]; known {
				return text, nil
			}
			key := stringBuilderKey(node.Fun, pkg)
			if builder, known := builders[key]; known && len(node.Args) == len(builder.parameters) && !active[key] {
				bound := map[string]string{}
				var argumentErr error
				for index, argument := range node.Args {
					text, err := expand(argument, pkg, parameters)
					bound[builder.parameters[index]] = text
					argumentErr = errors.Join(argumentErr, err)
				}
				active[key] = true
				text, err := expand(builder.value, builder.pkg, bound)
				delete(active, key)
				return text, errors.Join(argumentErr, err)
			}
		}
		return literalsWithin(expression), fmt.Errorf("unresolved string expression %s", types.ExprString(expression))
	}
	return expand(expression, pkg, nil)
}

type SQLCandidate struct {
	SQL string
	Err error
}

// SQLCandidatesIn visits this function's own expressions. A closure has its own execution
// context, and a builder's return has SQL semantics only after its caller supplies the arguments.
func SQLCandidatesIn(node ast.Node, pkg string, constants map[string]string, builders map[string]StringBuilder) []SQLCandidate {
	for _, builder := range builders {
		if node == builder.body && len(builder.parameters) > 0 {
			return nil
		}
	}
	var candidates []SQLCandidate
	ast.Inspect(node, func(node ast.Node) bool {
		if _, closure := node.(*ast.FuncLit); closure {
			return false
		}
		expression, ok := node.(ast.Expr)
		if !ok {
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
		text = SQLWhitespace.ReplaceAllString(strings.ToLower(text), " ")
		if !SQLStart.MatchString(text) {
			return err != nil
		}
		candidates = append(candidates, SQLCandidate{SQL: text, Err: err})
		return false
	})
	return candidates
}
