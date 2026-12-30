package main

import (
	"bytes"
	"errors"
	"go/ast"
	"go/printer"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const refusalFixtureImport = "github.com/sjawhar/envoy/internal/dispatch/apirefusal"

func checkRefusalFixture(t *testing.T, l *loader, path string, imports types.Importer, sources ...string) *pkg {
	t.Helper()
	var files []*file
	for _, source := range sources {
		f, err := l.parse("fixture.go", []byte(source))
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	p, errs := l.check(path, files, imports)
	if len(errs) != 0 {
		t.Fatalf("type-check %s: %v", path, errors.Join(errs...))
	}
	p.collect()
	return p
}

func TestRefusalForwardsFollowsDeclarations(t *testing.T) {
	const source = `package core

import frames "github.com/sjawhar/envoy/internal/dispatch/apirefusal"

type Server struct{}
type AskKit struct{}
var apirefusal int

func (*Server) stayMethod() {}
func (Server) moveMethod() {}
func (AskKit) refuse() {}
func WriteBody() {}
func writeNodeRefusal() {}

func init() {
	frames.Forwards(writeNodeRefusal, (*Server).stayMethod, AskKit.refuse, (*Server).moveMethod)
}

func init() { frames.Forwards(WriteBody) }
`
	l := &loader{fset: token.NewFileSet()}
	refusal, _ := loadMoveFixture(t, refusalFixtureImport, "package apirefusal; func Forwards(...any) {}")
	imports := fixtureImporter{refusalFixtureImport: refusal.types}
	p := checkRefusalFixture(t, l, moveFixturePath+"/core", imports, source)
	rw := &rewriter{p: p, fset: l.fset, dest: map[*decl]string{}, names: map[types.Object]string{}}
	for _, d := range p.decls {
		rw.dest[d] = "core"
		switch d.name() {
		case "Server.moveMethod", "writeNodeRefusal":
			rw.dest[d] = "search/searchkit"
		case "AskKit", "AskKit.refuse":
			rw.dest[d] = "core/documents"
		case "init":
			if !p.isRefusalForwardList(d) {
				t.Fatalf("did not recognize the aliased registration at %s", l.fset.Position(d.node.Pos()))
			}
		}
	}
	rw.names[p.types.Scope().Lookup("AskKit")] = "DocumentAskKit"
	for from, to := range map[string]string{
		"Server.moveMethod": "MovedMethod",
		"AskKit.refuse":     "RefuseForAPI",
		"writeNodeRefusal":  "WriteNodeRefusal",
	} {
		fn := moveFixtureDecl(t, p, from).node.(*ast.FuncDecl)
		rw.names[p.info.Defs[fn.Name]] = to
	}
	api := t.TempDir()
	root := filepath.Join(api, "core")
	out := fileChanges{}
	if err := rw.addRefusalForwards(root, out); err != nil {
		t.Fatal(err)
	}
	if len(out) != 3 {
		t.Fatalf("generated %d files, want one for each of the 3 destinations: %v", len(out), sorted(out))
	}
	for _, want := range []struct {
		dir     string
		members string
		args    []string
	}{
		{"core", "package core; type Server struct{}; var apirefusal int; func (*Server) stayMethod() {}; func WriteBody() {}", []string{"(*Server).stayMethod", "WriteBody"}},
		{"core/documents", "package documents; type DocumentAskKit struct{}; func (DocumentAskKit) RefuseForAPI() {}", []string{"DocumentAskKit.RefuseForAPI"}},
		{"search/searchkit", "package searchkit; type Server struct{}; func (Server) MovedMethod() {}; func WriteNodeRefusal() {}", []string{"WriteNodeRefusal", "(*Server).MovedMethod"}},
	} {
		t.Run(want.dir, func(t *testing.T) {
			var generated []byte
			for name, content := range out {
				if filepath.Dir(name) == filepath.Join(api, want.dir) {
					generated = content
				}
			}
			if len(generated) == 0 {
				t.Fatal("no generated file in the destination directory")
			}
			moved := checkRefusalFixture(t, l, moveFixturePath+"/"+want.dir, imports, string(generated), want.members)
			var lists []*decl
			for _, d := range moved.decls {
				if d.kind == "init" {
					lists = append(lists, d)
				}
			}
			if len(lists) != 1 {
				t.Fatalf("generated %d init functions, want 1", len(lists))
			}
			fn := lists[0].node.(*ast.FuncDecl)
			if len(fn.Body.List) != 1 {
				t.Fatalf("generated %d statements in init, want 1", len(fn.Body.List))
			}
			call, ok := fn.Body.List[0].(*ast.ExprStmt)
			if !ok {
				t.Fatalf("generated statement %T, want a call", fn.Body.List[0])
			}
			args, ok := call.X.(*ast.CallExpr)
			if !ok {
				t.Fatalf("generated expression %T, want a call", call.X)
			}
			var got []string
			for _, arg := range args.Args {
				var text bytes.Buffer
				if err := printer.Fprint(&text, l.fset, arg); err != nil {
					t.Fatal(err)
				}
				got = append(got, text.String())
			}
			if !slices.Equal(got, want.args) {
				t.Errorf("registered %q, want %q", got, want.args)
			}
		})
	}
}

func TestRefusalForwardsRequiresTheExactPackageAndCoreSource(t *testing.T) {
	const otherPath = "example.com/fixture/apirefusal"
	for _, tt := range []struct {
		path       string
		importPath string
		pkg        string
	}{
		{moveFixturePath + "/core", otherPath, "core"},
		{moveFixturePath, refusalFixtureImport, "api"},
	} {
		t.Run(tt.path, func(t *testing.T) {
			l := &loader{fset: token.NewFileSet()}
			refusal, _ := loadMoveFixture(t, tt.importPath, "package apirefusal; func Forwards(...any) {}")
			source := "package " + tt.pkg + `; import "` + tt.importPath + `"; func init() { apirefusal.Forwards(write) }; func write() {}`
			p := checkRefusalFixture(t, l, tt.path, fixtureImporter{tt.importPath: refusal.types}, source)
			if p.isRefusalForwardList(moveFixtureDecl(t, p, "init")) {
				t.Fatal("rewriter would remove an init outside the core refusal split")
			}
			rw := &rewriter{p: p, fset: l.fset}
			out := fileChanges{}
			if err := rw.addRefusalForwards(t.TempDir(), out); err != nil || len(out) != 0 {
				t.Fatalf("staged changes %v, error %v", sorted(out), err)
			}
		})
	}
}

func TestRefusalForwardsRefusesUnsupportedInit(t *testing.T) {
	for _, tt := range []struct {
		name       string
		body       string
		recognized bool
		diagnostic string
	}{
		{"side effect", "frames.Forwards(WriteBody); sideEffect()", false, "only statement"},
		{"bound method", "frames.Forwards(WriteBody, (&Server{}).write)", true, "method expression"},
		{"variadic expansion", "frames.Forwards([]any{WriteBody}...)", true, "variadic"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			l := &loader{fset: token.NewFileSet()}
			refusal, _ := loadMoveFixture(t, refusalFixtureImport, "package apirefusal; func Forwards(...any) {}")
			source := `package core
import frames "github.com/sjawhar/envoy/internal/dispatch/apirefusal"
var count int
func sideEffect() { count++ }
func WriteBody() {}
type Server struct{}
func (*Server) write() {}
func init() { ` + tt.body + ` }
`
			p := checkRefusalFixture(t, l, moveFixturePath+"/core", fixtureImporter{refusalFixtureImport: refusal.types}, source)
			if got := p.isRefusalForwardList(moveFixtureDecl(t, p, "init")); got != tt.recognized {
				t.Errorf("recognized init = %t, want %t", got, tt.recognized)
			}
			rw := &rewriter{p: p, fset: l.fset, dest: map[*decl]string{moveFixtureDecl(t, p, "WriteBody"): "core"}}
			out := fileChanges{}
			err := rw.addRefusalForwards(t.TempDir(), out)
			if err == nil || !strings.Contains(err.Error(), "fixture.go:8:") || !strings.Contains(err.Error(), tt.diagnostic) {
				t.Errorf("error = %v, want source position and %q", err, tt.diagnostic)
			}
			if len(out) != 0 {
				t.Errorf("unsupported init staged changes: %v", sorted(out))
			}
		})
	}
}
