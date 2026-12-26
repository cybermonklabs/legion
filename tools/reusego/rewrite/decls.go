package main

import (
	"go/ast"
	"go/token"
	"slices"
	"strconv"
	"strings"
)

// counters count the declarations of a file whose identity is their place among their own kind in
// it rather than their name.
type counters struct {
	init int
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
