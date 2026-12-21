// Command tablecheck compares a gosplit table with the starts of a Go file:
// each top-level func, type, const and var (T.M for a method), each spec of a
// parenthesized var or const block, and each parenthesized type group (any of
// its names). It prints starts the table lacks, table rows the file lacks, and
// rows out of file order.
package main

import (
	"bufio"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
)

type start struct {
	names []string
	line  int
}

func recvName(e ast.Expr) string {
	for {
		switch t := e.(type) {
		case *ast.StarExpr:
			e = t.X
		case *ast.IndexExpr:
			e = t.X
		case *ast.IndexListExpr:
			e = t.X
		case *ast.Ident:
			return t.Name
		default:
			return "?"
		}
	}
}

func main() {
	table, file := os.Args[1], os.Args[2]
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, file, nil, parser.ParseComments)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	var starts []start
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			n := d.Name.Name
			if d.Recv != nil && len(d.Recv.List) > 0 {
				n = recvName(d.Recv.List[0].Type) + "." + n
			}
			starts = append(starts, start{[]string{n}, fset.Position(d.Pos()).Line})
		case *ast.GenDecl:
			if d.Tok == token.IMPORT {
				continue
			}
			if d.Tok == token.TYPE {
				var ns []string
				for _, s := range d.Specs {
					ns = append(ns, s.(*ast.TypeSpec).Name.Name)
				}
				starts = append(starts, start{ns, fset.Position(d.Pos()).Line})
				continue
			}
			if !d.Lparen.IsValid() {
				starts = append(starts, start{[]string{d.Specs[0].(*ast.ValueSpec).Names[0].Name}, fset.Position(d.Pos()).Line})
				continue
			}
			for _, s := range d.Specs {
				v := s.(*ast.ValueSpec)
				starts = append(starts, start{[]string{v.Names[0].Name}, fset.Position(v.Pos()).Line})
			}
		}
	}
	index := map[string]int{}
	for i, s := range starts {
		for _, n := range s.names {
			index[n] = i
		}
	}
	tf, err := os.Open(table)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	defer tf.Close()
	named := map[int]string{}
	last := -1
	sc := bufio.NewScanner(tf)
	ln := 0
	rows := 0
	for sc.Scan() {
		ln++
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		rows++
		fields := strings.Fields(line)
		if len(fields) != 2 {
			fmt.Printf("ROW %d malformed: %q\n", ln, line)
			continue
		}
		i, ok := index[fields[1]]
		if !ok {
			fmt.Printf("STALE row %d: %s %s (no such start)\n", ln, fields[0], fields[1])
			continue
		}
		if prev, dup := named[i]; dup {
			fmt.Printf("DUP row %d: %s already %s\n", ln, fields[1], prev)
		}
		named[i] = fields[0]
		if i < last {
			fmt.Printf("ORDER row %d: %s before a start above it\n", ln, fields[1])
		}
		last = i
	}
	missing := 0
	for i, s := range starts {
		if _, ok := named[i]; !ok {
			missing++
			above := "(none)"
			for j := i - 1; j >= 0; j-- {
				if p, ok := named[j]; ok {
					above = p + " via " + starts[j].names[0]
					break
				}
			}
			fmt.Printf("MISSING line %d: %s (goes with %s)\n", s.line, strings.Join(s.names, ","), above)
		}
	}
	fmt.Printf("starts=%d rows=%d named=%d missing=%d\n", len(starts), rows, len(named), missing)
}
