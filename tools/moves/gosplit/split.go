//go:build ignore

// Command split splits a Go file into part files in its own directory, each a Go file of the
// shared file's package, and a skeleton the shared file keeps, so the parts and the skeleton
// compile together: the splitter of a file_split map, whose joiner is join.go. A map copies both,
// and common.go, which both build from, into its registry directory beside its table
// (tools/moves/README.md, "A Go file split").
//
// Usage: go run split.go common.go -local <module path prefix> <table> <shared path>
//
// It reads the shared file on standard input and writes, each path and each content followed by
// a NUL byte, one <path> <content> pair for each part, in the order of the part's first run in
// the file, and last the skeleton at the shared path.
//
// Each line of the table is "<part file name> <start declaration>"; blank lines and lines that
// start with # are left out. A start declaration is the name of a top-level func, type, const or
// var, or T.M for the method M of the type T; a name of a parenthesized type group names the whole
// group. Each spec of a parenthesized var or const block is a declaration of its own, which its
// first name names. A start begins at the first line of its declaration's doc comment, or at the
// declaration where it has none. A run begins at a start and ends where a start of another part
// begins or at the end of the file, so starts of one part that follow each other in the file make
// one run. The lines before the first run stay in the skeleton, as do the runs of the part "-". A
// start the file does not hold has no run. The skeleton holds, in place of each other run, one line
// "//carry:part <part file name>" followed by the run's trailing blank lines. A part file is
// "package <name>", a blank line, the import declaration of the imports its runs use and a blank
// line where they use any, and its runs in file order, each without its trailing blank lines,
// separated by one blank line.
//
// A run may begin and end inside a block. Where a block holds runs of more than one part, or of a
// part and "-", the skeleton keeps the block's doc comment, its parentheses and its specs of "-",
// and a //carry:part line in place of each run of a part, and the part holds the run's specs in a
// var or const block of its own with no doc comment. A comment group inside such a block that
// stands alone, with a blank line above it, goes with the spec below it, and a run inside it ends
// at its closing parenthesis. A block one part holds whole goes to that part with its doc comment.
// Each file is written as go/format writes it, so the joiner, which formats the file it joins,
// gives back each block's alignment.
//
// The shared file's import declaration is the canonical one: one parenthesized block after the
// package clause and a blank line, with the standard library's paths, then the other paths, then
// the paths under -local, each group sorted by path, then name, and the groups separated by a
// blank line. The skeleton and each part hold the canonical block of the imports their code uses;
// the skeleton also keeps each import no code uses. Code uses an import where it selects from an
// identifier that names no object of the file and is the import's name: its explicit name, or the
// name goimports assumes from its path. A declaration whose doc comment holds a //go:embed
// directive uses the blank import of embed.
//
// It refuses a file or a table that it cannot split into parts that join back into the file's
// bytes, naming each problem on standard error and exiting 1.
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
	cut    []*ast.GenDecl
}

func split(src []byte, rows []row, shared, local string) ([]byte, []string) {
	f, problems := readShared(src, shared, local)
	if f == nil {
		return nil, problems
	}
	claimed, more := f.claim(rows)
	l := f.assign(claimed)
	u := f.findImportUse(l)
	problems = slices.Concat(problems, more, f.runsAfterBlankLines(l), f.partLines(l), f.placeBoundCuts(l), f.doclessWholeBlocks(l), f.namedEmbeds(u))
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
			if c.Pos() < file.Package && (constraint.IsGoBuild(c.Text) || constraint.IsPlusBuild(c.Text)) {
				problems = append(problems, fmt.Sprintf("%s:%d: a build constraint, which no part would keep", shared, f.line(c.Pos())+1))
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
	pieces, cut := f.cutPieces(decls, partOf)
	return &layout{decls: decls, partOf: partOf, pieces: pieces, cut: cut}
}

func (f *sharedFile) cutPieces(decls []ast.Decl, partOf map[ast.Node]string) ([]piece, []*ast.GenDecl) {
	below := func(above, own int) int {
		for _, c := range f.file.Comments {
			if at := f.line(c.Pos()); at > above && at < own && isBlank(f.lines[at-1]) {
				return at
			}
		}
		return own
	}
	var pieces []piece
	var cut []*ast.GenDecl
	for _, d := range decls {
		if !isBlock(d) {
			pieces = append(pieces, piece{start: f.line(firstPos(d)), part: partOf[d]})
			continue
		}
		g := d.(*ast.GenDecl)
		first := partOf[g.Specs[0]]
		if !slices.ContainsFunc(g.Specs, func(s ast.Spec) bool { return partOf[s] != first }) {
			pieces = append(pieces, piece{start: f.line(firstPos(g)), part: first})
			continue
		}
		cut = append(cut, g)
		pieces = append(pieces, piece{start: f.line(firstPos(g)), part: "-", kind: header})
		for k, s := range g.Specs {
			start := f.line(firstPos(s))
			if k > 0 {
				start = below(f.line(g.Specs[k-1].End()), start)
			}
			pieces = append(pieces, piece{start: start, part: partOf[s], kind: inside, block: g})
		}
		pieces = append(pieces, piece{start: f.line(g.Rparen), part: "-", kind: closer})
	}
	return slices.CompactFunc(pieces, func(a, b piece) bool { return a.part == b.part }), cut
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
	for _, g := range l.cut {
		if g.Tok == token.CONST && slices.ContainsFunc(g.Specs, placeBound) {
			problems = append(problems, fmt.Sprintf("%s:%d: a const block the table cuts between parts, where a value uses iota or a spec repeats the values above it: such a value depends on its place in the block", f.path, f.line(g.Pos())+1))
		}
	}
	return problems
}

func (f *sharedFile) doclessWholeBlocks(l *layout) []string {
	cutKinds := map[string]map[token.Token]bool{}
	for _, pc := range l.pieces {
		if pc.kind == inside && pc.part != "-" {
			if cutKinds[pc.part] == nil {
				cutKinds[pc.part] = map[token.Token]bool{}
			}
			cutKinds[pc.part][pc.block.Tok] = true
		}
	}
	var problems []string
	for _, d := range l.decls {
		if g, ok := d.(*ast.GenDecl); ok && isBlock(g) && g.Doc == nil && !slices.Contains(l.cut, g) && cutKinds[l.partOf[g.Specs[0]]][g.Tok] {
			problems = append(problems, fmt.Sprintf("%s:%d: a %s block with no doc comment that part %s holds whole, beside a run of that part inside a %s block the table cuts: its part file could not tell the two apart, so give the block a doc comment", f.path, f.line(g.Pos())+1, g.Tok, l.partOf[g.Specs[0]], g.Tok))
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

func (f *sharedFile) findImportUse(l *layout) importUse {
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
	inspect := func(n ast.Node) {
		part := owner[f.line(n.Pos())]
		use := func(imports []int) {
			for _, i := range imports {
				if u.uses[part] == nil {
					u.uses[part] = map[int]bool{}
				}
				u.uses[part][i], u.used[i] = true, true
			}
		}
		embeds := func(doc *ast.CommentGroup) {
			if c := embedDirective(doc); c != nil {
				use(embed)
				u.directives = append(u.directives, directive{line: f.line(c.Pos()), part: part})
			}
		}
		ast.Inspect(n, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.GenDecl:
				embeds(n.Doc)
			case *ast.ValueSpec:
				embeds(n.Doc)
			case *ast.SelectorExpr:
				if id, ok := n.X.(*ast.Ident); ok && id.Obj == nil {
					use(byName[id.Name])
				}
			}
			return true
		})
	}
	for _, d := range l.decls {
		if g, ok := d.(*ast.GenDecl); ok && slices.Contains(l.cut, g) {
			for _, s := range g.Specs {
				inspect(s)
			}
			continue
		}
		inspect(d)
	}
	return u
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
		content, trailing := trimBlank(f.lines[pc.start:e])
		place := "//carry:part " + pc.part + "\n"
		if pc.kind == inside {
			place = "\t" + place
			content = pc.block.Tok.String() + " (\n" + content + ")\n"
		}
		skeleton.WriteString(place + trailing)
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
		fmt.Fprintf(&out, "%s\x00%s\x00", p, formatted)
	}
	for _, part := range parts {
		content := "package " + f.file.Name.Name + "\n\n"
		if block := importBlock(f.importsOf(u, part), f.local); block != "" {
			content += block + "\n"
		}
		emit(path.Join(path.Dir(f.path), part), content+strings.Join(bodies[part], "\n"))
	}
	emit(f.path, skeleton.String())
	if len(problems) > 0 {
		return nil, problems
	}
	return out.Bytes(), nil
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
	if doc == nil {
		return nil
	}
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
