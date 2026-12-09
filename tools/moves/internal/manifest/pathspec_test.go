package manifest_test

import (
	"context"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/internal/testcheckout"
	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
)

// TestMain runs in the checkout's package directory so TestMatchRegistryUnchanged reads the
// real HEAD tree and registry under Bazel too.
func TestMain(m *testing.M) {
	testcheckout.Main(m, "pathspec_test.go")
}

// The same universe includes a file and its descendants: a union of paths from two trees, or
// splitter output, need not be a tree git can put in one index without dropping an ancestor.
func TestMatchPathspec(t *testing.T) {
	testrepo.Isolate(t)
	ctx := context.Background()
	dir := testrepo.Init(t, map[string]string{"tracked.txt": "tracked\n"})
	r, err := gitx.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	paths := []string{
		`a\b.txt`, "ab.txt", "ax.txt", "bx.txt", "!x.txt", "a]x.txt", "x.txt", "1x.txt",
		"a/x.txt", "ab/x.txt", "abc/x.txt", "a/b/x.txt", "a/z.txt", "a/b/c/z.txt",
		"internal/dispatch/asks", "internal/dispatch/asks/a.go", "internal/dispatch/askstats/a.go",
		"docs", "docs/a/b.md", "README.md", "a/b.md", "a/b/c.md", ".github/workflows/ci.yaml",
	}
	for _, tc := range []struct {
		name      string
		patterns  []string
		want, old []string
	}{
		{"backslash", []string{`a\b.txt`}, []string{`a\b.txt`}, []string{`a\b.txt`}},
		{"negated class", []string{"[!a]*.txt"},
			[]string{"!x.txt", "1x.txt", "bx.txt", "x.txt"},
			[]string{`a\b.txt`, "ab.txt", "ax.txt", "!x.txt", "a]x.txt"}},
		{"POSIX class", []string{"[[:alpha:]]*.txt"},
			[]string{`a\b.txt`, "a]x.txt", "ab.txt", "ax.txt", "bx.txt", "x.txt"}, []string{"a]x.txt"}},
		{"inner double star", []string{"a**/*.txt"},
			[]string{"a/b/c/z.txt", "a/b/x.txt", "a/x.txt", "a/z.txt", `a\b.txt`, "a]x.txt", "ab.txt", "ab/x.txt", "abc/x.txt", "ax.txt"},
			[]string{"a/x.txt", "ab/x.txt", "abc/x.txt", "a/z.txt"}},
		{"literal directory", []string{"internal/dispatch/asks"},
			[]string{"internal/dispatch/asks", "internal/dispatch/asks/a.go"}, []string{"internal/dispatch/asks", "internal/dispatch/asks/a.go"}},
		{"trailing double star", []string{"docs/**"}, []string{"docs/a/b.md"}, []string{"docs/a/b.md"}},
		{"leading double star", []string{"**/*.md"},
			[]string{"docs/a/b.md", "README.md", "a/b.md", "a/b/c.md"}, []string{"docs/a/b.md", "README.md", "a/b.md", "a/b/c.md"}},
		{"star stays in segment", []string{"*.md"}, []string{"README.md"}, []string{"README.md"}},
		{"workflow glob", []string{".github/workflows/*.yaml"},
			[]string{".github/workflows/ci.yaml"}, []string{".github/workflows/ci.yaml"}},
		{"whole double star", []string{"a/**/z.txt"},
			[]string{"a/z.txt", "a/b/c/z.txt"}, []string{"a/z.txt", "a/b/c/z.txt"}},
		{"empty list", nil, nil, nil},
		{"union", []string{"docs/**", "*.md"},
			[]string{"docs/a/b.md", "README.md"}, []string{"docs/a/b.md", "README.md"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := manifest.Select(ctx, r, tc.patterns, paths)
			if err != nil {
				t.Fatal(err)
			}
			var selected, old []string
			for _, p := range paths {
				if got[p] {
					selected = append(selected, p)
				}
				if slices.ContainsFunc(tc.patterns, func(pattern string) bool { return oldMatch(pattern, p) }) {
					old = append(old, p)
				}
			}
			slices.Sort(selected)
			slices.Sort(old)
			want, wantOld := slices.Clone(tc.want), slices.Clone(tc.old)
			slices.Sort(want)
			slices.Sort(wantOld)
			if !slices.Equal(selected, want) || len(got) != len(want) {
				t.Errorf("Select(%q) = %q, want git's recorded %q", tc.patterns, selected, want)
			}
			if !slices.Equal(old, wantOld) {
				t.Errorf("frozen matcher(%q) = %q, want recorded %q", tc.patterns, old, wantOld)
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

// Every field of every registry map is checked against the frozen matcher over HEAD's full
// tree. The README maps give the test real patterns even when the registry holds no maps.
func TestMatchRegistryUnchanged(t *testing.T) {
	testrepo.Isolate(t)
	ctx := context.Background()
	r, err := gitx.Open(ctx, "../../../..")
	if err != nil {
		t.Fatal(err)
	}
	entries, err := r.LsTree(ctx, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	paths := make([]string, len(entries))
	for i, e := range entries {
		paths[i] = e.Path
	}
	ids, err := manifest.RegistryIDs(ctx, r, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	var maps []manifest.Manifest
	for _, id := range ids {
		m, err := manifest.Read(ctx, r, "HEAD", id)
		if err != nil {
			t.Fatal(err)
		}
		maps = append(maps, m.Manifest)
	}
	registryCount := len(maps)
	maps = append(maps,
		manifest.Manifest{
			ID:           "README file_rename",
			Sources:      []string{"packages/envoy/internal/dispatch/asks"},
			Destinations: []string{"packages/envoy/internal/dispatch/modules/asks"},
			NonGoTargets: []string{".dispatch/architecture/dispatch-model.md", ".github/workflows/docs-pages.yaml", "packages/dispatch/e2e/acceptance/root-deletes.txt"},
			Reads:        []string{"packages/envoy/**"},
			Writes:       []string{"packages/envoy", ".dispatch/architecture/dispatch-model.md", ".github/workflows/docs-pages.yaml", "packages/dispatch/e2e/acceptance/root-deletes.txt"},
		},
		manifest.Manifest{
			ID:           "README file_split",
			Sources:      []string{"packages/envoy/cmd/dispatch/README.md"},
			Destinations: []string{"packages/envoy/cmd/dispatch/readme"},
			Reads:        []string{"packages/envoy/cmd/dispatch/README.md"},
			Writes:       []string{"packages/envoy/cmd/dispatch/README.md", "packages/envoy/cmd/dispatch/readme"},
		},
		manifest.Manifest{
			ID:           "README go_decl_extract",
			Sources:      []string{"packages/envoy/internal/dispatch/model", "packages/envoy/internal/dispatch/model/anchor_test.go"},
			Destinations: []string{"packages/envoy/dispatch/wire/anchors/anchor.go", "packages/envoy/dispatch/wire/anchors/anchor_test.go"},
			Reads:        []string{"packages/envoy/internal/dispatch/model"},
			Writes:       []string{"packages/envoy/internal/dispatch/model", "packages/envoy/dispatch/wire/anchors"},
		},
	)
	patterns := 0
	for _, m := range maps {
		for _, field := range []struct {
			name     string
			patterns []string
		}{{"sources", m.Sources}, {"destinations", m.Destinations}, {"reads", m.Reads}, {"writes", m.Writes}, {"non_go_targets", m.NonGoTargets}} {
			for _, pattern := range field.patterns {
				patterns++
				got, err := manifest.Select(ctx, r, []string{pattern}, paths)
				if err != nil {
					t.Fatalf("%s %s %q: %v", m.ID, field.name, pattern, err)
				}
				for _, p := range paths {
					want := oldMatch(pattern, p)
					if got[p] != want {
						t.Errorf("%s %s %q selects %q = %v, frozen matcher = %v", m.ID, field.name, pattern, p, got[p], want)
					}
				}
			}
		}
	}
	t.Logf("checked %d registry maps and 3 README maps, %d patterns over %d HEAD paths", registryCount, patterns, len(paths))
}

// This test-only matcher is frozen so registry maps cannot silently change their selection.
func oldMatch(pattern, p string) bool {
	if !strings.ContainsAny(pattern, "*?[") {
		return manifest.Under(p, pattern)
	}
	return oldMatchSegments(strings.Split(pattern, "/"), strings.Split(p, "/"))
}

func oldMatchSegments(pattern, p []string) bool {
	for len(pattern) > 0 {
		if pattern[0] == "**" {
			if len(pattern) == 1 {
				return len(p) > 0
			}
			for skip := 0; skip <= len(p); skip++ {
				if oldMatchSegments(pattern[1:], p[skip:]) {
					return true
				}
			}
			return false
		}
		if len(p) == 0 {
			return false
		}
		if ok, err := path.Match(pattern[0], p[0]); err != nil || !ok {
			return false
		}
		pattern, p = pattern[1:], p[1:]
	}
	return len(p) == 0
}
