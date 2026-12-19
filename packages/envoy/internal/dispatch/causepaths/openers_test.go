package causepaths

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The held catch-all is derived from the code that opens held transactions. Every such opener
// must remain recognizable after the store's plumbing frames are skipped: adding or renaming one
// without updating the shared table must not silently send its long transactions to the census.
func TestEverySourceOpenerOfAHeldTransactionIsClassifiedOutsideTheCensus(t *testing.T) {
	t.Parallel()
	count := 0
	err := filepath.WalkDir("..", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		if filepath.Base(filepath.Dir(path)) == "store" {
			switch filepath.Base(path) {
			case "hold.go", "pool.go", "session_lock.go":
				return nil // The watch skips these store plumbing frames.
			}
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !bytes.Contains(src, []byte("eginHolding")) && !bytes.Contains(src, []byte("RunHolding")) {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, src, 0)
		if err != nil {
			return err
		}
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Body == nil {
				continue
			}
			opens := false
			ast.Inspect(function.Body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				selector, ok := call.Fun.(*ast.SelectorExpr)
				if ok {
					switch selector.Sel.Name {
					case "BeginHolding", "BeginHoldingAndLock", "RunHolding", "beginHolding", "beginHoldingAndLock":
						opens = true
					}
				}
				return true
			})
			if !opens {
				continue
			}
			count++
			name := "dispatch/" + file.Name.Name + "."
			if function.Recv != nil {
				receiver := function.Recv.List[0].Type
				if pointer, ok := receiver.(*ast.StarExpr); ok {
					receiver = pointer.X
				}
				if ident, ok := receiver.(*ast.Ident); ok {
					name += "(*" + ident.Name + ")."
				} else {
					t.Errorf("%s: %s has a receiver the opener guard does not read", path, function.Name.Name)
					continue
				}
			}
			name += function.Name.Name
			if got := Classify(name + " " + filepath.Base(path) + ":1"); got.Role == Census {
				t.Errorf("%s: held opener %s falls to the census; update the shared table's opening frames", path, name)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if count == 0 {
		t.Fatal("no held opener was read from the source tree")
	}
}
