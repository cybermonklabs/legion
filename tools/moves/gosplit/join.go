//go:build ignore

// Command join joins a split that split.go wrote back into the shared file: the joiner of a
// file_split map whose splitter is split.go, run with the same table and -local
// (tools/moves/README.md, "A Go file split").
//
// Usage: go run join.go -local <module path prefix> <table> <shared path>
//
// It reads the split on standard input as split.go writes it, each path and each content followed
// by a NUL byte: one <path> <content> pair for each part, and last the skeleton at the shared path.
// It writes, each followed by a NUL byte, the shared file, then one <path> <start line> pair for
// each part, in the order it read them, where the start line is the 1-based line of the shared
// file at which the part's first run begins.
//
// A part file is "package <name>", the skeleton's package, a blank line, its canonical import
// declaration and a blank line where it imports any, and then its runs: it cuts them at the
// declarations the table names as the part's starts, each run beginning at its start's doc
// comment, and drops each run's trailing blank lines. The k-th run of a part takes the place of
// the skeleton's k-th "//carry:part <part file name>" line. The shared file's import declaration
// is the canonical one of the skeleton's imports and every part's, each line once.
//
// It fails, naming every problem on standard error and exiting 1: input that is not the
// protocol's, a skeleton that is no Go file or whose import declaration is not the canonical one,
// an entry outside the shared file's directory or one given twice, a part that is no whole Go file
// or does not begin as above, lines of a part before its first run, a start that names two
// declarations of a part or two starts of one declaration, a //carry:part line that names no part
// of the split, and a part whose runs and //carry:part lines differ in number.
//
// It holds a copy of each helper of split.go below its join function that both need: go run
// builds each program from its one file.
package main

import (
	"cmp"
	"flag"
	"fmt"
	"go/ast"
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
	file, err := parser.ParseFile(fset, shared, skeleton, parser.ImportsOnly|parser.ParseComments)
	if err != nil {
		return nil, []string{fmt.Sprintf("the skeleton %s is no Go file: %v", shared, err)}
	}
	lines := splitLines(skeleton)
	pkg, end := importLines(fset, file)
	specs := specsOf(fset, file, []byte(skeleton))
	if diff := importDifference(lines[pkg:end], pkg+1, importRegion(specs, local)); diff != "" {
		problems = append(problems, fmt.Sprintf("the skeleton %s: the import declaration is not the canonical one (-local %q): %s", shared, local, diff))
	}

	runs := map[string][]string{}
	for i, e := range entries {
		switch {
		case path.Dir(e.path) != path.Dir(shared):
			problems = append(problems, fmt.Sprintf("entry %s is not in %s, the shared file's directory", e.path, path.Dir(shared)))
			continue
		case slices.ContainsFunc(entries[:i], func(o record) bool { return o.path == e.path }):
			problems = append(problems, fmt.Sprintf("entry %s again", e.path))
			continue
		}
		part := path.Base(e.path)
		var starts []row
		for _, r := range rows {
			if r.part == part {
				starts = append(starts, r)
			}
		}
		cut, partSpecs, more := cutRuns(e.path, e.content, file.Name.Name, starts, local)
		problems = append(problems, more...)
		runs[part] = cut
		specs = append(specs, partSpecs...)
	}

	places := map[string]int{}
	for i, l := range lines[end:] {
		if part, ok := strings.CutPrefix(strings.TrimSuffix(l, "\n"), "//carry:part "); ok {
			if _, held := runs[part]; !held {
				problems = append(problems, fmt.Sprintf("skeleton line %d names part %s, which the split does not hold", end+i+1, part))
			}
			places[part]++
		}
	}
	for _, e := range entries {
		part := path.Base(e.path)
		switch n := places[part]; {
		case path.Dir(e.path) != path.Dir(shared):
		case n == 0:
			problems = append(problems, fmt.Sprintf("part %s: no //carry:part line of the skeleton names it", e.path))
		case n != len(runs[part]):
			problems = append(problems, fmt.Sprintf("part %s holds %d runs, and the skeleton %d //carry:part lines for it", e.path, len(runs[part]), n))
		}
	}
	if len(problems) > 0 {
		return nil, problems
	}

	var out strings.Builder
	out.WriteString(strings.Join(lines[:pkg], ""))
	out.WriteString(importRegion(specs, local))
	line := strings.Count(out.String(), "\n") + 1
	first := map[string]int{}
	placed := map[string]int{}
	for _, l := range lines[end:] {
		part, ok := strings.CutPrefix(strings.TrimSuffix(l, "\n"), "//carry:part ")
		if !ok {
			out.WriteString(l)
			line += strings.Count(l, "\n")
			continue
		}
		text := runs[part][placed[part]]
		if placed[part] == 0 {
			first[part] = line
		}
		placed[part]++
		if !strings.HasSuffix(l, "\n") {
			// The skeleton's last line has no newline: neither has the joined file's.
			text = strings.TrimSuffix(text, "\n")
		}
		out.WriteString(text)
		line += strings.Count(text, "\n")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s\x00", out.String())
	for _, e := range entries {
		fmt.Fprintf(&b, "%s\x00%d\x00", e.path, first[path.Base(e.path)])
	}
	return []byte(b.String()), nil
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

// cutRuns reads the part file at p, content, as split.go writes it: "package <pkg>", a blank
// line, its canonical import declaration and a blank line where it imports any, then its runs,
// each beginning at one of starts. It returns the runs in file order, each without its trailing
// blank lines and ending in a newline, and the part's imports, or the problems that fail the join.
func cutRuns(p, content, pkg string, starts []row, local string) ([]string, []spec, []string) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, p, content, parser.ParseComments)
	if err != nil {
		return nil, nil, []string{fmt.Sprintf("part %s is no whole Go file: %v", p, err)}
	}
	lines := splitLines(content)
	switch {
	case lines[0] != "package "+pkg+"\n":
		return nil, nil, []string{fmt.Sprintf("part %s: line 1 is not %q", p, "package "+pkg)}
	case len(lines) < 2 || lines[1] != "\n":
		return nil, nil, []string{fmt.Sprintf("part %s: line 2 is not the blank line after its package clause", p)}
	}
	_, end := importLines(fset, file)
	specs := specsOf(fset, file, []byte(content))
	if diff := importDifference(lines[1:end], 2, importRegion(specs, local)); diff != "" {
		return nil, nil, []string{fmt.Sprintf("part %s: the import declaration is not the canonical one (-local %q): %s", p, local, diff)}
	}
	body := end
	if end > 1 {
		if end >= len(lines) || lines[end] != "\n" {
			return nil, nil, []string{fmt.Sprintf("part %s: line %d is not the blank line after its import declaration", p, end+1)}
		}
		body = end + 1
	} else {
		body = 2
	}

	var problems []string
	line := func(pos token.Pos) int { return fset.Position(pos).Line - 1 }
	declsOf := declsByName(file)
	claimed := map[ast.Decl]string{}
	var cuts []int
	for _, r := range starts {
		decls := declsOf[r.start]
		switch {
		case len(decls) == 0:
			continue
		case len(decls) > 1:
			problems = append(problems, fmt.Sprintf("part %s: start %s names %d declarations", p, r.start, len(decls)))
			continue
		}
		if o, ok := claimed[decls[0]]; ok {
			problems = append(problems, fmt.Sprintf("part %s: starts %s and %s name the declaration at line %d", p, o, r.start, line(decls[0].Pos())+1))
			continue
		}
		claimed[decls[0]] = r.start
		cuts = append(cuts, line(firstPos(decls[0])))
	}
	slices.Sort(cuts)
	if len(cuts) > 0 && cuts[0] > body {
		problems = append(problems, fmt.Sprintf("part %s: lines %d-%d come before its first run, at line %d", p, body+1, cuts[0], cuts[0]+1))
	}
	if len(problems) > 0 {
		return nil, nil, problems
	}
	var runs []string
	for k, c := range cuts {
		e := len(lines)
		if k+1 < len(cuts) {
			e = cuts[k+1]
		}
		text, _ := trimBlank(lines[c:e])
		if !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		runs = append(runs, text)
	}
	return runs, specs, nil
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

// declsByName indexes the top-level declarations of file other than its imports by each name a
// start may give them: a func's name, a method's T.M, and each name a const, var or type
// declaration, or group, declares.
func declsByName(file *ast.File) map[string][]ast.Decl {
	out := map[string][]ast.Decl{}
	for _, d := range file.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			name := d.Name.Name
			if d.Recv != nil && len(d.Recv.List) > 0 {
				name = receiver(d.Recv.List[0].Type) + "." + name
			}
			out[name] = append(out[name], d)
		case *ast.GenDecl:
			for _, s := range d.Specs {
				switch s := s.(type) {
				case *ast.TypeSpec:
					out[s.Name.Name] = append(out[s.Name.Name], d)
				case *ast.ValueSpec:
					for _, n := range s.Names {
						out[n.Name] = append(out[n.Name], d)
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

// firstPos is where d's run begins: at its doc comment, or at d where it has none.
func firstPos(d ast.Decl) token.Pos {
	switch d := d.(type) {
	case *ast.FuncDecl:
		if d.Doc != nil {
			return d.Doc.Pos()
		}
	case *ast.GenDecl:
		if d.Doc != nil {
			return d.Doc.Pos()
		}
	}
	return d.Pos()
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
