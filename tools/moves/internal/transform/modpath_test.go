package transform_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/mod/modfile"
)

// The files under repo/ are byte copies of every go.mod tracked at commit
// 60bb598af71ecac915c7eefcfc01cb997814a031, the base this corpus was recorded at. They are frozen
// inputs: they keep those bytes as main's go.mod files change, so they cover that base, not every
// go.mod at main's head. The .txt suffix keeps a copied module from becoming a module root when
// the carry reads this tree. Expected values are the reference modulePath answers for these bytes.
func TestModulePathModfile(t *testing.T) {
	cases := []struct{ file, old string }{
		{"repo/docs/research/temporal-evaluation-2026-11/prototype/go.mod.txt", "github.com/cybermonklabs/legion/docs/research/temporal-evaluation-2026-11/prototype"},
		{"repo/packages/daemon/go.mod.txt", "github.com/sjawhar/legion/daemon"},
		{"repo/packages/envoy/go.mod.txt", "github.com/sjawhar/envoy"},
		{"repo/packages/envoy/infra/go.mod.txt", "github.com/sjawhar/envoy/infra"},
		{"repo/packages/envoy/internal/dispatch/specgraph/testdata/citations/repo/go.mod.txt", "example.com/citations"},
		{"repo/packages/envoy/internal/dispatch/tables/testdata/lint-packages/packages/envoy/go.mod.txt", "example.com/mixed"},
		{"repo/scripts/nats-census/go.mod.txt", "census"},
		{"repo/scripts/red-at-base/go.mod.txt", "redatbase"},
		{"repo/tools/go.mod.txt", "github.com/sjawhar/legion/tools"},
		{"malformed/quoted.txt", "example.com/quoted"},
		{"malformed/backquoted.txt", "example.com/backquoted"},
		{"malformed/trailing-comment.txt", "example.com/trailing"},
		{"malformed/commented-out.txt", ""},
		{"malformed/block.txt", "("},
		{"malformed/no-module.txt", ""},
		{"malformed/empty.txt", ""},
	}
	seen := map[string]bool{}
	counts := map[string]int{}
	for _, tc := range cases {
		seen[tc.file] = true
		dir, _, _ := strings.Cut(tc.file, "/")
		counts[dir]++
		t.Run(tc.file, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("testdata/modpath", filepath.FromSlash(tc.file)))
			if err != nil {
				t.Fatal(err)
			}
			if got := modfile.ModulePath(data); got != tc.old {
				t.Errorf("modfile.ModulePath = %q, recorded modulePath = %q", got, tc.old)
			}
		})
	}
	if err := fs.WalkDir(os.DirFS("testdata/modpath"), ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && !seen[p] {
			t.Errorf("corpus file %s has no recorded answer", p)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	t.Logf("checked %d repository go.mod files and %d malformed inputs", counts["repo"], counts["malformed"])
}
