package main

import (
	"bytes"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

func TestLintEscapesSkipTheFilesTheLintDoesNotLoad(t *testing.T) {
	for _, tc := range []struct {
		path string
		skip bool
	}{
		{path: "sqlcheck/testdata/repo/handler.go", skip: true},
		{path: "sqlcheck/.hidden/handler.go", skip: true},
		{path: "sqlcheck/_ignored/handler.go", skip: true},
		{path: "sqlcheck/regular/handler.go"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			name := envoyPath + tc.path
			repo := fstest.MapFS{
				".dispatch/architecture/dispatch-server.md": {Data: []byte("---\ntitle: Dispatch\n---\nThe server.\n")},
				".dispatch/architecture/dispatch-sqlcheck.md": {
					Data: []byte("---\nparent: dispatch-server\npaths: [packages/envoy/sqlcheck]\n---\nThe SQL checker.\n"),
				},
				name: {Data: []byte("package fixture\n\n//nolint:sqlowner\nfunc Handle() {}\n")},
			}
			err := checkLintEscapes(repo, "base", func(...string) ([]byte, error) { return nil, nil })
			if tc.skip {
				if err != nil {
					t.Fatalf("checkLintEscapes: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), name+": lint escape count rose") {
				t.Fatalf("checkLintEscapes: got %v, want a lint escape in %s", err, name)
			}
		})
	}
}

func TestLintEscapesUseTheLintPackages(t *testing.T) {
	const pattern = "./internal/contracts/..."
	const depguard = "package contracts\n\nimport _ \"github.com/jackc/pgx/v5\" //nolint:depguard\n"
	for _, tc := range []struct {
		name, file, build string
		nestedModule      bool
		wantEscape        bool
	}{
		{name: "unclaimed file", file: "internal/contracts/listenerwire.go", wantEscape: true},
		{name: "subpackage", file: "internal/contracts/wire/listenerwire.go", wantEscape: true},
		{name: "ignored tag", file: "internal/contracts/listenerwire.go", build: "//go:build ignore\n\n"},
		{name: "ignored file name", file: "internal/contracts/_listenerwire.go"},
		{name: "test file", file: "internal/contracts/listenerwire_test.go"},
		{name: "nested module", file: "internal/contracts/nested/wire/listenerwire.go", nestedModule: true},
		{name: "sibling package", file: "internal/contractsother/listenerwire.go"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := t.TempDir()
			gitTest(t, r, "init", "--quiet", "--template=")
			put(t, r, envoyPath+"go.mod", "module fixture\n")
			if tc.nestedModule {
				put(t, r, envoyPath+"internal/contracts/nested/go.mod", "module nested\n")
			}
			gitTest(t, r, "add", ".")
			base := gitTest(t, r, "commit-tree", gitTest(t, r, "write-tree"), "-m", "base")

			manifest := path.Join(path.Dir(tables.BaselineDir), tables.LintPackagesFile)
			put(t, r, manifest, pattern+"\n")
			name := envoyPath + tc.file
			put(t, r, name, tc.build+depguard)
			checkEscapeFixture(t, r, base, name, tc.wantEscape)
		})
	}
}

func TestLintEscapesRefuseSymlinkedGoFiles(t *testing.T) {
	const name = envoyPath + "internal/contracts/listenerwire.go"
	const target = "source.txt"
	const plain = "package contracts\n\nfunc Handle() {}\n"
	const silenced = "package contracts\n\n//nolint:sqlowner\nfunc Handle() {}\n"
	for _, tc := range []struct {
		name, base string
	}{
		{name: "base target has an escape", base: silenced},
		{name: "base target has no escape", base: plain},
		{name: "base target is missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := t.TempDir()
			gitTest(t, r, "init", "--quiet", "--template=")
			put(t, r, envoyPath+"go.mod", "module fixture\n")
			manifest := path.Join(path.Dir(tables.BaselineDir), tables.LintPackagesFile)
			put(t, r, manifest, "./internal/contracts/...\n")
			file := filepath.Join(r, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
				t.Fatal(err)
			}
			// Go uses the link's file name, not the extension of its target.
			if err := os.Symlink(target, file); err != nil {
				t.Fatal(err)
			}
			targetPath := path.Join(path.Dir(name), target)
			if tc.base != "" {
				put(t, r, targetPath, tc.base)
			}
			gitTest(t, r, "add", ".")
			base := gitTest(t, r, "commit-tree", gitTest(t, r, "write-tree"), "-m", "base")

			put(t, r, targetPath, silenced)
			var out bytes.Buffer
			err := run(t.Context(), []string{"-check", "-root", r, "-base", base}, &out, &out)
			if err == nil || !strings.Contains(err.Error(), "Go source path "+name+" is a symbolic link") {
				t.Fatalf("-check: got %v, want a symbolic link refusal for %s; output: %s", err, name, &out)
			}
		})
	}
}

func checkEscapeFixture(t *testing.T, root, base, name string, wantEscape bool) {
	t.Helper()
	var out bytes.Buffer
	err := run(t.Context(), []string{"-check", "-root", root, "-base", base}, &out, &out)
	if wantEscape {
		if err == nil || !strings.Contains(err.Error(), name+": lint escape count rose") {
			t.Fatalf("-check: got %v, want a lint escape in %s; output: %s", err, name, out.String())
		}
	} else if err != nil {
		t.Fatalf("-check: got %v, want no lint escape; output: %s", err, out.String())
	}
}
