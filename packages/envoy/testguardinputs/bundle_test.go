package testguardinputs

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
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
	listed, err := Read(movedCheckout, movedBundle)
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
		{"narrowed_query", func(t *testing.T, checkout, bundle string) {
			listing := fixtureListing(t, checkout, bundle)
			listing.Flags = []string{"-trimpath"}
			listing.Patterns = []string{"./cmd/dispatch", "./internal/dispatch/api/testdata/writeguards"}
			listing.Packages = listing.Packages[:4]
			if err := Write(bundle, checkout, listing); err == nil {
				t.Error("the producer validated the bundle of a narrowed query")
			}
			recorded := fixtureManifest(t, bundle)
			if !slices.Equal(recorded.Patterns, listing.Patterns) || !slices.Equal(recorded.Flags, listing.Flags) {
				t.Errorf("the bundle records the query %q %q, not the %q %q that ran", recorded.Flags, recorded.Patterns, listing.Flags, listing.Patterns)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			checkout, bundle := bundleFixture(t)
			test.breakInput(t, checkout, bundle)
			if _, err := Read(checkout, bundle); err == nil {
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
			if _, err := FromEnvironment(t.TempDir()); err == nil {
				t.Fatal("Bazel accepted an unset bundle")
			}
		})
	}
}

func TestDirectGoTestUsesLiveInputs(t *testing.T) {
	for _, name := range []string{"TEST_TARGET", "TEST_SRCDIR", "TEST_WORKSPACE", BundleEnv} {
		t.Setenv(name, "")
	}
	t.Setenv("GOWORK", "off")
	checkout := t.TempDir()
	module := filepath.Join(checkout, ModuleDir)
	writeFixtureFile(t, filepath.Join(module, "go.mod"), "module github.com/sjawhar/envoy\n\ngo 1.24\n")
	sources := map[string]string{
		Server:   "cmd/dispatch/dispatch.go",
		Fixtures: "internal/dispatch/api/testdata/writeguards/fixture.go",
		"github.com/sjawhar/envoy/internal/dispatch/api": "internal/dispatch/api/api.go",
	}
	for _, source := range sources {
		writeFixtureFile(t, filepath.Join(module, source), "package "+filepath.Base(filepath.Dir(source))+"\n")
	}
	listed, err := FromEnvironment(checkout)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != len(sources) {
		t.Errorf("the live listing has %d packages, want %d: %v", len(listed), len(sources), listed)
	}
	for path, source := range sources {
		pkg := listed[path]
		if pkg.Module == nil || !pkg.Module.Main || pkg.DepOnly || pkg.Dir != filepath.Dir(filepath.Join(module, source)) || !slices.Equal(pkg.GoFiles, []string{filepath.Base(source)}) {
			t.Errorf("the live listing of %s = %+v", path, pkg)
		}
		if err := regularFile(pkg.Export); err != nil {
			t.Errorf("the live listing of %s has no export data: %v", path, err)
		}
	}
}

func TestMalformedExportFailsImport(t *testing.T) {
	checkout, bundle := bundleFixture(t)
	writeFixtureFile(t, filepath.Join(bundle, "exports/shared.a"), "not compiler export data")
	listed, err := Read(checkout, bundle)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CompilerImporter(token.NewFileSet(), listed).Import("example.invalid/shared"); err == nil {
		t.Fatal("malformed compiler export data was accepted")
	}
}

func TestBazelReadsTheBundleInItsRunfiles(t *testing.T) {
	const declared = "packages/envoy/internal/dispatch/api/guard-inputs"
	for _, layout := range []struct {
		name    string
		place   func(t *testing.T, from, to string)
		refused bool
	}{
		{name: "linked to the built bundle", place: linkEachFile},
		{name: "copied into the runfiles", place: copyEachFile},
		{name: "copied with an export linked outside the bundle", place: func(t *testing.T, from, to string) {
			copyEachFile(t, from, to)
			outside := filepath.Join(t.TempDir(), "shared.a")
			copyEachFile(t, filepath.Join(from, "exports"), filepath.Dir(outside))
			export := filepath.Join(to, "exports/shared.a")
			if err := os.Remove(export); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, export); err != nil {
				t.Fatal(err)
			}
		}, refused: true},
	} {
		t.Run(layout.name, func(t *testing.T) {
			checkout, bundle := bundleFixture(t)
			runfiles := t.TempDir()
			layout.place(t, bundle, filepath.Join(runfiles, "_main", declared))
			t.Setenv("TEST_SRCDIR", runfiles)
			t.Setenv("TEST_WORKSPACE", "_main")
			t.Setenv("TEST_TARGET", "//packages/envoy/internal/dispatch/api:api_write_guards_test")
			t.Setenv(BundleEnv, "_main/"+declared)
			listed, err := FromEnvironment(checkout)
			if layout.refused {
				if err == nil || !strings.Contains(err.Error(), "resolves outside its declared root") {
					t.Fatalf("an export outside the bundle: %v, want it refused as outside the bundle's root", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := CompilerImporter(token.NewFileSet(), listed).Import("example.invalid/shared"); err != nil {
				t.Fatal(err)
			}
		})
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
	out := filepath.Join(t.TempDir(), "produced")
	if err := Write(out, checkout, fixtureListing(t, checkout, fixture)); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(fixture); err != nil {
		t.Fatal(err)
	}
	listed, err := Read(checkout, out)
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
	export, err := sharedExport()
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

var sharedExport = sync.OnceValues(func() ([]byte, error) {
	dir, err := os.MkdirTemp("", "guard-input-export-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	out := filepath.Join(dir, "shared.a")
	cmd := exec.Command("go", "tool", "compile", "-p", "example.invalid/shared", "-pack", "-o", out, filepath.Join("testdata", "shared.go"))
	if output, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("%s: %w\n%s", cmd, err, output)
	}
	return os.ReadFile(out)
})

func fixtureListing(t *testing.T, checkout, bundle string) Listing {
	t.Helper()
	metadata := fixtureManifest(t, bundle)
	listing := Listing{Flags: metadata.Flags, Patterns: metadata.Patterns}
	for _, pkg := range metadata.Packages {
		if pkg.Module != nil && pkg.Module.Main {
			pkg.Dir = filepath.Join(checkout, pkg.Dir)
		}
		if pkg.Export != "" {
			pkg.Export = filepath.Join(bundle, pkg.Export)
		}
		listing.Packages = append(listing.Packages, pkg)
	}
	return listing
}

func fixtureManifest(t *testing.T, bundle string) manifest {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(bundle, "packages.json"))
	if err != nil {
		t.Fatal(err)
	}
	var metadata manifest
	if err := json.Unmarshal(data, &metadata); err != nil {
		t.Fatal(err)
	}
	return metadata
}

func changeFixtureManifest(t *testing.T, bundle string, change func(*manifest)) {
	t.Helper()
	metadata := fixtureManifest(t, bundle)
	change(&metadata)
	data, err := json.Marshal(metadata)
	if err != nil {
		t.Fatal(err)
	}
	writeFixtureFile(t, filepath.Join(bundle, "packages.json"), string(data))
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
