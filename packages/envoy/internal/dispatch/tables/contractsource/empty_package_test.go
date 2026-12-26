package contractsource

import (
	"go/ast"
	"maps"
	"testing"

	"golang.org/x/tools/go/packages"
)

func TestInventoryAcceptsCompilerEmptyTestOnlyPackages(t *testing.T) {
	root := writeFixtureModule(t, map[string]string{
		"go.mod":                 "module example.com/emptypackage\n\ngo 1.27\n",
		"main.go":                "package main\nfunc main() {}\n",
		"testonly/empty_test.go": "package testonly\nimport \"testing\"\nfunc TestOnly(t *testing.T) {}\n",
	})
	program := semanticProgram(t, root)
	var empty *packages.Package
	for _, pkg := range program.SourcePackages {
		if pkg.PkgPath == "example.com/emptypackage/testonly" {
			empty = pkg
		}
	}
	if empty == nil || len(empty.GoFiles) != 0 || len(empty.CompiledGoFiles) != 0 || len(empty.Syntax) != 0 {
		t.Fatalf("test-only package was not retained as a compiler-empty root: %+v", empty)
	}
	inventory, err := BuildInventory(program)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyInventory(program, inventory); err != nil {
		t.Fatal(err)
	}
	for _, entry := range inventory.Entries {
		if entry.Key.Package == empty.PkgPath {
			t.Fatalf("test-only source entered the production inventory: %+v", entry)
		}
	}
	manifest, err := Analyze(program)
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Sites) != 0 || len(manifest.Unknown) != 0 {
		t.Fatalf("compiler-empty package invented SQL dependencies: %+v", manifest)
	}
	for _, mutation := range []struct {
		name  string
		apply func(*packages.Package)
	}{
		{"selected source omitted", func(pkg *packages.Package) { pkg.GoFiles = []string{root + "/testonly/selected.go"} }},
		{"selected compiler file omitted", func(pkg *packages.Package) { pkg.CompiledGoFiles = []string{root + "/testonly/selected.go"} }},
		{"syntax without file mapping", func(pkg *packages.Package) { pkg.Syntax = []*ast.File{{}} }},
	} {
		t.Run(mutation.name, func(t *testing.T) {
			changed := *empty
			changed.Imports = maps.Clone(empty.Imports)
			mutation.apply(&changed)
			if _, err := newInventorySyntax(program, &changed); err == nil {
				t.Fatal("missing compiler mapping accepted as an empty package")
			}
		})
	}
}
