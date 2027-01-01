package transform_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/splittest"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
	"github.com/sjawhar/legion/tools/moves/internal/transform"
)

const (
	splitGuide = "# The guide.\nRead each entry.\n\n# Alpha's reason.\nentry alpha\n  value 1\n\nentry beta\n  value 2\n"
	splitAlpha = "# Alpha's reason.\nentry alpha\n  value 1\n\n"
	splitBeta  = "entry beta\n  value 2\n"
	splitSkel  = "# The guide.\nRead each entry.\n\n@entry docs/guide/entry-alpha\n@entry docs/guide/entry-beta\n"
)

func splitMap() manifest.Manifest {
	return splittest.Map("20261201120000-guide", "docs/guide.md", "docs/guide", "^entry ")
}

func besideMap() manifest.Manifest {
	return splittest.Beside(splittest.JoinedMap("20261201120000-guide", "docs/guide.md", "docs", "^entry "), "docs/entry-*")
}

func TestSplitTransform(t *testing.T) {
	ctx := testrepo.Context(context.Background())

	t.Run("split", func(t *testing.T) {
		t.Parallel()
		r, dir, tree := repo(t, map[string]string{"docs/guide.md": splitGuide, "README.md": "readme\n"})
		tree, m := splittest.WithRegistry(t, r, tree, splittest.SourceMap("20261201120000-guide", "docs/guide.md", "docs/guide", "^entry "))
		got, err := transform.Apply(ctx, r, tree, m)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]string{
			"README.md":              "readme\n",
			"docs/guide.md":          splitSkel,
			"docs/guide/entry-alpha": splitAlpha,
			"docs/guide/entry-beta":  splitBeta,
			manifest.RegistryDir + "/" + m.ID + "/split.go": splittest.Splitter,
		}
		for p, content := range want {
			if out, err := r.Run(ctx, nil, "cat-file", "blob", got+":"+p); err != nil || string(out) != content {
				t.Fatalf("%s = %q (%v), want %q", p, out, err, content)
			}
		}
		if paths := testrepo.Paths(t, dir, got); len(paths) != len(want)+1 {
			t.Fatalf("the split tree holds %v", paths)
		}
		again, err := transform.Apply(ctx, r, got, m)
		if err != nil || again != got {
			t.Fatalf("a second application changed the tree: %s, %v; want %s", again, err, got)
		}
	})

	t.Run("split again by a map with a joiner", func(t *testing.T) {
		t.Parallel()
		r, _, tree := repo(t, map[string]string{"docs/guide.md": splitGuide, "README.md": "readme\n"})
		tree, m := splittest.WithRegistry(t, r, tree, splittest.JoinedMap("20261201120000-guide", "docs/guide.md", "docs/guide", "^entry "))
		got, err := transform.Apply(ctx, r, tree, m)
		if err != nil {
			t.Fatal(err)
		}
		if skeleton, err := r.Run(ctx, nil, "cat-file", "blob", got+":docs/guide.md"); err != nil || string(skeleton) != splitSkel {
			t.Fatalf("docs/guide.md = %q (%v), want the skeleton %q", skeleton, err, splitSkel)
		}
		again, err := transform.Apply(ctx, r, got, m)
		if err != nil || again != got {
			t.Fatalf("a second application changed the tree: %s, %v; want %s", again, err, got)
		}
	})

	t.Run("no shared file", func(t *testing.T) {
		t.Parallel()
		r, _, tree := repo(t, map[string]string{"README.md": "readme\n"})
		tree, m := splittest.WithRegistry(t, r, tree, splitMap())
		got, err := transform.Apply(ctx, r, tree, m)
		if err != nil || got != tree {
			t.Fatalf("Apply = %s, %v; want the tree %s as it was", got, err, tree)
		}
	})

	t.Run("the splitter's environment", func(t *testing.T) {
		t.Setenv("GOTOOLCHAIN", "auto")
		t.Setenv("GOPROXY", "https://proxy.example.invalid")
		t.Setenv("GOSUMDB", "sum.example.invalid")
		t.Setenv("GOWORK", "")
		t.Setenv("GOFLAGS", "-mod=mod")
		r, _, tree := repo(t, map[string]string{"docs/guide.md": splitGuide})
		m := splitMap()
		m.Splitter = []string{"sh", "-c", `[ "$GOTOOLCHAIN" = local ] && [ "$GOPROXY" = off ] && [ "$GOSUMDB" = off ] && [ "$GOWORK" = off ] &&
			[ "$GOFLAGS" = "-mod=mod -trimpath" ] || exit 9
			printf 'docs/guide.md\0' && cat && printf '\0'`}
		tree, m = splittest.WithRegistry(t, r, tree, m)
		got, err := transform.Apply(ctx, r, tree, m)
		if err != nil || got != tree {
			t.Fatalf("Apply = %s, %v; want the tree %s as it was", got, err, tree)
		}
	})

	t.Run("a program built once for its source", func(t *testing.T) {
		goCommand, err := exec.LookPath("go")
		if err != nil {
			t.Fatal(err)
		}
		bin, calls := t.TempDir(), filepath.Join(t.TempDir(), "calls")
		script := fmt.Sprintf("#!/bin/sh\necho \"$1\" >>'%s'\nexec '%s' \"$@\"\n", calls, goCommand)
		if err := os.WriteFile(filepath.Join(bin, "go"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		programs, remove, err := transform.WithGoPrograms(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := remove(); err != nil {
				t.Error(err)
			}
		}()
		otherLine := strings.ReplaceAll(splittest.Splitter, "@entry ", "@part ")
		embeds := strings.Replace(splittest.Splitter, "import (\n", "import (\n\t_ \"embed\"\n", 1) + "\n//go:embed split.go\nvar _ string\n"
		names := splittest.Splitter + "\nvar _ = \"//go:embed split.go\"\n"
		for _, step := range []struct {
			name, shared, source, skeleton, refusal string
			ctx                                     context.Context
			calls                                   []string
		}{
			{"each map runs go without the programs", "docs/guide.md", splittest.Splitter, splitSkel, "", ctx, []string{"run"}},
			{"the first map builds the program", "docs/guide.md", splittest.Splitter, splitSkel, "", programs, []string{"run", "build"}},
			{"a second map takes it", "docs/other.md", splittest.Splitter, splitSkel, "", programs, []string{"run", "build"}},
			{"another source is another program", "docs/guide.md", otherLine, strings.ReplaceAll(splitSkel, "@entry ", "@part "), "", programs,
				[]string{"run", "build", "build"}},
			{"a program that embeds a file stays with go run", "docs/guide.md", embeds, splitSkel, "", programs,
				[]string{"run", "build", "build", "run"}},
			{"a program that names the directive in a string is built", "docs/guide.md", names, splitSkel, "", programs,
				[]string{"run", "build", "build", "run", "build"}},
			{"go run says why a program does not build", "docs/guide.md", "package main\n\nfunc main() { split }\n", "", "undefined: split", programs,
				[]string{"run", "build", "build", "run", "build", "build", "run"}},
			{"go run says that a test file is no program", "docs/guide.md", splittest.Splitter, "", "cannot run *_test.go files", programs,
				[]string{"run", "build", "build", "run", "build", "build", "run", "run"}},
		} {
			r, _, tree := repo(t, map[string]string{step.shared: splitGuide})
			tree, m := splittest.WithRegistry(t, r, tree, splittest.SourceMap("20261201120000-guide", step.shared, "docs/guide", "^entry "))
			source, err := r.HashBlob(ctx, []byte(step.source))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(step.refusal, "_test.go") {
				m.Splitter[2] = "split_test.go"
			}
			dir := manifest.RegistryDir + "/" + m.ID
			if tree, err = r.EditTree(ctx, tree, []gitx.Edit{{Path: dir + "/" + m.Splitter[2], Mode: "100644", OID: source}}); err != nil {
				t.Fatal(err)
			}
			if m.Registry, err = r.Line(ctx, "rev-parse", "--verify", tree+":"+dir); err != nil {
				t.Fatal(err)
			}
			got, err := transform.Apply(step.ctx, r, tree, m)
			if step.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), step.refusal) {
					t.Fatalf("%s: Apply = %v, want a refusal that says %q", step.name, err, step.refusal)
				}
			} else {
				if err != nil {
					t.Fatalf("%s: %v", step.name, err)
				}
				if out, err := r.Run(ctx, nil, "cat-file", "blob", got+":"+step.shared); err != nil || string(out) != step.skeleton {
					t.Fatalf("%s: the skeleton is %q (%v), want %q", step.name, out, err, step.skeleton)
				}
			}
			ran, err := os.ReadFile(calls)
			if err != nil || !slices.Equal(strings.Fields(string(ran)), step.calls) {
				t.Fatalf("%s: go ran for %q (%v), want %q", step.name, strings.Fields(string(ran)), err, step.calls)
			}
		}
	})

	t.Run("occupied destination", func(t *testing.T) {
		t.Parallel()
		r, _, tree := repo(t, map[string]string{
			"docs/guide.md":               splitGuide,
			"docs/guide/entry-alpha":      "the branch's own alpha\n",
			"docs/guide/entry-beta/notes": "a directory where an entry goes\n",
		})
		tree, m := splittest.WithRegistry(t, r, tree, splitMap())
		_, err := transform.Apply(ctx, r, tree, m)
		var refusal *refuse.Refusal
		if !errors.As(err, &refusal) || refusal.Kind != "occupied-destination" || refusal.Next == "" {
			t.Fatalf("Apply = %v, want an occupied-destination refusal with a Next line", err)
		}
		for _, p := range []string{"docs/guide/entry-alpha", "docs/guide/entry-beta"} {
			if !strings.Contains(refusal.Reason, p) {
				t.Fatalf("the refusal does not name %s: %v", p, refusal)
			}
		}
	})

	t.Run("a destination holding a file the split does not write", func(t *testing.T) {
		t.Parallel()
		r, _, tree := repo(t, map[string]string{"docs/guide.md": splitGuide, "docs/guide/notes.yaml": "# notes\nkey: value\n"})
		tree, m := splittest.WithRegistry(t, r, tree, splitMap())
		_, err := transform.Apply(ctx, r, tree, m)
		var refusal *refuse.Refusal
		if !errors.As(err, &refusal) || refusal.Kind != "occupied-destination" || !strings.Contains(refusal.Reason, "docs/guide/notes.yaml") {
			t.Fatalf("Apply = %v, want an occupied-destination refusal naming docs/guide/notes.yaml", err)
		}
	})

	t.Run("a glob destination beside the directory's other files", func(t *testing.T) {
		t.Parallel()
		others := map[string]string{"README.md": "readme\n", "docs/index.md": "index\n", "docs/entry-notes/a.md": "notes\n"}
		files := maps.Clone(others)
		files["docs/guide.md"] = splitGuide
		r, dir, tree := repo(t, files)
		tree, m := splittest.WithRegistry(t, r, tree, besideMap())
		got, err := transform.Apply(ctx, r, tree, m)
		if err != nil {
			t.Fatal(err)
		}
		want := maps.Clone(others)
		want["docs/guide.md"] = "# The guide.\nRead each entry.\n\n@entry docs/entry-alpha\n@entry docs/entry-beta\n"
		want["docs/entry-alpha"] = splitAlpha
		want["docs/entry-beta"] = splitBeta
		var paths []string
		for _, p := range testrepo.Paths(t, dir, got) {
			if !strings.HasPrefix(p, manifest.RegistryDir+"/") {
				paths = append(paths, p)
			}
		}
		if !slices.Equal(paths, slices.Sorted(maps.Keys(want))) {
			t.Fatalf("the split tree holds %v outside the registry, want %v", paths, slices.Sorted(maps.Keys(want)))
		}
		for p, content := range want {
			if out, err := r.Run(ctx, nil, "cat-file", "blob", got+":"+p); err != nil || string(out) != content {
				t.Fatalf("%s = %q (%v), want %q", p, out, err, content)
			}
		}
		again, err := transform.Apply(ctx, r, got, m)
		if err != nil || again != got {
			t.Fatalf("a second application changed the tree: %s, %v; want %s", again, err, got)
		}
	})

	t.Run("a file a glob destination selects that the split does not write", func(t *testing.T) {
		t.Parallel()
		r, _, tree := repo(t, map[string]string{"docs/guide.md": splitGuide, "docs/index.md": "index\n", "docs/entry-zeta": "the branch's own zeta\n"})
		tree, m := splittest.WithRegistry(t, r, tree, besideMap())
		_, err := transform.Apply(ctx, r, tree, m)
		var refusal *refuse.Refusal
		if !errors.As(err, &refusal) || refusal.Kind != "occupied-destination" || !strings.Contains(refusal.Reason, "docs/entry-zeta: the tree holds a file there that is no entry of the split") ||
			strings.Contains(refusal.Reason, "docs/index.md") {
			t.Fatalf("Apply = %v, want an occupied-destination refusal naming docs/entry-zeta alone", err)
		}
	})

	t.Run("an entry outside a glob destination", func(t *testing.T) {
		t.Parallel()
		r, _, tree := repo(t, map[string]string{"docs/guide.md": splitGuide})
		tree, m := splittest.WithRegistry(t, r, tree, splittest.Beside(besideMap(), "docs/entry-a*"))
		_, err := transform.Apply(ctx, r, tree, m)
		var refusal *refuse.Refusal
		if !errors.As(err, &refusal) || refusal.Kind != "malformed-split" ||
			!strings.Contains(refusal.Reason, "record 2 (docs/entry-beta): an entry outside the map's destinations (docs/entry-a*)") {
			t.Fatalf("Apply = %v, want a malformed-split refusal naming docs/entry-beta", err)
		}
	})

	t.Run("a join of the files a glob destination selects", func(t *testing.T) {
		t.Parallel()
		r, _, tree := repo(t, map[string]string{
			"docs/guide.md":    "# The guide.\n\n@entry docs/entry-alpha\n",
			"docs/entry-alpha": splitAlpha,
			"docs/entry-zeta":  "entry zeta\n",
			"docs/index.md":    "index\n",
		})
		tree, m := splittest.WithRegistry(t, r, tree, besideMap())
		_, err := transform.Rejoin(ctx, r, tree, m)
		var refusal *refuse.Refusal
		if !errors.As(err, &refusal) || refusal.Kind != "malformed-split" ||
			!strings.Contains(refusal.Reason, "does not join docs/guide.md and the files its destinations select (docs/entry-*)") ||
			!strings.Contains(refusal.Next, "make docs/guide.md and the entry files its destinations (docs/entry-*) select join again") {
			t.Fatalf("Rejoin = %v, want a malformed-split refusal naming the files docs/entry-* selects", err)
		}
	})

	t.Run("bad map", func(t *testing.T) {
		t.Parallel()
		r, _, tree := repo(t, map[string]string{"docs/guide.md": splitGuide})
		tree, good := splittest.WithRegistry(t, r, tree, splitMap())
		for _, tc := range []struct {
			name, says string
			edit       func(*manifest.Manifest)
		}{
			{"two sources", "one shared file", func(m *manifest.Manifest) { m.Sources = append(m.Sources, "docs/other.md") }},
			{"no splitter", "splitter", func(m *manifest.Manifest) { m.Splitter = nil }},
			{"an unknown settle rule", "squash", func(m *manifest.Manifest) { m.Settle = []string{"removed", "squash"} }},
			{"a settle rule twice", "removed", func(m *manifest.Manifest) { m.Settle = []string{"removed", "removed"} }},
			{"a glob in sources", "source docs/guide*.md holds a glob character", func(m *manifest.Manifest) { m.Sources = []string{"docs/guide*.md"} }},
			{"a glob destination in another directory", "destination other/entry-* is a glob outside docs, the shared file's directory",
				func(m *manifest.Manifest) { m.Destinations = []string{"other/entry-*"} }},
			{"a glob outside a destination's last segment", "destination docs/*/entry holds a glob outside its last segment",
				func(m *manifest.Manifest) { m.Destinations = []string{"docs/*/entry"} }},
			{"a ** destination", "destination docs/** holds **", func(m *manifest.Manifest) { m.Destinations = []string{"docs/**"} }},
			{"a glob destination that selects the shared file", "destination docs/*.md selects the shared file docs/guide.md",
				func(m *manifest.Manifest) { m.Destinations = []string{"docs/*.md"} }},
			{"a negated-class destination that selects the shared file", "destination docs/[!e]*.md selects the shared file docs/guide.md",
				func(m *manifest.Manifest) { m.Destinations = []string{"docs/[!e]*.md"} }},
			{"a character-class destination that selects the shared file", "destination docs/[[:lower:]]uide.md selects the shared file docs/guide.md",
				func(m *manifest.Manifest) { m.Destinations = []string{"docs/[[:lower:]]uide.md"} }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				m := good
				m.Sources, m.Splitter, m.Settle = slices.Clone(good.Sources), slices.Clone(good.Splitter), slices.Clone(good.Settle)
				tc.edit(&m)
				_, err := transform.Apply(ctx, r, tree, m)
				var refusal *refuse.Refusal
				if !errors.As(err, &refusal) || refusal.Kind != "bad-move-map" || !strings.Contains(refusal.Reason, tc.says) || refusal.Next == "" {
					t.Fatalf("Apply = %v, want a bad-move-map refusal saying %q with a Next line", err, tc.says)
				}
			})
		}
	})

	t.Run("a glob destination whose [ no ] closes", func(t *testing.T) {
		t.Parallel()
		bracket := splittest.Beside(splittest.JoinedMap("20261201120000-guide", "docs/guide.md", "docs", "^entry "), "docs/entry-[")
		t.Run("beside a file of that name", func(t *testing.T) {
			t.Parallel()
			r, dir, tree := repo(t, map[string]string{"docs/guide.md": "# The guide.\n\n@entry docs/entry-[\n", "docs/entry-[": "entry bracket\n"})
			tree, m := splittest.WithRegistry(t, r, tree, bracket)
			got, err := transform.Rejoin(ctx, r, tree, m)
			if err != nil {
				t.Fatal(err)
			}
			var paths []string
			for _, p := range testrepo.Paths(t, dir, got) {
				if !strings.HasPrefix(p, manifest.RegistryDir+"/") {
					paths = append(paths, p)
				}
			}
			joined, err := r.Run(ctx, nil, "cat-file", "blob", got+":docs/guide.md")
			if !slices.Equal(paths, []string{"docs/guide.md"}) || err != nil || string(joined) != "# The guide.\n\nentry bracket\n" {
				t.Fatalf("Rejoin gives a tree holding %v outside the registry, docs/guide.md = %q (%v); want docs/guide.md alone, joined with docs/entry-[", paths, joined, err)
			}
		})
		t.Run("with no file of that name", func(t *testing.T) {
			t.Parallel()
			r, _, tree := repo(t, map[string]string{"docs/guide.md": splitGuide})
			tree, m := splittest.WithRegistry(t, r, tree, bracket)
			if got, err := transform.Rejoin(ctx, r, tree, m); err != nil || got != tree {
				t.Fatalf("Rejoin = %s, %v; want the tree %s as it was, since the destination selects no file", got, err, tree)
			}
			_, err := transform.Apply(ctx, r, tree, m)
			const outside = "output the carry cannot place:\n" +
				"  record 1 (docs/entry-alpha): an entry outside the map's destinations (docs/entry-[)\n" +
				"  record 2 (docs/entry-beta): an entry outside the map's destinations (docs/entry-[)"
			var refusal *refuse.Refusal
			if !errors.As(err, &refusal) || refusal.Kind != "malformed-split" || !strings.HasSuffix(refusal.Reason, outside) || refusal.Next == "" {
				t.Fatalf("Apply = %v, want a malformed-split refusal whose reason ends %q, with a Next line", err, outside)
			}
		})
	})

	t.Run("no registry tree", func(t *testing.T) {
		t.Parallel()
		r, _, tree := repo(t, map[string]string{"docs/guide.md": splitGuide})
		m := splitMap()
		_, err := transform.Apply(ctx, r, tree, m)
		var refusal *refuse.Refusal
		if err == nil || errors.As(err, &refusal) || !strings.Contains(err.Error(), "registry") {
			t.Fatalf("Apply = %v, want an error, not a refusal, naming the missing registry tree", err)
		}
	})
}

func TestJoinNamesAStartForEachRun(t *testing.T) {
	t.Parallel()
	ctx := testrepo.Context(context.Background())
	r, _, tree := repo(t, map[string]string{"docs/guide.md": splitGuide})
	const whole = "entry alpha\nentry beta\nentry alpha, again\n"
	records := []transform.Record{
		{Path: "docs/entry-alpha", Content: []byte("entry alpha\nentry alpha, again\n")},
		{Path: "docs/entry-beta", Content: []byte("entry beta\n")},
		{Path: "docs/guide.md", Content: []byte("@entry docs/entry-alpha\n@entry docs/entry-beta\n@entry docs/entry-alpha\n")},
	}
	join := func(t *testing.T, starts ...string) ([]byte, []transform.EntryStart, error) {
		t.Helper()
		m := besideMap()
		m.Joiner = append([]string{"sh", "-c", `cat > /dev/null; printf '%s\0' "$@"`, "joiner", whole}, starts...)
		_, m = splittest.WithRegistry(t, r, tree, m)
		return transform.Join(ctx, r, m, records)
	}

	t.Run("a start for each run", func(t *testing.T) {
		got, starts, err := join(t, "docs/entry-alpha", "1", "docs/entry-alpha", "3", "docs/entry-beta", "2")
		if err != nil || string(got) != whole {
			t.Fatalf("Join = %q, %v; want the joiner's file", got, err)
		}
		want := []transform.EntryStart{{Path: "docs/entry-alpha", Line: 1}, {Path: "docs/entry-alpha", Line: 3}, {Path: "docs/entry-beta", Line: 2}}
		if !slices.Equal(starts, want) {
			t.Fatalf("Join gives the starts %v, want %v", starts, want)
		}
	})

	for _, tc := range []struct {
		name   string
		starts []string
		says   string
	}{
		{name: "starts of one path out of order", starts: []string{"docs/entry-alpha", "3", "docs/entry-alpha", "1", "docs/entry-beta", "2"},
			says: "start 2 (docs/entry-alpha): line 1 does not follow line 3, the start of docs/entry-alpha before it"},
		{name: "a path named again after another path", starts: []string{"docs/entry-alpha", "1", "docs/entry-beta", "2", "docs/entry-alpha", "3"},
			says: `the starts name the entries ["docs/entry-alpha", "docs/entry-beta", "docs/entry-alpha"], and the joiner was given ["docs/entry-alpha", "docs/entry-beta"], in that order`},
		{name: "a start after the last line", starts: []string{"docs/entry-alpha", "1", "docs/entry-alpha", "3", "docs/entry-beta", "4"},
			says: "start 3 (docs/entry-beta): line 4 is outside the shared file's 3 lines"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := join(t, tc.starts...)
			var failed *transform.JoinFailure
			if !errors.As(err, &failed) || !strings.Contains(failed.Reason, "not the joiner protocol's") || !strings.Contains(failed.Reason, tc.says) {
				t.Fatalf("Join = %v, want a failed join saying %q", err, tc.says)
			}
		})
	}
}
