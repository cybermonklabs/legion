package gosource

import (
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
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

// Statements is how a reading finds the effect it seeks in calls that pass a statement. Slots
// holds, for each called function or method name, the position of the argument that is the
// statement; a function of the module that passes one of its parameters on to such an argument
// takes a statement at that parameter too. Always names the calls that have the effect whatever
// they pass. Judge reports whether a statement has the effect, from the constant text it holds,
// or the constant parts it is built from joined by " _ ". A statement of no known text, built
// from no parameter, has the effect.
type Statements struct {
	Slots  map[string]int
	Always []string
	Judge  func(text string) bool
}

// Call is one call that a function of the program's package makes to a function outside it, or
// that has the effect itself, on a path from an entry function through the package's own
// functions. Key is the calling function's name, or a closure's place in a package variable, and
// the callee. Effect is how the call reaches a call with the effect, through any call, function
// value, field holding a function, or method of an interface, or "" where it reaches none.
// Reaches holds each target the call reaches through calls of named functions and methods alone,
// with how.
type Call struct {
	Key, At string
	Started bool
	Effect  string
	Reaches map[string]string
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
	if literal, ok := expr.(*ast.BasicLit); ok {
		return literal.Value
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

func bodyOf(node ast.Node) *ast.BlockStmt {
	switch node := node.(type) {
	case *ast.FuncDecl:
		return node.Body
	case *ast.FuncLit:
		return node.Body
	}
	return nil
}

func calledIdent(fun ast.Expr) *ast.Ident {
	fun = ast.Unparen(fun)
	switch e := fun.(type) {
	case *ast.IndexExpr:
		fun = e.X
	case *ast.IndexListExpr:
		fun = e.X
	}
	switch e := fun.(type) {
	case *ast.Ident:
		return e
	case *ast.SelectorExpr:
		return e.Sel
	}
	return nil
}

func (p *Program) staticDecl(pkg *programPackage, call *ast.CallExpr) *ast.FuncDecl {
	id := calledIdent(call.Fun)
	if id == nil {
		return nil
	}
	f, ok := pkg.info.Uses[id].(*types.Func)
	if !ok || interfaceMethod(f) {
		return nil
	}
	return p.decls[f.Origin()]
}

func (p *Program) fieldTargets(pkg *programPackage, call *ast.CallExpr) []ast.Node {
	selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	selection := pkg.info.Selections[selector]
	if selection == nil || selection.Kind() != types.FieldVal {
		return nil
	}
	var targets []ast.Node
	for _, value := range p.fields[selection.Obj().(*types.Var).Origin()] {
		found, _ := p.funcValue(value.pkg, value.expr, value.result, map[valueKey]bool{})
		targets = append(targets, found...)
	}
	return targets
}

func (p *Program) funcValue(pkg *programPackage, expr ast.Expr, result int, seen map[valueKey]bool) ([]ast.Node, []ast.Expr) {
	switch e := ast.Unparen(expr).(type) {
	case *ast.FuncLit:
		return []ast.Node{e}, nil
	case *ast.UnaryExpr:
		return p.funcValue(pkg, e.X, 0, seen)
	case *ast.CallExpr:
		if !pkg.info.Types[e.Fun].IsType() {
			return p.returnedValues(pkg, e, result, seen)
		}
		if len(e.Args) == 1 {
			return p.funcValue(pkg, e.Args[0], 0, seen)
		}
	case *ast.Ident:
		return p.namedValue(pkg, e, expr, seen)
	case *ast.SelectorExpr:
		if selection := pkg.info.Selections[e]; selection != nil && selection.Kind() == types.FieldVal {
			field := selection.Obj().(*types.Var).Origin()
			return p.storedValues(p.fields[field], field, seen)
		}
		return p.namedValue(pkg, e.Sel, expr, seen)
	case *ast.CompositeLit:
		return p.eachValue(pkg, e.Elts, seen)
	case *ast.SliceExpr:
		return p.funcValue(pkg, e.X, 0, seen)
	case *ast.IndexExpr:
		if f, ok := pkg.info.Uses[calledIdent(e)].(*types.Func); ok {
			return p.funcTargets(f), nil
		}
		return p.funcValue(pkg, e.X, 0, seen)
	case *ast.IndexListExpr:
		if f, ok := pkg.info.Uses[calledIdent(e)].(*types.Func); ok {
			return p.funcTargets(f), nil
		}
	}
	return nil, []ast.Expr{expr}
}

func (p *Program) eachValue(pkg *programPackage, exprs []ast.Expr, seen map[valueKey]bool) ([]ast.Node, []ast.Expr) {
	var targets []ast.Node
	var unfollowed []ast.Expr
	for _, expr := range exprs {
		if pair, ok := expr.(*ast.KeyValueExpr); ok {
			expr = pair.Value
		}
		found, missed := p.funcValue(pkg, expr, 0, seen)
		targets, unfollowed = append(targets, found...), append(unfollowed, missed...)
	}
	return targets, unfollowed
}

func (p *Program) namedValue(pkg *programPackage, id *ast.Ident, expr ast.Expr, seen map[valueKey]bool) ([]ast.Node, []ast.Expr) {
	switch obj := pkg.info.Uses[id].(type) {
	case *types.Func:
		return p.funcTargets(obj), nil
	case *types.Var:
		values := p.assigned[obj]
		if ref, ok := p.params[obj]; ok && p.escaped[obj] {
			values = append(slices.Clip(values), p.arguments(ref)...)
		}
		return p.storedValues(values, obj, seen)
	case nil, *types.Nil:
		return nil, nil
	}
	return nil, []ast.Expr{expr}
}

func (p *Program) arguments(ref paramRef) []programValue {
	decl, ok := ref.owner.(*ast.FuncDecl)
	if !ok || p.owners[decl] == p.main {
		return nil
	}
	params := p.owners[decl].info.Defs[decl.Name].Type().(*types.Signature)
	var values []programValue
	for _, site := range p.callers[decl] {
		args, index := site.call.Args, ref.index
		if selector, ok := ast.Unparen(site.call.Fun).(*ast.SelectorExpr); ok {
			if selection := site.pkg.info.Selections[selector]; selection != nil && selection.Kind() == types.MethodExpr {
				index++
			}
		}
		if len(args) == 1 {
			if _, tuple := site.pkg.info.Types[args[0]].Type.(*types.Tuple); tuple {
				values = append(values, programValue{site.pkg, args[0], index})
				continue
			}
		}
		last := index + 1
		if params.Variadic() && ref.index == params.Params().Len()-1 {
			last = len(args)
		}
		for _, arg := range args[min(index, len(args)):min(last, len(args))] {
			values = append(values, programValue{site.pkg, arg, 0})
		}
	}
	return values
}

func (p *Program) storedValues(values []programValue, v *types.Var, seen map[valueKey]bool) ([]ast.Node, []ast.Expr) {
	if seen[valueKey{v, 0}] {
		return nil, nil
	}
	seen[valueKey{v, 0}] = true
	var targets []ast.Node
	var unfollowed []ast.Expr
	for _, value := range values {
		found, missed := p.funcValue(value.pkg, value.expr, value.result, seen)
		targets, unfollowed = append(targets, found...), append(unfollowed, missed...)
	}
	return targets, unfollowed
}

func (p *Program) returnedValues(pkg *programPackage, call *ast.CallExpr, result int, seen map[valueKey]bool) ([]ast.Node, []ast.Expr) {
	var targets, callees []ast.Node
	var unfollowed []ast.Expr
	id := calledIdent(call.Fun)
	if id != nil && pkg.info.Uses[id] == nil {
		for _, arg := range call.Args {
			if holdsFunc(pkg.info.Types[arg].Type) {
				found, missed := p.funcValue(pkg, arg, 0, seen)
				targets, unfollowed = append(targets, found...), append(unfollowed, missed...)
			}
		}
		return targets, unfollowed
	}
	switch f := pkg.info.Uses[id].(type) {
	case *types.Builtin:
		if f.Name() == "append" {
			return p.eachValue(pkg, call.Args, seen)
		}
		return nil, nil
	case *types.Func:
		if seen[valueKey{f.Origin(), result}] {
			return nil, nil
		}
		seen[valueKey{f.Origin(), result}] = true
		callees = p.funcTargets(f)
	default:
		callees, unfollowed = p.funcValue(pkg, call.Fun, 0, seen)
	}
	for _, callee := range callees {
		found, missed := p.returnedBy(callee, result, seen)
		targets, unfollowed = append(targets, found...), append(unfollowed, missed...)
	}
	return targets, unfollowed
}

func (p *Program) returnedBy(callee ast.Node, result int, seen map[valueKey]bool) ([]ast.Node, []ast.Expr) {
	pkg := p.owners[callee]
	var signature *types.Signature
	switch callee := callee.(type) {
	case *ast.FuncDecl:
		signature, _ = pkg.info.Defs[callee.Name].Type().(*types.Signature)
	case *ast.FuncLit:
		signature, _ = pkg.info.Types[callee].Type.(*types.Signature)
	}
	var targets []ast.Node
	var unfollowed []ast.Expr
	follow := func(found []ast.Node, missed []ast.Expr) {
		targets, unfollowed = append(targets, found...), append(unfollowed, missed...)
	}
	ast.Inspect(bodyOf(callee), func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			switch {
			case len(node.Results) == 0:
				if signature != nil && result < signature.Results().Len() {
					named := signature.Results().At(result)
					follow(p.storedValues(p.assigned[named], named, seen))
				}
			case len(node.Results) == 1:
				follow(p.funcValue(pkg, node.Results[0], result, seen))
			case result < len(node.Results):
				follow(p.funcValue(pkg, node.Results[result], 0, seen))
			}
		}
		return true
	})
	return targets, unfollowed
}

func holdsFunc(t types.Type) bool {
	for range 8 {
		if t == nil {
			return false
		}
		switch u := t.Underlying().(type) {
		case *types.Signature:
			return true
		case *types.Slice:
			t = u.Elem()
		case *types.Array:
			t = u.Elem()
		case *types.Map:
			t = u.Elem()
		case *types.Chan:
			t = u.Elem()
		default:
			return false
		}
	}
	return false
}

func funcTyped(t types.Type) bool {
	if t == nil {
		return false
	}
	_, ok := t.Underlying().(*types.Signature)
	return ok
}

func (p *Program) callsValue(pkg *programPackage, fun ast.Expr) bool {
	switch fun := fun.(type) {
	case *ast.Ident:
		_, ok := pkg.info.Uses[fun].(*types.Var)
		return ok
	case *ast.SelectorExpr:
		_, ok := pkg.info.Uses[fun.Sel].(*types.Var)
		return ok && pkg.info.Selections[fun] == nil
	case *ast.IndexExpr, *ast.IndexListExpr:
		_, ok := pkg.info.Uses[calledIdent(fun)].(*types.Var)
		return ok
	case *ast.CallExpr, *ast.TypeAssertExpr:
		return true
	}
	return false
}

func interfaceMethod(f *types.Func) bool {
	recv := f.Type().(*types.Signature).Recv()
	return recv != nil && types.IsInterface(recv.Type())
}

func (p *Program) funcTargets(f *types.Func) []ast.Node {
	f = f.Origin()
	if !interfaceMethod(f) {
		if decl := p.decls[f]; decl != nil {
			return []ast.Node{decl}
		}
		return nil
	}
	if targets, ok := p.implementers[f]; ok {
		return targets
	}
	iface, _ := f.Type().(*types.Signature).Recv().Type().Underlying().(*types.Interface)
	var targets []ast.Node
	for _, method := range p.methods[f.Name()] {
		if iface == nil || mayImplement(method, iface) {
			targets = append(targets, p.decls[method])
		}
	}
	p.implementers[f] = targets
	return targets
}

func mayImplement(method *types.Func, iface *types.Interface) bool {
	recv := method.Type().(*types.Signature).Recv().Type()
	if pointer, ok := recv.(*types.Pointer); ok {
		recv = pointer.Elem()
	}
	named, ok := recv.(*types.Named)
	if !ok {
		return true
	}
	embedsOutside := false
	if fields, ok := named.Underlying().(*types.Struct); ok {
		for i := range fields.NumFields() {
			embedsOutside = embedsOutside || fields.Field(i).Embedded() && fields.Field(i).Type() == types.Typ[types.Invalid]
		}
	}
	set := types.NewMethodSet(types.NewPointer(named))
	for i := range iface.NumMethods() {
		want := iface.Method(i)
		found := set.Lookup(want.Pkg(), want.Name())
		if found == nil {
			if want.Name() == method.Name() || !embedsOutside {
				return false
			}
			continue
		}
		have, ok := found.Obj().(*types.Func)
		if !ok || !sameShape(have.Type().(*types.Signature), want.Type().(*types.Signature)) {
			return false
		}
	}
	return true
}

func sameShape(have, want *types.Signature) bool {
	return have.Params().Len() == want.Params().Len() && have.Results().Len() == want.Results().Len() && have.Variadic() == want.Variadic()
}

type flow struct {
	fragments []string
	params    map[paramRef]bool
}

func (f *flow) merge(other flow) {
	f.fragments = append(f.fragments, other.fragments...)
	for ref := range other.params {
		if f.params == nil {
			f.params = map[paramRef]bool{}
		}
		f.params[ref] = true
	}
}

func (f flow) carrying(params bool) flow {
	if !params {
		f.params = nil
	}
	return f
}

const flowDepth = 4

type flowKey struct {
	expr  ast.Expr
	depth int
}

func textual(t types.Type) bool {
	if t == nil || t == types.Typ[types.Invalid] {
		return true
	}
	if tuple, ok := t.(*types.Tuple); ok {
		for i := range tuple.Len() {
			if textual(tuple.At(i).Type()) {
				return true
			}
		}
		return false
	}
	switch u := t.Underlying().(type) {
	case *types.Basic:
		return u.Info()&types.IsString != 0 || u.Kind() == types.Invalid
	case *types.Slice:
		return textual(u.Elem())
	case *types.Array:
		return textual(u.Elem())
	case *types.Map:
		return textual(u.Key()) || textual(u.Elem())
	}
	return false
}

func stringTyped(t types.Type) bool {
	return types.Identical(t, types.Typ[types.String])
}

func (p *Program) flowOf(pkg *programPackage, expr ast.Expr, depth int) flow {
	key := flowKey{expr, depth}
	if f, ok := p.flows[key]; ok {
		return f
	}
	p.flows[key] = flow{}
	var f flow
	ast.Inspect(expr, func(node ast.Node) bool {
		sub, ok := node.(ast.Expr)
		if !ok {
			return true
		}
		if value := pkg.info.Types[sub].Value; value != nil && value.Kind() == constant.String {
			f.fragments = append(f.fragments, constant.StringVal(value))
			return false
		}
		switch e := sub.(type) {
		case *ast.FuncLit:
			return false
		case *ast.IndexExpr:
			f.merge(p.flowOf(pkg, e.X, depth))
			return false
		case *ast.SliceExpr:
			f.merge(p.flowOf(pkg, e.X, depth))
			return false
		case *ast.Ident:
			obj := pkg.info.Uses[e]
			if obj == nil || !textual(obj.Type()) {
				return false
			}
			if ref, ok := p.params[obj]; ok {
				if stringTyped(obj.Type()) {
					f.merge(flow{params: map[paramRef]bool{ref: true}})
				}
			} else if depth > 0 {
				shared := obj.Pkg() != nil && obj.Parent() == obj.Pkg().Scope()
				for _, value := range p.assigned[obj] {
					f.merge(p.flowOf(value.pkg, value.expr, depth-1).carrying(!shared))
				}
			}
			return false
		case *ast.SelectorExpr:
			if selection := pkg.info.Selections[e]; selection != nil && selection.Kind() == types.FieldVal {
				if field := selection.Obj().(*types.Var); depth > 0 && textual(field.Type()) {
					for _, value := range p.fields[field.Origin()] {
						f.merge(p.flowOf(value.pkg, value.expr, depth-1).carrying(false))
					}
				}
				return false
			}
		case *ast.CallExpr:
			decl := p.staticDecl(pkg, e)
			if decl == nil {
				return true
			}
			if depth > 0 && textual(pkg.info.Types[e].Type) {
				returned := p.returnFlow(decl)
				f.fragments = append(f.fragments, returned.fragments...)
				for ref := range returned.params {
					if ref.owner == decl && ref.index < len(e.Args) {
						f.merge(p.flowOf(pkg, e.Args[ref.index], depth-1))
					}
				}
			}
			return false
		}
		return true
	})
	slices.Sort(f.fragments)
	f.fragments = slices.Compact(f.fragments)
	p.flows[key] = f
	return f
}

func (p *Program) returnFlow(decl *ast.FuncDecl) flow {
	if returned, ok := p.returns[decl]; ok {
		if returned == nil {
			return flow{}
		}
		return *returned
	}
	p.returns[decl] = nil
	var f flow
	pkg := p.owners[decl]
	ast.Inspect(decl.Body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			for _, result := range node.Results {
				if textual(pkg.info.Types[result].Type) {
					f.merge(p.flowOf(pkg, result, flowDepth-1))
				}
			}
		}
		return true
	})
	p.returns[decl] = &f
	return f
}

type callSite struct {
	pkg  *programPackage
	call *ast.CallExpr
}

func calledName(call *ast.CallExpr) string {
	if id := calledIdent(call.Fun); id != nil {
		return id.Name
	}
	return ""
}

func (p *Program) sinks(statements Statements) map[ast.Node]map[int]bool {
	sinks := map[ast.Node]map[int]bool{}
	var queue []callSite
	for node, pkg := range p.owners {
		ast.Inspect(bodyOf(node), func(x ast.Node) bool {
			if _, ok := x.(*ast.FuncLit); ok && x != node {
				return false
			}
			if call, ok := x.(*ast.CallExpr); ok {
				if _, ok := statements.Slots[calledName(call)]; ok {
					queue = append(queue, callSite{pkg, call})
				}
			}
			return true
		})
	}
	for len(queue) > 0 {
		site := queue[0]
		queue = queue[1:]
		for _, position := range p.slots(site.pkg, site.call, statements, sinks) {
			for ref := range p.flowOf(site.pkg, site.call.Args[position], flowDepth).params {
				if sinks[ref.owner][ref.index] {
					continue
				}
				if sinks[ref.owner] == nil {
					sinks[ref.owner] = map[int]bool{}
				}
				sinks[ref.owner][ref.index] = true
				if decl, ok := ref.owner.(*ast.FuncDecl); ok {
					queue = append(queue, p.callers[decl]...)
				}
			}
		}
	}
	return sinks
}

func (p *Program) slots(pkg *programPackage, call *ast.CallExpr, statements Statements, sinks map[ast.Node]map[int]bool) []int {
	var positions []int
	if decl := p.staticDecl(pkg, call); decl != nil {
		for position := range sinks[decl] {
			if position < len(call.Args) {
				positions = append(positions, position)
			}
		}
	} else if position, ok := statements.Slots[calledName(call)]; ok && position < len(call.Args) {
		positions = append(positions, position)
	}
	return slices.DeleteFunc(positions, func(position int) bool { return !textual(pkg.info.Types[call.Args[position]].Type) })
}

func (p *Program) effect(pkg *programPackage, call *ast.CallExpr, statements Statements, sinks map[ast.Node]map[int]bool) bool {
	if selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok && slices.Contains(statements.Always, selector.Sel.Name) {
		return true
	}
	for _, position := range p.slots(pkg, call, statements, sinks) {
		arg := call.Args[position]
		if value := pkg.info.Types[arg].Value; value != nil && value.Kind() == constant.String {
			if statements.Judge(constant.StringVal(value)) {
				return true
			}
			continue
		}
		f := p.flowOf(pkg, arg, flowDepth)
		switch {
		case len(f.fragments) > 0:
			if statements.Judge(strings.Join(f.fragments, " _ ")) {
				return true
			}
		case len(f.params) == 0:
			return true
		}
	}
	return false
}

// Calls walks every function of the program's package that entry, a function of it, reaches,
// started or in line, and answers each call they make that has the effect statements finds or
// reaches it or one of targets, each an import path, a dot, an optional receiver type and a dot,
// and a function name: a call of a function outside the package, or a call with the effect itself.
// A variable or a call's result, called or passed as a function, is followed to each function
// the program assigns the variable or the called function returns, an element of a slice, map
// or channel to each function the program puts in it, and a parameter that a function outside
// the package stores in a field, a package variable, a slice, a map or a channel to the argument
// of each call of that function; this holds in the functions outside the package that a call
// reaches too, and Calls fails, naming each by file and line, on a function value of the
// package's own functions it cannot follow so.
func (p *Program) Calls(entry string, statements Statements, targets []string) ([]Call, error) {
	var start *ast.FuncDecl
	for node, pkg := range p.owners {
		if decl, ok := node.(*ast.FuncDecl); ok && pkg == p.main && decl.Recv == nil && decl.Name.Name == entry {
			start = decl
		}
	}
	if start == nil {
		return nil, fmt.Errorf("%s declares no function %s", p.main.pkg.Path(), entry)
	}
	sinks := p.sinks(statements)
	leaf := func(pkg *programPackage, call *ast.CallExpr) bool { return p.effect(pkg, call, statements, sinks) }
	leaves := map[ast.Node]string{}
	for node, pkg := range p.owners {
		ast.Inspect(bodyOf(node), func(x ast.Node) bool {
			if call, ok := x.(*ast.CallExpr); ok && leaves[node] == "" && leaf(pkg, call) {
				leaves[node] = exprText(call.Fun) + " at " + p.position(call.Pos())
			}
			return leaves[node] == ""
		})
	}
	reaches := map[string]reached{}
	for _, target := range targets {
		decl := p.named[target]
		if decl == nil {
			return nil, fmt.Errorf("the target %s is no function the program declares", target)
		}
		reaches[target] = reach(p.static, map[ast.Node]string{decl: target})
	}
	walk := &bootWalk{p: p, leaf: leaf, effects: reach(p.full, leaves), reaches: reaches, visited: map[bootVisit]bool{}, calls: map[string]*Call{}, unresolved: map[string]bool{}}
	walk.visit(start, false)
	if len(walk.unresolved) > 0 {
		return nil, errors.New(strings.Join(slices.Sorted(maps.Keys(walk.unresolved)), "\n"))
	}
	var calls []Call
	for _, id := range slices.Sorted(maps.Keys(walk.calls)) {
		calls = append(calls, *walk.calls[id])
	}
	return calls, nil
}

func (p *Program) position(pos token.Pos) string {
	at := p.fset.Position(pos)
	if rel, err := filepath.Rel(p.root, at.Filename); err == nil {
		at.Filename = filepath.ToSlash(rel)
	}
	return at.Filename + ":" + strconv.Itoa(at.Line)
}

func (p *Program) nodeName(node ast.Node) string {
	switch node := node.(type) {
	case *ast.FuncDecl:
		if f, ok := p.owners[node].info.Defs[node.Name].(*types.Func); ok {
			return strings.TrimPrefix(funcName(f), p.module+"/")
		}
	case *ast.FuncLit:
		return "the closure of " + p.labels[node] + " at " + p.position(node.Pos())
	}
	return "?"
}

type reached struct {
	next   map[ast.Node]ast.Node
	leaves map[ast.Node]string
}

func reach(graph map[ast.Node][]ast.Node, leaves map[ast.Node]string) reached {
	callers := map[ast.Node][]ast.Node{}
	for from, tos := range graph {
		for _, to := range tos {
			callers[to] = append(callers[to], from)
		}
	}
	r := reached{next: map[ast.Node]ast.Node{}, leaves: leaves}
	var queue []ast.Node
	for node := range leaves {
		queue = append(queue, node)
	}
	for len(queue) > 0 {
		node := queue[0]
		queue = queue[1:]
		for _, caller := range callers[node] {
			if !r.has(caller) {
				r.next[caller] = node
				queue = append(queue, caller)
			}
		}
	}
	return r
}

func (r reached) has(node ast.Node) bool {
	_, leaf := r.leaves[node]
	_, path := r.next[node]
	return leaf || path
}

func (p *Program) describe(r reached, node ast.Node) string {
	var steps []string
	for range 12 {
		if leaf, ok := r.leaves[node]; ok {
			return strings.Join(append(steps, p.nodeName(node), leaf), " → ")
		}
		steps = append(steps, p.nodeName(node))
		node = r.next[node]
	}
	return strings.Join(append(steps, "…"), " → ")
}

type bootVisit struct {
	node    ast.Node
	started bool
}

type bootWalk struct {
	p          *Program
	leaf       func(*programPackage, *ast.CallExpr) bool
	effects    reached
	reaches    map[string]reached
	visited    map[bootVisit]bool
	calls      map[string]*Call
	unresolved map[string]bool
}

func (w *bootWalk) visit(node ast.Node, started bool) {
	if w.visited[bootVisit{node, started}] {
		return
	}
	w.visited[bootVisit{node, started}] = true
	label := ""
	switch node := node.(type) {
	case *ast.FuncDecl:
		label = node.Name.Name
	case *ast.FuncLit:
		label = w.p.labels[node]
	}
	w.walk(w.p.owners[node], label, bodyOf(node), started)
}

func (w *bootWalk) walk(pkg *programPackage, label string, body ast.Node, started bool) {
	if body == nil {
		return
	}
	ast.Inspect(body, func(x ast.Node) bool {
		switch x := x.(type) {
		case *ast.GoStmt:
			w.call(pkg, label, x.Call, true)
			return false
		case *ast.CallExpr:
			w.call(pkg, label, x, started)
			return false
		case *ast.FuncLit:
			w.walk(pkg, label, x.Body, started)
			return false
		}
		return true
	})
}

func (w *bootWalk) operand(pkg *programPackage, label string, expr ast.Expr, started, lexical bool) []ast.Node {
	var values []ast.Node
	ast.Inspect(expr, func(x ast.Node) bool {
		switch x := x.(type) {
		case *ast.CallExpr:
			w.call(pkg, label, x, started)
			if funcTyped(pkg.info.Types[x].Type) {
				values = append(values, w.resolve(pkg, label, x)...)
			}
			return false
		case *ast.FuncLit:
			if lexical {
				w.walk(pkg, label, x.Body, started)
			} else {
				values = append(values, x)
			}
			return false
		case *ast.Ident:
			switch obj := pkg.info.Uses[x].(type) {
			case *types.Func:
				values = append(values, w.p.funcTargets(obj)...)
			case *types.Var:
				if _, ok := obj.Type().Underlying().(*types.Signature); ok && !obj.IsField() {
					values = append(values, w.resolve(pkg, label, x)...)
				}
			}
		}
		return true
	})
	return values
}

func (w *bootWalk) resolve(pkg *programPackage, label string, expr ast.Expr) []ast.Node {
	targets, unfollowed := w.p.funcValue(pkg, expr, 0, map[valueKey]bool{})
	for _, value := range unfollowed {
		problem := fmt.Sprintf("%s: %s: %s is a function value this reading cannot resolve to the functions it may hold",
			w.p.position(expr.Pos()), label, types.ExprString(expr))
		if value != expr {
			problem += fmt.Sprintf(": it cannot follow %s at %s", types.ExprString(value), w.p.position(value.Pos()))
		}
		w.unresolved[problem] = true
	}
	return targets
}

func (w *bootWalk) split(nodes []ast.Node) (inside, outside []ast.Node) {
	for _, node := range nodes {
		if w.p.owners[node] == w.p.main {
			inside = append(inside, node)
		} else {
			outside = append(outside, node)
		}
	}
	return inside, outside
}

func (w *bootWalk) call(pkg *programPackage, label string, call *ast.CallExpr, started bool) {
	if methodGo(call) && len(call.Args) == 1 {
		if lit, ok := ast.Unparen(call.Args[0]).(*ast.FuncLit); ok {
			w.walk(pkg, label, lit.Body, true)
			return
		}
		if made, ok := ast.Unparen(call.Args[0]).(*ast.CallExpr); ok {
			w.call(pkg, label, made, started)
		}
		inside, outside := w.split(w.resolve(pkg, label, call.Args[0]))
		for _, node := range inside {
			w.visit(node, true)
		}
		w.record(pkg, label, call.Args[0], call, outside, nil, true)
		return
	}
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.FuncLit:
		w.walk(pkg, label, fun.Body, started)
	case *ast.SelectorExpr:
		w.operand(pkg, label, fun.X, started, true)
	case *ast.CallExpr:
		w.call(pkg, label, fun, started)
	}
	var targets []ast.Node
	if decl := w.p.staticDecl(pkg, call); decl != nil {
		targets = append(targets, decl)
	}
	targets = append(targets, w.p.fieldTargets(pkg, call)...)
	if id := calledIdent(call.Fun); id != nil {
		if f, ok := pkg.info.Uses[id].(*types.Func); ok {
			targets = append(targets, w.p.funcTargets(f)...)
		}
	}
	if fun := ast.Unparen(call.Fun); w.p.callsValue(pkg, fun) {
		targets = append(targets, w.resolve(pkg, label, fun)...)
	}
	inside, outside := w.split(targets)
	lexical := len(outside) == 0 && len(inside) > 0
	var values []ast.Node
	for _, arg := range call.Args {
		values = append(values, w.operand(pkg, label, arg, started, lexical)...)
	}
	if lexical {
		insideValues, outsideValues := w.split(values)
		inside, values = append(inside, insideValues...), outsideValues
	}
	for _, node := range inside {
		w.visit(node, started)
	}
	w.record(pkg, label, call.Fun, call, outside, values, started)
}

func (w *bootWalk) record(pkg *programPackage, label string, fun ast.Expr, call *ast.CallExpr, targets, values []ast.Node, started bool) {
	effect, reaches := "", map[string]string{}
	name := exprText(fun)
	at := w.p.position(call.Pos())
	if w.leaf(pkg, call) {
		effect = name + " at " + at
	}
	for _, node := range append(slices.Clone(targets), values...) {
		if effect == "" && w.effects.has(node) {
			effect = w.p.describe(w.effects, node)
		}
	}
	for _, node := range targets {
		for target, found := range w.reaches {
			if _, seen := reaches[target]; !seen && found.has(node) {
				reaches[target] = w.p.describe(found, node)
			}
		}
	}
	if effect == "" && len(reaches) == 0 {
		return
	}
	id := label + ": " + name + "\x00" + at
	c := w.calls[id]
	if c == nil {
		c = &Call{Key: label + ": " + name, At: at, Effect: effect, Reaches: reaches}
		w.calls[id] = c
	}
	c.Started = c.Started || started
}
