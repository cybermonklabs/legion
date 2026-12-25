package capabilitycensus

import (
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

func (w *writesWalk) runHanded(n *node, where place, call outsideCall) bool {
	handed := len(call.handedTypes) > 0 || len(call.handedInterfaces) > 0
	only := w.argumentsOnly(call)
	narrowed := false
	for _, key := range call.keys() {
		entry, ok := methodsRun[key]
		if !ok {
			continue
		}
		narrowed = true
		if handed || !only {
			w.runList(n, where, key, entry.runs)
		}
		if entry.field != "" {
			w.runStored(n, where, call, entry.field)
		}
	}
	if narrowed {
		return only
	}
	if !handed {
		return true
	}
	if w.mode == valueWalk {
		if key := "handed " + call.String(); !w.ran[key] {
			w.ran[key] = true
			w.items[n.name+" runs the exported methods of what "+call.String()+" is handed"]++
		}
		return true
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
	return true
}

func (w *writesWalk) argumentsOnly(call outsideCall) bool {
	if w.mode == valueWalk || call.recv != "" || call.value {
		return false
	}
	met := false
	for _, key := range call.keys() {
		if entry, narrowed := methodsRun[key]; narrowed {
			if !entry.arguments {
				return false
			}
			met = true
		}
	}
	return met
}

func (w *writesWalk) runStored(n *node, where place, call outsideCall, field string) {
	if _, _, _, written := w.c.prog.StoredIn(field); !written {
		return
	}
	got := w.c.storedFuncs(field, false, map[any]bool{})
	site := writeSite{caller: n, at: where, passed: true}
	for _, fn := range got.fns {
		w.edge(fn, site)
	}
	for _, name := range got.unkept {
		w.unkeptValue(n, where, name)
	}
	if got.unread || len(got.seams) > 0 {
		w.report(n, where, "it calls "+call.String()+", which runs the func "+field+" holds, and a store of "+field+" is one the census cannot follow"+
			because(got.reasons)+", so the walk of the capability route's writes cannot judge what it runs",
			"store only functions the program names there, or move the call out of the judge's path")
	}
}

func (c *checker) typesHolding(names string) []string {
	if held, read := c.written.holding[names]; read {
		return held
	}
	wanted := strings.Fields(strings.Trim(names, "{}"))
	held := slices.DeleteFunc(slices.Clone(c.written.converted), func(key string) bool {
		methods := c.methodsOf(key).names
		return methods != nil && slices.ContainsFunc(wanted, func(name string) bool { return !methods[name] })
	})
	c.written.holding[names] = held
	return held
}

type typeMethods struct {
	names    map[string]bool
	exported []*types.Func
}

func (c *checker) methodsOf(key string) typeMethods {
	if methods, read := c.written.methods[key]; read {
		return methods
	}
	var methods typeMethods
	if named := c.moduleNamed(key); named != nil {
		methods = typeMethods{names: map[string]bool{}, exported: []*types.Func{}}
		for selection := range types.NewMethodSet(types.NewPointer(named)).Methods() {
			methods.names[selection.Obj().Name()] = true
			if fn, ok := selection.Obj().(*types.Func); ok && token.IsExported(fn.Name()) && !strings.HasSuffix(c.pass.Fset.Position(fn.Pos()).Filename, "_test.go") {
				methods.exported = append(methods.exported, fn)
			}
		}
	} else if pkg, name := c.typePackage(key); pkg != nil {
		methods.names = map[string]bool{}
		for _, declared := range slices.Concat(pkg.Types, pkg.Generics) {
			if declared.Name != name {
				continue
			}
			for _, method := range declared.Methods {
				methods.names[method.ID[strings.LastIndex(method.ID, ".")+1:]] = true
			}
		}
		for _, listed := range slices.Concat(unkeptNames(pkg), pkg.Idle) {
			if recv, method, ok := strings.Cut(listed, "."); ok && summaryReceiver(recv) == name {
				methods.names[method] = true
			}
		}
	}
	c.written.methods[key] = methods
	return methods
}

func unkeptNames(pkg *program.Package) []string {
	names := make([]string, 0, len(pkg.Unkept))
	for _, fn := range pkg.Unkept {
		names = append(names, fn.Name)
	}
	return names
}

func summaryReceiver(recv string) string {
	name, _, _ := strings.Cut(strings.TrimPrefix(recv, "*"), "[")
	return name
}

func (c *checker) typePackage(key string) (*program.Package, string) {
	dot := strings.LastIndex(key, ".")
	return c.prog.Package(key[:dot]), key[dot+1:]
}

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

func (w *writesWalk) runExported(n *node, where place, key string, site writeSite, gated bool) {
	first := func(name string) bool {
		if !token.IsExported(name) || w.handed[key+"."+name] {
			return false
		}
		w.handed[key+"."+name] = true
		return true
	}
	if methods := w.c.methodsOf(key).exported; methods != nil {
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
