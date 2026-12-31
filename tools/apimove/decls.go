package main

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"sort"
	"strings"
)

// decl is the smallest piece of a file that can stand in another one: a function, a method, one
// type, one var or const line of a group, or a whole const group that counts with iota.
type decl struct {
	file  *file
	kind  string // test, func, init, method, type, var, const
	names []string
	recv  string // a method's receiver type
	node  ast.Node
	group *ast.GenDecl // the declaration that holds the line, where node is one line of it
	doc   *ast.CommentGroup
	embed bool

	uses    map[*decl]bool  // declarations of the same package
	writes  map[*decl]bool  // package variables that it sets
	imports map[string]bool // the file's local names of what it uses
}

// name is how moves.tsv names the declaration.
func (d *decl) name() string {
	if d.recv != "" {
		return d.recv + "." + d.names[0]
	}
	return strings.Join(d.names, ",")
}

// collect fills p.decls and what each one uses.
func (p *pkg) collect() {
	for _, f := range p.files {
		for _, node := range f.ast.Decls {
			switch n := node.(type) {
			case *ast.FuncDecl:
				d := &decl{file: f, kind: "func", names: []string{n.Name.Name}, node: n, doc: n.Doc}
				switch {
				case n.Recv != nil:
					d.kind, d.recv = "method", receiver(n)
				case n.Name.Name == "init":
					d.kind = "init"
				case p.isTest(n):
					d.kind = "test"
				}
				p.decls = append(p.decls, d)
			case *ast.GenDecl:
				p.decls = append(p.decls, groupDecls(f, n)...)
			}
		}
	}
	p.byPos = slices.Clone(p.decls)
	sort.Slice(p.byPos, func(i, j int) bool { return p.byPos[i].node.Pos() < p.byPos[j].node.Pos() })
	types := map[string]*decl{}
	for _, d := range p.decls {
		if d.kind == "type" {
			types[d.names[0]] = d
		}
	}
	for _, d := range p.decls {
		p.collectUses(d)
	}
	for _, d := range p.decls {
		if t := types[d.recv]; d.kind == "method" && d.recv != p.serverName() && t != nil && t.file.kind == d.file.kind {
			t.uses[d] = true
		}
	}
}

func groupDecls(f *file, g *ast.GenDecl) []*decl {
	if g.Tok == token.IMPORT {
		return nil
	}
	if g.Tok == token.CONST && len(g.Specs) > 1 && countsLines(g) {
		d := &decl{file: f, kind: "const", node: g, doc: g.Doc}
		for _, s := range g.Specs {
			for _, n := range s.(*ast.ValueSpec).Names {
				d.names = append(d.names, n.Name)
			}
		}
		return []*decl{d}
	}
	var out []*decl
	for _, s := range g.Specs {
		d := &decl{file: f, kind: g.Tok.String(), node: s, group: g}
		switch s := s.(type) {
		case *ast.TypeSpec:
			d.names, d.doc = []string{s.Name.Name}, s.Doc
		case *ast.ValueSpec:
			d.doc = s.Doc
			for _, n := range s.Names {
				d.names = append(d.names, n.Name)
			}
		}
		if !g.Lparen.IsValid() {
			d.node, d.group, d.doc = g, nil, g.Doc
		}
		if d.doc != nil {
			for _, c := range d.doc.List {
				d.embed = d.embed || strings.HasPrefix(c.Text, "//go:embed")
			}
		}
		out = append(out, d)
	}
	return out
}

// countsLines says whether a const group's lines depend on their places in it.
func countsLines(g *ast.GenDecl) bool {
	found := false
	for _, s := range g.Specs {
		v := s.(*ast.ValueSpec)
		if len(v.Values) == 0 {
			return true
		}
		for _, x := range v.Values {
			ast.Inspect(x, func(n ast.Node) bool {
				if i, ok := n.(*ast.Ident); ok && i.Name == "iota" {
					found = true
				}
				return !found
			})
		}
	}
	return found
}

func receiver(f *ast.FuncDecl) string {
	t := f.Recv.List[0].Type
	for {
		switch x := t.(type) {
		case *ast.StarExpr:
			t = x.X
		case *ast.ParenExpr:
			t = x.X
		case *ast.IndexExpr:
			t = x.X
		case *ast.IndexListExpr:
			t = x.X
		case *ast.Ident:
			return x.Name
		default:
			return ""
		}
	}
}

func (p *pkg) isTest(f *ast.FuncDecl) bool {
	n := f.Name.Name
	for prefix, param := range map[string]string{"Test": "*testing.T", "Benchmark": "*testing.B", "Fuzz": "*testing.F"} {
		if rest, ok := strings.CutPrefix(n, prefix); ok && (rest == "" || rest[0] < 'a' || rest[0] > 'z') && f.Type.Params.NumFields() == 1 {
			t := types.TypeString(p.info.TypeOf(f.Type.Params.List[0].Type), nil)
			return t == param || n == "TestMain" && t == "*testing.M"
		}
	}
	return strings.HasPrefix(n, "Example") && f.Type.Params.NumFields() == 0
}

func (p *pkg) collectUses(d *decl) {
	d.uses, d.writes, d.imports = map[*decl]bool{}, map[*decl]bool{}, map[string]bool{}
	ast.Inspect(d.node, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			if n.Tok != token.DEFINE {
				for _, x := range n.Lhs {
					if v := p.variable(x); v != nil {
						d.writes[v] = true
					}
				}
			}
		case *ast.IncDecStmt:
			if v := p.variable(n.X); v != nil {
				d.writes[v] = true
			}
		case *ast.Ident:
			o := p.info.Uses[n]
			if o == nil {
				return true
			}
			if name, ok := o.(*types.PkgName); ok {
				d.imports[name.Name()] = true
				return true
			}
			if t := p.declOf(o); t != nil && t != d {
				d.uses[t] = true
			}
		}
		return true
	})
}

// declOf is the declaration of this package that holds the declaration of o, for a package-level
// name, a field or a method; nil for a local name.
func (p *pkg) declOf(o types.Object) *decl {
	if o == nil {
		return nil
	}
	switch v := o.(type) {
	case *types.Var:
		o = v.Origin()
		if v.IsField() {
			if o.Pkg() != p.types {
				return nil
			}
			return p.at(o.Pos())
		}
	case *types.Func:
		o = v.Origin()
		if v.Signature().Recv() != nil {
			if o.Pkg() != p.types {
				return nil
			}
			return p.at(o.Pos())
		}
	}
	if o.Pkg() != p.types || o.Parent() != p.types.Scope() {
		return nil
	}
	return p.at(o.Pos())
}

// variable is the package variable that an assignment to x changes, or nil.
func (p *pkg) variable(x ast.Expr) *decl {
	for {
		switch y := x.(type) {
		case *ast.ParenExpr:
			x = y.X
		case *ast.SelectorExpr:
			x = y.X
		case *ast.IndexExpr:
			x = y.X
		case *ast.StarExpr:
			x = y.X
		case *ast.Ident:
			if v, ok := p.info.Uses[y].(*types.Var); ok && v.Parent() == p.types.Scope() {
				return p.at(v.Pos())
			}
			return nil
		default:
			return nil
		}
	}
}
