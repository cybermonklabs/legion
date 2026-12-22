package program

import (
	"go/ast"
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
	return inFuncLit(k.body, at)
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

// wrapsAlone reports whether p, a call of fmt.Errorf, has a format wrapOperands reads with one %w
// verb, and that verb's operand is argument.
func (k *keepReader) wrapsAlone(p *ast.CallExpr, argument ast.Expr) bool {
	wraps, ok := wrapOperands(k.info, p)
	return ok && len(wraps) == 1 && wraps[0]+1 < len(p.Args) && p.Args[wraps[0]+1] == argument
}

// logCall reports whether c calls a function or method of log/slog or log.
func (k *keepReader) logCall(c *ast.CallExpr) bool {
	fn := calledFunc(k.info, c)
	return fn != nil && fn.Pkg() != nil && (fn.Pkg().Path() == "log/slog" || fn.Pkg().Path() == "log")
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
