//go:build ignore

// Command split splits a Go file into part files in its own directory, each a Go file of the
// shared file's package, and a skeleton the shared file keeps, so the parts and the skeleton
// compile together: the splitter of a file_split map, whose joiner is join.go. A map copies both
// into its registry directory beside its table (tools/moves/README.md, "A Go file split").
//
// Usage: go run split.go -local <module path prefix> <table> <shared path>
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
// the skeleton also keeps each blank import and each import no code uses. Code uses an import
// where it selects from an identifier that names no object of the file and is the import's name:
// its explicit name, or the name goimports assumes from its path.
//
// It refuses, naming every problem on standard error and exiting 1: input that is no whole Go
// file, a file that go/format would change (naming its first line that differs), a NUL byte, a
// build constraint (a //go:build or // +build line, or a file name that only some systems build),
// cgo, a dot import, an import declaration that is not the canonical one (naming its first line
// that differs), a table line that is not two fields, a part file name that is not a Go file name
// of the shared file's directory that every system builds, that is the shared file's own name, or
// that is a test file's where the shared file is none (or the other way), a start of two table
// lines, a start that names two declarations, two starts of one declaration, a //carry:part line
// in a file it splits runs from, a run of a part, or a run after one, that does not begin after a
// blank line (a //carry:part line has the form of a directive, which gofmt moves to the end of a
// doc comment it touches outside a block, so each one outside a block keeps a blank line on both
// sides), a const block it cuts where a value uses iota or a spec repeats the values above it, and
// a block with no doc comment that a part holds whole beside a run of that part inside a cut block
// of the same kind, which the part file could not tell apart.
//
// join.go holds a copy of each helper below the split function that it also needs: go run builds
// each program from its one file.
package main

import (
	"bytes"
	"cmp"
	"flag"
	"fmt"
	"go/ast"
	"go/build"
	"go/build/constraint"
	"go/format"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

func main() {
	local := flag.String("local", "", "the module path prefix whose imports form the last import group")
	flag.Parse()
	if flag.NArg() != 2 {
		fail("usage: go run split.go -local <module path prefix> <table> <shared path>")
	}
	input, err := io.ReadAll(os.Stdin)
	if err != nil {
		fail("read the shared file: " + err.Error())
	}
	rows, problems := readTable(flag.Arg(0))
	out, more := split(input, rows, flag.Arg(1), *local)
	if problems = append(problems, more...); len(problems) > 0 {
		fail(problems...)
	}
	if _, err := os.Stdout.Write(out); err != nil {
		fail("write the split: " + err.Error())
	}
}

// The kinds of a piece of the shared file.
const (
	outside = iota // a declaration, or a block one part holds whole
	header         // a cut block's lines up to its first spec
	inside         // a spec of a cut block
	closer         // a cut block's closing parenthesis
)

// piece is the lines of the shared file that begin at line start (0-based) and end where the next
// piece begins: part's, or the skeleton's where part is "-". A piece inside a cut block names it.
type piece struct {
	start int
	part  string
	kind  int
	block *ast.GenDecl
}

// split splits src, the shared file at shared, by the table's rows, into the protocol's output,
// or returns the problems that refuse the split.
func split(src []byte, rows []row, shared, local string) ([]byte, []string) {
	if i := bytes.IndexByte(src, 0); i >= 0 {
		return nil, []string{fmt.Sprintf("%s: a NUL byte at offset %d, which the protocol cannot carry", shared, i)}
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, shared, src, parser.ParseComments)
	if err != nil {
		return nil, []string{fmt.Sprintf("%s is no whole Go file: %v", shared, err)}
	}
	lines := splitLines(string(src))
	line := func(p token.Pos) int { return fset.Position(p).Line - 1 }

	var problems []string
	if formatted, err := format.Source(src); err != nil || !bytes.Equal(formatted, src) {
		problems = append(problems, fmt.Sprintf("%s:%d: the file is not as go/format writes it from this line on, so its parts would not join back into its bytes: run gofmt on it", shared, firstDifference(src, formatted)))
	}
	for _, g := range file.Comments {
		for _, c := range g.List {
			if c.Pos() < file.Package && (constraint.IsGoBuild(c.Text) || constraint.IsPlusBuild(c.Text)) {
				problems = append(problems, fmt.Sprintf("%s:%d: a build constraint, which no part would keep", shared, line(c.Pos())+1))
			}
		}
	}
	if !buildsEverywhere(path.Base(shared)) {
		problems = append(problems, fmt.Sprintf("%s: a file name only some systems build, which no part's name would keep", shared))
	}
	for _, s := range file.Imports {
		switch {
		case s.Path.Value == `"C"`:
			problems = append(problems, fmt.Sprintf("%s:%d: cgo, whose preamble no part would share", shared, line(s.Pos())+1))
		case s.Name != nil && s.Name.Name == ".":
			problems = append(problems, fmt.Sprintf("%s:%d: a dot import, of which no selector shows the names a run uses", shared, line(s.Pos())+1))
		}
	}
	pkg, end := importLines(fset, file)
	specs := specsOf(fset, file, src)
	if diff := importDifference(lines[pkg:end], pkg+1, importRegion(specs, local)); diff != "" {
		problems = append(problems, fmt.Sprintf("%s: the import declaration is not the canonical one (-local %q): %s", shared, local, diff))
	}

	unitsOf := unitsByName(file)
	claimed := map[ast.Node]row{}
	for i, r := range rows {
		if problem := partProblem(r.part, shared); problem != "" {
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
				at = append(at, strconv.Itoa(line(u.node.Pos())+1))
			}
			problems = append(problems, fmt.Sprintf("table line %d: start %s names %d declarations, at lines %s", r.line, r.start, len(units), strings.Join(at, ", ")))
			continue
		}
		if len(units) == 0 {
			continue
		}
		if o, ok := claimed[units[0].node]; ok {
			problems = append(problems, fmt.Sprintf("table line %d: start %s names the declaration at line %d, which start %s of table line %d names", r.line, r.start, line(units[0].node.Pos())+1, o.start, o.line))
			continue
		}
		claimed[units[0].node] = r
	}

	// Each unit belongs to its start's part, or to the part of the unit above it, and the units
	// before the first start to the skeleton.
	partOf := map[ast.Node]string{}
	current := "-"
	var decls []ast.Decl
	for _, d := range file.Decls {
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
	// below is the line at which a spec of a cut block begins that the spec above it ends at line
	// above, and whose doc comment, or itself, begins at line own: the first comment group between
	// the two with a blank line above it, which stands alone, goes with the spec below it.
	below := func(above, own int) int {
		for _, c := range file.Comments {
			if l := line(c.Pos()); l > above && l < own && isBlank(lines[l-1]) {
				return l
			}
		}
		return own
	}
	var pieces []piece
	var cut []*ast.GenDecl
	for _, d := range decls {
		if !isBlock(d) {
			pieces = append(pieces, piece{start: line(firstPos(d)), part: partOf[d]})
			continue
		}
		g := d.(*ast.GenDecl)
		first := partOf[g.Specs[0]]
		if !slices.ContainsFunc(g.Specs, func(s ast.Spec) bool { return partOf[s] != first }) {
			pieces = append(pieces, piece{start: line(firstPos(g)), part: first})
			continue
		}
		cut = append(cut, g)
		pieces = append(pieces, piece{start: line(firstPos(g)), part: "-", kind: header})
		for k, s := range g.Specs {
			start := line(firstPos(s))
			if k > 0 {
				start = below(line(g.Specs[k-1].End()), start)
			}
			pieces = append(pieces, piece{start: start, part: partOf[s], kind: inside, block: g})
		}
		pieces = append(pieces, piece{start: line(g.Rparen), part: "-", kind: closer})
	}
	pieces = slices.CompactFunc(pieces, func(a, b piece) bool { return a.part == b.part })

	splits := false
	for i, pc := range pieces {
		splits = splits || pc.part != "-"
		if (pc.kind == outside || pc.kind == header) && (pc.part != "-" || i > 0 && pieces[i-1].part != "-") && !isBlank(lines[pc.start-1]) {
			problems = append(problems, fmt.Sprintf("%s:%d: a run that follows line %d with no blank line between, so a //carry:part line, which gofmt moves as a directive, would touch a declaration: start the run at a declaration after a blank line", shared, pc.start+1, pc.start))
		}
	}
	for i, l := range lines {
		if splits && strings.HasPrefix(strings.TrimSpace(l), "//carry:part") {
			problems = append(problems, fmt.Sprintf("%s:%d: a //carry:part line, which the joiner would read as the place of a part", shared, i+1))
		}
	}
	for _, g := range cut {
		if g.Tok == token.CONST && slices.ContainsFunc(g.Specs, placeBound) {
			problems = append(problems, fmt.Sprintf("%s:%d: a const block the table cuts between parts, where a value uses iota or a spec repeats the values above it: such a value depends on its place in the block", shared, line(g.Pos())+1))
		}
	}
	cutKinds := map[string]map[token.Token]bool{}
	for _, pc := range pieces {
		if pc.kind == inside && pc.part != "-" {
			if cutKinds[pc.part] == nil {
				cutKinds[pc.part] = map[token.Token]bool{}
			}
			cutKinds[pc.part][pc.block.Tok] = true
		}
	}
	for _, d := range decls {
		if g, ok := d.(*ast.GenDecl); ok && isBlock(g) && g.Doc == nil && !slices.Contains(cut, g) && cutKinds[partOf[g.Specs[0]]][g.Tok] {
			problems = append(problems, fmt.Sprintf("%s:%d: a %s block with no doc comment that part %s holds whole, beside a run of that part inside a %s block the table cuts: its part file could not tell the two apart, so give the block a doc comment", shared, line(g.Pos())+1, g.Tok, partOf[g.Specs[0]], g.Tok))
		}
	}
	if len(problems) > 0 {
		return nil, problems
	}

	owner := make([]string, len(lines))
	for i := range owner {
		owner[i] = "-"
	}
	for i, pc := range pieces {
		e := len(lines)
		if i+1 < len(pieces) {
			e = pieces[i+1].start
		}
		for l := pc.start; l < e; l++ {
			owner[l] = pc.part
		}
	}
	byName := map[string][]int{}
	for i, s := range specs {
		if s.name != "_" {
			byName[localName(s)] = append(byName[localName(s)], i)
		}
	}
	uses := map[string]map[int]bool{}
	used := map[int]bool{}
	inspect := func(n ast.Node) {
		part := owner[line(n.Pos())]
		ast.Inspect(n, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if id, ok := sel.X.(*ast.Ident); ok && id.Obj == nil {
					for _, i := range byName[id.Name] {
						if uses[part] == nil {
							uses[part] = map[int]bool{}
						}
						uses[part][i], used[i] = true, true
					}
				}
			}
			return true
		})
	}
	for _, d := range decls {
		if g, ok := d.(*ast.GenDecl); ok && slices.Contains(cut, g) {
			for _, s := range g.Specs {
				inspect(s)
			}
			continue
		}
		inspect(d)
	}
	importsOf := func(part string) []spec {
		var out []spec
		for i, s := range specs {
			if uses[part][i] || part == "-" && (s.name == "_" || !used[i]) {
				out = append(out, s)
			}
		}
		return out
	}

	var skeleton strings.Builder
	skeleton.WriteString(strings.Join(lines[:pkg], ""))
	skeleton.WriteString(importRegion(importsOf("-"), local))
	first := len(lines)
	if len(pieces) > 0 {
		first = pieces[0].start
	}
	skeleton.WriteString(strings.Join(lines[end:first], ""))
	var parts []string
	bodies := map[string][]string{}
	for i, pc := range pieces {
		e := len(lines)
		if i+1 < len(pieces) {
			e = pieces[i+1].start
		}
		if pc.part == "-" {
			skeleton.WriteString(strings.Join(lines[pc.start:e], ""))
			continue
		}
		content, trailing := trimBlank(lines[pc.start:e])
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
	write := func(p, content string) []string {
		formatted, err := format.Source([]byte(content))
		if err != nil {
			return []string{fmt.Sprintf("%s: go/format does not format the file it would write at %s: %v", shared, p, err)}
		}
		fmt.Fprintf(&out, "%s\x00%s\x00", p, formatted)
		return nil
	}
	for _, part := range parts {
		content := "package " + file.Name.Name + "\n\n"
		if block := importBlock(importsOf(part), local); block != "" {
			content += block + "\n"
		}
		problems = append(problems, write(path.Join(path.Dir(shared), part), content+strings.Join(bodies[part], "\n"))...)
	}
	problems = append(problems, write(shared, skeleton.String())...)
	if len(problems) > 0 {
		return nil, problems
	}
	return out.Bytes(), nil
}

// placeBound reports whether s, a spec of a const block, has a value that depends on its place in
// the block: it repeats the values of the spec above it, or a value uses iota.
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

// firstDifference is the 1-based line at which a and b first differ.
func firstDifference(a, b []byte) int {
	n := 0
	for n < len(a) && n < len(b) && a[n] == b[n] {
		n++
	}
	return bytes.Count(a[:n], []byte{'\n'}) + 1
}

// partProblem says why a table may not name part, a part file name, for the shared file shared,
// or "" where it may.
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

// buildsEverywhere reports whether go build builds a Go file named name, holding no build
// constraint, on every system: whether the name starts with neither _ nor . and ends in no
// _GOOS or _GOARCH.
func buildsEverywhere(name string) bool {
	nowhere := build.Context{GOOS: "none", GOARCH: "none", Compiler: "gc",
		OpenFile: func(string) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("package p\n")), nil }}
	ok, err := nowhere.MatchFile(".", name)
	return err == nil && ok
}

// localName is the name a file that imports s refers to it by: its explicit name, or the name
// goimports assumes from its path (golang.org/x/tools/internal/imports.ImportPathToAssumedName):
// the path's last element, the element before it where that is a major version vN, with a go-
// prefix dropped and cut before its first byte that cannot be in an identifier.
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

// row is one line of the table: a part file name, or "-", and a start declaration.
type row struct {
	line        int
	part, start string
}

// readTable reads the table file, or returns the problems of its lines.
func readTable(file string) ([]row, []string) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, []string{"read the table: " + err.Error()}
	}
	var rows []row
	var problems []string
	for i, text := range strings.Split(string(data), "\n") {
		fields := strings.Fields(text)
		switch {
		case len(fields) == 0 || strings.HasPrefix(fields[0], "#"):
		case len(fields) != 2:
			problems = append(problems, fmt.Sprintf("table line %d: %q is not <part file name> <start declaration>", i+1, text))
		default:
			rows = append(rows, row{line: i + 1, part: fields[0], start: fields[1]})
		}
	}
	return rows, problems
}

// unit is a declaration a start may name: a top-level declaration other than an import, or a spec
// of a parenthesized var or const block, its block.
type unit struct {
	node  ast.Node
	block *ast.GenDecl
}

// isBlock reports whether d is a parenthesized var or const declaration of at least one spec,
// whose specs are each a unit.
func isBlock(d ast.Decl) bool {
	g, ok := d.(*ast.GenDecl)
	return ok && g.Lparen.IsValid() && (g.Tok == token.VAR || g.Tok == token.CONST) && len(g.Specs) > 0
}

// unitsByName indexes the units of file by each name a start may give them: a func's name, a
// method's T.M, each name a type declaration or group, or a const or var declaration that is no
// block, declares, and the first name of a spec of a block.
func unitsByName(file *ast.File) map[string][]unit {
	out := map[string][]unit{}
	for _, d := range file.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			name := d.Name.Name
			if d.Recv != nil && len(d.Recv.List) > 0 {
				name = receiver(d.Recv.List[0].Type) + "." + name
			}
			out[name] = append(out[name], unit{node: d})
		case *ast.GenDecl:
			for _, s := range d.Specs {
				switch s := s.(type) {
				case *ast.TypeSpec:
					out[s.Name.Name] = append(out[s.Name.Name], unit{node: d})
				case *ast.ValueSpec:
					if isBlock(d) {
						out[s.Names[0].Name] = append(out[s.Names[0].Name], unit{node: s, block: d})
						continue
					}
					for _, n := range s.Names {
						out[n.Name] = append(out[n.Name], unit{node: d})
					}
				}
			}
		}
	}
	return out
}

// receiver is the name of a method's receiver type, without its * and type parameters.
func receiver(e ast.Expr) string {
	for {
		switch t := e.(type) {
		case *ast.StarExpr:
			e = t.X
		case *ast.ParenExpr:
			e = t.X
		case *ast.IndexExpr:
			e = t.X
		case *ast.IndexListExpr:
			e = t.X
		case *ast.Ident:
			return t.Name
		default:
			return ""
		}
	}
}

// firstPos is where n, a declaration or a spec, begins as a start: at its doc comment, or at n
// where it has none.
func firstPos(n ast.Node) token.Pos {
	var doc *ast.CommentGroup
	switch n := n.(type) {
	case *ast.FuncDecl:
		doc = n.Doc
	case *ast.GenDecl:
		doc = n.Doc
	case *ast.ValueSpec:
		doc = n.Doc
	}
	if doc != nil {
		return doc.Pos()
	}
	return n.Pos()
}

// spec is an import spec: its path, its explicit name ("" for none), and its text, from its name
// or path to the end of its trailing comment.
type spec struct {
	path, name, text string
}

// specsOf is the import specs of file, whose source is src, in file order.
func specsOf(fset *token.FileSet, file *ast.File, src []byte) []spec {
	var out []spec
	for _, s := range file.Imports {
		p, _ := strconv.Unquote(s.Path.Value)
		end := s.End()
		if s.Comment != nil {
			end = s.Comment.End()
		}
		name := ""
		if s.Name != nil {
			name = s.Name.Name
		}
		out = append(out, spec{path: p, name: name, text: string(src[fset.Position(s.Pos()).Offset:fset.Position(end).Offset])})
	}
	return out
}

// importRegion is what a file whose imports are specs holds between its package clause and its
// other lines: a blank line and the canonical import declaration of specs, or nothing for none.
func importRegion(specs []spec, local string) string {
	if block := importBlock(specs, local); block != "" {
		return "\n" + block
	}
	return ""
}

// importBlock is the canonical import declaration of specs, each text once, and "" for none: one
// parenthesized block, with the standard library's paths (whose first element holds no dot), then
// the other paths, then the paths under local, each group sorted by path, then name, then text,
// and the groups separated by a blank line.
func importBlock(specs []spec, local string) string {
	var groups [3][]spec
	seen := map[string]bool{}
	for _, s := range specs {
		if seen[s.text] {
			continue
		}
		seen[s.text] = true
		first, _, _ := strings.Cut(s.path, "/")
		switch {
		case local != "" && (s.path == local || strings.HasPrefix(s.path, local+"/")):
			groups[2] = append(groups[2], s)
		case !strings.Contains(first, "."):
			groups[0] = append(groups[0], s)
		default:
			groups[1] = append(groups[1], s)
		}
	}
	var b strings.Builder
	for _, g := range groups {
		if len(g) == 0 {
			continue
		}
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		slices.SortFunc(g, func(x, y spec) int {
			return cmp.Or(strings.Compare(x.path, y.path), strings.Compare(x.name, y.name), strings.Compare(x.text, y.text))
		})
		for _, s := range g {
			b.WriteString("\t" + s.text + "\n")
		}
	}
	if b.Len() == 0 {
		return ""
	}
	return "import (\n" + b.String() + ")\n"
}

// importLines is where file's package clause ends and its import declarations end: pkg is the
// 0-based index of the line after the package clause, and end the index of the line after the
// last import declaration, or pkg where file has none.
func importLines(fset *token.FileSet, file *ast.File) (pkg, end int) {
	pkg = fset.Position(file.Name.End()).Line
	end = pkg
	for _, d := range file.Decls {
		if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.IMPORT {
			end = fset.Position(g.End()).Line
		}
	}
	return pkg, end
}

// importDifference names the first line at which region, the lines of a file from its line first
// (1-based) on, differ from want, or is "" where they are want.
func importDifference(region []string, first int, want string) string {
	wanted := splitLines(want)
	for i := range max(len(region), len(wanted)) {
		switch {
		case i >= len(region):
			return fmt.Sprintf("the import declaration ends before line %d, and the canonical form goes on with %q", first+i, strings.TrimSuffix(wanted[i], "\n"))
		case i >= len(wanted):
			return fmt.Sprintf("line %d holds %q, and the canonical form ends before it", first+i, strings.TrimSuffix(region[i], "\n"))
		case region[i] != wanted[i]:
			return fmt.Sprintf("line %d holds %q, and the canonical form holds %q there", first+i, strings.TrimSuffix(region[i], "\n"), strings.TrimSuffix(wanted[i], "\n"))
		}
	}
	return ""
}

// splitLines is s's lines, each with its newline, the last one without where s does not end in
// one.
func splitLines(s string) []string {
	lines := strings.SplitAfter(s, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func isBlank(line string) bool { return strings.TrimSpace(line) == "" }

// trimBlank is lines joined, without their trailing blank lines, and those blank lines.
func trimBlank(lines []string) (content, trailing string) {
	n := len(lines)
	for n > 0 && isBlank(lines[n-1]) {
		n--
	}
	return strings.Join(lines[:n], ""), strings.Join(lines[n:], "")
}

// fail names each problem on standard error and exits 1.
func fail(problems ...string) {
	for _, p := range problems {
		fmt.Fprintln(os.Stderr, "split: "+p)
	}
	os.Exit(1)
}
