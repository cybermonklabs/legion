package transform_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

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

// A file_split runs the map's splitter from the map's registry directory on the tree's copy of
// the shared file: each entry lands at its own path, the skeleton replaces the shared file, and
// every other path is left as it was. Applied again, it changes nothing, and a tree with no shared
// file is left as it is.
func TestSplitTransform(t *testing.T) {
	testrepo.Isolate(t)
	ctx := context.Background()

	t.Run("split", func(t *testing.T) {
		r, dir, tree := repo(t, map[string]string{"docs/guide.md": splitGuide, "README.md": "readme\n"})
		tree, m := splittest.WithRegistry(t, r, tree, splitMap(), nil)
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

	t.Run("no shared file", func(t *testing.T) {
		r, _, tree := repo(t, map[string]string{"README.md": "readme\n"})
		tree, m := splittest.WithRegistry(t, r, tree, splitMap(), nil)
		got, err := transform.Apply(ctx, r, tree, m)
		if err != nil || got != tree {
			t.Fatalf("Apply = %s, %v; want the tree %s as it was", got, err, tree)
		}
	})

	t.Run("occupied destination", func(t *testing.T) {
		r, _, tree := repo(t, map[string]string{
			"docs/guide.md":               splitGuide,
			"docs/guide/entry-alpha":      "the branch's own alpha\n",
			"docs/guide/entry-beta/notes": "a directory where an entry goes\n",
		})
		tree, m := splittest.WithRegistry(t, r, tree, splitMap(), nil)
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

	t.Run("bad map", func(t *testing.T) {
		r, _, tree := repo(t, map[string]string{"docs/guide.md": splitGuide})
		tree, good := splittest.WithRegistry(t, r, tree, splitMap(), nil)
		for _, tc := range []struct {
			name, says string
			edit       func(*manifest.Manifest)
		}{
			{"two sources", "one shared file", func(m *manifest.Manifest) { m.Sources = append(m.Sources, "docs/other.md") }},
			{"no splitter", "splitter", func(m *manifest.Manifest) { m.Splitter = nil }},
			{"an unknown settle rule", "squash", func(m *manifest.Manifest) { m.Settle = []string{"removed", "squash"} }},
			{"a settle rule twice", "removed", func(m *manifest.Manifest) { m.Settle = []string{"removed", "removed"} }},
			{"no registry tree", "registry", func(m *manifest.Manifest) { m.Registry = "" }},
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
}
