package transform

import (
	"cmp"
	"context"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/scanner"
	"go/token"
	"go/types"
	"path"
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
	"import-conflict", "private-method", "unresolved-member", "unresolved-reference", "unkeyed-literal",
	"moved-test-dependency", "test-method",
}

// next is the author's next step for a kind of finding.
func (x *declMap) next(ctx context.Context, kind string) string {
	switch kind {
	case "unparsable":
		return "fix the Go syntax of each file above in your branch, commit, and " + refuse.Retry(ctx)
	case "declaration-kind":
		return fmt.Sprintf("declare each name above as the kind map %s moves it as, or rename it, in your branch; or merge the target by hand (`git merge`) and move it yourself", x.ID)
	case "grouped-declaration":
		return "merge the target by hand (`git merge`) and move the listed declarations without changing the declarations that stay"
	case "build-constrained":
		return fmt.Sprintf("move each declaration above into a file with no build constraint in your branch, then commit and %s: map %s moves it into %s, which has none", refuse.Retry(ctx), x.ID, x.destFile)
	case "cgo":
		return fmt.Sprintf("move each declaration above out of its cgo file in your branch, then commit and %s: %s does not import \"C\"", refuse.Retry(ctx), x.destFile)
	case "dot-import":
		return "give each import above a name in your branch instead of `.`, then commit and " + refuse.Retry(ctx)
	case "occupied-destination":
		return fmt.Sprintf("move or rename what your branch holds at each place above, then commit and %s: map %s puts the moved declarations in %s", refuse.Retry(ctx), x.ID, x.destFile)
	case "import-cycle":
		return fmt.Sprintf("remove or redirect each dependency above that reaches %s after the move, then commit and %s", x.DestPackage, refuse.Retry(ctx))
	case "unmoved-dependency":
		return fmt.Sprintf("drop each use above from your branch, or merge the target by hand (`git merge`) and declare what it uses in %s beside the declaration that uses it: map %s moves only the declarations it names, and %s cannot import %s",
			x.DestPackage, x.ID, x.DestPackage, x.SourcePackage)
	case "destination-import":
		return fmt.Sprintf("drop each use above of %s from the declarations map %s moves into it, in your branch, then commit and %s", x.DestPackage, x.ID, refuse.Retry(ctx))
	case "unknown-import":
		return "give each import above an explicit name in your branch (`<name> \"<path>\"`), then commit and " + refuse.Retry(ctx) + ": legion-carry reads no package outside the repository to learn its name"
	case "import-conflict":
		return fmt.Sprintf("use one name for each import path, and one path for each name, across the files the moved declarations come from, in your branch: %s imports them together", x.destFile)
	case "private-method":
		return fmt.Sprintf("export each method, field or declaration above in your branch, or drop its use from %s, then commit and %s: after the move it is unexported in %s, out of %s's reach",
			x.SourcePackage, refuse.Retry(ctx), x.DestPackage, x.SourcePackage)
	case "unresolved-member":
		return "give each receiver above an explicit Go type, then commit and " + refuse.Retry(ctx) + ", or merge the target by hand (`git merge`)"
	case "unresolved-reference":
		return fmt.Sprintf("merge the target by hand (`git merge`), and qualify each name above with %s where it refers to the declaration map %s moves, or move the code that holds it: legion-carry rewrites only a reference it can resolve",
			x.DestPackage, x.ID)
	case "unkeyed-literal":
		return "name each field in the struct literals above, then commit and " + refuse.Retry(ctx)
	case "moved-test-dependency":
		return fmt.Sprintf("remove each dependency above from the tests that stay in %s, or merge the target by hand (`git merge`)", x.srcDir)
	case "test-method":
		return fmt.Sprintf("convert each method above to a helper function (`func <Method>(a <Type>)`) in your branch, then commit and %s: after the move the type is an alias of %s's, and Go defines no method on it in %s",
			refuse.Retry(ctx), x.DestPackage, x.SourcePackage)
	}
	return "merge the target by hand (`git merge`)"
}

// refuse is the one refusal of findings: named by the first kind of findingKinds among them, its
// subject the first finding's place, every finding listed on a line of its own.
func (x *declMap) refuse(ctx context.Context, findings []finding) error {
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
		nexts[i] = x.next(ctx, k)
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

	localImports        map[string][]*gitx.Entry
	imports             map[string][]string
	standardUnavailable bool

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

// extractTree moves the declarations a go_decl_extract map names, and the production methods on
// its types, from the source package into the destination file, with the map's test files;
// leaves //go:fix inline forwarders at the source package where the map asks, and otherwise
// rewrites every reference; and leaves every other file byte for byte. It parses the tree,
// discovers the moved declarations, analyzes the move, and generates its edits in that order.
// Each stage refuses every offending line it finds before the next stage begins. A tree whose
// source package holds none of the names, or holds only the forwarders a move left, is the move
// already made, or a tree from before the names existed, and is returned as it is.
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
	where := p
	if list, ok := err.(scanner.ErrorList); ok && len(list) > 0 && list[0].Pos.Line > 0 {
		where = fmt.Sprintf("%s:%d", p, list[0].Pos.Line)
	}
	return finding{kind: "unparsable", where: where, text: err.Error(), path: p}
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
		return false, e.x.refuse(ctx, e.findings)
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
		return false, e.x.refuse(ctx, e.findings)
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

// guessName is the package name an import path's last element gives, by Go's convention. Only a
// standard-library path is settled by that convention: a module may choose any package name.
// gopkg.in's .vN, a go- prefix and a -go suffix are guesses too.
func guessName(p string) (string, bool) {
	elems := strings.Split(p, "/")
	last := elems[len(elems)-1]
	if len(elems) > 1 && majorVersion.MatchString(last) {
		last = elems[len(elems)-2]
	}
	if token.IsIdentifier(last) {
		return last, isStd(p)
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
