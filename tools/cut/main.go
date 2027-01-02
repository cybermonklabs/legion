// cut deletes what nothing reaches from a set of packages of one module, and the tests of what it deletes.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/format"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"golang.org/x/tools/go/packages"
)

type key string

type node struct {
	key     key
	name    string
	file    string
	parent  key
	test    bool
	always  bool
	blank   bool
	method  *types.Func
	typ     *types.TypeName
	group   []key
	uses    map[key]bool
	broken  string
	lits    []lit
	ifaces  []*types.Interface
	strs    []string
	routeOK bool
}

type lit struct {
	field  key
	uses   map[key]bool
	ifaces []*types.Interface
	lits   []lit
	strs   []string
	broken string
}

type world struct {
	dir     string
	nodes   map[key]*node
	alias   map[key]key
	ext     []*types.Interface
	named   map[key]*types.Interface
	cutPkgs map[string]bool
}

func (w *world) keyOf(fset *token.FileSet, pos token.Pos) key {
	p := fset.Position(pos)
	return key(fmt.Sprintf("%s:%d", p.Filename, p.Offset))
}

func load(dir, tags string, tests bool, patterns []string) []*packages.Package {
	cfg := &packages.Config{
		Mode: packages.LoadSyntax, Dir: dir, Tests: tests,
		Env: append(os.Environ(), "GOFLAGS=-mod=readonly -p=2"),
	}
	if tags != "" {
		cfg.BuildFlags = []string{"-tags=" + tags}
	}
	pkgs, err := packages.Load(cfg, patterns...)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	return pkgs
}

func isHook(f *ast.File) bool {
	for _, g := range f.Comments {
		if g.Pos() > f.Package {
			break
		}
		for _, c := range g.List {
			if constraint.IsGoBuild(c.Text) {
				expr, err := constraint.Parse(c.Text)
				if err != nil {
					return false
				}
				with := expr.Eval(func(tag string) bool { return tag == "testhooks" || tag == "linux" })
				without := expr.Eval(func(tag string) bool { return tag == "linux" })
				return with && !without
			}
		}
	}
	return false
}

func origin(obj types.Object) types.Object {
	switch o := obj.(type) {
	case *types.Func:
		return o.Origin()
	case *types.Var:
		return o.Origin()
	}
	return obj
}

func (w *world) collect(pkg *packages.Package) {
	fset, info := pkg.Fset, pkg.TypesInfo
	errs := map[string][]int{}
	msgs := map[string]map[int]string{}
	for _, e := range pkg.TypeErrors {
		p := fset.Position(e.Pos)
		if strings.Contains(e.Msg, "imported and not used") || strings.Contains(e.Msg, "declared and not used") {
			continue
		}
		errs[p.Filename] = append(errs[p.Filename], p.Offset)
		if msgs[p.Filename] == nil {
			msgs[p.Filename] = map[int]string{}
		}
		msgs[p.Filename][p.Offset] = strings.ReplaceAll(e.Msg, "\n", " ")
	}
	local := func(obj types.Object) bool {
		return obj != nil && obj.Pkg() != nil && w.cutPkgs[strings.TrimSuffix(obj.Pkg().Path(), "_test")]
	}
	var whole func(t types.Type, uses map[key]bool, seen map[types.Type]bool)
	whole = func(t types.Type, uses map[key]bool, seen map[types.Type]bool) {
		if t == nil || seen[t] {
			return
		}
		seen[t] = true
		switch u := t.Underlying().(type) {
		case *types.Struct:
			for i := range u.NumFields() {
				if f := u.Field(i); local(f) {
					uses[w.keyOf(fset, origin(f).Pos())] = true
				}
				whole(u.Field(i).Type(), uses, seen)
			}
		case *types.Array:
			whole(u.Elem(), uses, seen)
		}
	}
	var walk func(n ast.Node, uses map[key]bool, lits *[]lit, ifaces *[]*types.Interface, strs *[]string, skip map[ast.Node]bool)
	walk = func(n ast.Node, uses map[key]bool, lits *[]lit, ifaces *[]*types.Interface, strs *[]string, skip map[ast.Node]bool) {
		ast.Inspect(n, func(n ast.Node) bool {
			if n == nil || skip[n] {
				return false
			}
			switch n := n.(type) {
			case *ast.Ident:
				if obj := info.Uses[n]; local(obj) {
					uses[w.keyOf(fset, origin(obj).Pos())] = true
				}
				if inst, ok := info.Instances[n]; ok {
					for i := range inst.TypeArgs.Len() {
						whole(inst.TypeArgs.At(i), uses, map[types.Type]bool{})
					}
				}
			case *ast.BinaryExpr:
				if n.Op == token.EQL || n.Op == token.NEQ {
					whole(info.Types[n.X].Type, uses, map[types.Type]bool{})
				}
			case *ast.MapType:
				whole(info.Types[n.Key].Type, uses, map[types.Type]bool{})
			case *ast.BasicLit:
				if n.Kind == token.STRING {
					*strs = append(*strs, n.Value)
				}
			case *ast.InterfaceType:
				if t, ok := info.Types[n].Type.(*types.Interface); ok {
					*ifaces = append(*ifaces, t)
				}
			case *ast.CompositeLit:
				t := info.Types[n].Type
				if t == nil {
					return true
				}
				if p, ok := t.Underlying().(*types.Pointer); ok {
					t = p.Elem()
				}
				st, ok := t.Underlying().(*types.Struct)
				if !ok {
					return true
				}
				if n.Type != nil {
					walk(n.Type, uses, lits, ifaces, strs, skip)
				}
				for i, el := range n.Elts {
					kv, ok := el.(*ast.KeyValueExpr)
					if !ok {
						if i < st.NumFields() && local(st.Field(i)) {
							uses[w.keyOf(fset, origin(st.Field(i)).Pos())] = true
						}
						walk(el, uses, lits, ifaces, strs, skip)
						continue
					}
					id, _ := kv.Key.(*ast.Ident)
					var obj types.Object
					if id != nil {
						obj = info.Uses[id]
					}
					if !local(obj) {
						walk(kv.Value, uses, lits, ifaces, strs, skip)
						if id != nil && obj == nil {
							uses["unresolved"] = true
						}
						continue
					}
					l := lit{field: w.keyOf(fset, origin(obj).Pos()), uses: map[key]bool{}}
					walk(kv.Value, l.uses, &l.lits, &l.ifaces, &l.strs, skip)
					*lits = append(*lits, l)
				}
				return false
			}
			return true
		})
	}
	for _, f := range pkg.Syntax {
		file := fset.Position(f.Pos()).Filename
		test := strings.HasSuffix(file, "_test.go") || isHook(f)
		add := func(n *node, body ast.Node, skip map[ast.Node]bool) {
			if w.nodes[n.key] != nil {
				old := w.nodes[n.key]
				add := map[key]bool{}
				walk(body, add, &old.lits, &old.ifaces, &old.strs, skip)
				for k := range add {
					old.uses[k] = true
				}
				return
			}
			n.file, n.test, n.uses = file, test, map[key]bool{}
			walk(body, n.uses, &n.lits, &n.ifaces, &n.strs, skip)
			from, to := fset.Position(body.Pos()).Offset, fset.Position(body.End()).Offset
			for _, at := range errs[file] {
				if at >= from && at < to {
					n.broken += "type error: " + msgs[file][at] + " ## "
				}
			}
			w.nodes[n.key] = n
		}
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				n := &node{key: w.keyOf(fset, d.Name.Pos()), name: d.Name.Name}
				if d.Recv != nil {
					fn, _ := info.Defs[d.Name].(*types.Func)
					n.method = fn
					if fn != nil {
						t := fn.Type().(*types.Signature).Recv().Type()
						if p, ok := t.(*types.Pointer); ok {
							t = p.Elem()
						}
						if nt, ok := t.(*types.Named); ok {
							n.parent = w.keyOf(fset, nt.Obj().Pos())
							n.name = nt.Obj().Name() + "." + n.name
						}
					}
				}
				add(n, d, nil)
			case *ast.GenDecl:
				if d.Tok == token.IMPORT {
					continue
				}
				iota := false
				if d.Tok == token.CONST && d.Lparen.IsValid() {
					for _, s := range d.Specs {
						vs := s.(*ast.ValueSpec)
						if len(vs.Values) == 0 {
							iota = true
						}
						ast.Inspect(vs, func(n ast.Node) bool {
							if id, ok := n.(*ast.Ident); ok && id.Name == "iota" {
								iota = true
							}
							return true
						})
					}
				}
				if iota {
					var first key
					for _, s := range d.Specs {
						for _, name := range s.(*ast.ValueSpec).Names {
							k := w.keyOf(fset, name.Pos())
							if first == "" {
								first = k
								add(&node{key: k, name: name.Name}, d, nil)
							} else {
								w.alias[k] = first
							}
						}
					}
					continue
				}
				for _, s := range d.Specs {
					switch s := s.(type) {
					case *ast.TypeSpec:
						tn, _ := info.Defs[s.Name].(*types.TypeName)
						k := w.keyOf(fset, s.Name.Pos())
						n := &node{key: k, name: s.Name.Name, typ: tn}
						skip := map[ast.Node]bool{}
						if st, ok := s.Type.(*ast.StructType); ok {
							for _, fl := range st.Fields.List {
								if len(fl.Names) == 0 || fl.Tag != nil {
									continue
								}
								skip[fl] = true
								for _, name := range fl.Names {
									add(&node{key: w.keyOf(fset, name.Pos()), name: s.Name.Name + "." + name.Name, parent: k}, fl.Type, nil)
								}
							}
						}
						add(n, s, skip)
						if tn != nil {
							if it, ok := tn.Type().Underlying().(*types.Interface); ok {
								w.named[k] = it
							}
						}
					case *ast.ValueSpec:
						blank := true
						for _, name := range s.Names {
							blank = blank && name.Name == "_"
						}
						var first key
						for _, name := range s.Names {
							k := w.keyOf(fset, name.Pos())
							if first == "" {
								first = k
								add(&node{key: k, name: name.Name, blank: blank}, s, nil)
							} else {
								w.alias[k] = first
							}
						}
					}
				}
			}
		}
	}
	seen := map[*types.Package]bool{}
	var visit func(p *types.Package)
	visit = func(p *types.Package) {
		if seen[p] {
			return
		}
		seen[p] = true
		if !w.cutPkgs[p.Path()] {
			for _, name := range p.Scope().Names() {
				if tn, ok := p.Scope().Lookup(name).(*types.TypeName); ok {
					if it, ok := tn.Type().Underlying().(*types.Interface); ok && it.NumMethods() > 0 {
						w.ext = append(w.ext, it)
					}
				}
			}
		}
		for _, im := range p.Imports() {
			visit(im)
		}
	}
	visit(pkg.Types)
}

func (w *world) resolve(k key) key {
	if a, ok := w.alias[k]; ok {
		return a
	}
	return k
}

type marker struct {
	w     *world
	live  map[key]bool
	queue []key
	lits  []lit
	iface []*types.Interface
	why   map[key]key
	from  key
}

func (m *marker) mark(k key) {
	k = m.w.resolve(k)
	n := m.w.nodes[k]
	if n == nil || m.live[k] {
		return
	}
	m.live[k] = true
	m.why[k] = m.from
	m.queue = append(m.queue, k)
}

func (m *marker) take(uses map[key]bool, lits []lit, ifaces []*types.Interface) {
	for k := range uses {
		m.mark(k)
	}
	m.lits = append(m.lits, lits...)
	m.iface = append(m.iface, ifaces...)
}

func (m *marker) run() {
	byParent := map[key][]*node{}
	for _, n := range m.w.nodes {
		if n.method != nil {
			byParent[n.parent] = append(byParent[n.parent], n)
		}
	}
	for {
		for len(m.queue) > 0 {
			k := m.queue[0]
			m.queue = m.queue[1:]
			n := m.w.nodes[k]
			m.from = k
			if n.parent != "" {
				m.mark(n.parent)
			}
			if it := m.w.named[k]; it != nil {
				m.iface = append(m.iface, it)
			}
			m.take(n.uses, n.lits, n.ifaces)
		}
		changed := false
		rest := m.lits[:0:0]
		for _, l := range m.lits {
			if f := m.w.resolve(l.field); m.live[f] || m.w.nodes[f] == nil {
				m.from = f
				m.take(l.uses, l.lits, l.ifaces)
				changed = true
				continue
			}
			rest = append(rest, l)
		}
		if changed {
			keep := m.lits[:0:0]
			for _, l := range m.lits {
				if f := m.w.resolve(l.field); !(m.live[f] || m.w.nodes[f] == nil) {
					keep = append(keep, l)
				}
			}
			m.lits = keep
		}
		_ = rest
		if len(m.queue) > 0 {
			continue
		}
		for parent, methods := range byParent {
			if !m.live[parent] {
				continue
			}
			tn := m.w.nodes[parent].typ
			if tn == nil {
				continue
			}
			for _, method := range methods {
				if m.live[method.key] {
					continue
				}
				if m.satisfies(tn, method.method) {
					m.from = parent
					m.mark(method.key)
				}
			}
		}
		if len(m.queue) == 0 && !changed {
			break
		}
	}
	for changed := true; changed; {
		changed = false
		for k, n := range m.w.nodes {
			if !n.blank || m.live[k] || n.test {
				continue
			}
			ok := true
			for u := range n.uses {
				u = m.w.resolve(u)
				if m.w.nodes[u] != nil && !m.live[u] {
					ok = false
				}
			}
			if ok {
				m.live[k], changed = true, true
			}
		}
	}
}

func (m *marker) satisfies(tn *types.TypeName, method *types.Func) bool {
	t := tn.Type()
	if nt, ok := t.(*types.Named); ok && nt.TypeParams().Len() > 0 {
		for _, list := range [][]*types.Interface{m.iface, m.w.ext} {
			for _, it := range list {
				for i := range it.NumMethods() {
					if it.Method(i).Name() == method.Name() {
						return true
					}
				}
			}
		}
		return false
	}
	for _, list := range [][]*types.Interface{m.iface, m.w.ext} {
		for _, it := range list {
			has := false
			for i := range it.NumMethods() {
				if it.Method(i).Name() == method.Name() {
					has = true
					break
				}
			}
			if has && (types.Implements(t, it) || types.Implements(types.NewPointer(t), it)) {
				return true
			}
		}
	}
	return false
}

func main() {
	dir := flag.String("dir", ".", "module directory")
	cutList := flag.String("cut", "", "comma-separated packages (import paths) to cut")
	rootList := flag.String("roots", "", "comma-separated packages whose every declaration is live")
	tests := flag.Bool("tests", false, "cut the tests too")
	write := flag.Bool("w", false, "write the files")
	routes := flag.String("routes", "", "a regular expression of string literals that poison a test")
	why := flag.String("why", "", "print why a name is live")
	keepTests := flag.String("keep", "", "a regular expression of production names that stay for tests")
	flag.Parse()
	w := &world{dir: *dir, nodes: map[key]*node{}, alias: map[key]key{}, named: map[key]*types.Interface{}, cutPkgs: map[string]bool{}}
	patterns := strings.Split(*cutList, ",")
	for _, p := range patterns {
		w.cutPkgs[p] = true
	}
	rootPkgs := map[string]bool{}
	if *rootList != "" {
		for _, p := range strings.Split(*rootList, ",") {
			rootPkgs[p] = true
			w.cutPkgs[p] = true
			patterns = append(patterns, p)
		}
	}
	rootDirs := map[string]bool{}
	for _, tags := range []string{"", "testhooks"} {
		for _, pkg := range load(*dir, tags, *tests && tags == "testhooks", patterns) {
			if strings.HasSuffix(pkg.ID, ".test") {
				continue
			}
			if tags == "testhooks" && *tests && !strings.Contains(pkg.ID, "[") && len(pkg.Syntax) > 0 {
				dup := false
				for _, f := range pkg.Syntax {
					dup = dup || !strings.HasSuffix(pkg.Fset.Position(f.Pos()).Filename, "_test.go")
				}
				_ = dup
			}
			for _, e := range pkg.Errors {
				if !*tests || !strings.Contains(e.Pos, "_test.go") {
					fmt.Fprintln(os.Stderr, "load:", pkg.ID, e)
				}
			}
			if rootPkgs[strings.TrimSuffix(pkg.PkgPath, "_test")] {
				for _, f := range pkg.Syntax {
					rootDirs[filepath.Dir(pkg.Fset.Position(f.Pos()).Filename)] = true
				}
			}
			w.collect(pkg)
		}
	}
	isRootFile := func(file string) bool { return rootDirs[filepath.Dir(file)] }
	m := &marker{w: w, live: map[key]bool{}, why: map[key]key{}}
	keepRE := regexp.MustCompile("^(" + *keepTests + ")$")
	for k, n := range w.nodes {
		if (isRootFile(n.file) && !n.test) || (!n.test && (n.name == "main" || n.name == "init")) || (*keepTests != "" && !n.test && keepRE.MatchString(n.name)) {
			m.mark(k)
		}
	}
	m.run()
	if *why != "" {
		for k, n := range w.nodes {
			if n.name == *why {
				fmt.Println(n.name, "live:", m.live[k])
				for at := k; m.live[at] && at != ""; at = m.why[at] {
					fmt.Println("  <-", w.nodes[at].name, w.nodes[at].file)
					if m.why[at] == at {
						break
					}
				}
			}
		}
		return
	}
	dropped := map[key]bool{}
	if *tests {
		var routeRE *regexp.Regexp
		if *routes != "" {
			routeRE = regexp.MustCompile(*routes)
		}
		poison := map[key]string{}
		var bad func(uses map[key]bool, lits []lit, strs []string) string
		bad = func(uses map[key]bool, lits []lit, strs []string) string {
			for u := range uses {
				if u == "unresolved" {
					return "unresolved"
				}
				u = w.resolve(u)
				n := w.nodes[u]
				if n == nil || m.live[u] {
					continue
				}
				if !n.test {
					return "uses " + n.name
				}
				if poison[u] != "" {
					return "uses test " + n.name
				}
			}
			for _, l := range lits {
				f := w.resolve(l.field)
				if n := w.nodes[f]; n != nil && !n.test && !m.live[f] {
					continue
				}
				if why := bad(l.uses, l.lits, l.strs); why != "" {
					return why
				}
			}
			if routeRE != nil {
				for _, s := range strs {
					if routeRE.MatchString(s) {
						return "route " + s
					}
				}
			}
			return ""
		}
		for changed := true; changed; {
			changed = false
			for k, n := range w.nodes {
				if !n.test || poison[k] != "" || m.live[k] {
					continue
				}
				why := n.broken
				if why == "" {
					why = bad(n.uses, n.lits, n.strs)
				}
				if why == "" && n.parent != "" && poison[w.resolve(n.parent)] != "" {
					why = "parent"
				}
				if why != "" {
					poison[k], changed = why, true
				}
			}
		}
		t := &marker{w: w, live: m.live, why: m.why}
		for k, n := range w.nodes {
			if n.test && poison[k] == "" && n.parent == "" && strings.HasSuffix(n.file, "_test.go") &&
				(strings.HasPrefix(n.name, "Test") || strings.HasPrefix(n.name, "Benchmark") || strings.HasPrefix(n.name, "Fuzz") || strings.HasPrefix(n.name, "Example") || n.name == "init") {
				t.mark(k)
			}
		}
		t.run()
		kept, lost := 0, 0
		byName := map[string]key{}
		for k, n := range w.nodes {
			if n.test {
				byName[n.name] = k
			}
		}
		chain := func(k key) string {
			out := ""
			for range 6 {
				name, ok := strings.CutPrefix(poison[k], "uses test ")
				if !ok {
					break
				}
				k = byName[name]
				out += " -> " + poison[k]
			}
			return out
		}
		var lines []string
		for k, n := range w.nodes {
			if n.test && strings.HasPrefix(n.name, "Test") && n.parent == "" {
				if poison[k] != "" {
					lost++
					lines = append(lines, fmt.Sprintf("lost %s %s: %s%s", filepath.Base(n.file), n.name, poison[k], chain(k)))
				} else {
					kept++
					lines = append(lines, fmt.Sprintf("kept %s %s", filepath.Base(n.file), n.name))
				}
			}
			if n.test && n.name == "TestMain" && poison[k] != "" {
				lines = append(lines, "!! TestMain poisoned: "+poison[k])
			}
		}
		sort.Strings(lines)
		_ = os.WriteFile("tests.txt", []byte(strings.Join(lines, "\n")+"\n"), 0o644)
		fmt.Printf("tests: kept %d, lost %d\n", kept, lost)
	}
	_ = dropped
	files := map[string][]key{}
	total, dead := 0, 0
	for k, n := range w.nodes {
		if isRootFile(n.file) || (n.test && !*tests) {
			continue
		}
		total++
		if !m.live[k] {
			dead++
			files[n.file] = append(files[n.file], k)
		}
	}
	fmt.Printf("declarations: %d, dead %d in %d files\n", total, dead, len(files))
	for _, n := range w.nodes {
		if !m.live[n.key] && n.parent != "" && n.method == nil && m.live[n.parent] && (!n.test || *tests) {
			fmt.Println("field", filepath.Base(n.file), n.name)
		}
	}
	deadAt := map[string]map[int]bool{}
	for f, ks := range files {
		deadAt[f] = map[int]bool{}
		for _, k := range ks {
			i := strings.LastIndexByte(string(k), ':')
			var off int
			fmt.Sscanf(string(k[i+1:]), "%d", &off)
			deadAt[f][off] = true
		}
	}
	isDead := func(k key) bool {
		k = w.resolve(k)
		n := w.nodes[k]
		return n != nil && !m.live[k]
	}
	all := map[string]bool{}
	for _, n := range w.nodes {
		if !isRootFile(n.file) && (!n.test || *tests) {
			all[n.file] = true
		}
	}
	var names []string
	for f := range all {
		names = append(names, f)
	}
	sort.Strings(names)
	lits := map[string][][2]int{}
	collectLits(w, *dir, patterns, *tests, isDead, lits)
	gone := 0
	for _, f := range names {
		if len(deadAt[f]) == 0 && len(lits[f]) == 0 {
			continue
		}
		out, empty, err := edit(f, deadAt[f], lits[f])
		if err != nil {
			fmt.Fprintln(os.Stderr, "edit", f, err)
			continue
		}
		if !*write {
			continue
		}
		if empty {
			gone++
			_ = os.Remove(f)
			continue
		}
		if err := os.WriteFile(f, out, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	}
	fmt.Println("files removed:", gone)
}

func collectLits(w *world, dir string, patterns []string, tests bool, isDead func(key) bool, out map[string][][2]int) {
	for _, tags := range []string{"", "testhooks"} {
		for _, pkg := range load(dir, tags, tests && tags == "testhooks", patterns) {
			for _, f := range pkg.Syntax {
				ast.Inspect(f, func(n ast.Node) bool {
					c, ok := n.(*ast.CompositeLit)
					if !ok {
						return true
					}
					for _, el := range c.Elts {
						kv, ok := el.(*ast.KeyValueExpr)
						if !ok {
							continue
						}
						id, ok := kv.Key.(*ast.Ident)
						if !ok {
							continue
						}
						obj := pkg.TypesInfo.Uses[id]
						v, ok := obj.(*types.Var)
						if !ok || !v.IsField() || v.Pkg() == nil || !w.cutPkgs[strings.TrimSuffix(v.Pkg().Path(), "_test")] {
							continue
						}
						if isDead(w.keyOf(pkg.Fset, origin(obj).Pos())) {
							p := pkg.Fset.Position(kv.Pos())
							span := [2]int{p.Offset, pkg.Fset.Position(kv.End()).Offset}
							if !slices.Contains(out[p.Filename], span) {
								out[p.Filename] = append(out[p.Filename], span)
							}
						}
					}
					return true
				})
			}
		}
	}
}

func edit(file string, dead map[int]bool, lits [][2]int) (out []byte, empty bool, err error) {
	src, err := os.ReadFile(file)
	if err != nil {
		return nil, false, err
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, file, src, parser.ParseComments)
	if err != nil {
		return nil, false, err
	}
	at := func(p token.Pos) int { return fset.Position(p).Offset }
	var cuts [][2]int
	line := func(from, to int) [2]int {
		for from > 0 && (src[from-1] == ' ' || src[from-1] == '\t') {
			from--
		}
		for to < len(src) && src[to] != '\n' {
			if src[to] == '/' || src[to] == ' ' || src[to] == '\t' || src[to] == ',' {
				if src[to] == '/' {
					for to < len(src) && src[to] != '\n' {
						to++
					}
					break
				}
				to++
				continue
			}
			break
		}
		if to < len(src) && src[to] == '\n' && (from == 0 || src[from-1] == '\n') {
			to++
		}
		return [2]int{from, to}
	}
	start := func(doc *ast.CommentGroup, p token.Pos) int {
		if doc != nil {
			return at(doc.Pos())
		}
		return at(p)
	}
	left := 0
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if dead[at(d.Name.Pos())] {
				cuts = append(cuts, line(start(d.Doc, d.Pos()), at(d.End())))
			} else {
				left++
			}
		case *ast.GenDecl:
			if d.Tok == token.IMPORT {
				continue
			}
			keep := 0
			var own [][2]int
			for _, s := range d.Specs {
				switch s := s.(type) {
				case *ast.TypeSpec:
					if dead[at(s.Name.Pos())] {
						own = append(own, line(start(s.Doc, s.Pos()), at(s.End())))
						continue
					}
					keep++
					if st, ok := s.Type.(*ast.StructType); ok {
						for _, fl := range st.Fields.List {
							if len(fl.Names) == 0 {
								continue
							}
							var stay []string
							for _, n := range fl.Names {
								if !dead[at(n.Pos())] {
									stay = append(stay, n.Name)
								}
							}
							if len(stay) == 0 {
								own = append(own, line(start(fl.Doc, fl.Pos()), at(fl.End())))
							} else if len(stay) < len(fl.Names) {
								for i, n := range fl.Names {
									if !dead[at(n.Pos())] {
										continue
									}
									if i+1 < len(fl.Names) {
										own = append(own, [2]int{at(n.Pos()), at(fl.Names[i+1].Pos())})
									} else {
										own = append(own, [2]int{at(fl.Names[i-1].End()), at(n.End())})
									}
								}
							}
						}
					}
				case *ast.ValueSpec:
					if dead[at(s.Names[0].Pos())] {
						own = append(own, line(start(s.Doc, s.Pos()), at(s.End())))
						continue
					}
					keep++
				}
			}
			if d.Tok == token.CONST && keep > 0 && len(own) > 0 {
				first := d.Specs[0].(*ast.ValueSpec)
				group := false
				for _, s := range d.Specs {
					group = group || len(s.(*ast.ValueSpec).Values) == 0
					ast.Inspect(s, func(n ast.Node) bool {
						if id, ok := n.(*ast.Ident); ok && id.Name == "iota" {
							group = true
						}
						return true
					})
				}
				if group {
					if dead[at(first.Names[0].Pos())] {
						keep = 0
					} else {
						own = nil
					}
				}
			}
			if keep == 0 {
				cuts = append(cuts, line(start(d.Doc, d.Pos()), at(d.End())))
				continue
			}
			left++
			cuts = append(cuts, own...)
		}
	}
	for _, l := range lits {
		to := l[1]
		if to < len(src) && src[to] == ',' {
			to++
		}
		cuts = append(cuts, line(l[0], to))
	}
	if left == 0 {
		return nil, true, nil
	}
	sort.Slice(cuts, func(i, j int) bool {
		if cuts[i][0] != cuts[j][0] {
			return cuts[i][0] < cuts[j][0]
		}
		return cuts[i][1] > cuts[j][1]
	})
	var b bytes.Buffer
	pos := 0
	for _, c := range cuts {
		if c[0] < pos {
			if c[1] > pos {
				pos = c[1]
			}
			continue
		}
		b.Write(src[pos:c[0]])
		pos = c[1]
	}
	b.Write(src[pos:])
	text, err := imports(file, b.Bytes())
	return text, false, err
}

var version = regexp.MustCompile(`^v[0-9]+$`)

func imports(file string, src []byte) ([]byte, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, file, src, parser.ParseComments)
	if err != nil {
		_ = os.WriteFile(filepath.Join(os.TempDir(), "cut-broken.go"), src, 0o644)
		return nil, err
	}
	used := map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		if s, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := s.X.(*ast.Ident); ok {
				used[id.Name] = true
			}
		}
		return true
	})
	at := func(p token.Pos) int { return fset.Position(p).Offset }
	type span struct{ from, to int }
	var cuts []span
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.IMPORT {
			continue
		}
		keep := 0
		var own []span
		for _, s := range g.Specs {
			im := s.(*ast.ImportSpec)
			path := strings.Trim(im.Path.Value, `"`)
			parts := strings.Split(path, "/")
			name := parts[len(parts)-1]
			if version.MatchString(name) && len(parts) > 1 {
				name = parts[len(parts)-2]
			}
			name = strings.TrimSuffix(strings.TrimPrefix(name, "go-"), ".go")
			if i := strings.Index(name, ".v"); i > 0 {
				name = name[:i]
			}
			if im.Name != nil {
				name = im.Name.Name
			}
			alt := strings.ReplaceAll(name, "-", "")
			if im.Name != nil && (name == "_" || name == ".") || used[name] || used[alt] || path == "github.com/nats-io/nats.go" && used["nats"] {
				keep++
				continue
			}
			from, to := at(im.Pos()), at(im.End())
			for from > 0 && src[from-1] != '\n' {
				from--
			}
			for to < len(src) && src[to] != '\n' {
				to++
			}
			own = append(own, span{from, to + 1})
		}
		if keep == 0 {
			cuts = append(cuts, span{at(g.Pos()), at(g.End())})
			continue
		}
		cuts = append(cuts, own...)
	}
	var b bytes.Buffer
	pos := 0
	for _, c := range cuts {
		b.Write(src[pos:c.from])
		pos = min(c.to, len(src))
	}
	b.Write(src[pos:])
	return format.Source(b.Bytes())
}
