package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type coreCallerPackage struct {
	Dir, ImportPath                    string
	GoFiles, CgoFiles                  []string
	TestGoFiles, XTestGoFiles          []string
	Imports, TestImports, XTestImports []string
	Deps                               []string
}

type coreMember struct {
	receiver string
	name     string
}

type coreMoveTarget struct {
	path     string
	receiver string
	name     string
}

func (rw *rewriter) rewriteCoreImporters(root string, out fileChanges) error {
	targets := map[coreMember]coreMoveTarget{}
	for _, d := range rw.p.decls {
		dst := rw.dest[d]
		if dst == "" || d.file.kind != "lib" {
			continue
		}
		for _, obj := range rw.declaredObjects(d) {
			member, ok := coreMemberOf(rw.p.path, obj)
			if !ok || !obj.Exported() {
				continue
			}
			target := coreMoveTarget{path: rw.packagePath(dst), name: rw.renamed(obj)}
			if member.receiver != "" {
				target.receiver = rw.newReceiver(d)
			}
			if target.path != rw.p.path || target.name != member.name || target.receiver != member.receiver {
				targets[member] = target
			}
		}
	}
	if len(targets) == 0 {
		return nil
	}
	const suffix = "/internal/dispatch/api/core"
	module, ok := strings.CutSuffix(rw.p.path, suffix)
	moduleDir := filepath.Join(root, "..", "..", "..", "..")
	if !ok || filepath.Join(moduleDir, filepath.FromSlash(suffix[1:])) != root {
		return fmt.Errorf("find external importers of %s: expected an internal/dispatch/api/core directory, got %s", rw.p.path, root)
	}
	baseline := &loader{dir: moduleDir, ctx: rw.ctx, fset: token.NewFileSet()}
	packages, err := coreCallerPackages(baseline)
	if err != nil {
		return err
	}
	if packages[rw.p.path].Dir != root {
		return fmt.Errorf("go list from %s did not find the original core package at %s", moduleDir, root)
	}
	reachesCore := func(imp string) bool {
		return imp == rw.p.path || slices.Contains(packages[imp].Deps, rw.p.path)
	}
	type caller struct {
		coreCallerPackage
		library, tests, externalTests bool
	}
	var callers []caller
	imports := map[string]bool{}
	for _, name := range sorted(packages) {
		if name == rw.p.path || name != module && !strings.HasPrefix(name, module+"/") {
			continue
		}
		p := packages[name]
		library := reachesCore(name)
		tests := len(p.TestGoFiles) > 0 && (library || slices.ContainsFunc(p.TestImports, reachesCore))
		externalTests := slices.ContainsFunc(p.XTestImports, reachesCore) || tests && slices.Contains(p.XTestImports, name)
		if !library && !tests && !externalTests {
			continue
		}
		callers = append(callers, caller{p, library, tests, externalTests})
		deps := [][]string{p.Imports}
		if tests || externalTests && slices.Contains(p.XTestImports, name) {
			deps = append(deps, p.TestImports)
		}
		if externalTests {
			deps = append(deps, p.XTestImports)
		}
		for _, deps := range deps {
			for _, imp := range deps {
				imports[imp] = true
			}
		}
	}
	delete(imports, "C")
	delete(imports, "unsafe")
	if len(callers) == 0 {
		return nil
	}
	if err := baseline.loadExportPaths(sorted(imports)); err != nil {
		return fmt.Errorf("load baseline exports for external core callers: %w", err)
	}
	imp := baseline.importer()
	pending := fileChanges{}
	for _, p := range callers {
		scan := coreCallerScan{
			loader: &loader{dir: p.Dir, fset: token.NewFileSet()}, core: rw.p.path,
			server: rw.p.serverName(), targets: targets, packages: packages,
			staged: out, pending: pending,
		}
		testSelfImport := p.externalTests && slices.Contains(p.XTestImports, p.ImportPath)
		checkInternalTests := p.tests || testSelfImport && len(p.TestGoFiles) != 0
		if len(p.CgoFiles) != 0 && (p.library || checkInternalTests) {
			return fmt.Errorf("%s:1: cannot type-check original core callers in a package with cgo source", filepath.Join(p.Dir, p.CgoFiles[0]))
		}
		var lib []*file
		if p.library || checkInternalTests {
			lib, err = scan.read(p.GoFiles)
			if err != nil {
				return err
			}
		}
		if p.library && len(lib) > 0 {
			if _, err := scan.rewrite(p.ImportPath, lib, lib, imp); err != nil {
				return err
			}
		}
		testImporter := imp
		if checkInternalTests {
			tests, err := scan.read(p.TestGoFiles)
			if err != nil {
				return err
			}
			augmented, err := scan.rewrite(p.ImportPath, append(slices.Clone(lib), tests...), tests, imp)
			if err != nil {
				return err
			}
			testImporter = coreCallerTestImporter{imp, augmented.types}
		}
		if p.externalTests {
			tests, err := scan.read(p.XTestGoFiles)
			if err != nil {
				return err
			}
			if _, err := scan.rewrite(p.ImportPath+"_test", tests, tests, testImporter); err != nil {
				return err
			}
		}
	}
	for filename, updated := range pending {
		out[filename] = updated
	}
	return nil
}

func coreCallerPackages(l *loader) (map[string]coreCallerPackage, error) {
	out, err := l.golist("-deps", "-json=Dir,ImportPath,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles,Imports,TestImports,XTestImports,Deps", "./...")
	if err != nil {
		return nil, fmt.Errorf("list baseline packages for external core callers: %w", err)
	}
	packages := map[string]coreCallerPackage{}
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var p coreCallerPackage
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			return packages, nil
		} else if err != nil {
			return nil, fmt.Errorf("read go list metadata for external core callers: %w", err)
		}
		packages[p.ImportPath] = p
	}
}

func coreMemberOf(core string, obj types.Object) (coreMember, bool) {
	if obj == nil || obj.Pkg() == nil || obj.Pkg().Path() != core || isField(obj) {
		return coreMember{}, false
	}
	if fn, ok := obj.(*types.Func); ok && fn.Signature().Recv() != nil {
		recv, _ := coreNamedReceiver(fn.Signature().Recv().Type())
		if recv != nil && recv.Obj().Pkg() != nil && recv.Obj().Pkg().Path() == core {
			return coreMember{recv.Obj().Name(), obj.Name()}, true
		}
		return coreMember{}, false
	}
	if obj.Parent() != obj.Pkg().Scope() {
		return coreMember{}, false
	}
	return coreMember{name: obj.Name()}, true
}

func coreNamedReceiver(t types.Type) (*types.Named, bool) {
	ptr, pointer := types.Unalias(t).(*types.Pointer)
	if pointer {
		t = ptr.Elem()
	}
	named, _ := types.Unalias(t).(*types.Named)
	return named, pointer
}

type coreCallerTestImporter struct {
	types.Importer
	augmented *types.Package
}

func (imp coreCallerTestImporter) Import(path string) (*types.Package, error) {
	if path == imp.augmented.Path() {
		return imp.augmented, nil
	}
	return imp.Importer.Import(path)
}

type coreCallerScan struct {
	loader   *loader
	core     string
	server   string
	targets  map[coreMember]coreMoveTarget
	packages map[string]coreCallerPackage
	staged   fileChanges
	pending  fileChanges
}

func (s coreCallerScan) read(names []string) ([]*file, error) {
	var files []*file
	for _, name := range names {
		filename := filepath.Join(s.loader.dir, name)
		src, err := os.ReadFile(filename)
		if err != nil {
			return nil, err
		}
		f, err := s.loader.parse(filename, src)
		if err != nil {
			return nil, err
		}
		files = append(files, f)
	}
	return files, nil
}

func (s coreCallerScan) rewrite(path string, check, rewrite []*file, imp types.Importer) (*pkg, error) {
	p, faults := s.loader.check(path, check, imp)
	if len(faults) != 0 {
		return nil, fmt.Errorf("type-check original external core callers in %s: %w", path, errors.Join(faults...))
	}
	for _, f := range rewrite {
		if err := s.rewriteFile(f); err != nil {
			return nil, err
		}
	}
	return p, nil
}

type coreCallerReference struct {
	member    coreMember
	target    coreMoveTarget
	id        *ast.Ident
	selector  *ast.SelectorExpr
	selection *types.Selection
}

func (s coreCallerScan) rewriteFile(f *file) error {
	info := f.pkg.info
	var refs []coreCallerReference
	ast.PreorderStack(f.ast, nil, func(node ast.Node, stack []ast.Node) bool {
		id, ok := node.(*ast.Ident)
		if !ok {
			return true
		}
		obj := info.Uses[id]
		member, ok := coreMemberOf(s.core, obj)
		if !ok {
			return true
		}
		target, ok := s.targets[member]
		if !ok {
			return true
		}
		ref := coreCallerReference{member: member, target: target, id: id}
		if sel, ok := stack[len(stack)-1].(*ast.SelectorExpr); ok && sel.Sel == id {
			ref.selector = sel
			ref.selection = info.Selections[sel]
		}
		refs = append(refs, ref)
		return true
	})
	if len(refs) == 0 {
		return nil
	}
	at := func(pos token.Pos) token.Position { return s.loader.fset.PositionFor(pos, false) }
	if ast.IsGenerated(f.ast) || strings.HasSuffix(f.name, "generated.go") {
		return fmt.Errorf("%s: update the generator for this reference to moved core declaration %s", at(refs[0].id.Pos()), refs[0].id.Name)
	}
	staged, changed := s.staged[f.name]
	if changed && staged == nil {
		return fmt.Errorf("%s: staged deletion contains a reference to moved core declaration %s", at(refs[0].id.Pos()), refs[0].id.Name)
	}
	edit, err := newCoreCallerEdit(s.loader.fset, f, staged)
	if err != nil {
		return fmt.Errorf("%s: %w", at(refs[0].id.Pos()), err)
	}
	for _, ref := range refs {
		if err := s.rewriteReference(edit, ref); err != nil {
			return fmt.Errorf("%s: %w", at(ref.id.Pos()), err)
		}
	}
	updated, err := edit.render()
	if err != nil {
		return fmt.Errorf("%s: %w", at(refs[0].id.Pos()), err)
	}
	if updated != nil {
		s.pending[f.name] = updated
	}
	return nil
}

func (s coreCallerScan) rewriteReference(edit *coreCallerEdit, ref coreCallerReference) error {
	f, id, sel, selection := edit.original, ref.id, ref.selector, ref.selection
	target := ref.target
	if target.path != f.pkg.path && !ast.IsExported(target.name) {
		return fmt.Errorf("moved core declaration %s is private in %s as %s", id.Name, target.path, target.name)
	}
	if field, ok := f.pkg.info.Defs[id].(*types.Var); ok && field.Embedded() && target.name != id.Name {
		return fmt.Errorf("renaming embedded core type %s to %s would also rename its field", id.Name, target.name)
	}
	qualify := func(name string) (string, error) {
		if target.path != f.pkg.path && slices.Contains(s.packages[target.path].Deps, f.pkg.path) {
			return "", fmt.Errorf("importing %s in %s for %s would form an import cycle in the original dependency graph", target.path, f.pkg.path, id.Name)
		}
		return edit.qualify(target.path, name, id.Pos())
	}
	if sel == nil {
		return fmt.Errorf("unqualified reference to moved core declaration %s (dot import or embedded field)", id.Name)
	}
	if selection == nil {
		if target.path == s.core {
			edit.rename(id, target.name)
			return nil
		}
		qualifier, ok := sel.X.(*ast.Ident)
		if !ok {
			return fmt.Errorf("expected a package qualifier for core declaration %s", id.Name)
		}
		old, ok := f.pkg.info.Uses[qualifier].(*types.PkgName)
		if !ok || old.Imported().Path() != s.core {
			return fmt.Errorf("expected a qualifier for package %s on %s", s.core, id.Name)
		}
		name, err := qualify(target.name)
		if err != nil {
			return err
		}
		prefix, _, qualified := strings.Cut(name, ".")
		if !qualified {
			edit.replace(sel.Pos(), sel.End(), name)
		} else {
			if prefix != qualifier.Name {
				edit.replace(qualifier.Pos(), qualifier.End(), prefix)
			}
			edit.rename(id, target.name)
		}
		edit.uses[old]--
		return nil
	}
	if ref.member.receiver != s.server {
		receiverPath := s.core
		if recv, ok := s.targets[coreMember{name: ref.member.receiver}]; ok {
			receiverPath = recv.path
		}
		if receiverPath != target.path || id.Name != target.name {
			return fmt.Errorf("cannot preserve selection of moved method %s.%s on a non-server receiver", ref.member.receiver, id.Name)
		}
		return nil
	}
	if selection.Kind() == types.MethodExpr {
		if target.path == s.core && target.receiver == s.server && len(selection.Index()) == 1 {
			edit.rename(id, target.name)
			return nil
		}
		return fmt.Errorf("method expression for moved %s.%s requires a function with the original receiver parameter", s.server, id.Name)
	}
	if selection.Kind() != types.MethodVal {
		return fmt.Errorf("unsupported selection of moved method %s.%s", s.server, id.Name)
	}
	fields, pointer, err := s.serverSelection(f.pkg.path, selection)
	if err != nil {
		return err
	}
	if target.path == s.core && target.receiver == s.server {
		edit.insert(sel.X.End(), fields)
		edit.rename(id, target.name)
		return nil
	}
	_, originalPointer := coreNamedReceiver(selection.Obj().(*types.Func).Signature().Recv().Type())
	if !originalPointer {
		return fmt.Errorf("moved method %s.%s has a value receiver whose copy cannot be preserved by the destination wrapper", s.server, id.Name)
	}
	wrapper, err := qualify(target.receiver)
	if err != nil {
		return err
	}
	prefix := "(&" + wrapper + "{Server: "
	if !pointer {
		prefix += "&"
	}
	start := edit.positions.Offset(sel.X.Pos())
	edit.inserts[start] = prefix + edit.inserts[start]
	edit.insert(sel.X.End(), fields+"})")
	edit.rename(id, target.name)
	return nil
}

func (s coreCallerScan) serverSelection(caller string, selection *types.Selection) (string, bool, error) {
	t := selection.Recv()
	var fields strings.Builder
	index := selection.Index()
	for _, i := range index[:len(index)-1] {
		if ptr, ok := types.Unalias(t).Underlying().(*types.Pointer); ok {
			t = ptr.Elem()
		}
		st, ok := t.Underlying().(*types.Struct)
		if !ok || i >= st.NumFields() {
			return "", false, fmt.Errorf("cannot project receiver %s to %s.%s for %s", selection.Recv(), s.core, s.server, selection.Obj().Name())
		}
		field := st.Field(i)
		if !field.Exported() && (field.Pkg() == nil || field.Pkg().Path() != caller) {
			return "", false, fmt.Errorf("promoted method %s on %s passes through inaccessible embedded field %s", selection.Obj().Name(), selection.Recv(), field.Name())
		}
		fields.WriteByte('.')
		fields.WriteString(field.Name())
		t = field.Type()
	}
	named, pointer := coreNamedReceiver(t)
	if named == nil || named.Obj().Pkg() == nil || named.Obj().Pkg().Path() != s.core || named.Obj().Name() != s.server {
		return "", false, fmt.Errorf("receiver %s does not project to %s.%s for %s", selection.Recv(), s.core, s.server, selection.Obj().Name())
	}
	return fields.String(), pointer, nil
}

type coreCallerImport struct {
	alias   string
	binding *types.PkgName
}

type coreCallerEdit struct {
	original      *file
	positions     *token.File
	renderer      fileRenderer
	imports       map[string][]coreCallerImport
	importNames   map[string]string
	wanted        map[renderImport]bool
	reserved      map[string]bool
	added         map[string]string
	uses          map[*types.PkgName]int
	appendedNames map[string]bool
	edits         []textEdit
	inserts       map[int]string
}

func coreImportSpecKey(spec *ast.ImportSpec) renderImport {
	key := renderImport{path: importPath(spec)}
	if spec.Name != nil {
		key.alias = spec.Name.Name
	}
	return key
}

func newCoreCallerEdit(fset *token.FileSet, f *file, staged []byte) (*coreCallerEdit, error) {
	edit := &coreCallerEdit{
		original: f, positions: fset.File(f.ast.Package),
		imports: map[string][]coreCallerImport{}, importNames: map[string]string{},
		wanted: map[renderImport]bool{}, reserved: map[string]bool{},
		added: map[string]string{}, uses: map[*types.PkgName]int{}, appendedNames: map[string]bool{}, inserts: map[int]string{},
	}
	output := f
	info := f.pkg.info
	bindings := map[renderImport]*types.PkgName{}
	for _, spec := range f.ast.Imports {
		obj := info.Implicits[spec]
		if spec.Name != nil {
			obj = info.Defs[spec.Name]
		}
		if name, ok := obj.(*types.PkgName); ok {
			bindings[coreImportSpecKey(spec)] = name
		}
	}
	if staged != nil && !bytes.Equal(staged, f.src) {
		parsed, err := parser.ParseFile(fset, f.name, staged, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("parse staged external caller: %w", err)
		}
		if parsed.Name.Name != f.ast.Name.Name {
			return nil, fmt.Errorf("staged caller changed package from %s to %s", f.ast.Name.Name, parsed.Name.Name)
		}
		output = &file{name: f.name, ast: parsed, src: staged, pkg: &pkg{info: &types.Info{Implicits: map[ast.Node]types.Object{}}}}
		original, merged := coreCallerDecls(f.ast), coreCallerDecls(parsed)
		if len(merged) < len(original) {
			return nil, fmt.Errorf("staged caller has %d declarations where the original has %d", len(merged), len(original))
		}
		for _, appended := range merged[len(original):] {
			for node := range ast.Preorder(appended) {
				if id, ok := node.(*ast.Ident); ok {
					edit.appendedNames[id.Name] = true
				}
			}
		}
	}
	edit.renderer = fileRenderer{file: output, positions: fset.File(output.ast.Package)}
	for _, spec := range output.ast.Imports {
		key := coreImportSpecKey(spec)
		binding := bindings[key]
		if output != f && spec.Name == nil && binding != nil {
			output.pkg.info.Implicits[spec] = binding
		}
		alias := edit.renderer.importAlias(spec, key.path)
		if alias != "_" && alias != "." {
			if prior := edit.importNames[alias]; prior != "" {
				return nil, fmt.Errorf("import name %q is used by both %s and %s in the staged caller", alias, prior, key.path)
			}
			edit.importNames[alias] = key.path
		}
		edit.imports[key.path] = append(edit.imports[key.path], coreCallerImport{alias, binding})
		edit.wanted[renderImport{alias, key.path}] = true
		edit.reserved[alias] = true
	}
	for node := range ast.Preorder(output.ast) {
		if id, ok := node.(*ast.Ident); ok {
			edit.reserved[id.Name] = true
		}
	}
	for node := range ast.Preorder(f.ast) {
		if id, ok := node.(*ast.Ident); ok {
			if name, ok := info.Uses[id].(*types.PkgName); ok {
				edit.uses[name]++
			}
		}
	}
	return edit, nil
}

func (e *coreCallerEdit) qualify(target, name string, pos token.Pos) (string, error) {
	p := e.original.pkg
	scope := p.info.Scopes[e.original.ast].Innermost(pos)
	if target == p.path {
		if imported := e.importNames[name]; imported != "" {
			return "", fmt.Errorf("import name %q for %s shadows the moved declaration in its destination package", name, imported)
		}
		if found, _ := scope.LookupParent(name, pos); found != nil && found != p.types.Scope() && found != types.Universe {
			return "", fmt.Errorf("%s shadows the moved declaration in its destination package", name)
		}
		return name, nil
	}
	if alias := e.added[target]; alias != "" {
		return alias + "." + name, nil
	}
	if imports := e.imports[target]; len(imports) != 0 {
		for _, imp := range imports {
			if imp.alias == "_" || imp.alias == "." {
				continue
			}
			_, visible := scope.LookupParent(imp.alias, pos)
			if visible == nil && imp.binding == nil || imp.binding != nil && visible == imp.binding {
				return imp.alias + "." + name, nil
			}
		}
		if alias := imports[0].alias; alias == "_" || alias == "." {
			return "", fmt.Errorf("import of %s as %q prevents qualifying the moved declaration %s", target, alias, name)
		} else {
			return "", fmt.Errorf("import name %q is shadowed at the reference to moved declaration %s", alias, name)
		}
	}
	free := func(alias string) bool {
		return !e.reserved[alias] && p.types.Scope().Lookup(alias) == nil && types.Universe.Lookup(alias) == nil
	}
	hint := path.Base(target)
	alias := hint
	if !free(alias) {
		base := "apiMove" + exported(hint)
		alias = base
		for i := 2; !free(alias); i++ {
			alias = base + strconv.Itoa(i)
		}
	}
	e.reserved[alias] = true
	e.added[target] = alias
	e.wanted[renderImport{alias, target}] = true
	return alias + "." + name, nil
}

func (e *coreCallerEdit) replace(start, end token.Pos, text string) {
	e.edits = append(e.edits, textEdit{e.positions.Offset(start), e.positions.Offset(end), text})
}

func (e *coreCallerEdit) insert(pos token.Pos, text string) {
	if text != "" {
		e.inserts[e.positions.Offset(pos)] += text
	}
}

func (e *coreCallerEdit) rename(id *ast.Ident, final string) {
	if id.Name != final {
		e.replace(id.Pos(), id.End(), final)
	}
}

func (e *coreCallerEdit) render() ([]byte, error) {
	for offset, text := range e.inserts {
		e.edits = append(e.edits, textEdit{offset, offset, text})
	}
	if len(e.edits) == 0 {
		return nil, nil
	}
	for imported, count := range e.uses {
		if count == 0 && !e.appendedNames[imported.Name()] {
			key := renderImport{imported.Name(), imported.Imported().Path()}
			if e.added[key.path] != key.alias {
				delete(e.wanted, key)
			}
		}
	}
	if err := e.mapEdits(); err != nil {
		return nil, err
	}
	if err := e.renderer.selectImports(e.wanted, false); err != nil {
		return nil, err
	}
	return e.renderer.format()
}

func coreCallerDecls(f *ast.File) []ast.Decl {
	var decls []ast.Decl
	for _, d := range f.Decls {
		if group, ok := d.(*ast.GenDecl); !ok || group.Tok != token.IMPORT {
			decls = append(decls, d)
		}
	}
	return decls
}

func (e *coreCallerEdit) mapEdits() error {
	r := &e.renderer
	if r.file == e.original {
		r.edits = e.edits
		return nil
	}
	original, merged := coreCallerDecls(e.original.ast), coreCallerDecls(r.file.ast)
	for _, edit := range e.edits {
		i := slices.IndexFunc(original, func(d ast.Decl) bool {
			return e.positions.Offset(d.Pos()) <= edit.start && edit.end <= e.positions.Offset(d.End())
		})
		if i < 0 {
			return fmt.Errorf("edit at byte %d does not belong to an original declaration in the staged caller", edit.start)
		}
		oldStart, oldEnd := e.positions.Offset(original[i].Pos()), e.positions.Offset(original[i].End())
		newStart, newEnd := r.offset(merged[i].Pos()), r.offset(merged[i].End())
		if !bytes.Equal(e.original.src[oldStart:oldEnd], r.file.src[newStart:newEnd]) {
			return fmt.Errorf("cannot map core caller edit: staged declaration differs from the original at line %d", e.positions.Line(original[i].Pos()))
		}
		delta := newStart - oldStart
		r.replace(edit.start+delta, edit.end+delta, edit.text)
	}
	return nil
}
