package transform

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/tools/moves/internal/gitx"
)

// splice replaces src[start:end] with text.
type splice struct {
	start, end int
	text       string
}

// spliced is src with splices, which do not overlap, applied.
func spliced(src []byte, splices []splice) []byte {
	slices.SortStableFunc(splices, func(a, b splice) int { return cmp.Compare(a.start, b.start) })
	var out bytes.Buffer
	out.Grow(len(src))
	at := 0
	for _, s := range splices {
		out.Write(src[at:s.start])
		out.WriteString(s.text)
		at = s.end
	}
	out.Write(src[at:])
	return out.Bytes()
}

// generate writes nothing yet: it computes every file the move writes and every file it
// deletes, refuses a destination the tree holds otherwise, and returns the tree edits.
func (e *extraction) generate(ctx context.Context) ([]gitx.Edit, error) {
	out := map[string][]byte{} // path -> new content
	var deleted []string

	if len(e.moving) > 0 {
		content, err := e.destination()
		if err != nil {
			return nil, err
		}
		out[e.x.destFile] = content
	}
	for _, g := range e.tests {
		content := g.src
		switch g.f.Name.Name {
		case e.name, e.name + "_test":
			start, end := g.offset(g.f.Name.Pos()), g.offset(g.f.Name.End())
			content = spliced(g.src, []splice{{start, end, e.destName + strings.TrimPrefix(g.f.Name.Name, e.name)}})
		}
		out[e.x.tests[g.path]] = content
		deleted = append(deleted, g.path)
	}
	for _, g := range e.pkgFiles {
		if e.movedTest(g.f.Package) != nil {
			continue
		}
		content, emptied, err := e.editSource(g)
		if err != nil {
			return nil, err
		}
		switch {
		case emptied:
			deleted = append(deleted, g.path)
		case content != nil:
			out[g.path] = content
		}
	}
	if !e.x.Aliases {
		if err := e.rewriteImporters(ctx, out); err != nil {
			return nil, err
		}
	}
	e.checkDestination(out)
	if len(e.findings) > 0 {
		return nil, e.x.refuse(e.findings)
	}

	var edits []gitx.Edit
	for _, p := range deleted {
		edits = append(edits, gitx.Edit{Path: p, Delete: true})
	}
	paths := slices.Sorted(maps.Keys(out))
	contents := make([][]byte, len(paths))
	for i, p := range paths {
		contents[i] = out[p]
	}
	oids, err := e.r.HashBlobs(ctx, contents)
	if err != nil {
		return nil, err
	}
	for i, p := range paths {
		mode := "100644"
		if en, ok := e.byPath[p]; ok {
			if en.OID == oids[i] {
				continue
			}
			mode = en.Mode
		}
		edits = append(edits, gitx.Edit{Path: p, Mode: mode, OID: oids[i]})
	}
	return edits, nil
}

// destination is the destination file: the package clause, the imports the moved declarations
// use, and each moved declaration's text as its file holds it, in file and then position order.
func (e *extraction) destination() ([]byte, error) {
	specs := map[string]string{} // the name a moved declaration uses -> its import spec
	paths := map[string]string{} // the name -> its path
	for _, md := range e.moving {
		g := md.file
		ast.Inspect(md.decl, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			id, ok := sel.X.(*ast.Ident)
			if !ok || id.Obj != nil {
				return true
			}
			var p string
			switch obj := e.info.Uses[id].(type) {
			case *types.PkgName:
				p = obj.Imported().Path()
			case nil:
				local := e.localNames(g)
				for _, candidate := range slices.Sorted(maps.Keys(local)) {
					if local[candidate] == id.Name {
						p = candidate
						break
					}
				}
				if p == "" {
					e.findings = append(e.findings, g.finding("unknown-import", id.Pos(), fmt.Sprintf("%s uses %s, which names no import of %s whose package name legion-carry can tell", declName(g, id.Pos()), id.Name, g.path)))
					return true
				}
			default:
				return true
			}
			if prev, ok := paths[id.Name]; ok && prev != p {
				e.findings = append(e.findings, g.finding("import-conflict", id.Pos(), fmt.Sprintf("%s uses %s as %s, and another moved declaration uses %s as %s", declName(g, id.Pos()), id.Name, p, id.Name, prev)))
				return true
			}
			spec := strconv.Quote(p)
			if n := e.names[p]; !n.sure || n.name != id.Name {
				spec = id.Name + " " + spec
			}
			for _, name := range slices.Sorted(maps.Keys(paths)) {
				if name != id.Name && paths[name] == p {
					e.findings = append(e.findings, g.finding("import-conflict", id.Pos(), fmt.Sprintf("%s uses %s as %s, and another moved declaration uses it as %s", declName(g, id.Pos()), p, id.Name, name)))
				}
			}
			paths[id.Name], specs[id.Name] = p, spec
			return true
		})
	}
	var b strings.Builder
	if e.newPackage {
		fmt.Fprintf(&b, "// Package %s holds the declarations move %s took from %s.\n", e.destName, e.x.ID, e.x.SourcePackage)
	}
	fmt.Fprintf(&b, "package %s\n", e.destName)
	if len(specs) > 0 {
		var std, others []string
		for name, spec := range specs {
			if isStd(paths[name]) {
				std = append(std, spec)
			} else {
				others = append(others, spec)
			}
		}
		slices.Sort(std)
		slices.Sort(others)
		b.WriteString("\nimport (\n")
		for _, spec := range std {
			b.WriteString("\t" + spec + "\n")
		}
		if len(std) > 0 && len(others) > 0 {
			b.WriteString("\n")
		}
		for _, spec := range others {
			b.WriteString("\t" + spec + "\n")
		}
		b.WriteString(")\n")
	}
	for _, md := range e.moving {
		g := md.file
		b.WriteString("\n")
		b.Write(g.src[g.offset(md.start):g.offset(md.end)])
		b.WriteString("\n")
	}
	formatted, err := format.Source([]byte(b.String()))
	if err != nil {
		return nil, fmt.Errorf("the moved declarations of map %s do not make a Go file: %w", e.x.ID, err)
	}
	return formatted, nil
}

// isStd reports whether p is a standard library path: its first element has no dot.
func isStd(p string) bool {
	first, _, _ := strings.Cut(p, "/")
	return !strings.Contains(first, ".")
}

// destLocal is the name f refers to the destination package by: its import's name where f
// imports it, else the package's name, or a name built on it that taken does not hold.
func (e *extraction) destLocal(f *ast.File, taken func(string) bool) (string, bool) {
	if name := importedAs(f, e.x.DestPackage, e.destName); name != "" {
		return name, true
	}
	name := e.destName
	for i := 1; taken(name); i++ {
		name = fmt.Sprintf("%spkg%d", e.destName, i)
	}
	return name, false
}

// editSource is g after the move: each moved declaration replaced by its forwarders, or removed;
// without aliases, each reference to a moved name rewritten to the destination; its imports
// made to match. It is nil where the move does not touch g, and emptied where nothing but its
// imports is left of a file the move took declarations from.
func (e *extraction) editSource(g *goFile) ([]byte, bool, error) {
	took := slices.ContainsFunc(e.moving, func(md *movedDecl) bool { return md.file == g })
	if !took && len(e.refs[g]) == 0 {
		return nil, false, nil
	}
	names := e.localNames(g)
	importNames := map[string]bool{}
	for _, n := range names {
		importNames[n] = true
	}
	local, imported := e.destLocal(g.f, func(n string) bool {
		return e.pkg.Scope().Lookup(n) != nil || importNames[n] || e.inner[g][n]
	})
	if imported && e.inner[g][local] {
		e.findings = append(e.findings, finding{kind: "import-conflict", where: g.path, path: g.path,
			text: fmt.Sprintf("imports %s as %s, a name a moved declaration of the file also declares, so its forwarder cannot reach the package", e.x.DestPackage, local)})
	}
	var splices []splice
	uses := false
	for _, md := range e.moving {
		if md.file != g {
			continue
		}
		text := ""
		if e.x.Aliases {
			text = e.forwarders(md, local)
		}
		uses = uses || text != ""
		splices = append(splices, splice{g.offset(md.start), g.offset(md.end), text})
	}
	for _, id := range e.refs[g] {
		splices = append(splices, splice{g.offset(id.Pos()), g.offset(id.End()), local + "." + id.Name})
		uses = true
	}
	for _, spec := range g.f.Imports {
		p, err := strconv.Unquote(spec.Path.Value)
		if err != nil || names[p] != "" {
			continue
		}
		e.findings = append(e.findings, g.finding("unknown-import", spec.Pos(), fmt.Sprintf("imports %s, whose package name legion-carry cannot tell, and the move edits the file", p)))
	}
	addSpec := ""
	if uses && !imported {
		addSpec = e.destSpec(local)
	}
	content, emptied, err := fixImports(g.path, qualifiersOf(g.f), spliced(g.src, splices), func(p string) string { return names[p] }, addSpec, e.x.DestPackage)
	if err != nil {
		return nil, false, err
	}
	if took && emptied {
		return nil, true, nil
	}
	return content, false, nil
}

// destSpec is the import spec of the destination package under the name local.
func (e *extraction) destSpec(local string) string {
	if local == e.destName {
		return strconv.Quote(e.x.DestPackage)
	}
	return local + " " + strconv.Quote(e.x.DestPackage)
}

// forwarders is what a moved declaration leaves at the source package with aliases: a
// //go:fix inline alias, const or forwarding function for each exported name it declares, none
// for a method or an unexported name.
func (e *extraction) forwarders(md *movedDecl, local string) string {
	g := md.file
	var out []string
	comment := func(name string) string {
		return fmt.Sprintf("// %s is %s.%s: move %s put the declaration there.\n//\n//go:fix inline\n", name, local, name, e.x.ID)
	}
	switch d := md.decl.(type) {
	case *ast.FuncDecl:
		if d.Recv == nil && d.Name.IsExported() {
			out = append(out, comment(d.Name.Name)+forwardFunc(g, d, local))
		}
	case *ast.GenDecl:
		for _, spec := range d.Specs {
			switch s := spec.(type) {
			case *ast.TypeSpec:
				if s.Name.IsExported() {
					params, args := typeParams(g, s.TypeParams)
					out = append(out, comment(s.Name.Name)+fmt.Sprintf("type %s%s = %s.%s%s", s.Name.Name, params, local, s.Name.Name, args))
				}
			case *ast.ValueSpec:
				for _, id := range s.Names {
					if id.IsExported() {
						out = append(out, comment(id.Name)+fmt.Sprintf("const %s = %s.%s", id.Name, local, id.Name))
					}
				}
			}
		}
	}
	return strings.Join(out, "\n\n")
}

// typeParams is a type parameter list as declared ("[K comparable, V any]") and as passed
// ("[K, V]"), or "" for none.
func typeParams(g *goFile, list *ast.FieldList) (string, string) {
	if list == nil || len(list.List) == 0 {
		return "", ""
	}
	var params, args []string
	for _, f := range list.List {
		var names []string
		for _, id := range f.Names {
			names = append(names, id.Name)
		}
		params = append(params, strings.Join(names, ", ")+" "+g.text(f.Type))
		args = append(args, names...)
	}
	return "[" + strings.Join(params, ", ") + "]", "[" + strings.Join(args, ", ") + "]"
}

// forwardFunc is a function of d's signature that calls local's function of d's name with its
// parameters and returns what it returns. A parameter with no name, or the blank one, is given
// one the signature does not use.
func forwardFunc(g *goFile, d *ast.FuncDecl, local string) string {
	taken := identNames(d.Type)
	fresh := 0
	name := func() string {
		for {
			n := fmt.Sprintf("arg%d", fresh)
			fresh++
			if !taken[n] {
				return n
			}
		}
	}
	params, targs := typeParams(g, d.Type.TypeParams)
	var decl, call []string
	for _, f := range d.Type.Params.List {
		var names []string
		for _, id := range f.Names {
			if id.Name == "_" {
				names = append(names, name())
			} else {
				names = append(names, id.Name)
			}
		}
		if len(names) == 0 {
			names = []string{name()}
		}
		decl = append(decl, strings.Join(names, ", ")+" "+g.text(f.Type))
		for _, n := range names {
			if _, variadic := f.Type.(*ast.Ellipsis); variadic {
				n += "..."
			}
			call = append(call, n)
		}
	}
	results, ret := "", ""
	if d.Type.Results != nil && len(d.Type.Results.List) > 0 {
		results, ret = " "+g.text(d.Type.Results), "return "
	}
	return fmt.Sprintf("func %s%s(%s)%s {\n\t%s%s.%s%s(%s)\n}", d.Name.Name, params, strings.Join(decl, ", "), results, ret, local, d.Name.Name, targs, strings.Join(call, ", "))
}

// identNames is every identifier name in n.
func identNames(n ast.Node) map[string]bool {
	names := map[string]bool{}
	ast.Inspect(n, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			names[id.Name] = true
		}
		return true
	})
	return names
}

// fixImports removes only imports the edit made unused: a name used before the splice but not
// after it. It adds addSpec (none for "") as an import of addPath, formats the file, and reports
// whether the file declares nothing but imports.
func fixImports(name string, wasUsed map[string]bool, src []byte, nameOf func(path string) string, addSpec, addPath string) ([]byte, bool, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, parser.ParseComments)
	if err != nil {
		return nil, false, fmt.Errorf("the move's edit of %s is no Go file: %w", name, err)
	}
	emptied := !slices.ContainsFunc(f.Decls, func(d ast.Decl) bool {
		gd, ok := d.(*ast.GenDecl)
		return !ok || gd.Tok != token.IMPORT
	})
	tf := fset.File(f.Package)
	used := qualifiersOf(f)
	var splices []splice
	for _, d := range f.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.IMPORT {
			continue
		}
		var drop []*ast.ImportSpec
		for _, spec := range gd.Specs {
			s := spec.(*ast.ImportSpec)
			p, err := strconv.Unquote(s.Path.Value)
			if err != nil {
				continue
			}
			local := nameOf(p)
			if s.Name != nil {
				local = s.Name.Name
			}
			if local != "" && local != "_" && local != "." && p != "C" && wasUsed[local] && !used[local] {
				drop = append(drop, s)
			}
		}
		if len(drop) == 0 {
			continue
		}
		if len(drop) == len(gd.Specs) {
			start := gd.Pos()
			if gd.Doc != nil {
				start = gd.Doc.Pos()
			}
			s, e := wholeLines(src, tf.Offset(start), tf.Offset(gd.End()))
			splices = append(splices, splice{s, e, ""})
			continue
		}
		for _, s := range drop {
			start, end := s.Pos(), s.End()
			if s.Doc != nil {
				start = s.Doc.Pos()
			}
			if s.Comment != nil {
				end = s.Comment.End()
			}
			a, b := wholeLines(src, tf.Offset(start), tf.Offset(end))
			splices = append(splices, splice{a, b, ""})
		}
	}
	src = spliced(src, splices)
	if addSpec != "" {
		if src, err = addImport(name, src, addSpec, addPath); err != nil {
			return nil, false, err
		}
	}
	formatted, err := format.Source(src)
	if err != nil {
		return nil, false, fmt.Errorf("the move's edit of %s is no Go file: %w", name, err)
	}
	return formatted, emptied, nil
}

// wholeLines widens [start, end) to the whole lines it is on, their newline included, where only
// blanks stand beside it on them.
func wholeLines(src []byte, start, end int) (int, int) {
	s, e := start, end
	for s > 0 && (src[s-1] == ' ' || src[s-1] == '\t') {
		s--
	}
	for e < len(src) && (src[e] == ' ' || src[e] == '\t') {
		e++
	}
	if (s == 0 || src[s-1] == '\n') && (e == len(src) || src[e] == '\n') {
		if e < len(src) {
			e++
		}
		return s, e
	}
	return start, end
}

// addImport adds spec, an import of p, to src: into its last parenthesized import block, as a
// group of its own after standard library imports when p is not one; as a block with its last
// single import; or after the package clause where it has none.
func addImport(name string, src []byte, spec, p string) ([]byte, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, parser.ImportsOnly|parser.ParseComments)
	if err != nil {
		return nil, fmt.Errorf("the move's edit of %s is no Go file: %w", name, err)
	}
	tf := fset.File(f.Package)
	var last *ast.GenDecl
	for _, d := range f.Decls {
		if gd, ok := d.(*ast.GenDecl); ok && gd.Tok == token.IMPORT && len(gd.Specs) > 0 {
			last = gd
		}
	}
	if last == nil {
		at := tf.Offset(f.Name.End())
		return spliced(src, []splice{{at, at, "\n\nimport " + spec + "\n"}}), nil
	}
	lastSpec := last.Specs[len(last.Specs)-1].(*ast.ImportSpec)
	lastPath, _ := strconv.Unquote(lastSpec.Path.Value)
	gap := ""
	if isStd(lastPath) && !isStd(p) {
		gap = "\n"
	}
	if last.Lparen.IsValid() {
		at := tf.Offset(last.Rparen)
		lead := ""
		if at > 0 && src[at-1] != '\n' {
			lead = "\n"
		}
		return spliced(src, []splice{{at, at, lead + gap + "\t" + spec + "\n"}}), nil
	}
	start, end := tf.Offset(last.Pos()), tf.Offset(last.End())
	old := string(src[tf.Offset(lastSpec.Pos()):tf.Offset(lastSpec.End())])
	return spliced(src, []splice{{start, end, "import (\n\t" + old + "\n" + gap + "\t" + spec + "\n)"}}), nil
}

// rewriteImporters rewrites, without aliases, every Go file that imports the source package and
// refers to a name that moved: each such reference to the destination package, adding its
// import, and dropping the source package's import where nothing else uses it. The importers are
// the tree's Go files naming the source package's import path, but for the source package's own
// files, which cannot import it, and the test files that move, which are read at their
// destination in out, where the move already wrote them.
func (e *extraction) rewriteImporters(ctx context.Context, out map[string][]byte) error {
	hits, err := e.r.Grep(ctx, e.tree, []string{strconv.Quote(e.x.SourcePackage)}, []string{"*.go"})
	if err != nil {
		return err
	}
	var paths, oids []string
	for _, p := range hits {
		_, moving := e.x.tests[p]
		if _, own := e.pkgByPath[p]; !moving && !own {
			paths = append(paths, p)
			oids = append(oids, e.byPath[p].OID)
		}
	}
	blobs, err := e.r.Blobs(ctx, oids)
	if err != nil {
		return err
	}
	sources := make(map[string][]byte, len(paths))
	for _, p := range paths {
		sources[p] = blobs[e.byPath[p].OID]
	}
	for _, g := range e.tests {
		if g.f.Name.Name == e.name+"_test" {
			sources[e.x.tests[g.path]] = out[e.x.tests[g.path]]
		}
	}
	for _, p := range slices.Sorted(maps.Keys(sources)) {
		content, err := e.rewriteImporter(p, sources[p])
		if err != nil {
			return err
		}
		if content != nil {
			out[p] = content
		}
	}
	return nil
}

// rewriteImporter is one importer of the source package with each reference to a moved name
// rewritten, or nil where it refers to none.
func (e *extraction) rewriteImporter(p string, src []byte) ([]byte, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, p, src, 0)
	if err != nil {
		e.findings = append(e.findings, unparsable(p, err))
		return nil, nil
	}
	g := &goFile{path: p, src: src, f: f, tf: fset.File(f.Package)}
	var srcLocal string
	for _, spec := range f.Imports {
		if q, err := strconv.Unquote(spec.Path.Value); err == nil && q == e.x.SourcePackage {
			srcLocal = e.name
			if spec.Name != nil {
				srcLocal = spec.Name.Name
			}
			if srcLocal == "." {
				e.findings = append(e.findings, g.finding("dot-import", spec.Pos(), fmt.Sprintf("imports %s with no name, and map %s moves names out of it", e.x.SourcePackage, e.x.ID)))
				return nil, nil
			}
		}
	}
	if srcLocal == "" || srcLocal == "_" {
		return nil, nil
	}
	idents := map[string]bool{}
	var refs []*ast.Ident
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.Ident:
			idents[n.Name] = true
		case *ast.SelectorExpr:
			if id, ok := n.X.(*ast.Ident); ok && id.Obj == nil && id.Name == srcLocal && e.fwdIDs[n.Sel.Name] {
				refs = append(refs, id)
			}
		}
		return true
	})
	if len(refs) == 0 {
		return nil, nil
	}
	local, imported := e.destLocal(f, func(n string) bool { return idents[n] })
	splices := make([]splice, len(refs))
	for i, id := range refs {
		splices[i] = splice{g.offset(id.Pos()), g.offset(id.End()), local}
	}
	addSpec := ""
	if !imported {
		addSpec = e.destSpec(local)
	}
	content, _, err := fixImports(p, qualifiersOf(f), spliced(src, splices), func(q string) string {
		if q == e.x.SourcePackage {
			return srcLocal
		}
		return ""
	}, addSpec, e.x.DestPackage)
	return content, err
}

// checkDestination refuses a destination the tree already holds with other content than the
// move writes there.
func (e *extraction) checkDestination(out map[string][]byte) {
	for p, old := range e.existing {
		if content, writes := out[p]; writes && !bytes.Equal(content, old) {
			e.findings = append(e.findings, finding{kind: "occupied-destination", where: p, text: fmt.Sprintf("the tree already holds %s, and map %s writes the moved declarations there", p, e.x.ID), path: p})
		}
	}
}

// localNames maps each import path of g to the name g refers to it by: the import's own name, or
// the package's. A package name that is only a guess is settled by the qualifiers g uses that no
// other import explains; one left unsettled maps to "". It is computed once per file.
func (e *extraction) localNames(g *goFile) map[string]string {
	if local, ok := e.local[g]; ok {
		return local
	}
	local := map[string]string{}
	qualifiers := qualifiersOf(g.f)
	explained := map[string]bool{}
	var unsure []string
	for _, spec := range g.f.Imports {
		p, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		switch n := e.names[p]; {
		case spec.Name != nil:
			local[p] = spec.Name.Name
		case n.sure || n.name != "" && qualifiers[n.name]:
			local[p] = n.name
		default:
			local[p] = ""
			unsure = append(unsure, p)
			continue
		}
		explained[local[p]] = true
	}
	if len(unsure) == 1 {
		var left []string
		for q := range qualifiers {
			if !explained[q] && e.pkg.Scope().Lookup(q) == nil {
				left = append(left, q)
			}
		}
		if len(left) == 1 {
			local[unsure[0]] = left[0]
		}
	}
	e.local[g] = local
	return local
}

// qualifiersOf is every name f uses as X in X.Sel that resolves to nothing in f itself: an
// import's name, or a package-level declaration of another file.
func qualifiersOf(f *ast.File) map[string]bool {
	qualifiers := map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok && id.Obj == nil {
				qualifiers[id.Name] = true
			}
		}
		return true
	})
	return qualifiers
}
