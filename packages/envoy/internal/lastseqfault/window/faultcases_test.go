package window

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
)

// root is the repository's root, from this package's directory.
const root = "../../../../.."

// lastseqfaultImport is the import path of the package whose Case a fault case declares.
const lastseqfaultImport = "github.com/sjawhar/envoy/internal/lastseqfault"

// declaresACase is whether the Go file data declares a lastseqfault.Case: a composite literal of
// that type, by whatever name the file imports the package.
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

// faultCasePackages are the packages of Envoy's module, as forced-order.sh names them from its
// directory (./<dir>/), any of whose Go files declare a lastseqfault.Case.
func faultCasePackages(t *testing.T, envoy string) []string {
	t.Helper()
	found := map[string]bool{}
	err := filepath.WalkDir(envoy, func(path string, d fs.DirEntry, err error) error {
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
		if declaresACase(t, path, data) {
			dir, err := filepath.Rel(envoy, filepath.Dir(path))
			if err != nil {
				return err
			}
			found["./"+filepath.ToSlash(dir)+"/"] = true
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", envoy, err)
	}
	packages := make([]string, 0, len(found))
	for p := range found {
		packages = append(packages, p)
	}
	slices.Sort(packages)
	return packages
}

// FAULT_CASE_PACKAGES names exactly the packages of Envoy's module whose Go files declare a
// lastseqfault.Case, so a package that adds fault cases cannot leave the merge group's builds, the
// second build's included, without failing here.
func TestFaultCasePackagesAreThePackagesThatDeclareACase(t *testing.T) {
	t.Parallel()
	placement, err := ReadPlacement(root)
	if err != nil {
		t.Fatalf("read the declaration: %v", err)
	}
	declared := slices.Sorted(slices.Values(placement.FaultCases))
	found := faultCasePackages(t, filepath.Join(root, EnvoyModule))
	if len(found) == 0 {
		t.Fatalf("no Go file of %s declares a lastseqfault.Case", EnvoyModule)
	}
	if !slices.Equal(declared, found) {
		t.Errorf("%s's FAULT_CASE_PACKAGES are %v; the packages that declare a lastseqfault.Case are %v", Declaration, declared, found)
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
