package main

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type externalTarget struct {
	pkg  string
	name string
}

func (rw *rewriter) rewriteExternal(root string, out fileChanges) error {
	targets := map[string]externalTarget{}
	scope := rw.p.types.Scope()
	for _, name := range scope.Names() {
		obj := scope.Lookup(name)
		if !obj.Exported() {
			continue
		}
		dst := rw.dest[rw.p.declOf(obj)]
		if dst == "" {
			continue
		}
		final := rw.renamed(obj)
		if dst != "api" || final != name {
			targets[name] = externalTarget{pkg: dst, name: final}
		}
	}
	const suffix = "/internal/dispatch/api"
	moduleDir := filepath.Join(root, "..", "..", "..")
	if !strings.HasSuffix(rw.p.path, suffix) || filepath.Join(moduleDir, filepath.FromSlash(suffix[1:])) != root {
		if len(targets) == 0 {
			return nil
		}
		return fmt.Errorf("find external importers of %s: expected an internal/dispatch/api directory, got %s", rw.p.path, root)
	}
	if err := rw.rewriteIssueKeyCensus(root, moduleDir, out); err != nil {
		return err
	}
	if err := rw.rewriteRuntimeSourceEdits(root, moduleDir, out); err != nil {
		return err
	}
	if len(targets) == 0 {
		return nil
	}
	packageNames := map[[2]string]map[string]bool{}
	return filepath.WalkDir(moduleDir, func(filename string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if filename == moduleDir {
				return nil
			}
			switch entry.Name() {
			case "vendor", "testdata":
				return filepath.SkipDir
			}
			if strings.HasPrefix(entry.Name(), ".") || strings.HasPrefix(entry.Name(), "_") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(filename, "go.mod")); !errors.Is(err, fs.ErrNotExist) {
				if err != nil {
					return err
				}
				return filepath.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() || !externalGoFile(entry.Name()) {
			return nil
		}
		src, err := externalSource(filename, out)
		if err != nil || src == nil {
			return err
		}
		updated, err := rw.externalFile(root, filename, src, targets, func(pkg string) (map[string]bool, error) {
			dir := filepath.Dir(filename)
			key := [2]string{dir, pkg}
			if names := packageNames[key]; names != nil {
				return names, nil
			}
			names, err := externalPackageNames(dir, pkg, out)
			if err == nil {
				packageNames[key] = names
			}
			return names, err
		})
		if err != nil {
			return fmt.Errorf("rewrite external caller %s: %w", filename, err)
		}
		if updated != nil {
			out[filename] = updated
		}
		return nil
	})
}

func externalGoFile(name string) bool {
	return strings.HasSuffix(name, ".go") && !strings.HasPrefix(name, ".") && !strings.HasPrefix(name, "_")
}

func externalSource(filename string, out fileChanges) ([]byte, error) {
	if src, staged := out[filename]; staged {
		return src, nil
	}
	return os.ReadFile(filename)
}

func externalPackageFiles(dir string, out fileChanges) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	files := map[string]bool{}
	for _, entry := range entries {
		if entry.Type().IsRegular() && externalGoFile(entry.Name()) {
			files[filepath.Join(dir, entry.Name())] = true
		}
	}
	for filename := range out {
		if filepath.Dir(filename) == dir && externalGoFile(filepath.Base(filename)) {
			files[filename] = true
		}
	}
	return sorted(files), nil
}

func externalPackageNames(dir, pkg string, out fileChanges) (map[string]bool, error) {
	files, err := externalPackageFiles(dir, out)
	if err != nil {
		return nil, err
	}
	names := map[string]bool{}
	fset := token.NewFileSet()
	for _, filename := range files {
		src, err := externalSource(filename, out)
		if err != nil {
			return nil, err
		}
		if src == nil {
			continue
		}
		header, err := parser.ParseFile(fset, filename, src, parser.PackageClauseOnly|parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		if header.Name.Name != pkg {
			continue
		}
		parsed, err := parser.ParseFile(fset, filename, src, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		for _, decl := range parsed.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				if decl.Recv == nil {
					names[decl.Name.Name] = true
				}
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					switch spec := spec.(type) {
					case *ast.TypeSpec:
						names[spec.Name.Name] = true
					case *ast.ValueSpec:
						for _, id := range spec.Names {
							names[id.Name] = true
						}
					}
				}
			}
		}
	}
	return names, nil
}

type externalImport struct {
	spec  *ast.ImportSpec
	alias string
}

func (rw *rewriter) externalFile(root, filename string, src []byte, targets map[string]externalTarget, packageNames func(string) (map[string]bool, error)) ([]byte, error) {
	fset := token.NewFileSet()
	header, err := parser.ParseFile(fset, filename, src, parser.ImportsOnly|parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	hasAPI := false
	for _, spec := range header.Imports {
		p, _ := strconv.Unquote(spec.Path.Value)
		if p == rw.p.path && (spec.Name == nil || spec.Name.Name != "_") {
			hasAPI = true
			break
		}
	}
	if !hasAPI {
		return nil, nil
	}
	parsed, err := parser.ParseFile(fset, filename, src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	r := fileRenderer{file: &file{ast: parsed, src: src}, positions: fset.File(parsed.Package)}
	imports := map[string][]externalImport{}
	wanted := map[renderImport]bool{}
	importNames := map[string]bool{}
	reserved := map[string]bool{}
	for _, spec := range parsed.Imports {
		p, _ := strconv.Unquote(spec.Path.Value)
		alias := r.importAlias(spec, p)
		wanted[renderImport{alias, p}] = true
		if p == rw.p.path {
			if alias == "." {
				return nil, fmt.Errorf("dot import of %s prevents resolving moved exports", p)
			}
			if spec.Name == nil {
				alias = rw.p.types.Name()
			}
		}
		imports[p] = append(imports[p], externalImport{spec: spec, alias: alias})
		importNames[alias] = true
		reserved[alias] = true
	}

	bindings := externalBindings(parsed)
	selectors := map[string][]*ast.SelectorExpr{}
	ast.Inspect(parsed, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.Ident:
			reserved[n.Name] = true
		case *ast.SelectorExpr:
			if id, ok := n.X.(*ast.Ident); ok && !bindings.shadowed(id.Name, id.Pos()) {
				selectors[id.Name] = append(selectors[id.Name], n)
			}
		}
		return true
	})

	fixtures := rw.externalServerFixtures(root, filename, parsed, imports[rw.p.path], bindings)
	uses := map[string][]*ast.SelectorExpr{}
	for _, old := range imports[rw.p.path] {
		if old.alias == "_" {
			continue
		}
		keep := false
		for _, sel := range selectors[old.alias] {
			if fixtures.coreTypes[sel] {
				uses["core"] = append(uses["core"], sel)
				continue
			}
			target, moved := targets[sel.Sel.Name]
			if !moved || target.pkg == "api" {
				keep = true
			}
			if moved {
				uses[target.pkg] = append(uses[target.pkg], sel)
			}
		}
		if !keep {
			delete(wanted, renderImport{r.importAlias(old.spec, rw.p.path), rw.p.path})
			delete(importNames, old.alias)
		}
	}
	if fixtures.usesCore() {
		uses["core"] = uses["core"]
	}
	for _, arg := range fixtures.stateArgs {
		pos := r.offset(arg.End())
		r.replace(pos, pos, ".Server")
	}
	if len(uses) == 0 && len(fixtures.stateArgs) == 0 {
		return nil, nil
	}
	if len(imports["C"]) != 0 {
		return nil, fmt.Errorf("cgo import preambles require a source-aware rewrite")
	}
	if ast.IsGenerated(parsed) || strings.HasSuffix(filename, "generated.go") {
		return nil, fmt.Errorf("update the generator for this source")
	}

	freshAlias := func(hint string) (string, error) {
		names, err := packageNames(parsed.Name.Name)
		if err != nil {
			return "", err
		}
		base := "apiMove" + exported(hint)
		alias := hint
		if ast.IsExported(alias) || reserved[alias] || names[alias] || types.Universe.Lookup(alias) != nil {
			alias = base
		}
		for i := 2; reserved[alias] || names[alias]; i++ {
			alias = base + strconv.Itoa(i)
		}
		reserved[alias] = true
		return alias, nil
	}
	var added []renderImport
	renamedImport := false
	for _, dst := range sorted(uses) {
		p := rw.packagePath(dst)
		var alias string
		local := dst != "api" && filepath.Dir(filename) == rw.packageDir(root, dst) && parsed.Name.Name == filepath.Base(dst)
		switch {
		case dst == "api", local:
		case len(imports[p]) == 0:
			alias, err = freshAlias(filepath.Base(dst))
			if err != nil {
				return nil, err
			}
			added = append(added, renderImport{alias, p})
		default:
			var rename externalImport
			for _, imp := range imports[p] {
				if imp.alias == "." {
					continue
				}
				if rename.spec == nil || rename.alias == "_" {
					rename = imp
				}
				if imp.alias != "_" && (dst != "core" || !fixtures.shadowed(imp.alias, bindings)) && !slices.ContainsFunc(uses[dst], func(sel *ast.SelectorExpr) bool {
					return bindings.shadowed(imp.alias, sel.Pos())
				}) {
					alias = imp.alias
					break
				}
			}
			if alias == "" {
				if rename.spec == nil {
					return nil, fmt.Errorf("dot import of %s prevents qualifying moved exports", p)
				}
				alias, err = freshAlias(filepath.Base(dst))
				if err != nil {
					return nil, err
				}
				renamedImport = true
				if rename.spec.Name == nil {
					start := r.offset(rename.spec.Path.Pos())
					r.replace(start, start, alias+" ")
				} else {
					r.replace(r.offset(rename.spec.Name.Pos()), r.offset(rename.spec.Name.End()), alias)
				}
				for _, sel := range selectors[rename.alias] {
					r.replace(r.offset(sel.X.Pos()), r.offset(sel.X.End()), alias)
				}
			}
		}
		if dst == "core" {
			fixtures.apply(&r, alias)
		}
		for _, sel := range uses[dst] {
			final := targets[sel.Sel.Name].name
			if fixtures.coreTypes[sel] {
				final = "Server"
			}
			if local {
				if bindings.shadowed(final, sel.Pos()) || importNames[final] {
					return nil, fmt.Errorf("%s: %s shadows the moved package declaration", fset.PositionFor(sel.Pos(), false), final)
				}
				r.replace(r.offset(sel.Pos()), r.offset(sel.End()), final)
				continue
			}
			if dst != "api" {
				r.replace(r.offset(sel.X.Pos()), r.offset(sel.X.End()), alias)
			}
			if final != sel.Sel.Name {
				r.replace(r.offset(sel.Sel.Pos()), r.offset(sel.Sel.End()), final)
			}
		}
	}
	if renamedImport && len(added) > 0 {
		r.addImports(nil, nil, nil, added)
	} else {
		for _, imp := range added {
			wanted[imp] = true
		}
	}
	if err := r.selectImports(wanted, false); err != nil {
		return nil, err
	}
	return r.format()
}

type externalScope struct {
	start token.Pos
	end   token.Pos
}

type externalShadows map[string][]externalScope

func (b externalShadows) shadowed(name string, pos token.Pos) bool {
	for _, scope := range b[name] {
		if scope.start <= pos && pos < scope.end {
			return true
		}
	}
	return false
}

func externalBindings(file *ast.File) externalShadows {
	bindings := externalShadows{}
	add := func(id *ast.Ident, start, end token.Pos) {
		if id != nil && id.Name != "_" && end.IsValid() {
			bindings[id.Name] = append(bindings[id.Name], externalScope{start, end})
		}
	}
	fields := func(list *ast.FieldList, start, end token.Pos) {
		if list == nil {
			return
		}
		for _, field := range list.List {
			for _, id := range field.Names {
				add(id, start, end)
			}
		}
	}
	short := func(expr ast.Expr, start, end token.Pos) {
		id, _ := expr.(*ast.Ident)
		add(id, start, end)
	}
	ast.PreorderStack(file, nil, func(node ast.Node, stack []ast.Node) bool {
		switch n := node.(type) {
		case *ast.FuncDecl:
			fields(n.Type.TypeParams, n.Name.End(), n.End())
			if n.Recv != nil && len(n.Recv.List) > 0 {
				recv := ast.Unparen(n.Recv.List[0].Type)
				if ptr, ok := recv.(*ast.StarExpr); ok {
					recv = ast.Unparen(ptr.X)
				}
				switch recv := recv.(type) {
				case *ast.IndexExpr:
					short(recv.Index, n.Name.End(), n.End())
				case *ast.IndexListExpr:
					for _, index := range recv.Indices {
						short(index, n.Name.End(), n.End())
					}
				}
			}
			if n.Body != nil {
				fields(n.Recv, n.Body.Pos(), n.Body.End())
				fields(n.Type.Params, n.Body.Pos(), n.Body.End())
				fields(n.Type.Results, n.Body.Pos(), n.Body.End())
			}
		case *ast.FuncLit:
			fields(n.Type.Params, n.Body.Pos(), n.Body.End())
			fields(n.Type.Results, n.Body.Pos(), n.Body.End())
		case *ast.TypeSpec:
			add(n.Name, n.Name.Pos(), externalBlockEnd(stack))
			fields(n.TypeParams, n.Name.End(), n.End())
		case *ast.ValueSpec:
			for _, id := range n.Names {
				add(id, n.End(), externalBlockEnd(stack))
			}
		case *ast.AssignStmt:
			if n.Tok != token.DEFINE {
				break
			}
			if parent, ok := stack[len(stack)-1].(*ast.TypeSwitchStmt); ok && parent.Assign == n {
				for _, stmt := range parent.Body.List {
					clause := stmt.(*ast.CaseClause)
					short(n.Lhs[0], clause.Colon+1, clause.End())
				}
				break
			}
			for _, lhs := range n.Lhs {
				short(lhs, n.End(), externalBlockEnd(stack))
			}
		case *ast.RangeStmt:
			if n.Tok == token.DEFINE {
				short(n.Key, n.Body.Pos(), n.Body.End())
				short(n.Value, n.Body.Pos(), n.Body.End())
			}
		}
		return true
	})
	return bindings
}

func externalBlockEnd(stack []ast.Node) token.Pos {
	for i := len(stack) - 1; i >= 0; i-- {
		switch scope := stack[i].(type) {
		case *ast.BlockStmt, *ast.IfStmt, *ast.ForStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.CaseClause, *ast.CommClause:
			return scope.End()
		}
	}
	return token.NoPos
}
