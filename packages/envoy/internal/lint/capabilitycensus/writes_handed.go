package capabilitycensus

import (
	"fmt"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"os"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// What a call outside the module that the walk passes runs of the values of the module it is
// handed, or that a value it is handed holds (program.Handed): the methods methodsRun narrows it
// to, or every exported method of each value's type. The call is read where the program summary
// keeps it, or from package api's syntax: a value it hands as itself, or holds through a pointee,
// an element, a key or a field of a type outside the module, is of its own type; one it hands or
// holds as an interface is of each type of the module a conversion gives that interface, whose
// method set holds the interface's methods, once the gate admits it, and of every such type for
// any.

// runHanded enters, at n's call of call at where, what call runs of the values of the module it is
// handed: the methods methodsRun lists for each of its keys (runList), or, where no key has an
// entry, every exported method of the type of each value it is handed (runExported). Beneath an
// entry of Census.ValueMethods (valueWalk) it enters none, and makes an item of the call.
func (w *writesWalk) runHanded(n *node, where place, call outsideCall) {
	narrowed := false
	for _, key := range call.keys() {
		if entry, ok := methodsRun[key]; ok {
			narrowed = true
			w.runList(n, where, key, entry.runs)
		}
	}
	if narrowed || len(call.handedTypes) == 0 && len(call.handedInterfaces) == 0 {
		return
	}
	if os.Getenv("CENSUS_DEBUG_HANDED") != "" {
		fmt.Fprintf(os.Stderr, "DEBUG-HANDED mode=%d in=%s call=%s types=%q ifaces=%q\n", w.mode, n.name, call.String(), call.handedTypes, call.handedInterfaces)
	}
	if w.mode == valueWalk {
		if key := "handed " + call.String(); !w.ran[key] {
			w.ran[key] = true
			w.items[n.name+" runs the exported methods of what "+call.String()+" is handed"]++
		}
		return
	}
	site := writeSite{caller: n, at: where, passed: true, byValue: true}
	for _, key := range call.handedTypes {
		w.runExported(n, where, key, site, false)
	}
	for _, names := range call.handedInterfaces {
		for _, key := range w.c.typesHolding(names) {
			w.runExported(n, where, key, site, true)
		}
	}
}

// typesHolding is each type of the module a conversion gives an interface (writeTables.converted)
// whose method set holds each of names, an interface's method names as program.Handed writes them
// ("{Read Write}"), every one for "{}".
func (c *checker) typesHolding(names string) []string {
	if held, read := c.written.holding[names]; read {
		return held
	}
	wanted := strings.Fields(strings.Trim(names, "{}"))
	held := slices.DeleteFunc(slices.Clone(c.written.converted), func(key string) bool {
		methods := c.methodNames(key)
		return methods != nil && slices.ContainsFunc(wanted, func(name string) bool { return !methods[name] })
	})
	c.written.holding[names] = held
	return held
}

// methodNames is the name of each method of the type key ("<path>.<type>"), its pointer's method
// set's, as the pass's packages hold the type, or its package's summary where they hold none,
// which lists each method it keeps (program.Package.Types) and each other one (Package.Unkept,
// Package.Idle); nil where neither holds the package, whose methods the census cannot tell.
func (c *checker) methodNames(key string) map[string]bool {
	if held, read := c.written.names[key]; read {
		return held
	}
	var held map[string]bool
	if named := c.moduleNamed(key); named != nil {
		held = map[string]bool{}
		for selection := range types.NewMethodSet(types.NewPointer(named)).Methods() {
			held[selection.Obj().Name()] = true
		}
	} else if pkg, name := c.typePackage(key); pkg != nil {
		held = map[string]bool{}
		for _, declared := range slices.Concat(pkg.Types, pkg.Generics) {
			if declared.Name != name {
				continue
			}
			for _, method := range declared.Methods {
				held[method.ID[strings.LastIndex(method.ID, ".")+1:]] = true
			}
		}
		for _, listed := range slices.Concat(unkeptNames(pkg), pkg.Idle) {
			if recv, method, ok := strings.Cut(listed, "."); ok && summaryReceiver(recv) == name {
				held[method] = true
			}
		}
	}
	c.written.names[key] = held
	return held
}

// unkeptNames is the name of each function pkg's summary lists as not kept and running calls
// outside the module (program.Package.Unkept).
func unkeptNames(pkg *program.Package) []string {
	names := make([]string, 0, len(pkg.Unkept))
	for _, fn := range pkg.Unkept {
		names = append(names, fn.Name)
	}
	return names
}

// summaryReceiver is recv, a receiver as a summary writes one ("*server", "Set[K]"), as its type's
// name.
func summaryReceiver(recv string) string {
	name, _, _ := strings.Cut(strings.TrimPrefix(recv, "*"), "[")
	return name
}

// typePackage is the summary of the package of the type key ("<path>.<type>"), and the type's name;
// nil where the program holds no such package.
func (c *checker) typePackage(key string) (*program.Package, string) {
	dot := strings.LastIndex(key, ".")
	return c.prog.Package(key[:dot]), key[dot+1:]
}

// moduleNamed is the named type key ("<path>.<type>") as the pass's packages hold it, nil where they
// hold none.
func (c *checker) moduleNamed(key string) *types.Named {
	dot := strings.LastIndex(key, ".")
	pkg := c.typesPackage(key[:dot])
	if pkg == nil {
		return nil
	}
	declared, ok := pkg.Scope().Lookup(key[dot+1:]).(*types.TypeName)
	if !ok {
		return nil
	}
	named, _ := types.Unalias(declared.Type()).(*types.Named)
	if named != nil && types.IsInterface(named) {
		return nil
	}
	return named
}

// runExported enters, at n's call at where through site, each exported method of the type key that
// a value handed to a call outside the module runs, once for each method: a method of the module
// through the gate, where gated marks a type the call is handed as an interface, which a
// conversion gives it; a method of an embedded interface through the interface's implementations
// and as the call of it outside the module it is; and a method of an embedded type outside the
// module as a call outside the module. Where the pass's packages hold no such type, its package's
// summary lists its methods.
func (w *writesWalk) runExported(n *node, where place, key string, site writeSite, gated bool) {
	first := func(name string) bool {
		if !token.IsExported(name) || w.handed[key+"."+name] {
			return false
		}
		w.handed[key+"."+name] = true
		return true
	}
	if methods, held := w.c.exportedMethods(key); held {
		for _, fn := range methods {
			if first(fn.Name()) {
				w.runHandedMethod(n, where, key, fn, site, gated)
			}
		}
		return
	}
	pkg, name := w.c.typePackage(key)
	if pkg == nil {
		return
	}
	for _, declared := range slices.Concat(pkg.Types, pkg.Generics) {
		if declared.Name != name {
			continue
		}
		for _, method := range declared.Methods {
			methodName := method.ID[strings.LastIndex(method.ID, ".")+1:]
			switch {
			case method.Func != 0 && first(methodName):
				if fn := w.c.prog.Function(pkg, method.Func); fn != nil {
					if callee := w.c.nodes[fn]; callee != nil && (fn.Package.Path != apiPath || callee.api) {
						w.gatedEdge(key, callee, site, gated)
					}
				}
			case method.Promoted != "" && first(methodName):
				w.runPromoted(n, where, method.Promoted, methodName, site)
			}
		}
	}
	for _, fn := range pkg.Unkept {
		if recv, method, ok := strings.Cut(fn.Name, "."); ok && summaryReceiver(recv) == name && first(method) {
			w.unkeptCalls(n, where, program.Ref{Path: pkg.Path, Name: fn.Name}, pkg.Name+"."+fn.Name)
		}
	}
}

// exportedMethods is each exported method of the method set of the type key's pointer, as the
// pass's packages hold the type, but one a test file of the pass's package declares, which is no
// method of the program; held is false where they hold no such type.
func (c *checker) exportedMethods(key string) (methods []*types.Func, held bool) {
	if methods, read := c.written.exported[key]; read {
		return methods, methods != nil
	}
	if named := c.moduleNamed(key); named != nil {
		methods = []*types.Func{}
		for selection := range types.NewMethodSet(types.NewPointer(named)).Methods() {
			if fn, ok := selection.Obj().(*types.Func); ok && token.IsExported(fn.Name()) && !strings.HasSuffix(c.pass.Fset.Position(fn.Pos()).Filename, "_test.go") {
				methods = append(methods, fn)
			}
		}
	}
	c.written.exported[key] = methods
	return methods, methods != nil
}

// runHandedMethod enters fn, a method of the method set of the type key's pointer, at n's call at
// where through site (runExported).
func (w *writesWalk) runHandedMethod(n *node, where place, key string, fn *types.Func, site writeSite, gated bool) {
	recv := fn.Signature().Recv()
	switch {
	case recv != nil && types.IsInterface(recv.Type()):
		w.runTypedMethods(site, recv.Type(), fn.Name())
		if fn.Pkg() != nil && !report.InModule(fn.Pkg().Path()) {
			w.outside(n, where, outsideOf(fn), "")
		}
	case fn.Pkg() == nil || !report.InModule(fn.Pkg().Path()):
		w.outside(n, where, outsideOf(fn), "")
	default:
		w.enterDeclared(n, where, fn, func(callee *node) { w.gatedEdge(key, callee, site, gated) })
	}
}

// runPromoted enters name, a method a type of the module takes from the embedded interface
// promoted (types.TypeString's), at n's call at where through site: each implementation of the
// module, and, for an interface outside the module, the call of it outside the module; by its name
// alone where the pass's packages hold no such interface.
func (w *writesWalk) runPromoted(n *node, where place, promoted, name string, site writeSite) {
	dot := strings.LastIndex(promoted, ".")
	if dot > 0 {
		if pkg := w.c.typesPackage(promoted[:dot]); pkg != nil {
			if declared, ok := pkg.Scope().Lookup(promoted[dot+1:]).(*types.TypeName); ok && types.IsInterface(declared.Type()) {
				w.runTypedMethods(site, declared.Type(), name)
				if !report.InModule(pkg.Path()) {
					w.outside(n, where, outsideCall{path: pkg.Path(), recv: declared.Name(), name: name, iface: true}, "")
				}
				return
			}
		}
	}
	w.runNamed(n, where, named(name))
}

// gatedEdge enters callee through site, where gated, once the gate admits key, the type it is a
// method of.
func (w *writesWalk) gatedEdge(key string, callee *node, site writeSite, gated bool) {
	if callee == nil || !w.c.inProduction(callee) {
		return
	}
	if gated && !w.gate.admits([]string{key}) {
		w.gate.hold([]string{key}, heldCall{callee: callee, site: site, judging: w.judging})
		return
	}
	w.edge(callee, site)
}

// convertedTypes is each type of the module of the production closure that a declaration of it
// converts to an interface or gives as a type argument (program.Converted), sorted: the types a
// value a call is handed as an interface can have.
func (c *checker) convertedTypes() []string {
	held := map[string]bool{}
	add := func(keys []string) {
		for _, key := range keys {
			if c.productionPath(key[:strings.LastIndex(key, ".")]) {
				held[key] = true
			}
		}
	}
	for _, keys := range c.converted {
		add(keys)
	}
	for _, keys := range c.declared {
		add(keys)
	}
	return slices.Sorted(maps.Keys(held))
}
