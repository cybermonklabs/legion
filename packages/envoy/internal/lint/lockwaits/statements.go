package lockwaits

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

type reader struct {
	pass          *analysis.Pass
	folded        *sqltext.Result
	lockFunctions map[string]bool
	declarations  *tables.Declarations
}

type siteKind int

const (
	inAFunction siteKind = iota
	inAValue
	inAField
)

type site struct {
	file, location string
	kind           siteKind
	statement      string
	at             token.Pos
}

type located struct {
	function, value, statement string
	at                         token.Pos
}

type call struct {
	call    *ast.CallExpr
	helper  bool
	texts   []string
	carried []ast.Expr
}

type rangeLoop struct {
	call *ast.CallExpr
	uses []*ast.Ident
}

type file struct {
	syntax     *ast.File
	rel        string
	sites      []site
	statements map[string][]string
	calls      []call
	ranges     []rangeLoop
	locals     map[ast.Node]foldedLocals
}

var helperNames = []string{"ExecLockWait", "ExecLockWaitTag", "QueueLockWait"}

func (r *reader) readFile(syntax *ast.File, statements []sqltext.Statement, rel string) *file {
	f := &file{syntax: syntax, rel: rel, statements: map[string][]string{}, locals: map[ast.Node]foldedLocals{}}
	for _, declared := range syntax.Decls {
		if function, ok := declared.(*ast.FuncDecl); ok {
			if locals := r.foldableLocals(function); len(locals) > 0 {
				f.locals[function] = locals
			}
		}
	}
	fields := r.builderFields(syntax)
	seen := map[site]bool{}
	for _, statement := range r.lockStatements(syntax, statements, f.locals) {
		s := site{file: rel, location: statement.function, kind: inAFunction, statement: strings.TrimSpace(statement.statement)}
		if statement.function == "" {
			s.location, s.kind = statement.value, inAValue
			if field, ok := fields[statement.value][s.statement]; ok {
				s.location, s.kind = statement.value+"."+field, inAField
			}
		}
		f.statements[s.location] = append(f.statements[s.location], s.statement)
		if seen[s] || !takesALockThatWaits(s.statement, r.lockFunctions) {
			continue
		}
		seen[s] = true
		s.at = statement.at
		f.sites = append(f.sites, s)
	}
	for _, declared := range syntax.Decls {
		r.readCalls(f, declared)
	}
	return f
}

func (r *reader) lockStatements(syntax *ast.File, statements []sqltext.Statement, locals map[ast.Node]foldedLocals) []located {
	refolded := map[string]bool{}
	for function := range locals {
		refolded[function.(*ast.FuncDecl).Name.Name] = true
	}
	var found []located
	typedValues := map[string]bool{}
	eachLocatedNode(syntax, func(node ast.Node, function, value string) {
		expression, ok := node.(ast.Expr)
		if !ok || function != "" {
			return
		}
		declaration, typed := r.declarations.Resolve(expression)
		if !typed || declaration.Kind != "Statement" || declaration.Status != "static" {
			return
		}
		typedValues[value] = true
		found = append(found, located{value: value, statement: normalSQL(declaration.SQL), at: expression.Pos()})
	})
	for _, statement := range statements {
		function := ownName(statement.Function)
		if refolded[function] || function == "" && typedValues[statement.Value] {
			continue
		}
		found = append(found, located{function: function, value: statement.Value, statement: statement.Text, at: statement.Expr.Pos()})
	}
	for _, declared := range syntax.Decls {
		if function, ok := declared.(*ast.FuncDecl); ok && refolded[function.Name.Name] {
			for _, statement := range r.foldedStatementsIn(function, locals[function]) {
				statement.function = function.Name.Name
				found = append(found, statement)
			}
		}
	}
	eachLocatedNode(syntax, func(node ast.Node, function, value string) {
		ast.Inspect(node, func(visited ast.Node) bool {
			if called, ok := visited.(*ast.CallExpr); ok && !typedValues[value] {
				if text, ok := r.sprintfText(called); ok {
					found = append(found, located{function: function, value: value, statement: normalSQL(text), at: called.Pos()})
				}
			}
			return true
		})
	})
	return found
}

func ownName(function string) string {
	return function[strings.LastIndex(function, ".")+1:]
}

func eachLocatedNode(file *ast.File, visit func(node ast.Node, function, value string)) {
	for _, declared := range file.Decls {
		general, ok := declared.(*ast.GenDecl)
		if !ok {
			if function, ok := declared.(*ast.FuncDecl); ok {
				visit(function, function.Name.Name, "")
			}
			continue
		}
		for _, spec := range general.Specs {
			values, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			names := make([]string, len(values.Names))
			for index, name := range values.Names {
				names[index] = name.Name
			}
			for index, value := range values.Values {
				if len(values.Values) == len(values.Names) {
					visit(value, "", names[index])
				} else {
					visit(value, "", strings.Join(names, ", "))
				}
			}
		}
	}
}

func (r *reader) builderFields(file *ast.File) map[string]map[string]string {
	fields := map[string]map[string]string{}
	eachLocatedNode(file, func(node ast.Node, function, value string) {
		if function != "" {
			return
		}
		ast.Inspect(node, func(visited ast.Node) bool {
			pair, ok := visited.(*ast.KeyValueExpr)
			if !ok {
				return true
			}
			key, keyed := pair.Key.(*ast.Ident)
			literal, builds := pair.Value.(*ast.FuncLit)
			if !keyed || !builds {
				return true
			}
			if fields[value] == nil {
				fields[value] = map[string]string{}
			}
			for _, statement := range r.statementsWithin(literal, nil) {
				fields[value][statement] = key.Name
			}
			return false
		})
	})
	return fields
}

func (r *reader) readCalls(f *file, declared ast.Decl) {
	locals := f.locals[declared]
	var lifts []token.Pos
	ast.Inspect(declared, func(node ast.Node) bool {
		if called, ok := node.(*ast.CallExpr); ok && liftsTheDefault(called) {
			lifts = append(lifts, called.Pos())
		}
		return true
	})
	sprintfs := map[*ast.CallExpr]bool{}
	ast.Inspect(declared, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.RangeStmt:
			if loop, ok := r.rangeOverACall(node); ok {
				f.ranges = append(f.ranges, loop)
			}
		case *ast.CallExpr:
			if sprintfs[node] {
				return true
			}
			name := astread.CalledName(node.Fun)
			_, packageDeclaration := declared.(*ast.GenDecl)
			constructor := packageDeclaration && r.statementConstructor(node)
			c := call{call: node, helper: r.helperCall(node) ||
				name == "Queue" && !r.typedBatchQueue(node) && slices.ContainsFunc(lifts, func(lift token.Pos) bool { return lift < node.Pos() })}
			receiver, methodExpr := r.statementReceiver(node)
			if receiver != nil {
				c.carried = append(c.carried, receiver)
			}
			for index, arg := range node.Args {
				if methodExpr && index == 0 {
					continue
				}
				for _, text := range r.argumentTexts(arg, locals) {
					c.texts = append(c.texts, normalSQL(text))
				}
				if !constructor {
					c.carried = append(c.carried, r.carriedBy(arg, sprintfs)...)
				}
			}
			f.calls = append(f.calls, c)
		}
		return true
	})
}

func liftsTheDefault(called *ast.CallExpr) bool {
	switch astread.CalledName(called.Fun) {
	case "QueueLiftDefaultStatementTimeout":
		return true
	case "Queue":
		return slices.ContainsFunc(called.Args, func(arg ast.Expr) bool {
			return astread.CalledName(ast.Unparen(arg)) == "LiftDefaultStatementTimeout"
		})
	}
	return false
}

func (r *reader) rangeOverACall(loop *ast.RangeStmt) (rangeLoop, bool) {
	called, isCall := ast.Unparen(loop.X).(*ast.CallExpr)
	element, named := loop.Value.(*ast.Ident)
	if !isCall || !named {
		return rangeLoop{}, false
	}
	object := r.pass.TypesInfo.ObjectOf(element)
	if object == nil {
		return rangeLoop{}, false
	}
	ranged := rangeLoop{call: called}
	ast.Inspect(loop.Body, func(node ast.Node) bool {
		if use, ok := node.(*ast.Ident); ok && r.pass.TypesInfo.Uses[use] == object {
			ranged.uses = append(ranged.uses, use)
		}
		return true
	})
	return ranged, true
}

func (r *reader) isSprintf(called *ast.CallExpr) bool {
	function, ok := calleeObject(r.pass.TypesInfo, called).(*types.Func)
	return ok && function.Pkg() != nil && function.Pkg().Path() == "fmt" && function.Name() == "Sprintf"
}

func calleeObject(info *types.Info, called *ast.CallExpr) types.Object {
	fun := ast.Unparen(called.Fun)
	switch index := fun.(type) {
	case *ast.IndexExpr:
		fun = index.X
	case *ast.IndexListExpr:
		fun = index.X
	}
	var object types.Object
	switch fun := fun.(type) {
	case *ast.Ident:
		object = info.Uses[fun]
	case *ast.SelectorExpr:
		object = info.Uses[fun.Sel]
	}
	switch object := object.(type) {
	case *types.Func:
		return object.Origin()
	case *types.Var:
		return object.Origin()
	}
	return nil
}

func (r *reader) sprintfText(called *ast.CallExpr) (string, bool) {
	if len(called.Args) == 0 || !r.isSprintf(called) {
		return "", false
	}
	format, ok := r.folded.Text(ast.Unparen(called.Args[0]))
	if !ok {
		return "", false
	}
	args := make([]any, len(called.Args)-1)
	for index, arg := range called.Args[1:] {
		text, ok := r.folded.Text(ast.Unparen(arg))
		if !ok {
			text = " " + sqltext.LiteralsWithin(arg) + " "
		}
		args[index] = text
	}
	return fmt.Sprintf(format, args...), true
}

func (r *reader) argumentTexts(arg ast.Expr, locals foldedLocals) []string {
	if called, ok := ast.Unparen(arg).(*ast.CallExpr); ok {
		if text, ok := r.sprintfText(called); ok {
			return []string{text}
		}
		return nil
	}
	return r.foldedTexts(ast.Unparen(arg), locals)
}

func (r *reader) statementsWithin(node ast.Node, locals foldedLocals) []string {
	var statements []string
	for _, statement := range r.foldedStatementsIn(node, locals) {
		statements = append(statements, strings.TrimSpace(statement.statement))
	}
	ast.Inspect(node, func(visited ast.Node) bool {
		if called, ok := visited.(*ast.CallExpr); ok {
			if text, ok := r.sprintfText(called); ok {
				statements = append(statements, normalSQL(text))
			}
		}
		return true
	})
	return statements
}

func (r *reader) carriedBy(expression ast.Expr, sprintfs map[*ast.CallExpr]bool) []ast.Expr {
	switch node := expression.(type) {
	case *ast.ParenExpr:
		return r.carriedBy(node.X, sprintfs)
	case *ast.BinaryExpr:
		if node.Op == token.ADD {
			return append(r.carriedBy(node.X, sprintfs), r.carriedBy(node.Y, sprintfs)...)
		}
	case *ast.CallExpr:
		if r.isSprintf(node) {
			sprintfs[node] = true
			var carried []ast.Expr
			for _, arg := range node.Args {
				carried = append(carried, r.carriedBy(arg, sprintfs)...)
			}
			return carried
		}
	}
	return []ast.Expr{expression}
}

type foldedLocals map[string][]string

func (r *reader) foldableLocals(function *ast.FuncDecl) foldedLocals {
	values := map[string][]string{}
	declared, unknown, chained := map[string]int{}, map[string]bool{}, map[string]bool{}
	take := func(name string, value ast.Expr) {
		if text, ok := r.constantText(value); ok {
			values[name] = append(values[name], text)
		} else {
			unknown[name] = true
		}
	}
	ast.Inspect(function, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncType:
			for _, fields := range []*ast.FieldList{node.Params, node.Results} {
				if fields == nil {
					continue
				}
				for _, field := range fields.List {
					for _, name := range field.Names {
						unknown[name.Name] = true
					}
				}
			}
		case *ast.AssignStmt:
			for index, target := range node.Lhs {
				name, ok := target.(*ast.Ident)
				if !ok {
					continue
				}
				if node.Tok == token.DEFINE {
					declared[name.Name]++
				}
				if (node.Tok == token.DEFINE || node.Tok == token.ASSIGN) && len(node.Lhs) == len(node.Rhs) {
					take(name.Name, node.Rhs[index])
				} else {
					unknown[name.Name] = true
				}
			}
		case *ast.GenDecl:
			for _, spec := range node.Specs {
				spec, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				typ, typed := spec.Type.(*ast.Ident)
				for index, name := range spec.Names {
					declared[name.Name]++
					switch {
					case len(spec.Values) == len(spec.Names):
						take(name.Name, spec.Values[index])
					case len(spec.Values) == 0 && node.Tok == token.VAR && typed && typ.Name == "string":
						values[name.Name] = append(values[name.Name], "")
					default:
						unknown[name.Name] = true
					}
				}
			}
		case *ast.RangeStmt:
			for _, variable := range []ast.Expr{node.Key, node.Value} {
				if name, ok := variable.(*ast.Ident); ok {
					unknown[name.Name] = true
				}
			}
		case *ast.UnaryExpr:
			if name, ok := node.X.(*ast.Ident); ok && node.Op == token.AND {
				unknown[name.Name] = true
			}
		case *ast.BinaryExpr:
			for _, name := range chainIdents(node) {
				chained[name.Name] = true
			}
		}
		return true
	})
	locals := foldedLocals{}
	for name, taken := range values {
		if declared[name] == 1 && !unknown[name] && chained[name] {
			slices.Sort(taken)
			locals[name] = slices.Compact(taken)
		}
	}
	return locals
}

func (r *reader) constantText(expression ast.Expr) (string, bool) {
	switch node := ast.Unparen(expression).(type) {
	case *ast.BinaryExpr:
		if node.Op != token.ADD {
			return "", false
		}
		left, leftOK := r.constantText(node.X)
		right, rightOK := r.constantText(node.Y)
		return left + right, leftOK && rightOK
	case *ast.BasicLit, *ast.Ident, *ast.SelectorExpr:
		return r.folded.Text(node)
	}
	return "", false
}

func chainIdents(expression ast.Expr) []*ast.Ident {
	chain, ok := expression.(*ast.BinaryExpr)
	if !ok || chain.Op != token.ADD {
		return nil
	}
	var idents []*ast.Ident
	for _, operand := range []ast.Expr{chain.X, chain.Y} {
		if ident, ok := operand.(*ast.Ident); ok {
			idents = append(idents, ident)
		}
		idents = append(idents, chainIdents(operand)...)
	}
	return idents
}

func (r *reader) foldedTexts(expression ast.Expr, locals foldedLocals) []string {
	var names []string
	for _, ident := range chainIdents(expression) {
		if _, ok := locals[ident.Name]; ok {
			names = append(names, ident.Name)
		}
	}
	if len(names) == 0 {
		if text, ok := r.folded.Text(expression); ok {
			return []string{text}
		}
		return nil
	}
	slices.Sort(names)
	combinations := []map[string]string{{}}
	for _, name := range slices.Compact(names) {
		var next []map[string]string
		for _, combination := range combinations {
			for _, value := range locals[name] {
				folded := map[string]string{name: value}
				maps.Copy(folded, combination)
				next = append(next, folded)
			}
		}
		combinations = next
	}
	texts := make([]string, 0, len(combinations))
	for _, combination := range combinations {
		if text, ok := r.folded.Text(withLocals(expression, combination)); ok {
			texts = append(texts, text)
		}
	}
	return texts
}

func withLocals(expression ast.Expr, values map[string]string) ast.Expr {
	switch node := expression.(type) {
	case *ast.Ident:
		if value, ok := values[node.Name]; ok {
			return &ast.BasicLit{ValuePos: node.Pos(), Kind: token.STRING, Value: strconv.Quote(value)}
		}
	case *ast.BinaryExpr:
		if node.Op == token.ADD {
			return &ast.BinaryExpr{X: withLocals(node.X, values), OpPos: node.OpPos, Op: token.ADD, Y: withLocals(node.Y, values)}
		}
	}
	return expression
}

func (r *reader) foldedStatementsIn(node ast.Node, locals foldedLocals) []located {
	var statements []located
	ast.Inspect(node, func(visited ast.Node) bool {
		expression, ok := visited.(ast.Expr)
		if !ok {
			return true
		}
		texts := r.foldedTexts(expression, locals)
		for _, text := range texts {
			statements = append(statements, located{statement: sqltext.Collapse(text), at: expression.Pos()})
		}
		return len(texts) == 0
	})
	return statements
}

func packageValue(file *ast.File, name string) (ast.Expr, *ast.Ident, bool) {
	for _, declared := range file.Decls {
		general, ok := declared.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range general.Specs {
			values, ok := spec.(*ast.ValueSpec)
			if !ok || len(values.Values) != len(values.Names) {
				continue
			}
			for index, declaredName := range values.Names {
				if declaredName.Name == name {
					return values.Values[index], declaredName, true
				}
			}
		}
	}
	return nil, nil, false
}

func functionDeclarations(file *ast.File, name string) []*ast.FuncDecl {
	var functions []*ast.FuncDecl
	for _, declared := range file.Decls {
		if function, ok := declared.(*ast.FuncDecl); ok && function.Name.Name == name {
			functions = append(functions, function)
		}
	}
	return functions
}

func fieldFunctions(file *ast.File, name, field string) ([]*ast.FuncLit, []*ast.Ident) {
	value, _, ok := packageValue(file, name)
	if !ok {
		return nil, nil
	}
	var literals []*ast.FuncLit
	var keys []*ast.Ident
	ast.Inspect(value, func(node ast.Node) bool {
		pair, ok := node.(*ast.KeyValueExpr)
		if !ok {
			return true
		}
		if key, ok := pair.Key.(*ast.Ident); ok && key.Name == field {
			if literal, ok := pair.Value.(*ast.FuncLit); ok {
				literals = append(literals, literal)
				keys = append(keys, key)
				return false
			}
		}
		return true
	})
	return literals, keys
}
