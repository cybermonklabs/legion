package main

import (
	"go/build"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCacheImportsKeepsWhatABuildOfTheWorkspaceCompilesOutsideItsModules(t *testing.T) {
	root := t.TempDir()
	work := filepath.Join(root, "go.work")
	write(t, work, "go 1.27.3\n\nuse (\n\t./a // the first module\n\t\"./module b\"\n)\n")
	write(t, filepath.Join(root, "a/not-staged.go"), "package a\n\nimport \"github.com/ext/not-staged\"\n")
	skeleton := filepath.Join(root, "skeleton")
	write(t, filepath.Join(skeleton, "a/go.mod"), "module example.com/a\n")
	write(t, filepath.Join(skeleton, "module b/go.mod"), "module \"example.com/b\"\n")
	write(t, filepath.Join(skeleton, "a/lib.go"), `package a

import (
	"fmt"

	"example.com/a/inner"
	"example.com/b"
	ext "github.com/ext/one/pkg"
)
`)
	write(t, filepath.Join(skeleton, "a/cgo.go"), "package a\n\nimport \"C\"\nimport \"github.com/ext/cgo\"\n")
	write(t, filepath.Join(skeleton, "a/lib_test.go"), "package a\n\nimport (\n\t\"testing\"\n\n\t\"github.com/ext/test/assert\"\n)\n")
	write(t, filepath.Join(skeleton, "a/x_test.go"), "package a_test\n\nimport \"github.com/ext/xtest\"\n")
	write(t, filepath.Join(skeleton, "a/lib_windows.go"), "package a\n\nimport \"github.com/ext/windows\"\n")
	write(t, filepath.Join(skeleton, "a/tagged.go"), "//go:build integration\n\npackage a\n\nimport \"github.com/ext/tagged\"\n")
	write(t, filepath.Join(skeleton, "a/inner/inner.go"), "package inner\n\nimport \"github.com/ext/one/pkg\"\n")
	write(t, filepath.Join(skeleton, "a/testdata/fixture.go"), "package fixture\n\nimport \"github.com/ext/testdata\"\n")
	write(t, filepath.Join(skeleton, "a/_skip/skip.go"), "package skip\n\nimport \"github.com/ext/underscore\"\n")
	write(t, filepath.Join(skeleton, "a/nested/go.mod"), "module example.com/nested\n")
	write(t, filepath.Join(skeleton, "a/nested/nested.go"), "package nested\n\nimport \"github.com/ext/nested\"\n")
	write(t, filepath.Join(skeleton, "a/notes.txt"), "import \"github.com/ext/text\"\n")

	cases := []struct {
		name string
		cgo  bool
		want []string
	}{
		{"pure Go", false, []string{"fmt", "github.com/ext/one/pkg", "github.com/ext/test/assert", "github.com/ext/xtest", "testing"}},
		{"cgo", true, []string{"fmt", "github.com/ext/cgo", "github.com/ext/one/pkg", "github.com/ext/test/assert", "github.com/ext/xtest", "testing"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := build.Default
			ctx.GOOS, ctx.GOARCH, ctx.CgoEnabled = "linux", "amd64", tc.cgo
			got, err := cacheImports(ctx, work, skeleton, []string{"a"})
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("cacheImports = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCacheImportsRefusesAWorkspaceItCannotRead(t *testing.T) {
	root := t.TempDir()
	work := filepath.Join(root, "go.work")
	write(t, work, "go 1.27.3\n")
	if _, err := cacheImports(build.Default, work, root, []string{"."}); err == nil {
		t.Error("cacheImports of a go.work that uses no module succeeded")
	}
	write(t, work, "go 1.27.3\n\nuse ./missing\n")
	if _, err := cacheImports(build.Default, work, root, []string{"."}); err == nil {
		t.Error("cacheImports of a go.work whose module has no go.mod succeeded")
	}
}
