package storesites

import (
	"cmp"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"reflect"
	"slices"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/cfg"
	"golang.org/x/tools/go/types/typeutil"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	register "github.com/sjawhar/envoy/internal/storesites"
)

func obligations(sites []Site) []register.Obligation {
	out := make([]register.Obligation, len(sites))
	for i, site := range sites {
		out[i] = register.Obligation{Function: site.Function, Call: site.Call, Store: site.Store, Folded: site.Folded, Ordinal: site.Ordinal, Verbs: site.Verbs, Role: site.Role, Origin: site.Origin, Runtime: site.Runtime}
	}
	return out
}

// IndexAnalyzer runs the register rule and returns its exact matched source origins at each root.
func IndexAnalyzer(list register.List, roots []string) *analysis.Analyzer {
	analyzer := newAnalyzer(list, roots)
	judge := analyzer.Run
	analyzer.ResultType = reflect.TypeFor[*register.Index]()
	analyzer.Run = func(pass *analysis.Pass) (any, error) {
		if _, err := judge(pass); err != nil {
			return (*register.Index)(nil), err
		}
		if !slices.Contains(roots, pass.Pkg.Path()) {
			return (*register.Index)(nil), nil
		}
		index := &register.Index{Version: register.IndexVersion}
		closure := pass.ResultOf[analyzer.Requires[0]].(*census)
		for _, pkg := range closure.Packages {
			index.Packages = append(index.Packages, pkg.Path)
			var entries []register.Site
			for _, entry := range list.Sites {
				if entry.Package == pkg.Path {
					entries = append(entries, entry)
				}
			}
			matches, _ := register.Match(obligations(pkg.Sites), entries)
			for i, site := range pkg.Sites {
				indexed := register.IndexedSite{Package: pkg.Path, Function: site.Function, Call: site.Call, Origin: site.Origin, Runtime: site.Runtime, Verbs: site.Verbs, Role: site.Role}
				for _, matched := range matches[i] {
					indexed.Keys = append(indexed.Keys, entries[matched].SiteKey)
				}
				index.Sites = append(index.Sites, indexed)
			}
		}
		return index, nil
	}
	return analyzer
}

func (f *finder) runtimeLocations(files []*ast.File) map[token.Pos][]register.Location {
	locations := map[token.Pos][]register.Location{}
	record := func(pos token.Pos, location register.Location) {
		if !slices.ContainsFunc(locations[pos], func(known register.Location) bool { return reflect.DeepEqual(known, location) }) {
			locations[pos] = append(locations[pos], location)
		}
	}
	for fn, decl := range f.decls {
		f.readBindings(decl.Body, fn, nil, func(call *ast.CallExpr, bindings methodBindings) {
			at, _ := report.SiteOf(f.pass, call.Lparen)
			location := register.Location{Path: at.Path, Line: at.Line, EndLine: at.Line}
			record(call.Lparen, location)
			for _, binding := range f.boundMethods(call.Fun, bindings) {
				if binding.origin.IsValid() {
					record(binding.origin, location)
				}
			}
			callee, ok := typeutil.Callee(f.pass.TypesInfo, call).(*types.Func)
			if !ok {
				return
			}
			for _, forwarded := range f.callbackCalls(callee.Origin(), nil) {
				argument := forwarded.Parameter
				if selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
					if selection := f.pass.TypesInfo.Selections[selector]; selection != nil && selection.Kind() == types.MethodExpr {
						argument++
					}
				}
				if argument >= len(call.Args) {
					continue
				}
				for _, binding := range f.boundMethods(call.Args[argument], bindings) {
					if binding.origin.IsValid() {
						forward := location
						forward.Invoked = forwarded.Frames
						record(binding.origin, forward)
					}
				}
			}
		})
	}
	for _, file := range files {
		for _, decl := range file.Decls {
			if gen, ok := decl.(*ast.GenDecl); ok {
				ast.Inspect(gen, func(node ast.Node) bool {
					if call, ok := node.(*ast.CallExpr); ok {
						at, _ := report.SiteOf(f.pass, call.Lparen)
						record(call.Lparen, register.Location{Path: at.Path, Line: at.Line, EndLine: at.Line})
					}
					return true
				})
			}
		}
	}
	return locations
}

type methodBinding struct {
	origin    token.Pos
	parameter *types.Var
}

type methodBindings map[types.Object][]methodBinding

func (f *finder) boundMethods(expr ast.Expr, bindings methodBindings) []methodBinding {
	switch expr := ast.Unparen(expr).(type) {
	case *ast.Ident:
		object := f.pass.TypesInfo.ObjectOf(expr)
		if _, ok := object.(*types.Func); ok {
			return []methodBinding{{origin: expr.Pos()}}
		}
		return bindings[object]
	case *ast.SelectorExpr:
		if _, ok := f.pass.TypesInfo.Uses[expr.Sel].(*types.Func); ok {
			return []methodBinding{{origin: expr.Sel.Pos()}}
		}
	case *ast.IndexExpr:
		return f.boundMethods(expr.X, bindings)
	case *ast.IndexListExpr:
		return f.boundMethods(expr.X, bindings)
	}
	return nil
}

func (f *finder) readBindings(body *ast.BlockStmt, fn *types.Func, initial methodBindings, observe func(*ast.CallExpr, methodBindings)) {
	entry := maps.Clone(initial)
	if entry == nil {
		entry = methodBindings{}
	}
	if fn != nil {
		for i := range fn.Signature().Params().Len() {
			parameter := fn.Signature().Params().At(i)
			entry[parameter] = []methodBinding{{parameter: parameter}}
		}
	}
	graph := cfg.New(body, func(call *ast.CallExpr) bool {
		builtin, ok := typeutil.Callee(f.pass.TypesInfo, call).(*types.Builtin)
		return !ok || builtin.Name() != "panic"
	})
	before, after := make([]methodBindings, len(graph.Blocks)), make([]methodBindings, len(graph.Blocks))
	transfer := func(block *cfg.Block, values methodBindings, emit bool) methodBindings {
		values = maps.Clone(values)
		if values == nil {
			values = methodBindings{}
		}
		for _, node := range block.Nodes {
			if emit {
				ast.Inspect(node, func(node ast.Node) bool {
					switch node := node.(type) {
					case *ast.FuncLit:
						f.readBindings(node.Body, nil, values, observe)
						return false
					case *ast.CallExpr:
						observe(node, values)
					}
					return true
				})
			}
			var left, right []ast.Expr
			switch node := node.(type) {
			case *ast.AssignStmt:
				left, right = node.Lhs, node.Rhs
			case *ast.ValueSpec:
				for _, name := range node.Names {
					left = append(left, name)
				}
				right = node.Values
			}
			bound := make([][]methodBinding, len(left))
			for i := range left {
				if len(left) == len(right) {
					bound[i] = slices.Clone(f.boundMethods(right[i], values))
				}
			}
			for i, expr := range left {
				if id, ok := expr.(*ast.Ident); ok {
					values[f.pass.TypesInfo.ObjectOf(id)] = bound[i]
				}
			}
		}
		return values
	}
	for changed := true; changed; {
		changed = false
		for _, block := range graph.Blocks {
			if !block.Live {
				continue
			}
			in := methodBindings{}
			merge := func(values methodBindings) {
				for object, bindings := range values {
					for _, binding := range bindings {
						if !slices.Contains(in[object], binding) {
							in[object] = append(in[object], binding)
						}
					}
				}
			}
			if block.Index == 0 {
				merge(entry)
			}
			for _, predecessor := range graph.Blocks {
				if predecessor.Live && slices.Contains(predecessor.Succs, block) {
					merge(after[predecessor.Index])
				}
			}
			for object := range in {
				slices.SortFunc(in[object], func(a, b methodBinding) int {
					var first, second token.Pos
					if a.parameter != nil {
						first = a.parameter.Pos()
					}
					if b.parameter != nil {
						second = b.parameter.Pos()
					}
					return cmp.Or(cmp.Compare(a.origin, b.origin), cmp.Compare(first, second))
				})
			}
			out := transfer(block, in, false)
			if !reflect.DeepEqual(after[block.Index], out) {
				after[block.Index], changed = out, true
			}
			before[block.Index] = in
		}
	}
	for _, block := range graph.Blocks {
		if block.Live {
			transfer(block, before[block.Index], true)
		}
	}
}

type callbackInvocation struct {
	Parameter int
	Frames    []register.Invocation
}

func (f *finder) callbackCalls(fn *types.Func, visiting map[*types.Func]bool) []callbackInvocation {
	if known, complete := f.callbacks[fn]; complete {
		return known
	}
	callable := false
	for i := range fn.Signature().Params().Len() {
		if _, ok := fn.Signature().Params().At(i).Type().Underlying().(*types.Signature); ok {
			callable = true
			break
		}
	}
	if !callable {
		f.callbacks[fn] = nil
		return nil
	}
	decl := f.decls[fn]
	if decl == nil {
		var fact funcFact
		if fn.Pkg() != nil && report.InModule(fn.Pkg().Path()) && f.pass.ImportObjectFact(fn, &fact) {
			f.callbacks[fn] = fact.Invocations
			return fact.Invocations
		}
		f.callbacks[fn] = nil
		return nil
	}
	if _, active := visiting[fn]; active {
		for active := range visiting {
			visiting[active] = false
		}
		return nil
	}
	if visiting == nil {
		visiting = map[*types.Func]bool{}
	}
	visiting[fn] = true
	defer delete(visiting, fn)
	var calls []callbackInvocation
	f.readBindings(decl.Body, fn, nil, func(call *ast.CallExpr, bindings methodBindings) {
		at, _ := report.SiteOf(f.pass, call.Lparen)
		frame := register.Invocation{Package: f.pass.Pkg.Path(), Function: functionName(decl), Path: at.Path, Line: at.Line, EndLine: at.Line}
		add := func(binding methodBinding, frames []register.Invocation) {
			if binding.parameter == nil {
				return
			}
			for i := range fn.Signature().Params().Len() {
				if fn.Signature().Params().At(i) == binding.parameter {
					invocation := callbackInvocation{Parameter: i, Frames: frames}
					if !slices.ContainsFunc(calls, func(known callbackInvocation) bool { return reflect.DeepEqual(known, invocation) }) {
						calls = append(calls, invocation)
					}
				}
			}
		}
		for _, binding := range f.boundMethods(call.Fun, bindings) {
			add(binding, []register.Invocation{frame})
		}
		callee, ok := typeutil.Callee(f.pass.TypesInfo, call).(*types.Func)
		if !ok {
			return
		}
		for _, forwarded := range f.callbackCalls(callee.Origin(), visiting) {
			argument := forwarded.Parameter
			if selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
				if selection := f.pass.TypesInfo.Selections[selector]; selection != nil && selection.Kind() == types.MethodExpr {
					argument++
				}
			}
			if argument < len(call.Args) {
				for _, binding := range f.boundMethods(call.Args[argument], bindings) {
					add(binding, append(slices.Clone(forwarded.Frames), frame))
				}
			}
		}
	})
	if visiting[fn] {
		f.callbacks[fn] = calls
	}
	return calls
}
