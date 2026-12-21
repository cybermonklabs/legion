package program

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

// The capability census's carry rule reads, in each package's own pass, how a function keeps each
// result of a call that can hold a refusal (Call.Kept), each place its results can change after a
// return statement (Function.Rewrites), and each context it derives with a cause or a value
// (Function.Derives). Package api's functions are read the same way from the census's own pass
// (ReadKeeping).

// KeptType is what a result of a call is to the carry rule.
type KeptType uint8

const (
	// KeptRefusal is an error, a type that implements error, CodePackage's Code, or api's
	// *ruleAtCall.
	KeptRefusal KeptType = iota + 1
	// KeptPart is a type that reaches a KeptRefusal type through a pointer, an array or slice
	// element, a map key or value, a chan element, a func result or a struct field, but not
	// through an interface.
	KeptPart
	// KeptInterface is an interface other than error that an error can be the value of (any).
	KeptInterface
)

// SiteKind is the census table a Need's site is named in.
type SiteKind uint8

const (
	// TranslationSite is an if, case, else or default clause, by its condition's text ("else",
	// "default"), whose return answers something other than the result it tests.
	TranslationSite SiteKind = iota + 1
	// JoinSite is an errors.Join call, by "errors.Join".
	JoinSite
	// ResultSite is the call itself, by the function it names, or its function expression where
	// it names none: a KeptPart or a KeptInterface result.
	ResultSite
)

// DropKind is how a result no form carries is dropped, where the drop is one a shared drop's
// Drops stop may hold.
type DropKind uint8

const (
	// DropOther is any other use.
	DropOther DropKind = iota
	// DropUnbound is a call that is a statement of its own.
	DropUnbound
	// DropBlank is a result bound to _.
	DropBlank
	// DropLogged is an error bound to a local whose every other use is the test err != nil of the
	// if statement after it, which returns nothing, and an argument of a log call in its block.
	DropLogged
)

// Kept is how a function keeps one result of a call that can hold a refusal. Carried marks a
// result every use of which takes a form of the carry rule, once each of Needs holds; Why,
// Strings[Why-1], says why it does not where Carried is false, Drop how it is dropped, and Site
// is the call's own site (a TranslationSite, by the function the call names), which the census
// table names where the judge keeps the result as it does on purpose, in a form of the rule or not.
type Kept struct {
	Result  int
	Type    KeptType
	Carried bool
	Needs   []Need
	Why     int
	Drop    DropKind
	Site    Need
}

// Need is what one use of a result needs of the census table: each of Helpers, Strings[h] for
// each h, a carry helper, or, where Kind is set, its site, by Strings[Form] and Ordinal, named in
// the table Kind says. A need with helpers and a site holds where either does.
type Need struct {
	Helpers []int
	Kind    SiteKind
	Form    int
	Ordinal int
}

// RewriteHow is how a function's result can change after a return statement.
type RewriteHow uint8

const (
	// RewriteDeferred is a deferred call, in a function with named results, that is no static
	// call and no call through a value a standard-library call binds without a function value.
	RewriteDeferred RewriteHow = iota + 1
	// RewriteNamesResult is a deferred call whose receiver or arguments name a named result.
	RewriteNamesResult
	// RewriteAddress is the address of a named result taken.
	RewriteAddress
	// RewriteLiteral is a function literal that assigns or captures a named result.
	RewriteLiteral
	// RewriteReturned is a deferred call or literal that names a local the function returns,
	// whose type reaches a KeptRefusal type.
	RewriteReturned
)

// Rewrite is one place where a function's result can change after a return statement: Name is
// the result or the local it names, or the deferred call's function for RewriteDeferred. Defer
// and Ordinal are the site of the defer statement that holds it, where one does: the deferred
// call's form (as a ResultSite's) and its ordinal among the body's defer statements of that form,
// by which a census table can name a deferred call that changes no answer.
type Rewrite struct {
	At      Pos
	How     RewriteHow
	Name    string
	Defer   string
	Ordinal int
}

// KeptRead is a Kept with its names read.
type KeptRead struct {
	Result  int
	Type    KeptType
	Carried bool
	Needs   []NeedRead
	Why     string
	Drop    DropKind
	Site    NeedRead
}

// NeedRead is a Need with its names read.
type NeedRead struct {
	Helpers []string
	Kind    SiteKind
	Form    string
	Ordinal int
}

// RewriteRead is a Rewrite at a position of the syntax.
type RewriteRead struct {
	At      token.Pos
	How     RewriteHow
	Name    string
	Defer   string
	Ordinal int
}

// Keeping is one body as the carry rule reads it: how it keeps the results of each call of its
// own body, each place its results can change after a return, each context it derives with a
// cause or a value (by the deriving function, "context.WithValue"), and the clause site of each
// return statement that is the one statement of an if, case, else or default clause.
type Keeping struct {
	Calls    map[*ast.CallExpr][]KeptRead
	Rewrites []RewriteRead
	Derives  []DeriveRead
	Returns  map[*ast.ReturnStmt]NeedRead
}

// DeriveRead is one call that derives the context a function returns with a cause or a value, by
// the deriving function ("context.WithValue").
type DeriveRead struct {
	At   token.Pos
	Name string
}

// KeptReads is kept with the names of p's Strings read.
func (p *Package) KeptReads(kept []Kept) []KeptRead {
	reads := make([]KeptRead, len(kept))
	for index, each := range kept {
		read := KeptRead{Result: each.Result, Type: each.Type, Carried: each.Carried, Drop: each.Drop, Site: p.needRead(each.Site)}
		if each.Why > 0 {
			read.Why = p.Strings[each.Why-1]
		}
		for _, need := range each.Needs {
			read.Needs = append(read.Needs, p.needRead(need))
		}
		reads[index] = read
	}
	return reads
}

// needRead is need with the names of p's Strings read.
func (p *Package) needRead(need Need) NeedRead {
	read := NeedRead{Kind: need.Kind, Ordinal: need.Ordinal}
	if need.Kind != 0 {
		read.Form = p.Strings[need.Form]
	}
	for _, helper := range need.Helpers {
		read.Helpers = append(read.Helpers, p.Strings[helper])
	}
	return read
}

// kept writes reads as the summary keeps them, each name in Strings.
func (b *builder) kept(reads []KeptRead) []Kept {
	if len(reads) == 0 {
		return nil
	}
	kept := make([]Kept, len(reads))
	for index, read := range reads {
		each := Kept{Result: read.Result, Type: read.Type, Carried: read.Carried, Drop: read.Drop, Site: b.need(read.Site)}
		if read.Why != "" {
			each.Why = b.str(read.Why) + 1
		}
		for _, need := range read.Needs {
			each.Needs = append(each.Needs, b.need(need))
		}
		kept[index] = each
	}
	return kept
}

// need writes read as the summary keeps it, each name in Strings.
func (b *builder) need(read NeedRead) Need {
	need := Need{Kind: read.Kind, Ordinal: read.Ordinal}
	if read.Kind != 0 {
		need.Form = b.str(read.Form)
	}
	for _, helper := range read.Helpers {
		need.Helpers = append(need.Helpers, b.str(helper))
	}
	return need
}

// keptOwner is the name the carry rule gives the declared function whose body holds n, as
// ReadKeeping's owner, and that function's body.
func (b *builder) keptOwner(n *node) (string, *ast.BlockStmt) {
	switch {
	case n.object != nil:
		return guardName(n.object), n.body
	case n.declaring != nil:
		return guardName(n.declaring.object), n.declaring.body
	}
	return "package " + b.pass.Pkg.Name(), n.body
}

// ruleAtCallType is api's ruleAtCall, an at-call, which the carry rule reads as a refusal.
var ruleAtCallType = routes.APIPackage + ".ruleAtCall"

// TypeOfKept is what a result of type t is to the carry rule, 0 for none of KeptType. An
// interface that error cannot be assigned to (context.Context, api's queryer, pgx.Row) holds no
// refusal as its value, and hands one out only through a call of its methods, which the carry
// rule reads at that call.
func TypeOfKept(t types.Type) KeptType {
	switch {
	case refusalType(t):
		return KeptRefusal
	case types.IsInterface(t):
		if !types.AssignableTo(errorType, t) {
			return 0
		}
		return KeptInterface
	case reachesRefusal(t, map[types.Type]bool{}):
		return KeptPart
	}
	return 0
}

// refusalType reports whether t is error, a type that implements it, CodePackage's Code, or a
// pointer to api's ruleAtCall.
func refusalType(t types.Type) bool {
	t = types.Unalias(t)
	if _, parameter := t.(*types.TypeParam); parameter {
		return false
	}
	if types.Implements(t, errorInterface) {
		return true
	}
	if named, ok := t.(*types.Named); ok && named.Obj().Pkg() != nil && objectName(named.Obj()) == CodePackage+".Code" {
		return true
	}
	pointer, ok := t.(*types.Pointer)
	if !ok {
		return false
	}
	named, ok := types.Unalias(pointer.Elem()).(*types.Named)
	return ok && named.Obj().Pkg() != nil && objectName(named.Obj()) == ruleAtCallType
}

// reachesRefusal reports whether t holds a refusalType in a pointer's target, an element, a map's
// key or value, a func's result or a struct field, other than through an interface.
func reachesRefusal(t types.Type, seen map[types.Type]bool) bool {
	t = types.Unalias(t)
	if seen[t] {
		return false
	}
	seen[t] = true
	var parts []types.Type
	switch u := t.Underlying().(type) {
	case *types.Pointer:
		parts = append(parts, u.Elem())
	case *types.Slice:
		parts = append(parts, u.Elem())
	case *types.Array:
		parts = append(parts, u.Elem())
	case *types.Chan:
		parts = append(parts, u.Elem())
	case *types.Map:
		parts = append(parts, u.Key(), u.Elem())
	case *types.Signature:
		for each := range u.Results().Variables() {
			parts = append(parts, each.Type())
		}
	case *types.Struct:
		for field := range u.Fields() {
			parts = append(parts, field.Type())
		}
	}
	for _, part := range parts {
		if refusalType(part) || !types.IsInterface(part) && reachesRefusal(part, seen) {
			return true
		}
	}
	return false
}

// keepReader reads one body for ReadKeeping.
type keepReader struct {
	info    *types.Info
	body    *ast.BlockStmt
	sig     *types.Signature
	owner   string
	parents map[ast.Node]ast.Node
	// nested marks each identifier inside a function literal of the body; refs is each
	// identifier that names each variable in the body, its literals' included, but the name of
	// a var declaration that gives it no value.
	nested map[*ast.Ident]bool
	refs   map[*types.Var][]*ast.Ident
	// calls is each call of the body's own, outside its literals, in source order; clauses the
	// site of each if, else block and case clause of its own; results the site of each call
	// (ResultSite); joins the ordinal of each errors.Join call.
	calls   []*ast.CallExpr
	clauses map[ast.Node]NeedRead
	results map[*ast.CallExpr]NeedRead
	joins   map[*ast.CallExpr]int
	// bound is how often each local of the declared function's body is assigned, and literals
	// how often a function literal.
	bound, literals map[*types.Var]int
	kept            map[*ast.CallExpr]*callKeep
	claimed         map[*ast.Ident]bool
}

// callKeep is how the body keeps each result of one call that can hold a refusal.
type callKeep struct {
	results []*keptResult
}

// keptResult is one result as the forms read it, before each local it is bound to is checked for
// other uses (bound) and each call it is handed to is read (inner): its type, and whether it is
// its call's last result.
type keptResult struct {
	read  KeptRead
	typ   types.Type
	last  bool
	bound []*types.Var
	inner []*ast.CallExpr
}

// ReadKeeping reads body, of signature sig, whose declared function the census names owner and
// whose body is outer (body itself for a declared function): how it keeps each result of its own
// calls that can hold a refusal (Kept), its Rewrites and its Derives.
func ReadKeeping(info *types.Info, body *ast.BlockStmt, sig *types.Signature, owner string, outer *ast.BlockStmt) *Keeping {
	k := &keepReader{
		info: info, body: body, sig: sig, owner: owner,
		parents: map[ast.Node]ast.Node{}, nested: map[*ast.Ident]bool{}, refs: map[*types.Var][]*ast.Ident{},
		clauses: map[ast.Node]NeedRead{}, results: map[*ast.CallExpr]NeedRead{}, joins: map[*ast.CallExpr]int{},
		bound: map[*types.Var]int{}, literals: map[*types.Var]int{}, kept: map[*ast.CallExpr]*callKeep{}, claimed: map[*ast.Ident]bool{},
	}
	keeping := &Keeping{Calls: map[*ast.CallExpr][]KeptRead{}, Returns: map[*ast.ReturnStmt]NeedRead{}}
	if body == nil {
		return keeping
	}
	k.read(outer)
	for _, c := range k.calls {
		k.keepCall(c)
	}
	final := map[*ast.CallExpr]bool{}
	for _, c := range k.calls {
		if reads := k.final(c, final); len(reads) > 0 {
			keeping.Calls[c] = reads
		}
	}
	for node, site := range k.clauses {
		var list []ast.Stmt
		switch clause := node.(type) {
		case *ast.IfStmt:
			list = clause.Body.List
		case *ast.BlockStmt:
			list = clause.List
		case *ast.CaseClause:
			list = clause.Body
		}
		if len(list) == 1 {
			if ret, ok := list[0].(*ast.ReturnStmt); ok {
				keeping.Returns[ret] = site
			}
		}
	}
	keeping.Rewrites = k.rewrites()
	for _, c := range k.derives() {
		keeping.Derives = append(keeping.Derives, DeriveRead{At: c.Pos(), Name: "context." + calledFunc(info, c).Name()})
	}
	return keeping
}

// read reads the body's parents, identifiers, own calls, clauses and the sites of its calls, and
// what the declared function's body, outer, binds to each local.
func (k *keepReader) read(outer *ast.BlockStmt) {
	var stack []ast.Node
	depth := 0
	ast.Inspect(k.body, func(visited ast.Node) bool {
		if visited == nil {
			if _, literal := stack[len(stack)-1].(*ast.FuncLit); literal {
				depth--
			}
			stack = stack[:len(stack)-1]
			return true
		}
		if len(stack) > 0 {
			k.parents[visited] = stack[len(stack)-1]
		}
		stack = append(stack, visited)
		switch x := visited.(type) {
		case *ast.FuncLit:
			depth++
		case *ast.Ident:
			if variable := k.variable(x); variable != nil && !k.declaredEmpty(x) {
				k.refs[variable] = append(k.refs[variable], x)
				k.nested[x] = depth > 0
			}
		case *ast.CallExpr:
			if depth == 0 {
				k.calls = append(k.calls, x)
			}
		}
		return true
	})
	type clause struct {
		node ast.Node
		form string
	}
	var clauses []clause
	ast.Inspect(k.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.IfStmt:
			clauses = append(clauses, clause{x, types.ExprString(x.Cond)})
			if block, ok := x.Else.(*ast.BlockStmt); ok {
				clauses = append(clauses, clause{block, "else"})
			}
		case *ast.SwitchStmt:
			for _, each := range x.Body.List {
				if c, ok := each.(*ast.CaseClause); ok {
					clauses = append(clauses, clause{c, caseForm(c)})
				}
			}
		}
		return true
	})
	slices.SortStableFunc(clauses, func(x, y clause) int { return int(x.node.Pos() - y.node.Pos()) })
	ordinals := map[string]int{}
	for _, each := range clauses {
		ordinals[each.form]++
		k.clauses[each.node] = NeedRead{Kind: TranslationSite, Form: each.form, Ordinal: ordinals[each.form]}
	}
	forms := map[string]int{}
	joins := 0
	for _, c := range k.calls {
		if form := k.callForm(c); form != "" {
			forms[form]++
			k.results[c] = NeedRead{Kind: ResultSite, Form: form, Ordinal: forms[form]}
		}
		if isFunc(calledFunc(k.info, c), "errors", "Join") {
			joins++
			k.joins[c] = joins
		}
	}
	if outer == nil {
		outer = k.body
	}
	ast.Inspect(outer, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.AssignStmt:
			for index, target := range x.Lhs {
				variable := k.variable(target)
				if variable == nil {
					continue
				}
				k.bound[variable]++
				if len(x.Lhs) == len(x.Rhs) {
					if _, literal := ast.Unparen(x.Rhs[index]).(*ast.FuncLit); literal {
						k.literals[variable]++
					}
				}
			}
		case *ast.ValueSpec:
			for index, name := range x.Names {
				variable := k.variable(name)
				if variable == nil || len(x.Values) == 0 {
					continue
				}
				k.bound[variable]++
				if len(x.Names) == len(x.Values) {
					if _, literal := ast.Unparen(x.Values[index]).(*ast.FuncLit); literal {
						k.literals[variable]++
					}
				}
			}
		}
		return true
	})
}

// caseForm is a case clause's site form: its expressions' text, or "default".
func caseForm(c *ast.CaseClause) string {
	if c.List == nil {
		return "default"
	}
	texts := make([]string, len(c.List))
	for index, expression := range c.List {
		texts[index] = types.ExprString(expression)
	}
	return strings.Join(texts, ", ")
}

// variable is the variable, no field, that an identifier names.
func (k *keepReader) variable(expression ast.Expr) *types.Var {
	ident, ok := ast.Unparen(expression).(*ast.Ident)
	if !ok {
		return nil
	}
	object := k.info.Defs[ident]
	if object == nil {
		object = k.info.Uses[ident]
	}
	variable, ok := object.(*types.Var)
	if !ok || variable.IsField() {
		return nil
	}
	return variable
}

// declaredEmpty reports whether ident names a variable a var declaration gives no value.
func (k *keepReader) declaredEmpty(ident *ast.Ident) bool {
	spec, ok := k.parents[ident].(*ast.ValueSpec)
	return ok && len(spec.Values) == 0 && slices.Contains(spec.Names, ident)
}

// local reports whether variable is a variable of the body's own: declared in it, or a parameter
// or a result of its signature.
func (k *keepReader) local(variable *types.Var) bool {
	if variable.Pos() >= k.body.Pos() && variable.Pos() < k.body.End() {
		return !k.inLiteral(variable.Pos())
	}
	if k.sig == nil {
		return false
	}
	for _, tuple := range []*types.Tuple{k.sig.Params(), k.sig.Results()} {
		for each := range tuple.Variables() {
			if each == variable {
				return true
			}
		}
	}
	return false
}

// inLiteral reports whether at is inside a function literal of the body.
func (k *keepReader) inLiteral(at token.Pos) bool {
	inside := false
	ast.Inspect(k.body, func(visited ast.Node) bool {
		if inside || visited == nil || at < visited.Pos() || at >= visited.End() {
			return false
		}
		if _, literal := visited.(*ast.FuncLit); literal {
			inside = true
			return false
		}
		return true
	})
	return inside
}

// isFunc reports whether fn is the function name of the package at path.
func isFunc(fn *types.Func, path, name string) bool {
	return fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == path && fn.Name() == name && fn.Signature().Recv() == nil
}

// callForm is c's site form (ResultSite): the function it names, as guardName names it, or its
// function expression; "" for a conversion or a builtin.
func (k *keepReader) callForm(c *ast.CallExpr) string {
	if fn := calledFunc(k.info, c); fn != nil {
		if fn.Pkg() == nil {
			return ""
		}
		return guardName(fn)
	}
	if value, ok := k.info.Types[c.Fun]; ok && (value.IsType() || value.IsBuiltin()) {
		return ""
	}
	return types.ExprString(withoutInstance(c.Fun))
}

// helperName is the name a census table names c's function by as a carry helper: the function it
// names, or "<owner>.<local>" for a local of the declared function bound once, to a function
// literal; "" for any other.
func (k *keepReader) helperName(c *ast.CallExpr) string {
	if fn := calledFunc(k.info, c); fn != nil {
		if fn.Pkg() == nil {
			return ""
		}
		return guardName(fn)
	}
	variable := k.variable(withoutInstance(c.Fun))
	if variable == nil || k.bound[variable] != 1 || k.literals[variable] != 1 {
		return ""
	}
	return k.owner + "." + variable.Name()
}

// resultTypes is each result type of c, none for a conversion or a builtin.
func (k *keepReader) resultTypes(c *ast.CallExpr) []types.Type {
	if value, ok := k.info.Types[c.Fun]; ok && (value.IsType() || value.IsBuiltin()) {
		return nil
	}
	switch t := k.info.TypeOf(c).(type) {
	case nil:
		return nil
	case *types.Tuple:
		var each []types.Type
		for variable := range t.Variables() {
			each = append(each, variable.Type())
		}
		return each
	default:
		return []types.Type{t}
	}
}

// keepCall reads how the body keeps each result of c that can hold a refusal, once. A context's
// Value answers what a context.WithValue put there, which the carry rule judges at the function
// that derives the context (Function.Derives), so its result is no part of the rule here.
func (k *keepReader) keepCall(c *ast.CallExpr) *callKeep {
	if held, ok := k.kept[c]; ok {
		return held
	}
	keep := &callKeep{}
	k.kept[c] = keep
	if fn := calledFunc(k.info, c); fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == "context" && fn.Name() == "Value" {
		return keep
	}
	var refusals []*keptResult
	results := k.resultTypes(c)
	for index, t := range results {
		kind := TypeOfKept(t)
		if kind == 0 {
			continue
		}
		result := &keptResult{read: KeptRead{Result: index, Type: kind}, typ: t, last: index == len(results)-1}
		keep.results = append(keep.results, result)
		if kind == KeptRefusal {
			result.read.Carried = true
			refusals = append(refusals, result)
			continue
		}
		if site, ok := k.results[c]; ok {
			result.read.Carried = true
			result.read.Needs = []NeedRead{site}
		} else {
			result.read.Why = "a part of it can hold a refusal, and the call names no function a census table can name its site by"
		}
	}
	if len(refusals) > 0 {
		k.flow(c, refusals)
	}
	return keep
}

// fail marks each of results carried by no form, for why.
func fail(results []*keptResult, why string, drop DropKind) {
	for _, result := range results {
		if result.read.Carried {
			result.read.Carried, result.read.Why, result.read.Drop = false, why, drop
		}
	}
}

// flow reads the form the use of c's results takes, for each of results.
func (k *keepReader) flow(c *ast.CallExpr, results []*keptResult) {
	var expression ast.Node = c
	parent := k.parents[expression]
	composite := false
climb:
	for {
		switch p := parent.(type) {
		case *ast.ParenExpr:
		case *ast.KeyValueExpr:
			if _, ok := k.parents[p].(*ast.CompositeLit); !ok || p.Value != expression {
				fail(results, "its result is used where no form carries it", DropOther)
				return
			}
		case *ast.CompositeLit:
			composite = true
		case *ast.UnaryExpr:
			if _, ok := expression.(*ast.CompositeLit); !ok || p.Op != token.AND {
				fail(results, "its result is used where no form carries it", DropOther)
				return
			}
		default:
			break climb
		}
		expression, parent = parent, k.parents[parent]
	}
	if _, returned := parent.(*ast.ReturnStmt); composite && !returned {
		fail(results, "it is put in a composite literal that is not returned", DropOther)
		return
	}
	switch p := parent.(type) {
	case *ast.ReturnStmt:
	case *ast.CallExpr:
		if !slices.Contains(p.Args, expression.(ast.Expr)) {
			fail(results, "its result is called", DropOther)
			return
		}
		k.handedTo(p, expression.(ast.Expr), results)
	case *ast.AssignStmt:
		if p.Tok != token.DEFINE && p.Tok != token.ASSIGN {
			fail(results, "an assignment that is no = or := takes it", DropOther)
			return
		}
		k.bind(p, p.Lhs, p.Rhs, expression.(ast.Expr), results)
	case *ast.ValueSpec:
		names := make([]ast.Expr, len(p.Names))
		for index, name := range p.Names {
			names[index] = name
		}
		k.bind(p, names, p.Values, expression.(ast.Expr), results)
	case *ast.ExprStmt:
		fail(results, "the call is a statement of its own", DropUnbound)
	case *ast.GoStmt, *ast.DeferStmt:
		fail(results, "a go or a defer statement drops its results", DropOther)
	default:
		fail(results, "its result is used where no form carries it", DropOther)
	}
}

// handedTo reads results handed to p as its argument argument: carried where fmt.Errorf wraps it
// as its one %w operand, errors.Join joins it (a site the table names), or a carry helper takes
// it, and p's own results are carried.
func (k *keepReader) handedTo(p *ast.CallExpr, argument ast.Expr, results []*keptResult) {
	fn := calledFunc(k.info, p)
	var need *NeedRead
	switch {
	case isFunc(fn, "fmt", "Errorf"):
		if !k.wrapsAlone(p, argument) {
			fail(results, "fmt.Errorf formats it without wrapping it as its one %w operand", DropOther)
			return
		}
	case isFunc(fn, "errors", "Join"):
		need = &NeedRead{Kind: JoinSite, Form: "errors.Join", Ordinal: k.joins[p]}
	default:
		name := k.helperName(p)
		if name == "" {
			fail(results, "it is handed to a call that names no function a census table can name a carry helper by", DropOther)
			return
		}
		if k.logCall(p) {
			fail(results, "it is handed to "+name, DropOther)
			return
		}
		need = &NeedRead{Helpers: []string{name}}
	}
	inner := k.keepCall(p)
	if !slices.ContainsFunc(inner.results, func(each *keptResult) bool { return each.read.Type == KeptRefusal }) {
		fail(results, "it is handed to a call whose results hold no refusal", DropOther)
		return
	}
	for _, result := range results {
		result.inner = append(result.inner, p)
		if need != nil {
			result.read.Needs = append(result.read.Needs, *need)
		}
	}
}

// wrapsAlone reports whether p, a call of fmt.Errorf, has a constant format with one %w verb, and
// that verb's operand is argument.
func (k *keepReader) wrapsAlone(p *ast.CallExpr, argument ast.Expr) bool {
	if len(p.Args) == 0 || p.Ellipsis.IsValid() {
		return false
	}
	format := k.info.Types[p.Args[0]].Value
	if format == nil || format.Kind() != constant.String {
		return false
	}
	wraps := wrapOperands(constant.StringVal(format))
	return len(wraps) == 1 && wraps[0]+1 < len(p.Args) && p.Args[wraps[0]+1] == argument
}

// logCall reports whether c calls a function or method of log/slog or log.
func (k *keepReader) logCall(c *ast.CallExpr) bool {
	fn := calledFunc(k.info, c)
	return fn != nil && fn.Pkg() != nil && (fn.Pkg().Path() == "log/slog" || fn.Pkg().Path() == "log")
}

// bind reads results bound by stmt, an assignment or a var declaration of lhs from rhs, where
// value is the call's expression among rhs: each must be bound to a local of the body's own,
// tested by the statements after stmt (checks), or, for an at-call, returned by every later
// return that answers no refusal (held).
func (k *keepReader) bind(stmt ast.Node, lhs, rhs []ast.Expr, value ast.Expr, results []*keptResult) {
	targets := lhs
	if len(rhs) > 1 {
		at := slices.Index(rhs, value)
		if at < 0 || at >= len(lhs) {
			fail(results, "its result is used where no form carries it", DropOther)
			return
		}
		targets = lhs[at : at+1]
	}
	var pending []*types.Var
	byVar := map[*types.Var]*keptResult{}
	for _, result := range results {
		if result.read.Result >= len(targets) {
			fail([]*keptResult{result}, "its result is used where no form carries it", DropOther)
			continue
		}
		ident, ok := ast.Unparen(targets[result.read.Result]).(*ast.Ident)
		switch {
		case !ok:
			fail([]*keptResult{result}, "it is stored in a field, an element or a pointee", DropOther)
			continue
		case ident.Name == "_":
			fail([]*keptResult{result}, "it is bound to _", DropBlank)
			continue
		}
		variable := k.variable(ident)
		switch {
		case variable == nil || packageLevel(variable):
			fail([]*keptResult{result}, "it is stored in a package-level variable", DropOther)
			continue
		case !k.local(variable):
			fail([]*keptResult{result}, "it is stored in a variable a function literal captures", DropOther)
			continue
		}
		k.claimed[ident] = true
		result.bound = append(result.bound, variable)
		pending = append(pending, variable)
		byVar[variable] = result
	}
	if len(pending) == 0 {
		return
	}
	var primary *types.Var
	for _, variable := range pending {
		if result := byVar[variable]; result.last && types.Identical(result.typ, errorType) {
			primary = variable
		}
	}
	statement := stmt
	if spec, ok := stmt.(*ast.ValueSpec); ok {
		statement = k.parents[k.parents[spec]]
	}
	sequence, ok := k.following(statement)
	if !ok {
		fail(results, "the statement after it does not test it", DropOther)
		return
	}
	outcome := k.checks(sequence, pending, primary)
	for _, variable := range pending {
		result := byVar[variable]
		got := outcome[variable]
		if got.ok {
			result.read.Needs = append(result.read.Needs, got.needs...)
			continue
		}
		if TypeOfKept(variable.Type()) == KeptRefusal && namedName(variable.Type()) == ruleAtCallType {
			if why, held := k.held(statement, variable); held {
				continue
			} else if why != "" {
				got.why = why
			}
		}
		drop := DropOther
		if variable == primary && k.logged(sequence, variable) {
			drop = DropLogged
		}
		fail([]*keptResult{result}, got.why, drop)
	}
}

// following is the statements stmt's tests come in: an if or a switch whose init stmt is, then
// the statements after that; or the statements after stmt in its block or clause.
func (k *keepReader) following(stmt ast.Node) ([]ast.Stmt, bool) {
	parent := k.parents[stmt]
	switch p := parent.(type) {
	case *ast.IfStmt:
		if p.Init != stmt {
			return nil, false
		}
		rest, _ := k.following(p)
		return append([]ast.Stmt{p}, rest...), true
	case *ast.SwitchStmt:
		if p.Init != stmt {
			return nil, false
		}
		rest, _ := k.following(p)
		return append([]ast.Stmt{p}, rest...), true
	}
	var list []ast.Stmt
	switch p := parent.(type) {
	case *ast.BlockStmt:
		list = p.List
	case *ast.CaseClause:
		list = p.Body
	case *ast.CommClause:
		list = p.Body
	default:
		return nil, false
	}
	at := slices.IndexFunc(list, func(each ast.Stmt) bool { return each == stmt })
	if at < 0 {
		return nil, false
	}
	return list[at+1:], true
}

// resolution is how the tests after a binding settle one local: carried (ok), with needs, or
// why not.
type resolution struct {
	ok    bool
	needs []NeedRead
	why   string
}

// checkClause is one clause of an if or a switch: its site, its condition (nil for else and
// default) and its statements.
type checkClause struct {
	node ast.Node
	cond ast.Expr
	body []ast.Stmt
}

// checks reads how sequence, the statements a binding's tests come in, settles each of pending,
// where primary is the local of the call's error, which no test may answer past while it is
// pending: each statement is an if or a tagless switch whose clauses test a local for nil and
// return it (directly, wrapped, joined or handed to a carry helper), or return something else (a
// translation the table names), or a return of the locals; anything else, or a clause that uses
// a pending local and returns nothing, leaves the rest uncarried.
func (k *keepReader) checks(sequence []ast.Stmt, pending []*types.Var, primary *types.Var) map[*types.Var]resolution {
	outcome := map[*types.Var]resolution{}
	acc := map[*types.Var][]NeedRead{}
	open := slices.Clone(pending)
	stop := func(why string) {
		for _, variable := range open {
			outcome[variable] = resolution{why: why}
		}
		open = nil
	}
	for _, statement := range sequence {
		if len(open) == 0 {
			break
		}
		var clauses []checkClause
		switch s := statement.(type) {
		case *ast.IfStmt:
			for each := s; each != nil; {
				clauses = append(clauses, checkClause{node: each, cond: each.Cond, body: each.Body.List})
				switch next := each.Else.(type) {
				case *ast.IfStmt:
					if next.Init != nil {
						stop("the statement after it does not test it")
						break
					}
					each = next
					continue
				case *ast.BlockStmt:
					clauses = append(clauses, checkClause{node: next, body: next.List})
				}
				each = nil
			}
		case *ast.SwitchStmt:
			if s.Tag != nil {
				stop("the statement after it does not test it")
				break
			}
			var fallback *ast.CaseClause
			for _, each := range s.Body.List {
				c := each.(*ast.CaseClause)
				if c.List == nil {
					fallback = c
					continue
				}
				clauses = append(clauses, checkClause{node: c, cond: c.List[0], body: c.Body})
			}
			if fallback != nil {
				clauses = append(clauses, checkClause{node: fallback, body: fallback.Body})
			}
		case *ast.ReturnStmt:
			for _, variable := range slices.Clone(open) {
				if ok, needs := k.returned(s.Results, variable, nil); ok {
					outcome[variable] = resolution{ok: true, needs: append(slices.Clone(acc[variable]), needs...)}
					open = slices.DeleteFunc(open, func(each *types.Var) bool { return each == variable })
				}
			}
			stop("a return after it answers without it")
		default:
			stop("the statement after it does not test it")
		}
		if len(open) == 0 || len(clauses) == 0 {
			continue
		}
		settled := true
		var settledHere []*types.Var
		for _, clause := range clauses {
			if len(open) == 0 {
				break
			}
			site := k.clauses[clause.node]
			if ret, ok := k.finalReturn(clause.body, open); ok {
				tested := k.nilTest(leftmost(clause.cond), open)
				if tested != nil {
					k.claimTest(leftmost(clause.cond))
				}
				carriedTested := false
				var carriedNeeds []NeedRead
				if tested != nil && (tested == primary || !slices.Contains(open, primary)) {
					carriedTested, carriedNeeds = k.returned(ret.Results, tested, &site)
				}
				if carriedTested {
					outcome[tested] = resolution{ok: true, needs: append(slices.Clone(acc[tested]), carriedNeeds...)}
					settledHere = append(settledHere, tested)
					for _, other := range open {
						if other == tested {
							continue
						}
						if ok, needs := k.returned(ret.Results, other, &site); ok {
							outcome[other] = resolution{ok: true, needs: append(slices.Clone(acc[other]), needs...)}
							settledHere = append(settledHere, other)
						}
					}
				} else {
					for _, variable := range open {
						acc[variable] = append(acc[variable], site)
					}
					k.claimIn(clause.cond, open)
					k.claimIn(ret, open)
					if tested != nil {
						outcome[tested] = resolution{ok: true, needs: slices.Clone(acc[tested])}
						settledHere = append(settledHere, tested)
					}
				}
				if settled {
					open = slices.DeleteFunc(open, func(each *types.Var) bool { return slices.Contains(settledHere, each) })
					settledHere = nil
				}
				continue
			}
			if !k.exits(clause.body) && !k.uses(clause.cond, open) && !k.usesAll(clause.body, open) {
				settled = false
				continue
			}
			stop("a branch after it uses it and answers without it")
			break
		}
		if !settled {
			for _, variable := range settledHere {
				delete(outcome, variable)
			}
		}
	}
	for _, variable := range open {
		if _, ok := outcome[variable]; !ok {
			outcome[variable] = resolution{why: "the statement after it does not test it"}
		}
	}
	return outcome
}

// leftmost is the first operand of a || chain, cond itself where it is none.
func leftmost(cond ast.Expr) ast.Expr {
	for {
		binary, ok := ast.Unparen(cond).(*ast.BinaryExpr)
		if !ok || binary.Op != token.LOR {
			return ast.Unparen(cond)
		}
		cond = binary.X
	}
}

// finalReturn is the return that ends body, where each statement before it names no local of open
// and cannot leave body (a cleanup such as rows.Close()), so that return alone answers for them.
func (k *keepReader) finalReturn(body []ast.Stmt, open []*types.Var) (*ast.ReturnStmt, bool) {
	if len(body) == 0 {
		return nil, false
	}
	ret, ok := body[len(body)-1].(*ast.ReturnStmt)
	if !ok || k.exits(body[:len(body)-1]) || k.usesAll(body[:len(body)-1], open) {
		return nil, false
	}
	return ret, true
}

// nilTest is the local of open that test tests for a value, test being "v != nil", "nil != v" or,
// for a code, "!v.IsZero()".
func (k *keepReader) nilTest(test ast.Expr, open []*types.Var) *types.Var {
	var operand ast.Expr
	switch x := ast.Unparen(test).(type) {
	case *ast.BinaryExpr:
		if x.Op != token.NEQ {
			return nil
		}
		switch {
		case k.isNil(x.Y):
			operand = x.X
		case k.isNil(x.X):
			operand = x.Y
		}
	case *ast.UnaryExpr:
		call, ok := ast.Unparen(x.X).(*ast.CallExpr)
		if x.Op != token.NOT || !ok || len(call.Args) != 0 {
			return nil
		}
		selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != "IsZero" {
			return nil
		}
		operand = selector.X
	}
	if operand == nil {
		return nil
	}
	if variable := k.variable(operand); variable != nil && slices.Contains(open, variable) {
		return variable
	}
	return nil
}

func (k *keepReader) isNil(expression ast.Expr) bool {
	ident, ok := ast.Unparen(expression).(*ast.Ident)
	if !ok {
		return false
	}
	_, isNil := k.info.Uses[ident].(*types.Nil)
	return isNil
}

// claimTest claims the identifier test tests.
func (k *keepReader) claimTest(test ast.Expr) {
	ast.Inspect(test, func(visited ast.Node) bool {
		if ident, ok := visited.(*ast.Ident); ok && k.variable(ident) != nil {
			k.claimed[ident] = true
		}
		return true
	})
}

// claimIn claims each identifier under root that names one of open.
func (k *keepReader) claimIn(root ast.Node, open []*types.Var) {
	if root == nil {
		return
	}
	ast.Inspect(root, func(visited ast.Node) bool {
		if ident, ok := visited.(*ast.Ident); ok && slices.Contains(open, k.variable(ident)) {
			k.claimed[ident] = true
		}
		return true
	})
}

// returned reports whether one of results carries variable out (carried), and what it needs: a
// carry helper it is handed to, or the clause's site in its place where site is set, and a join's
// site. It claims the identifiers that carry it.
func (k *keepReader) returned(results []ast.Expr, variable *types.Var, site *NeedRead) (bool, []NeedRead) {
	for _, result := range results {
		var helpers []string
		var needs []NeedRead
		var idents []*ast.Ident
		if !k.carried(result, variable, &helpers, &needs, &idents) {
			continue
		}
		for _, ident := range idents {
			k.claimed[ident] = true
		}
		if len(helpers) > 0 {
			need := NeedRead{Helpers: helpers}
			if site != nil {
				need.Kind, need.Form, need.Ordinal = site.Kind, site.Form, site.Ordinal
			}
			needs = append(needs, need)
		}
		return true, needs
	}
	return false, nil
}

// carried reports whether expression carries variable out: it is variable, fmt.Errorf's one %w
// operand that carries it, an argument of errors.Join that does, an argument of a call a carry
// helper can be that does, or an element of a composite literal (or its address) that does, which
// puts it in a part of a result whose site the caller's census table names (KeptPart).
func (k *keepReader) carried(expression ast.Expr, variable *types.Var, helpers *[]string, needs *[]NeedRead, idents *[]*ast.Ident) bool {
	switch x := ast.Unparen(expression).(type) {
	case *ast.Ident:
		if k.variable(x) == variable {
			*idents = append(*idents, x)
			return true
		}
	case *ast.UnaryExpr:
		if _, literal := ast.Unparen(x.X).(*ast.CompositeLit); literal && x.Op == token.AND {
			return k.carried(x.X, variable, helpers, needs, idents)
		}
	case *ast.CompositeLit:
		for _, element := range x.Elts {
			if pair, keyed := element.(*ast.KeyValueExpr); keyed {
				element = pair.Value
			}
			if k.carried(element, variable, helpers, needs, idents) {
				return true
			}
		}
	case *ast.CallExpr:
		fn := calledFunc(k.info, x)
		switch {
		case isFunc(fn, "fmt", "Errorf"):
			for _, argument := range x.Args[1:] {
				if k.wrapsAlone(x, argument) && k.carried(argument, variable, helpers, needs, idents) {
					return true
				}
			}
		case isFunc(fn, "errors", "Join"):
			for _, argument := range x.Args {
				if k.carried(argument, variable, helpers, needs, idents) {
					*needs = append(*needs, NeedRead{Kind: JoinSite, Form: "errors.Join", Ordinal: k.joins[x]})
					return true
				}
			}
		default:
			name := k.helperName(x)
			if name == "" || k.logCall(x) {
				return false
			}
			for _, argument := range x.Args {
				if k.carried(argument, variable, helpers, needs, idents) {
					*helpers = append(*helpers, name)
					return true
				}
			}
		}
	}
	return false
}

// exits reports whether body can leave its clause other than at its end: a return, a branch
// statement or a panic, outside its function literals.
func (k *keepReader) exits(body []ast.Stmt) bool {
	exits := false
	for _, statement := range body {
		ast.Inspect(statement, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.FuncLit:
				return false
			case *ast.ReturnStmt, *ast.BranchStmt:
				exits = true
			case *ast.CallExpr:
				if ident, ok := ast.Unparen(x.Fun).(*ast.Ident); ok {
					if _, builtin := k.info.Uses[ident].(*types.Builtin); builtin && ident.Name == "panic" {
						exits = true
					}
				}
			}
			return !exits
		})
	}
	return exits
}

// uses reports whether root names one of open.
func (k *keepReader) uses(root ast.Node, open []*types.Var) bool {
	if root == nil {
		return false
	}
	found := false
	ast.Inspect(root, func(visited ast.Node) bool {
		if ident, ok := visited.(*ast.Ident); ok && slices.Contains(open, k.variable(ident)) {
			found = true
		}
		return !found
	})
	return found
}

func (k *keepReader) usesAll(body []ast.Stmt, open []*types.Var) bool {
	return slices.ContainsFunc(body, func(statement ast.Stmt) bool { return k.uses(statement, open) })
}

// held reports whether variable, an at-call bound at stmt, is held: every return of the body's own
// after stmt returns it or answers a refusal (an error position that is not nil). It claims the
// identifiers of those returns that return it; why says which return answers neither.
func (k *keepReader) held(stmt ast.Node, variable *types.Var) (string, bool) {
	why := ""
	var idents []*ast.Ident
	ast.Inspect(k.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			if x.Pos() < stmt.End() || why != "" {
				return true
			}
			found := false
			for _, result := range x.Results {
				if ident, ok := ast.Unparen(result).(*ast.Ident); ok && k.variable(ident) == variable {
					idents = append(idents, ident)
					found = true
				}
			}
			if !found && (len(x.Results) == 0 || k.isNil(x.Results[len(x.Results)-1])) {
				why = "a later return answers neither a refusal nor the at-call it holds"
			}
		}
		return true
	})
	if why != "" {
		return why, false
	}
	for _, ident := range idents {
		k.claimed[ident] = true
	}
	return "", true
}

// logged reports whether sequence begins with the test "variable != nil" of an if with no else
// and no init but the binding's, whose block leaves nowhere and uses variable only as an argument
// of a log call; it claims nothing, since the result is not carried.
func (k *keepReader) logged(sequence []ast.Stmt, variable *types.Var) bool {
	if len(sequence) == 0 {
		return false
	}
	statement, ok := sequence[0].(*ast.IfStmt)
	if !ok || statement.Else != nil || k.nilTest(statement.Cond, []*types.Var{variable}) != variable || k.exits(statement.Body.List) {
		return false
	}
	for _, ident := range k.refs[variable] {
		if k.nested[ident] {
			return false
		}
		switch {
		case ident.Pos() < statement.Cond.Pos() && k.claimed[ident]:
		case ident.Pos() >= statement.Cond.Pos() && ident.Pos() < statement.Cond.End():
		case ident.Pos() >= statement.Body.Pos() && ident.Pos() < statement.Body.End():
			call, ok := k.parents[ident].(*ast.CallExpr)
			if !ok || !k.logCall(call) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// final is how the body keeps each result of c, its bound locals checked for any use no form
// claims, and each call it is handed to read: carried only where every one of those is.
func (k *keepReader) final(c *ast.CallExpr, seen map[*ast.CallExpr]bool) []KeptRead {
	keep := k.kept[c]
	if keep == nil {
		return nil
	}
	reads := make([]KeptRead, 0, len(keep.results))
	for _, result := range keep.results {
		read := result.read
		read.Needs = slices.Clone(read.Needs)
		for _, variable := range result.bound {
			if !read.Carried {
				break
			}
			for _, ident := range k.refs[variable] {
				switch {
				case k.nested[ident]:
					read.Carried, read.Why, read.Drop = false, "a function literal uses it", DropOther
				case !k.claimed[ident]:
					read.Carried, read.Why, read.Drop = false, "it has another use than its tests", DropOther
				}
				if !read.Carried {
					break
				}
			}
		}
		for _, inner := range result.inner {
			if !read.Carried || seen[inner] {
				break
			}
			seen[inner] = true
			for _, each := range k.final(inner, seen) {
				switch {
				case !each.Carried:
					read.Carried, read.Why, read.Drop = false, "the call it is handed to answers it where no form carries it: "+each.Why, DropOther
				default:
					read.Needs = append(read.Needs, each.Needs...)
				}
			}
			delete(seen, inner)
		}
		if site, ok := k.results[c]; ok && read.Type == KeptRefusal {
			read.Site = NeedRead{Kind: TranslationSite, Form: site.Form, Ordinal: site.Ordinal}
		}
		reads = append(reads, read)
	}
	return reads
}

// rewrites is each place the body's results can change after a return (Rewrite).
func (k *keepReader) rewrites() []RewriteRead {
	named := map[*types.Var]bool{}
	if k.sig != nil {
		for each := range k.sig.Results().Variables() {
			if each.Name() != "" && each.Name() != "_" {
				named[each] = true
			}
		}
	}
	type deferSite struct {
		stmt    *ast.DeferStmt
		form    string
		ordinal int
	}
	var defers []deferSite
	seen := map[string]int{}
	ast.Inspect(k.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.DeferStmt:
			form := k.callForm(x.Call)
			seen[form]++
			defers = append(defers, deferSite{stmt: x, form: form, ordinal: seen[form]})
		}
		return true
	})
	var rewrites []RewriteRead
	add := func(at token.Pos, how RewriteHow, name string) {
		read := RewriteRead{At: at, How: how, Name: name}
		for _, each := range defers {
			if each.stmt.Pos() <= at && at < each.stmt.End() {
				read.Defer, read.Ordinal = each.form, each.ordinal
			}
		}
		if !slices.Contains(rewrites, read) {
			rewrites = append(rewrites, read)
		}
	}
	classes, returned := k.aliases()
	ast.Inspect(k.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			if len(named) > 0 {
				if variable := k.names([]ast.Node{x.Body}, named, true); variable != nil {
					add(x.Pos(), RewriteLiteral, variable.Name())
				}
			}
			return false
		case *ast.UnaryExpr:
			if variable := k.variable(rootOf(x.X)); x.Op == token.AND && named[variable] {
				add(x.Pos(), RewriteAddress, variable.Name())
			}
		case *ast.DeferStmt:
			if len(named) > 0 {
				if calledFunc(k.info, x.Call) == nil && !k.boundByStandard(x.Call) {
					add(x.Pos(), RewriteDeferred, types.ExprString(x.Call.Fun))
				}
				if variable := k.names(deferredOperands(x.Call), named, false); variable != nil {
					add(x.Pos(), RewriteNamesResult, variable.Name())
				}
			}
			ast.Inspect(x.Call, func(inner ast.Node) bool {
				ident, ok := inner.(*ast.Ident)
				if !ok {
					return true
				}
				variable := k.variable(ident)
				if variable == nil || packageLevel(variable) || inner == x.Call.Fun && calledFunc(k.info, x.Call) != nil {
					return true
				}
				if held := returned[find(classes, variable)]; held != nil && (reaches(variable.Type()) || reaches(held.Type())) {
					add(x.Pos(), RewriteReturned, variable.Name())
				}
				return true
			})
		}
		return true
	})
	return rewrites
}

// reaches reports whether a value of type t can hold a refusal (KeptRefusal or KeptPart).
func reaches(t types.Type) bool {
	kind := TypeOfKept(t)
	return kind == KeptRefusal || kind == KeptPart
}

// deferredOperands is a deferred call's receiver, where it calls a method, and its arguments.
func deferredOperands(c *ast.CallExpr) []ast.Node {
	var operands []ast.Node
	if selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr); ok {
		operands = append(operands, selector.X)
	}
	for _, argument := range c.Args {
		operands = append(operands, argument)
	}
	return operands
}

// names is the first of named that roots name, outside function literals unless literals is set.
func (k *keepReader) names(roots []ast.Node, named map[*types.Var]bool, literals bool) *types.Var {
	var found *types.Var
	for _, root := range roots {
		ast.Inspect(root, func(visited ast.Node) bool {
			if found != nil {
				return false
			}
			switch x := visited.(type) {
			case *ast.FuncLit:
				return literals
			case *ast.Ident:
				if variable := k.variable(x); named[variable] {
					found = variable
				}
			}
			return true
		})
	}
	return found
}

// rootOf is the variable expression selects, indexes, slices, dereferences or takes the address
// of, as an identifier; expression itself where it is none of those.
func rootOf(expression ast.Expr) ast.Expr {
	for {
		switch x := ast.Unparen(expression).(type) {
		case *ast.SelectorExpr:
			expression = x.X
		case *ast.IndexExpr:
			expression = x.X
		case *ast.SliceExpr:
			expression = x.X
		case *ast.StarExpr:
			expression = x.X
		case *ast.UnaryExpr:
			if x.Op != token.AND {
				return x
			}
			expression = x.X
		default:
			return x
		}
	}
}

// boundByStandard reports whether c is a call through a local that the body binds only from calls
// of functions of the standard library given no function value (context.WithCancel's cancel).
func (k *keepReader) boundByStandard(c *ast.CallExpr) bool {
	variable := k.variable(c.Fun)
	if variable == nil {
		return false
	}
	bound := false
	standard := true
	ast.Inspect(k.body, func(visited ast.Node) bool {
		assign, ok := visited.(*ast.AssignStmt)
		if !ok {
			return true
		}
		for index, target := range assign.Lhs {
			if k.variable(target) != variable {
				continue
			}
			bound = true
			value := assign.Rhs[0]
			if len(assign.Rhs) == len(assign.Lhs) {
				value = assign.Rhs[index]
			}
			call, ok := ast.Unparen(value).(*ast.CallExpr)
			fn := (*types.Func)(nil)
			if ok {
				fn = calledFunc(k.info, call)
			}
			if fn == nil || fn.Pkg() == nil || strings.Contains(strings.SplitN(fn.Pkg().Path(), "/", 2)[0], ".") {
				standard = false
				continue
			}
			for _, argument := range call.Args {
				if t := k.info.TypeOf(argument); t == nil {
					standard = false
				} else if _, isFunc := t.Underlying().(*types.Signature); isFunc {
					standard = false
				}
			}
		}
		return true
	})
	return bound && standard
}

// aliases reads the classes of locals the body's own assignments alias (a local assigned another,
// its address, a field, an element or its pointee), and, by the representative of each class
// (find), a local of it that a return statement of the body's own names: one whose type can hold
// a refusal, where the class has one. A local a call takes, but a conversion, is no local the
// return names, since the call answers a value of its own (`return rows.failed()` beside a
// `defer rows.Close()`).
func (k *keepReader) aliases() (map[*types.Var]*types.Var, map[*types.Var]*types.Var) {
	classes := map[*types.Var]*types.Var{}
	union := func(x, y *types.Var) {
		if x == nil || y == nil || packageLevel(x) || packageLevel(y) {
			return
		}
		if x, y = find(classes, x), find(classes, y); x != y {
			classes[x] = y
		}
	}
	returnedBy := map[*types.Var]bool{}
	ast.Inspect(k.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.AssignStmt:
			if len(x.Lhs) == len(x.Rhs) {
				for index, target := range x.Lhs {
					union(k.variable(target), k.variable(rootOf(x.Rhs[index])))
				}
			}
		case *ast.ValueSpec:
			if len(x.Names) == len(x.Values) {
				for index, name := range x.Names {
					union(k.variable(name), k.variable(rootOf(x.Values[index])))
				}
			}
		case *ast.ReturnStmt:
			for _, result := range x.Results {
				ast.Inspect(result, func(inner ast.Node) bool {
					switch x := inner.(type) {
					case *ast.FuncLit:
						return false
					case *ast.CallExpr:
						if !k.info.Types[x.Fun].IsType() {
							return false
						}
					}
					if ident, ok := inner.(*ast.Ident); ok {
						if variable := k.variable(ident); variable != nil && !packageLevel(variable) {
							returnedBy[variable] = true
						}
					}
					return true
				})
			}
		}
		return true
	})
	returned := map[*types.Var]*types.Var{}
	for variable := range returnedBy {
		root := find(classes, variable)
		if held := returned[root]; held == nil || reaches(variable.Type()) {
			returned[root] = variable
		}
	}
	return classes, returned
}

// find is the representative of variable's class in classes.
func find(classes map[*types.Var]*types.Var, variable *types.Var) *types.Var {
	for {
		parent, ok := classes[variable]
		if !ok || parent == variable {
			return variable
		}
		variable = parent
	}
}

// derives is each call of the body's own that derives a context with a cause or a value, where the
// body's function returns a context.Context.
func (k *keepReader) derives() []*ast.CallExpr {
	if k.sig == nil {
		return nil
	}
	returnsContext := false
	for each := range k.sig.Results().Variables() {
		if namedName(each.Type()) == "context.Context" {
			returnsContext = true
		}
	}
	if !returnsContext {
		return nil
	}
	var derived []*ast.CallExpr
	for _, c := range k.calls {
		for _, name := range []string{"WithValue", "WithCancelCause", "WithTimeoutCause", "WithDeadlineCause"} {
			if isFunc(calledFunc(k.info, c), "context", name) {
				derived = append(derived, c)
			}
		}
	}
	return derived
}
