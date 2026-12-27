package program

import (
	"fmt"
	"iter"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

type Program struct {
	Packages  []*Package
	Functions []*Func

	byRef           map[Ref]*Func
	byName          map[string][]*Func
	nodes           map[*Package][]*Func
	stored          map[string][]*Func
	types           []*concrete
	implementations map[string][]*Func
}

type Func struct {
	Package   *Package
	Function  *Function
	Name      string
	Declaring *Func
	Calls     []*CallSite
}

type CallSite struct {
	Func      *Func
	Call      *Call
	Callee    Ref
	Name      string
	Named     []*Func
	Stored    []*Func
	Passed    []*Func
	Handed    []*Func
	Arguments []Argument
	Field     string
	Into      []string
}

// Argument is the functions a call hands its callee at one place. Index is the place in the called
// signature, from which Receivers' offset gives the callee's parameter, or -1 for the receiver that
// a method expression's call gives, which is no parameter.
type Argument struct {
	Index int
	Funcs []*Func
}

func (c *CallSite) argument(index int, funcs []*Func) {
	at, found := slices.BinarySearchFunc(c.Arguments, index, func(argument Argument, index int) int { return argument.Index - index })
	if !found {
		c.Arguments = slices.Insert(c.Arguments, at, Argument{Index: index})
	}
	c.Arguments[at].Funcs = appendNew(c.Arguments[at].Funcs, funcs...)
}

func (c *CallSite) Site() report.Site { return c.Func.Package.Site(c.Call.At) }

// Receivers is one for an unbound method's leading receiver slot, zero for a bound or
// direct-normalized call, and -1 when a method's binding is unknown. Parameter counts come
// from function types, not AST arity.
func (c *CallSite) Receivers(target *Func) int {
	if target.Function.Receiver == "" {
		return 0
	}
	switch c.Call.Parameters {
	case target.Function.Parameters:
		return 0
	case target.Function.Parameters + 1:
		return 1
	}
	return -1
}

func (c *CallSite) Runs() iter.Seq[*Func] {
	return func(yield func(*Func) bool) {
		for _, lists := range [2][]*Func{c.Named, c.Stored} {
			for _, fn := range lists {
				if !yield(fn) {
					return
				}
			}
		}
	}
}

func (c *CallSite) Targets() iter.Seq[*Func] {
	return func(yield func(*Func) bool) {
		for _, lists := range [3][]*Func{c.Named, c.Stored, c.Passed} {
			for _, fn := range lists {
				if !yield(fn) {
					return
				}
			}
		}
	}
}

func (c *CallSite) Before() []*CallSite {
	var before []*CallSite
	after := c.Call.After
	for index := 0; index+1 < len(after); index += 2 {
		before = append(before, c.Func.Calls[after[index]:after[index+1]]...)
	}
	return before
}

func (p *Package) Site(at Pos) report.Site {
	if at.File < 0 || at.File >= len(p.Files) {
		return report.Site{}
	}
	return report.Site{Path: p.Files[at.File], Line: at.Line, Column: at.Column}
}

type concrete struct {
	pkg     *Package
	methods map[string]concreteMethod
}

type concreteMethod struct {
	sig string
	fn  int
}

func newProgram(packages []*Package) *Program {
	p := &Program{
		Packages:        packages,
		byRef:           map[Ref]*Func{},
		byName:          map[string][]*Func{},
		nodes:           map[*Package][]*Func{},
		stored:          map[string][]*Func{},
		implementations: map[string][]*Func{},
	}
	for _, pkg := range packages {
		nodes := make([]*Func, len(pkg.Functions))
		for index := range pkg.Functions {
			nodes[index] = &Func{Package: pkg, Function: &pkg.Functions[index]}
		}
		p.nodes[pkg] = nodes
		for index, fn := range nodes {
			fn.Name = p.name(fn, nodes)
			if declaring := fn.Function.Declaring; declaring > 0 && declaring <= len(nodes) {
				fn.Declaring = nodes[declaring-1]
			}
			if fn.Function.Name != "" {
				ref := Ref{Path: pkg.Path, Name: fn.Function.Name}
				if _, held := p.byRef[ref]; !held {
					p.byRef[ref] = fn
				}
			}
			p.byName[fn.Name] = append(p.byName[fn.Name], fn)
			p.Functions = append(p.Functions, nodes[index])
		}
		for _, t := range pkg.Types {
			c := &concrete{pkg: pkg, methods: make(map[string]concreteMethod, len(t.Methods))}
			for _, method := range t.Methods {
				c.methods[method.ID] = concreteMethod{sig: pkg.Strings[method.Sig], fn: method.Func}
			}
			p.types = append(p.types, c)
		}
	}
	for _, pkg := range packages {
		for _, store := range pkg.Stores {
			key := pkg.Strings[store.Var]
			for _, value := range store.Values {
				p.stored[key] = appendNew(p.stored[key], p.resolve(pkg, value)...)
			}
		}
	}
	for _, fn := range p.Functions {
		pkg := fn.Package
		fn.Calls = make([]*CallSite, len(fn.Function.Calls))
		for index := range fn.Function.Calls {
			c := &fn.Function.Calls[index]
			site := &CallSite{Func: fn, Call: c}
			site.Callee, site.Name = p.callee(pkg, c.Names)
			site.Named = p.resolve(pkg, c.Names)
			for _, passed := range c.Passed {
				site.Passed = appendNew(site.Passed, p.resolve(pkg, passed)...)
			}
			if c.Field > 0 {
				site.Field = pkg.Strings[c.Field-1]
			}
			fn.Calls[index] = site
		}
	}
	p.link()
	stores := 0
	for _, pkg := range packages {
		stores += len(pkg.Stores)
	}
	for passes := 0; p.storeResults(); passes++ {
		if passes > stores*len(p.Functions) {
			panic(fmt.Sprintf("program: the stored sets still grow after %d passes, more than %d stores of %d functions can", passes, stores, len(p.Functions)))
		}
		p.link()
	}
	p.fill()
	p.link()
	return p
}

func (p *Program) link() {
	for _, fn := range p.Functions {
		pkg := fn.Package
		for _, site := range fn.Calls {
			c := site.Call
			site.Stored, site.Handed, site.Arguments = nil, nil, nil
			if c.Var > 0 {
				site.Stored = p.stored[pkg.Strings[c.Var-1]]
			}
			for at, passed := range c.Passed {
				site.argument(c.PassedAt[at], p.resolve(pkg, passed))
			}
			for at, handed := range c.Handed {
				stored := p.stored[pkg.Strings[handed-1]]
				site.Handed = appendNew(site.Handed, stored...)
				site.argument(c.HandedAt[at], stored)
			}
		}
	}
}

func (p *Program) storeResults() bool {
	grew := false
	for _, pkg := range p.Packages {
		for _, store := range pkg.Stores {
			key := pkg.Strings[store.Var]
			for _, ref := range store.Calls {
				if site := p.site(pkg, ref); site != nil {
					held := len(p.stored[key])
					p.stored[key] = appendNew(p.stored[key], p.Returned(site)...)
					grew = grew || len(p.stored[key]) > held
					if !slices.Contains(site.Into, key) {
						site.Into = append(site.Into, key)
					}
				}
			}
		}
	}
	return grew
}

func (p *Program) fill() {
	callers := map[*Func][]*CallSite{}
	for _, fn := range p.Functions {
		for _, site := range fn.Calls {
			if site.Call.Names.Func == 0 {
				continue
			}
			for _, callee := range site.Named {
				callers[callee] = append(callers[callee], site)
			}
		}
	}
	for _, fn := range p.Functions {
		for _, fill := range fn.Function.Fills {
			key := fn.Package.Strings[fill.Var]
			p.stored[key] = appendNew(p.stored[key], p.handedTo(fn, fill.Param, callers, map[funcParam]bool{})...)
		}
	}
}

type funcParam struct {
	fn    *Func
	index int
}

func (p *Program) handedTo(fn *Func, index int, callers map[*Func][]*CallSite, seen map[funcParam]bool) []*Func {
	at := funcParam{fn: fn, index: index}
	if seen[at] {
		return nil
	}
	seen[at] = true
	var handed []*Func
	for _, site := range callers[fn] {
		handed = appendNew(handed, p.Argument(site, index)...)
		caller := site.Func
		for _, use := range caller.Function.Uses {
			for _, hand := range use.Hands {
				if hand.Arg == index && hand.Call < len(caller.Calls) && caller.Calls[hand.Call] == site {
					handed = appendNew(handed, p.handedTo(caller, use.Param, callers, seen)...)
				}
			}
		}
	}
	return handed
}

func (p *Program) site(pkg *Package, ref CallRef) *CallSite {
	if ref.Func < 1 || ref.Func > len(p.nodes[pkg]) {
		return nil
	}
	fn := p.nodes[pkg][ref.Func-1]
	if ref.Call < 0 || ref.Call >= len(fn.Calls) {
		return nil
	}
	return fn.Calls[ref.Call]
}

// Returned is each function the summary sees a call return: each function a return of a body the
// call runs gives as a value, what the call hands a parameter such a return gives (Argument), and
// what a call a return gives returns in turn, three calls deep.
func (p *Program) Returned(site *CallSite) []*Func {
	return p.returnedFrom(site, 3, true)
}

// ReturnedOwn is Returned without what the call hands a parameter: what the bodies it runs give of
// their own. A variable holds every function written into it on any path, so a reader that takes
// each function handed through a variable apart reads this, not what a parameter brings back.
func (p *Program) ReturnedOwn(site *CallSite) []*Func {
	return p.returnedFrom(site, 3, false)
}

func (p *Program) returnedFrom(site *CallSite, depth int, params bool) []*Func {
	var returned []*Func
	for body := range site.Runs() {
		for _, value := range body.Function.Returns {
			returned = appendNew(returned, p.resolve(body.Package, value)...)
		}
		if depth == 0 {
			continue
		}
		if params {
			first := site.Receivers(body)
			last := first
			if first < 0 {
				first, last = 0, 1
			}
			for offset := first; offset <= last; offset++ {
				for _, param := range body.Function.ReturnParams {
					returned = appendNew(returned, p.argumentFrom(site, param+offset, depth-1, params)...)
				}
			}
		}
		for _, index := range body.Function.ReturnCalls {
			if index < len(body.Calls) {
				returned = appendNew(returned, p.returnedFrom(body.Calls[index], depth-1, params)...)
			}
		}
	}
	return returned
}

// Argument is each function the call hands its argument at index: written in place or named,
// held in a variable or field, or returned by a call the argument is.
func (p *Program) Argument(site *CallSite, index int) []*Func {
	return p.argumentFrom(site, index, 3, true)
}

func (p *Program) argumentFrom(site *CallSite, index, depth int, params bool) []*Func {
	var handed []*Func
	for _, argument := range site.Arguments {
		if argument.Index == index {
			handed = appendNew(handed, argument.Funcs...)
		}
	}
	for _, returning := range site.Call.Returning {
		if returning.Arg == index && returning.Call < len(site.Func.Calls) {
			handed = appendNew(handed, p.returnedFrom(site.Func.Calls[returning.Call], depth, params)...)
		}
	}
	return handed
}

// At is the function Functions[index-1] of pkg, which a ParamRef, an Origin's In or a CallRef
// names; nil for 0 and for an index the package does not hold.
func (p *Program) At(pkg *Package, index int) *Func {
	if index < 1 || index > len(p.nodes[pkg]) {
		return nil
	}
	return p.nodes[pkg][index-1]
}

// Resolve is what value, a Value of pkg's summary, runs: the function it names, or the
// implementations of the interface method it names.
func (p *Program) Resolve(pkg *Package, value Value) []*Func {
	return p.resolve(pkg, value)
}

func (p *Program) name(fn *Func, nodes []*Func) string {
	pkg := fn.Package
	if fn.Function.Name != "" {
		return pkg.Name + "." + fn.Function.Name
	}
	where := "package " + pkg.Name
	if declaring := fn.Function.Declaring; declaring > 0 && declaring <= len(nodes) {
		where = pkg.Name + "." + nodes[declaring-1].Function.Name
	}
	site := pkg.Site(fn.Function.At)
	return fmt.Sprintf("the function literal at %s:%d in %s", site.Path, site.Line, where)
}

func (p *Program) Func(path, name string) *Func {
	return p.byRef[Ref{Path: path, Name: name}]
}

func (p *Program) Handler(declaration *routes.Declaration) *Func {
	return p.Method(declaration.Handler)
}

// Method is the method whose full name is full (types.Func.FullName: "(<path>.<type>).<name>",
// or "(*<path>.<type>).<name>" for a pointer receiver); nil for a name of another form and where
// the closure keeps no such method.
func (p *Program) Method(full string) *Func {
	recv, method, ok := strings.Cut(strings.TrimPrefix(full, "("), ").")
	if !ok || !strings.HasPrefix(full, "(") {
		return nil
	}
	recv = strings.TrimPrefix(recv, "*")
	dot := strings.LastIndex(recv, ".")
	return p.Func(recv[:max(dot, 0)], recv[dot+1:]+"."+method)
}

// Callee is the name of what value, a Value of pkg's summary, names, as CallSite.Name gives a
// call's; empty for a literal.
func (p *Program) Callee(pkg *Package, value Value) string {
	_, name := p.callee(pkg, value)
	return name
}

func (p *Program) Declaration(file, name string) (fn *Func, pkg *Package) {
	pkg = p.Package(PackageOf(file))
	if pkg == nil {
		return nil, nil
	}
	return p.Func(pkg.Path, name), pkg
}

func PackageOf(file string) string {
	if dir := path.Dir(file); dir != "." {
		return report.ModulePath + "/" + dir
	}
	return report.ModulePath
}

func Stale(fn *Func, pkg *Package) report.Site {
	if fn != nil {
		return fn.Package.Site(fn.Function.At)
	}
	return pkg.Site(pkg.Clause)
}

func (fn *Func) Declared() *Func {
	if fn.Function.Name != "" {
		return fn
	}
	return fn.Declaring
}

func (p *Program) Named(name string) []*Func {
	return p.byName[name]
}

func (p *Program) Package(path string) *Package {
	index, found := slices.BinarySearchFunc(p.Packages, path, func(pkg *Package, path string) int { return strings.Compare(pkg.Path, path) })
	if !found {
		return nil
	}
	return p.Packages[index]
}

// Fields is what the closure stores in the fields of the struct type typ ("<package path>.<type
// name>"), and in the fields of each unnamed struct type one of them has: each function
// assigned or keyed into a field, written in place or named, returned by a call stored there or
// handed to a parameter that fills it; and each call stored in a field of a function type (by an
// assignment of one value to each target or as a keyed element of a composite literal), whose
// arguments a rule can read too.
func (p *Program) Fields(typ string) (funcs []*Func, calls []*CallSite) {
	prefix := typ + "."
	var keys []string
	for key := range p.stored {
		if strings.HasPrefix(key, prefix) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	for _, key := range keys {
		funcs = appendNew(funcs, p.stored[key]...)
	}
	for _, pkg := range p.Packages {
		for _, store := range pkg.Stores {
			if !strings.HasPrefix(pkg.Strings[store.Var], prefix) {
				continue
			}
			for _, ref := range store.Calls {
				if site := p.site(pkg, ref); site != nil {
					calls = append(calls, site)
				}
			}
		}
	}
	return funcs, calls
}

func (p *Program) callee(pkg *Package, value Value) (Ref, string) {
	switch {
	case value.Func > 0 && value.Func <= len(pkg.Functions):
		fn := p.nodes[pkg][value.Func-1]
		if fn.Function.Name == "" {
			return Ref{}, ""
		}
		return Ref{Path: pkg.Path, Name: fn.Function.Name}, fn.Name
	case value.Func < 0 && -value.Func <= len(pkg.Refs):
		ref := pkg.Refs[-value.Func-1]
		name := ref.Path + "." + ref.Name
		if held := p.Package(ref.Path); held != nil {
			name = held.Name + "." + ref.Name
		}
		return ref, name
	case value.Interface > 0 && value.Interface <= len(pkg.Interfaces):
		iface := pkg.Interfaces[value.Interface-1]
		method := iface.Methods[value.Method].ID
		method = method[strings.LastIndex(method, ".")+1:]
		if iface.Name == "" {
			return Ref{Name: method}, method
		}
		typeName := iface.Name[strings.Index(iface.Name, ".")+1:]
		path, _, _ := strings.Cut(iface.Key, "[")
		path = strings.TrimSuffix(strings.TrimSuffix(path, typeName), ".")
		return Ref{Path: path, Name: typeName + "." + method}, iface.Name + "." + method
	}
	return Ref{}, ""
}

func sortPackages(packages []*Package) {
	slices.SortFunc(packages, func(a, b *Package) int { return strings.Compare(a.Path, b.Path) })
}

func (p *Program) resolve(pkg *Package, value Value) []*Func {
	switch {
	case value.Func != 0:
		if fn := p.function(pkg, value.Func); fn != nil {
			return []*Func{fn}
		}
	case value.Interface > 0 && value.Interface <= len(pkg.Interfaces):
		return p.implementing(pkg, pkg.Interfaces[value.Interface-1], value.Method)
	}
	return nil
}

func (p *Program) function(pkg *Package, index int) *Func {
	switch {
	case index > 0 && index <= len(pkg.Functions):
		return p.nodes[pkg][index-1]
	case index < 0 && -index <= len(pkg.Refs):
		return p.byRef[pkg.Refs[-index-1]]
	}
	return nil
}

func (p *Program) implementing(pkg *Package, iface Interface, index int) []*Func {
	if index < 0 || index >= len(iface.Methods) {
		return nil
	}
	id := iface.Methods[index].ID
	key := iface.Key + "\x00" + id
	if found, ok := p.implementations[key]; ok {
		return found
	}
	var found []*Func
	for _, candidate := range p.types {
		method, ok := candidate.methods[id]
		if !ok || method.fn == 0 {
			continue
		}
		if !slices.ContainsFunc(iface.Methods, func(m Method) bool {
			held, ok := candidate.methods[m.ID]
			return !ok || held.sig != pkg.Strings[m.Sig]
		}) {
			if fn := p.function(candidate.pkg, method.fn); fn != nil {
				found = appendNew(found, fn)
			}
		}
	}
	p.implementations[key] = found
	return found
}

func appendNew(list []*Func, more ...*Func) []*Func {
	for _, fn := range more {
		if !slices.Contains(list, fn) {
			list = append(list, fn)
		}
	}
	return list
}

func (p *Program) String() string {
	parts := make([]string, 0, len(p.Packages))
	for _, pkg := range p.Packages {
		var functions []string
		for _, fn := range p.nodes[pkg] {
			functions = append(functions, p.render(fn))
		}
		for _, t := range pkg.Types {
			var methods []string
			for _, method := range t.Methods {
				if method.Func != 0 {
					methods = append(methods, method.ID[strings.LastIndex(method.ID, ".")+1:])
				}
			}
			functions = append(functions, "type "+pkg.Name+"."+t.Name+" {"+strings.Join(methods, " ")+"}")
		}
		for _, store := range pkg.Stores {
			var values []string
			for _, value := range store.Values {
				for _, fn := range p.resolve(pkg, value) {
					values = append(values, short(fn))
				}
			}
			for _, ref := range store.Calls {
				if site := p.site(pkg, ref); site != nil {
					values = append(values, fmt.Sprintf("result %s#%d", short(site.Func), ref.Call))
				}
			}
			functions = append(functions, "store "+strings.TrimPrefix(pkg.Strings[store.Var], report.ModulePath+"/")+" {"+strings.Join(values, " ")+"}")
		}
		header := fmt.Sprintf("%s (declares %d", strings.TrimPrefix(strings.TrimPrefix(pkg.Path, report.ModulePath), "/"), pkg.Declared)
		if len(pkg.Imports) > 0 {
			var imports []string
			for _, imported := range pkg.Imports {
				imports = append(imports, strings.TrimPrefix(imported.Path, report.ModulePath+"/"))
			}
			header += ", imports " + strings.Join(imports, " ")
		}
		if pkg.CopyLock != "" {
			header += ", copy lock " + strconv.Quote(pkg.CopyLock)
		}
		if len(pkg.Bodies) > 0 {
			header += ", bodies " + strings.ReplaceAll(strings.Join(pkg.Bodies, " "), report.ModulePath+"/", "")
		}
		header += ")"
		if len(functions) > 0 {
			header += ": " + strings.Join(functions, "; ")
		}
		parts = append(parts, header)
	}
	return strings.Join(parts, " | ")
}

func short(fn *Func) string {
	if fn.Function.Name != "" {
		return fn.Name
	}
	where := fn.Package.Name
	if fn.Declaring != nil {
		where = fn.Declaring.Name
	}
	return fmt.Sprintf("%s.func@%d", where, fn.Function.At.Line)
}

func (p *Program) render(fn *Func) string {
	f := fn.Function
	var items []string
	for _, statement := range f.Statements {
		for _, kind := range []struct {
			kind StatementKind
			name string
		}{{AdvisoryLock, "lock"}, {PendingRow, "pending"}, {EventInsert, "event"}, {SearchItemsWrite, "searchitems"}} {
			if statement.Kinds&kind.kind != 0 {
				items = append(items, kind.name)
			}
		}
	}
	sql := func(statement SQL) string {
		switch {
		case statement.Param >= 0:
			return fmt.Sprintf(" param %d", statement.Param)
		case statement.Known:
			return " " + strconv.Quote(statement.Text)
		}
		return " unread"
	}
	for _, pool := range f.Pools {
		item := "pool " + pool.Receiver[strings.LastIndex(pool.Receiver, "/")+1:] + "." + pool.Method
		if pool.ReadOnly {
			item += " readonly"
		}
		if pool.SQL != nil {
			item += sql(*pool.SQL)
		}
		items = append(items, item)
	}
	for _, statement := range f.Interfaces {
		method := fn.Package.Strings[statement.Method]
		item := "iface " + method[strings.LastIndex(method, "/")+1:]
		if statement.Receiver >= 0 {
			item += fmt.Sprintf(" recv %d", statement.Receiver)
		}
		items = append(items, item+sql(statement.SQL))
	}
	if len(f.Assigned) > 0 {
		items = append(items, "assigns "+strings.Trim(fmt.Sprint(f.Assigned), "[]"))
	}
	for _, use := range f.Uses {
		item := fmt.Sprintf("uses %d", use.Param)
		if len(use.Calls) > 0 {
			item += " calls " + strings.Trim(fmt.Sprint(use.Calls), "[]")
		}
		for _, hand := range use.Hands {
			item += fmt.Sprintf(" hands %d:%d", hand.Call, hand.Arg)
		}
		if !use.Followed {
			item += " unfollowed"
		}
		items = append(items, item)
	}
	if len(f.Returns) > 0 {
		var returned []string
		for _, value := range f.Returns {
			for _, target := range p.resolve(fn.Package, value) {
				returned = append(returned, short(target))
			}
		}
		items = append(items, "returns "+strings.Join(returned, " "))
	}
	for _, call := range f.ReturnCalls {
		items = append(items, fmt.Sprintf("returns call %d", call))
	}
	for _, fill := range f.Fills {
		items = append(items, fmt.Sprintf("fills %s from %d", strings.TrimPrefix(fn.Package.Strings[fill.Var], report.ModulePath+"/"), fill.Param))
	}
	for _, read := range f.RawQueries {
		items = append(items, "rawquery "+read.Name)
	}
	for _, build := range f.Builds {
		items = append(items, "builds "+build.Name)
	}
	for range f.Projections {
		items = append(items, "projection")
	}
	for _, write := range f.RuntimeWrites {
		items = append(items, "runtime "+write.Verb+" "+write.Table)
	}
	for _, write := range f.StoreWrites {
		items = append(items, "storewrite "+write.Name)
	}
	for range f.DecisionChecks {
		items = append(items, "decisioncheck")
	}
	for index, site := range fn.Calls {
		name := site.Name
		switch {
		case name != "":
		case site.Call.Names.Func > 0 && len(site.Named) == 1:
			name = short(site.Named[0])
		default:
			name = site.Call.Expr
		}
		item := fmt.Sprintf("%d %s", index, name)
		if site.Call.Names.Interface > 0 || site.Call.Var > 0 {
			runs := []string{}
			for target := range site.Runs() {
				runs = append(runs, short(target))
			}
			if len(runs) == 0 {
				runs = append(runs, "nothing")
			}
			item += " -> " + strings.Join(runs, " ")
		}
		if len(site.Call.After) > 0 {
			var before []string
			for _, earlier := range site.Before() {
				before = append(before, fmt.Sprint(slices.Index(fn.Calls, earlier)))
			}
			item += " after " + strings.Join(before, " ")
		}
		if len(site.Passed) > 0 {
			var passed []string
			for _, target := range site.Passed {
				passed = append(passed, short(target))
			}
			item += " passes " + strings.Join(passed, " ")
		}
		if len(site.Handed) > 0 {
			var handed []string
			for _, target := range site.Handed {
				handed = append(handed, short(target))
			}
			item += " hands " + strings.Join(handed, " ")
		}
		if site.Field != "" {
			item += " field " + strings.TrimPrefix(site.Field, report.ModulePath+"/")
		}
		if site.Call.Flags&InGo != 0 {
			item += " go"
		}
		if site.Call.Flags&InDefer != 0 {
			item += " defer"
		}
		for _, argument := range site.Call.Args {
			text := "unread"
			if argument.Known {
				text = strconv.Quote(argument.Text)
			}
			item += fmt.Sprintf(" arg %d %s", argument.Index, text)
		}
		for _, inside := range site.Call.Inside {
			item += fmt.Sprintf(" inside %d", inside)
		}
		for _, held := range site.Call.Holds {
			item += fmt.Sprintf(" holds %d as %d", held.Arg, held.Param)
		}
		items = append(items, item)
	}
	return short(fn) + " {" + strings.Join(items, ", ") + "}"
}
