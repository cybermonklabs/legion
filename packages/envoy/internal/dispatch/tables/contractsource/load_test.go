package contractsource

import (
	"context"
	"fmt"
	"go/ast"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testwait"
)

const sampleRevision = "0123456789abcdef0123456789abcdef01234567"

var fixtureRoot string

func TestMain(m *testing.M) {
	root, err := os.MkdirTemp("", "contractsource-fixtures-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fixtureRoot = root
	code := testwait.Run(m)
	if err := os.RemoveAll(root); err != nil {
		fmt.Fprintln(os.Stderr, err)
		code = 1
	}
	os.Exit(code)
}

func writeFixtureModule(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	if err := writeFixtureFiles(root, files); err != nil {
		t.Fatal(err)
	}
	return root
}

func writeFixtureFiles(root string, files map[string]string) error {
	for name, body := range files {
		full := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func copyFixtureTree(from, to string) error {
	return filepath.WalkDir(from, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		target := filepath.Join(to, rel)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, content, 0o644)
	})
}

func loadFixtureProgram(root string, patterns ...string) (*Program, error) {
	return Load(context.Background(), root, sampleRevision, BuildSelection{
		GOOS: "linux", GOARCH: "amd64", Patterns: patterns,
	})
}

func TestLoadBindsItsInputsAndBuildsSSA(t *testing.T) {
	root := writeFixtureModule(t, map[string]string{
		"go.mod":         "module example.com/older\n\ngo 1.27\n",
		"read/read.go":   "package read\n\nfunc Query() string { return \"select id from entries\" }\n",
		"read/query.sql": "select label from entries\n",
	})
	program, err := Load(context.Background(), root, sampleRevision, BuildSelection{GOOS: "linux", GOARCH: "amd64"})
	if err != nil {
		t.Fatal(err)
	}
	if program.SSA == nil || len(program.Packages) != 1 || len(program.SourcePackages) != 1 {
		t.Fatalf("loaded SSA program = %+v; want one built package", program)
	}
	if fn := program.Packages[0].Func("Query"); fn == nil || len(fn.Blocks) == 0 {
		t.Fatalf("Query SSA body missing: %v", fn)
	}

	for name, bad := range map[string]struct {
		revision string
		build    BuildSelection
	}{
		"revision":        {"short", BuildSelection{GOOS: "linux", GOARCH: "amd64"}},
		"build selection": {sampleRevision, BuildSelection{GOOS: "linux"}},
	} {
		if _, err := Load(context.Background(), root, bad.revision, bad.build); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("Load with a bad %s: err = %v", name, err)
		}
	}

	if err := os.WriteFile(filepath.Join(root, "read/query.sql"), []byte("select secret from entries\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	changed, err := loadFixtureProgram(root, "./...")
	if err != nil {
		t.Fatal(err)
	}
	if changed.Inputs.SourceDigest == program.Inputs.SourceDigest || changed.Inputs.ClosureDigest != program.Inputs.ClosureDigest {
		t.Fatalf("inputs of a changed SQL file = %+v; want another source digest and the same closure as %+v", changed.Inputs, program.Inputs)
	}
}

func TestLoadKeepsImportedSourceBody(t *testing.T) {
	root := writeFixtureModule(t, map[string]string{
		"go.mod": "module example.com/older\n\ngo 1.27\n",
		"entry/entry.go": `package entry
import "example.com/older/dependency"
func Read() string { return dependency.Query() }
`,
		"dependency/read.go": `package dependency
func Query() string { return "select label from entries" }
`,
	})
	program, err := Load(context.Background(), root, sampleRevision, BuildSelection{GOOS: "linux", GOARCH: "amd64", Patterns: []string{"./entry"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, pkg := range program.SSA.AllPackages() {
		if pkg.Pkg.Path() != "example.com/older/dependency" {
			continue
		}
		fn := pkg.Func("Query")
		if fn == nil || len(fn.Blocks) == 0 {
			t.Fatalf("imported dependency Query has no source body: %v", fn)
		}
		return
	}
	t.Fatal("imported dependency missing from SSA")
}

func TestLoadBindsDependencySourceOutsideTheTree(t *testing.T) {
	outer := writeFixtureModule(t, map[string]string{
		"app/go.mod": "module example.com/app\n\ngo 1.27\n\nrequire example.com/dep v0.0.0\n\nreplace example.com/dep => ../dep\n",
		"app/entry.go": `package app
import "example.com/dep"
func Read() string { return dep.Query() }
`,
		"dep/go.mod": "module example.com/dep\n\ngo 1.27\n",
		"dep/query.go": `package dep
func Query() string { return "select id from entries" }
`,
	})
	root := filepath.Join(outer, "app")
	program, err := loadFixtureProgram(root, "./...")
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []struct{ name, file, body string }{
		{"source", "dep/query.go", "package dep\nfunc Query() string { return \"select label from entries\" }\n"},
		{"language version", "dep/go.mod", "module example.com/dep\n\ngo 1.26\n"},
	} {
		t.Run(change.name, func(t *testing.T) {
			original, err := os.ReadFile(filepath.Join(outer, change.file))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := os.WriteFile(filepath.Join(outer, change.file), original, 0o644); err != nil {
					t.Fatal(err)
				}
			})
			if err := os.WriteFile(filepath.Join(outer, change.file), []byte(change.body), 0o644); err != nil {
				t.Fatal(err)
			}
			changed, err := loadFixtureProgram(root, "./...")
			if err != nil {
				t.Fatal(err)
			}
			if changed.Inputs.ClosureDigest == program.Inputs.ClosureDigest {
				t.Fatalf("a changed %s of a replacement keeps the closure digest", change.name)
			}
		})
	}
}

func TestLoadPreservesCallableUseMapping(t *testing.T) {
	root := writeFixtureModule(t, map[string]string{
		"go.mod": "module example.com/callable\n\ngo 1.27\n",
		"read.go": `package callable
func target() {}
func Keep() func() { return target }
`,
	})
	program, err := Load(context.Background(), root, sampleRevision, BuildSelection{GOOS: "linux", GOARCH: "amd64"})
	if err != nil {
		t.Fatal(err)
	}
	pkg := program.SourcePackages[0]
	for _, file := range pkg.Syntax {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != "Keep" {
				continue
			}
			use := fn.Body.List[0].(*ast.ReturnStmt).Results[0]
			value, address := program.Packages[0].Func("Keep").ValueForExpr(use)
			if address || value != program.Packages[0].Func("target") {
				t.Fatalf("callable source use lost its compiler target: value=%v address=%t", value, address)
			}
			return
		}
	}
	t.Fatal("callable fixture has no Keep declaration")
}
