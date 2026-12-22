//go:build ignore

// What split.go and join.go share: go run builds each program from its own file and this one, as a
// map names them (go run split.go common.go ...).

package main

import (
	"cmp"
	"flag"
	"fmt"
	"go/ast"
	"go/token"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
)

// run runs the program named command: it reads -local, the table and the shared path from the
// command line and its input from standard input, which a read failure names as inputName, and
// writes program's output on standard output, or fails, naming every problem.
func run(program func(input []byte, rows []row, shared, local string) ([]byte, []string), inputName string) {
	local := flag.String("local", "", "the module path prefix whose imports form the last import group")
	flag.Parse()
	if flag.NArg() != 2 {
		fail("usage: go run " + command + ".go common.go -local <module path prefix> <table> <shared path>")
	}
	data, err := io.ReadAll(os.Stdin)
	if err != nil {
		fail("read " + inputName + ": " + err.Error())
	}
	rows, problems := readTable(flag.Arg(0))
	out, more := program(data, rows, flag.Arg(1), *local)
	if problems = append(problems, more...); len(problems) > 0 {
		fail(problems...)
	}
	if _, err := os.Stdout.Write(out); err != nil {
		fail("write the " + command + ": " + err.Error())
	}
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

// lineIndex is the 0-based index of the line of its file that holds p. A //line directive changes
// the line that fset.Position reports, so it asks for the line in the file itself.
func lineIndex(fset *token.FileSet, p token.Pos) int {
	return fset.PositionFor(p, false).Line - 1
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
	pkg = lineIndex(fset, file.Name.End()) + 1
	end = pkg
	for _, d := range file.Decls {
		if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.IMPORT {
			end = lineIndex(fset, g.End()) + 1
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

// fail names each problem on standard error, after the name of the program, and exits 1.
func fail(problems ...string) {
	for _, p := range problems {
		fmt.Fprintln(os.Stderr, command+": "+p)
	}
	os.Exit(1)
}
