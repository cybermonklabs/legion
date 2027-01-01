//go:build ignore

package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/build"
	"go/build/constraint"
	"go/format"
	"go/parser"
	"go/token"
	"io"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const command = "split"

func main() { run(split, "the shared file") }

const (
	outside = iota
	header
	inside
	closer
)

type piece struct {
	start int
	part  string
	kind  int
	block *ast.GenDecl
}

type sharedFile struct {
	path     string
	lines    []string
	fset     *token.FileSet
	file     *ast.File
	pkg, end int
	specs    []spec
	local    string
}

func (f *sharedFile) line(p token.Pos) int { return lineIndex(f.fset, p) }

type layout struct {
	decls  []ast.Decl
	partOf map[ast.Node]string
	pieces []piece
	opened []*ast.GenDecl
}

// The shared file still holds the places that its first split left. No joiner reads them any more, so
// this copy of tools/moves/gosplit/split.go takes them out and leaves none of its own.
var oldPlaces = regexp.MustCompile(`(?m)^//carry:part .*\n\n?`)

func split(src []byte, rows []row, shared, local string) ([]byte, []string) {
	f, problems := readShared(oldPlaces.ReplaceAll(src, nil), shared, local)
	if f == nil {
		return nil, problems
	}
	claimed, more := f.claim(rows)
	l := f.assign(claimed)
	u, loose := f.findImportUse(l)
	problems = slices.Concat(problems, more, f.runsAfterBlankLines(l), f.partLines(l), f.placeBoundCuts(l), f.specsBesideParen(l), loose, f.namedEmbeds(u))
	if len(problems) > 0 {
		return nil, problems
	}
	return f.write(l, u)
}

func readShared(src []byte, shared, local string) (*sharedFile, []string) {
	if i := bytes.IndexByte(src, 0); i >= 0 {
		return nil, []string{fmt.Sprintf("%s: a NUL byte at offset %d, which the protocol cannot carry", shared, i)}
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, shared, src, parser.ParseComments)
	if err != nil {
		return nil, []string{fmt.Sprintf("%s is no whole Go file: %v", shared, err)}
	}
	f := &sharedFile{path: shared, lines: splitLines(string(src)), fset: fset, file: file, specs: specsOf(fset, file, src), local: local}
	f.pkg, f.end = importLines(fset, file)

	var problems []string
	if formatted, err := format.Source(src); err != nil || !bytes.Equal(formatted, src) {
		problems = append(problems, fmt.Sprintf("%s:%d: the file is not as go/format writes it from this line on, so its parts would not join back into its bytes: run gofmt on it", shared, firstDifference(src, formatted)))
	}
	for _, g := range file.Comments {
		for _, c := range g.List {
			if c.Pos() < file.Package && constraint.IsPlusBuild(c.Text) {
				problems = append(problems, fmt.Sprintf("%s:%d: a // +build line, which no part would keep: write it as a //go:build line", shared, f.line(c.Pos())+1))
			}
		}
	}
	if !buildsEverywhere(path.Base(shared)) {
		problems = append(problems, fmt.Sprintf("%s: a file name only some systems build, which no part's name would keep", shared))
	}
	for _, s := range file.Imports {
		switch {
		case s.Path.Value == `"C"`:
			problems = append(problems, fmt.Sprintf("%s:%d: cgo, whose preamble no part would share", shared, f.line(s.Pos())+1))
		case s.Name != nil && s.Name.Name == ".":
			problems = append(problems, fmt.Sprintf("%s:%d: a dot import, of which no selector shows the names a run uses", shared, f.line(s.Pos())+1))
		}
	}
	if diff := importDifference(f.lines[f.pkg:f.end], f.pkg+1, importRegion(f.specs, local)); diff != "" {
		problems = append(problems, fmt.Sprintf("%s: the import declaration is not the canonical one (-local %q): %s", shared, local, diff))
	}
	return f, problems
}

func (f *sharedFile) claim(rows []row) (map[ast.Node]row, []string) {
	unitsOf := unitsByName(f.file)
	claimed := map[ast.Node]row{}
	var problems []string
	for i, r := range rows {
		if problem := partProblem(r.part, f.path); problem != "" {
			problems = append(problems, fmt.Sprintf("table line %d: part %s %s", r.line, r.part, problem))
		}
		if j := slices.IndexFunc(rows[:i], func(o row) bool { return o.start == r.start }); j >= 0 {
			problems = append(problems, fmt.Sprintf("table line %d: start %s again, first at table line %d", r.line, r.start, rows[j].line))
			continue
		}
		units := unitsOf[r.start]
		if len(units) > 1 {
			var at []string
			for _, u := range units {
				at = append(at, strconv.Itoa(f.line(u.node.Pos())+1))
			}
			problems = append(problems, fmt.Sprintf("table line %d: start %s names %d declarations, at lines %s", r.line, r.start, len(units), strings.Join(at, ", ")))
			continue
		}
		if len(units) == 0 {
			continue
		}
		if o, ok := claimed[units[0].node]; ok {
			problems = append(problems, fmt.Sprintf("table line %d: start %s names the declaration at line %d, which start %s of table line %d names", r.line, r.start, f.line(units[0].node.Pos())+1, o.start, o.line))
			continue
		}
		claimed[units[0].node] = r
	}
	return claimed, problems
}

func (f *sharedFile) assign(claimed map[ast.Node]row) *layout {
	var decls []ast.Decl
	partOf := map[ast.Node]string{}
	current := "-"
	for _, d := range f.file.Decls {
		if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.IMPORT {
			continue
		}
		decls = append(decls, d)
		nodes := []ast.Node{d}
		if isBlock(d) {
			nodes = nil
			for _, s := range d.(*ast.GenDecl).Specs {
				nodes = append(nodes, s)
			}
		}
		for _, n := range nodes {
			if r, ok := claimed[n]; ok {
				current = r.part
			}
			partOf[n] = current
		}
	}
	pieces, opened := f.cutPieces(decls, partOf)
	return &layout{decls: decls, partOf: partOf, pieces: pieces, opened: opened}
}

type partKind struct {
	part string
	tok  token.Token
}

func cutBetweenParts(g *ast.GenDecl, partOf map[ast.Node]string) bool {
	return slices.ContainsFunc(g.Specs, func(s ast.Spec) bool { return partOf[s] != partOf[g.Specs[0]] })
}

func (f *sharedFile) cutPieces(decls []ast.Decl, partOf map[ast.Node]string) ([]piece, []*ast.GenDecl) {
	hasInnerRun := map[partKind]bool{}
	for _, d := range decls {
		if g, ok := d.(*ast.GenDecl); ok && isBlock(g) && cutBetweenParts(g, partOf) {
			for _, s := range g.Specs {
				hasInnerRun[partKind{partOf[s], g.Tok}] = true
			}
		}
	}
	below := func(above, own int) int {
		for _, c := range f.file.Comments {
			if at := f.line(c.Pos()); at > above && at < own && isBlank(f.lines[at-1]) {
				return at
			}
		}
		return own
	}
	var pieces []piece
	var opened []*ast.GenDecl
	for _, d := range decls {
		if !isBlock(d) {
			pieces = append(pieces, piece{start: f.line(firstPos(d)), part: partOf[d]})
			continue
		}
		g := d.(*ast.GenDecl)
		first := partOf[g.Specs[0]]
		if !cutBetweenParts(g, partOf) && (g.Doc != nil || !hasInnerRun[partKind{first, g.Tok}]) {
			pieces = append(pieces, piece{start: f.line(firstPos(g)), part: first})
			continue
		}
		opened = append(opened, g)
		pieces = append(pieces, piece{start: f.line(firstPos(g)), part: "-", kind: header})
		start := f.belowParen(g)
		for k, s := range g.Specs {
			if k > 0 {
				start = below(f.line(g.Specs[k-1].End()), f.line(firstPos(s)))
			}
			pieces = append(pieces, piece{start: start, part: partOf[s], kind: inside, block: g})
		}
		pieces = append(pieces, piece{start: f.line(g.Rparen), part: "-", kind: closer})
	}
	return slices.CompactFunc(pieces, func(a, b piece) bool { return a.part == b.part }), opened
}

func (f *sharedFile) belowParen(g *ast.GenDecl) int {
	paren := f.line(g.Lparen)
	start := paren + 1
	for _, c := range f.file.Comments {
		if at := f.line(c.Pos()); at >= paren && at < start {
			start = f.line(c.End()) + 1
		}
	}
	return start
}

func (f *sharedFile) runsAfterBlankLines(l *layout) []string {
	var problems []string
	for i, pc := range l.pieces {
		if (pc.kind == outside || pc.kind == header) && (pc.part != "-" || i > 0 && l.pieces[i-1].part != "-") && pc.start > 0 && !isBlank(f.lines[pc.start-1]) {
			problems = append(problems, fmt.Sprintf("%s:%d: a run that follows line %d with no blank line between, so a //carry:part line, which gofmt moves as a directive, would touch a declaration: start the run at a declaration after a blank line", f.path, pc.start+1, pc.start))
		}
	}
	return problems
}

func (f *sharedFile) partLines(l *layout) []string {
	if !slices.ContainsFunc(l.pieces, func(pc piece) bool { return pc.part != "-" }) {
		return nil
	}
	var problems []string
	for i, line := range f.lines {
		if strings.HasPrefix(strings.TrimSpace(line), "//carry:part") {
			problems = append(problems, fmt.Sprintf("%s:%d: a //carry:part line, which the joiner would read as the place of a part", f.path, i+1))
		}
	}
	return problems
}

func (f *sharedFile) placeBoundCuts(l *layout) []string {
	var problems []string
	for _, g := range l.opened {
		if g.Tok == token.CONST && cutBetweenParts(g, l.partOf) && slices.ContainsFunc(g.Specs, placeBound) {
			problems = append(problems, fmt.Sprintf("%s:%d: a const block the table cuts between parts, where a value uses iota or a spec repeats the values above it: such a value depends on its place in the block", f.path, f.line(g.Pos())+1))
		}
	}
	return problems
}

func (f *sharedFile) specsBesideParen(l *layout) []string {
	var problems []string
	for _, g := range l.opened {
		if at := f.line(firstPos(g.Specs[0])); l.partOf[g.Specs[0]] != "-" && at < f.belowParen(g) {
			problems = append(problems, fmt.Sprintf("%s:%d: a declaration on the last line of the comment beside its block's parenthesis: put the declaration on a line of its own", f.path, at+1))
		}
	}
	return problems
}

type importUse struct {
	uses       map[string]map[int]bool
	used       map[int]bool
	directives []directive
}

type directive struct {
	line int
	part string
}

func (f *sharedFile) findImportUse(l *layout) (importUse, []string) {
	owner := make([]string, len(f.lines))
	for i := range owner {
		owner[i] = "-"
	}
	for i, pc := range l.pieces {
		e := len(f.lines)
		if i+1 < len(l.pieces) {
			e = l.pieces[i+1].start
		}
		for at := pc.start; at < e; at++ {
			owner[at] = pc.part
		}
	}
	byName := map[string][]int{}
	var embed []int
	for i, s := range f.specs {
		switch {
		case s.name != "_":
			byName[localName(s)] = append(byName[localName(s)], i)
		case s.path == "embed":
			embed = append(embed, i)
		}
	}
	u := importUse{uses: map[string]map[int]bool{}, used: map[int]bool{}}
	use := func(part string, imports []int) {
		for _, i := range imports {
			if u.uses[part] == nil {
				u.uses[part] = map[int]bool{}
			}
			u.uses[part][i], u.used[i] = true, true
		}
	}
	inspect := func(n ast.Node) {
		part := owner[f.line(n.Pos())]
		ast.Inspect(n, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if id, ok := sel.X.(*ast.Ident); ok && id.Obj == nil {
					use(part, byName[id.Name])
				}
			}
			return true
		})
	}
	for _, d := range l.decls {
		if g, ok := d.(*ast.GenDecl); ok && slices.Contains(l.opened, g) {
			for _, s := range g.Specs {
				inspect(s)
			}
			continue
		}
		inspect(d)
	}
	var problems []string
	for _, doc := range f.file.Comments {
		c := embedDirective(doc)
		if c == nil {
			continue
		}
		at := f.line(c.Pos())
		v := f.varBelow(c)
		if v == nil {
			problems = append(problems, fmt.Sprintf("%s:%d: a //go:embed directive with no variable right below it", f.path, at+1))
			continue
		}
		part := owner[f.line(v.Pos())]
		use(part, embed)
		if owner[at] != part {
			problems = append(problems, fmt.Sprintf("%s:%d: a //go:embed directive that the split would write to another file than its variable: put it on the line above the variable", f.path, at+1))
			continue
		}
		u.directives = append(u.directives, directive{line: at, part: part})
	}
	return u, problems
}

func (f *sharedFile) varBelow(c *ast.Comment) ast.Spec {
	for _, d := range f.file.Decls {
		if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.VAR {
			if i := slices.IndexFunc(g.Specs, func(s ast.Spec) bool { return s.Pos() > c.Pos() }); i >= 0 {
				return g.Specs[i]
			}
		}
		if d.End() > c.Pos() {
			return nil
		}
	}
	return nil
}

func (f *sharedFile) namedEmbeds(u importUse) []string {
	var named []int
	for i, s := range f.specs {
		if s.path == "embed" {
			if s.name == "_" {
				return nil
			}
			named = append(named, i)
		}
	}
	if len(named) == 0 {
		return nil
	}
	var problems []string
	for _, d := range u.directives {
		if slices.ContainsFunc(named, func(i int) bool { return u.uses[d.part][i] }) {
			continue
		}
		holder := "part " + d.part + " takes"
		if d.part == "-" {
			holder = "the skeleton keeps"
		}
		problems = append(problems, fmt.Sprintf("%s:%d: a //go:embed directive that %s, where the file imports embed by name, not blank: a file of the split that selects nothing from embed needs _ \"embed\", which would not join back into the file's own import line", f.path, d.line+1, holder))
	}
	return problems
}

func (f *sharedFile) importsOf(u importUse, part string) []spec {
	var out []spec
	for i, s := range f.specs {
		if u.uses[part][i] || part == "-" && !u.used[i] {
			out = append(out, s)
		}
	}
	return out
}

func (f *sharedFile) write(l *layout, u importUse) ([]byte, []string) {
	var skeleton strings.Builder
	skeleton.WriteString(strings.Join(f.lines[:f.pkg], ""))
	skeleton.WriteString(importRegion(f.importsOf(u, "-"), f.local))
	first := len(f.lines)
	if len(l.pieces) > 0 {
		first = l.pieces[0].start
	}
	skeleton.WriteString(strings.Join(f.lines[f.end:first], ""))
	var parts []string
	bodies := map[string][]string{}
	for i, pc := range l.pieces {
		e := len(f.lines)
		if i+1 < len(l.pieces) {
			e = l.pieces[i+1].start
		}
		if pc.part == "-" {
			skeleton.WriteString(strings.Join(f.lines[pc.start:e], ""))
			continue
		}
		content, _ := trimBlank(f.lines[pc.start:e])
		if pc.kind == inside {
			content = pc.block.Tok.String() + " (\n" + content + ")\n"
		}
		if bodies[pc.part] == nil {
			parts = append(parts, pc.part)
		}
		bodies[pc.part] = append(bodies[pc.part], content)
	}

	var out bytes.Buffer
	var problems []string
	emit := func(p, content string) {
		formatted, err := format.Source([]byte(content))
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: go/format does not format the file it would write at %s: %v", f.path, p, err))
			return
		}
		if before, after := withoutSpaces([]byte(content)), withoutSpaces(formatted); !bytes.Equal(before, after) {
			problems = append(problems, fmt.Sprintf("%s: go/format adds or drops a blank line at line %d of the file it would write at %s, so the parts would not join back into the file's bytes", f.path, firstDifference(before, after), p))
			return
		}
		fmt.Fprintf(&out, "%s\x00%s\x00", p, formatted)
	}
	for _, part := range parts {
		content := partHeader(buildConstraint(f.file), f.file.Name.Name) + "\n"
		if block := importBlock(f.importsOf(u, part), f.local); block != "" {
			content += block + "\n"
		}
		emit(path.Join(path.Dir(f.path), part), content+strings.Join(bodies[part], "\n"))
	}
	emit(f.path, strings.TrimRight(skeleton.String(), "\n")+"\n")
	if len(problems) > 0 {
		return nil, problems
	}
	return out.Bytes(), nil
}

func withoutSpaces(text []byte) []byte {
	return bytes.Map(func(r rune) rune {
		if r == ' ' || r == '\t' {
			return -1
		}
		return r
	}, text)
}

func placeBound(s ast.Spec) bool {
	v := s.(*ast.ValueSpec)
	return len(v.Values) == 0 || slices.ContainsFunc(v.Values, func(e ast.Expr) bool {
		uses := false
		ast.Inspect(e, func(n ast.Node) bool {
			id, ok := n.(*ast.Ident)
			uses = uses || ok && id.Name == "iota"
			return !uses
		})
		return uses
	})
}

func embedDirective(doc *ast.CommentGroup) *ast.Comment {
	for _, c := range doc.List {
		if rest, ok := strings.CutPrefix(c.Text, "//go:embed"); ok && (rest == "" || rest[0] == ' ' || rest[0] == '\t') {
			return c
		}
	}
	return nil
}

func firstDifference(a, b []byte) int {
	n := 0
	for n < len(a) && n < len(b) && a[n] == b[n] {
		n++
	}
	return bytes.Count(a[:n], []byte{'\n'}) + 1
}

func partProblem(part, shared string) string {
	base := path.Base(shared)
	switch {
	case part == "-":
		return ""
	case strings.Contains(part, "/") || !strings.HasSuffix(part, ".go"):
		return "is no Go file name of the shared file's directory"
	case part == base:
		return "is the shared file's own name"
	case strings.HasSuffix(part, "_test.go") && !strings.HasSuffix(base, "_test.go"):
		return "is a test file's name, and the shared file is none"
	case !strings.HasSuffix(part, "_test.go") && strings.HasSuffix(base, "_test.go"):
		return "is no test file's name, and the shared file is one"
	case !buildsEverywhere(part):
		return "is a file name that go build leaves out, or builds only for some systems"
	}
	return ""
}

func buildsEverywhere(name string) bool {
	nowhere := build.Context{GOOS: "none", GOARCH: "none", Compiler: "gc",
		OpenFile: func(string) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("package p\n")), nil }}
	ok, err := nowhere.MatchFile(".", name)
	return err == nil && ok
}

func localName(s spec) string {
	if s.name != "" {
		return s.name
	}
	base := path.Base(s.path)
	if _, err := strconv.Atoi(strings.TrimPrefix(base, "v")); err == nil && strings.HasPrefix(base, "v") && path.Dir(s.path) != "." {
		base = path.Base(path.Dir(s.path))
	}
	base = strings.TrimPrefix(base, "go-")
	if i := strings.IndexFunc(base, func(c rune) bool {
		return !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '_' ||
			c >= utf8.RuneSelf && (unicode.IsLetter(c) || unicode.IsDigit(c)))
	}); i >= 0 {
		base = base[:i]
	}
	return base
}
