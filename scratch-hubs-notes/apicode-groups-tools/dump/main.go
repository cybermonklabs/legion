// dump lists each var block of a Go file: its lines, its doc comment, each spec's names and doc,
// and every comment inside the block that no spec owns.
package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
)

func main() {
	fset := token.NewFileSet()
	src, err := os.ReadFile(os.Args[1])
	if err != nil {
		panic(err)
	}
	f, err := parser.ParseFile(fset, os.Args[1], src, parser.ParseComments)
	if err != nil {
		panic(err)
	}
	line := func(p token.Pos) int { return fset.Position(p).Line }
	bi := 0
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.VAR || !g.Lparen.IsValid() {
			continue
		}
		bi++
		doc := ""
		if g.Doc != nil {
			doc = strings.ReplaceAll(strings.TrimSpace(g.Doc.Text()), "\n", " / ")
		}
		fmt.Printf("BLOCK %d lines %d-%d specs %d\n  DOC: %s\n", bi, line(g.Pos()), line(g.End()), len(g.Specs), doc)
		owned := map[*ast.CommentGroup]bool{}
		for _, s := range g.Specs {
			v := s.(*ast.ValueSpec)
			if v.Doc != nil {
				owned[v.Doc] = true
			}
			if v.Comment != nil {
				owned[v.Comment] = true
			}
			names := []string{}
			for _, n := range v.Names {
				names = append(names, n.Name)
			}
			rhs := ""
			if len(v.Values) > 0 {
				rhs = string(src[fset.Position(v.Values[0].Pos()).Offset:fset.Position(v.Values[len(v.Values)-1].End()).Offset])
			}
			sd := ""
			if v.Doc != nil {
				sd = " | DOC " + strings.ReplaceAll(strings.TrimSpace(v.Doc.Text()), "\n", " ")
			}
			fmt.Printf("  %d %s = %s%s\n", line(v.Pos()), strings.Join(names, ","), rhs, sd)
		}
		for _, c := range f.Comments {
			if c.Pos() > g.Lparen && c.End() < g.Rparen && !owned[c] {
				fmt.Printf("  FLOATING %d-%d: %s\n", line(c.Pos()), line(c.End()), strings.ReplaceAll(strings.TrimSpace(c.Text()), "\n", " "))
			}
		}
	}
}
