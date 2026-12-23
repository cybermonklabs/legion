package testtmp

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var exceptions = map[string]string{
	"internal/testtmp": "this package, where both shapes belong: Place reads os.TempDir and makes the directory " +
		"itself, naming /tmp when it falls back, and Dir calls it, so that no other test has to; its own tests make " +
		"their bases under /tmp",
}

func TestNoTestFilePlacesATemporaryDirectoryOfItsOwn(t *testing.T) {
	offences := placements(t, "../..")
	if len(offences) == 0 {
		return
	}
	t.Fatalf("call sites that place a temporary directory of their own (%d):\n\t%s\n"+
		"take the directory from testtmp.Dir(t, longest), or the socket path from testtmp.Socket(t, name): it measures "+
		"the path against the %d bytes a unix socket path holds and falls back to %s for that length alone, saying so "+
		"(docs/testing/unix-sockets-in-go-tests.md, \"Unix sockets in Go tests\")",
		len(offences), strings.Join(offences, "\n\t"), maxSocketPath(runtime.GOOS), fallbackBase)
}

func placements(t *testing.T, root string) []string {
	t.Helper()
	var offences []string
	read := 0
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		relative = filepath.ToSlash(relative)
		reason, excepted := exceptions[relative]
		if entry.IsDir() {
			if name := entry.Name(); name == "node_modules" || name == "vendor" || (strings.HasPrefix(name, ".") && path != root) {
				return filepath.SkipDir
			}
			if excepted {
				t.Logf("not read: %s (%s)", relative, reason)
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		if excepted {
			t.Logf("not read: %s (%s)", relative, reason)
			return nil
		}
		read++
		offences = append(offences, placementsInFile(t, path, relative)...)
		return nil
	})
	if err != nil {
		t.Fatalf("read the module's test files: %v", err)
	}
	if read == 0 {
		t.Fatalf("read no test file under %s: a check that reads nothing cannot fail", root)
	}
	slices.Sort(offences)
	return offences
}

func placementsInFile(t *testing.T, path, relative string) []string {
	t.Helper()
	source, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", relative, err)
	}
	if !bytes.Contains(source, []byte("TempDir")) && !bytes.Contains(source, []byte("MkdirTemp")) {
		return nil
	}
	files := token.NewFileSet()
	parsed, err := parser.ParseFile(files, path, source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", relative, err)
	}
	var found []string
	ast.Inspect(parsed, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		pkg, ok := selector.X.(*ast.Ident)
		if !ok || pkg.Name != "os" {
			return true
		}
		at := relative + ":" + strconv.Itoa(files.Position(call.Pos()).Line)
		switch selector.Sel.Name {
		case "TempDir":
			found = append(found, at+": os.TempDir()")
		case "MkdirTemp":
			if len(call.Args) == 0 {
				return true
			}
			literal, ok := call.Args[0].(*ast.BasicLit)
			if !ok || literal.Kind != token.STRING {
				return true
			}
			if dir, err := strconv.Unquote(literal.Value); err != nil || dir == "" {
				return true
			}
			found = append(found, at+": os.MkdirTemp("+literal.Value+", …)")
		}
		return true
	})
	return found
}
