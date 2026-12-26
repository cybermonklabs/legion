package contractsource

import (
	"context"
	"fmt"
	"go/ast"
	"io/fs"
	"maps"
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
	inputs, err := ComputeInputs(root, sampleRevision, BuildSelection{
		GOOS: "linux", GOARCH: "amd64", Patterns: patterns,
	})
	if err != nil {
		return nil, err
	}
	return Load(context.Background(), root, inputs, patterns...)
}

func TestLoadVerifiesDeclaredInputsAndBuildsSSA(t *testing.T) {
	root := writeFixtureModule(t, map[string]string{
		"go.mod":         "module example.com/older\n\ngo 1.27\n",
		"read/read.go":   "package read\n\nfunc Query() string { return \"select id from entries\" }\n",
		"read/query.sql": "select label from entries\n",
	})
	inputs, err := ComputeInputs(root, sampleRevision, BuildSelection{GOOS: "linux", GOARCH: "amd64"})
	if err != nil {
		t.Fatal(err)
	}
	program, err := Load(context.Background(), root, inputs, "./...")
	if err != nil {
		t.Fatal(err)
	}
	if program.SSA == nil || len(program.Packages) != 1 || len(program.SourcePackages) != 1 {
		t.Fatalf("loaded SSA program = %+v; want one built package", program)
	}
	if fn := program.Packages[0].Func("Query"); fn == nil || len(fn.Blocks) == 0 {
		t.Fatalf("Query SSA body missing: %v", fn)
	}

	for _, tc := range []struct {
		name   string
		mutate func(*Inputs)
		want   string
	}{
		{"invalid revision", func(i *Inputs) { i.Revision = "short" }, "revision"},
		{"wrong analyzer", func(i *Inputs) { i.Analyzer = "other" }, "analyzer"},
		{"source digest mismatch", func(i *Inputs) { i.SourceDigest = strings.Repeat("0", 64) }, "source_digest"},
		{"dependency digest mismatch", func(i *Inputs) { i.DependencyDigest = strings.Repeat("0", 64) }, "dependency_digest"},
		{"build digest mismatch", func(i *Inputs) { i.BuildDigest = strings.Repeat("0", 64) }, "build_digest"},
		{"closure digest mismatch", func(i *Inputs) { i.ClosureDigest = strings.Repeat("0", 64) }, "closure_digest"},
		{"toolchain digest mismatch", func(i *Inputs) { i.ToolchainDigest = strings.Repeat("0", 64) }, "toolchain_digest"},
		{"wrong Go version", func(i *Inputs) { i.GoVersion = "go1.27.4" }, "go_version"},
		{"changed toolchain environment", func(i *Inputs) { i.ToolchainEnv["GOAMD64"] = "v4" }, "toolchain_env"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := inputs
			bad.ToolchainEnv = maps.Clone(inputs.ToolchainEnv)
			tc.mutate(&bad)
			if _, err := Load(context.Background(), root, bad, "./..."); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Load(%s) err = %v; want error naming %q", tc.name, err, tc.want)
			}
		})
	}

	if err := os.WriteFile(filepath.Join(root, "read/query.sql"), []byte("select secret from entries\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(context.Background(), root, inputs, "./..."); err == nil || !strings.Contains(err.Error(), "source_digest") {
		t.Fatalf("changed embedded input accepted: %v", err)
	}
}

func TestLoadRejectsDifferentPackageSelection(t *testing.T) {
	root := writeFixtureModule(t, map[string]string{
		"go.mod":    "module example.com/older\n\ngo 1.27\n",
		"a/read.go": "package a\nfunc Read() string { return \"select id from entries\" }\n",
		"b/read.go": "package b\nfunc Read() string { return \"select secret from entries\" }\n",
	})
	inputs, err := ComputeInputs(root, sampleRevision, BuildSelection{GOOS: "linux", GOARCH: "amd64"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Load(context.Background(), root, inputs, "./a"); err == nil || !strings.Contains(err.Error(), "package selection") {
		t.Fatalf("subset analysis accepted as the declared whole-tree build: %v", err)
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
	inputs, err := ComputeInputs(root, sampleRevision, BuildSelection{GOOS: "linux", GOARCH: "amd64", Patterns: []string{"./entry"}})
	if err != nil {
		t.Fatal(err)
	}
	program, err := Load(context.Background(), root, inputs, "./entry")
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
	inputs, err := ComputeInputs(root, sampleRevision, BuildSelection{GOOS: "linux", GOARCH: "amd64"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Load(context.Background(), root, inputs, "./..."); err != nil {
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
			if _, err := Load(context.Background(), root, inputs, "./..."); err == nil || !strings.Contains(err.Error(), "closure_digest") {
				t.Fatalf("changed replacement %s accepted: %v", change.name, err)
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
	inputs, err := ComputeInputs(root, sampleRevision, BuildSelection{GOOS: "linux", GOARCH: "amd64"})
	if err != nil {
		t.Fatal(err)
	}
	program, err := Load(context.Background(), root, inputs, "./...")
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
