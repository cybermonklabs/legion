package contractsource

import (
	"maps"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

func TestInventoryReportsIndependentPackageMappingFailures(t *testing.T) {
	root := writeFixtureModule(t, map[string]string{
		"go.mod":         "module example.com/mappingerrors\n\ngo 1.27\n",
		"entry/main.go":  "package entry\nimport ( _ \"example.com/mappingerrors/first\"; _ \"example.com/mappingerrors/second\" )\nfunc Run() {}\n",
		"first/read.go":  "package first\nfunc Read() {}\n",
		"second/read.go": "package second\nfunc Read() {}\n",
	})
	program := semanticProgram(t, root)
	if _, err := BuildInventory(program); err != nil {
		t.Fatal(err)
	}
	changed := *program
	changed.SourcePackages = nil
	for _, original := range program.SourcePackages {
		pkg := *original
		pkg.Imports = maps.Clone(original.Imports)
		if strings.HasSuffix(pkg.PkgPath, "/first") || strings.HasSuffix(pkg.PkgPath, "/second") {
			pkg.Syntax = nil
		}
		changed.SourcePackages = append(changed.SourcePackages, &pkg)
	}
	byPath := map[string]*packages.Package{}
	for _, pkg := range changed.SourcePackages {
		byPath[pkg.PkgPath] = pkg
	}
	for _, pkg := range changed.SourcePackages {
		for name, imported := range pkg.Imports {
			if replacement := byPath[imported.PkgPath]; replacement != nil {
				pkg.Imports[name] = replacement
			}
		}
	}
	_, err := BuildInventory(&changed)
	if err == nil {
		t.Fatal("independent source mapping loss was accepted")
	}
	for _, name := range []string{"example.com/mappingerrors/first", "example.com/mappingerrors/second"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("mapping refusal %q omits %s", err, name)
		}
	}
}
