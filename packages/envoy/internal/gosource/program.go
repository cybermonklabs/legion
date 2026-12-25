package gosource

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Program is the package in a directory and each package of its module it imports, at any depth,
// read from source and type-checked together. A package from outside the module is left empty, so
// an expression of its types has no type and a call of its functions resolves to nothing.
type Program struct {
	root, module string
	fset         *token.FileSet
	packages     map[string]*programPackage
	main         *programPackage
	decls        map[*types.Func]*ast.FuncDecl
	named        map[string]*ast.FuncDecl
	owners       map[ast.Node]*programPackage
	methods      map[string][]*types.Func
	fields       map[*types.Var][]programValue
	labels       map[*ast.FuncLit]string
	implementers map[*types.Func][]ast.Node
	params       map[types.Object]paramRef
	escaped      map[types.Object]bool
	assigned     map[types.Object][]programValue
	returns      map[*ast.FuncDecl]*flow
	flows        map[flowKey]flow
	static, full map[ast.Node][]ast.Node
	callers      map[*ast.FuncDecl][]callSite
}

type programPackage struct {
	files    []*ast.File
	pkg      *types.Package
	info     types.Info
	checking bool
}

type programValue struct {
	pkg    *programPackage
	expr   ast.Expr
	result int
}

type valueKey struct {
	obj    types.Object
	result int
}

type paramRef struct {
	owner ast.Node
	index int
}

// LoadProgram reads the package in dir, under root, the directory of module, and each package of
// module it imports.
func LoadProgram(root, module, dir string) (*Program, error) {
	rel, err := filepath.Rel(root, dir)
	if err != nil {
		return nil, err
	}
	path := module
	if rel != "." {
		path += "/" + filepath.ToSlash(rel)
	}
	p := &Program{root: root, module: module, fset: token.NewFileSet(), packages: map[string]*programPackage{},
		decls: map[*types.Func]*ast.FuncDecl{}, named: map[string]*ast.FuncDecl{}, owners: map[ast.Node]*programPackage{},
		methods: map[string][]*types.Func{}, fields: map[*types.Var][]programValue{}, labels: map[*ast.FuncLit]string{},
		implementers: map[*types.Func][]ast.Node{}, params: map[types.Object]paramRef{}, assigned: map[types.Object][]programValue{},
		returns: map[*ast.FuncDecl]*flow{}, flows: map[flowKey]flow{}, static: map[ast.Node][]ast.Node{}, full: map[ast.Node][]ast.Node{},
		callers: map[*ast.FuncDecl][]callSite{}, escaped: map[types.Object]bool{}}
	if p.main, err = p.load(path); err != nil {
		return nil, err
	}
	if p.main == nil {
		return nil, fmt.Errorf("%s holds no Go package", dir)
	}
	p.index()
	return p, nil
}

// Import is the program's importer while it type-checks a package.
func (p *Program) Import(path string) (*types.Package, error) {
	pkg, err := p.load(path)
	if err != nil {
		return nil, err
	}
	if pkg == nil {
		outside := types.NewPackage(path, outsideName(path))
		outside.MarkComplete()
		return outside, nil
	}
	return pkg.pkg, nil
}

func outsideName(path string) string {
	parts := strings.Split(path, "/")
	name := parts[len(parts)-1]
	if len(parts) > 1 && len(name) > 1 && name[0] == 'v' && strings.Trim(name[1:], "0123456789") == "" {
		name = parts[len(parts)-2]
	}
	name = strings.TrimPrefix(name, "go-")
	name, _, _ = strings.Cut(name, ".")
	return strings.ReplaceAll(name, "-", "")
}

func (p *Program) load(path string) (*programPackage, error) {
	if pkg, ok := p.packages[path]; ok {
		if pkg != nil && pkg.checking {
			return nil, fmt.Errorf("import cycle through %s", path)
		}
		return pkg, nil
	}
	if path != p.module && !strings.HasPrefix(path, p.module+"/") {
		p.packages[path] = nil
		return nil, nil
	}
	dir := filepath.Join(p.root, strings.TrimPrefix(path, p.module))
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		p.packages[path] = nil
		return nil, nil
	}
	files, err := ParseDir(p.fset, dir, BuildSelected)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		p.packages[path] = nil
		return nil, nil
	}
	pkg := &programPackage{files: files, pkg: types.NewPackage(path, files[0].Name.Name), checking: true, info: types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
	}}
	p.packages[path] = pkg
	config := types.Config{Importer: p, Error: func(error) {}}
	_ = types.NewChecker(&config, p.fset, pkg.pkg, &pkg.info).Files(files)
	pkg.checking = false
	return pkg, nil
}

func (p *Program) index() {
	for _, path := range slices.Sorted(maps.Keys(p.packages)) {
		pkg := p.packages[path]
		if pkg == nil {
			continue
		}
		for _, file := range pkg.files {
			for _, decl := range file.Decls {
				switch decl := decl.(type) {
				case *ast.FuncDecl:
					f, ok := pkg.info.Defs[decl.Name].(*types.Func)
					if !ok || decl.Body == nil {
						continue
					}
					p.decls[f] = decl
					p.named[funcName(f)] = decl
					p.owners[decl] = pkg
					if recv := f.Type().(*types.Signature).Recv(); recv != nil && !types.IsInterface(recv.Type()) {
						p.methods[f.Name()] = append(p.methods[f.Name()], f)
					}
					p.addParams(pkg, decl, decl.Type)
					ast.Inspect(decl.Body, func(node ast.Node) bool {
						if lit, ok := node.(*ast.FuncLit); ok {
							p.owners[lit] = pkg
							p.labels[lit] = decl.Name.Name
							p.addParams(pkg, lit, lit.Type)
						}
						return true
					})
				case *ast.GenDecl:
					for _, spec := range decl.Specs {
						value, ok := spec.(*ast.ValueSpec)
						if !ok {
							continue
						}
						for i, expr := range value.Values {
							label := "_"
							if i < len(value.Names) {
								label = value.Names[i].Name
							}
							p.labelLiterals(pkg, expr, label)
						}
					}
				}
			}
			p.collectValues(pkg, file)
		}
	}
	for node, pkg := range p.owners {
		ast.Inspect(bodyOf(node), func(x ast.Node) bool {
			if _, ok := x.(*ast.FuncLit); ok {
				return false
			}
			if call, ok := x.(*ast.CallExpr); ok {
				if decl := p.staticDecl(pkg, call); decl != nil {
					p.callers[decl] = append(p.callers[decl], callSite{pkg, call})
				}
			}
			return true
		})
	}
	for node, pkg := range p.owners {
		p.static[node], p.full[node] = p.edges(pkg, node)
	}
}

func (p *Program) addParams(pkg *programPackage, owner ast.Node, fn *ast.FuncType) {
	if fn.Params == nil {
		return
	}
	index := 0
	for _, field := range fn.Params.List {
		if len(field.Names) == 0 {
			index++
		}
		for _, name := range field.Names {
			if obj := pkg.info.Defs[name]; obj != nil {
				p.params[obj] = paramRef{owner, index}
			}
			index++
		}
	}
}

func funcName(f *types.Func) string {
	name := f.Pkg().Path() + "."
	if recv := f.Type().(*types.Signature).Recv(); recv != nil {
		t := recv.Type()
		if pointer, ok := t.(*types.Pointer); ok {
			t = pointer.Elem()
		}
		if named, ok := t.(*types.Named); ok {
			name += named.Obj().Name() + "."
		}
	}
	return name + f.Name()
}

func (p *Program) labelLiterals(pkg *programPackage, expr ast.Expr, label string) {
	switch expr := ast.Unparen(expr).(type) {
	case *ast.FuncLit:
		ast.Inspect(expr, func(node ast.Node) bool {
			if lit, ok := node.(*ast.FuncLit); ok {
				p.owners[lit] = pkg
				p.labels[lit] = label
				p.addParams(pkg, lit, lit.Type)
			}
			return true
		})
	case *ast.UnaryExpr:
		p.labelLiterals(pkg, expr.X, label)
	case *ast.CompositeLit:
		_, isStruct := underlying(pkg.info.Types[expr].Type).(*types.Struct)
		for i, element := range expr.Elts {
			value, key := element, strconv.Itoa(i)
			if pair, ok := element.(*ast.KeyValueExpr); ok {
				value, key = pair.Value, exprText(pair.Key)
			} else if name := elementName(element); name != "" {
				key = name
			}
			if isStruct {
				p.labelLiterals(pkg, value, label+"."+key)
			} else {
				p.labelLiterals(pkg, value, label+"["+key+"]")
			}
		}
	default:
		ast.Inspect(expr, func(node ast.Node) bool {
			if lit, ok := node.(*ast.FuncLit); ok {
				p.labelLiterals(pkg, lit, label)
				return false
			}
			return true
		})
	}
}

func elementName(element ast.Expr) string {
	literal, ok := ast.Unparen(element).(*ast.CompositeLit)
	if !ok {
		return ""
	}
	for _, field := range literal.Elts {
		pair, ok := field.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if key, ok := pair.Key.(*ast.Ident); ok && (key.Name == "name" || key.Name == "Name") {
			if text, ok := pair.Value.(*ast.BasicLit); ok && text.Kind == token.STRING {
				if unquoted, err := strconv.Unquote(text.Value); err == nil {
					return unquoted
				}
			}
			return exprText(pair.Value)
		}
	}
	return ""
}

func exprText(expr ast.Expr) string {
	if name, err := callee(expr); err == nil {
		return name
	}
	switch e := expr.(type) {
	case *ast.BasicLit:
		return e.Value
	case *ast.IndexExpr:
		return exprText(e.X) + "[" + exprText(e.Index) + "]"
	}
	return fmt.Sprintf("%T", expr)
}

func underlying(t types.Type) types.Type {
	if t == nil {
		return nil
	}
	if pointer, ok := t.Underlying().(*types.Pointer); ok {
		t = pointer.Elem()
	}
	return t.Underlying()
}

func (p *Program) collectValues(pkg *programPackage, file *ast.File) {
	ast.Inspect(file, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.CompositeLit:
			fields, ok := underlying(pkg.info.Types[node].Type).(*types.Struct)
			if !ok {
				return true
			}
			for i, element := range node.Elts {
				if pair, ok := element.(*ast.KeyValueExpr); ok {
					if key, ok := pair.Key.(*ast.Ident); ok {
						if field, ok := pkg.info.Uses[key].(*types.Var); ok {
							p.addField(field, programValue{pkg, pair.Value, 0})
						}
					}
				} else if i < fields.NumFields() {
					p.addField(fields.Field(i), programValue{pkg, element, 0})
				}
			}
		case *ast.AssignStmt:
			for i, lhs := range node.Lhs {
				value, result := node.Rhs[0], i
				if len(node.Rhs) == len(node.Lhs) {
					value, result = node.Rhs[i], 0
				} else if len(node.Rhs) != 1 {
					continue
				}
				p.store(pkg, lhs, programValue{pkg, value, result})
			}
		case *ast.SendStmt:
			p.store(pkg, node.Chan, programValue{pkg, node.Value, 0})
			p.escape(pkg, node.Value)
		case *ast.RangeStmt:
			for _, variable := range []ast.Expr{node.Key, node.Value} {
				if id, ok := variable.(*ast.Ident); ok {
					p.store(pkg, id, programValue{pkg, node.X, 0})
				}
			}
		case *ast.ValueSpec:
			for i, name := range node.Names {
				switch {
				case len(node.Values) == len(node.Names):
					p.assigned[pkg.info.Defs[name]] = append(p.assigned[pkg.info.Defs[name]], programValue{pkg, node.Values[i], 0})
				case len(node.Values) == 1:
					p.assigned[pkg.info.Defs[name]] = append(p.assigned[pkg.info.Defs[name]], programValue{pkg, node.Values[0], i})
				}
			}
		}
		return true
	})
}

func (p *Program) store(pkg *programPackage, target ast.Expr, value programValue) {
	switch target := ast.Unparen(target).(type) {
	case *ast.Ident:
		obj := pkg.info.Defs[target]
		if obj == nil {
			obj = pkg.info.Uses[target]
		}
		p.assigned[obj] = append(p.assigned[obj], value)
		if obj != nil && obj.Pkg() != nil && obj.Parent() == obj.Pkg().Scope() {
			p.escape(value.pkg, value.expr)
		}
	case *ast.SelectorExpr:
		if selection := pkg.info.Selections[target]; selection != nil && selection.Kind() == types.FieldVal {
			p.addField(selection.Obj().(*types.Var), value)
		} else if v, ok := pkg.info.Uses[target.Sel].(*types.Var); ok {
			p.assigned[v] = append(p.assigned[v], value)
			p.escape(value.pkg, value.expr)
		}
	case *ast.IndexExpr:
		p.store(pkg, target.X, value)
	}
}

func (p *Program) addField(field *types.Var, value programValue) {
	field = field.Origin()
	p.fields[field] = append(p.fields[field], value)
	p.escape(value.pkg, value.expr)
}

func (p *Program) escape(pkg *programPackage, expr ast.Expr) {
	switch e := ast.Unparen(expr).(type) {
	case *ast.Ident:
		if obj := pkg.info.Uses[e]; obj != nil {
			if _, ok := p.params[obj]; ok {
				p.escaped[obj] = true
			}
		}
	case *ast.UnaryExpr:
		p.escape(pkg, e.X)
	case *ast.KeyValueExpr:
		p.escape(pkg, e.Value)
	case *ast.CompositeLit:
		for _, element := range e.Elts {
			p.escape(pkg, element)
		}
	case *ast.CallExpr:
		if builtin, ok := pkg.info.Uses[calledIdent(e.Fun)].(*types.Builtin); ok && builtin.Name() == "append" {
			for _, arg := range e.Args {
				p.escape(pkg, arg)
			}
		}
	}
}

func (p *Program) edges(pkg *programPackage, node ast.Node) (static, full []ast.Node) {
	body := bodyOf(node)
	if body == nil {
		return nil, nil
	}
	seenStatic, seenFull := map[ast.Node]bool{}, map[ast.Node]bool{}
	add := func(to *[]ast.Node, seen map[ast.Node]bool, targets ...ast.Node) {
		for _, target := range targets {
			if target != nil && !seen[target] {
				seen[target] = true
				*to = append(*to, target)
			}
		}
	}
	ast.Inspect(body, func(x ast.Node) bool {
		switch x := x.(type) {
		case *ast.CallExpr:
			if decl := p.staticDecl(pkg, x); decl != nil {
				add(&static, seenStatic, decl)
			}
			add(&full, seenFull, p.fieldTargets(pkg, x)...)
			if fun := ast.Unparen(x.Fun); p.callsValue(pkg, fun) {
				targets, _ := p.funcValue(pkg, fun, 0, map[valueKey]bool{})
				add(&full, seenFull, targets...)
			}
		case *ast.Ident:
			if f, ok := pkg.info.Uses[x].(*types.Func); ok {
				add(&full, seenFull, p.funcTargets(f)...)
			}
		}
		return true
	})
	add(&full, seenFull, static...)
	return static, full
}

type callSite struct {
	pkg  *programPackage
	call *ast.CallExpr
}
