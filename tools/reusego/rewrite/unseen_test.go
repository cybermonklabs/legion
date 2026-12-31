package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"testing"
)

// TestADeclarationsUnseenOperationsAreItsOwnCalls reads the kinds off real declarations, with the
// imports a file gives them: a package renamed, a package reached by the last element of its path,
// and a name that only looks like a package.
func TestADeclarationsUnseenOperationsAreItsOwnCalls(t *testing.T) {
	source := `package p

import (
	"fmt"
	"net"
	"net/http"
	"os"
	run "os/exec"

	"golang.org/x/sys/unix"
)

func Clean() string { return fmt.Sprint("h", "1") }

func Names() string { return fmt.Sprint(net.JoinHostPort("h", "1")) }

func Holds() *http.Client { return http.DefaultClient }

func Through() (net.Conn, error) { return (&net.Dialer{}).Dial("tcp", "h:1") }

func Reads() ([]byte, error) { return os.ReadFile("a") }

func Environment() []string { return os.Environ() }

func Starts() error { return run.Command("true").Run() }

func Locks(fd int) error { return unix.Flock(fd, unix.LOCK_EX) }

func Dials() (net.Conn, error) { return net.Dial("tcp", "h:1") }

func Shadowed(os struct{ Environ func() []string }) []string { return os.Environ() }

var Literal = func() ([]byte, error) { return os.ReadFile("b") }

var Unseen = func() []string { return os.Environ() }
`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "p.go", source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"Clean": nil,
		// A declaration that names a network package at all is read as dialling, because the
		// call can be on a value it holds and no reading of one declaration resolves that.
		"Names":       {UnseenDial},
		"Holds":       {UnseenDial},
		"Through":     {UnseenDial},
		"Reads":       nil,
		"Environment": {UnseenOS},
		"Starts":      {UnseenProgram},
		"Locks":       {UnseenSyscall},
		"Dials":       {UnseenDial},
		// A parameter of the same spelling as a package is read as the package: the classifier
		// over-counts rather than missing one, so a record is incomplete and never short.
		"Shadowed": {UnseenOS},
		"Literal":  nil,
		"Unseen":   {UnseenOS},
	}
	found := map[string]bool{}
	for _, decl := range file.Decls {
		name := topLevelName(decl)
		if name == "" {
			continue
		}
		expected, known := want[name]
		if !known {
			t.Errorf("the source declares %s, and the table does not name it", name)
			continue
		}
		found[name] = true
		if got := unseenOf(file, decl); !slices.Equal(got, expected) {
			t.Errorf("%s makes %v, want %v", name, got, expected)
		}
	}
	for name := range want {
		if !found[name] {
			t.Errorf("the table names %s, and the source declares no such thing", name)
		}
	}
}

// topLevelName is the name of a function declaration, or of the first variable of a var declaration.
func topLevelName(decl ast.Decl) string {
	switch d := decl.(type) {
	case *ast.FuncDecl:
		if d.Recv == nil {
			return d.Name.Name
		}
	case *ast.GenDecl:
		if d.Tok == token.VAR {
			if spec, ok := d.Specs[0].(*ast.ValueSpec); ok {
				return spec.Names[0].Name
			}
		}
	}
	return ""
}
