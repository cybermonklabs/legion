package program

import (
	"fmt"
	"iter"
	"path"
	"slices"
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
	Call      *Call
	Callee    Ref
	Named     []*Func
	Stored    []*Func
	Passed    []*Func
	Handed    []*Func
	Arguments []Argument
	Field     string
}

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
			site := &CallSite{Call: c, Callee: p.callee(pkg, c.Names)}
			site.Named = p.resolve(pkg, c.Names)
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
			fn.Calls[index] = site
		}
	}
	return p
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
	full := declaration.Handler
	recv, method, ok := strings.Cut(strings.TrimPrefix(full, "("), ").")
	if !ok || !strings.HasPrefix(full, "(") {
		return nil
	}
	recv = strings.TrimPrefix(recv, "*")
	dot := strings.LastIndex(recv, ".")
	return p.Func(recv[:max(dot, 0)], recv[dot+1:]+"."+method)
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

func (p *Program) callee(pkg *Package, value Value) Ref {
	switch {
	case value.Func > 0 && value.Func <= len(pkg.Functions):
		name := pkg.Functions[value.Func-1].Name
		if name == "" {
			return Ref{}
		}
		return Ref{Path: pkg.Path, Name: name}
	case value.Func < 0 && -value.Func <= len(pkg.Refs):
		return pkg.Refs[-value.Func-1]
	case value.Interface > 0 && value.Interface <= len(pkg.Interfaces):
		iface := pkg.Interfaces[value.Interface-1]
		method := iface.Methods[value.Method].ID
		method = method[strings.LastIndex(method, ".")+1:]
		if iface.Name == "" {
			return Ref{Name: method}
		}
		typeName := iface.Name[strings.Index(iface.Name, ".")+1:]
		path, _, _ := strings.Cut(iface.Key, "[")
		path = strings.TrimSuffix(strings.TrimSuffix(path, typeName), ".")
		return Ref{Path: path, Name: typeName + "." + method}
	}
	return Ref{}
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
