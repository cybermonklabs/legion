package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/packages"
)

// A caller is a package of the module, other than the source package, that uses what the source
// package declares. The mover rewrites it by type: the text s.Load() does not say whose Load it is.

// callerPackage is one type-checked caller, or one of its test packages.
type callerPackage struct {
	path  string // import path, with the suffix _test for a package of outside tests
	types *types.Package
	info  *types.Info
	files []*ast.File
}

// callerConfigs are the builds that every caller must compile in. A file that neither holds is read
// in a build with the tags that its constraint names.
var callerConfigs = []string{"", "testhooks"}

// rewriteCallers returns the files of the module outside the source package that the move changes,
// with their text after it.
func (rw *rewriter) rewriteCallers(moduleDir string, diagnostic io.Writer) (fileChanges, error) {
	out := fileChanges{}
	if !rw.changesNames() {
		return out, nil
	}
	seen := map[string][]byte{}
	for _, tags := range callerConfigs {
		if err := rw.rewriteCallersBuiltWith(moduleDir, tags, []string{"./..."}, true, seen, out); err != nil {
			return nil, err
		}
	}
	rest, uncovered, err := rw.unseenCallers(moduleDir, seen)
	if err != nil {
		return nil, err
	}
	for _, tags := range sorted(rest) {
		fmt.Fprintf(diagnostic, "callers built with the tags %s only: %v\n", tags, rest[tags])
		if err := rw.rewriteCallersBuiltWith(moduleDir, tags, rest[tags], false, seen, out); err != nil {
			return nil, err
		}
	}
	for _, file := range uncovered {
		fmt.Fprintf(diagnostic, "caller that this machine cannot build, not rewritten: %s\n", file)
	}
	return out, nil
}

// changesNames says whether the move gives any exported declaration another package or name.
func (rw *rewriter) changesNames() bool {
	for _, d := range rw.p.decls {
		if rw.dest[d] != rw.p.home() {
			return true
		}
	}
	return false
}

// rewriteCallersBuiltWith reads the packages that patterns name in the build with tags, and puts the
// callers that the move changes in out. seen holds the text of every caller read so far.
func (rw *rewriter) rewriteCallersBuiltWith(moduleDir, tags string, patterns []string, strict bool, seen map[string][]byte, out fileChanges) error {
	config := packages.Config{
		Mode: packages.NeedName | packages.NeedImports | packages.NeedDeps,
		Dir:  moduleDir, Tests: true, BuildFlags: []string{"-tags=" + tags},
	}
	graph, err := packages.Load(&config, patterns...)
	if err != nil {
		return fmt.Errorf("list the callers built with %q: %w", tags, err)
	}
	reach := map[*packages.Package]bool{}
	var reaches func(*packages.Package) bool
	reaches = func(p *packages.Package) bool {
		if known, ok := reach[p]; ok {
			return known
		}
		reach[p] = p.PkgPath == rw.p.path
		for _, imported := range p.Imports {
			if reaches(imported) {
				reach[p] = true
			}
		}
		return reach[p]
	}
	callers := map[string]bool{}
	for _, p := range graph {
		// The generated main package of a test binary has no source file.
		if path := strings.TrimSuffix(p.PkgPath, "_test"); p.PkgPath != rw.p.path && !strings.HasSuffix(p.ID, ".test") && reaches(p) {
			callers[path] = true
		}
	}
	if len(callers) == 0 {
		return nil
	}

	config.Fset = rw.fset
	config.Mode = packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedImports |
		packages.NeedTypes | packages.NeedTypesSizes | packages.NeedSyntax | packages.NeedTypesInfo
	config.ParseFile = func(fset *token.FileSet, filename string, src []byte) (*ast.File, error) {
		return parser.ParseFile(fset, filename, src, parser.ParseComments|parser.SkipObjectResolution)
	}
	loaded, err := packages.Load(&config, sorted(callers)...)
	if err != nil {
		return fmt.Errorf("load the callers built with %q: %w", tags, err)
	}
	var faults []error
	for _, p := range loaded {
		if p.PkgPath == rw.p.path || strings.HasSuffix(p.ID, ".test") {
			continue
		}
		if strict {
			for _, fault := range p.Errors {
				faults = append(faults, fmt.Errorf("%s: %w", p.ID, fault))
			}
		}
		if p.Types == nil || p.TypesInfo == nil {
			continue
		}
		caller := &callerPackage{path: p.PkgPath, types: p.Types, info: p.TypesInfo, files: p.Syntax}
		if err := rw.rewriteCaller(caller, seen, out); err != nil {
			faults = append(faults, err)
		}
	}
	return errors.Join(faults...)
}

// rewriteCaller rewrites the files of one caller. A file that stands in two builds, or in a package
// and in its test variant, must come out of each with the same text.
func (rw *rewriter) rewriteCaller(caller *callerPackage, seen map[string][]byte, out fileChanges) error {
	var faults []error
	for _, parsed := range caller.files {
		filename := rw.fset.PositionFor(parsed.Package, false).Filename
		src, err := os.ReadFile(filename)
		if err != nil {
			return err
		}
		updated, err := rw.callerText(caller, parsed, src)
		if err != nil {
			faults = append(faults, fmt.Errorf("rewrite the caller %s: %w", filename, err))
			continue
		}
		if before, ok := seen[filename]; ok && !bytes.Equal(before, updated) {
			faults = append(faults, fmt.Errorf("rewrite the caller %s: two builds give it different text", filename))
			continue
		}
		seen[filename] = updated
		if !bytes.Equal(updated, src) {
			out[filename] = updated
		}
	}
	return errors.Join(faults...)
}

// unseenCallers finds the callers that no build so far held. It gives the directories of those that a
// build with more tags holds, by the tags, and the names of the rest.
func (rw *rewriter) unseenCallers(moduleDir string, seen map[string][]byte) (map[string][]string, []string, error) {
	byTags := map[string]map[string]bool{}
	var uncovered []string
	err := filepath.WalkDir(moduleDir, func(filename string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if filename == moduleDir {
				return nil
			}
			if name := entry.Name(); name == "vendor" || name == "testdata" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(filename, "go.mod")); err == nil {
				return filepath.SkipDir
			}
			return nil
		}
		if _, ok := seen[filename]; ok || !externalGoFile(entry.Name()) || filepath.Dir(filename) == rw.p.dir {
			return nil
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), filename, nil, parser.ImportsOnly|parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(parsed.Imports, func(spec *ast.ImportSpec) bool { return importPath(spec) == rw.p.path }) {
			return nil
		}
		tags, ok := buildTags(parsed)
		if !ok {
			uncovered = append(uncovered, filename)
			return nil
		}
		if byTags[tags] == nil {
			byTags[tags] = map[string]bool{}
		}
		relative, err := filepath.Rel(moduleDir, filepath.Dir(filename))
		byTags[tags]["./"+filepath.ToSlash(relative)] = true
		return err
	})
	rest := map[string][]string{}
	for tags, dirs := range byTags {
		rest[tags] = sorted(dirs)
	}
	return rest, uncovered, err
}

// buildTags gives the tags that a build of this machine needs to hold f: every tag that the build
// constraint of f names without a negation. It gives false where such a build does not hold f.
func buildTags(f *ast.File) (string, bool) {
	line := buildConstraint(f)
	if line == "" {
		return "", false
	}
	expr, err := constraint.Parse(line)
	if err != nil {
		return "", false
	}
	tags := map[string]bool{}
	var collect func(constraint.Expr, bool)
	collect = func(expr constraint.Expr, wanted bool) {
		switch expr := expr.(type) {
		case *constraint.TagExpr:
			if wanted && !platformTag(expr.Tag) {
				tags[expr.Tag] = true
			}
		case *constraint.NotExpr:
			collect(expr.X, !wanted)
		case *constraint.AndExpr:
			collect(expr.X, wanted)
			collect(expr.Y, wanted)
		case *constraint.OrExpr:
			collect(expr.X, wanted)
			collect(expr.Y, wanted)
		}
	}
	collect(expr, true)
	return strings.Join(sorted(tags), ","), expr.Eval(func(tag string) bool { return tags[tag] || platformTag(tag) })
}

func platformTag(tag string) bool {
	return tag == build.Default.GOOS || tag == build.Default.GOARCH || tag == "unix" && build.Default.GOOS != "windows" ||
		tag == build.Default.Compiler || slices.Contains(build.Default.ReleaseTags, tag)
}

// callerFile rewrites one file of a caller.
type callerFile struct {
	*rewriter
	caller *callerPackage
	render fileRenderer
	parsed *ast.File
	// inserts holds the text to put at a position, in the order in which the walk found it: the outer
	// expression first.
	inserts map[token.Pos]string
	// at holds the places that name each package of this move, by its label.
	at map[string][]token.Pos
	// released holds the import names, such as the core of core.Deps, that the rewrite takes away.
	released map[*ast.Ident]bool
	aliases  map[string]string // by import path
	added    []renderImport
	// apply holds the edits that wait for the names of the packages.
	apply  []func()
	faults []error
}

// callerText is the text of one file of a caller after the move.
func (rw *rewriter) callerText(caller *callerPackage, parsed *ast.File, src []byte) ([]byte, error) {
	c := callerFile{
		rewriter: rw, caller: caller, parsed: parsed,
		render:  fileRenderer{file: &file{ast: parsed, src: src}, positions: rw.fset.File(parsed.Package)},
		inserts: map[token.Pos]string{}, at: map[string][]token.Pos{}, released: map[*ast.Ident]bool{}, aliases: map[string]string{},
	}
	ast.Inspect(parsed, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			return c.selector(sel)
		}
		return true
	})
	if len(c.faults) != 0 {
		return nil, errors.Join(c.faults...)
	}
	if len(c.apply) == 0 {
		return src, nil
	}
	if ast.IsGenerated(parsed) || strings.HasSuffix(rw.fset.File(parsed.Package).Name(), "generated.go") {
		return nil, errors.New("update the generator for this source")
	}
	for _, label := range sorted(c.at) {
		c.nameImport(rw.packagePath(label), packageName(label), c.at[label])
	}
	for _, edit := range c.apply {
		edit()
	}
	for pos, text := range c.inserts {
		c.render.replace(c.render.offset(pos), c.render.offset(pos), text)
	}
	if len(c.faults) != 0 {
		return nil, errors.Join(c.faults...)
	}
	if err := c.render.selectImports(c.imports(), false); err != nil {
		return nil, err
	}
	return c.render.format()
}

func (c *callerFile) fault(pos token.Pos, format string, args ...any) {
	c.faults = append(c.faults, fmt.Errorf("line %d: "+format, slices.Concat([]any{c.fset.Position(pos).Line}, args)...))
}

// selector rewrites one selector, and says whether the walk goes on into it.
func (c *callerFile) selector(sel *ast.SelectorExpr) bool {
	info := c.caller.info
	if id, ok := sel.X.(*ast.Ident); ok {
		if name, ok := info.Uses[id].(*types.PkgName); ok {
			if name.Imported().Path() == c.p.path {
				c.qualified(sel, id)
			}
			return false
		}
	}
	selection := info.Selections[sel]
	if selection == nil || selection.Obj().Pkg() == nil || selection.Obj().Pkg().Path() != c.p.path {
		return true
	}
	method, ok := selection.Obj().(*types.Func)
	if !ok {
		return true
	}
	source, d := c.sourceMethod(method)
	if d == nil {
		return true
	}
	dest, name := c.dest[d], c.renamed(source)
	if d.recv != c.p.serverName() || dest == "core" {
		if name != method.Name() {
			c.apply = append(c.apply, func() { c.replace(sel.Sel, name) })
		}
		return true
	}
	path, covered := c.serverPath(selection, dest)
	if covered {
		return true
	}
	if selection.Kind() == types.MethodExpr {
		c.methodExpression(sel, source, dest, name, path)
		return false
	}
	c.serverCall(sel, dest, name, path)
	return true
}

// qualified rewrites the name of a declaration of the source package, such as core.Deps.
func (c *callerFile) qualified(sel *ast.SelectorExpr, pkg *ast.Ident) {
	obj := c.p.types.Scope().Lookup(sel.Sel.Name)
	d := c.p.declOf(obj)
	if d == nil {
		c.fault(sel.Pos(), "%s names nothing of %s", sel.Sel.Name, c.p.path)
		return
	}
	dest, name := c.dest[d], c.renamed(obj)
	if dest == c.p.home() {
		if name != sel.Sel.Name {
			c.apply = append(c.apply, func() { c.replace(sel.Sel, name) })
		}
		return
	}
	c.released[pkg] = true
	if c.caller.path == c.packagePath(dest) {
		if _, found := c.caller.types.Scope().Innermost(sel.Pos()).LookupParent(name, sel.Pos()); found != nil && found.Parent() != types.Universe {
			c.fault(sel.Pos(), "%s of this file hides %s, which joins the package", c.fset.Position(found.Pos()), name)
			return
		}
		c.apply = append(c.apply, func() { c.replace(sel, name) })
		return
	}
	c.at[dest] = append(c.at[dest], sel.Pos())
	c.apply = append(c.apply, func() { c.replace(sel, qualified(c.aliases[c.packagePath(dest)], name)) })
}

func (c *callerFile) replace(node ast.Node, text string) {
	c.render.replace(c.render.offset(node.Pos()), c.render.offset(node.End()), text)
}

// sourceMethod finds the declaration of a method that the caller read from export data.
func (c *callerFile) sourceMethod(method *types.Func) (types.Object, *decl) {
	recv := method.Signature().Recv()
	if recv == nil {
		return nil, nil
	}
	t := types.Unalias(recv.Type())
	if ptr, ok := t.(*types.Pointer); ok {
		t = types.Unalias(ptr.Elem())
	}
	named, ok := t.(*types.Named)
	if !ok {
		return nil, nil
	}
	owner := c.p.types.Scope().Lookup(named.Obj().Name())
	if owner == nil {
		return nil, nil
	}
	found, _, _ := types.LookupFieldOrMethod(owner.Type(), true, c.p.types, method.Name())
	found = origin(found)
	return found, c.p.declOf(found)
}

// serverPath is the text that leads from the operand of a selection to the core.Server that carries
// its method, and covered says that the operand is or embeds the Server of dest, so the selection
// finds the method there after the move.
func (c *callerFile) serverPath(selection *types.Selection, dest string) (path string, covered bool) {
	path, passed := embeddedPath(selection)
	if c.p.home() == "api" {
		path += ".Server" // the api server wraps the core.Server
	}
	return path, slices.ContainsFunc(passed, func(t types.Type) bool { return c.isServerOf(t, dest) })
}

// embeddedPath is the text that leads from the operand of a selection to the value whose method it
// selects, such as .Server where a subject's Server embeds that value. passed holds the types on the
// way, the operand's first.
func embeddedPath(selection *types.Selection) (path string, passed []types.Type) {
	at := selection.Recv()
	passed = []types.Type{at}
	index := selection.Index()
	for _, i := range index[:len(index)-1] {
		t := types.Unalias(at)
		if ptr, ok := t.Underlying().(*types.Pointer); ok {
			t = ptr.Elem()
		}
		field := t.Underlying().(*types.Struct).Field(i)
		path += "." + field.Name()
		at = field.Type()
		passed = append(passed, at)
	}
	return path, passed
}

func (c *callerFile) isServerOf(t types.Type, dest string) bool {
	t = types.Unalias(t)
	if ptr, ok := t.(*types.Pointer); ok {
		t = types.Unalias(ptr.Elem())
	}
	named, ok := t.(*types.Named)
	return ok && named.Obj().Name() == "Server" && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == c.packagePath(dest)
}

// serverCall gives the method that sel selects the Server of dest: s.Load becomes documents.Of(s).Load.
func (c *callerFile) serverCall(sel *ast.SelectorExpr, dest, name, path string) {
	c.useServer(dest, sel.Pos())
	c.apply = append(c.apply, func() {
		before, after := c.serverOf(dest)
		if value := wrappedServer(sel.X); value != nil && path == ".Server" {
			// The operand only wraps a core.Server, so the core.Server itself goes to the new one.
			c.render.replace(c.render.offset(sel.X.Pos()), c.render.offset(value.Pos()), before)
			c.render.replace(c.render.offset(value.End()), c.render.offset(sel.X.End()), after)
		} else {
			c.inserts[sel.X.Pos()] += before
			c.inserts[sel.X.End()] += path + after
		}
		if name != sel.Sel.Name {
			c.replace(sel.Sel, name)
		}
	})
}

// wrappedServer gives v of (&issues.Server{Server: v}), and nil for any other expression.
func wrappedServer(expr ast.Expr) ast.Expr {
	address, ok := ast.Unparen(expr).(*ast.UnaryExpr)
	if !ok || address.Op != token.AND {
		return nil
	}
	lit, ok := address.X.(*ast.CompositeLit)
	if !ok || len(lit.Elts) != 1 {
		return nil
	}
	field, ok := lit.Elts[0].(*ast.KeyValueExpr)
	if !ok {
		return nil
	}
	if key, ok := field.Key.(*ast.Ident); !ok || key.Name != "Server" {
		return nil
	}
	return field.Value
}

func (c *callerFile) useServer(dest string, pos token.Pos) {
	if c.caller.path != c.packagePath(dest) {
		c.at[dest] = append(c.at[dest], pos)
	}
}

func (c *callerFile) serverOf(dest string) (before, after string) {
	c.wrapped[dest] = true
	if c.caller.path == c.packagePath(dest) {
		return serverOf("")
	}
	return serverOf(c.aliases[c.packagePath(dest)])
}

// methodExpression writes a function where the caller binds a method of the server without a server,
// as a route binds its handler: (*core.Server).GetArtifact.
func (c *callerFile) methodExpression(sel *ast.SelectorExpr, method types.Object, dest, name, path string) {
	c.useServer(dest, sel.Pos())
	c.apply = append(c.apply, func() {
		recv := ast.Unparen(sel.X)
		recvType := string(c.render.file.src[c.render.offset(recv.Pos()):c.render.offset(recv.End())])
		before, after := c.serverOf(dest)
		c.replace(sel, forwardingClosure(method.(*types.Func).Signature(), 0, recvType, func(t types.Type) string { return c.typeName(t, sel.Pos()) },
			func(s string, args []string) string {
				return before + s + path + after + "." + name + "(" + strings.Join(args, ", ") + ")"
			}))
	})
	// The receiver type of the function keeps its name, and so keeps the import of its package.
}

func (c *callerFile) typeName(t types.Type, pos token.Pos) string {
	return renderTypeName(t, func(obj *types.TypeName) string {
		d := c.p.declOf(obj)
		if d == nil {
			return ""
		}
		if path := c.packagePath(c.dest[d]); path != c.caller.path {
			c.exportType(d, obj)
			return qualified(c.nameImport(path, packageName(c.dest[d]), []token.Pos{pos}), c.renamed(obj))
		}
		return c.renamed(obj)
	}, func(pkg *types.Package) string {
		if pkg.Path() == c.caller.path {
			return ""
		}
		return c.nameImport(pkg.Path(), pkg.Name(), []token.Pos{pos})
	})
}

// nameImport gives the name under which the file can name the package of path at each position. It adds
// the import where the file has none, or where something hides the name of the one it has.
func (c *callerFile) nameImport(path, name string, at []token.Pos) string {
	if alias := c.aliases[path]; alias != "" && c.free(alias, path, at) {
		return alias
	}
	for _, spec := range c.parsed.Imports {
		if imported := c.caller.info.PkgNameOf(spec); importPath(spec) == path && imported != nil && imported.Name() != "_" && c.free(imported.Name(), path, at) {
			c.aliases[path] = imported.Name()
			return imported.Name()
		}
	}
	second := "api" + name
	if !strings.HasPrefix(path, c.p.apiPath()+"/") {
		second = name + "pkg"
	}
	alias := name
	for i := 1; c.caller.types.Scope().Lookup(alias) != nil || c.imported(alias) || !c.free(alias, "", at); i++ {
		alias = second
		if i > 1 {
			alias += strconv.Itoa(i)
		}
	}
	c.aliases[path] = alias
	c.added = append(c.added, renderImport{alias, path})
	return alias
}

// free says whether alias names the import of path at each position, or nothing where path is "".
func (c *callerFile) free(alias, path string, at []token.Pos) bool {
	for _, pos := range at {
		_, found := c.caller.types.Scope().Innermost(pos).LookupParent(alias, pos)
		name, isImport := found.(*types.PkgName)
		if found != nil && !(isImport && path != "" && name.Imported().Path() == path) {
			return false
		}
		if found == nil && path != "" && !slices.Contains(c.added, renderImport{alias, path}) {
			return false
		}
	}
	return true
}

func (c *callerFile) imported(alias string) bool {
	return slices.ContainsFunc(c.parsed.Imports, func(spec *ast.ImportSpec) bool {
		name := c.caller.info.PkgNameOf(spec)
		return name != nil && name.Name() == alias
	}) || slices.ContainsFunc(c.added, func(spec renderImport) bool { return spec.alias == alias })
}

// imports gives the imports of the file after the move: without those of the source package that the
// move leaves with no use.
func (c *callerFile) imports() map[renderImport]bool {
	kept := map[*types.PkgName]bool{}
	for id, obj := range c.caller.info.Uses {
		if name, ok := obj.(*types.PkgName); ok && !c.released[id] {
			kept[name] = true
		}
	}
	wanted := map[renderImport]bool{}
	for _, spec := range c.parsed.Imports {
		name := c.caller.info.PkgNameOf(spec)
		path := importPath(spec)
		if path == c.p.path && name != nil && name.Name() != "_" && !kept[name] && c.aliases[path] != name.Name() {
			continue
		}
		wanted[renderImport{c.render.importAlias(spec, path), path}] = true
	}
	for _, spec := range c.added {
		wanted[spec] = true
	}
	return wanted
}
