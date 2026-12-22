package capabilitycensus

import (
	"go/ast"
	"go/types"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// What runs a function and what a value can run: each call that runs a function itself
// (callersOf), whether no run of the program runs it (neverRuns), and the methods an interface's
// value or a passed argument can run (implementedBy), with whether a type outside the module can be
// an interface's value (interfaceValues).

// caller is one call of a function, and the function whose body makes it.
type caller struct {
	fn   *node
	call *call
}

// callersOf is each call of the program that runs n itself, with its arguments: one that names n,
// an implementation of an interface method it names, or a variable or a field that holds n
// (program.CallSite.Runs), and a call of package api's syntax that names n.
func (r *reader) callersOf(n *node) []caller {
	if r.callers == nil {
		r.callers = map[*node][]caller{}
		for _, each := range r.all {
			for _, c := range each.calls {
				for _, callee := range r.runs(c) {
					r.callers[callee] = append(r.callers[callee], caller{fn: each, call: c})
				}
			}
		}
	}
	return r.callers[n]
}

// runs is each function c runs itself with its arguments (callersOf).
func (r *reader) runs(c *call) []*node {
	var runs []*node
	if c.site != nil {
		for fn := range c.site.Runs() {
			if each := r.nodes[fn]; each != nil && !slices.Contains(runs, each) {
				runs = append(runs, each)
			}
		}
		return runs
	}
	if c.called != nil {
		if callee := r.byObject[c.called.Origin()]; callee != nil {
			runs = append(runs, callee)
		}
	}
	return runs
}

// takenAsValue reports whether n is a function literal, or a function a package of the program
// takes as a value (program.Package.Taken): one some calls run through a value. A function a row
// of routeLayerTable names is one only where a file takes it besides its row, since the rows'
// calls are routeLayers' and judgeStep's loops (readLayers).
func (r *reader) takenAsValue(n *node) bool {
	if r.taken == nil {
		r.taken = map[string]bool{}
		for _, pkg := range r.prog.Packages {
			for _, name := range pkg.Taken {
				r.taken[name] = true
			}
		}
	}
	for _, row := range r.layerTable.rows {
		if slices.Contains(slices.Collect(maps.Values(row.named)), n) {
			return r.layerTable.taken[n.object.Origin()]
		}
	}
	name := textName(n)
	return name == "" || r.taken[name]
}

// neverRuns reports whether n, a declared function of a package of the program besides api, runs
// at no run of the program. Anything that can run it counts: a call of the program that names it,
// a generic one by its origin, and an interface call through its type's method, or that runs it
// through a variable or a field it is stored in (callersOf, program.CallSite.Runs); a file that
// takes it as a value, a method value among them, which a call through the value can run
// (takenAsValue); being an init function of its package (initFunc); and, as a method, a type the
// program converts to an interface that answers it, through which code outside the module can
// call it (convertedMethods). Only code outside the program can run it then: a test, another
// binary, or the server's main package, whose calls that hand it a func value the served pass
// reports (servedFollows). A function of package api is never one, since the census reads that
// package's syntax, where a package-level declaration's calls are no function's.
func (r *reader) neverRuns(n *node) bool {
	if n.api || n.fn == nil || n.literal() || n.fn.Package.Path == apiPath || initFunc(n.fn) || len(r.callersOf(n)) > 0 || r.takenAsValue(n) {
		return false
	}
	if r.convertedRun == nil {
		r.convertedRun = convertedMethods(r.prog, r.prog.Packages)
	}
	return !r.convertedRun[n.fn]
}

// initFunc reports whether fn is an init function of its package: one of Go's, or the one the
// summary holds the calls of its package-level variables' values in. Each runs with no call.
func initFunc(fn *program.Func) bool {
	return fn.Function.Name == "init" && fn.Function.Receiver == ""
}

// convertedMethods is each method of a type that a package of pkgs converts to an interface or
// hands a generic function or type as a type argument (program.Package.Converted), declared on
// the type or promoted to it (program.Type): code outside the module can call it through that
// interface where no call of the program names it.
func convertedMethods(prog *program.Program, pkgs []*program.Package) map[*program.Func]bool {
	methods := map[*program.Func]bool{}
	for _, pkg := range pkgs {
		for _, each := range pkg.Converted {
			key := pkg.Strings[each.Type]
			dot := strings.LastIndex(key, ".")
			declaring := prog.Package(key[:dot])
			if declaring == nil {
				continue
			}
			for _, t := range declaring.Types {
				if t.Name != key[dot+1:] {
					continue
				}
				for _, method := range t.Methods {
					if fn := prog.Function(declaring, method.Func); fn != nil {
						methods[fn] = true
					}
				}
			}
		}
	}
	return methods
}

// conversion is a conversion to an interface of the module (program.Conversion), from the type or
// the interface from.
type conversion struct {
	from         string
	via, outside bool
}

// interfaceValues is each conversion a program makes to each interface of the module, and, once
// read, whether a type outside the module can be each one's value (outside).
type interfaceValues struct {
	conversions map[string][]conversion
	outsides    map[string]bool
}

func newInterfaceValues(packages []*program.Package) *interfaceValues {
	values := &interfaceValues{conversions: map[string][]conversion{}, outsides: map[string]bool{}}
	for _, pkg := range packages {
		for _, each := range pkg.Conversions {
			to := pkg.Strings[each.Interface]
			values.conversions[to] = append(values.conversions[to], conversion{from: pkg.Strings[each.From], via: each.Via, outside: each.Outside})
		}
	}
	return values
}

// outside reports whether a type outside the module can be the value of the interface key: a
// conversion converts a value of such a type to it, or to an interface of the module whose values
// it takes.
func (values *interfaceValues) outside(key string) bool {
	if outside, ok := values.outsides[key]; ok {
		return outside
	}
	visited := map[string]bool{}
	var reaches func(key string) bool
	reaches = func(key string) bool {
		if visited[key] {
			return false
		}
		visited[key] = true
		for _, each := range values.conversions[key] {
			if each.outside || each.via && reaches(each.from) {
				return true
			}
		}
		return false
	}
	values.outsides[key] = reaches(key)
	return values.outsides[key]
}

// outsideInterface reports whether a type outside the module can be the value of the interface
// key in the program (interfaceValues).
func (r *reader) outsideInterface(key string) bool {
	if r.interfaces == nil {
		r.interfaces = newInterfaceValues(r.prog.Packages)
	}
	return r.interfaces.outside(key)
}

// methodValue is expression, a method value of an interface package api's syntax makes, as a
// value: the method of each type of the production closure that implements that method
// (implementedBy); ok is false for any other expression.
func (r *reader) methodValue(expression ast.Expr) (value, bool) {
	selector, ok := ast.Unparen(expression).(*ast.SelectorExpr)
	if !ok {
		return value{}, false
	}
	selection, ok := r.pass.TypesInfo.Selections[selector]
	if !ok || selection.Kind() != types.MethodVal || !types.IsInterface(selection.Recv()) {
		return value{}, false
	}
	key, name := interfaceNames(selection.Recv())
	methods, why := r.implementedBy(key, name, 1, r.prog.TypeImplementers(selection.Recv(), selection.Obj().Id()))
	return value{kind: program.ReadFunc, name: name, methods: methods, why: why}, true
}

// passedSyntax is argument, a program.ReadArgument of package api's syntax (elements, a spread
// slice's elements), by its type: the type's name, and what it can run of the module, the methods
// passedRead gives; none for an argument of a func type, which is the func value it is.
func (r *reader) passedSyntax(argument ast.Expr, elements bool) (string, []*node, string) {
	t := r.pass.TypesInfo.TypeOf(argument)
	if slice, ok := t.Underlying().(*types.Slice); ok && elements {
		t = slice.Elem()
	}
	switch {
	case types.IsInterface(t):
		key, name := interfaceNames(t)
		count := 0
		if iface, ok := t.Underlying().(*types.Interface); ok {
			count = iface.NumMethods()
		}
		methods, why := r.implementedBy(key, name, count, r.prog.TypeImplementers(t, ""))
		return types.TypeString(t, nil), methods, why
	case program.ModuleMethods(t):
		return namedKey(t), r.typeMethods(namedKey(t)), ""
	}
	return "", nil, ""
}

// passedRead is what read, a program.ReadArgument of pkg's summary, can run of the module by its
// type: for an interface, the method of each type of the production closure that implements it
// (implementedBy), and for a named type of the module with methods, each method of it the summary
// keeps (typeMethods); with why the census cannot list them, "" where it can.
func (r *reader) passedRead(pkg *program.Package, read program.Read) ([]*node, string) {
	if read.Interface > 0 {
		held := pkg.Interfaces[read.Interface-1]
		return r.implementedBy(held.Key, held.Name, len(held.Methods), r.prog.Implementers(pkg, read.Interface, -1))
	}
	if name := pkg.Strings[read.Name]; name != "" {
		return r.typeMethods(name), ""
	}
	return nil, ""
}

// implementedBy is the method of each type of the production closure in implementers (a
// program.Program.Implementers reading) of the interface key, name as program.Interface names it,
// of count methods, by name; with why the census cannot list them: where the interface has no
// method, so a value of it can be any type of the module with methods (moduleMethods), and where
// the program holds none and cannot list what types can be a value of the interface
// (unlistedValues), as unlisted reads a call of its method.
func (r *reader) implementedBy(key, name string, count int, implementers map[*program.Func][]string) ([]*node, string) {
	if count == 0 && r.moduleMethods() {
		return nil, key + ", an interface with no method, which can hold a type of the module with methods"
	}
	if len(implementers) == 0 {
		if why := r.unlistedValues(key, name); why != "" {
			return nil, why
		}
	}
	var methods []*node
	for fn, keys := range implementers {
		production := slices.ContainsFunc(keys, func(key string) bool { return r.productionPath(key[:strings.LastIndex(key, ".")]) })
		if each := r.nodes[fn]; each != nil && production && !slices.Contains(methods, each) {
			methods = append(methods, each)
		}
	}
	slices.SortFunc(methods, func(x, y *node) int { return strings.Compare(x.name, y.name) })
	return methods, ""
}

// typeMethods is each method the summary keeps of key, a named type of the production closure
// ("<package path>.<type name>").
func (r *reader) typeMethods(key string) []*node {
	if !r.productionPath(key[:strings.LastIndex(key, ".")]) {
		return nil
	}
	var methods []*node
	for _, fn := range r.prog.Methods(key) {
		if each := r.nodes[fn]; each != nil {
			methods = append(methods, each)
		}
	}
	return methods
}

// moduleMethods reports whether a package of the production closure declares a type with a
// method a summary keeps (program.Package's Types and Generics).
func (r *reader) moduleMethods() bool {
	return slices.ContainsFunc(r.prog.Packages, func(pkg *program.Package) bool {
		return r.productionPath(pkg.Path) && len(pkg.Types)+len(pkg.Generics) > 0
	})
}

// outsideMethodRuns is what result index of c, a call of n's of a method of an interface declared
// outside the module, can be as a func value where a type of the production closure implements
// the method: what each such type's method returns there (implementedBy, returnedFuncs), beside
// the outside code a type outside the module runs; nothing for any other call.
func (r *reader) outsideMethodRuns(n *node, c *call, index int, sites, hold bool, seen map[any]bool) funcs {
	if c.site == nil || c.site.Call.Names.Interface == 0 || c.site.Callee.Path == "" || report.InModule(c.site.Callee.Path) {
		return funcs{}
	}
	pkg := c.site.Func.Package
	held := pkg.Interfaces[c.site.Call.Names.Interface-1]
	methods, why := r.implementedBy(held.Key, held.Name, len(held.Methods), r.prog.Implementers(pkg, c.site.Call.Names.Interface, c.site.Call.Names.Method))
	if why != "" {
		return funcs{unread: true, reasons: []string{"the call of " + c.site.Name + " that gives it runs a method of " + why}}
	}
	return r.returnedFuncs(n, c, index, methods, sites, hold, seen)
}

// interfaceNames is t, an interface type, as program.Interface names it: its key, as
// types.TypeString writes it, and for a named one "<package name>.<type name>".
func interfaceNames(t types.Type) (key, name string) {
	if named, ok := types.Unalias(t).(*types.Named); ok && named.Obj().Pkg() != nil {
		name = named.Obj().Pkg().Name() + "." + named.Obj().Name()
	}
	return types.TypeString(t, nil), name
}
