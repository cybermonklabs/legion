package sqllint

import (
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckPackage(t *testing.T) {
	root := t.TempDir()
	const dir = "packages/envoy/probe"
	if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, source string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, dir, name), []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("probe.go", "package probe; type T struct{}; func(T) M(){}; func f(){ var v T; v.M(); _ = 1+2 }")
	write("ignored.go", "//go:build ignore\n\npackage probe; var V string = 1\n")
	write("ignored_test.go", "//go:build ignore\n\npackage probe; var V string = 1\n")
	got, err := checkPackage(root, dir, token.NewFileSet(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.files) != 1 || got.ignored != 1 || len(got.info.Types) == 0 || len(got.info.Defs) == 0 || len(got.info.Uses) == 0 || len(got.info.Selections) == 0 {
		t.Fatalf("files=%d ignored=%d types=%+v", len(got.files), got.ignored, got.info)
	}
	write("probe.go", "package probe; var V string = 1")
	if _, err := checkPackage(root, dir, token.NewFileSet(), nil); err == nil || !strings.Contains(err.Error(), dir) || !strings.Contains(err.Error(), "cannot use") {
		t.Fatalf("type error = %v; want the package and its type error", err)
	}
}
