package graphstore

import (
	"go/ast"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
)

// mapUntypedLookup reads only the unbound target, type and selected-field facts
// a source query needs. It never expands SQL values or creates call environments.
// Bound SQL evaluation still uses references with its own environment.
//
// Argument-source growth in connect invalidates these caches. Afterwards source
// facts are immutable. A lookup that encountered a cycle is not cached: its
// answer can depend on the active ancestor, so caching it would lose a branch.
type mapUntypedLookup struct {
	graph       *mapSourceGraph
	targets     map[ast.Expr]bool
	types       map[ast.Expr]bool
	fields      map[mapUntypedField]bool
	targetCache map[ast.Expr][]*mapSourceFunction
	typeCache   map[ast.Expr][]string
	fieldCache  map[mapUntypedField][]mapSourceRef
	cycles      uint64
}

type mapUntypedField struct {
	expression ast.Expr
	name       string
}

func (g *mapSourceGraph) untypedLookup() *mapUntypedLookup {
	if g.lookup == nil {
		g.lookup = &mapUntypedLookup{
			graph: g, targets: map[ast.Expr]bool{}, types: map[ast.Expr]bool{}, fields: map[mapUntypedField]bool{},
			targetCache: map[ast.Expr][]*mapSourceFunction{}, typeCache: map[ast.Expr][]string{},
			fieldCache: map[mapUntypedField][]mapSourceRef{},
		}
	}
	return g.lookup
}

func (g *mapSourceGraph) untypedTargets(file *mapSourceFile, expression ast.Expr) []*mapSourceFunction {
	return g.untypedLookup().findTargets(file, expression)
}

func (g *mapSourceGraph) untypedTypes(file *mapSourceFile, expression ast.Expr) []string {
	return g.untypedLookup().findTypes(file, expression)
}

func (lookup *mapUntypedLookup) findTargets(file *mapSourceFile, expression ast.Expr) (found []*mapSourceFunction) {
	if expression == nil {
		return nil
	}
	if cached, ok := lookup.targetCache[expression]; ok {
		return cached
	}
	if lookup.targets[expression] {
		lookup.cycles++
		return nil
	}
	lookup.targets[expression] = true
	cycles := lookup.cycles
	defer func() {
		delete(lookup.targets, expression)
		if lookup.cycles == cycles {
			lookup.targetCache[expression] = found
		}
	}()
	g := lookup.graph
	add := func(functions []*mapSourceFunction) {
		for _, fn := range functions {
			if !slices.Contains(found, fn) {
				found = append(found, fn)
			}
		}
	}
	follow := func(refs []mapSourceRef) {
		for _, ref := range refs {
			add(lookup.findTargets(ref.file, ref.expr))
		}
	}
	key := graphstoretest.CallKey(file.pkg, file.imports, expression)
	switch n := ast.Unparen(expression).(type) {
	case *ast.FuncLit:
		if fn := g.literals[n]; fn != nil {
			add([]*mapSourceFunction{fn})
		}
	case *ast.Ident:
		if n.Obj == nil || n.Obj.Kind == ast.Fun {
			add(g.byCall[key])
		}
		follow(lookup.values(file, n))
	case *ast.SelectorExpr:
		if strings.HasPrefix(key, "func:") {
			add(g.byCall[key])
			if alias, ok := n.X.(*ast.Ident); ok {
				follow(g.globals[file.imports[alias.Name]+"."+n.Sel.Name])
			}
		} else {
			for _, typ := range lookup.findTypes(file, n.X) {
				dot := strings.LastIndex(typ, ".")
				if dot < 0 {
					continue
				}
				for _, fn := range g.byCall["method:"+typ[:dot]+"."+n.Sel.Name] {
					if strings.TrimPrefix(graphstoretest.ReceiverName(fn.decl.Recv), "*") == typ[dot+1:] {
						add([]*mapSourceFunction{fn})
					}
				}
			}
			follow(lookup.findFields(file, n.X, n.Sel.Name))
		}
	case *ast.CallExpr:
		for _, fn := range lookup.findTargets(file, n.Fun) {
			for _, value := range fn.returns {
				add(lookup.findTargets(fn.file, value))
			}
		}
	case *ast.UnaryExpr:
		add(lookup.findTargets(file, n.X))
	case *ast.StarExpr:
		add(lookup.findTargets(file, n.X))
	case *ast.IndexExpr:
		add(lookup.findTargets(file, n.X))
	case *ast.IndexListExpr:
		add(lookup.findTargets(file, n.X))
	}
	return found
}

func (lookup *mapUntypedLookup) values(file *mapSourceFile, name *ast.Ident) []mapSourceRef {
	if name.Obj != nil {
		if values := lookup.graph.objects[name.Obj]; len(values) > 0 {
			return values
		}
	}
	return lookup.graph.globals[file.pkg+"."+name.Name]
}

// findFields follows only the requested field, including unkeyed and anonymous
// composites. It stores source expressions, never propagated composite sets.
func (lookup *mapUntypedLookup) findFields(file *mapSourceFile, expression ast.Expr, name string) (found []mapSourceRef) {
	if expression == nil {
		return nil
	}
	key := mapUntypedField{expression, name}
	if cached, ok := lookup.fieldCache[key]; ok {
		return cached
	}
	if lookup.fields[key] {
		lookup.cycles++
		return nil
	}
	lookup.fields[key] = true
	cycles := lookup.cycles
	defer func() {
		delete(lookup.fields, key)
		if lookup.cycles == cycles {
			lookup.fieldCache[key] = found
		}
	}()
	add := func(refs []mapSourceRef) {
		for _, ref := range refs {
			if !slices.Contains(found, ref) {
				found = append(found, ref)
			}
		}
	}
	follow := func(refs []mapSourceRef) {
		for _, ref := range refs {
			add(lookup.findFields(ref.file, ref.expr, name))
		}
	}
	g := lookup.graph
	switch n := ast.Unparen(expression).(type) {
	case *ast.Ident:
		follow(lookup.values(file, n))
	case *ast.CompositeLit:
		add(g.compositeField(mapSourceRef{file: file, expr: n}, n, name))
	case *ast.SelectorExpr:
		if alias, ok := n.X.(*ast.Ident); ok && alias.Obj == nil && file.imports[alias.Name] != "" {
			follow(g.globals[file.imports[alias.Name]+"."+n.Sel.Name])
		} else {
			follow(lookup.findFields(file, n.X, n.Sel.Name))
		}
	case *ast.CallExpr:
		for _, fn := range lookup.findTargets(file, n.Fun) {
			for _, value := range fn.returns {
				add(lookup.findFields(fn.file, value, name))
			}
		}
	case *ast.UnaryExpr:
		add(lookup.findFields(file, n.X, name))
	case *ast.StarExpr:
		add(lookup.findFields(file, n.X, name))
	case *ast.IndexExpr:
		add(lookup.findFields(file, n.X, name))
	}
	if len(found) == 0 {
		for _, typ := range lookup.findTypes(file, expression) {
			add(g.fields[typ+"."+name])
		}
	}
	return found
}

func (lookup *mapUntypedLookup) findTypes(file *mapSourceFile, expression ast.Expr) (found []string) {
	if expression == nil {
		return nil
	}
	if cached, ok := lookup.typeCache[expression]; ok {
		return cached
	}
	if lookup.types[expression] {
		lookup.cycles++
		return nil
	}
	lookup.types[expression] = true
	cycles := lookup.cycles
	defer func() {
		delete(lookup.types, expression)
		if lookup.cycles == cycles {
			lookup.typeCache[expression] = found
		}
	}()
	g := lookup.graph
	add := func(name string) {
		if name != "" && !slices.Contains(found, name) {
			found = append(found, name)
		}
	}
	follow := func(ref mapSourceRef) {
		for _, typ := range lookup.findTypes(ref.file, ref.expr) {
			add(typ)
		}
	}
	switch n := ast.Unparen(expression).(type) {
	case *ast.Ident:
		if n.Obj != nil {
			switch declared := n.Obj.Decl.(type) {
			case *ast.Field:
				add(g.typeName(file, declared.Type))
			case *ast.ValueSpec:
				add(g.typeName(file, declared.Type))
			case *ast.TypeSpec:
				add(file.pkg + "." + n.Name)
			}
		}
		if len(found) == 0 {
			for _, ref := range lookup.values(file, n) {
				follow(ref)
			}
		}
	case *ast.CompositeLit:
		add(g.typeName(file, n.Type))
	case *ast.UnaryExpr:
		follow(mapSourceRef{file: file, expr: n.X})
	case *ast.StarExpr:
		follow(mapSourceRef{file: file, expr: n.X})
	case *ast.IndexExpr:
		follow(mapSourceRef{file: file, expr: n.X})
	case *ast.SelectorExpr:
		if alias, ok := n.X.(*ast.Ident); ok && alias.Obj == nil && file.imports[alias.Name] != "" {
			for _, ref := range g.globals[file.imports[alias.Name]+"."+n.Sel.Name] {
				follow(ref)
			}
		} else {
			for _, base := range lookup.findTypes(file, n.X) {
				if structure := g.types[base]; structure != nil {
					for _, field := range structure.Fields.List {
						for _, name := range field.Names {
							if name.Name == n.Sel.Name {
								add(g.typeName(g.typeFiles[base], field.Type))
							}
						}
					}
				}
			}
		}
	case *ast.CallExpr:
		for _, fn := range lookup.findTargets(file, n.Fun) {
			if fn.decl.Type.Results != nil {
				for _, result := range fn.decl.Type.Results.List {
					add(g.typeName(fn.file, result.Type))
				}
			}
		}
	}
	return found
}
