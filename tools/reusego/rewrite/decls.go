package main

import (
	"go/ast"
	"go/token"
	"slices"
	"strconv"
	"strings"
)

// coded is one top-level declaration that holds code a test can run: what names it, or the reason
// nothing marks it, and the bodies that its code is in.
type coded struct {
	decl   ast.Decl
	name   string
	id     string
	reason string
	above  token.Pos
	bodies []*ast.BlockStmt
}

// codedDecls returns every declaration of a file that holds code a test can run, in source order.
//
// Go holds statements in two places that are not statements themselves: the body of a function
// declaration and the body of a function literal. A literal is an expression, and at the top level
// only a variable's initializer holds one that can ever run, because the compiler works out what a
// constant or a type holds and runs none of it. So each body belongs to one function or to one
// variable. A literal belongs to the declaration it is written in and not to whatever calls it, so
// each literal marks that declaration as it runs: a test can run a literal that another test, or
// the start of the process, left in a variable.
//
// The rest of an initializer runs once, before any test, and marks nothing.
func codedDecls(s *source) []coded {
	var all []coded
	var count counters
	above := s.file.Name.End()
	for _, d := range s.file.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			id, reason := identity(s.pkg.path, s.base, d, &count)
			if reason == "" {
				reason = refusal(s, d, above)
			}
			all = append(all, coded{decl: d, name: declName(d), id: id, reason: reason, above: above, bodies: bodiesIn(d)})
		case *ast.GenDecl:
			if d.Tok != token.VAR {
				break
			}
			for _, spec := range d.Specs {
				all = append(all, codedVars(s, spec.(*ast.ValueSpec), above, &count)...)
				above = spec.End()
			}
		}
		above = d.End()
	}
	return all
}

// codedVars returns the variables of one specification whose initializers hold a literal. Where one
// call gives several variables their values, its literals belong to the first of them.
func codedVars(s *source, spec *ast.ValueSpec, above token.Pos, count *counters) []coded {
	var all []coded
	for i, name := range spec.Names {
		id := s.pkg.path + "." + name.Name
		if name.Name == "_" {
			id = s.pkg.path + "._#" + s.base + "#" + strconv.Itoa(count.blank)
			count.blank++
		}
		if i >= len(spec.Values) {
			continue
		}
		if bodies := bodiesIn(spec.Values[i]); len(bodies) > 0 {
			decl := &ast.GenDecl{TokPos: spec.Pos(), Tok: token.VAR, Specs: []ast.Spec{spec}}
			all = append(all, coded{decl: decl, name: name.Name, id: id, above: above, bodies: bodies})
		}
	}
	return all
}

func bodiesIn(node ast.Node) []*ast.BlockStmt {
	var bodies []*ast.BlockStmt
	ast.Inspect(node, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncDecl:
			if n.Body != nil {
				bodies = append(bodies, n.Body)
			}
		case *ast.FuncLit:
			bodies = append(bodies, n.Body)
		}
		return true
	})
	return bodies
}

// counters count the declarations of a file whose identity is their place among their own kind in
// it rather than their name.
type counters struct {
	init, blank int
}

// blankReason is the reason a declaration named _ has no identity: nothing can call it, so its
// absence from a package's table is no hole in the record.
const blankReason = "blank"

// identity returns the string that names a declaration wherever a run of it is read, and the reason
// a declaration has none. A function named _ gets none: it can never be called, and _#<file>#<n> is
// the identity of the blank variables of that file.
func identity(importPath, base string, fn *ast.FuncDecl, count *counters) (id, reason string) {
	name := fn.Name.Name
	switch {
	case fn.Recv != nil:
		receiver := receiverName(fn.Recv)
		if receiver == "" {
			return "", "the receiver names no type"
		}
		if name == "_" {
			return "", blankReason
		}
		return importPath + ".(" + receiver + ")." + name, ""
	case name == "init":
		id = importPath + ".init#" + base + "#" + strconv.Itoa(count.init)
		count.init++
	case name == "_":
		return "", blankReason
	default:
		id = importPath + "." + name
	}
	return id, ""
}

func receiverName(recv *ast.FieldList) string {
	if len(recv.List) != 1 {
		return ""
	}
	t := recv.List[0].Type
	for {
		switch e := t.(type) {
		case *ast.ParenExpr:
			t = e.X
		case *ast.StarExpr:
			t = e.X
		case *ast.IndexExpr:
			t = e.X
		case *ast.IndexListExpr:
			t = e.X
		case *ast.Ident:
			return e.Name
		default:
			return ""
		}
	}
}

func declName(fn *ast.FuncDecl) string {
	if fn.Recv == nil {
		return fn.Name.Name
	}
	return "(" + receiverName(fn.Recv) + ")." + fn.Name.Name
}

var refusedPragmas = []string{
	"//go:cgo_unsafe_args",
	"//go:linkname",
	"//go:linknamestd",
	"//go:noescape",
	"//go:norace",
	"//go:nosplit",
	"//go:nowritebarrier",
	"//go:nowritebarrierrec",
	"//go:systemstack",
	"//go:uintptrescapes",
	"//go:uintptrkeepalive",
	"//go:yeswritebarrierrec",
}

func refusal(s *source, fn *ast.FuncDecl, above token.Pos) string {
	if fn.Body == nil {
		return "no body"
	}
	for _, group := range s.file.Comments {
		if group.Pos() < above || group.Pos() > fn.Pos() {
			continue
		}
		for _, c := range group.List {
			if verb, _, _ := strings.Cut(c.Text, " "); slices.Contains(refusedPragmas, verb) {
				return verb
			}
		}
	}
	if fn.Recv == nil && s.pkg.linknamed[fn.Name.Name] {
		return "//go:linkname"
	}
	return ""
}

func linknames(sources []*source) map[string]bool {
	names := map[string]bool{}
	for _, s := range sources {
		for _, group := range s.file.Comments {
			for _, c := range group.List {
				fields := strings.Fields(c.Text)
				if len(fields) > 1 && (fields[0] == "//go:linkname" || fields[0] == "//go:linknamestd") {
					names[fields[1]] = true
				}
			}
		}
	}
	return names
}
