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

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// reader reads the files of one pass as the rule reads them: their statements as package sqltext
// folds them, and the lock functions of the server's migrations.
type reader struct {
	pass          *analysis.Pass
	folded        *sqltext.Result
	lockFunctions map[string]bool
}

// siteKind is what a site's location names.
type siteKind int

const (
	// inAFunction is a top-level function or method, its function literals included.
	inAFunction siteKind = iota
	// inAValue is a package-level constant or variable.
	inAValue
	// inAField is the function literals bound to one field of a package-level value (builderFields).
	inAField
)

// site is one statement of the scope that takes a lock that waits: its module-relative file, its
// location (a function's name, a package-level value's name, or value.field), its normalised text,
// and where it stands.
type site struct {
	file, location string
	kind           siteKind
	statement      string
	at             token.Pos
}

// located is one statement of a file, with the function or the package-level value that holds it
// (sqltext.Statement's Function, by its own name, and Value), and where it stands.
type located struct {
	function, value, statement string
	at                         token.Pos
}

// call is one call of a file in scope: whether it is a lock-wait helper (or a Queue after a lift
// of the default in the same declaration, liftsTheDefault), the texts each argument carries where
// it resolves to text (argumentTexts), and what its arguments carry (carriedBy).
type call struct {
	call    *ast.CallExpr
	helper  bool
	texts   []string
	carried []ast.Expr
}

// rangeLoop is a range over a call's answer: the call, and each use in the loop's body of the
// element it ranges over.
type rangeLoop struct {
	call *ast.CallExpr
	uses []*ast.Ident
}

// file is one file in scope as the rule reads it: its sites, its calls and ranges over a call, and
// the locals each of its functions folds (foldableLocals), where it folds one.
type file struct {
	syntax *ast.File
	rel    string
	sites  []site
	calls  []call
	ranges []rangeLoop
	locals map[ast.Node]foldedLocals
}

// helperNames are the lock-wait helpers, as a call names them by its selector's name or a bare
// identifier (astread.CalledName): store.ExecLockWait, store.ExecLockWaitTag and
// (*store.WriteBatch).QueueLockWait.
var helperNames = []string{"ExecLockWait", "ExecLockWaitTag", "QueueLockWait"}

// readFile reads syntax, the file at rel, a module-relative path, whose statements sqltext folds as
// statements.
func (r *reader) readFile(syntax *ast.File, statements []sqltext.Statement, rel string) *file {
	f := &file{syntax: syntax, rel: rel, locals: map[ast.Node]foldedLocals{}}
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
		if seen[s] || !takesALockThatWaits(s.statement, r.lockFunctions) {
			continue
		}
		seen[s] = true
		s.at = statement.at
		f.sites = append(f.sites, s)
	}
	for _, embedded := range r.embeddedTakes(syntax, f.locals) {
		s := site{file: rel, location: embedded.function, kind: inAFunction, statement: embedded.statement}
		if seen[s] {
			continue
		}
		seen[s] = true
		s.at = embedded.at
		f.sites = append(f.sites, s)
	}
	for _, declared := range syntax.Decls {
		r.readCalls(f, declared)
	}
	return f
}

// registryPackage is the advisory lock registry, whose files the rule does not read (inScope):
// each of its statements is a take a caller makes through one of its take paths (Take.Exec, Scan,
// Query and Try, Batch.Send), which send every take that waits between the statements that lift
// the session's default statement_timeout around it, its own rule (advisorystore's lockwait.go,
// held by its TestEveryTakeThatWaitsWaitsPastTheRolesDefault). The one take that goes out without
// the lift is a take a caller embeds in a statement of its own (Take.Embed), which is a site of
// the rule at that caller (embeddedTakes).
const registryPackage = "internal/dispatch/store/advisorystore"

// statementTimeoutSpelled is how an embedded take's statement renders a call of
// store.StatementTimeoutSetting (embeddedTakeTexts): the `set local` it spells, its bound a gap.
const statementTimeoutSpelled = "set local statement_timeout = ?"

// embeddedTakes are the registry takes syntax's functions embed in a statement of their own: each
// call of advisorystore's Take.Embed whose statement renders to text (embeddedTakeTexts), named
// by its function, with that statement normalised. Such a take goes out without the lift
// (Take.Embed), so each is a site the rule holds to the two lists, whatever its statement shows:
// the take's own lock is a fragment the statement reads at run time (Take.Fragment), which renders
// as a gap. An Embed whose statement is no text the rule renders is beyond its reach.
func (r *reader) embeddedTakes(syntax *ast.File, locals map[ast.Node]foldedLocals) []located {
	var takes []located
	for _, declared := range syntax.Decls {
		function, ok := declared.(*ast.FuncDecl)
		if !ok {
			continue
		}
		ast.Inspect(function, func(node ast.Node) bool {
			called, ok := node.(*ast.CallExpr)
			if !ok || len(called.Args) == 0 || !r.embedsATake(called) {
				return true
			}
			for _, text := range r.embeddedTakeTexts(called.Args[0], locals[function]) {
				takes = append(takes, located{function: function.Name.Name, statement: normalSQL(text), at: called.Pos()})
			}
			return true
		})
	}
	return takes
}

// embedsATake reports whether called calls the Embed method of advisorystore's Take.
func (r *reader) embedsATake(called *ast.CallExpr) bool {
	method, ok := calleeObject(r.pass.TypesInfo, called).(*types.Func)
	if !ok || method.Name() != "Embed" || method.Signature().Recv() == nil {
		return false
	}
	receiver := method.Signature().Recv().Type()
	if pointer, ok := receiver.(*types.Pointer); ok {
		receiver = pointer.Elem()
	}
	named, ok := receiver.(*types.Named)
	return ok && named.Obj().Name() == "Take" && named.Obj().Pkg() != nil &&
		named.Obj().Pkg().Path() == report.ModulePath+"/"+registryPackage
}

// embeddedTakeTexts is the text argumentTexts renders of an embedded take's statement, with each
// call of StatementTimeoutSetting its `+` chain concatenates spelled as the setting it writes
// (statementTimeoutSpelled), so a statement that bounds its own lock reads so.
func (r *reader) embeddedTakeTexts(expression ast.Expr, locals foldedLocals) []string {
	return r.argumentTexts(withStatementTimeoutsSpelled(ast.Unparen(expression)), locals)
}

// withStatementTimeoutsSpelled is expression with each call of StatementTimeoutSetting its `+`
// chain concatenates put in place as a literal of statementTimeoutSpelled.
func withStatementTimeoutsSpelled(expression ast.Expr) ast.Expr {
	switch node := expression.(type) {
	case *ast.CallExpr:
		if astread.CalledName(node.Fun) == "StatementTimeoutSetting" {
			return &ast.BasicLit{ValuePos: node.Pos(), Kind: token.STRING, Value: strconv.Quote(statementTimeoutSpelled)}
		}
	case *ast.ParenExpr:
		return withStatementTimeoutsSpelled(node.X)
	case *ast.BinaryExpr:
		if node.Op == token.ADD {
			return &ast.BinaryExpr{X: withStatementTimeoutsSpelled(node.X), OpPos: node.OpPos, Op: token.ADD, Y: withStatementTimeoutsSpelled(node.Y)}
		}
	}
	return expression
}

// lockStatements is each statement of syntax as sqltext folds it (statements), named by the
// function, by its own name, or the package-level value that holds it, with each fmt.Sprintf
// rendered as well (sprintfText). The functions of each name that locals maps a function of to its
// folded locals are walked again, those locals folded (foldedStatementsIn), since a statement is
// named by its function's name alone.
func (r *reader) lockStatements(syntax *ast.File, statements []sqltext.Statement, locals map[ast.Node]foldedLocals) []located {
	refolded := map[string]bool{}
	for function := range locals {
		refolded[function.(*ast.FuncDecl).Name.Name] = true
	}
	var found []located
	for _, statement := range statements {
		function := ownName(statement.Function)
		if refolded[function] {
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
			if called, ok := visited.(*ast.CallExpr); ok {
				if text, ok := r.sprintfText(called); ok {
					found = append(found, located{function: function, value: value, statement: normalSQL(text), at: called.Pos()})
				}
			}
			return true
		})
	})
	return found
}

// ownName is a function's own name, from the name sqltext gives it: a method's "Recv.Name" is its
// Name.
func ownName(function string) string {
	return function[strings.LastIndex(function, ".")+1:]
}

// eachLocatedNode calls visit with each part of file that a statement is named by: each top-level
// function with its own name, and each package-level value with its name (the names of a
// declaration of several, comma-joined, where its values are not one per name).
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

// builderFields maps, for each package-level value of file, each statement of a function literal
// bound to a keyed field of a composite literal in it to that field's name: a builder its callers
// call through the field, which the rule names value.field, apart from the value's other
// statements.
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

// readCalls adds the calls of one top-level declaration of f, and its ranges over a call.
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
			// The walk reaches a call before the calls in its arguments, so a Sprintf an argument
			// carries is marked before the walk reaches it.
			if sprintfs[node] {
				return true
			}
			name := astread.CalledName(node.Fun)
			c := call{call: node, helper: slices.Contains(helperNames, name) ||
				name == "Queue" && slices.ContainsFunc(lifts, func(lift token.Pos) bool { return lift < node.Pos() })}
			for _, arg := range node.Args {
				for _, text := range r.argumentTexts(arg, locals) {
					c.texts = append(c.texts, normalSQL(text))
				}
				c.carried = append(c.carried, r.carriedBy(arg, sprintfs)...)
			}
			f.calls = append(f.calls, c)
		}
		return true
	})
}

// liftsTheDefault reports whether called lifts the session's default statement_timeout for the
// statement queued after it by hand: a store.QueueLiftDefaultStatementTimeout, or a Queue of
// store.LiftDefaultStatementTimeout.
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

// rangeOverACall is loop where it ranges over a call's answer into a named element, with each use
// of that element in its body.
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

// isSprintf reports whether called calls fmt.Sprintf.
func (r *reader) isSprintf(called *ast.CallExpr) bool {
	function, ok := calleeObject(r.pass.TypesInfo, called).(*types.Func)
	return ok && function.Pkg() != nil && function.Pkg().Path() == "fmt" && function.Name() == "Sprintf"
}

// calleeObject is the function, method or variable that called calls by name, its generic origin
// where it is an instance, or nil for a call of an expression of another shape.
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

// sprintfText renders a fmt.Sprintf call whose format resolves to text, each argument that
// resolves put in place of its verb and each other one as its own literals
// (sqltext.LiteralsWithin), so a statement that names its lock function through a verb, as store's
// machineLoginApprovalsLockSQL does, is read with that name in place.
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

// argumentTexts is the text a call's argument carries: a literal, a `+` chain, a resolved constant
// or variable, or a fmt.Sprintf whose format resolves; a chain once for each value that the locals
// of locals it concatenates can take (foldedTexts).
func (r *reader) argumentTexts(arg ast.Expr, locals foldedLocals) []string {
	if called, ok := ast.Unparen(arg).(*ast.CallExpr); ok {
		if text, ok := r.sprintfText(called); ok {
			return []string{text}
		}
		return nil
	}
	return r.foldedTexts(ast.Unparen(arg), locals)
}

// statementsWithin is every statement under node, the locals of locals folded
// (foldedStatementsIn), with each fmt.Sprintf in it rendered too (sprintfText), each normalised.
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

// carriedBy is what an argument carries to its call: the identifiers, selectors, literals and
// calls of its `+` chains and parentheses, and those of each fmt.Sprintf among them, which it
// marks in sprintfs, so the walk takes such a Sprintf as part of the argument rather than as a call
// of its own.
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

// foldedLocals are the locals of a function that the rule folds into its statements
// (foldableLocals), each with every value it can take, sorted.
type foldedLocals map[string][]string

// foldableLocals are the locals of function the rule folds (foldedLocals): each name that a `+`
// chain in function concatenates and that function declares once, from a literal or a constant or
// as a string with no value, and assigns only from literals or constants (constantText). A name
// function also declares as a parameter, a result or a range's variable, or assigns from anything
// else, with an operator such as +=, or beside other names from one value, or whose address it
// takes, is no such local: what it holds is known only at run time.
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

// constantText is the text of expression where it is a literal, a constant, or a `+` chain of them
// with every part resolved: what a local the rule folds may be assigned from.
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

// chainIdents are the identifiers that expression's `+` chain concatenates, as sqltext's Text
// reads its operands, and none where expression is no `+` chain.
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

// foldedTexts is the text sqltext's Text renders of expression: once for each value that the
// locals of locals its `+` chain concatenates can take, where it concatenates any, and none where
// it is not text.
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

// withLocals is expression with each identifier its `+` chain concatenates that values names put
// in place as a literal of its value.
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

// foldedStatementsIn is every statement under node, each outermost expression that has text,
// lower-cased with its whitespace collapsed, a statement whose `+` chain concatenates a local of
// locals rendered once for each value its locals can take (foldedTexts).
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
		// The whole concatenation is one statement; its parts are not statements of their own.
		return len(texts) == 0
	})
	return statements
}

// packageValue is the value file declares for the package-level name, with the name's identifier,
// where it declares one value per name.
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

// functionDeclarations are the top-level functions and methods of file named name.
func functionDeclarations(file *ast.File, name string) []*ast.FuncDecl {
	var functions []*ast.FuncDecl
	for _, declared := range file.Decls {
		if function, ok := declared.(*ast.FuncDecl); ok && function.Name.Name == name {
			functions = append(functions, function)
		}
	}
	return functions
}

// fieldFunctions are the function literals bound to field in the package-level value name of file,
// each with the key that binds it.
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
