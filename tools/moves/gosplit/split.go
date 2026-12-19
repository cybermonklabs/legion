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
// var, or T.M for the method M of the type T; a name of a parenthesized const, var or type group
// names the whole group. A run begins at the first line of its start's doc comment, or at the
// declaration where it has none, and ends where the next run begins or at the end of the file.
// The lines before the first run stay in the skeleton, as do the runs of the part "-". A start the
// file does not hold has no run. The skeleton holds, in place of each other run, one line
// "//carry:part <part file name>" followed by the run's trailing blank lines. A part file is
// "package <name>", a blank line, the import declaration of the imports its runs use and a blank
// line where they use any, and its runs in file order, each without its trailing blank lines,
// separated by one blank line.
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
// file, a NUL byte, a build constraint (a //go:build or // +build line, or a file name that only
// some systems build), cgo, a dot import, an import declaration that is not the canonical one
// (naming its first line that differs), a table line that is not two fields, a part file name
// that is not a Go file name of the shared file's directory that every system builds, that is the
// shared file's own name, or that is a test file's where the shared file is none (or the other
// way), a start of two table lines, a start that names two declarations, two starts of one
// declaration, a //carry:part line in a file it splits runs from, and a run of a part, or a run
// after one, that does not begin after a blank line, where gofmt would add one before the
// //carry:part line.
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

// run is the run of lines of the shared file that begins at line start (0-based) and ends at the
// next run's start: part's, or the skeleton's where part is "-".
type run struct {
	start int
	part  string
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

	declsOf := declsByName(file)
	claimed := map[ast.Decl]row{}
	var runs []run
	for i, r := range rows {
		if problem := partProblem(r.part, shared); problem != "" {
			problems = append(problems, fmt.Sprintf("table line %d: part %s %s", r.line, r.part, problem))
		}
		if j := slices.IndexFunc(rows[:i], func(o row) bool { return o.start == r.start }); j >= 0 {
			problems = append(problems, fmt.Sprintf("table line %d: start %s again, first at table line %d", r.line, r.start, rows[j].line))
			continue
		}
		decls := declsOf[r.start]
		if len(decls) > 1 {
			var at []string
			for _, d := range decls {
				at = append(at, strconv.Itoa(line(d.Pos())+1))
			}
			problems = append(problems, fmt.Sprintf("table line %d: start %s names %d declarations, at lines %s", r.line, r.start, len(decls), strings.Join(at, ", ")))
			continue
		}
		if len(decls) == 0 {
			continue
		}
		if o, ok := claimed[decls[0]]; ok {
			problems = append(problems, fmt.Sprintf("table line %d: start %s names the declaration at line %d, which start %s of table line %d names", r.line, r.start, line(decls[0].Pos())+1, o.start, o.line))
			continue
		}
		claimed[decls[0]] = r
		runs = append(runs, run{start: line(firstPos(decls[0])), part: r.part})
	}
	slices.SortFunc(runs, func(a, b run) int { return a.start - b.start })
	splits := false
	for i, r := range runs {
		splits = splits || r.part != "-"
		if (r.part != "-" || i > 0 && runs[i-1].part != "-") && !isBlank(lines[r.start-1]) {
			problems = append(problems, fmt.Sprintf("%s:%d: a run that follows line %d with no blank line between, where gofmt would add one before the //carry:part line: start the run at a declaration after a blank line", shared, r.start+1, r.start))
		}
	}
	for i, l := range lines {
		if splits && strings.HasPrefix(l, "//carry:part") {
			problems = append(problems, fmt.Sprintf("%s:%d: a //carry:part line, which the joiner would read as the place of a part", shared, i+1))
		}
	}
	if len(problems) > 0 {
		return nil, problems
	}

	ends := make([]int, len(runs))
	owner := make([]string, len(lines))
	for i := range owner {
		owner[i] = "-"
	}
	for i, r := range runs {
		ends[i] = len(lines)
		if i+1 < len(runs) {
			ends[i] = runs[i+1].start
		}
		for l := r.start; l < ends[i]; l++ {
			owner[l] = r.part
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
	for _, d := range file.Decls {
		part := owner[line(d.Pos())]
		ast.Inspect(d, func(n ast.Node) bool {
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
	if len(runs) > 0 {
		first = runs[0].start
	}
	skeleton.WriteString(strings.Join(lines[end:first], ""))
	var parts []string
	bodies := map[string][]string{}
	for i, r := range runs {
		body := lines[r.start:ends[i]]
		if r.part == "-" {
			skeleton.WriteString(strings.Join(body, ""))
			continue
		}
		content, trailing := trimBlank(body)
		if strings.HasSuffix(content, "\n") {
			skeleton.WriteString("//carry:part " + r.part + "\n" + trailing)
		} else {
			// The file's last line has no newline: neither has the line in the run's place.
			skeleton.WriteString("//carry:part " + r.part)
			content += "\n"
		}
		if bodies[r.part] == nil {
			parts = append(parts, r.part)
		}
		bodies[r.part] = append(bodies[r.part], content)
	}

	var out bytes.Buffer
	for _, part := range parts {
		content := "package " + file.Name.Name + "\n\n"
		if block := importBlock(importsOf(part), local); block != "" {
			content += block + "\n"
		}
		content += strings.Join(bodies[part], "\n")
		fmt.Fprintf(&out, "%s\x00%s\x00", path.Join(path.Dir(shared), part), content)
	}
	fmt.Fprintf(&out, "%s\x00%s\x00", shared, skeleton.String())
	return out.Bytes(), nil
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
		fmt.Fprintln(os.Stderr, "split: "+p)
	}
	os.Exit(1)
}
