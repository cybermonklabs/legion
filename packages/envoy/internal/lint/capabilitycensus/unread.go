package capabilitycensus

import (
	"cmp"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// No silent skip. Each call a walk enters that the census cannot follow reports (unread:) at its
// place, on every walk the census runs, the pin walks beneath its stops among them:
//
//   - a call of a function of the module, or of a method of an interface the module declares, or
//     one that passes a function of the module, where no call the summary keeps matches its place:
//     a summary keeps every call that can run something the census reads (program.Function.Calls),
//     so a call of a function it keeps that no site matches is one the census misreads;
//   - a call of a method of an interface of the module whose implementations the program cannot
//     list, but for an interface no value of which the program makes, which only main wires in;
//   - a call of a method of a type parameter, which each instantiation runs on its own type
//     argument (package api's syntax alone keeps the type parameter);
//   - a call through a func value the census cannot follow. The write's own walk (a route's
//     handler's, routeLayers', a layer row's wrap's) follows a func value by the census's closed
//     rules (funcsOf), since an over-count there errs on the safe side, and reports one they cannot
//     follow or that names no function; a judge's walk and a stop's pin walk follow only a function
//     literal they can name there, and report every other. A call through the enclosing function's
//     own func parameter, or one a literal captures, is an edge to the functions the argument at
//     that index passes at each call the current walk came through, never at another walk's, and
//     reports where that argument names no function, a local variable among them. A variable or
//     a field, or an element of one, that a parameter of another function stored is followed, on
//     every walk, to what each call of that function passes there (a parameter passed on followed
//     the same way) and to each function another store of it names, by name, and reports where
//     one such argument is a value the census cannot follow. A judge's walk reaches nothing
//     through a function a call is passed alone (no argument edge), and through an
//     errgroup.Group's Go only where the group's Wait result is carried.
//
// A func value that names a function the census holds none of (program.ReadInert) calls nothing
// the census reads. One a call outside the module gives (a context's cancel function), directly,
// through a func value or stored, runs that code, and of the module what the code can run through
// the call's arguments: each function an argument of a func type can be, and the methods of each
// type of the production closure that implements an argument's interface, or of an argument's
// named type of the module, each followed by its name on every walk; an argument the census cannot
// follow, or whose implementations it cannot list, reports, named. An interface's method value
// runs the method of each such type that implements it, so one whose module implementations the
// summary keeps none of calls nothing. A call through a value of the type of the declared body
// reads (stepBodyTargetRead) reaches every read a readsBodyTargets option of declareCapabilityJudge
// gives, as a declared judge is reached; judgeStep's call of its judge parameter, routeLayerTable's
// settled calls, a call of a next-layer parameter and an at-call report nothing. A func-typed
// variable or field that no non-test file stores is a test seam, which calls nothing where
// Census.Seams names it, and a func-typed field of Deps that only the copy from DepsInput stores
// calls nothing where Census.DepsFields names it. A module error type's own Is or As method whose
// form the census cannot read (program.Matches) reports too: errors.Is and errors.As could find a
// refusal a writer maps through it unseen.

const (
	unreadAdvice = "call the function itself, or store only functions the program names where it calls through"
	paramAdvice  = "pass the function itself, or a variable or a field whose every store names one"
)

// because is reasons, each why a func value is one the census cannot follow (funcs.reasons), as
// a report gives them; "" for none.
func because(reasons []string) string {
	if len(reasons) == 0 {
		return ""
	}
	return " (" + strings.Join(reasons, "; ") + ")"
}

// shape is what the census reads of one call that decides how a walk follows it.
type shape struct {
	// through marks a call through a func value: fns are the functions it names, params the
	// parameters it is, of the enclosing function or of the function that declares a capture,
	// stored what each call of a function passes the parameter that function wrote into a variable
	// or a field the value reads, and unkept each function it can be that the census holds none of
	// (funcs.unkept), which the walk of the capability route's writes judges.
	through bool
	fns     []*node
	params  []paramKey
	stored  []*node
	unkept  []string
	// settled marks a call routeLayerTable or a next-layer parameter settles (readLayers), an
	// at-call, and judgeStep's call of its judge parameter; bodyReads a call through a value of
	// the declared body reads' type; quiet a call of a test seam or a Deps field, which calls
	// nothing.
	settled, bodyReads, quiet bool
	// faults are what the call reports on every walk that enters it, strict what it reports
	// besides on a judge's walk and a pin walk.
	faults []callFault
	strict string
	// group marks an errgroup.Group's Go, whose functions a judge's walk enters only where the
	// group's Wait result is carried.
	group, carried bool
}

// callFault is what a call reports on a walk that enters it: fault, what the walk meets there, and
// advice, what to change.
type callFault struct {
	fault, advice string
}

// message is f as a finding words it, its fault and then its advice after ": ".
func (f callFault) message() string {
	return f.fault + ": " + f.advice
}

// unreading is the run's reading of the calls a walk cannot follow: the table's Deps fields, each
// call's shape, read once, the findings the walks made, the calls through a parameter whose
// report waits for the run's end (unresolved), the Deps fields a call met, and the declared body
// reads with the types of the declared judges and body reads. The test seams are the reader's
// (reader.seams), since a stored value that copies one is read there (storedFuncs).
type unreading struct {
	depsFields map[string]string
	shapes     map[*call]*shape
	findings   map[finding]bool
	unresolved []unresolved
	met        map[string]bool
	bodyReads  []*node
	judgeType  types.Type
	readType   types.Type
}

func (r *run) readUnread(table Census) {
	reads := r.c.bodyReads()
	r.unread = &unreading{
		depsFields: table.DepsFields, shapes: map[*call]*shape{}, findings: map[finding]bool{}, met: map[string]bool{},
		bodyReads: reads, judgeType: r.c.apiType(judgeFuncType), readType: r.c.apiType(bodyReadType),
	}
}

// unreadAt reports message at c, a call of n's, once.
func (r *run) unreadAt(n *node, c *call, message string) {
	found := finding{check: checkUnread, subject: n.function(), message: message}
	switch {
	case n.api && c.expr != nil:
		found.at = c.expr.Pos()
	case n.fn != nil && c.site != nil:
		found.site = n.fn.Package.Site(c.site.Call.At)
	}
	r.unread.findings[found] = true
}

// shapeOf is c's shape, a call of n's, read once.
func (r *run) shapeOf(n *node, c *call) *shape {
	if s, ok := r.unread.shapes[c]; ok {
		return s
	}
	s := &shape{}
	r.unread.shapes[c] = s
	if _, settled := r.c.layerTable.calls[c]; settled || c.atCall {
		s.settled = true
		return s
	}
	if f := r.c.unmatched(n, c); f.fault != "" {
		s.faults = append(s.faults, f)
	}
	for _, f := range []callFault{r.c.unlisted(c), r.c.typeParamCall(n, c)} {
		if f.fault != "" {
			s.faults = append(s.faults, f)
		}
	}
	if c.site != nil && c.site.Callee.Path == errgroupPath && c.site.Callee.Name[strings.LastIndex(c.site.Callee.Name, ".")+1:] == "Go" {
		s.group, s.carried = true, r.c.waitCarried(n, c)
	}
	if r.c.methodCall(c) {
		return s
	}
	if r.c.layerCall(c) {
		s.settled = true
		return s
	}
	through, ok := r.c.throughValue(n, c)
	if !ok {
		return s
	}
	s.through = true
	expression := callText(n, c)
	if n.api && c.expr != nil {
		value := r.c.pass.TypesInfo.TypeOf(c.expr.Fun)
		switch {
		case value == nil:
		case n.name == judgeStepName && paramsOnly(through) && (r.unread.judgeType == nil || types.Identical(value, r.unread.judgeType)):
			s.settled = true
			return s
		case r.unread.readType != nil && types.Identical(value, r.unread.readType):
			s.bodyReads = true
			return s
		}
	}
	rest, handled := r.tableStores(through, expression, s)
	if handled && len(rest.of) == 0 {
		s.quiet = true
		return s
	}
	got := r.c.funcsOf(n, rest, false, true, map[any]bool{})
	s.fns = got.fns
	for _, param := range got.params {
		if !r.c.layerParam(paramKey{n, param}, map[paramKey]bool{}) {
			s.params = append(s.params, paramKey{n, param})
		}
	}
	for _, key := range got.captured {
		if !r.c.layerParam(key, map[paramKey]bool{}) {
			s.params = append(s.params, key)
		}
	}
	inert := got.inert
	s.stored = slices.Clone(got.free)
	s.unkept = slices.Clone(got.unkept)
	for _, key := range got.held {
		wide := r.c.paramFuncs(key.fn, key.param, map[any]bool{})
		for _, fn := range wide.fns {
			if !slices.Contains(s.stored, fn) {
				s.stored = append(s.stored, fn)
			}
		}
		inert = inert || wide.inert
		for _, name := range wide.unkept {
			if !slices.Contains(s.unkept, name) {
				s.unkept = append(s.unkept, name)
			}
		}
		if wide.unread || len(wide.seams) > 0 {
			s.faults = append(s.faults, callFault{"it calls " + expression + ", which " + key.fn.function() + " stores from its parameter " + paramName(key) +
				", and a call of " + key.fn.function() + " passes there a value the census cannot follow", paramAdvice})
		}
	}
	for _, name := range got.seams {
		// Only an unstored input uses main's pinned dependency contract; module stores stay followed.
		if field, input := strings.CutPrefix(name, "api.DepsInput."); input {
			canonical := "api." + depsType + "." + field
			if _, named := r.unread.depsFields[canonical]; named {
				r.unread.met[canonical] = true
				continue
			}
			s.faults = append(s.faults, callFault{"it calls " + expression + ", " + canonical + ", a func-typed field main wires in through DepsInput, which " +
				"Census.DepsFields does not name", "name it there with what the write does with its error and its results, checked against main's implementation"})
			continue
		}
		s.faults = append(s.faults, callFault{"it calls " + expression + ", " + name + ", a func-typed variable or field that no non-test file of its package " +
			"stores, which Census.Seams does not name a test seam, nor Census.DepsFields a field main wires in", "name it in one with its reason, or store the " +
			"functions it calls"})
	}
	if len(got.params)+len(got.captured) > 0 && len(s.params) == 0 && len(got.fns) == 0 && len(got.held) == 0 && !got.unread {
		s.settled = true
		return s
	}
	switch {
	case got.unread:
		s.faults = append(s.faults, callFault{"it calls " + expression + ", a func value the census cannot follow" + because(got.reasons) + ", so a rule or a " +
			"write beneath it is unread", unreadAdvice})
	case len(got.fns) == 0 && len(s.params) == 0 && len(got.held) == 0 && !inert && len(got.seams) == 0:
		s.faults = append(s.faults, callFault{"it calls " + expression + ", a func value that names no function, so a rule or a write beneath it is unread", unreadAdvice})
	case slices.ContainsFunc(got.fns, func(fn *node) bool { return !fn.literal() && !slices.Contains(got.free, fn) }):
		s.strict = "it calls " + expression + ", a func value that is no function literal, which a judge's walk and a stop's pin walk follow only where " +
			"they can name the literal it runs: call the function by its name"
	}
	return s
}

// tableStores reads each part of through, the value a call of expression runs, that the census
// settles by its table without following it: a func-typed field of Deps, whose stores the program
// cannot read, of which one the census table names calls nothing and one it does not name reports
// (s.faults). It answers the rest of through, and whether through held any such part. A test seam
// is read where its value is (storedFuncs), so one a variable or a field copies is read too.
func (r *run) tableStores(through value, expression string, s *shape) (value, bool) {
	rest := value{kind: program.ReadEither}
	stored := false
	for _, each := range through.of {
		if each.kind != program.ReadStored || !strings.HasPrefix(each.name, apiPath+"."+depsType+".") {
			rest.of = append(rest.of, each)
			continue
		}
		stored = true
		name := r.c.storedName(each.name)
		if _, named := r.unread.depsFields[name]; named {
			r.unread.met[name] = true
			continue
		}
		s.faults = append(s.faults, callFault{"it calls " + expression + ", a func-typed field of Deps that main wires in through DepsInput, which " +
			"Census.DepsFields does not name", "name it there with what the write does with its error and its results, checked against main's implementation"})
	}
	return rest, stored
}

// storedName is key, a variable's or a field's (program.Keyer), as the census names it:
// "<package name>.<name>", or "<package name>.<type>.<field>".
func (r *reader) storedName(key string) string {
	if name, ok := r.storedNames[key]; ok {
		return name
	}
	name := key
	for _, pkg := range r.prog.Packages {
		if rest, ok := strings.CutPrefix(key, pkg.Path+"."); ok && !strings.Contains(rest, "/") {
			name = pkg.Name + "." + rest
		}
	}
	r.storedNames[key] = name
	return name
}

// callText is c, a call of n's, as its source writes its function.
func callText(n *node, c *call) string {
	switch {
	case c.expr != nil:
		return types.ExprString(c.expr.Fun)
	case c.site != nil && c.site.Call.Expr != "":
		return c.site.Call.Expr
	case c.site != nil:
		return c.site.Name
	}
	return "a call of " + n.name
}

// unmatched is the report of c, a call of n's syntax in package api, where no call the summary
// keeps matches it though it names a function of the module the summary keeps, a method of an
// interface of the module, or passes a function the summary keeps; none for any other call.
func (r *reader) unmatched(n *node, c *call) callFault {
	if !n.api || c.expr == nil || c.site != nil || r.typeParamCall(n, c).fault != "" {
		return callFault{}
	}
	kept := func(fn *node) bool { return fn != nil && fn.fn != nil && r.live(fn.fn) }
	names := false
	if c.called != nil && !program.Rendering(c.called) && report.InModule(c.called.Pkg().Path()) {
		recv := c.called.Signature().Recv()
		names = kept(r.nodeOf(c.called)) || recv != nil && types.IsInterface(recv.Type())
	}
	passes := slices.ContainsFunc(c.expr.Args, func(argument ast.Expr) bool { return kept(r.functionValue(argument)) })
	if !names && !passes {
		return callFault{}
	}
	return callFault{"it calls " + types.ExprString(c.expr.Fun) + ", which no call the program summary keeps at its place matches, so the walk cannot tell " +
		"what it runs", "call the function or the method by its name"}
}

// live reports whether a call of fn can run something the census reads, so that the summary keeps
// each call of it: fn holds a call or an effect (program.Holds), or a literal it holds does.
func (r *reader) live(fn *program.Func) bool {
	return program.Holds(fn.Function) || slices.ContainsFunc(r.held[fn], r.live)
}

// typeParamCall is the report of c, a call of n's syntax in package api, where it calls a method of
// a type parameter: each instantiation runs its own type argument's method, which the generic body
// names no function of; none for any other call.
func (r *reader) typeParamCall(n *node, c *call) callFault {
	if !n.api || c.expr == nil || c.called != nil && program.Rendering(c.called) {
		return callFault{}
	}
	selector, ok := ast.Unparen(c.expr.Fun).(*ast.SelectorExpr)
	if !ok {
		return callFault{}
	}
	receiver := r.pass.TypesInfo.TypeOf(selector.X)
	if pointer, ok := receiver.(*types.Pointer); ok {
		receiver = pointer.Elem()
	}
	if _, ok := receiver.(*types.TypeParam); !ok {
		return callFault{}
	}
	if method, ok := r.pass.TypesInfo.Uses[selector.Sel].(*types.Func); ok && program.Rendering(method) {
		return callFault{}
	}
	return callFault{"it calls " + types.ExprString(c.expr.Fun) + ", a method of its type parameter, which each instantiation runs on its own type argument " +
		"and the generic body names no function of, so the walk cannot tell what it runs", "take the function as a parameter, or call it by its name"}
}

// unlisted is the report of c where it calls a method of an interface of the module whose
// implementations the program cannot list, and the program makes a value of the interface, or of
// a module interface it takes values of (program.Conversion's Via), of a type that is neither a
// named type of the module nor one outside it (a type assertion of any among them); none for any
// other call. The summary keeps the method of each named type of the module that can run
// something a rule reads (CallSite.Named), so where it keeps none, theirs run nothing the census
// reads. An interface only main wires in has no conversion in the program, and one whose values
// are all outside types (a pgx.Tx as a queryer) runs code outside the module. A method of an
// unexported name (its Id qualified by its package) only types of the interface's own package
// implement, which are named types of the module. An interface Census.Implementers names runs the
// types it lists, which the summary keeps as it keeps any other, so it is read where the program
// holds each of them; the pass of cmd/dispatch checks the list (servedImplementers).
func (r *reader) unlisted(c *call) callFault {
	if c.site == nil || c.site.Call.Names.Interface == 0 || len(c.site.Named) > 0 {
		return callFault{}
	}
	held := c.site.Func.Package.Interfaces[c.site.Call.Names.Interface-1]
	if held.Name == "" || !report.InModule(c.site.Callee.Path) || unexportedMethod(held, c.site.Call.Names.Method) {
		return callFault{}
	}
	if !r.unknownValues(held.Key) {
		return callFault{}
	}
	if listed, named := r.implementers[held.Name]; named {
		r.implementersMet[held.Name] = true
		missing := slices.DeleteFunc(slices.Clone(listed), r.holdsType)
		if len(missing) == 0 {
			return callFault{}
		}
		return callFault{"it calls " + c.site.Name + ", whose implementers in Census.Implementers include " + strings.Join(missing, ", ") + ", which package " +
			"api's program does not hold, so the walk cannot follow them", "call a function the program holds, or make package api's program hold the type"}
	}
	return callFault{"it calls " + c.site.Name + ", a method of an interface of the module whose implementations the program cannot list, so the walk cannot " +
		"tell what it runs", "call a function the program holds, make the value a type of the module that implements it, or name the interface in " +
		"Census.Implementers with the types whose method runs something a rule reads"}
}

// unknownValues reports whether the program makes a value of the interface key, or of a module
// interface whose values it takes (program.Conversion's Via), of a type that is neither a named
// type of the module nor one outside it (a type assertion of any among them).
func (r *reader) unknownValues(key string) bool {
	if r.interfaces == nil {
		r.interfaces = newInterfaceValues(r.prog.Packages)
	}
	visited := map[string]bool{}
	var unknown func(key string) bool
	unknown = func(key string) bool {
		if visited[key] {
			return false
		}
		visited[key] = true
		return slices.ContainsFunc(r.interfaces.conversions[key], func(each conversion) bool {
			return each.via && unknown(each.from) || each.outside && !outsideNamed(each)
		})
	}
	return unknown(key)
}

// unlistedValues is why the census cannot list what can be a value of key, a named interface of
// the module (name, "<package name>.<type>"), as unlisted reads a call of its method: the program
// makes a value of it of a type it cannot name (unknownValues), and Census.Implementers names none
// of it, or lists a type package api's program does not hold; "" for any other interface.
func (r *reader) unlistedValues(key, name string) string {
	path, _, _ := strings.Cut(key, "[")
	if name == "" || !report.InModule(path[:max(0, strings.LastIndex(path, "."))]) || !r.unknownValues(key) {
		return ""
	}
	if listed, named := r.implementers[name]; named {
		r.implementersMet[name] = true
		if missing := slices.DeleteFunc(slices.Clone(listed), r.holdsType); len(missing) > 0 {
			return name + ", whose implementers in Census.Implementers include " + strings.Join(missing, ", ") + ", which package api's program does not hold"
		}
		return ""
	}
	return name + ", an interface of the module whose implementations the program cannot list"
}

// unexportedMethod reports whether held's method at index has an unexported name (its Id qualified
// by its package), which only types of the interface's own package implement.
func unexportedMethod(held program.Interface, index int) bool {
	return strings.Contains(held.Methods[index].ID, ".")
}

// outsideNamed reports whether each converts a named type outside the module, which runs code
// outside the module: neither a type of the module, nor one the conversion cannot name (an
// interface literal, any, a type parameter).
func outsideNamed(each conversion) bool {
	from := strings.TrimLeft(each.from, "*")
	return strings.Contains(from, ".") && !strings.HasPrefix(from, "interface{") && !strings.HasPrefix(from, report.ModulePath)
}

// holdsType reports whether the program holds name, "<package name>.<type>", among the types the
// summary keeps a method of (program.Package's Types).
func (r *reader) holdsType(name string) bool {
	for _, pkg := range r.prog.Packages {
		for _, each := range pkg.Types {
			if pkg.Name+"."+each.Name == name {
				return true
			}
		}
	}
	return false
}

// waitCarried reports whether n, whose call c runs an errgroup.Group's Go, carries the result of
// that group's Wait: returns it, or binds it to a local the next statement tests for nil and
// returns, or tests it in an if's init so; a function read from its summary carries none the
// census can tell.
func (r *reader) waitCarried(n *node, c *call) bool {
	if !n.api || c.expr == nil {
		return false
	}
	selector, ok := ast.Unparen(c.expr.Fun).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	group := r.objectVar(selector.X)
	if group == nil {
		return false
	}
	wait := func(expression ast.Expr) bool {
		call, ok := ast.Unparen(expression).(*ast.CallExpr)
		if !ok {
			return false
		}
		fn := r.calledFunc(call)
		held, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
		return ok && fn != nil && fn.Name() == "Wait" && fn.Pkg().Path() == errgroupPath && r.objectVar(held.X) == group
	}
	bound := func(statement ast.Stmt) *types.Var {
		assign, ok := statement.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 || !wait(assign.Rhs[0]) {
			return nil
		}
		ident, _ := assign.Lhs[0].(*ast.Ident)
		if ident == nil {
			return nil
		}
		variable, _ := r.pass.TypesInfo.ObjectOf(ident).(*types.Var)
		return variable
	}
	returned := func(branch *ast.IfStmt, variable *types.Var) bool {
		test, ok := ast.Unparen(branch.Cond).(*ast.BinaryExpr)
		if !ok || test.Op != token.NEQ || r.objectVar(test.X) != variable || !r.pass.TypesInfo.Types[test.Y].IsNil() {
			return false
		}
		if len(branch.Body.List) == 0 {
			return false
		}
		ret, ok := branch.Body.List[len(branch.Body.List)-1].(*ast.ReturnStmt)
		return ok && len(ret.Results) > 0 && r.objectVar(ret.Results[len(ret.Results)-1]) == variable
	}
	carried := false
	ast.Inspect(n.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			carried = carried || len(x.Results) > 0 && wait(x.Results[len(x.Results)-1])
		case *ast.IfStmt:
			if variable := bound(x.Init); x.Init != nil && variable != nil && returned(x, variable) {
				carried = true
			}
		case *ast.BlockStmt:
			for index, statement := range x.List[:max(len(x.List)-1, 0)] {
				next, ok := x.List[index+1].(*ast.IfStmt)
				if variable := bound(statement); ok && next.Init == nil && variable != nil && returned(next, variable) {
					carried = true
				}
			}
		}
		return !carried
	})
	return carried
}

// matcher is what an error type's own Is or As method makes errors.Is or errors.As find a value of
// its type as (program.Matches): of is the type, matches each package-level error or type, and read
// whether the census reads its form.
type matcher struct {
	of      string
	matches []tested
	read    bool
}

// readMatchers reads each error type's own Is and As method: package api's from its syntax, any
// other's from its summary.
func (r *reader) readMatchers() {
	r.matchers = map[*node]*matcher{}
	for _, n := range r.all {
		switch {
		case n.api && n.object != nil && program.MatchMethod(n.object):
			sentinels, asserted, read := program.Matches(r.pass.TypesInfo, n.object, n.body)
			m := &matcher{of: namedKey(n.object.Signature().Recv().Type()), read: read}
			for _, name := range sentinels {
				m.matches = append(m.matches, tested{name: name})
			}
			for _, name := range asserted {
				m.matches = append(m.matches, tested{name: name, isType: true})
			}
			r.matchers[n] = m
		case !n.api && n.fn != nil:
			var m *matcher
			for _, site := range n.fn.Function.Census {
				if site.Kind != program.MatchesVar && site.Kind != program.MatchesType && site.Kind != program.MatchesUnread {
					continue
				}
				if m == nil {
					m = &matcher{of: n.fn.Package.Path + "." + strings.TrimPrefix(n.fn.Function.Receiver, "*"), read: true}
					r.matchers[n] = m
				}
				name := n.fn.Package.Strings[site.Name]
				switch site.Kind {
				case program.MatchesVar:
					m.matches = append(m.matches, tested{name: name})
				case program.MatchesType:
					m.matches = append(m.matches, tested{name: name, isType: true})
				default:
					m.read = false
				}
			}
		}
	}
}

// mapMatches maps each type an Is or an As makes match a mapped error as that error, as an Unwrap
// that returns a refusal maps its type (readRefusals), and reports whether a type took a code.
func (r *reader) mapMatches() bool {
	changed := false
	for _, n := range slices.SortedFunc(maps.Keys(r.matchers), func(x, y *node) int { return strings.Compare(x.name, y.name) }) {
		m := r.matchers[n]
		for _, each := range m.matches {
			codes := r.refusalVars[each.name]
			switch {
			case each.isType:
				codes = r.mappedTypes[each.name]
			case each.name == notFoundName:
				codes = r.notFound
			}
			for _, held := range codes {
				if !slices.Contains(r.mappedTypes[m.of], held) {
					r.mappedTypes[m.of] = append(r.mappedTypes[m.of], held)
					changed = true
				}
			}
		}
	}
	return changed
}

// unreadFaults is each report the walks made of a call they cannot follow, a call through a
// parameter whose function its walk never ran (unresolved) among them, each Is or As method of the
// production closure whose form the census cannot read, each entry of Census.Seams no call met,
// that a non-test file stores, or that a function the program calls sets (a setter a non-test
// caller runs), each entry of Census.DepsFields no call met, each Deps field the table names
// that a file of package api stores but as the copy from DepsInput, each entry of
// Census.Implementers that names no interface a call the walks met cannot list, and each function
// an entry of Census.Callbacks names that the program does not hold.
func (r *run) unreadFaults() []finding {
	for _, each := range r.unread.unresolved {
		if len(each.w.arguments().incoming[each.key.fn]) > 0 {
			continue
		}
		if each.passed != nil {
			r.unreadAt(each.n, each.c, "it calls its parameter "+paramName(*each.passed)+", which "+each.key.fn.function()+" passes on from its parameter "+
				paramName(each.key)+", and a call of "+each.key.fn.function()+" passes there a value the census cannot follow: "+paramAdvice)
			continue
		}
		r.unreadAt(each.n, each.c, "it calls its parameter "+paramName(each.key)+", which a call of "+each.key.fn.function()+
			" passes a value the census cannot follow: "+paramAdvice)
	}
	faults := slices.SortedFunc(maps.Keys(r.unread.findings), func(x, y finding) int {
		return cmp.Or(cmp.Compare(x.at, y.at), strings.Compare(x.site.Path, y.site.Path), cmp.Compare(x.site.Line, y.site.Line),
			cmp.Compare(x.site.Column, y.site.Column), strings.Compare(x.message, y.message))
	})
	for _, n := range slices.SortedFunc(maps.Keys(r.c.matchers), func(x, y *node) int { return strings.Compare(x.name, y.name) }) {
		if !r.c.matchers[n].read && r.c.inProduction(n) {
			faults = append(faults, r.c.findingAt(n, checkUnread, "it decides which errors a value of its type matches in a form the census cannot read, so errors.Is or "+
				"errors.As can find a refusal a writer maps through it unseen: compare its target only with package-level errors (target == ErrX), or assert it "+
				"only to a pointer to a type"))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(r.c.seams)) {
		for _, setter := range slices.SortedFunc(maps.Keys(r.c.seamSetters[name]), func(x, y *node) int { return strings.Compare(x.name, y.name) }) {
			faults = append(faults, r.c.staleAt(name, checkUnread, "Census.Seams names it a test seam, and "+setter.function()+", which a function of the "+
				"program calls, sets it: only test code may set a seam, so call the setter from tests alone, or take the entry off and follow what is stored"))
		}
		switch {
		case r.c.seamStored[name]:
			faults = append(faults, r.c.staleAt(name, checkUnread, "Census.Seams names it a test seam, and a non-test file stores it: only test code may "+
				"set a seam, so take the entry off and follow what is stored"))
		case !r.c.seamsMet[name]:
			faults = append(faults, r.c.staleAt(name, checkUnread, "Census.Seams names it a test seam, and no call a walk enters runs through it as a variable or a "+
				"field that only test code sets: take the entry off, or point it at the seam"))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(r.c.batchCallbacks)) {
		if !r.c.batchMet[name] {
			faults = append(faults, r.c.staleAt(name, checkUnread, "Census.BatchCallbacks names it, and no call of the program runs through it as a "+
				"variable or a field: take the entry off, or point it at the field that holds a batch's statement callbacks"))
		}
	}
	depsPrefix := r.c.pass.Pkg.Name() + "." + depsType + "."
	for _, name := range slices.Sorted(maps.Keys(r.unread.depsFields)) {
		field, deps := strings.CutPrefix(name, depsPrefix)
		switch {
		case !r.unread.met[name] && !r.c.mainMet[name]:
			faults = append(faults, r.c.staleAt(name, checkUnread, "Census.DepsFields names it, and no call a walk enters runs through it as a func-typed field "+
				"main wires in: take the entry off, or point it at the field"))
		case deps:
			if at := r.c.depsStore(field); at.IsValid() {
				faults = append(faults, finding{at: at, check: checkUnread, subject: name, message: "Census.DepsFields names it a field only the copy from DepsInput " +
					"stores, and this stores it otherwise: copy it from DepsInput alone, or follow what is stored here"})
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(r.c.implementers)) {
		if !r.c.implementersMet[name] {
			faults = append(faults, r.c.staleAt(name, checkUnread, "Census.Implementers names it, and no call a walk enters runs a method of it whose "+
				"implementations the program cannot list: take the entry off, or point it at the interface"))
		}
	}
	for _, outside := range slices.Sorted(maps.Keys(r.c.callbacks)) {
		for _, name := range r.c.callbacks[outside].Runs {
			if len(r.c.named[name]) == 0 {
				faults = append(faults, r.c.staleAt(outside, checkUnread, "Census.Callbacks names "+name+" as run by a call of the parameter it hands "+
					"the callback, and the program holds no function of that name: name each function that call runs, by the census's name"))
			}
		}
	}
	return faults
}

// depsStore is where a file of package api stores Deps' field of name otherwise than as the copy
// of DepsInput's field of that name, in a keyed literal of Deps or an assignment; NoPos where it
// stores it only so.
func (c *checker) depsStore(name string) token.Pos {
	info := c.pass.TypesInfo
	copied := func(value ast.Expr) bool {
		selector, ok := ast.Unparen(value).(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != name {
			return false
		}
		selection, ok := info.Selections[selector]
		return ok && selection.Kind() == types.FieldVal && namedKey(selection.Recv()) == apiPath+".DepsInput"
	}
	field := func(expression ast.Expr) bool {
		variable, ok := info.ObjectOf(identOf(expression)).(*types.Var)
		return ok && variable.IsField() && variable.Name() == name && variable.Pkg() == c.pass.Pkg && c.depsFieldOf(variable)
	}
	at := token.NoPos
	for _, file := range c.files {
		ast.Inspect(file, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.KeyValueExpr:
				if field(x.Key) && !copied(x.Value) {
					at = x.Pos()
				}
			case *ast.AssignStmt:
				for index, target := range x.Lhs {
					if selector, ok := ast.Unparen(target).(*ast.SelectorExpr); ok && field(selector.Sel) && (len(x.Lhs) != len(x.Rhs) || !copied(x.Rhs[index])) {
						at = x.Pos()
					}
				}
			}
			return !at.IsValid()
		})
	}
	return at
}

// depsFieldOf reports whether field is a field of package api's Deps.
func (c *checker) depsFieldOf(field *types.Var) bool {
	name, ok := c.pass.Pkg.Scope().Lookup(depsType).(*types.TypeName)
	if !ok {
		return false
	}
	fields, ok := name.Type().Underlying().(*types.Struct)
	return ok && slices.Contains(slices.Collect(fields.Fields()), field)
}

// identOf is the identifier expression is, or the name a selector selects; nil for any other.
func identOf(expression ast.Expr) *ast.Ident {
	switch e := ast.Unparen(expression).(type) {
	case *ast.Ident:
		return e
	case *ast.SelectorExpr:
		return e.Sel
	}
	return nil
}

// methodCall reports whether c, a call of package api's syntax, calls a method selected off a
// value (an interface's among them), which its summary site, not a func value, says what it runs.
func (r *reader) methodCall(c *call) bool {
	if c.expr == nil {
		return false
	}
	selector, ok := ast.Unparen(c.expr.Fun).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	selection, ok := r.pass.TypesInfo.Selections[selector]
	return ok && selection.Kind() == types.MethodVal
}

// paramsOnly reports whether every value through reads is a parameter of its function.
func paramsOnly(through value) bool {
	return len(through.of) > 0 && !slices.ContainsFunc(through.of, func(each value) bool { return each.kind != program.ReadParam })
}

// layerParam reports whether key is a parameter of type http.HandlerFunc that each call of its
// function passes the next layer in, which every walk enters from the route table: a next-layer
// parameter routeLayerTable's rows settle (nextLayer), or one routeLayers passes, itself or
// through the caller's own such parameter. A call through one reports nothing and enters nothing.
func (r *reader) layerParam(key paramKey, seen map[paramKey]bool) bool {
	fn := key.fn
	if seen[key] || !fn.api || key.param < 0 || key.param >= len(fn.params) || !handlerFunc(fn.params[key.param].Type()) {
		return false
	}
	seen[key] = true
	if r.layerTable.owners[fn.params[key.param]] != nil && (r.nextLayer(fn.params[key.param]) || r.passesLayer(fn, fn.params[key.param])) {
		return true
	}
	callers := r.callersOf(fn)
	if len(callers) == 0 {
		return false
	}
	for _, each := range callers {
		if each.fn.name == routeLayersName {
			continue
		}
		got := r.funcsOf(each.fn, r.funcArgument(each.fn, each.call, key.param), false, false, map[any]bool{})
		if got.unread || len(got.fns) > 0 || len(got.params) == 0 {
			return false
		}
		for _, param := range got.params {
			if !r.layerParam(paramKey{each.fn, param}, seen) {
				return false
			}
		}
	}
	return true
}

// layerCall reports whether c calls a parameter of type http.HandlerFunc each call of its function
// passes the next layer in (passesLayer), whose call the layer rule judges (readNextLayers).
func (r *reader) layerCall(c *call) bool {
	if c.expr == nil {
		return false
	}
	ident, ok := ast.Unparen(c.expr.Fun).(*ast.Ident)
	if !ok {
		return false
	}
	param, _ := r.pass.TypesInfo.Uses[ident].(*types.Var)
	owner := r.layerTable.owners[param]
	return owner != nil && handlerFunc(param.Type()) && r.passesLayer(owner, param)
}
