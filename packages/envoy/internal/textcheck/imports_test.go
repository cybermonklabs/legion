package textcheck

import (
	"go/build"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// The boundary checks must see direct production imports, not a dependency graph, test imports,
// another module's packages or files the default build would leave out. A package under
// node_modules is one `go list ./...` lists, so it is read too.
func TestModuleImportsReadsOnlyTheDefaultNonTestBuild(t *testing.T) {
	t.Parallel()
	const module = "example.com/boundary"
	root := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		name = filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module \""+module+"\" // a quoted module path\n")
	write("root.go", "package boundary\nimport _ \"example.com/direct\"\n")
	write("plain/a.go", "package plain\nimport _ \"example.com/direct\"\n")
	write("plain/b.go", "package plain\nimport _ \"strings\"\n")
	write("plain/a_test.go", "package plain_test\nimport _ \"example.com/test-only\"\n")
	write("plain/absent.go", "//go:build !"+runtime.GOOS+"\n\npackage plain\nimport _ \"example.com/wrong-os\"\n")
	write("plain/optional.go", "//go:build boundary_optional\n\npackage plain\nimport _ \"example.com/tag-only\"\n")
	write("plain/cgo.go", "package plain\nimport \"C\"\n")
	write("clean/a.go", "package clean\n")
	write("testonly/a_test.go", "package testonly\nimport _ \"example.com/test-only\"\n")
	for _, dir := range []string{"testdata", ".hidden", "_ignored", "vendor", "nested"} {
		write(dir+"/a.go", "package ignored\nimport _ \"example.com/ignored\"\n")
	}
	write("node_modules/child/a.go", "package child\nimport _ \"example.com/node-modules\"\n")
	write("nested/go.mod", "module example.com/nested\n")
	write("nested/deeper/a.go", "package deeper\nimport _ \"example.com/ignored\"\n")
	imports := []string{"example.com/direct", "strings"}
	if build.Default.CgoEnabled {
		imports = append([]string{"C"}, imports...)
	}
	got, err := ModuleImports(root, module)
	if err != nil {
		t.Fatal(err)
	}
	want := []PackageImports{
		{ImportPath: module, Imports: []string{"example.com/direct"}},
		{ImportPath: module + "/clean", Imports: []string{}},
		{ImportPath: module + "/node_modules/child", Imports: []string{"example.com/node-modules"}},
		{ImportPath: module + "/plain", Imports: imports},
	}
	if !slices.EqualFunc(got, want, func(a, b PackageImports) bool {
		return a.ImportPath == b.ImportPath && slices.Equal(a.Imports, b.Imports)
	}) {
		t.Fatalf("default non-test imports = %#v, want %#v", got, want)
	}
	if _, err := ModuleImports(root, "example.com/another"); err == nil || !strings.Contains(err.Error(), "declares module") {
		t.Errorf("a different module path: %v, want a module mismatch", err)
	}
	if _, err := ModuleImports(filepath.Join(root, "plain"), module); err == nil {
		t.Error("a directory below the module root was accepted")
	}
	write("go.mod", "go 1.27\n")
	if _, err := ModuleImports(root, module); err == nil || !strings.Contains(err.Error(), "0 module declarations") {
		t.Errorf("no module declaration: %v, want a missing module path", err)
	}
}
