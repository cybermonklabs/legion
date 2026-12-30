package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

type listed struct {
	ImportPath, Dir, Export string
	GoFiles, CgoFiles       []string
	ImportMap               map[string]string
	Deps                    []string
}

type node struct {
	name  string
	edges map[any]bool
	rules map[string]bool
}

type route struct {
	Name, File string
	Declared   []string
	Needs      map[string][]use
}
type use struct {
	Function string
	Path     []string
}

type graph struct {
	fset      *token.FileSet
	pkgs      map[string]*types.Package
	infos     map[*types.Package]*types.Info
	files     map[*types.Package][]*ast.File
	nodes     map[any]*node
	rule      types.Type
	open      []string
	named     []*types.Named
	ifaceSeen map[*types.Func]bool
	routes    []*pending
}
type pending struct {
	name, file string
	declared   *node
	roots      *node
}

func (g *graph) node(key any, name string) *node {
	n := g.nodes[key]
	if n == nil {
		n = &node{name: name, edges: map[any]bool{}, rules: map[string]bool{}}
		g.nodes[key] = n
	}
	return n
}

func funcName(f *types.Func) string {
	pkg := ""
	if f.Pkg() != nil {
		pkg = f.Pkg().Path()
	}
	recv := f.Type().(*types.Signature).Recv()
	if recv == nil {
		return pkg + "." + f.Name()
	}
	t, star := recv.Type(), false
	if p, ok := t.(*types.Pointer); ok {
		t, star = p.Elem(), true
	}
	name := t.String()
	if n, ok := t.(*types.Named); ok {
		name = n.Obj().Name()
	}
	if star {
		return pkg + ".(*" + name + ")." + f.Name()
	}
	return pkg + "." + name + "." + f.Name()
}

func holdsFunc(t types.Type, depth int) bool {
	if depth > 4 {
		return false
	}
	switch u := t.Underlying().(type) {
	case *types.Signature:
		return true
	case *types.Slice:
		return holdsFunc(u.Elem(), depth+1)
	case *types.Array:
		return holdsFunc(u.Elem(), depth+1)
	case *types.Map:
		return holdsFunc(u.Elem(), depth+1)
	case *types.Pointer:
		return holdsFunc(u.Elem(), depth+1)
	case *types.Chan:
		return holdsFunc(u.Elem(), depth+1)
	}
	return false
}

func isRule(g *graph, t types.Type) bool { return g.rule != nil && types.Identical(t, g.rule) }

// mentions adds to n every function, package variable, function field and rule that the tree names.
func (g *graph) mentions(info *types.Info, n *node, tree ast.Node, skip map[ast.Node]bool) {
	ast.Inspect(tree, func(at ast.Node) bool {
		if at == nil || skip[at] {
			return false
		}
		id, ok := at.(*ast.Ident)
		if !ok {
			return true
		}
		switch o := info.Uses[id].(type) {
		case *types.Const:
			if isRule(g, o.Type()) {
				n.rules[o.Name()] = true
			}
		case *types.Func:
			f := o.Origin()
			n.edges[f] = true
			if r := f.Type().(*types.Signature).Recv(); r != nil && types.IsInterface(r.Type()) {
				g.ifaceSeen[f] = true
			}
		case *types.Var:
			v := o.Origin()
			if v.IsField() {
				if holdsFunc(v.Type(), 0) {
					n.edges[v] = true
				}
			} else if v.Pkg() != nil && v.Parent() == v.Pkg().Scope() {
				n.edges[v] = true
			}
		}
		return true
	})
}

func (g *graph) assigned(info *types.Info, target ast.Expr) *types.Var {
	switch t := ast.Unparen(target).(type) {
	case *ast.SelectorExpr:
		if v, ok := info.Uses[t.Sel].(*types.Var); ok {
			return v.Origin()
		}
	case *ast.Ident:
		if v, ok := info.Uses[t].(*types.Var); ok {
			return v.Origin()
		}
	case *ast.IndexExpr:
		return g.assigned(info, t.X)
	case *ast.StarExpr:
		return g.assigned(info, t.X)
	}
	return nil
}

func (g *graph) stores(info *types.Info, v *types.Var, value ast.Expr) {
	if v == nil || !holdsFunc(v.Type(), 0) {
		return
	}
	global := v.Pkg() != nil && v.Parent() == v.Pkg().Scope()
	if !v.IsField() && !global {
		return
	}
	n := g.node(v, "value "+v.Name()+" at "+g.at(v.Pos()))
	g.mentions(info, n, value, nil)
	if id, ok := ast.Unparen(value).(*ast.Ident); ok {
		if local, ok := info.Uses[id].(*types.Var); ok && !local.IsField() && local.Pkg() != nil && local.Parent() != local.Pkg().Scope() {
			g.open = append(g.open, fmt.Sprintf("%s = %s at %s", v.Name(), id.Name, g.at(value.Pos())))
		}
	}
}

func (g *graph) at(p token.Pos) string {
	at := g.fset.Position(p)
	i := strings.Index(at.Filename, "/internal/")
	if i < 0 {
		i = -1
	}
	return fmt.Sprintf("%s:%d", at.Filename[i+1:], at.Line)
}

func text(info *types.Info, e ast.Expr) string {
	if tv, ok := info.Types[e]; ok && tv.Value != nil && tv.Value.Kind() == constant.String {
		return constant.StringVal(tv.Value)
	}
	return ""
}

var rowTypes = map[string]bool{"RouteRow": true, "RouteDecl": true}

func (g *graph) row(info *types.Info, lit *ast.CompositeLit) bool {
	named, ok := types.Unalias(info.TypeOf(lit)).(*types.Named)
	if !ok || !rowTypes[named.Obj().Name()] {
		return false
	}
	p := &pending{file: g.at(lit.Pos()), declared: &node{edges: map[any]bool{}, rules: map[string]bool{}}, roots: &node{edges: map[any]bool{}, rules: map[string]bool{}}}
	method, pattern := "", ""
	for _, e := range lit.Elts {
		kv, ok := e.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		key := kv.Key.(*ast.Ident).Name
		switch key {
		case "Method":
			method = text(info, kv.Value)
		case "Pattern":
			pattern = text(info, kv.Value)
		case "OwnerRules":
			g.mentions(info, p.declared, kv.Value, nil)
		default:
			g.mentions(info, p.roots, kv.Value, nil)
		}
	}
	p.name = method + " " + pattern
	g.routes = append(g.routes, p)
	return true
}

func (g *graph) file(info *types.Info, f *ast.File) {
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			o, ok := info.Defs[d.Name].(*types.Func)
			if !ok || d.Body == nil {
				continue
			}
			g.mentions(info, g.node(o, funcName(o)), d.Body, nil)
		case *ast.GenDecl:
			for _, s := range d.Specs {
				vs, ok := s.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, name := range vs.Names {
					v, ok := info.Defs[name].(*types.Var)
					if !ok {
						continue
					}
					n := g.node(v, "value "+v.Pkg().Path()+"."+v.Name())
					if len(vs.Values) == len(vs.Names) {
						g.mentions(info, n, vs.Values[i], nil)
					} else {
						for _, value := range vs.Values {
							g.mentions(info, n, value, nil)
						}
					}
				}
			}
		}
	}
	ast.Inspect(f, func(at ast.Node) bool {
		switch at := at.(type) {
		case *ast.CompositeLit:
			g.row(info, at)
			t := info.TypeOf(at)
			if p, ok := t.Underlying().(*types.Pointer); ok {
				t = p.Elem()
			}
			st, ok := t.Underlying().(*types.Struct)
			if !ok {
				return true
			}
			for i, e := range at.Elts {
				if kv, ok := e.(*ast.KeyValueExpr); ok {
					if key, ok := kv.Key.(*ast.Ident); ok {
						if v, ok := info.Uses[key].(*types.Var); ok {
							g.stores(info, v.Origin(), kv.Value)
						}
					}
				} else if i < st.NumFields() {
					g.stores(info, st.Field(i).Origin(), e)
				}
			}
		case *ast.AssignStmt:
			for i, target := range at.Lhs {
				value := at.Rhs[0]
				if len(at.Rhs) == len(at.Lhs) {
					value = at.Rhs[i]
				}
				g.stores(info, g.assigned(info, target), value)
			}
		}
		return true
	})
}

func (g *graph) interfaces() {
	for f := range g.ifaceSeen {
		face := f.Type().(*types.Signature).Recv().Type()
		under, ok := face.Underlying().(*types.Interface)
		if !ok {
			continue
		}
		n := g.node(f, funcName(f))
		for _, t := range g.named {
			if types.IsInterface(t) {
				continue
			}
			for _, recv := range []types.Type{t, types.NewPointer(t)} {
				if t.TypeParams().Len() == 0 {
					if named, ok := face.(*types.Named); ok && named.TypeParams().Len() > 0 {
						if o, _, _ := types.LookupFieldOrMethod(recv, false, f.Pkg(), f.Name()); o == nil {
							continue
						}
					} else if !types.Implements(recv, under) {
						continue
					}
				}
				if o, _, _ := types.LookupFieldOrMethod(recv, false, f.Pkg(), f.Name()); o != nil {
					if m, ok := o.(*types.Func); ok {
						n.edges[m.Origin()] = true
					}
				}
			}
		}
	}
}

func (g *graph) reach(start *node) map[string][]use {
	type step struct {
		n    *node
		from *step
	}
	queue := []*step{{n: start}}
	seen := map[*node]bool{start: true}
	needs := map[string][]use{}
	for len(queue) > 0 {
		s := queue[0]
		queue = queue[1:]
		for rule := range s.n.rules {
			var path []string
			for at := s; at != nil && at.n != start; at = at.from {
				path = append(path, at.n.name)
			}
			slices.Reverse(path)
			needs[rule] = append(needs[rule], use{Function: s.n.name, Path: path})
		}
		next := make([]*node, 0, len(s.n.edges))
		for key := range s.n.edges {
			if to := g.nodes[key]; to != nil && !seen[to] {
				seen[to] = true
				next = append(next, to)
			}
		}
		sort.Slice(next, func(i, j int) bool { return next[i].name < next[j].name })
		for _, to := range next {
			queue = append(queue, &step{n: to, from: s})
		}
	}
	return needs
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func main() {
	module, ruleType, out := os.Args[1], os.Args[2], os.Args[3]
	cmd := exec.Command("go", append([]string{"list", "-export", "-deps", "-json=ImportPath,Dir,Export,GoFiles,CgoFiles,ImportMap,Deps"}, os.Args[4:]...)...)
	cmd.Stderr = os.Stderr
	pipe, err := cmd.StdoutPipe()
	must(err)
	must(cmd.Start())
	var order []*listed
	exports := map[string]string{}
	for d := json.NewDecoder(pipe); ; {
		p := &listed{}
		if err := d.Decode(p); err == io.EOF {
			break
		} else {
			must(err)
		}
		order = append(order, p)
		exports[p.ImportPath] = p.Export
	}
	must(cmd.Wait())
	g := &graph{fset: token.NewFileSet(), pkgs: map[string]*types.Package{}, infos: map[*types.Package]*types.Info{}, files: map[*types.Package][]*ast.File{},
		nodes: map[any]*node{}, ifaceSeen: map[*types.Func]bool{}}
	gc := importer.ForCompiler(g.fset, "gc", func(path string) (io.ReadCloser, error) {
		if exports[path] == "" {
			return nil, fmt.Errorf("no export data of %s", path)
		}
		return os.Open(exports[path])
	})
	source := 0
	for _, p := range order {
		if p.ImportPath != module && !strings.HasPrefix(p.ImportPath, module+"/") {
			continue
		}
		if len(p.CgoFiles) > 0 {
			fmt.Fprintln(os.Stderr, "cgo, read from its export data:", p.ImportPath)
			continue
		}
		var files []*ast.File
		for _, name := range p.GoFiles {
			f, err := parser.ParseFile(g.fset, filepath.Join(p.Dir, name), nil, parser.SkipObjectResolution)
			must(err)
			files = append(files, f)
		}
		info := &types.Info{Uses: map[*ast.Ident]types.Object{}, Defs: map[*ast.Ident]types.Object{}, Types: map[ast.Expr]types.TypeAndValue{}}
		conf := types.Config{Importer: lookup(func(path string) (*types.Package, error) {
			if to := p.ImportMap[path]; to != "" {
				path = to
			}
			if own := g.pkgs[path]; own != nil {
				return own, nil
			}
			return gc.Import(path)
		})}
		pkg, err := conf.Check(p.ImportPath, g.fset, files, info)
		must(err)
		g.pkgs[p.ImportPath], g.infos[pkg], g.files[pkg] = pkg, info, files
		source++
		if i := strings.LastIndex(ruleType, "."); ruleType[:i] == p.ImportPath {
			g.rule = pkg.Scope().Lookup(ruleType[i+1:]).Type()
		}
		for _, o := range info.Defs {
			if t, ok := o.(*types.TypeName); ok && !t.IsAlias() {
				if n, ok := t.Type().(*types.Named); ok {
					g.named = append(g.named, n)
				}
			}
		}
	}
	for pkg, files := range g.files {
		for _, f := range files {
			g.file(g.infos[pkg], f)
		}
	}
	g.interfaces()
	for _, cut := range strings.Fields(os.Getenv("ZZROUTES_CUT")) {
		found := false
		for _, n := range g.nodes {
			if strings.HasSuffix(n.name, cut) {
				found = true
				n.edges, n.rules = nil, nil
			}
		}
		if !found {
			must(fmt.Errorf("no function ends with %s", cut))
		}
	}
	answer := struct {
		Packages  int
		Functions map[string][]string
		Routes    []route
		Open      []string
	}{Packages: source, Functions: map[string][]string{}}
	for _, n := range g.nodes {
		for rule := range n.rules {
			answer.Functions[n.name] = append(answer.Functions[n.name], rule)
		}
		sort.Strings(answer.Functions[n.name])
		if len(answer.Functions[n.name]) == 0 {
			delete(answer.Functions, n.name)
		}
	}
	for _, p := range g.routes {
		declared := map[string]bool{}
		for rule := range g.reach(p.declared) {
			declared[rule] = true
		}
		r := route{Name: p.name, File: p.file, Needs: g.reach(p.roots)}
		for rule := range declared {
			r.Declared = append(r.Declared, rule)
		}
		sort.Strings(r.Declared)
		answer.Routes = append(answer.Routes, r)
	}
	sort.Slice(answer.Routes, func(i, j int) bool { return answer.Routes[i].File < answer.Routes[j].File })
	sort.Strings(g.open)
	answer.Open = slices.Compact(g.open)
	raw, err := json.Marshal(answer)
	must(err)
	must(os.WriteFile(out, raw, 0o644))
	fmt.Printf("packages %d, functions with a rule %d, routes %d, fields set from a local value %d\n", source, len(answer.Functions), len(answer.Routes), len(answer.Open))
}

type lookup func(string) (*types.Package, error)

func (l lookup) Import(path string) (*types.Package, error) { return l(path) }
