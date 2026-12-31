package main

import (
	"go/build"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestStayingMethodHiddenInTheNewPackage covers a method that stays in core under a name that the
// Server of another package has: a method that moves there would call the other one.
func TestStayingMethodHiddenInTheNewPackage(t *testing.T) {
	tree := newFixtureTree(t)
	p := tree.add(t, "internal/dispatch/api/core", `package core

type Server struct{ Limit int }

func (s *Server) Keep() int { return 1 }

func (s *Server) Moved() int { return 10*s.Keep() + s.Limit }
`)
	tree.add(t, "internal/dispatch/api/documents", `package documents

import "example.com/fixture/internal/dispatch/api/core"

type Server struct{ *core.Server }

func (s *Server) Keep() int { return 2 }
`)
	_, err := newRewrite(p, tree.fset, map[*decl]string{
		moveFixtureDecl(t, p, "Server"): "core", moveFixtureDecl(t, p, "Server.Keep"): "core", moveFixtureDecl(t, p, "Server.Moved"): "documents",
	})
	if err == nil || !strings.Contains(err.Error(), "the documents Server that embeds core.Server has a method or field Keep") {
		t.Errorf("a method moved beside another Keep than the one it calls: err = %v", err)
	}
}

// TestMovedMethodKeepsItsReceiver covers a method that sets its receiver, which in its new package
// would set the core.Server of its caller's Server.
func TestMovedMethodKeepsItsReceiver(t *testing.T) {
	for name, body := range map[string]string{"assigned": "s = other; return s.N", "address": "at := &s; return (*at).N"} {
		t.Run(name, func(t *testing.T) {
			tree := newFixtureTree(t)
			p := tree.add(t, "internal/dispatch/api/core", "package core\n\ntype Server struct{ N int }\n\nfunc (s *Server) Moved(other *Server) int { "+body+" }\n")
			rw, err := newRewrite(p, tree.fset, map[*decl]string{moveFixtureDecl(t, p, "Server"): "core", moveFixtureDecl(t, p, "Server.Moved"): "documents"})
			if err != nil {
				t.Fatalf("plan rewrites: %v", err)
			}
			rw.ctx = build.Default
			if _, err := rw.prepare(p.apiDir()); err == nil || !strings.Contains(err.Error(), "it assigns its receiver s or takes its address") {
				t.Errorf("the move took it: err = %v", err)
			}
		})
	}
}

// TestMoveNamesWhatNoCompilerSees covers an interface that the old server no longer meets, and
// registrations that no package of the server imports.
func TestMoveNamesWhatNoCompilerSees(t *testing.T) {
	tree := newFixtureTree(t)
	p := tree.add(t, "internal/dispatch/api/core", `package core

type Server struct{ N int }

func (s *Server) Read() int { return s.N }

func (s *Server) Stays() int { return s.N }

type judge interface{ Judge() }

type strict struct{}

func (strict) Judge() {}

func DeclareJudge(name string) bool { return name != "" }

var _ = DeclareJudge("reached")

var _ = DeclareJudge("lost")

var _ judge = judge(strict{})

func init() { DeclareJudge("started") }
`)
	source := filepath.Join(tree.dir, "tool", "tool.go")
	if err := os.MkdirAll(filepath.Dir(source), 0o755); err != nil {
		t.Fatal(err)
	}
	const tool = "//go:build elsewhere\n\npackage tool\n\nfunc Reads(v any) bool { _, ok := v.(interface{ Read() int }); return ok }\n\ntype other interface{ Stays() int }\n"
	if err := os.WriteFile(source, []byte(tool), 0o644); err != nil {
		t.Fatal(err)
	}
	dest := map[*decl]string{}
	places := []string{"graph", "asks", "asks", "asks"} // the three blank variables and init
	for _, d := range p.decls {
		dest[d] = "core"
		switch {
		case d.name() == "Server.Read":
			dest[d] = "graph"
		case d.name() == "_" || d.kind == "init":
			dest[d], places = places[0], places[1:]
		}
	}
	if len(places) != 0 {
		t.Fatalf("the fixture has %d declarations fewer than the test places", len(places))
	}
	rw, err := newRewrite(p, tree.fset, dest)
	if err != nil {
		t.Fatalf("plan rewrites: %v", err)
	}
	interfaces, err := rw.interfacesOfMovedMethods(tree.dir)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"interface with the name of a server method that moves: " + source + ":5: Read"}; !slices.Equal(interfaces, want) {
		t.Errorf("interfaces = %q, want %q", interfaces, want)
	}
	api := p.apiPath()
	lost := rw.lostRegistrations(map[string][]string{api: {api + "/allroutes"}, api + "/allroutes": {api + "/graph"}, api + "/asks": {api + "/core"}})
	if want := []string{
		"registration in a package that the server does not import: fixture.go:19 (_) goes to " + api + "/asks",
		"registration in a package that the server does not import: fixture.go:23 (init) goes to " + api + "/asks",
	}; !slices.Equal(lost, want) {
		t.Errorf("lost registrations = %q, want %q", lost, want)
	}
}
