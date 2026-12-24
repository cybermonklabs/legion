package gosource

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func BackgroundStarts(root, module, dir string) ([]Start, error) {
	return newModuleCalls(root, module).commandStarts(dir, StartOptions{Goroutines: true})
}

// Reaching returns each call that a function of the package in dir makes, started or in line, of
// a function of module that reaches one of targets through the module's own functions. A target is
// an import path in module, a dot, and the name of a function of the package at that path.
func Reaching(root, module, dir string, targets []string) ([]Start, error) {
	calls := newModuleCalls(root, module)
	calls.targets = map[string]bool{}
	for _, target := range targets {
		dot := strings.LastIndex(target, ".")
		if dot < 0 {
			return nil, fmt.Errorf("target %q names no function", target)
		}
		targetDir, ok := calls.dir(target[:dot])
		if !ok {
			return nil, fmt.Errorf("target %q is outside module %s", target, module)
		}
		calls.targets[targetDir+"."+target[dot+1:]] = true
	}
	return calls.commandStarts(dir, StartOptions{})
}

func newModuleCalls(root, module string) *moduleCalls {
	return &moduleCalls{root: root, module: module, fset: token.NewFileSet(), packages: map[string]map[string]moduleFunc{}, names: map[string]string{}, starts: map[string]string{}}
}

func (m *moduleCalls) commandStarts(dir string, options StartOptions) ([]Start, error) {
	fset := token.NewFileSet()
	files, err := ParseDir(fset, dir, BuildSelected)
	if err != nil {
		return nil, err
	}
	imports := map[*ast.File]map[string]string{}
	for _, file := range files {
		names, err := m.imports(file)
		if err != nil {
			return nil, err
		}
		imports[file] = names
	}
	options.reaches = func(file *ast.File, call *ast.CallExpr) (string, error) {
		return m.reaches(imports[file], call)
	}
	return Starts(fset, files, options)
}

type moduleCalls struct {
	root, module string
	fset         *token.FileSet
	packages     map[string]map[string]moduleFunc
	names        map[string]string
	starts       map[string]string
	targets      map[string]bool
}

type moduleFunc struct {
	decl    *ast.FuncDecl
	imports map[string]string
}

func (m *moduleCalls) dir(path string) (string, bool) {
	if path != m.module && !strings.HasPrefix(path, m.module+"/") {
		return "", false
	}
	return filepath.Join(m.root, strings.TrimPrefix(path, m.module)), true
}

func (m *moduleCalls) imports(file *ast.File) (map[string]string, error) {
	out := map[string]string{}
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return nil, err
		}
		dir, ok := m.dir(path)
		if !ok {
			continue
		}
		name, err := m.packageName(dir)
		if err != nil {
			return nil, err
		}
		if spec.Name != nil {
			name = spec.Name.Name
		}
		out[name] = dir
	}
	return out, nil
}

func (m *moduleCalls) packageName(dir string) (string, error) {
	if name, ok := m.names[dir]; ok {
		return name, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", dir, err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, name), nil, parser.PackageClauseOnly)
		if err != nil {
			return "", fmt.Errorf("parse %s: %w", filepath.Join(dir, name), err)
		}
		m.names[dir] = file.Name.Name
		return file.Name.Name, nil
	}
	return "", fmt.Errorf("%s holds no Go package", dir)
}

func (m *moduleCalls) load(dir string) (map[string]moduleFunc, error) {
	if funcs, ok := m.packages[dir]; ok {
		return funcs, nil
	}
	files, err := ParseDir(m.fset, dir, BuildSelected)
	if err != nil {
		return nil, err
	}
	funcs := map[string]moduleFunc{}
	m.packages[dir] = funcs
	for _, file := range files {
		imports, err := m.imports(file)
		if err != nil {
			return nil, err
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Body != nil {
				funcs[fn.Name.Name] = moduleFunc{decl: fn, imports: imports}
			}
		}
	}
	return funcs, nil
}

func (m *moduleCalls) reaches(imports map[string]string, call *ast.CallExpr) (string, error) {
	selector, ok := startedFunc(call).(*ast.SelectorExpr)
	if !ok {
		return "", nil
	}
	pkg, ok := selector.X.(*ast.Ident)
	if !ok {
		return "", nil
	}
	dir, ok := imports[pkg.Name]
	if !ok {
		return "", nil
	}
	return m.startsWork(dir, selector.Sel.Name)
}

func (m *moduleCalls) startsWork(dir, name string) (string, error) {
	key := dir + "." + name
	if where, seen := m.starts[key]; seen {
		return where, nil
	}
	if m.targets[key] {
		m.starts[key] = name
		return name, nil
	}
	m.starts[key] = ""
	funcs, err := m.load(dir)
	if err != nil {
		return "", err
	}
	fn, ok := funcs[name]
	if !ok {
		return "", nil
	}
	var where string
	ast.Inspect(fn.decl.Body, func(node ast.Node) bool {
		if where != "" || err != nil {
			return false
		}
		switch node := node.(type) {
		case *ast.GoStmt:
			if m.targets == nil && !joined(fn.decl.Body, node) {
				where = m.fset.Position(node.Pos()).String()
			}
		case *ast.CallExpr:
			if methodGo(node) && m.targets == nil {
				if !joined(fn.decl.Body, node) {
					where = m.fset.Position(node.Pos()).String()
				}
				break
			}
			var inner string
			switch callee := startedFunc(node).(type) {
			case *ast.Ident:
				inner, err = m.startsWork(dir, callee.Name)
			case *ast.SelectorExpr:
				inner, err = m.reaches(fn.imports, node)
			}
			if inner != "" {
				where = inner + " via " + name
			}
		}
		return true
	})
	m.starts[key] = where
	return where, err
}

func joined(body *ast.BlockStmt, start ast.Node) bool {
	groups, channels := map[string]bool{}, map[string]bool{}
	switch start := start.(type) {
	case *ast.CallExpr:
		if group, err := callee(start.Fun.(*ast.SelectorExpr).X); err == nil {
			groups[group] = true
		}
	case *ast.GoStmt:
		literal, ok := start.Call.Fun.(*ast.FuncLit)
		if !ok {
			return false
		}
		ast.Inspect(literal.Body, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.SendStmt:
				if name, err := callee(node.Chan); err == nil {
					channels[name] = true
				}
			case *ast.CallExpr:
				if id, ok := node.Fun.(*ast.Ident); ok && id.Name == "close" && len(node.Args) == 1 {
					if name, err := callee(node.Args[0]); err == nil {
						channels[name] = true
					}
				}
				if selector, ok := node.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "Done" {
					if group, err := callee(selector.X); err == nil {
						groups[group] = true
					}
				}
			}
			return true
		})
	}
	waits := false
	ast.Inspect(body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncLit, *ast.SelectStmt:
			return false
		case *ast.UnaryExpr:
			if name, err := callee(node.X); node.Op == token.ARROW && node.Pos() > start.End() && err == nil && channels[name] {
				waits = true
			}
		case *ast.CallExpr:
			if selector, ok := node.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "Wait" && node.Pos() > start.End() {
				if group, err := callee(selector.X); err == nil && groups[group] {
					waits = true
				}
			}
		}
		return !waits
	})
	return waits
}
