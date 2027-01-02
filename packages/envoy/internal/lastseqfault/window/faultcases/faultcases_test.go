package faultcases_test

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/lastseqfault/window"
)

const root = "../../../../../.."

const lastseqfaultImport = "github.com/sjawhar/envoy/internal/lastseqfault"

func declaresACase(t *testing.T, path string, data []byte) bool {
	t.Helper()
	if !bytes.Contains(data, []byte(strconv.Quote(lastseqfaultImport))) {
		return false
	}
	file, err := parser.ParseFile(token.NewFileSet(), path, data, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	name := ""
	for _, spec := range file.Imports {
		if spec.Path.Value != strconv.Quote(lastseqfaultImport) {
			continue
		}
		name = "lastseqfault"
		if spec.Name != nil {
			name = spec.Name.Name
		}
	}
	found := false
	ast.Inspect(file, func(n ast.Node) bool {
		literal, ok := n.(*ast.CompositeLit)
		if !ok {
			return !found
		}
		if selector, ok := literal.Type.(*ast.SelectorExpr); ok && selector.Sel.Name == "Case" {
			if x, ok := selector.X.(*ast.Ident); ok && x.Name == name {
				found = true
			}
		}
		return !found
	})
	return found
}

func faultCasePackages(t *testing.T, envoy, tree string) []string {
	t.Helper()
	found, files := map[string]bool{}, 0
	err := filepath.WalkDir(tree, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" || d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files++
		if declaresACase(t, path, data) {
			dir, err := filepath.Rel(envoy, filepath.Dir(path))
			if err != nil {
				return err
			}
			name := filepath.ToSlash(dir) + "/"
			if !strings.HasPrefix(name, "../") {
				name = "./" + name
			}
			found[name] = true
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", tree, err)
	}
	if files == 0 {
		t.Fatalf("%s holds no Go file, so the walk shows nothing of its fault cases", tree)
	}
	packages := make([]string, 0, len(found))
	for p := range found {
		packages = append(packages, p)
	}
	slices.Sort(packages)
	return packages
}

// FAULT_CASE_PACKAGES, from which lastseqfault_tests makes the fault targets of each package it
// names, names exactly the packages of Envoy's module whose Go files declare a lastseqfault.Case,
// each as forced-order.sh names it from its directory (./<dir>/). So a package that adds fault
// cases cannot leave CI's builds without failing here. The test reads every Go file of the module,
// so it has a target of its own, which each change to one of them reaches.
func TestFaultCasePackagesAreThePackagesThatDeclareACase(t *testing.T) {
	t.Parallel()
	placement, err := window.ReadPlacement(root)
	if err != nil {
		t.Fatalf("read the declaration: %v", err)
	}
	declared := slices.Sorted(slices.Values(placement.FaultCases))
	envoy := filepath.Join(root, window.EnvoyModule)
	found := slices.Concat(faultCasePackages(t, envoy, filepath.Join(root, "dispatch")), faultCasePackages(t, envoy, envoy))
	if !slices.Equal(declared, found) {
		t.Errorf("%s's FAULT_CASE_PACKAGES are %v; the packages that declare a lastseqfault.Case are %v", window.Declaration, declared, found)
	}
}

func TestAPackageThatDeclaresACaseIsNamedByItsDirectory(t *testing.T) {
	t.Parallel()
	tree := t.TempDir()
	for path, text := range map[string]string{
		"internal/holds/case_test.go":          "package holds\n\nimport \"github.com/sjawhar/envoy/internal/lastseqfault\"\n\nvar c = lastseqfault.Case{}\n",
		"internal/plain/plain.go":              "package plain\n",
		"internal/plain/testdata/case_test.go": "package p\n\nimport \"github.com/sjawhar/envoy/internal/lastseqfault\"\n\nvar c = lastseqfault.Case{}\n",
	} {
		file := filepath.Join(tree, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if found := faultCasePackages(t, tree, tree); !slices.Equal(found, []string{"./internal/holds/"}) {
		t.Errorf("the packages that declare a case are %v, want ./internal/holds/ alone", found)
	}
}

// A file declares a case where it builds a lastseqfault.Case by the name it imports the package
// under; a file that only names the type, or builds another package's Case, declares none.
func TestACaseDeclarationIsACompositeLiteralOfTheImportedCase(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, text string
		want       bool
	}{
		{"a case under the package's own name", "package p\n\nimport \"github.com/sjawhar/envoy/internal/lastseqfault\"\n\nvar c = lastseqfault.Case{Row: \"A1\"}\n", true},
		{"a case under another name", "package p\n\nimport lsf \"github.com/sjawhar/envoy/internal/lastseqfault\"\n\nfunc f() any { return &lsf.Case{} }\n", true},
		{"the type named alone", "package p\n\nimport \"github.com/sjawhar/envoy/internal/lastseqfault\"\n\nfunc f(c lastseqfault.Case) {}\n", false},
		{"another package's Case", "package p\n\nimport (\n\t\"github.com/sjawhar/envoy/internal/lastseqfault\"\n\tother \"example.invalid/cases\"\n)\n\nvar _ = lastseqfault.Run\nvar c = other.Case{}\n", false},
		{"no import of the package", "package p\n\nvar c = lastseqfault.Case{}\n", false},
	} {
		if got := declaresACase(t, row.name+".go", []byte(row.text)); got != row.want {
			t.Errorf("%s: declares a case = %v, want %v", row.name, got, row.want)
		}
	}
}
