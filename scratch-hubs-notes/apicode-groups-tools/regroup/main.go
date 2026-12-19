// regroup cuts each var block of a Go file that holds names of several modules into consecutive
// blocks of one module each, in module order, each spec keeping its text and its place among the
// specs of its module, and writes the file back gofmt'd. A block of one module is kept byte for
// byte. Each new block's doc comment, and each spec doc comment that changes, comes from the docs
// file: "@block <file> <first name of the block at the base> <module or *>" and
// "@spec <file> <name>", each followed by its comment lines ("@spec" with none drops the doc).
//
// With -table it instead prints the split table of the file: one line per run of consecutive var
// blocks of one module, "<part file> <first name of the run>", "-" for platform's runs.
//
// Usage: regroup [-table] <modules.tsv> <docs file> <go file>
package main

import (
	"bufio"
	"flag"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func main() {
	table := flag.Bool("table", false, "print the split table instead of rewriting")
	flag.Parse()
	if flag.NArg() != 3 {
		fail("usage: regroup [-table] <modules.tsv> <docs file> <go file>")
	}
	path := flag.Arg(2)
	base := filepath.Base(path)
	modules := readModules(flag.Arg(0), base)
	src, err := os.ReadFile(path)
	check(err)
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, src, parser.ParseComments)
	check(err)
	lines := strings.SplitAfter(string(src), "\n")
	line := func(p token.Pos) int { return fset.Position(p).Line }

	if *table {
		printTable(f, modules, base)
		return
	}
	blockDocs, specDocs := readDocs(flag.Arg(1), base)
	used := map[string]bool{}

	var out strings.Builder
	done := 0 // lines before it are written
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.VAR || !g.Lparen.IsValid() {
			continue
		}
		first := line(g.Pos())
		if g.Doc != nil {
			first = line(g.Doc.Pos())
		}
		last := line(g.Rparen)
		specModule := make([]string, len(g.Specs))
		var mods []string
		for i, s := range g.Specs {
			v := s.(*ast.ValueSpec)
			m := ""
			for _, n := range v.Names {
				nm, ok := modules[n.Name]
				if !ok {
					fail(fmt.Sprintf("%s: %s has no module", base, n.Name))
				}
				if m != "" && nm != m {
					fail(fmt.Sprintf("%s: spec of %s holds two modules", base, n.Name))
				}
				m = nm
			}
			specModule[i] = m
			if !contains(mods, m) {
				mods = append(mods, m)
			}
		}
		if len(mods) == 1 {
			continue // kept byte for byte with the lines around it
		}
		firstName := g.Specs[0].(*ast.ValueSpec).Names[0].Name
		owned := map[*ast.CommentGroup]bool{}
		for _, s := range g.Specs {
			v := s.(*ast.ValueSpec)
			owned[v.Doc], owned[v.Comment] = true, true
		}
		for _, c := range f.Comments {
			if c.Pos() > g.Lparen && c.End() < g.Rparen && !owned[c] {
				fail(fmt.Sprintf("%s: block %s holds a comment no spec owns at line %d", base, firstName, line(c.Pos())))
			}
		}
		sort.Strings(mods)
		for _, l := range lines[done : first-1] {
			out.WriteString(l)
		}
		for bi, m := range mods {
			if bi > 0 {
				out.WriteString("\n")
			}
			key := firstName + " " + m
			doc, ok := blockDocs[key]
			if !ok {
				key = firstName + " *"
				doc, ok = blockDocs[key]
			}
			if !ok {
				fail(fmt.Sprintf("%s: no @block doc for block %s, module %s", base, firstName, m))
			}
			used["block "+key] = true
			for _, l := range doc {
				out.WriteString(l + "\n")
			}
			out.WriteString("var (\n")
			wrote := false
			for i, s := range g.Specs {
				if specModule[i] != m {
					continue
				}
				v := s.(*ast.ValueSpec)
				start := line(v.Pos())
				if v.Doc != nil {
					start = line(v.Doc.Pos())
				}
				end := line(v.End())
				if v.Comment != nil && line(v.Comment.End()) > end {
					end = line(v.Comment.End())
				}
				if wrote && strings.TrimSpace(lines[start-2]) == "" {
					out.WriteString("\n")
				}
				wrote = true
				name := v.Names[0].Name
				body := lines[start-1 : end]
				if newDoc, ok := specDocs[name]; ok {
					used["spec "+name] = true
					for _, l := range newDoc {
						out.WriteString("\t" + l + "\n")
					}
					body = lines[line(v.Pos())-1 : end]
				}
				for _, l := range body {
					out.WriteString(l)
				}
			}
			out.WriteString(")\n")
		}
		done = last
	}
	for _, l := range lines[done:] {
		out.WriteString(l)
	}
	for key := range blockDocs {
		if !used["block "+key] {
			fail(fmt.Sprintf("%s: @block %s is used by no block", base, key))
		}
	}
	for name := range specDocs {
		if !used["spec "+name] {
			fail(fmt.Sprintf("%s: @spec %s is used by no spec of a cut block", base, name))
		}
	}
	formatted, err := format.Source([]byte(out.String()))
	if err != nil {
		fail(fmt.Sprintf("%s: gofmt: %v", base, err))
	}
	check(os.WriteFile(path, formatted, 0o644))
}

// printTable prints one line per run of consecutive var blocks of one module.
func printTable(f *ast.File, modules map[string]string, base string) {
	part := strings.TrimSuffix(base, ".go")
	prev := ""
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.VAR || !g.Lparen.IsValid() {
			continue
		}
		m := ""
		for _, s := range g.Specs {
			for _, n := range s.(*ast.ValueSpec).Names {
				if m != "" && modules[n.Name] != m {
					fail(fmt.Sprintf("%s: block of %s holds two modules", base, n.Name))
				}
				m = modules[n.Name]
			}
		}
		if m == prev {
			continue
		}
		prev = m
		file := "-"
		if m != "platform" {
			file = m + "_" + part + ".go"
		}
		fmt.Printf("%s %s\n", file, g.Specs[0].(*ast.ValueSpec).Names[0].Name)
	}
}

func readModules(path, base string) map[string]string {
	file, err := os.Open(path)
	check(err)
	defer file.Close()
	modules := map[string]string{}
	s := bufio.NewScanner(file)
	for s.Scan() {
		fields := strings.Split(s.Text(), "\t")
		if len(fields) >= 4 && fields[0] == base {
			modules[fields[2]] = fields[3]
		}
	}
	check(s.Err())
	return modules
}

func readDocs(path, base string) (map[string][]string, map[string][]string) {
	data, err := os.ReadFile(path)
	check(err)
	blocks, specs := map[string][]string{}, map[string][]string{}
	var cur *[]string
	for _, l := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(l, "@") {
			fields := strings.Fields(l)
			cur = nil
			switch {
			case fields[0] == "@block" && len(fields) == 4:
				if fields[1] != base {
					continue
				}
				key := fields[2] + " " + fields[3]
				if _, dup := blocks[key]; dup {
					fail("@block " + key + " twice")
				}
				blocks[key] = nil
				cur = new([]string)
				blockTarget[cur] = key
			case fields[0] == "@spec" && len(fields) == 3:
				if fields[1] != base {
					continue
				}
				if _, dup := specs[fields[2]]; dup {
					fail("@spec " + fields[2] + " twice")
				}
				cur = new([]string)
				specTarget[cur] = fields[2]
				specs[fields[2]] = nil
			default:
				fail("bad header: " + l)
			}
			continue
		}
		if cur == nil || l == "" {
			continue
		}
		if !strings.HasPrefix(l, "//") {
			fail("doc line is no comment: " + l)
		}
		*cur = append(*cur, l)
	}
	for p, key := range blockTarget {
		blocks[key] = *p
	}
	for p, name := range specTarget {
		specs[name] = *p
	}
	return blocks, specs
}

var blockTarget = map[*[]string]string{}
var specTarget = map[*[]string]string{}

func contains(s []string, x string) bool {
	for _, y := range s {
		if y == x {
			return true
		}
	}
	return false
}

func check(err error) {
	if err != nil {
		fail(err.Error())
	}
}

func fail(msg string) {
	fmt.Fprintln(os.Stderr, "regroup:", msg)
	os.Exit(1)
}
