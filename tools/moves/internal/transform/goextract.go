package transform

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/format"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
)

func init() { Register(manifest.GoDeclExtract, extractTree) }

// A go_decl_extract map reads its fields so:
//
//   - sources[0] is the source package's directory, and each further source is a test file of
//     that directory that moves whole, to the destination at the same index.
//   - destinations[0] is the Go file of the destination package that receives the moved
//     declarations; its directory is the destination package's.
//   - source_package and dest_package are the two packages' import paths, held to the module
//     the tree's go.mod files make of the two directories where the tree has one.
//   - types, funcs and consts are the top-level names that move. A production method on a
//     moved type moves with it; a var never moves, since an alias cannot keep its identity.
//   - aliases leaves, at the source package, a //go:fix inline alias or forwarding function for
//     each exported name that moved, so its callers build unchanged; without it, every reference
//     to a moved name, in the source package and in every Go file importing it, is rewritten to
//     the destination package.

// declMap is a go_decl_extract map as the transform applies it.
type declMap struct {
	manifest.Manifest
	srcDir, destFile, destDir string
	// tests maps each test file that moves whole to where it goes.
	tests map[string]string
	// kinds maps each name the map moves to the kind it moves as: token.TYPE, token.FUNC or
	// token.CONST.
	kinds map[string]token.Token
}

// readDeclMap checks what a go_decl_extract map says on its own, before any tree is read, and
// refuses every problem it finds in one pass.
func readDeclMap(m manifest.Manifest) (*declMap, error) {
	x := &declMap{Manifest: m, tests: map[string]string{}, kinds: map[string]token.Token{}}
	var problems []string
	if len(m.Sources) != len(m.Destinations) {
		problems = append(problems, fmt.Sprintf("it has %d sources and %d destinations, which a go_decl_extract pairs", len(m.Sources), len(m.Destinations)))
	}
	x.srcDir, x.destFile = m.Sources[0], m.Destinations[0]
	x.destDir = path.Dir(x.destFile)
	switch {
	case !strings.HasSuffix(x.destFile, ".go") || strings.HasSuffix(x.destFile, "_test.go"):
		problems = append(problems, fmt.Sprintf("its first destination %s is no Go production file; it names the file that receives the moved declarations", x.destFile))
	case x.destDir == x.srcDir:
		problems = append(problems, fmt.Sprintf("its first destination %s is in the source directory %s", x.destFile, x.srcDir))
	}
	for i := 1; i < min(len(m.Sources), len(m.Destinations)); i++ {
		source, destination := m.Sources[i], m.Destinations[i]
		if path.Dir(source) != x.srcDir || !strings.HasSuffix(source, "_test.go") {
			problems = append(problems, fmt.Sprintf("source %s is no test file of %s; only a test file moves whole", source, x.srcDir))
		}
		if path.Dir(destination) != x.destDir || !strings.HasSuffix(destination, "_test.go") {
			problems = append(problems, fmt.Sprintf("destination %s is no test file of %s", destination, x.destDir))
		}
		x.tests[source] = destination
	}
	switch {
	case m.SourcePackage == "" || m.DestPackage == "":
		problems = append(problems, "source_package and dest_package must name both packages' import paths")
	case m.SourcePackage == m.DestPackage:
		problems = append(problems, "source_package and dest_package are the same package")
	}
	for _, list := range []struct {
		kind  token.Token
		names []string
	}{{token.TYPE, m.Types}, {token.FUNC, m.Funcs}, {token.CONST, m.Consts}} {
		for _, name := range list.names {
			switch prev, dup := x.kinds[name]; {
			case !token.IsIdentifier(name) || name == "_":
				problems = append(problems, fmt.Sprintf("%q in its %ss is no Go name", name, list.kind))
			case list.kind == token.FUNC && (name == "init" || name == "main"):
				problems = append(problems, fmt.Sprintf("func %s cannot move: Go gives it its meaning in its own package", name))
			case dup:
				problems = append(problems, fmt.Sprintf("%s is named twice, in its %ss and its %ss", name, prev, list.kind))
			default:
				x.kinds[name] = list.kind
			}
		}
	}
	if len(m.Types)+len(m.Funcs)+len(m.Consts) == 0 {
		problems = append(problems, "it names no type, func or const to move")
	}
	if len(problems) > 0 {
		return nil, x.invalid(problems)
	}
	return x, nil
}

func (x *declMap) invalid(problems []string) error {
	return &refuse.Refusal{
		Kind:    "invalid-map",
		Subject: x.ID,
		Reason:  "the go_decl_extract map is not one legion-carry can apply: " + strings.Join(problems, "; "),
		Next: fmt.Sprintf("correct %s/%s/manifest.json in the move's pull request; a map main has merged is never edited, so a merged one is corrected by a new move",
			manifest.RegistryDir, x.ID),
	}
}

// finding is one thing in the tree that keeps the move from being made: its kind, where it is
// (a path, or path:line) and what it is.
type finding struct {
	kind, where, text string
	path              string
	offset            int
}

// findingKinds orders the kinds a refusal lists, and so which kind names the refusal.
var findingKinds = []string{
	"unparsable", "declaration-kind", "grouped-declaration", "build-constrained", "cgo", "dot-import",
	"occupied-destination", "import-cycle", "unmoved-dependency", "destination-import", "unknown-import",
	"import-conflict", "private-method", "unresolved-member", "unkeyed-literal", "moved-test-dependency", "test-method",
}

// next is the author's next step for a kind of finding.
func (x *declMap) next(kind string) string {
	switch kind {
	case "unparsable":
		return "fix the Go syntax of each file above in your branch, commit, and run legion-carry again"
	case "declaration-kind":
		return fmt.Sprintf("declare each name above as the kind map %s moves it as, or rename it, in your branch; or merge the target by hand (`git merge`) and move it yourself", x.ID)
	case "grouped-declaration":
		return "merge the target by hand (`git merge`) and move the listed declarations without changing the declarations that stay"
	case "build-constrained":
		return fmt.Sprintf("move each declaration above into a file with no build constraint in your branch, then commit and run legion-carry again: map %s moves it into %s, which has none", x.ID, x.destFile)
	case "cgo":
		return fmt.Sprintf("move each declaration above out of its cgo file in your branch, then commit and run legion-carry again: %s does not import \"C\"", x.destFile)
	case "dot-import":
		return "give each import above a name in your branch instead of `.`, then commit and run legion-carry again"
	case "occupied-destination":
		return fmt.Sprintf("move or rename what your branch holds at each place above, then commit and run legion-carry again: map %s puts the moved declarations in %s", x.ID, x.destFile)
	case "import-cycle":
		return fmt.Sprintf("drop each import above of %s from %s in your branch, then commit and run legion-carry again: after the move %s imports %s", x.SourcePackage, x.destDir, x.SourcePackage, x.DestPackage)
	case "unmoved-dependency":
		return fmt.Sprintf("drop each use above from your branch, or merge the target by hand (`git merge`) and declare what it uses in %s beside the declaration that uses it: map %s moves only the declarations it names, and %s cannot import %s",
			x.DestPackage, x.ID, x.DestPackage, x.SourcePackage)
	case "destination-import":
		return fmt.Sprintf("drop each use above of %s from the declarations map %s moves into it, in your branch, then commit and run legion-carry again", x.DestPackage, x.ID)
	case "unknown-import":
		return "give each import above an explicit name in your branch (`<name> \"<path>\"`), then commit and run legion-carry again: legion-carry reads no package outside the repository to learn its name"
	case "import-conflict":
		return fmt.Sprintf("use one name for each import path, and one path for each name, across the files the moved declarations come from, in your branch: %s imports them together", x.destFile)
	case "private-method":
		return fmt.Sprintf("export each method, field or declaration above in your branch, or drop its use from %s, then commit and run legion-carry again: after the move it is unexported in %s, out of %s's reach",
			x.SourcePackage, x.DestPackage, x.SourcePackage)
	case "unresolved-member":
		return "give each receiver above an explicit Go type, then commit and run legion-carry again, or merge the target by hand (`git merge`)"
	case "unkeyed-literal":
		return "name each field in the struct literals above, then commit and run legion-carry again"
	case "moved-test-dependency":
		return fmt.Sprintf("remove each dependency above from the tests that stay in %s, or merge the target by hand (`git merge`)", x.srcDir)
	case "test-method":
		return fmt.Sprintf("convert each method above to a helper function (`func <Method>(a <Type>)`) in your branch, then commit and run legion-carry again: after the move the type is an alias of %s's, and Go defines no method on it in %s",
			x.DestPackage, x.SourcePackage)
	}
	return "merge the target by hand (`git merge`)"
}

// refuse is the one refusal of findings: named by the first kind of findingKinds among them, its
// subject the first finding's place, every finding listed on a line of its own.
func (x *declMap) refuse(findings []finding) error {
	rank := func(kind string) int { return slices.Index(findingKinds, kind) }
	slices.SortStableFunc(findings, func(a, b finding) int {
		return cmp.Or(cmp.Compare(rank(a.kind), rank(b.kind)), cmp.Compare(a.path, b.path), cmp.Compare(a.offset, b.offset))
	})
	findings = slices.CompactFunc(findings, func(a, b finding) bool { return a.kind == b.kind && a.where == b.where && a.text == b.text })
	first := findings[0]
	mixed := slices.ContainsFunc(findings, func(f finding) bool { return f.kind != first.kind })
	var reason strings.Builder
	fmt.Fprintf(&reason, "map %s cannot move its declarations from %s to %s in this tree (%d such lines):", x.ID, x.SourcePackage, x.DestPackage, len(findings))
	var kinds []string
	for _, f := range findings {
		reason.WriteString("\n  ")
		if mixed {
			reason.WriteString("[" + f.kind + "] ")
		}
		reason.WriteString(f.where + ": " + f.text)
		if !slices.Contains(kinds, f.kind) {
			kinds = append(kinds, f.kind)
		}
	}
	nexts := make([]string, len(kinds))
	for i, k := range kinds {
		nexts[i] = x.next(k)
	}
	return &refuse.Refusal{Kind: first.kind, Subject: first.where, Reason: reason.String(), Next: strings.Join(nexts, "; and ")}
}

// goFile is one Go file of the tree: its path, its bytes and its syntax.
type goFile struct {
	path string
	src  []byte
	f    *ast.File
	tf   *token.File
}

func (g *goFile) test() bool             { return strings.HasSuffix(g.path, "_test.go") }
func (g *goFile) offset(p token.Pos) int { return g.tf.Offset(p) }
func (g *goFile) at(p token.Pos) string  { return fmt.Sprintf("%s:%d", g.path, g.tf.Line(p)) }
func (g *goFile) text(n ast.Node) string { return string(g.src[g.offset(n.Pos()):g.offset(n.End())]) }
func (g *goFile) contains(p token.Pos) bool {
	return p >= token.Pos(g.tf.Base()) && p <= token.Pos(g.tf.Base()+g.tf.Size())
}

func (g *goFile) finding(kind string, p token.Pos, text string) finding {
	return finding{kind: kind, where: g.at(p), text: text, path: g.path, offset: g.offset(p)}
}

// movedDecl is one declaration that moves: its file, its syntax, and its span, from its doc
// comment to the end of a comment on its last line.
type movedDecl struct {
	file       *goFile
	decl       ast.Decl
	start, end token.Pos
}

// extraction is one application of a go_decl_extract map to one tree.
type extraction struct {
	x       *declMap
	r       *gitx.Repo
	fset    *token.FileSet
	tree    string
	entries []gitx.Entry
	byPath  map[string]gitx.Entry

	name       string             // the source package's name
	pkgFiles   []*goFile          // its production and internal test files
	external   []*goFile          // its external test files
	pkgByPath  map[string]*goFile // pkgFiles by path
	others     []*goFile          // the destination directory's Go files the move does not write
	existing   map[string][]byte  // what the tree holds where the move writes a destination file
	destName   string             // the destination package's name
	newPackage bool               // whether the move makes the destination package

	localImports map[string][]*gitx.Entry

	moving []*movedDecl
	tests  []*goFile       // the test files that move whole
	types  map[string]bool // the types that move
	spans  [][2]token.Pos  // what moves, sorted and merged: the moved declarations and test files
	files  map[*token.File]*goFile
	pkg    *types.Package
	info   *types.Info
	names  map[string]pkgName // each import path's package name
	fwd    map[types.Object]bool
	fwdIDs map[string]bool // the names of fwd's objects
	// For each file of the source package: the uses of fwd's objects outside what moves, which a
	// move without aliases rewrites; the names the name for the destination package must not
	// take, as declared below package scope (with aliases, by the signatures a forwarder copies;
	// without, anywhere in the file); and the names it refers to its imports by (localNames).
	refs  map[*goFile][]*ast.Ident
	inner map[*goFile]map[string]bool
	local map[*goFile]map[string]string

	findings []finding
}

// pkgName is the name an import path's package declares, and whether it was read rather than
// guessed from the path.
type pkgName struct {
	name string
	sure bool
}

// extractTree moves the declarations a go_decl_extract map names, and the production methods
// on its types, from the source package into the destination file, with the map's test files;
// leaves //go:fix inline forwarders at the source package where the map asks, and otherwise
// rewrites every reference; and leaves every other file byte for byte. A tree whose source
// package holds none of the names, or holds only the forwarders a move left, is the move already
// made, or a tree from before the names existed, and is returned as it is. Anything in the tree
// that would make the move wrong is refused before any object is written, every line at once.
func extractTree(ctx context.Context, r *gitx.Repo, tree string, m manifest.Manifest) (string, error) {
	x, err := readDeclMap(m)
	if err != nil {
		return "", err
	}
	treeOID, err := r.Tree(ctx, tree)
	if err != nil {
		return "", err
	}
	entries, err := r.LsTree(ctx, treeOID)
	if err != nil {
		return "", err
	}
	e := &extraction{x: x, r: r, fset: token.NewFileSet(), tree: treeOID, entries: entries, byPath: make(map[string]gitx.Entry, len(entries)), files: map[*token.File]*goFile{}}
	for _, en := range entries {
		e.byPath[en.Path] = en
	}
	if err := e.checkImportPaths(ctx); err != nil {
		return "", err
	}
	moves, err := e.load(ctx)
	if err != nil {
		return "", err
	}
	if !moves {
		return treeOID, nil
	}
	if err := e.analyze(ctx); err != nil {
		return "", err
	}
	edits, err := e.generate(ctx)
	if err != nil {
		return "", err
	}
	if len(edits) == 0 {
		return treeOID, nil
	}
	return r.EditTree(ctx, treeOID, edits)
}

// checkImportPaths holds source_package and dest_package to the import paths the tree's go.mod
// files give the two directories, where the tree has a go.mod above them.
func (e *extraction) checkImportPaths(ctx context.Context) error {
	var problems []string
	for _, p := range []struct{ field, dir, want string }{{"source_package", e.x.srcDir, e.x.SourcePackage}, {"dest_package", e.x.destDir, e.x.DestPackage}} {
		got, _, err := importPath(ctx, e.r, e.byPath, p.dir)
		if err != nil {
			return err
		}
		if got != "" && got != p.want {
			problems = append(problems, fmt.Sprintf("%s is %s, and this tree's go.mod makes %s the package %s", p.field, p.want, p.dir, got))
		}
	}
	if len(problems) > 0 {
		return e.x.invalid(problems)
	}
	return nil
}

// parse reads and parses the Go files of entries, recording a syntax error as a finding.
func (e *extraction) parse(ctx context.Context, entries []gitx.Entry) ([]*goFile, error) {
	oids := make([]string, 0, len(entries))
	for _, en := range entries {
		oids = append(oids, en.OID)
	}
	blobs, err := e.r.Blobs(ctx, oids)
	if err != nil {
		return nil, err
	}
	files := make([]*goFile, 0, len(entries))
	for _, en := range entries {
		g := &goFile{path: en.Path, src: blobs[en.OID]}
		f, err := parser.ParseFile(e.fset, en.Path, g.src, parser.ParseComments)
		if err != nil {
			e.findings = append(e.findings, unparsable(en.Path, err))
			continue
		}
		g.f, g.tf = f, e.fset.File(f.Package)
		e.files[g.tf] = g
		files = append(files, g)
	}
	return files, nil
}

// unparsable is the finding for a Go file at p that does not parse.
func unparsable(p string, err error) finding {
	return finding{kind: "unparsable", where: p, text: err.Error(), path: p}
}

// load reads the source package and the destination directory, and finds what moves. It reports
// false where nothing does.
func (e *extraction) load(ctx context.Context) (bool, error) {
	var srcEntries, destEntries []gitx.Entry
	for _, en := range e.entries {
		if en.Type != "blob" || en.Mode == "120000" || !strings.HasSuffix(en.Path, ".go") {
			continue
		}
		switch path.Dir(en.Path) {
		case e.x.srcDir:
			srcEntries = append(srcEntries, en)
		case e.x.destDir:
			destEntries = append(destEntries, en)
		}
	}
	if len(srcEntries) == 0 {
		return false, nil
	}
	src, err := e.parse(ctx, srcEntries)
	if err != nil {
		return false, err
	}
	dest, err := e.parse(ctx, destEntries)
	if err != nil {
		return false, err
	}
	if len(e.findings) > 0 {
		return false, e.x.refuse(e.findings)
	}

	count := map[string]int{}
	for _, g := range src {
		if !g.test() {
			count[g.f.Name.Name]++
		}
	}
	for name, n := range count {
		if n > count[e.name] || n == count[e.name] && name < e.name {
			e.name = name
		}
	}
	if e.name == "" {
		e.name = strings.TrimSuffix(src[0].f.Name.Name, "_test")
	}
	e.pkgByPath = map[string]*goFile{}
	for _, g := range src {
		if g.f.Name.Name == e.name {
			e.pkgFiles = append(e.pkgFiles, g)
			e.pkgByPath[g.path] = g
		} else if g.test() && g.f.Name.Name == e.name+"_test" {
			e.external = append(e.external, g)
		}
		if _, ok := e.x.tests[g.path]; ok {
			e.tests = append(e.tests, g)
		}
	}
	e.existing = map[string][]byte{}
	for _, g := range dest {
		if g.path == e.x.destFile || slices.Contains(e.x.Destinations[1:], g.path) {
			e.existing[g.path] = g.src
			continue
		}
		e.others = append(e.others, g)
	}
	if e.destName, e.newPackage, err = e.destPackageName(); err != nil {
		return false, err
	}

	e.findMoving()
	if len(e.findings) > 0 {
		return false, e.x.refuse(e.findings)
	}
	return len(e.moving) > 0 || len(e.tests) > 0, nil
}

// findMoving lists the declarations of the source package's production files that move: each
// one the map names, unless it is already the forwarder a move leaves, and each method on a type
// that moves. It records a name declared as another kind than the map says, a grouped
// declaration the move would split, and a moved declaration in a file with a build constraint,
// a cgo file or a dot import.
func (e *extraction) findMoving() {
	e.types = map[string]bool{}
	var methods []*movedDecl
	for _, g := range e.pkgFiles {
		if g.test() {
			continue
		}
		local := importedAs(g.f, e.x.DestPackage, e.destName)
		for _, d := range g.f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if d.Recv != nil {
					methods = append(methods, e.span(g, d))
					continue
				}
				kind, named := e.x.kinds[d.Name.Name]
				switch {
				case !named || isForwardFunc(d, local):
				case kind != token.FUNC:
					e.findings = append(e.findings, g.finding("declaration-kind", d.Name.Pos(), fmt.Sprintf("%s is a func, and map %s moves it as a %s", d.Name.Name, e.x.ID, kind)))
				default:
					e.moving = append(e.moving, e.span(g, d))
				}
			case *ast.GenDecl:
				e.findGeneral(g, d, local)
			}
		}
	}
	for _, md := range methods {
		if e.types[receiverBase(md.decl.(*ast.FuncDecl).Recv)] {
			e.moving = append(e.moving, md)
		}
	}
	slices.SortFunc(e.moving, func(a, b *movedDecl) int { return cmp.Compare(a.start, b.start) })
	for _, md := range e.moving {
		g := md.file
		if constrained(g) {
			e.findings = append(e.findings, g.finding("build-constrained", md.decl.Pos(), fmt.Sprintf("%s is declared in a file with a build constraint", declName(g, md.decl.Pos()))))
		}
		for _, spec := range g.f.Imports {
			switch {
			case spec.Path.Value == `"C"`:
				e.findings = append(e.findings, g.finding("cgo", md.decl.Pos(), fmt.Sprintf("%s is declared in a cgo file", declName(g, md.decl.Pos()))))
			case spec.Name != nil && spec.Name.Name == ".":
				e.findings = append(e.findings, g.finding("dot-import", spec.Pos(), fmt.Sprintf("the file of %s imports %s with no name", declName(g, md.decl.Pos()), spec.Path.Value)))
			}
		}
	}
}

// findGeneral handles one type, const or var declaration of a production file.
func (e *extraction) findGeneral(g *goFile, d *ast.GenDecl, local string) {
	if d.Tok == token.IMPORT {
		return
	}
	var all, named []*ast.Ident
	forwarders := true
	for _, spec := range d.Specs {
		switch s := spec.(type) {
		case *ast.TypeSpec:
			all = append(all, s.Name)
			forwarders = forwarders && isForwardType(s, local)
		case *ast.ValueSpec:
			for _, id := range s.Names {
				if d.Tok != token.CONST || id.Name != "_" {
					all = append(all, id)
				}
			}
			forwarders = forwarders && d.Tok == token.CONST && isForwardConst(s, local)
		}
	}
	for _, id := range all {
		if _, ok := e.x.kinds[id.Name]; ok {
			named = append(named, id)
		}
	}
	if len(named) == 0 || forwarders {
		return
	}
	bad := false
	for _, id := range named {
		if want, is := e.x.kinds[id.Name], d.Tok; want != is {
			reason := ""
			if d.Tok == token.VAR {
				reason = ", and a var never moves: an alias cannot keep its identity"
			}
			e.findings = append(e.findings, g.finding("declaration-kind", id.Pos(), fmt.Sprintf("%s is a %s, and map %s moves it as a %s%s", id.Name, is, e.x.ID, want, reason)))
			bad = true
		}
	}
	if len(named) < len(all) {
		var left []string
		for _, id := range all {
			if _, ok := e.x.kinds[id.Name]; !ok {
				left = append(left, id.Name)
			}
		}
		block := fmt.Sprintf("a grouped %s (...) block", d.Tok)
		if !d.Lparen.IsValid() {
			block = "one " + d.Tok.String() + " declaration"
		}
		for _, id := range named {
			e.findings = append(e.findings, g.finding("grouped-declaration", id.Pos(), fmt.Sprintf("%s is declared in %s with %s, which map %s does not move", id.Name, block, strings.Join(left, ", "), e.x.ID)))
		}
		bad = true
	}
	if bad {
		return
	}
	e.moving = append(e.moving, e.span(g, d))
	if d.Tok == token.TYPE {
		for _, id := range all {
			e.types[id.Name] = true
		}
	}
}

// span is d with its doc comment and a comment that ends its last line.
func (e *extraction) span(g *goFile, d ast.Decl) *movedDecl {
	start, end := d.Pos(), d.End()
	var doc *ast.CommentGroup
	switch d := d.(type) {
	case *ast.FuncDecl:
		doc = d.Doc
	case *ast.GenDecl:
		doc = d.Doc
	}
	if doc != nil {
		start = doc.Pos()
	}
	line := g.tf.Line(end)
	for _, c := range g.f.Comments {
		if c.Pos() >= end {
			if g.tf.Line(c.Pos()) == line {
				end = c.End()
			}
			break
		}
	}
	return &movedDecl{file: g, decl: d, start: start, end: end}
}

// importedAs is the name f refers to the import of p by, its own or else the package's, name;
// or "" where f does not import p by a name it can use.
func importedAs(f *ast.File, p, name string) string {
	for _, spec := range f.Imports {
		if imported, err := strconv.Unquote(spec.Path.Value); err != nil || imported != p {
			continue
		}
		if spec.Name == nil {
			return name
		}
		if spec.Name.Name != "_" && spec.Name.Name != "." {
			return spec.Name.Name
		}
	}
	return ""
}

// qualified reports whether x is local.name.
func qualified(x ast.Expr, local, name string) bool {
	sel, ok := x.(*ast.SelectorExpr)
	if !ok || local == "" {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == local && sel.Sel.Name == name
}

// generic is x without its type arguments.
func generic(x ast.Expr) ast.Expr {
	switch ix := x.(type) {
	case *ast.IndexExpr:
		return ix.X
	case *ast.IndexListExpr:
		return ix.X
	}
	return x
}

// isForwardType, isForwardConst and isForwardFunc report whether a declaration is the forwarder
// a move leaves at the source package for the same name in the destination, which local names.
func isForwardType(s *ast.TypeSpec, local string) bool {
	return s.Assign.IsValid() && qualified(generic(s.Type), local, s.Name.Name)
}

func isForwardConst(s *ast.ValueSpec, local string) bool {
	return len(s.Names) == 1 && len(s.Values) == 1 && qualified(s.Values[0], local, s.Names[0].Name)
}

func isForwardFunc(d *ast.FuncDecl, local string) bool {
	if d.Body == nil || len(d.Body.List) != 1 {
		return false
	}
	var call *ast.CallExpr
	switch st := d.Body.List[0].(type) {
	case *ast.ReturnStmt:
		if len(st.Results) == 1 {
			call, _ = st.Results[0].(*ast.CallExpr)
		}
	case *ast.ExprStmt:
		call, _ = st.X.(*ast.CallExpr)
	}
	return call != nil && qualified(generic(call.Fun), local, d.Name.Name)
}

// receiverBase is the name of the type a method's receiver is, without a pointer or type
// parameters.
func receiverBase(recv *ast.FieldList) string {
	if recv == nil || len(recv.List) == 0 {
		return ""
	}
	x := recv.List[0].Type
	if star, ok := x.(*ast.StarExpr); ok {
		x = star.X
	}
	if id, ok := generic(x).(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

// declName names the top-level declaration of g that holds p as an author reads it: a func or
// type by its name, a method as <Type>.<Method>, a const or var by the name of its spec.
func declName(g *goFile, p token.Pos) string {
	for _, d := range g.f.Decls {
		if p < d.Pos() || p >= d.End() {
			continue
		}
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Recv != nil {
				return receiverBase(d.Recv) + "." + d.Name.Name
			}
			return d.Name.Name
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				if p >= spec.Pos() && p < spec.End() || spec == d.Specs[len(d.Specs)-1] {
					switch s := spec.(type) {
					case *ast.TypeSpec:
						return s.Name.Name
					case *ast.ValueSpec:
						return s.Names[0].Name
					}
				}
			}
		}
	}
	return path.Base(g.path)
}

// knownOS and knownArch are go/build's lists (syslist.go): a file named with one as its last
// _-separated element, or a GOOS_GOARCH pair, builds only there.
var (
	knownOS   = strings.Fields("aix android darwin dragonfly freebsd hurd illumos ios js linux nacl netbsd openbsd plan9 solaris wasip1 windows zos")
	knownArch = strings.Fields("386 amd64 amd64p32 arm armbe arm64 arm64be loong64 mips mipsle mips64 mips64le mips64p32 mips64p32le ppc ppc64 ppc64le riscv riscv64 s390 s390x sparc sparc64 wasm")
)

// constrained reports whether g builds only under a constraint: a //go:build or // +build line
// above its package clause, or a GOOS or GOARCH suffix in its name, as go/build reads them (the
// name up to its first dot).
func constrained(g *goFile) bool {
	if buildConstrained(g.f) {
		return true
	}
	name, _, _ := strings.Cut(path.Base(g.path), ".")
	name = strings.TrimSuffix(name, "_test")
	i := strings.Index(name, "_")
	if i < 0 {
		return false
	}
	parts := strings.Split(name[i:], "_")
	n := len(parts)
	if n >= 2 && slices.Contains(knownOS, parts[n-2]) && slices.Contains(knownArch, parts[n-1]) {
		return true
	}
	return slices.Contains(knownOS, parts[n-1]) || slices.Contains(knownArch, parts[n-1])
}

// buildConstrained reports whether a //go:build or // +build line stands above f's package
// clause.
func buildConstrained(f *ast.File) bool {
	for _, c := range f.Comments {
		if c.Pos() >= f.Package {
			break
		}
		for _, line := range c.List {
			if constraint.IsGoBuild(line.Text) || constraint.IsPlusBuild(line.Text) {
				return true
			}
		}
	}
	return false
}

var majorVersion = regexp.MustCompile(`^v[0-9]+$`)

// guessName is the package name an import path's last element gives, by Go's convention, and
// whether the convention settles it: a standard library path, or one whose last element (a
// major version element aside) is a Go name, is settled; gopkg.in's .vN, a go- prefix and a -go
// suffix are guesses.
func guessName(p string) (string, bool) {
	elems := strings.Split(p, "/")
	last := elems[len(elems)-1]
	if len(elems) > 1 && majorVersion.MatchString(last) {
		last = elems[len(elems)-2]
	}
	if token.IsIdentifier(last) {
		return last, true
	}
	if i := strings.LastIndex(last, ".v"); i > 0 && majorVersion.MatchString(last[i+1:]) {
		last = last[:i]
	}
	last = strings.TrimSuffix(strings.TrimPrefix(last, "go-"), "-go")
	last = strings.ReplaceAll(last, "-", "")
	if !token.IsIdentifier(last) {
		return "", false
	}
	return last, false
}

func (e *extraction) analyze(ctx context.Context) error {
	for _, md := range e.moving {
		e.spans = append(e.spans, [2]token.Pos{md.start, md.end})
	}
	for _, g := range e.tests {
		e.spans = append(e.spans, [2]token.Pos{token.Pos(g.tf.Base()), token.Pos(g.tf.Base() + g.tf.Size() + 1)})
	}
	slices.SortFunc(e.spans, func(a, b [2]token.Pos) int { return cmp.Compare(a[0], b[0]) })
	merged := e.spans[:0]
	for _, s := range e.spans {
		if n := len(merged); n > 0 && s[0] <= merged[n-1][1] {
			merged[n-1][1] = max(merged[n-1][1], s[1])
			continue
		}
		merged = append(merged, s)
	}
	e.spans = merged
	if err := e.readPackageNames(ctx); err != nil {
		return err
	}
	syntax := make([]*ast.File, len(e.pkgFiles))
	for i, g := range e.pkgFiles {
		syntax[i] = g.f
	}
	var external *types.Package
	var externalUses map[*ast.Ident]types.Object
	pass := func(standard types.Importer) {
		conf := e.typeConfig(ctx, standard)
		e.info = &types.Info{
			Defs:  map[*ast.Ident]types.Object{},
			Uses:  map[*ast.Ident]types.Object{},
			Types: map[ast.Expr]types.TypeAndValue{},
		}
		e.pkg, _ = conf.Check(e.x.SourcePackage, e.fset, syntax, e.info)
		external, externalUses = e.externalTypeUses(conf)
	}
	pass(nil)
	if len(e.unresolvedMovedMembers(externalUses)) != 0 {
		pass(e.standardTypes(ctx))
		for _, sel := range e.unresolvedMovedMembers(externalUses) {
			g := e.files[e.fset.File(sel.Pos())]
			e.findings = append(e.findings, g.finding("unresolved-member", sel.Sel.Pos(),
				fmt.Sprintf("cannot resolve %s in %s, and the move removes access to a member with that name", sel.Sel.Name, declName(g, sel.Pos()))))
		}
	}

	e.fwd, e.fwdIDs = map[types.Object]bool{}, map[string]bool{}
	for _, md := range e.moving {
		for _, id := range declared(md.decl) {
			if obj := e.info.Defs[id]; obj != nil && obj.Exported() {
				e.fwd[obj] = true
				e.fwdIDs[obj.Name()] = true
			}
		}
	}
	e.refs, e.inner, e.local = map[*goFile][]*ast.Ident{}, map[*goFile]map[string]bool{}, map[*goFile]map[string]string{}
	for id, obj := range e.info.Uses {
		e.checkUse(id, obj)
		if !e.x.Aliases && e.fwd[obj] && !e.moved(id.Pos()) {
			g := e.files[e.fset.File(id.Pos())]
			e.refs[g] = append(e.refs[g], id)
		}
	}
	if e.x.Aliases {
		e.checkSignatures()
	} else {
		for id, obj := range e.info.Defs {
			if obj != nil && obj.Parent() != nil && obj.Parent() != e.pkg.Scope() {
				e.declareInner(e.files[e.fset.File(id.Pos())], id.Name)
			}
		}
	}
	e.checkUnkeyedLiterals()
	e.checkMethods()
	e.checkExternalTestUses(external, externalUses)
	if len(e.findings) > 0 {
		return e.x.refuse(e.findings)
	}
	return nil
}

func (e *extraction) standardTypes(ctx context.Context) types.Importer {
	exports := e.standardExports(ctx)
	return importer.ForCompiler(token.NewFileSet(), "gc", func(p string) (io.ReadCloser, error) {
		if file := exports[p]; file != "" {
			return os.Open(file)
		}
		return nil, fmt.Errorf("no standard-library export for %s", p)
	})
}

// Use the installed Go tool, not the build path of this executable. A binary
// built with -trimpath or copied from another machine may have no usable GOROOT.
func (e *extraction) standardExports(ctx context.Context) map[string]string {
	env := append(os.Environ(), "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off", "GOWORK=off",
		"GOENV=off", "GOFLAGS=", "GO111MODULE=off", "CGO_ENABLED=0")
	rootCmd := exec.CommandContext(ctx, "go", "env", "GOROOT")
	rootCmd.Env = env
	rawRoot, _ := rootCmd.Output()
	root := strings.TrimSpace(string(rawRoot))
	if !filepath.IsAbs(root) {
		return nil
	}
	var pkgs []string
	for p := range e.names {
		if p == "." || !fs.ValidPath(p) {
			continue
		}
		if dir, err := os.Stat(filepath.Join(root, "src", filepath.FromSlash(p))); err == nil && dir.IsDir() {
			pkgs = append(pkgs, p)
		}
	}
	if len(pkgs) == 0 {
		return nil
	}
	slices.Sort(pkgs)
	cmd := exec.CommandContext(ctx, "go", append([]string{"list", "-e", "-export", "-json", "--"}, pkgs...)...)
	cmd.Dir, cmd.Env = root, env
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	exports := map[string]string{}
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var pkg struct {
			ImportPath, Export string
			Standard           bool
		}
		if err := dec.Decode(&pkg); err != nil {
			break
		}
		if pkg.Standard && filepath.IsAbs(pkg.Export) {
			exports[pkg.ImportPath] = pkg.Export
		}
	}
	return exports
}

func (e *extraction) typeConfig(ctx context.Context, standard types.Importer) types.Config {
	imported := map[string]*types.Package{}
	conf := types.Config{Error: func(error) {}, FakeImportC: true}
	conf.Importer = importerFunc(func(p string) (*types.Package, error) {
		if pkg, ok := imported[p]; ok {
			return pkg, nil
		}
		if standard != nil {
			if pkg, err := standard.Import(p); err == nil {
				imported[p] = pkg
				return pkg, nil
			}
		}
		name := e.names[p].name
		if name == "" {
			name = path.Base(p)
		}
		pkg := types.NewPackage(p, name)
		pkg.MarkComplete()
		imported[p] = pkg
		if standard != nil {
			if files := e.localImports[p]; len(files) != 0 {
				if typed := e.checkLocalImport(ctx, p, files, conf); typed != nil {
					imported[p] = typed
					return typed, nil
				}
			}
		}
		return pkg, nil
	})
	return conf
}

func (e *extraction) checkLocalImport(ctx context.Context, pkg string, entries []*gitx.Entry, conf types.Config) *types.Package {
	oids := make([]string, len(entries))
	for i, en := range entries {
		oids[i] = en.OID
	}
	blobs, err := e.r.Blobs(ctx, oids)
	if err != nil {
		return nil
	}
	fset := token.NewFileSet()
	files := make([]*ast.File, 0, len(entries))
	for _, en := range entries {
		f, err := parser.ParseFile(fset, en.Path, blobs[en.OID], parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return nil
		}
		if f.Name.Name == e.names[pkg].name && !constrained(&goFile{path: en.Path, f: f}) {
			files = append(files, f)
		}
	}
	if len(files) == 0 {
		return nil
	}
	conf.IgnoreFuncBodies = true
	typed, err := conf.Check(pkg, fset, files, nil)
	if err != nil {
		return nil
	}
	return typed
}

func (e *extraction) unresolvedMovedMembers(externalUses map[*ast.Ident]types.Object) []*ast.SelectorExpr {
	names, externalHooks := map[string]bool{}, map[string]bool{}
	movesExternal := slices.ContainsFunc(e.external, func(g *goFile) bool { return e.moved(g.f.Package) })
	for _, obj := range e.info.Defs {
		if obj == nil || obj.Parent() == e.pkg.Scope() {
			continue
		}
		switch member := obj.(type) {
		case *types.Func:
			file := e.files[e.fset.File(obj.Pos())]
			testOnly := file != nil && file.test()
			if movesExternal && testOnly && obj.Exported() {
				externalHooks[obj.Name()] = true
			}
			if !e.moved(obj.Pos()) || obj.Exported() && !testOnly {
				continue
			}
		case *types.Var:
			if !member.IsField() || obj.Exported() || !e.moved(obj.Pos()) {
				continue
			}
		default:
			continue
		}
		names[obj.Name()] = true
	}
	if len(names) == 0 && len(externalHooks) == 0 {
		return nil
	}
	var unresolved []*ast.SelectorExpr
	scan := func(files []*goFile, uses map[*ast.Ident]types.Object, movedUses map[string]bool) {
		for _, g := range files {
			ast.Inspect(g.f, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok || uses[sel.Sel] != nil {
					return true
				}
				candidates := names
				if e.moved(sel.Pos()) {
					candidates = movedUses
				}
				if candidates[sel.Sel.Name] {
					unresolved = append(unresolved, sel)
				}
				return true
			})
		}
	}
	scan(e.pkgFiles, e.info.Uses, nil)
	scan(e.external, externalUses, externalHooks)
	return unresolved
}

func (e *extraction) externalTypeUses(conf types.Config) (*types.Package, map[*ast.Ident]types.Object) {
	if len(e.external) == 0 {
		return nil, nil
	}
	syntax := make([]*ast.File, len(e.external))
	for i, g := range e.external {
		syntax[i] = g.f
	}
	imports := conf.Importer
	conf.Importer = importerFunc(func(p string) (*types.Package, error) {
		if p == e.x.SourcePackage {
			return e.pkg, nil
		}
		return imports.Import(p)
	})
	info := &types.Info{Uses: map[*ast.Ident]types.Object{}}
	external, _ := conf.Check(e.x.SourcePackage+"_test", e.fset, syntax, info)
	return external, info.Uses
}

// A source-package test helper is unavailable across the move unless it is a
// method that moves with its receiver and the external test also moves.
func (e *extraction) checkExternalTestUses(external *types.Package, uses map[*ast.Ident]types.Object) {
	for id, obj := range uses {
		useMoves, declMoves := e.moved(id.Pos()), e.moved(obj.Pos())
		switch obj.Pkg() {
		case e.pkg:
			if !useMoves && !declMoves {
				continue
			}
			if useMoves && declMoves && e.receiverMovesWithTest(obj) {
				continue
			}
		case external:
			if useMoves == declMoves {
				continue
			}
		default:
			continue
		}
		hook := e.files[e.fset.File(obj.Pos())]
		if hook == nil || !hook.test() {
			continue
		}
		g := e.files[e.fset.File(id.Pos())]
		e.findings = append(e.findings, g.finding("moved-test-dependency", id.Pos(),
			fmt.Sprintf("%s uses %s from %s, which will not resolve in that test after the move",
				declName(g, id.Pos()), id.Name, hook.path)))
	}
}

func (e *extraction) receiverMovesWithTest(obj types.Object) bool {
	f, ok := obj.(*types.Func)
	if !ok {
		return false
	}
	recv := f.Signature().Recv()
	if recv == nil {
		return false
	}
	named := namedOf(recv.Type())
	return named != nil && e.fwd[named.Origin().Obj()]
}

// namedOf is the named type t or the pointer t points to, through aliases, else nil.
func namedOf(t types.Type) *types.Named {
	t = types.Unalias(t)
	if ptr, ok := t.(*types.Pointer); ok {
		t = types.Unalias(ptr.Elem())
	}
	named, _ := t.(*types.Named)
	return named
}

// declareInner records name as declared in g below package scope, where the name g refers to the
// destination package by must not reach.
func (e *extraction) declareInner(g *goFile, name string) {
	if e.inner[g] == nil {
		e.inner[g] = map[string]bool{}
	}
	e.inner[g][name] = true
}

// checkSignatures handles, with aliases, the text a forwarder copies from a moved declaration:
// an exported func's signature and an exported type's type parameters. Each name they declare
// is one the name for the destination package must not take in their file, and each unexported
// moved name they use is refused: the forwarder copies it into the source package, which no
// longer has it.
func (e *extraction) checkSignatures() {
	type copied struct {
		owner string
		node  ast.Node
	}
	for _, md := range e.moving {
		var parts []copied
		switch d := md.decl.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil && d.Name.IsExported() {
				parts = append(parts, copied{d.Name.Name, d.Type})
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				if s, ok := spec.(*ast.TypeSpec); ok && s.Name.IsExported() && s.TypeParams != nil {
					parts = append(parts, copied{s.Name.Name, s.TypeParams})
				}
			}
		}
		g := md.file
		for _, part := range parts {
			ast.Inspect(part.node, func(n ast.Node) bool {
				id, ok := n.(*ast.Ident)
				if !ok {
					return true
				}
				if e.info.Defs[id] != nil {
					e.declareInner(g, id.Name)
				}
				if obj := e.info.Uses[id]; obj != nil && obj.Pkg() == e.pkg && obj.Parent() == e.pkg.Scope() && !obj.Exported() && e.moved(obj.Pos()) {
					e.findings = append(e.findings, g.finding("private-method", id.Pos(), fmt.Sprintf("%s's signature uses %s, which moves to %s unexported, so the forwarder left in %s cannot name it",
						part.owner, obj.Name(), e.x.DestPackage, e.x.SourcePackage)))
				}
				return true
			})
		}
	}
}

type importerFunc func(string) (*types.Package, error)

func (f importerFunc) Import(p string) (*types.Package, error) { return f(p) }

// declared lists the top-level names d declares: none for a method.
func declared(d ast.Decl) []*ast.Ident {
	switch d := d.(type) {
	case *ast.FuncDecl:
		if d.Recv == nil {
			return []*ast.Ident{d.Name}
		}
	case *ast.GenDecl:
		var ids []*ast.Ident
		for _, spec := range d.Specs {
			switch s := spec.(type) {
			case *ast.TypeSpec:
				ids = append(ids, s.Name)
			case *ast.ValueSpec:
				ids = append(ids, s.Names...)
			}
		}
		return ids
	}
	return nil
}

// moved reports whether p is in what moves.
func (e *extraction) moved(p token.Pos) bool {
	_, found := slices.BinarySearchFunc(e.spans, p, func(s [2]token.Pos, p token.Pos) int {
		switch {
		case s[1] <= p:
			return -1
		case s[0] > p:
			return 1
		}
		return 0
	})
	return found
}

// movedTest is the moved test file that holds p, or nil.
func (e *extraction) movedTest(p token.Pos) *goFile {
	for _, g := range e.tests {
		if g.contains(p) {
			return g
		}
	}
	return nil
}

// checkUse records the use of obj at id where the move breaks it.
func (e *extraction) checkUse(id *ast.Ident, obj types.Object) {
	g := e.files[e.fset.File(id.Pos())]
	if g == nil || obj == nil {
		return
	}
	inside := e.moved(id.Pos())
	if pn, ok := obj.(*types.PkgName); ok {
		if inside && pn.Imported().Path() == e.x.DestPackage {
			e.findings = append(e.findings, g.finding("destination-import", id.Pos(), fmt.Sprintf("%s uses %s, the package it moves into", declName(g, id.Pos()), e.x.DestPackage)))
		}
		return
	}
	if obj.Pkg() != e.pkg {
		return
	}
	top := obj.Parent() == e.pkg.Scope()
	declaredMoved := e.moved(obj.Pos())
	switch {
	case inside && top && !declaredMoved:
		e.findings = append(e.findings, g.finding("unmoved-dependency", id.Pos(), fmt.Sprintf("%s uses %s, which map %s leaves in %s", declName(g, id.Pos()), obj.Name(), e.x.ID, e.x.SourcePackage)))
	case inside || !declaredMoved || e.fwd[obj]:
	case e.movedTest(obj.Pos()) != nil:
		e.findings = append(e.findings, g.finding("moved-test-dependency", id.Pos(), fmt.Sprintf("%s uses %s, which moves with %s to %s", declName(g, id.Pos()), obj.Name(), e.movedTest(obj.Pos()).path, e.x.DestPackage)))
	case top:
		e.findings = append(e.findings, g.finding("private-method", id.Pos(), fmt.Sprintf("%s uses %s, which moves to %s unexported", declName(g, id.Pos()), obj.Name(), e.x.DestPackage)))
	case obj.Exported():
	default:
		owner := e.files[e.fset.File(obj.Pos())]
		switch o := obj.(type) {
		case *types.Func:
			e.findings = append(e.findings, g.finding("private-method", id.Pos(), fmt.Sprintf("%s calls %s, an unexported method of moved type %s", declName(g, id.Pos()), o.Name(), receiverName(o))))
		case *types.Var:
			if o.IsField() && owner != nil {
				e.findings = append(e.findings, g.finding("private-method", id.Pos(), fmt.Sprintf("%s uses %s, an unexported field of moved type %s", declName(g, id.Pos()), o.Name(), declName(owner, o.Pos()))))
			}
		}
	}
}

// receiverName is the name of the type a method is declared on.
func receiverName(f *types.Func) string {
	sig, ok := f.Type().(*types.Signature)
	if !ok || sig.Recv() == nil {
		return "?"
	}
	t := sig.Recv().Type()
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	if n, ok := t.(*types.Named); ok {
		return n.Obj().Name()
	}
	return t.String()
}

// An unkeyed literal can no longer set private fields of a moved type.
// Even when every field is exported, go vet rejects the cross-package literal.
func (e *extraction) checkUnkeyedLiterals() {
	for expr, tv := range e.info.Types {
		lit, ok := expr.(*ast.CompositeLit)
		if !ok || len(lit.Elts) == 0 || e.moved(lit.Pos()) {
			continue
		}
		if _, keyed := lit.Elts[0].(*ast.KeyValueExpr); keyed {
			continue
		}
		named := namedOf(tv.Type)
		if named == nil || named.Obj().Pkg() != e.pkg || !e.moved(named.Obj().Pos()) {
			continue
		}
		if _, ok := named.Underlying().(*types.Struct); !ok {
			continue
		}
		g := e.files[e.fset.File(lit.Pos())]
		e.findings = append(e.findings, g.finding("unkeyed-literal", lit.Pos(),
			fmt.Sprintf("%s constructs moved struct %s without field names", declName(g, lit.Pos()), named.Obj().Name())))
	}
}

// checkMethods records a method a test file that stays declares on a moved type, and an interface
// of the old package whose unexported method a moved type's method satisfies only in place.
func (e *extraction) checkMethods() {
	unexported := map[string]string{}
	for _, md := range e.moving {
		if d, ok := md.decl.(*ast.FuncDecl); ok && d.Recv != nil && !d.Name.IsExported() {
			unexported[d.Name.Name] = receiverBase(d.Recv)
		}
	}
	for _, g := range e.pkgFiles {
		if e.movedTest(g.f.Package) != nil {
			continue
		}
		for _, d := range g.f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && g.test() && fd.Recv != nil && e.types[receiverBase(fd.Recv)] {
				e.findings = append(e.findings, g.finding("test-method", fd.Pos(), fmt.Sprintf("method %s on moved type %s", fd.Name.Name, receiverBase(fd.Recv))))
			}
		}
		if len(unexported) == 0 {
			continue
		}
		ast.Inspect(g.f, func(n ast.Node) bool {
			it, ok := n.(*ast.InterfaceType)
			if !ok || e.moved(it.Pos()) {
				return true
			}
			for _, field := range it.Methods.List {
				for _, name := range field.Names {
					if t, ok := unexported[name.Name]; ok {
						e.findings = append(e.findings, g.finding("private-method", name.Pos(), fmt.Sprintf("%s declares interface method %s, which moved type %s satisfies only while it stays in %s", declName(g, name.Pos()), name.Name, t, e.x.SourcePackage)))
					}
				}
			}
			return true
		})
	}
}

// readPackageNames learns the package name of each path the source package imports: for a
// package of a module the tree holds, the clause of the first regular non-test Go file of its
// directory that holds no build constraint, which go build reads whatever the tags (a
// //go:build ignore generator in package main is not the package); else, or where every file is
// constrained, the name Go's convention gives the path.
func (e *extraction) readPackageNames(ctx context.Context) error {
	e.names = map[string]pkgName{}
	var paths []string
	for _, files := range [][]*goFile{e.pkgFiles, e.external} {
		for _, g := range files {
			for _, spec := range g.f.Imports {
				p, err := strconv.Unquote(spec.Path.Value)
				if _, seen := e.names[p]; err != nil || seen {
					continue
				}
				name, sure := guessName(p)
				e.names[p] = pkgName{name, sure}
				paths = append(paths, p)
			}
		}
	}
	var mods []string
	for _, en := range e.entries {
		if path.Base(en.Path) == "go.mod" {
			mods = append(mods, en.OID)
		}
	}
	blobs, err := e.r.Blobs(ctx, mods)
	if err != nil {
		return err
	}
	modules := map[string]string{}
	goFiles := map[string][]*gitx.Entry{}
	for i := range e.entries {
		en := &e.entries[i]
		switch {
		case path.Base(en.Path) == "go.mod":
			if mod := modulePath(blobs[en.OID]); mod != "" {
				modules[mod] = path.Dir(en.Path)
			}
		case en.Type == "blob" && en.Mode != "120000" && strings.HasSuffix(en.Path, ".go") && !strings.HasSuffix(en.Path, "_test.go"):
			goFiles[path.Dir(en.Path)] = append(goFiles[path.Dir(en.Path)], en)
		}
	}
	pending := map[string][]*gitx.Entry{}
	for _, p := range paths {
		best := ""
		for mod := range modules {
			if (p == mod || strings.HasPrefix(p, mod+"/")) && len(mod) > len(best) {
				best = mod
			}
		}
		if best != "" {
			if files := goFiles[path.Join(modules[best], strings.TrimPrefix(p, best))]; len(files) > 0 {
				pending[p] = files
			}
		}
	}
	e.localImports = maps.Clone(pending)
	const batch = 8 // files read at once per directory: almost always the first holds no constraint
	for len(pending) > 0 {
		var oids []string
		for _, files := range pending {
			for _, en := range files[:min(batch, len(files))] {
				oids = append(oids, en.OID)
			}
		}
		clauses, err := e.r.Blobs(ctx, oids)
		if err != nil {
			return err
		}
		for p, files := range pending {
			read := files[:min(batch, len(files))]
			pending[p] = files[len(read):]
			for _, en := range read {
				if f, err := parser.ParseFile(token.NewFileSet(), "", clauses[en.OID], parser.PackageClauseOnly|parser.ParseComments); err == nil && !buildConstrained(f) {
					e.names[p] = pkgName{f.Name.Name, true}
					delete(pending, p)
					break
				}
			}
			if len(pending[p]) == 0 {
				delete(pending, p)
			}
		}
	}
	return nil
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
	for _, p := range slices.Sorted(maps.Keys(out)) {
		oid, err := e.r.HashBlob(ctx, out[p])
		if err != nil {
			return nil, err
		}
		mode := "100644"
		if en, ok := e.byPath[p]; ok {
			if en.OID == oid {
				continue
			}
			mode = en.Mode
		}
		edits = append(edits, gitx.Edit{Path: p, Mode: mode, OID: oid})
	}
	return edits, nil
}

// destPackageName is the destination package's name, and whether the move makes the package: the
// name its production files already declare, else the one dest_package's last element gives.
func (e *extraction) destPackageName() (string, bool, error) {
	for _, g := range e.others {
		if !g.test() {
			return g.f.Name.Name, false, nil
		}
	}
	name, _ := guessName(e.x.DestPackage)
	if name == "" {
		return "", false, e.x.invalid([]string{fmt.Sprintf("dest_package %s gives the new package no Go name", e.x.DestPackage)})
	}
	return name, true, nil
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
	for _, p := range slices.Sorted(maps.Keys(names)) {
		if names[p] == "" {
			e.findings = append(e.findings, finding{kind: "unknown-import", where: g.path, text: fmt.Sprintf("imports %s, whose package name legion-carry cannot tell, and the move edits the file", p), path: g.path})
		}
	}
	addSpec := ""
	if uses && !imported {
		addSpec = e.destSpec(local)
	}
	content, emptied, err := fixImports(g.path, spliced(g.src, splices), func(p string) string { return names[p] }, addSpec, e.x.DestPackage)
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

// fixImports removes from src each import that nameOf names and src no longer uses, adds addSpec
// (none for "") as an import of addPath, and formats the file. It also reports whether the file
// declares nothing but imports.
func fixImports(name string, src []byte, nameOf func(path string) string, addSpec, addPath string) ([]byte, bool, error) {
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
			if local != "" && local != "_" && local != "." && p != "C" && !used[local] {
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
	content, _, err := fixImports(p, spliced(src, splices), func(q string) string {
		if q == e.x.SourcePackage {
			return srcLocal
		}
		return ""
	}, addSpec, e.x.DestPackage)
	return content, err
}

// checkDestination refuses a destination the tree already holds with other content than the
// move writes there, a destination package that already declares a name the move brings, and
// one that imports the source package.
func (e *extraction) checkDestination(out map[string][]byte) {
	destName := e.destName
	for p, old := range e.existing {
		if content, writes := out[p]; writes && !bytes.Equal(content, old) {
			e.findings = append(e.findings, finding{kind: "occupied-destination", where: p, text: fmt.Sprintf("the tree already holds %s, and map %s writes the moved declarations there", p, e.x.ID), path: p})
		}
	}
	brought := map[string]map[string]bool{destName: {}, destName + "_test": {}}
	for _, md := range e.moving {
		for _, id := range declared(md.decl) {
			brought[destName][id.Name] = true
		}
	}
	for _, g := range e.tests {
		clause := destName
		if strings.HasSuffix(g.f.Name.Name, "_test") {
			clause += "_test"
		}
		for _, d := range g.f.Decls {
			for _, id := range declared(d) {
				brought[clause][id.Name] = true
			}
		}
	}
	for _, g := range e.others {
		for _, d := range g.f.Decls {
			for _, id := range declared(d) {
				if brought[g.f.Name.Name][id.Name] && id.Name != "_" && id.Name != "init" {
					e.findings = append(e.findings, g.finding("occupied-destination", id.Pos(), fmt.Sprintf("%s already declares %s, which map %s moves into %s", g.path, id.Name, e.x.ID, e.x.DestPackage)))
				}
			}
		}
		for _, spec := range g.f.Imports {
			if p, err := strconv.Unquote(spec.Path.Value); err == nil && p == e.x.SourcePackage {
				e.findings = append(e.findings, g.finding("import-cycle", spec.Pos(), fmt.Sprintf("%s imports %s", g.path, e.x.SourcePackage)))
			}
		}
	}
}
