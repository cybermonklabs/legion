package manifest_test

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/tools/moves/internal/gitx"
	"github.com/cybermonklabs/legion/tools/moves/internal/manifest"
	"github.com/cybermonklabs/legion/tools/moves/internal/testrepo"
)

func TestMatchPathspec(t *testing.T) {
	t.Parallel()
	ctx := testrepo.Context(context.Background())
	dir := testrepo.Init(t, map[string]string{"tracked.txt": "tracked\n"})
	r, err := gitx.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	paths := []string{
		`a\b.txt`, "ab.txt", "ax.txt", "bx.txt", "!x.txt", "a]x.txt", "x.txt", "1x.txt",
		"a/x.txt", "ab/x.txt", "abc/x.txt", "a/b/x.txt", "a/z.txt", "a/b/c/z.txt",
		"internal/dispatch/asks", "internal/dispatch/asks/a.go", "internal/dispatch/askstats/a.go",
		"docs", "docs/a/b.md", "README.md", "a/b.md", "a/b/c.md", ".github/workflows/ci.yaml", "q/r*c.txt",
	}
	for _, tc := range []struct {
		name     string
		patterns []string
		want     []string
	}{
		{"backslash", []string{`a\b.txt`}, []string{`a\b.txt`}},
		{"escaped star in a glob", []string{`q/r\*[bc].txt`}, []string{"q/r*c.txt"}},
		{"negated class", []string{"[!a]*.txt"}, []string{"!x.txt", "1x.txt", "bx.txt", "x.txt"}},
		{"POSIX class", []string{"[[:alpha:]]*.txt"}, []string{`a\b.txt`, "a]x.txt", "ab.txt", "ax.txt", "bx.txt", "x.txt"}},
		{"inner double star", []string{"a**/*.txt"},
			[]string{"a/b/c/z.txt", "a/b/x.txt", "a/x.txt", "a/z.txt", `a\b.txt`, "a]x.txt", "ab.txt", "ab/x.txt", "abc/x.txt", "ax.txt"}},
		{"literal directory", []string{"internal/dispatch/asks"},
			[]string{"internal/dispatch/asks", "internal/dispatch/asks/a.go"}},
		{"trailing double star", []string{"docs/**"}, []string{"docs/a/b.md"}},
		{"leading double star", []string{"**/*.md"}, []string{"docs/a/b.md", "README.md", "a/b.md", "a/b/c.md"}},
		{"star stays in segment", []string{"*.md"}, []string{"README.md"}},
		{"workflow glob", []string{".github/workflows/*.yaml"}, []string{".github/workflows/ci.yaml"}},
		{"whole double star", []string{"a/**/z.txt"}, []string{"a/z.txt", "a/b/c/z.txt"}},
		{"empty list", nil, nil},
		{"union", []string{"docs/**", "*.md"}, []string{"docs/a/b.md", "README.md"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := manifest.Select(ctx, r, tc.patterns, paths)
			if err != nil {
				t.Fatal(err)
			}
			var selected []string
			for _, p := range paths {
				if got[p] {
					selected = append(selected, p)
				}
			}
			slices.Sort(selected)
			want := slices.Clone(tc.want)
			slices.Sort(want)
			if !slices.Equal(selected, want) || len(got) != len(want) {
				t.Errorf("Select(%q) = %q, want git's recorded %q", tc.patterns, selected, want)
			}
		})
	}
	missing := &gitx.Repo{Dir: dir, GitDir: filepath.Join(dir, "missing-store")}
	for _, tc := range []struct{ patterns, paths []string }{{nil, paths}, {[]string{"**"}, nil}} {
		if got, err := manifest.Select(ctx, missing, tc.patterns, tc.paths); err != nil || len(got) != 0 {
			t.Errorf("Select with empty input = %v, %v; want no paths and no git command", got, err)
		}
	}
}

func TestMaySharePath(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"docs/guide.md", "docs/guide.md", true},
		{"docs", "docs/guide/entry.md", true},
		{"docs/**", "docs", true},
		{"docs/*_list.go", "docs/one_list.go", true},
		{"docs/one*.go", "docs/*_list.go", true},
		{"docs/one*.go", "docs/two*.go", false},
		{"docs/guide", "docs/guide.md", false},
		{"api", "apicode/codes.go", false},
	} {
		if got, back := manifest.MaySharePath([]string{"other", tc.a}, []string{tc.b}), manifest.MaySharePath([]string{tc.b}, []string{"other", tc.a}); got != tc.want || back != tc.want {
			t.Errorf("MaySharePath of %s and %s = %v, and %v the other way, want %v", tc.a, tc.b, got, back, tc.want)
		}
	}
}
