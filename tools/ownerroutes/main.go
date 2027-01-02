// reach <dir of packages/envoy> <rule text>...: for each owner rule, the route files whose code can reach a use of it and that do not name it.
package main

import (
	"fmt"
	"go/constant"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
)

func main() {
	cfg := &packages.Config{Mode: packages.LoadAllSyntax, Dir: os.Args[1]}
	pkgs, err := packages.Load(cfg, "./internal/dispatch/api/...")
	if err != nil {
		panic(err)
	}
	if packages.PrintErrors(pkgs) > 0 {
		os.Exit(2)
	}
	prog, _ := ssautil.AllPackages(pkgs, ssa.InstantiateGenerics)
	prog.Build()
	funcs := ssautil.AllFunctions(prog)
	ours := func(p *types.Package) bool { return p != nil && strings.Contains(p.Path(), "/internal/dispatch") }
	pkgOf := func(f *ssa.Function) *types.Package {
		for f.Parent() != nil {
			f = f.Parent()
		}
		if f.Pkg != nil {
			return f.Pkg.Pkg
		}
		if o := f.Origin(); o != nil && o.Pkg != nil {
			return o.Pkg.Pkg
		}
		if f.Object() != nil {
			return f.Object().Pkg()
		}
		return nil
	}
	file := func(f *ssa.Function) string {
		for g := f; g != nil; g = g.Parent() {
			if g.Pos().IsValid() {
				return prog.Fset.Position(g.Pos()).Filename
			}
		}
		return ""
	}
	isRoute := func(f *ssa.Function) bool { return strings.HasPrefix(filepath.Base(file(f)), "route_") }
	var concrete []types.Type
	for _, t := range prog.RuntimeTypes() {
		if n, ok := types.Unalias(deref(t)).(*types.Named); ok && ours(n.Obj().Pkg()) && !types.IsInterface(t) {
			concrete = append(concrete, t)
		}
	}
	ruleOf := func(op ssa.Value) string {
		if v, ok := op.(*ssa.Const); ok && v.Value != nil && v.Value.Kind() == constant.String && strings.HasSuffix(v.Type().String(), "ownerrule.Rule") {
			return constant.StringVal(v.Value)
		}
		return ""
	}
	named0 := func(t types.Type) *types.TypeName {
		if n, ok := types.Unalias(deref(t)).(*types.Named); ok {
			return n.Obj()
		}
		return nil
	}
	recvOf := func(f *ssa.Function) *types.TypeName {
		if f.Signature.Recv() == nil {
			return nil
		}
		return named0(f.Signature.Recv().Type())
	}
	// A type that is a Queryer itself and names a rule in its methods: whoever makes one uses the rule, and a call through the interface does not.
	wrappers := map[*types.TypeName]string{}
	for f := range funcs {
		top := f
		for top.Parent() != nil {
			top = top.Parent()
		}
		t := recvOf(top)
		if t == nil || !ours(pkgOf(f)) || (top.Name() != "Query" && top.Name() != "QueryRow") {
			continue
		}
		for _, b := range f.Blocks {
			for _, in := range b.Instrs {
				for _, op := range in.Operands(nil) {
					if rule := ruleOf(*op); rule != "" {
						wrappers[t] = rule
					}
				}
			}
		}
	}
	for t, rule := range wrappers {
		fmt.Printf("wrapper %s: %q\n", t.Name(), rule)
	}
	impls := map[string][]*ssa.Function{}
	resolve := func(c *ssa.CallCommon) []*ssa.Function {
		id := c.Value.Type().String() + "." + c.Method.Name()
		if found, ok := impls[id]; ok {
			return found
		}
		var found []*ssa.Function
		iface := c.Value.Type().Underlying()
		i, ok := iface.(*types.Interface)
		if ok {
			for _, t := range concrete {
				if _, wraps := wrappers[named0(t)]; !wraps && types.Implements(t, i) {
					if sel := prog.MethodSets.MethodSet(t).Lookup(c.Method.Pkg(), c.Method.Name()); sel != nil {
						if m := prog.MethodValue(sel); m != nil {
							found = append(found, m)
						}
					}
				}
			}
		}
		impls[id] = found
		return found
	}
	edges := map[*ssa.Function][]*ssa.Function{}
	uses := map[string]map[*ssa.Function]bool{}
	use := func(rule string, f *ssa.Function) {
		if uses[rule] == nil {
			uses[rule] = map[*ssa.Function]bool{}
		}
		uses[rule][f] = true
	}
	named := map[string]map[string]bool{}
	for _, pkg := range pkgs {
		for id, obj := range pkg.TypesInfo.Uses {
			name := prog.Fset.Position(id.Pos()).Filename
			rule, ok := obj.(*types.Const)
			if !ok || !strings.HasPrefix(filepath.Base(name), "route_") || rule.Val().Kind() != constant.String || !strings.HasSuffix(rule.Type().String(), "ownerrule.Rule") {
				continue
			}
			text := constant.StringVal(rule.Val())
			if named[text] == nil {
				named[text] = map[string]bool{}
			}
			named[text][name] = true
		}
	}
	for f := range funcs {
		if !ours(pkgOf(f)) || f.Name() == "init" && f.Synthetic != "" {
			continue
		}
		edges[f] = append(edges[f], f.AnonFuncs...)
		for _, b := range f.Blocks {
			for _, in := range b.Instrs {
				if call, ok := in.(ssa.CallInstruction); ok && call.Common().IsInvoke() {
					edges[f] = append(edges[f], resolve(call.Common())...)
				}
				if made, ok := in.(*ssa.MakeInterface); ok {
					if rule, wraps := wrappers[named0(made.X.Type())]; wraps {
						use(rule, f)
					}
				}
				for _, op := range in.Operands(nil) {
					switch v := (*op).(type) {
					case *ssa.Function:
						if rule, wraps := wrappers[recvOf(v)]; wraps {
							use(rule, f)
							continue
						}
						edges[f] = append(edges[f], v)
					case *ssa.Const:
						if v.Value != nil && v.Value.Kind() == constant.String && strings.HasSuffix(v.Type().String(), "ownerrule.Rule") {
							rule := constant.StringVal(v.Value)
							if !isRoute(f) {
								if uses[rule] == nil {
									uses[rule] = map[*ssa.Function]bool{}
								}
								uses[rule][f] = true
							}
						}
					}
				}
			}
		}
	}
	roots := map[string][]*ssa.Function{}
	for f := range funcs {
		if ours(pkgOf(f)) && isRoute(f) && f.Name() != "init" {
			roots[file(f)] = append(roots[file(f)], f)
		}
	}
	files := make([]string, 0, len(roots))
	for r := range roots {
		files = append(files, r)
	}
	sort.Strings(files)
	fmt.Printf("%d route files, %d functions, %d concrete types\n", len(files), len(edges), len(concrete))
	routed := map[*ssa.Function]bool{}
	var walk []*ssa.Function
	for _, r := range files {
		walk = append(walk, roots[r]...)
	}
	for len(walk) > 0 {
		f := walk[len(walk)-1]
		walk = walk[:len(walk)-1]
		if !routed[f] {
			routed[f] = true
			walk = append(walk, edges[f]...)
		}
	}
	for _, rule := range os.Args[2:] {
		place, via := strings.CutPrefix(rule, "via:")
		if via {
			uses[rule], named[rule] = map[*ssa.Function]bool{}, named[os.Args[2]]
			for f := range edges {
				if short(f.String()) == place {
					uses[rule][f] = true
				}
			}
		}
		var at []string
		for f := range uses[rule] {
			at = append(at, f.String())
		}
		sort.Strings(at)
		fmt.Printf("\n== %q: %d uses, named in %d route files\n", rule, len(at), len(named[rule]))
		for _, a := range at {
			fmt.Println("  use", short(a))
		}
		reached := 0
		for _, r := range files {
			from := map[*ssa.Function]*ssa.Function{}
			queue := append([]*ssa.Function{}, roots[r]...)
			for _, q := range queue {
				from[q] = nil
			}
			var hit *ssa.Function
			for len(queue) > 0 && hit == nil {
				f := queue[0]
				queue = queue[1:]
				if uses[rule][f] {
					hit = f
					break
				}
				for _, g := range edges[f] {
					if _, seen := from[g]; !seen {
						from[g] = f
						queue = append(queue, g)
					}
				}
			}
			if hit != nil {
				reached++
				if via {
					fmt.Println("  route", filepath.Base(r), "declares it:", named[rule][r])
				}
			} else if via {
				continue
			}
			if (hit != nil) != named[rule][r] {
				if hit == nil {
					fmt.Println("  NAMED, NOT REACHED", filepath.Base(r))
					continue
				}
				var path []string
				for f := hit; f != nil; f = from[f] {
					path = append([]string{short(f.String())}, path...)
				}
				fmt.Println("  MISSING", filepath.Base(r), "\n      ", strings.Join(path, " > "))
			}
		}
		fmt.Printf("  reached by %d route files\n", reached)
		back := map[*ssa.Function][]*ssa.Function{}
		for f, to := range edges {
			for _, g := range to {
				back[g] = append(back[g], f)
			}
		}
		reaches, next := map[*ssa.Function]bool{}, []*ssa.Function{}
		for f := range uses[rule] {
			next = append(next, f)
		}
		for len(next) > 0 {
			f := next[len(next)-1]
			next = next[:len(next)-1]
			if !reaches[f] {
				reaches[f] = true
				next = append(next, back[f]...)
			}
		}
		var outside []string
		for f := range edges {
			if routed[f] {
				continue
			}
			for _, b := range f.Blocks {
				for _, in := range b.Instrs {
					var callee ssa.Value
					if call, ok := in.(ssa.CallInstruction); ok {
						callee = call.Common().Value
					}
					for _, op := range in.Operands(nil) {
						v, ok := (*op).(*ssa.Function)
						if ok && reaches[v] && !routed[v] && v.Parent() != f && *op != callee {
							outside = append(outside, short(f.String())+" hands on "+short(v.String()))
						}
					}
				}
			}
		}
		sort.Strings(outside)
		for _, line := range slices.Compact(outside) {
			fmt.Println("  VALUE", line)
		}
		var top []string
		for f := range reaches {
			if !routed[f] && len(back[f]) == 0 && !isRoute(f) && f.Synthetic == "" {
				top = append(top, short(f.String()))
			}
		}
		sort.Strings(top)
		fmt.Println("  starts outside the routes:", strings.Join(top, ", "))
	}
}

func deref(t types.Type) types.Type {
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		return p.Elem()
	}
	return t
}

func short(s string) string {
	s = strings.ReplaceAll(s, "github.com/sjawhar/envoy/internal/dispatch/", "")
	return strings.ReplaceAll(s, "github.com/sjawhar/envoy/", "")
}
