//go:build ignore

// Command join joins a split that split.go wrote back into the shared file: the joiner of a
// file_split map whose splitter is split.go, run with the same table and -local
// (tools/moves/README.md, "A Go file split").
//
// Usage: go run join.go -local <module path prefix> <table> <shared path>
//
// It reads the split on standard input as split.go writes it, each path and each content followed
// by a NUL byte: one <path> <content> pair for each part, and last the skeleton at the shared path.
// It writes, each followed by a NUL byte, the shared file, then, for each part in the order it
// read them, one <path> <start line> pair for each run of the part, in ascending line order, where
// the start line is the 1-based line of the shared file at which the run begins.
//
// A part file is "package <name>", the skeleton's package, a blank line, its canonical import
// declaration and a blank line where it imports any, and then its runs: it cuts them at the
// declarations the table names as the part's starts, each run beginning at its start's doc
// comment, and drops each run's trailing blank lines. It does not see the shared file's order, so
// it reads the table's: two starts that follow each other in the part are one run unless a start
// of another part or of "-", which the split holds, comes between their lines in the table. A
// parenthesized var or const declaration of the part with no doc comment, of the kind of a block
// that one of the part's //carry:part lines is inside, is a run on its own: its specs go back
// between that line's parentheses. The k-th run of a part takes the place of the skeleton's k-th
// "//carry:part <part file name>" line, and the joined file is formatted with go/format, so each
// block's alignment is gofmt's. The shared file's import declaration is the canonical one of the
// skeleton's imports and every part's, each line once.
//
// It fails, naming every problem on standard error and exiting 1: input that is not the
// protocol's, a skeleton that is no Go file or whose import declaration is not the canonical one,
// an entry outside the shared file's directory or one given twice, a part that is no whole Go file
// or does not begin as above, lines of a part before its first run, a start that names two
// declarations of a part or two starts of one declaration, a //carry:part line that names no part
// of the split, a part whose runs and //carry:part lines differ in number or in which of them
// stand inside a block, and a joined file that go/format cannot format or writes in other lines.
//
// It holds a copy of each helper of split.go below its join function that both need: go run
// builds each program from its one file.
package main

import (
	"cmp"
	"flag"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
)

func main() {
	local := flag.String("local", "", "the module path prefix whose imports form the last import group")
	flag.Parse()
	if flag.NArg() != 2 {
		fail("usage: go run join.go -local <module path prefix> <table> <shared path>")
	}
	input, err := io.ReadAll(os.Stdin)
	if err != nil {
		fail("read the split: " + err.Error())
	}
	rows, problems := readTable(flag.Arg(0))
	out, more := join(input, rows, flag.Arg(1), *local)
	if problems = append(problems, more...); len(problems) > 0 {
		fail(problems...)
	}
	if _, err := os.Stdout.Write(out); err != nil {
		fail("write the join: " + err.Error())
	}
}

// record is one <path> <content> pair of the split protocol.
type record struct{ path, content string }

// join joins input, a split of the shared file at shared, by the table's rows, into the joiner
// protocol's output, or returns the problems that fail the join.
func join(input []byte, rows []row, shared, local string) ([]byte, []string) {
	records, problems := readSplit(input, shared)
	if len(problems) > 0 {
		return nil, problems
	}
	skeleton, entries := records[len(records)-1].content, records[:len(records)-1]
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, shared, skeleton, parser.ParseComments)
	if err != nil {
		return nil, []string{fmt.Sprintf("the skeleton %s is no Go file: %v", shared, err)}
	}
	lines := splitLines(skeleton)
	line := func(p token.Pos) int { return fset.Position(p).Line - 1 }
	pkg, end := importLines(fset, file)
	specs := specsOf(fset, file, []byte(skeleton))
	if diff := importDifference(lines[pkg:end], pkg+1, importRegion(specs, local)); diff != "" {
		problems = append(problems, fmt.Sprintf("the skeleton %s: the import declaration is not the canonical one (-local %q): %s", shared, local, diff))
	}

	parts := map[string]*partFile{}
	var names []string
	declared := map[string]map[string][]unit{"-": unitsByName(file)}
	for i, e := range entries {
		switch {
		case path.Dir(e.path) != path.Dir(shared):
			problems = append(problems, fmt.Sprintf("entry %s is not in %s, the shared file's directory", e.path, path.Dir(shared)))
			continue
		case slices.ContainsFunc(entries[:i], func(o record) bool { return o.path == e.path }):
			problems = append(problems, fmt.Sprintf("entry %s again", e.path))
			continue
		}
		name := path.Base(e.path)
		p, more := readPart(e.path, e.content, file.Name.Name, local)
		problems = append(problems, more...)
		parts[name] = p
		names = append(names, name)
		if p != nil {
			declared[name] = p.unitsOf
			specs = append(specs, p.specs...)
		}
	}

	// A place is a //carry:part line of the skeleton: outside any declaration, or inside the
	// parentheses of a var or const block, whose kind it names.
	inside := map[int]token.Token{}
	for _, d := range file.Decls {
		if g, ok := d.(*ast.GenDecl); ok && g.Lparen.IsValid() && (g.Tok == token.VAR || g.Tok == token.CONST) {
			for l := line(g.Lparen) + 1; l < line(g.Rparen); l++ {
				inside[l] = g.Tok
			}
		}
	}
	var places []place
	placesOf := map[string][]place{}
	for i, l := range lines[end:] {
		part, ok := strings.CutPrefix(strings.TrimSpace(l), "//carry:part ")
		if !ok || !strings.HasPrefix(l, "//") && inside[end+i] == token.ILLEGAL {
			continue
		}
		if _, held := parts[part]; !held {
			problems = append(problems, fmt.Sprintf("skeleton line %d names part %s, which the split does not hold", end+i+1, part))
		}
		pl := place{line: end + i, part: part, tok: inside[end+i]}
		places = append(places, pl)
		placesOf[part] = append(placesOf[part], pl)
	}

	holds := func(r row) bool { return len(declared[r.part][r.start]) > 0 }
	runs := map[string][]partRun{}
	for _, name := range names {
		if p := parts[name]; p != nil {
			kinds := map[token.Token]bool{}
			for _, pl := range placesOf[name] {
				kinds[pl.tok] = pl.tok != token.ILLEGAL
			}
			cut, more := cutRuns(p, rows, holds, kinds)
			problems = append(problems, more...)
			runs[name] = cut
		}
	}
	for _, e := range entries {
		part := path.Base(e.path)
		switch ps := placesOf[part]; {
		case path.Dir(e.path) != path.Dir(shared):
		case len(ps) == 0:
			problems = append(problems, fmt.Sprintf("part %s: no //carry:part line of the skeleton names it", e.path))
		case len(ps) != len(runs[part]):
			problems = append(problems, fmt.Sprintf("part %s holds %d runs, and the skeleton %d //carry:part lines for it", e.path, len(runs[part]), len(ps)))
		default:
			for k, pl := range ps {
				if tok := runs[part][k].tok; tok != pl.tok {
					problems = append(problems, fmt.Sprintf("part %s: run %d is %s, and its place, skeleton line %d, is %s", e.path, k+1, where(tok), pl.line+1, where(pl.tok)))
				}
			}
		}
	}
	if len(problems) > 0 {
		return nil, problems
	}

	var out strings.Builder
	out.WriteString(strings.Join(lines[:pkg], ""))
	out.WriteString(importRegion(specs, local))
	at := strings.Count(out.String(), "\n") + 1
	starts := map[string][]int{}
	for i, l := range lines[end:] {
		if len(places) == 0 || places[0].line != end+i {
			out.WriteString(l)
			at += strings.Count(l, "\n")
			continue
		}
		part := places[0].part
		places = places[1:]
		text := runs[part][len(starts[part])].text
		starts[part] = append(starts[part], at)
		out.WriteString(text)
		at += strings.Count(text, "\n")
	}
	joined := out.String()
	formatted, err := format.Source([]byte(joined))
	if err != nil {
		return nil, []string{fmt.Sprintf("the joined file is no Go file go/format writes: %v", err)}
	}
	if n, m := len(splitLines(string(formatted))), len(splitLines(joined)); n != m {
		return nil, []string{fmt.Sprintf("go/format writes the joined file in %d lines, and its parts and skeleton make %d", n, m)}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s\x00", formatted)
	for _, e := range entries {
		for _, n := range starts[path.Base(e.path)] {
			fmt.Fprintf(&b, "%s\x00%d\x00", e.path, n)
		}
	}
	return []byte(b.String()), nil
}

// place is a //carry:part line of the skeleton, 0-based: the part whose run takes its place, and
// the kind of block it is inside, or token.ILLEGAL outside any.
type place struct {
	line int
	part string
	tok  token.Token
}

// where says where a run or a place of the kind of block tok is.
func where(tok token.Token) string {
	if tok == token.ILLEGAL {
		return "outside a block"
	}
	return "inside a " + tok.String() + " block"
}

// readSplit reads input as the protocol's records, the skeleton at shared last, or returns why it
// cannot.
func readSplit(input []byte, shared string) ([]record, []string) {
	if len(input) == 0 || input[len(input)-1] != 0 {
		return nil, []string{"the input does not end with a NUL byte after the skeleton"}
	}
	fields := strings.Split(string(input[:len(input)-1]), "\x00")
	if len(fields)%2 != 0 {
		return nil, []string{fmt.Sprintf("record %d (%s): a path with no content after it", len(fields)/2+1, fields[len(fields)-1])}
	}
	var records []record
	for i := 0; i < len(fields); i += 2 {
		records = append(records, record{fields[i], fields[i+1]})
	}
	if last := records[len(records)-1].path; last != shared {
		return nil, []string{fmt.Sprintf("the last record is at %s, and the skeleton is at %s", last, shared)}
	}
	return records, nil
}

// partFile is a part file as readPart reads it: its path, its lines, the index of the line at
// which its runs begin, its top-level declarations other than its imports, its units by name, the
// 0-based line of a position of it, and its imports.
type partFile struct {
	path    string
	lines   []string
	body    int
	decls   []ast.Decl
	unitsOf map[string][]unit
	line    func(token.Pos) int
	specs   []spec
}

// readPart reads the part file at p, content, as split.go writes it: "package <pkg>", a blank
// line, its canonical import declaration and a blank line where it imports any, then its runs. It
// returns the part, or the problems that fail the join.
func readPart(p, content, pkg, local string) (*partFile, []string) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, p, content, parser.ParseComments)
	if err != nil {
		return nil, []string{fmt.Sprintf("part %s is no whole Go file: %v", p, err)}
	}
	lines := splitLines(content)
	switch {
	case lines[0] != "package "+pkg+"\n":
		return nil, []string{fmt.Sprintf("part %s: line 1 is not %q", p, "package "+pkg)}
	case len(lines) < 2 || lines[1] != "\n":
		return nil, []string{fmt.Sprintf("part %s: line 2 is not the blank line after its package clause", p)}
	}
	_, end := importLines(fset, file)
	specs := specsOf(fset, file, []byte(content))
	if diff := importDifference(lines[1:end], 2, importRegion(specs, local)); diff != "" {
		return nil, []string{fmt.Sprintf("part %s: the import declaration is not the canonical one (-local %q): %s", p, local, diff)}
	}
	body := end
	if end > 1 {
		if end >= len(lines) || lines[end] != "\n" {
			return nil, []string{fmt.Sprintf("part %s: line %d is not the blank line after its import declaration", p, end+1)}
		}
		body = end + 1
	} else {
		body = 2
	}
	var decls []ast.Decl
	for _, d := range file.Decls {
		if g, ok := d.(*ast.GenDecl); !ok || g.Tok != token.IMPORT {
			decls = append(decls, d)
		}
	}
	return &partFile{
		path:    p,
		lines:   lines,
		body:    body,
		decls:   decls,
		unitsOf: unitsByName(file),
		line:    func(pos token.Pos) int { return fset.Position(pos).Line - 1 },
		specs:   specs,
	}, nil
}

// partRun is the text of one run of a part, and the kind of block it goes back inside, or
// token.ILLEGAL for a run outside any block.
type partRun struct {
	text string
	tok  token.Token
}

// cutRuns cuts p into its runs. A parenthesized var or const declaration of p with no doc comment,
// of a kind in kinds, the kinds of block its part's places are inside, is one run, of the specs
// between its parentheses, and a run begins after it. Any other run begins at a declaration of p
// that a row of p's part names, unless the declaration of p above it that a row names is in its
// run: where no row of another part whose start the split holds comes between their rows. It
// returns the runs in file order, each without its trailing blank lines and ending in a newline, or
// the problems that fail the join.
func cutRuns(p *partFile, rows []row, holds func(row) bool, kinds map[token.Token]bool) ([]partRun, []string) {
	name := path.Base(p.path)
	var problems []string
	claimed := map[ast.Node]string{}
	rowOf := map[ast.Decl]int{}
	for i, r := range rows {
		if r.part != name {
			continue
		}
		units := p.unitsOf[r.start]
		switch {
		case len(units) == 0:
			continue
		case len(units) > 1:
			problems = append(problems, fmt.Sprintf("part %s: start %s names %d declarations", p.path, r.start, len(units)))
			continue
		}
		u := units[0]
		if o, ok := claimed[u.node]; ok {
			problems = append(problems, fmt.Sprintf("part %s: starts %s and %s name the declaration at line %d", p.path, o, r.start, p.line(u.node.Pos())+1))
			continue
		}
		claimed[u.node] = r.start
		d, ok := u.node.(ast.Decl)
		if !ok {
			d = u.block
		}
		if _, ok := rowOf[d]; !ok {
			rowOf[d] = i
		}
	}
	if len(problems) > 0 {
		return nil, problems
	}

	type begin struct {
		line  int
		block *ast.GenDecl
	}
	var begins []begin
	prev, afterBlock := -1, false
	for _, d := range p.decls {
		i, named := rowOf[d]
		g, _ := d.(*ast.GenDecl)
		switch {
		case g != nil && g.Lparen.IsValid() && g.Doc == nil && kinds[g.Tok]:
			begins = append(begins, begin{p.line(g.Pos()), g})
			afterBlock = true
		case afterBlock || named && (prev < 0 || slices.ContainsFunc(rows[min(prev, i)+1:max(prev, i)], func(r row) bool {
			return r.part != name && holds(r)
		})):
			begins = append(begins, begin{p.line(firstPos(d)), nil})
			afterBlock = false
		default:
			afterBlock = false
		}
		if named {
			prev = i
		}
	}
	if len(begins) > 0 && begins[0].line > p.body {
		return nil, []string{fmt.Sprintf("part %s: lines %d-%d come before its first run, at line %d", p.path, p.body+1, begins[0].line, begins[0].line+1)}
	}
	var runs []partRun
	for k, b := range begins {
		if b.block != nil {
			text, _ := trimBlank(p.lines[p.line(b.block.Lparen)+1 : p.line(b.block.Rparen)])
			runs = append(runs, partRun{text, b.block.Tok})
			continue
		}
		e := len(p.lines)
		if k+1 < len(begins) {
			e = begins[k+1].line
		}
		text, _ := trimBlank(p.lines[b.line:e])
		if !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		runs = append(runs, partRun{text, token.ILLEGAL})
	}
	return runs, nil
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
		fmt.Fprintln(os.Stderr, "join: "+p)
	}
	os.Exit(1)
}
