package main

import (
	"strings"
	"testing"
)

func TestRouteAdapterRefusesUpperServerState(t *testing.T) {
	const source = `package api

type serverRouteState struct { openAPI int; value int }
type server struct { serverRouteState }
type routeRow struct { Handler func() int }
func declareRow(bind func(*server) routeRow) int { return 0 }

func (s *server) document() int { return s.openAPI }
func (s *server) readDocument() int { return s.document() }
func (s *server) readValue() int { return s.value }

var unsafeRoute = declareRow(func(s *server) routeRow { return routeRow{Handler: s.document} })
var indirectRoute = declareRow(func(s *server) routeRow { return routeRow{Handler: s.readDocument} })
var safeRoute = declareRow(func(s *server) routeRow { return routeRow{Handler: s.readValue} })
`
	p, fset := loadMoveFixture(t, moveFixturePath, source)
	upper := splitUpperServerState(p)
	dest := map[*decl]string{}
	for _, d := range p.decls {
		dest[d] = "api"
		switch d.name() {
		case "server", "serverRouteState", "routeRow", "declareRow":
			dest[d] = "core"
		}
	}
	rw, err := newRewrite(p, fset, dest)
	if err != nil {
		t.Fatal(err)
	}
	rw.upper = upper
	for _, name := range []string{"unsafeRoute", "indirectRoute"} {
		if _, err := rw.fragment(moveFixtureDecl(t, p, name), "api"); err == nil || !strings.Contains(err.Error(), "would discard upper server state openAPI") {
			t.Errorf("%s: got %v, want refusal to adapt a method that reads OpenAPI state", name, err)
		}
	}
	if _, err := rw.fragment(moveFixtureDecl(t, p, "safeRoute"), "api"); err != nil {
		t.Fatalf("an upper method reading only shared state must still adapt: %v", err)
	}
}
