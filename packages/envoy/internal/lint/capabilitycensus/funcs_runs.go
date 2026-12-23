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

type caller struct {
	fn   *node
	call *call
}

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

func (r *reader) neverRuns(n *node) bool {
	if n.api || n.fn == nil || n.literal() || n.fn.Package.Path == apiPath || initFunc(n.fn) || len(r.callersOf(n)) > 0 || r.takenAsValue(n) {
		return false
	}
	if r.convertedRun == nil {
		r.convertedRun = convertedMethods(r.prog, r.prog.Packages)
	}
	return !r.convertedRun[n.fn]
}

func initFunc(fn *program.Func) bool {
	return fn.Function.Name == "init" && fn.Function.Receiver == ""
}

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

type conversion struct {
	from         string
	via, outside bool
}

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

func (r *reader) outsideInterface(key string) bool {
	if r.interfaces == nil {
		r.interfaces = newInterfaceValues(r.prog.Packages)
	}
	return r.interfaces.outside(key)
}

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

func (r *reader) moduleMethods() bool {
	return slices.ContainsFunc(r.prog.Packages, func(pkg *program.Package) bool {
		return r.productionPath(pkg.Path) && len(pkg.Types)+len(pkg.Generics) > 0
	})
}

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

func interfaceNames(t types.Type) (key, name string) {
	if named, ok := types.Unalias(t).(*types.Named); ok && named.Obj().Pkg() != nil {
		name = named.Obj().Pkg().Name() + "." + named.Obj().Name()
	}
	return types.TypeString(t, nil), name
}
