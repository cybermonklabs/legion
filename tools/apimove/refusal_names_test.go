package main

import (
	"go/ast"
	"go/constant"
	"slices"
	"testing"
)

func TestMovePreservesRefusalSiteWriterFrames(t *testing.T) {
	const source = `package api

type server struct{}

func renderCode() {}
func writeVersionedError() {}
func WriteError() {}
func writeError() {}
func writeErrorAt() {}
func refusalPair() {}
func (*server) writeHandlerError() {}

func refusalSite(frame struct{ Function string }, route string) bool {
	switch route {
	case "writeError":
		return false
	}
	switch frame.Function[0:] {
	case "renderCode", "writeVersionedError", "writeError", "writeErrorAt", "refusalPair", "writeHandlerError":
		return true
	}
	return false
}

func handler(s *server) {
	writeVersionedError()
	writeError()
	refusalPair()
	s.writeHandlerError()
}
`
	p, fset := loadMoveFixture(t, moveFixturePath, source)
	dest := make(map[*decl]string, len(p.decls))
	for _, d := range p.decls {
		dest[d] = "core"
		if d.name() == "handler" {
			dest[d] = "api"
		}
	}
	rw, err := newRewrite(p, fset, dest)
	if err != nil {
		t.Fatal(err)
	}
	var parts []renderedDecl
	for _, d := range p.decls {
		if dest[d] == "core" {
			part, err := rw.fragment(d, dest[d])
			if err != nil {
				t.Fatal(err)
			}
			parts = append(parts, part)
		}
	}
	out, err := renderFile(fset, p.files[0], "core", parts)
	if err != nil {
		t.Fatal(err)
	}
	moved, _ := loadMoveFixture(t, moveFixturePath+"/core", string(out))
	var cases []string
	ast.Inspect(moveFixtureDecl(t, moved, "refusalSite").node, func(node ast.Node) bool {
		if clause, ok := node.(*ast.CaseClause); ok {
			for _, expr := range clause.List {
				cases = append(cases, constant.StringVal(moved.info.Types[expr].Value))
			}
		}
		return true
	})
	want := []string{"writeError", "renderCode", "WriteVersionedError", "WriteErrorForAPI", "writeErrorAt", "RefusalPair", "WriteHandlerError"}
	if !slices.Equal(cases, want) {
		t.Errorf("moved refusalSite switch cases = %q, want %q", cases, want)
	}
}
