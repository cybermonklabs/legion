package testguardinputs

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRelocatedBundlePreservesImportedTypeIdentity(t *testing.T) {
	checkout, bundle := bundleFixture(t)
	moved := t.TempDir()
	movedCheckout, movedBundle := filepath.Join(moved, "checkout"), filepath.Join(moved, "bundle")
	if err := os.Rename(checkout, movedCheckout); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(bundle, movedBundle); err != nil {
		t.Fatal(err)
	}
	listed, err := Read(movedCheckout, movedBundle, Patterns())
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	imports := CompilerImporter(fset, listed)
	check := func(path string) *types.Package {
		t.Helper()
		pkg := listed[path]
		file, err := parser.ParseFile(fset, filepath.Join(pkg.Dir, pkg.GoFiles[0]), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		config := types.Config{Importer: imports}
		checked, err := config.Check(path, fset, []*ast.File{file}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return checked
	}
	sibling := check("example.invalid/sibling")
	if sibling.Scope().Lookup("SiblingSource") == nil {
		t.Fatal("the relocated sibling workspace source was not checked")
	}
	server, fixture := check(Server), check(Fixtures)
	left := server.Scope().Lookup("Shared").Type()
	right := fixture.Scope().Lookup("Shared").Type()
	if left != right || !types.Identical(left, right) {
		t.Fatalf("imports have different type identities: %v and %v", left, right)
	}
	if server.Scope().Lookup("SourceOnly") == nil {
		t.Fatal("the relocated selected source was not checked")
	}
	if _, err := imports.Import("example.invalid/absent"); err == nil {
		t.Fatal("an undeclared import succeeded")
	}
}

func TestBundleRefusesInvalidInputs(t *testing.T) {
	for _, test := range []struct {
		name       string
		breakInput func(*testing.T, string, string)
	}{
		{"invalid_metadata", func(t *testing.T, _, bundle string) {
			writeFixtureFile(t, filepath.Join(bundle, "packages.json"), "{invalid")
		}},
		{"trailing_metadata", func(t *testing.T, _, bundle string) {
			path := filepath.Join(bundle, "packages.json")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			writeFixtureFile(t, path, string(data)+" {}")
		}},
		{"missing_source", func(t *testing.T, checkout, _ string) {
			if err := os.Remove(filepath.Join(checkout, ModuleDir, "cmd/dispatch/main.go")); err != nil {
				t.Fatal(err)
			}
		}},
		{"missing_export", func(t *testing.T, _, bundle string) {
			if err := os.Remove(filepath.Join(bundle, "exports/shared.a")); err != nil {
				t.Fatal(err)
			}
		}},
		{"escaping_source", func(t *testing.T, _, bundle string) {
			changeFixtureManifest(t, bundle, func(m *manifest) { m.Packages[0].Dir = "../outside" })
		}},
		{"escaping_export", func(t *testing.T, _, bundle string) {
			changeFixtureManifest(t, bundle, func(m *manifest) { m.Packages[2].Export = "../outside.a" })
		}},
		{"source_symlink_escape", func(t *testing.T, checkout, _ string) {
			source := filepath.Join(checkout, ModuleDir, "cmd/dispatch/main.go")
			outside := filepath.Join(t.TempDir(), "outside.go")
			writeFixtureFile(t, outside, "package main\n")
			if err := os.Remove(source); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, source); err != nil {
				t.Fatal(err)
			}
		}},
		{"export_symlink_escape", func(t *testing.T, _, bundle string) {
			export := filepath.Join(bundle, "exports/shared.a")
			outside := filepath.Join(t.TempDir(), "outside.a")
			writeFixtureFile(t, outside, "not export data")
			if err := os.Remove(export); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, export); err != nil {
				t.Fatal(err)
			}
		}},
		{"missing_unlinked_selected_package", func(t *testing.T, _, bundle string) {
			changeFixtureManifest(t, bundle, func(m *manifest) { m.Packages = m.Packages[:4] })
		}},
		{"unrecorded_selected_package", func(t *testing.T, _, bundle string) {
			changeFixtureManifest(t, bundle, func(m *manifest) { m.Selected = m.Selected[:2] })
		}},
		{"duplicate_selected_package", func(t *testing.T, _, bundle string) {
			changeFixtureManifest(t, bundle, func(m *manifest) { m.Selected = append(m.Selected, m.Selected[0]) })
		}},
		{"missing_server", func(t *testing.T, _, bundle string) {
			changeFixtureManifest(t, bundle, func(m *manifest) { m.Packages = m.Packages[1:] })
		}},
		{"missing_fixture", func(t *testing.T, _, bundle string) {
			changeFixtureManifest(t, bundle, func(m *manifest) { m.Packages = append(m.Packages[:1], m.Packages[2:]...) })
		}},
		{"missing_dependency", func(t *testing.T, _, bundle string) {
			changeFixtureManifest(t, bundle, func(m *manifest) { m.Packages = append(m.Packages[:2], m.Packages[3:]...) })
		}},
		{"duplicate_package", func(t *testing.T, _, bundle string) {
			changeFixtureManifest(t, bundle, func(m *manifest) { m.Packages = append(m.Packages, m.Packages[0]) })
		}},
		{"wrong_patterns", func(t *testing.T, _, bundle string) {
			changeFixtureManifest(t, bundle, func(m *manifest) { m.Patterns = []string{"./cmd/dispatch"} })
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			checkout, bundle := bundleFixture(t)
			test.breakInput(t, checkout, bundle)
			if _, err := Read(checkout, bundle, Patterns()); err == nil {
				t.Fatal("invalid bundle was accepted")
			}
		})
	}
}

func TestBazelRequiresDeclaredBundle(t *testing.T) {
	for _, variable := range []string{"TEST_TARGET", "TEST_SRCDIR", "TEST_WORKSPACE"} {
		t.Run(variable, func(t *testing.T) {
			for _, name := range []string{"TEST_TARGET", "TEST_SRCDIR", "TEST_WORKSPACE", BundleEnv} {
				t.Setenv(name, "")
			}
			t.Setenv(variable, "set")
			if _, _, err := FromEnvironment(t.TempDir(), Patterns()); err == nil {
				t.Fatal("Bazel accepted an unset bundle")
			}
		})
	}
}

func TestDirectGoTestUsesLiveInputs(t *testing.T) {
	for _, name := range []string{"TEST_TARGET", "TEST_SRCDIR", "TEST_WORKSPACE", BundleEnv} {
		t.Setenv(name, "")
	}
	listed, bundled, err := FromEnvironment(t.TempDir(), Patterns())
	if err != nil || bundled || listed != nil {
		t.Fatalf("direct go test input acquisition = %v, %v, %v", listed, bundled, err)
	}
}

func TestMalformedExportFailsImport(t *testing.T) {
	checkout, bundle := bundleFixture(t)
	writeFixtureFile(t, filepath.Join(bundle, "exports/shared.a"), "not compiler export data")
	listed, err := Read(checkout, bundle, Patterns())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CompilerImporter(token.NewFileSet(), listed).Import("example.invalid/shared"); err == nil {
		t.Fatal("malformed compiler export data was accepted")
	}
}

func TestBazelReadsTheBundleFromTheCheckoutCopy(t *testing.T) {
	checkout, bundle := bundleFixture(t)
	const declared = "packages/envoy/internal/dispatch/api/guard-inputs"
	runfiles := t.TempDir()
	linkEachFile(t, bundle, filepath.Join(runfiles, "_main", declared))
	copyEachFile(t, bundle, filepath.Join(checkout, declared))
	t.Setenv("TEST_SRCDIR", runfiles)
	t.Setenv("TEST_WORKSPACE", "_main")
	t.Setenv("TEST_TARGET", "//packages/envoy/internal/dispatch/api:api_write_guards_test")
	t.Setenv(BundleEnv, "_main/"+declared)
	listed, bundled, err := FromEnvironment(checkout, Patterns())
	if err != nil {
		t.Fatal(err)
	}
	if !bundled {
		t.Fatal("Bazel did not read the declared bundle")
	}
	if _, err := CompilerImporter(token.NewFileSet(), listed).Import("example.invalid/shared"); err != nil {
		t.Fatal(err)
	}
}

func linkEachFile(t *testing.T, from, to string) {
	t.Helper()
	walkFiles(t, from, to, func(source, destination string) error { return os.Symlink(source, destination) })
}

func copyEachFile(t *testing.T, from, to string) {
	t.Helper()
	walkFiles(t, from, to, func(source, destination string) error {
		data, err := os.ReadFile(source)
		if err != nil {
			return err
		}
		return os.WriteFile(destination, data, 0o644)
	})
}

func walkFiles(t *testing.T, from, to string, place func(source, destination string) error) {
	t.Helper()
	err := filepath.WalkDir(from, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		destination := filepath.Join(to, relative)
		if entry.IsDir() {
			return os.MkdirAll(destination, 0o755)
		}
		return place(path, destination)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestProducerCopiesExportsOutsideItsCache(t *testing.T) {
	checkout, fixture := bundleFixture(t)
	data, err := os.ReadFile(filepath.Join(fixture, "packages.json"))
	if err != nil {
		t.Fatal(err)
	}
	var metadata manifest
	if err := json.Unmarshal(data, &metadata); err != nil {
		t.Fatal(err)
	}
	var stream strings.Builder
	encoder := json.NewEncoder(&stream)
	for _, pkg := range metadata.Packages {
		if pkg.Module != nil && pkg.Module.Main {
			pkg.Dir = filepath.Join(checkout, pkg.Dir)
		}
		if pkg.Export != "" {
			pkg.Export = filepath.Join(fixture, pkg.Export)
		}
		if err := encoder.Encode(pkg); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(t.TempDir(), "produced")
	if err := Write(out, checkout, strings.NewReader(stream.String())); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(fixture); err != nil {
		t.Fatal(err)
	}
	listed, err := Read(checkout, out, Patterns())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CompilerImporter(token.NewFileSet(), listed).Import("example.invalid/shared"); err != nil {
		t.Fatal(err)
	}
}

func bundleFixture(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	checkout, bundle := filepath.Join(root, "checkout"), filepath.Join(root, "bundle")
	writeFixtureFile(t, filepath.Join(checkout, ModuleDir, "cmd/dispatch/main.go"), "package main\nimport \"example.invalid/shared\"\nvar Shared shared.Value\nfunc SourceOnly() {}\n")
	writeFixtureFile(t, filepath.Join(checkout, ModuleDir, "internal/dispatch/api/testdata/writeguards/fixture.go"), "package writeguards\nimport \"example.invalid/shared\"\nvar Shared shared.Value\n")
	writeFixtureFile(t, filepath.Join(checkout, "packages/daemon/sibling/sibling.go"), "package sibling\nfunc SiblingSource() {}\n")
	writeFixtureFile(t, filepath.Join(checkout, ModuleDir, "internal/dispatch/unlinked/unlinked.go"), "package unlinked\nfunc UnlinkedSource() {}\n")
	exportPath := os.Getenv("GUARD_INPUT_TEST_EXPORT")
	if !filepath.IsAbs(exportPath) && os.Getenv("TEST_SRCDIR") != "" {
		exportPath = filepath.Join(os.Getenv("TEST_SRCDIR"), filepath.FromSlash(exportPath))
	}
	export, err := os.ReadFile(exportPath)
	if err != nil {
		t.Fatal(err)
	}
	writeFixtureFile(t, filepath.Join(bundle, "exports/shared.a"), string(export))
	metadata := manifest{
		Version:   1,
		ModuleDir: "packages/envoy",
		Patterns:  []string{"./internal/dispatch/...", "./cmd/dispatch", "./internal/dispatch/api/testdata/writeguards"},
		Selected:  []string{Server, Fixtures, "github.com/sjawhar/envoy/internal/dispatch/unlinked"},
		Packages: []Package{
			{ImportPath: Server, Dir: "packages/envoy/cmd/dispatch", GoFiles: []string{"main.go"}, Deps: []string{"example.invalid/shared"}, Module: &Module{Main: true}},
			{ImportPath: Fixtures, Dir: "packages/envoy/internal/dispatch/api/testdata/writeguards", GoFiles: []string{"fixture.go"}, Deps: []string{"example.invalid/shared"}, Module: &Module{Main: true}},
			{ImportPath: "example.invalid/shared", GoFiles: []string{"shared.go"}, Export: "exports/shared.a", DepOnly: true},
			{ImportPath: "example.invalid/sibling", Dir: "packages/daemon/sibling", GoFiles: []string{"sibling.go"}, Module: &Module{Main: true}, DepOnly: true},
			{ImportPath: "github.com/sjawhar/envoy/internal/dispatch/unlinked", Dir: "packages/envoy/internal/dispatch/unlinked", GoFiles: []string{"unlinked.go"}, Module: &Module{Main: true}},
		},
	}
	encoded, err := json.Marshal(metadata)
	if err != nil {
		t.Fatal(err)
	}
	writeFixtureFile(t, filepath.Join(bundle, "packages.json"), string(encoded))
	return checkout, bundle
}

func changeFixtureManifest(t *testing.T, bundle string, change func(*manifest)) {
	t.Helper()
	path := filepath.Join(bundle, "packages.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var metadata manifest
	if err := json.Unmarshal(data, &metadata); err != nil {
		t.Fatal(err)
	}
	change(&metadata)
	data, err = json.Marshal(metadata)
	if err != nil {
		t.Fatal(err)
	}
	writeFixtureFile(t, path, string(data))
}

func writeFixtureFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
