package main

import (
	"go/ast"
	"go/build"
	"go/types"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const coreImporterFixturePath = "example.com/coremove/internal/dispatch/api/core"

const coreImporterFixtureSource = `package core

type Server struct{}
func (*Server) Read() int { return 1 }
func Other() int { return 2 }
`

func coreImporterFixture(t *testing.T, files map[string]string) (*rewriter, string, string) {
	t.Helper()
	t.Setenv("GOWORK", "off")
	dir := t.TempDir()
	coreDir := "internal/dispatch/api/core"
	files[coreDir+"/core.go"] = coreImporterFixtureSource
	files["go.mod"] = "module example.com/coremove\n\ngo 1.24\n"
	for name, source := range files {
		filename := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(filename), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filename, []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p, fset := loadMoveFixture(t, coreImporterFixturePath, coreImporterFixtureSource)
	dest := map[*decl]string{}
	names := map[types.Object]string{}
	for _, d := range p.decls {
		switch d.name() {
		case "Server.Read":
			dest[d] = "core/documents"
			names[p.info.Defs[d.node.(*ast.FuncDecl).Name]] = "ReadDocument"
		case "Other":
			dest[d] = "core/documents"
			names[p.info.Defs[d.node.(*ast.FuncDecl).Name]] = "ReadOther"
		default:
			dest[d] = "core"
		}
	}
	return &rewriter{p: p, fset: fset, ctx: build.Default, dest: dest, names: names}, filepath.Join(dir, coreDir), dir
}

func TestRewriteCoreImportersUsesTypedReceiverPath(t *testing.T) {
	const caller = `package caller
import old "example.com/coremove/internal/dispatch/api/core"
type outer struct { *old.Server }
type nested struct { *outer }
type other struct{}
func (other) Read() int { return 9 }
func calls(s *old.Server, v old.Server, n *nested, x other) int {
    documents := s.Read
    return documents() + v.Read() + n.Read() + x.Read() + old.Other()
}
`
	rw, root, dir := coreImporterFixture(t, map[string]string{"internal/caller/caller.go": caller})
	out := fileChanges{}
	if err := rw.rewriteCoreImporters(root, out); err != nil {
		t.Fatal(err)
	}
	updated := string(out[filepath.Join(dir, "internal/caller/caller.go")])
	for _, want := range []string{
		`old "example.com/coremove/internal/dispatch/api/core"`,
		`apiMoveDocuments "example.com/coremove/internal/dispatch/api/core/documents"`,
		`documents := (&apiMoveDocuments.Server{Server: s}).ReadDocument`,
		`(&apiMoveDocuments.Server{Server: &v}).ReadDocument()`,
		`(&apiMoveDocuments.Server{Server: n.outer.Server}).ReadDocument()`,
		`x.Read() + apiMoveDocuments.ReadOther()`,
	} {
		if !strings.Contains(updated, want) {
			t.Errorf("rewrite does not contain %q\n%s", want, updated)
		}
	}
}

func TestRewriteCoreImportersFollowsIndirectImportsInTests(t *testing.T) {
	const caller = `package caller
import "example.com/coremove/internal/wrapper"
var _ = wrapper.New().Read()
`
	for _, pkg := range []string{"caller", "caller_test"} {
		t.Run(pkg, func(t *testing.T) {
			wrapper := `package wrapper
import "example.com/coremove/internal/dispatch/api/core"
type Server struct { *core.Server }
func New() *Server { return nil }
`
			rw, root, dir := coreImporterFixture(t, map[string]string{
				"internal/caller/regular.go":     "package caller\n",
				"internal/caller/caller_test.go": strings.Replace(caller, "package caller", "package "+pkg, 1),
				"internal/wrapper/wrapper.go":    wrapper,
			})
			out := fileChanges{}
			if err := rw.rewriteCoreImporters(root, out); err != nil {
				t.Fatal(err)
			}
			updated := string(out[filepath.Join(dir, "internal/caller/caller_test.go")])
			if want := `(&documents.Server{Server: wrapper.New().Server}).ReadDocument()`; !strings.Contains(updated, want) {
				t.Errorf("rewrite does not contain %q\n%s", want, updated)
			}
		})
	}
}

func TestRewriteCoreImportersDiagnosesUnsupportedReferences(t *testing.T) {
	for _, tc := range []struct {
		name   string
		caller string
		want   string
	}{
		{
			name: "method expression",
			caller: `package caller
import "example.com/coremove/internal/dispatch/api/core"
var _ = (*core.Server).Read
`,
			want: "method expression",
		},
		{
			name: "shadowed existing destination import",
			caller: `package caller
import "example.com/coremove/internal/dispatch/api/core"
import docs "example.com/coremove/internal/dispatch/api/core/documents"
var _ = docs.Limit
func f(s *core.Server, docs int) int { return s.Read() + docs }
`,
			want: `import name "docs" is shadowed`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rw, root, _ := coreImporterFixture(t, map[string]string{
				"internal/caller/caller.go":                           tc.caller,
				"internal/dispatch/api/core/documents/destination.go": "package documents\nconst Limit = 3\n",
			})
			out := fileChanges{}
			err := rw.rewriteCoreImporters(root, out)
			if err == nil || !strings.Contains(err.Error(), "caller.go:") || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("rewrite error = %v, want a caller position and %q", err, tc.want)
			}
			if len(out) != 0 {
				t.Errorf("refused rewrite changed files: %v", out)
			}
		})
	}
}

func TestRewriteCoreImportersPreservesMergedDestinationDeclarations(t *testing.T) {
	const caller = `package documents

import "example.com/coremove/internal/dispatch/api/core"

var Seen = core.Other()
`
	const staged = `package documents

import "example.com/coremove/internal/dispatch/api/core"

var Seen = core.Other()

func ReadOther() int { return 2 }

var keptCore *core.Server
`
	const filename = "internal/dispatch/api/core/documents/destination.go"
	rw, root, dir := coreImporterFixture(t, map[string]string{filename: caller})
	path := filepath.Join(dir, filename)
	out := fileChanges{path: []byte(staged)}
	if err := rw.rewriteCoreImporters(root, out); err != nil {
		t.Fatal(err)
	}
	updated := string(out[path])
	for _, want := range []string{
		`var Seen = ReadOther()`, `func ReadOther() int { return 2 }`, `var keptCore *core.Server`,
		`import "example.com/coremove/internal/dispatch/api/core"`,
	} {
		if !strings.Contains(updated, want) {
			t.Errorf("rewrite does not contain %q\n%s", want, updated)
		}
	}
}
