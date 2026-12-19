//go:build ignore

package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
)

func main() {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, os.Args[len(os.Args)-1], nil, parser.ParseComments)
	if err != nil {
		panic(err)
	}
	for _, d := range f.Decls {
		start := fset.Position(d.Pos()).Line
		end := fset.Position(d.End()).Line
		name := ""
		switch x := d.(type) {
		case *ast.FuncDecl:
			if x.Doc != nil {
				start = fset.Position(x.Doc.Pos()).Line
			}
			name = x.Name.Name
			if x.Recv != nil && len(x.Recv.List) > 0 {
				t := x.Recv.List[0].Type
				if s, ok := t.(*ast.StarExpr); ok {
					t = s.X
				}
				if ix, ok := t.(*ast.IndexExpr); ok {
					t = ix.X
				}
				if id, ok := t.(*ast.Ident); ok {
					name = id.Name + "." + name
				}
			}
		case *ast.GenDecl:
			if x.Doc != nil {
				start = fset.Position(x.Doc.Pos()).Line
			}
			if x.Tok == token.IMPORT {
				continue
			}
			switch s := x.Specs[0].(type) {
			case *ast.TypeSpec:
				name = s.Name.Name
			case *ast.ValueSpec:
				name = s.Names[0].Name
			}
			if len(x.Specs) > 1 {
				name += fmt.Sprintf(" (+%d)", len(x.Specs)-1)
			}
		}
		fmt.Printf("%d-%d %s\n", start, end, name)
	}
}
