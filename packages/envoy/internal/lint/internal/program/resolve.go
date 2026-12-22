package program

import (
	"fmt"
	"go/types"
	"iter"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

// Program is the merged program of a closure: every function its summaries keep, each call
// resolved the same way for every rule. A call names what the type checker
// says it names: a function or method; an interface method, which reaches the method of every
// type of the closure that implements its interface; or the literal it calls in place. A call
// through a variable or a field reaches every function the closure stores in it, and a function
// passed as an argument is passed on to the rule, which decides whether the callee runs it.
type Program struct {
	// Packages is each package of the closure, sorted by path.
	Packages []*Package
	// Functions is each function of the closure, by package and then in each summary's order.
	Functions []*Func

	byRef           map[Ref]*Func
	byName          map[string][]*Func
	nodes           map[*Package][]*Func
	stored          map[string][]*Func
	storedParams    map[string][]StoredParamOf
	storedResults   map[string][]StoredResultOf
	storedOpen      map[string]bool
	storedMap       map[string]bool
	storedInert     map[string]bool
	storedRefs      map[string][]Ref
	storedCopies    map[string][]string
	storedPassed    map[string][]StoredPassedOf
	openElements    map[string]bool
	types           []*concrete
	generics        []*concrete
	implementations map[string][]*Func
	implementers    map[string]map[*Func][]string
}

// Func is one function of the program.
type Func struct {
	// Package is the package that declares it, and Function its summary.
	Package  *Package
	Function *Function
	// Name is its name in the rules' messages and censuses: "<package name>.<Function.Name>" for
	// a declared function ("docs.Service.SettleCopiesOf"), "the function literal at
	// <file>:<line> in <declaring name>" for a literal, its declaring name "package <package
	// name>" in a package-level declaration.
	Name string
	// Declaring is the declared function whose body holds a literal; nil for a declared
	// function and for a literal of a package-level declaration.
	Declaring *Func
	// Within is a literal's holder (Function.Within): the function whose own body holds it; nil
	// for a declared function and for a literal of a package-level declaration no literal holds.
	Within *Func
	// Calls is each call of its body, in Function.Calls' order.
	Calls []*CallSite
}

// CallSite is one call of a function, resolved.
type CallSite struct {
	// Func is the function whose body holds it, and Call its summary.
	Func *Func
	Call *Call
	// Callee is the function or method the call names, by its package's path and its name
	// there, an interface method by its interface's; zero for a call that names none.
	Callee Ref
	// Name is the name of what the call names (calledFunctionName): "<package name>.<name>", a
	// function of a package outside the closure, whose name no summary carries, "<package
	// path>.<name>", and an interface method by its interface's name; empty for a call that names
	// none.
	Name string
	// Named is what the call names runs: the function's body, the literal's, or the method of
	// each type of the closure that implements the interface. Stored is what the variable or
	// field it runs through holds. Passed is each function passed to it as an argument, and
	// Handed each function the closure stores in a variable or field of a function type passed to
	// it as an argument.
	Named  []*Func
	Stored []*Func
	Passed []*Func
	Handed []*Func
	// Arguments is each argument that passes a function, by its index, with the functions it
	// passes: written in place, or stored in the variable or field it names; sorted by index.
	Arguments []Argument
	// Field is the key of the struct field a method call selects its receiver from
	// (Call.Field); empty for any other call.
	Field string
	// Implementers is, for a call of an interface method, each type of the closure whose method a
	// function of Named is ("<package path>.<type name>"): the declaring type and each type that
	// promotes the method from it.
	Implementers map[*Func][]string
	// Hooks is, for a call of a method hookErrors names, each of its hooks (Call.Hooks): the
	// functions the closure stores in its field, or each implementation of its interface method,
	// with the result that is their error; Open where a write of the field stores anything but a
	// function the closure names.
	Hooks []HookSite
}

// HookSite is one hook of a call (CallSite.Hooks).
type HookSite struct {
	Funcs  []*Func
	Result int
	Open   bool
}

// Argument is one argument of a call, by its index, and the functions it passes.
type Argument struct {
	Index int
	Funcs []*Func
}

// argument adds funcs to what the argument at index passes, keeping Arguments sorted by index.
func (c *CallSite) argument(index int, funcs []*Func) {
	at, found := slices.BinarySearchFunc(c.Arguments, index, func(argument Argument, index int) int { return argument.Index - index })
	if !found {
		c.Arguments = slices.Insert(c.Arguments, at, Argument{Index: index})
	}
	c.Arguments[at].Funcs = appendNew(c.Arguments[at].Funcs, funcs...)
}

// Site is where c is.
func (c *CallSite) Site() report.Site { return c.Func.Package.Site(c.Call.At) }

// Runs is each function the call itself runs, in turn: what it names (Named), then what the
// variable or field it runs through holds (Stored).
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

// Targets is each function the call can run, in turn: what it runs (Runs), then each function it
// is passed (Passed).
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

// Before is each call of the function that can come before c on some path.
func (c *CallSite) Before() []*CallSite {
	var before []*CallSite
	after := c.Call.After
	for index := 0; index+1 < len(after); index += 2 {
		before = append(before, c.Func.Calls[after[index]:after[index+1]]...)
	}
	return before
}

// Site names p, a place in one of the package's files.
func (p *Package) Site(at Pos) report.Site {
	if at.File < 0 || at.File >= len(p.Files) {
		return report.Site{}
	}
	return report.Site{Path: p.Files[at.File], Line: at.Line, Column: at.Column}
}

// concrete is one type of the closure that is no interface, as an interface call is resolved to
// it: each method of its pointer's method set by Id, with its signature and what runs it.
type concrete struct {
	pkg     *Package
	key     string
	methods map[string]concreteMethod
}

type concreteMethod struct {
	sig string
	fn  int
}

// newProgram merges packages and resolves each call of each function they keep.
func newProgram(packages []*Package) *Program {
	p := &Program{
		Packages:        packages,
		byRef:           map[Ref]*Func{},
		byName:          map[string][]*Func{},
		nodes:           map[*Package][]*Func{},
		stored:          map[string][]*Func{},
		storedParams:    map[string][]StoredParamOf{},
		storedResults:   map[string][]StoredResultOf{},
		storedOpen:      map[string]bool{},
		storedMap:       map[string]bool{},
		storedInert:     map[string]bool{},
		storedRefs:      map[string][]Ref{},
		storedCopies:    map[string][]string{},
		storedPassed:    map[string][]StoredPassedOf{},
		openElements:    map[string]bool{},
		implementations: map[string][]*Func{},
		implementers:    map[string]map[*Func][]string{},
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
			if within := fn.Function.Within; within > 0 && within <= len(nodes) {
				fn.Within = nodes[within-1]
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
			p.types = append(p.types, newConcrete(pkg, t))
		}
		for _, t := range pkg.Generics {
			p.generics = append(p.generics, newConcrete(pkg, t))
		}
	}
	for _, pkg := range packages {
		for _, element := range pkg.OpenElements {
			p.openElements[pkg.Strings[element]] = true
		}
	}
	for _, pkg := range packages {
		for _, store := range pkg.Stores {
			key := pkg.Strings[store.Var]
			p.storedInert[key] = p.storedInert[key] || store.Inert
			for _, copied := range store.Copies {
				if !slices.Contains(p.storedCopies[key], pkg.Strings[copied]) {
					p.storedCopies[key] = append(p.storedCopies[key], pkg.Strings[copied])
				}
			}
			for _, value := range store.Values {
				funcs := p.resolve(pkg, value)
				p.stored[key] = appendNew(p.stored[key], funcs...)
				p.storedInert[key] = p.storedInert[key] || len(funcs) == 0 && value.Func != 0
				if len(funcs) == 0 && value.Func < 0 && -value.Func <= len(pkg.Refs) {
					if ref := pkg.Refs[-value.Func-1]; !slices.Contains(p.storedRefs[key], ref) {
						p.storedRefs[key] = append(p.storedRefs[key], ref)
					}
				}
			}
			for _, param := range store.Params {
				if fn := p.function(pkg, param.Func); fn != nil {
					p.storedParams[key] = append(p.storedParams[key], StoredParamOf{Func: fn, Param: param.Param})
				} else {
					p.storedOpen[key] = true
				}
			}
			for _, result := range store.Results {
				fn := p.function(pkg, result.Func)
				if fn == nil || result.Call < 1 || result.Call > len(fn.Function.Calls) {
					p.storedOpen[key] = true
					continue
				}
				p.storedResults[key] = append(p.storedResults[key], StoredResultOf{Func: fn, Call: result.Call - 1, Result: result.Result})
			}
			for _, read := range store.Passed {
				p.storedPassed[key] = append(p.storedPassed[key], StoredPassedOf{Package: pkg, Read: read})
			}
			p.storedOpen[key] = p.storedOpen[key] || store.Open || store.Elem > 0 && p.openElements[pkg.Strings[store.Elem-1]]
			p.storedMap[key] = p.storedMap[key] || store.Map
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
			if value := c.Names; value.Func == 0 && value.Interface > 0 && value.Interface <= len(pkg.Interfaces) {
				if iface := pkg.Interfaces[value.Interface-1]; value.Method >= 0 && value.Method < len(iface.Methods) {
					site.Implementers = p.implementers[implementersKey(iface, iface.Methods[value.Method].ID)]
				}
			}
			if c.Var > 0 {
				site.Stored = p.stored[pkg.Strings[c.Var-1]]
			}
			for at, passed := range c.Passed {
				resolved := p.resolve(pkg, passed)
				site.Passed = appendNew(site.Passed, resolved...)
				site.argument(c.PassedAt[at], resolved)
			}
			for at, handed := range c.Handed {
				stored := p.stored[pkg.Strings[handed-1]]
				site.Handed = appendNew(site.Handed, stored...)
				site.argument(c.HandedAt[at], stored)
			}
			if c.Field > 0 {
				site.Field = pkg.Strings[c.Field-1]
			}
			for _, hook := range c.Hooks {
				held := HookSite{Result: hook.Result, Funcs: p.resolve(pkg, hook.Names), Open: hook.Unread}
				if hook.Var > 0 {
					key := pkg.Strings[hook.Var-1]
					held.Funcs = p.stored[key]
					held.Open = p.storedOpen[key] || len(p.storedParams[key]) > 0 || len(p.storedResults[key]) > 0 || len(p.storedCopies[key]) > 0
				}
				site.Hooks = append(site.Hooks, held)
			}
			fn.Calls[index] = site
		}
	}
	return p
}

// newConcrete is t, a type of pkg, as the program resolves calls to it.
func newConcrete(pkg *Package, t Type) *concrete {
	c := &concrete{pkg: pkg, key: pkg.Path + "." + t.Name, methods: make(map[string]concreteMethod, len(t.Methods))}
	for _, method := range t.Methods {
		c.methods[method.ID] = concreteMethod{sig: pkg.Strings[method.Sig], fn: method.Func}
	}
	return c
}

// StoredParamOf is a parameter of Func that a write stores in a variable or a field (Store).
type StoredParamOf struct {
	Func  *Func
	Param int
}

// StoredIn is what the closure writes in the variable or field key (Store): the functions its
// writes name that the closure keeps, the parameters they store, and whether a write stores
// anything else, takes its address, or writes an element of its func type through another slice
// or map. written is false where no package of the closure writes it.
func (p *Program) StoredIn(key string) (funcs []*Func, params []StoredParamOf, open, written bool) {
	open, written = p.storedOpen[key]
	return p.stored[key], p.storedParams[key], open, written
}

// StoredInert reports whether a write of the closure stores in the variable or field key a value
// that runs nothing a rule reads (Store.Inert), or names a function the closure keeps none of: one
// of the module the summary keeps none of, or one outside the module, as ReadInert says.
func (p *Program) StoredInert(key string) bool {
	return p.storedInert[key]
}

// StoredMap reports whether the variable or field key is a map of func values (Store.Map).
func (p *Program) StoredMap(key string) bool {
	return p.storedMap[key]
}

// StoredRefs is each function a write of the closure stores in the variable or field key that the
// closure keeps none of, by its Ref: a literal no summary keeps (Package.Unkept or Package.Idle
// lists it), a function of the module none keeps, a function outside the module, and one outside
// the module whose call answers what the write stores (a value that runs that module's code).
func (p *Program) StoredRefs(key string) []Ref {
	return p.storedRefs[key]
}

// StoredCopies is each variable or field whose value the closure copies into the variable or
// field key (Store.Copies), by its key: key holds what each of them holds.
func (p *Program) StoredCopies(key string) []string {
	return p.storedCopies[key]
}

// StoredResultOf is result Result of the call Func.Calls[Call], which a write stores in a variable
// or a field (Store).
type StoredResultOf struct {
	Func         *Func
	Call, Result int
}

// StoredResults is each result of a call that the closure writes in the variable or field key
// (Store): its value is what the call runs returns there.
func (p *Program) StoredResults(key string) []StoredResultOf {
	return p.storedResults[key]
}

// StoredPassedOf is an argument of a call outside the module whose result a write of Package
// stores in a variable or a field (Store.Passed), read in Package's tables.
type StoredPassedOf struct {
	Package *Package
	Read    Read
}

// StoredPassed is each argument of an interface type or of a named type of the module with
// methods that a call outside the module is given where the closure writes its result in the
// variable or field key (Store.Passed): that code can run their methods.
func (p *Program) StoredPassed(key string) []StoredPassedOf {
	return p.storedPassed[key]
}

// Function is the function a Read's or a StoredParam's Func names in pkg (a Value's Func), or nil
// where the closure keeps none.
func (p *Program) Function(pkg *Package, index int) *Func {
	return p.function(pkg, index)
}

// name is fn's name as Func.Name gives it.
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

// Func is the declared function of the package at path named name ("F", "Recv.M"), or nil where
// the closure holds none it keeps.
func (p *Program) Func(path, name string) *Func {
	return p.byRef[Ref{Path: path, Name: name}]
}

// Handler is the function that serves declaration, a route of api's table, by the full name the
// route reader gives its handler, a method of the package (types.Func.FullName:
// "(*<path>.server).<name>"); nil where the reader could not read the handler or the closure keeps
// no such function.
func (p *Program) Handler(declaration *routes.Declaration) *Func {
	if !strings.HasPrefix(declaration.Handler, "(") {
		return nil
	}
	return p.FullFunc(declaration.Handler)
}

// FullFunc is the function the closure keeps by its full name (types.Func.FullName:
// "<path>.<name>", or "(*<path>.<type>).<name>" for a method); nil where it keeps none.
func (p *Program) FullFunc(full string) *Func {
	if strings.HasPrefix(full, "(") {
		recv, method, ok := strings.Cut(strings.TrimPrefix(full, "("), ").")
		if !ok {
			return nil
		}
		recv = strings.TrimPrefix(recv, "*")
		dot := strings.LastIndex(recv, ".")
		return p.Func(recv[:max(dot, 0)], recv[dot+1:]+"."+method)
	}
	dot := strings.LastIndex(full, ".")
	if dot < 0 {
		return nil
	}
	return p.Func(full[:dot], full[dot+1:])
}

// Declaration is what a census entry that names a function by its file and its name ("F",
// "Recv.M") finds in the closure: the package of file's directory, nil where the closure holds
// none, and the function, nil where that package keeps none of the name.
func (p *Program) Declaration(file, name string) (fn *Func, pkg *Package) {
	pkg = p.Package(PackageOf(file))
	if pkg == nil {
		return nil, nil
	}
	return p.Func(pkg.Path, name), pkg
}

// PackageOf is the import path of the package of file, a path relative to the module directory.
func PackageOf(file string) string {
	if dir := path.Dir(file); dir != "." {
		return report.ModulePath + "/" + dir
	}
	return report.ModulePath
}

// Stale is where a rule reports a census entry stale that names fn of pkg (Declaration): fn's
// declaration, or pkg's clause where fn is nil.
func Stale(fn *Func, pkg *Package) report.Site {
	if fn != nil {
		return fn.Package.Site(fn.Function.At)
	}
	return pkg.Site(pkg.Clause)
}

// Declared is the declared function fn is, or whose body holds it: a literal's declaring
// function; nil for a literal of a package-level declaration.
func (fn *Func) Declared() *Func {
	if fn.Function.Name != "" {
		return fn
	}
	return fn.Declaring
}

// Named is each function whose Func.Name is name ("docs.Service.SettleCopiesOf"): more than one
// where two packages of one name declare it.
func (p *Program) Named(name string) []*Func {
	return p.byName[name]
}

// Package is the package of the closure at path, or nil.
func (p *Program) Package(path string) *Package {
	index, found := slices.BinarySearchFunc(p.Packages, path, func(pkg *Package, path string) int { return strings.Compare(pkg.Path, path) })
	if !found {
		return nil
	}
	return p.Packages[index]
}

// callee is what value names, by path and name, and its name as CallSite.Name gives it.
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
		// A package outside the closure has no summary to carry its name, so its path names it.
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

// sortPackages sorts packages by path.
func sortPackages(packages []*Package) {
	slices.SortFunc(packages, func(a, b *Package) int { return strings.Compare(a.Path, b.Path) })
}

// resolve is what value runs: the function it names, or the implementations of the interface
// method it names.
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

// function is the function a Value's Func names in pkg, or nil.
func (p *Program) function(pkg *Package, index int) *Func {
	switch {
	case index > 0 && index <= len(pkg.Functions):
		return p.nodes[pkg][index-1]
	case index < 0 && -index <= len(pkg.Refs):
		return p.byRef[pkg.Refs[-index-1]]
	}
	return nil
}

// implementing is the method of each type of the closure that implements iface, for its method
// at index: a type whose pointer's method set holds every method of the interface, by Id and
// signature, a type with type parameters among them by its origin (implementingSigs).
func (p *Program) implementing(pkg *Package, iface Interface, index int) []*Func {
	if index < 0 || index >= len(iface.Methods) {
		return nil
	}
	found, _ := p.implementingSigs(implementersKey(iface, iface.Methods[index].ID), interfaceSigs(pkg, iface), iface.Methods[index].ID)
	return found
}

// methodSig is one method of an interface's method set, by its Id and its signature.
type methodSig struct {
	id, sig string
}

// interfaceSigs is the method set of pkg's iface.
func interfaceSigs(pkg *Package, iface Interface) []methodSig {
	methods := make([]methodSig, len(iface.Methods))
	for at, m := range iface.Methods {
		methods[at] = methodSig{id: m.ID, sig: pkg.Strings[m.Sig]}
	}
	return methods
}

// implementingSigs is implementing for the interface whose method set is methods, for its method
// id, read once for key (implementersKey), with the types that implement it: a type with type
// parameters among them (Package.Generics), whose method of a signature that names a type
// parameter matches any signature, since an instantiation can give it that one.
func (p *Program) implementingSigs(key string, methods []methodSig, id string) ([]*Func, map[*Func][]string) {
	if found, ok := p.implementations[key]; ok {
		return found, p.implementers[key]
	}
	var found []*Func
	implementers := map[*Func][]string{}
	for _, candidate := range slices.Concat(p.types, p.generics) {
		method, ok := candidate.methods[id]
		if !ok || method.fn == 0 {
			continue
		}
		open := slices.Contains(p.generics, candidate)
		if !slices.ContainsFunc(methods, func(m methodSig) bool {
			held, ok := candidate.methods[m.id]
			return !ok || held.sig != m.sig && !(open && held.sig == "")
		}) {
			if fn := p.function(candidate.pkg, method.fn); fn != nil {
				found = appendNew(found, fn)
				implementers[fn] = append(implementers[fn], candidate.key)
			}
		}
	}
	p.implementations[key] = found
	p.implementers[key] = implementers
	return found, implementers
}

// Implementers is each function of the closure that implements a method of pkg's interface
// Interfaces[iface-1] (the method at index alone where index >= 0) on a type of the closure, with
// each such type ("<package path>.<type name>"), the declaring type and each that promotes it, as
// a call of the method resolves it (implementing). A method no summary keeps is none.
func (p *Program) Implementers(pkg *Package, iface, index int) map[*Func][]string {
	if iface < 1 || iface > len(pkg.Interfaces) {
		return nil
	}
	held := pkg.Interfaces[iface-1]
	all := map[*Func][]string{}
	for at, m := range held.Methods {
		if index >= 0 && at != index {
			continue
		}
		_, implementers := p.implementingSigs(implementersKey(held, m.ID), interfaceSigs(pkg, held), m.ID)
		maps.Copy(all, implementers)
	}
	return all
}

// TypeImplementers is Implementers for t, an interface type, by its method's Id (every method
// for "").
func (p *Program) TypeImplementers(t types.Type, id string) map[*Func][]string {
	iface, ok := t.Underlying().(*types.Interface)
	if !ok {
		return nil
	}
	named, _ := types.Unalias(t).(*types.Named)
	all := map[*Func][]string{}
	for method := range iface.Methods() {
		if id != "" && method.Id() != id {
			continue
		}
		recv := method.Signature().Recv().Type()
		held, set := Interface{Key: types.TypeString(recv, nil)}, recv.Underlying()
		if named != nil && !types.Identical(recv, named) {
			held.Within, set = types.TypeString(named, nil), named.Underlying()
		}
		var methods []methodSig
		for each := range set.(*types.Interface).Methods() {
			methods = append(methods, methodSig{id: each.Id(), sig: signature(each.Signature())})
		}
		_, implementers := p.implementingSigs(implementersKey(held, method.Id()), methods, method.Id())
		maps.Copy(all, implementers)
	}
	return all
}

// Methods is each method of the named type key ("<package path>.<type name>", a type with type
// parameters by its origin) of the closure that a summary keeps, by name: each one that can run
// something a rule reads.
func (p *Program) Methods(key string) []*Func {
	var fns []*Func
	for _, c := range slices.Concat(p.types, p.generics) {
		if c.key != key {
			continue
		}
		for _, method := range c.methods {
			if fn := p.function(c.pkg, method.fn); method.fn != 0 && fn != nil {
				fns = appendNew(fns, fn)
			}
		}
	}
	slices.SortFunc(fns, func(x, y *Func) int { return strings.Compare(x.Name, y.Name) })
	return fns
}

// implementersKey keys what implements iface's method id: by the interface, and the one the
// call's operand has, whose method set iface.Methods is.
func implementersKey(iface Interface, id string) string {
	return iface.Key + "\x00" + iface.Within + "\x00" + id
}

// appendNew appends each of more that list does not hold yet.
func appendNew(list []*Func, more ...*Func) []*Func {
	for _, fn := range more {
		if !slices.Contains(list, fn) {
			list = append(list, fn)
		}
	}
	return list
}

// String renders the program, one package after another, " | " between two: "<path in the
// module> (declares <Declared>, imports <its imports of the module>, copy lock <CopyLock>, bodies
// <Bodies, each less the module's path>, codes <each of Codes as <variable>=<function>(<its
// arguments quoted>)>): <function>; …", then each type of Types as "type <name>
// {<the names of the methods a call runs something through>}" and each store as "store <variable
// or field> {<what it holds>}". A function is "<name> {<effects, parameters and calls>}", a
// literal named "<declaring name>.func@<line>", and "in <holder>" and "goes" first where its holder
// is another literal and where a go statement holds it; a statement sent through an interface is
// "iface <interface>.<method>", "recv <parameter>" where it is sent on one, and its SQL; "assigns
// <parameters>" and "uses <parameter>" with "calls <calls>", "hands <call>:<argument>",
// "unfollowed" and "answers" are its parameters (Function.Assigned, Function.Uses); "renders", "takes writer",
// "takes code" and "unwraps <type>" its shape, and each census site "refusal literal", "refusal
// conversion", "refusal var", "tests type", "tests var", "code", "reads", "access", "matches var",
// "matches type" or "matches unread" with what it
// names, less the module's path, "leaves <how> <type> <target>" (Package.Leaving), or "status
// <what it calls> <reads>" (Package.Writing), and "returns <result> <origins>" where a result that
// is an error or a code comes from (Package.ReturnedText). A call is
// "<index> <what it names>"; then, for a call of an interface method or through a variable or
// field, "-> <what it runs>"; then "after <the calls that can come before it>", "passes <what it
// is passed>", "hands <what the variables or fields it is handed hold>", "field <the receiver's
// field>", "go" or "defer", "arg <index> <text>" for each argument Args reads, "inside <argument>"
// and "holds <argument> as <parameter>", where they apply.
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
			for _, param := range store.Params {
				if fn := p.function(pkg, param.Func); fn != nil {
					values = append(values, fmt.Sprintf("param %d of %s", param.Param, short(fn)))
				}
			}
			for _, result := range store.Results {
				if fn := p.function(pkg, result.Func); fn != nil {
					values = append(values, fmt.Sprintf("result %d of call %d of %s", result.Result, result.Call-1, short(fn)))
				}
			}
			for _, copied := range store.Copies {
				values = append(values, "copy "+strings.TrimPrefix(pkg.Strings[copied], report.ModulePath+"/"))
			}
			if store.Inert {
				values = append(values, "inert")
			}
			if store.Open {
				values = append(values, "open")
			}
			functions = append(functions, "store "+strings.TrimPrefix(pkg.Strings[store.Var], report.ModulePath+"/")+" {"+strings.Join(values, " ")+"}")
		}
		for _, sentinel := range pkg.Sentinels {
			var from []string
			for _, read := range sentinel.From {
				from = append(from, pkg.readText(read))
			}
			functions = append(functions, "sentinel "+strings.TrimPrefix(pkg.Strings[sentinel.Var], report.ModulePath+"/")+" "+strings.Join(from, " or "))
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
		if len(pkg.Codes) > 0 {
			var codes []string
			for _, code := range pkg.Codes {
				var args []string
				for _, argument := range code.Args {
					args = append(args, strconv.Quote(argument))
				}
				codes = append(codes, code.Var+"="+code.Form+"("+strings.Join(args, " ")+")")
			}
			header += ", codes " + strings.Join(codes, " ")
		}
		header += ")"
		if len(functions) > 0 {
			header += ": " + strings.Join(functions, "; ")
		}
		parts = append(parts, header)
	}
	return strings.Join(parts, " | ")
}

// short is fn's name in a rendering: its Func.Name, a literal's as "<declaring name>.func@<line>".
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

// render is one function of String.
func (p *Program) render(fn *Func) string {
	f := fn.Function
	var items []string
	if fn.Within != nil && fn.Within != fn.Declaring {
		items = append(items, "in "+short(fn.Within))
	}
	if f.Goes {
		items = append(items, "goes")
	}
	for _, statement := range f.Statements {
		for _, kind := range []struct {
			kind StatementKind
			name string
		}{{AdvisoryLock, "lock"}, {PendingRow, "pending"}, {EventInsert, "event"}} {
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
		if use.Answers {
			item += " answers"
		}
		items = append(items, item)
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
	for _, mark := range []struct {
		shape Shape
		name  string
	}{{Renders, "renders"}, {TakesWriter, "takes writer"}, {TakesCode, "takes code"}} {
		if f.Shape&mark.shape != 0 {
			items = append(items, mark.name)
		}
	}
	if f.Unwraps > 0 {
		items = append(items, "unwraps "+strings.TrimPrefix(fn.Package.Strings[f.Unwraps-1], report.ModulePath+"/"))
	}
	kinds := map[CensusKind]string{
		ErrorLiteral: "refusal literal", ErrorConversion: "refusal conversion", ErrorVar: "refusal var", TestsType: "tests type",
		TestsVar: "tests var", NamesCode: "code", ReadsRows: "reads", CallsAccess: "access", MatchesVar: "matches var", MatchesType: "matches type",
		MatchesUnread: "matches unread",
	}
	for _, site := range f.Census {
		switch site.Kind {
		case LeavesError:
			items = append(items, "leaves "+fn.Package.Leaving(site))
			continue
		case WritesStatus:
			items = append(items, fn.Package.Writing(site))
			continue
		}
		items = append(items, kinds[site.Kind]+" "+strings.TrimPrefix(fn.Package.Strings[site.Name], report.ModulePath+"/"))
	}
	for _, returned := range f.Returns {
		items = append(items, fn.Package.ReturnedText(returned))
	}
	for _, variable := range f.Assigns {
		items = append(items, "changes "+strings.TrimPrefix(fn.Package.Strings[variable], report.ModulePath+"/"))
	}
	for index, site := range fn.Calls {
		name := site.Name
		switch {
		case name != "":
		case site.Call.Names.Func > 0 && len(site.Named) == 1:
			// A literal called in place.
			name = short(site.Named[0])
		default:
			name = site.Call.Expr
		}
		item := fmt.Sprintf("%d %s", index, name)
		if site.Call.Names.Interface > 0 || site.Call.Var > 0 {
			// What a call of an interface method or through a variable runs is the closure's to
			// say; what a call of a function runs is that function.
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
		if site.Call.Flags&InExit != 0 {
			item += " exit"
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
		for _, argument := range site.Call.Errors {
			var from []string
			for _, read := range argument.From {
				from = append(from, fn.Package.readText(read))
			}
			item += fmt.Sprintf(" error %d %s", argument.Index, strings.Join(from, " or "))
		}
		items = append(items, item)
	}
	return short(fn) + " {" + strings.Join(items, ", ") + "}"
}
