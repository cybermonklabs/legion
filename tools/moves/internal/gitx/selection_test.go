package gitx_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
)

// Paths from different trees can include several generations of file/directory conflicts.
// Every path survives selection, including duplicates and names that require NUL records.
func TestSelectPathsLayers(t *testing.T) {
	t.Parallel()
	ctx := testrepo.Context(context.Background())
	dir := testrepo.Init(t, map[string]string{"tracked.txt": "untouched\n"})
	r := open(t, dir)
	before, err := os.ReadFile(filepath.Join(r.GitDir, "index"))
	if err != nil {
		t.Fatal(err)
	}
	bare := t.TempDir()
	testrepo.Git(t, bare, "clone", "-q", "--bare", dir, ".")
	paths := []string{"a/b/c/d", "a/b", "a", "a/b/c", "a/b2", "aa/file", "a", "line\nname", "tab\tname", "café", "invalid-\xff"}
	for _, repo := range []*gitx.Repo{r, {Dir: bare, GitDir: bare}} {
		all, err := repo.SelectPaths(ctx, nil, paths)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range paths {
			if !all[p] {
				t.Errorf("SelectPaths dropped %q", p)
			}
		}
		if len(all) != len(paths)-1 {
			t.Errorf("SelectPaths returned %d paths, want %d distinct input paths", len(all), len(paths)-1)
		}
		selected, err := repo.SelectPaths(ctx, []string{":(literal)a/b"}, paths)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]bool{"a/b": true, "a/b/c": true, "a/b/c/d": true}
		if len(selected) != len(want) {
			t.Errorf("literal a/b selected %v, want %v", selected, want)
		}
		for p := range want {
			if !selected[p] {
				t.Errorf("literal a/b did not select %q", p)
			}
		}
		if _, err := repo.SelectPaths(ctx, []string{":(unknown-magic)a"}, paths); err == nil {
			t.Error("SelectPaths accepted invalid pathspec magic")
		}
	}
	after, err := os.ReadFile(filepath.Join(r.GitDir, "index"))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("SelectPaths changed the checkout index: %v", err)
	}
	if got := testrepo.Read(t, dir, "tracked.txt"); got != "untouched\n" {
		t.Fatalf("SelectPaths changed the work tree to %q", got)
	}
	missing := &gitx.Repo{Dir: dir, GitDir: filepath.Join(dir, "missing")}
	if got, err := missing.SelectPaths(ctx, []string{":(glob)**"}, nil); err != nil || len(got) != 0 {
		t.Fatalf("SelectPaths with no paths = %v, %v; want no git command", got, err)
	}
}

// DiffNames distinguishes equality, differences and failures, and never hides a pure rename.
func TestDiffNamesExitCodes(t *testing.T) {
	t.Parallel()
	ctx := testrepo.Context(context.Background())
	dir := testrepo.Init(t, map[string]string{"old.txt": "same bytes\n", "registry/map.json": "old\n"})
	r := open(t, dir)
	base := testrepo.Git(t, dir, "rev-parse", "HEAD")
	head := testrepo.Commit(t, dir, map[string]string{"new.txt": "same bytes\n", "registry/map.json": "new\n"}, []string{"old.txt"}, "rename")
	bare := t.TempDir()
	testrepo.Git(t, bare, "clone", "-q", "--bare", dir, ".")
	for _, repo := range []*gitx.Repo{r, {Dir: bare, GitDir: bare}} {
		if got, err := repo.DiffNames(ctx, base, base, nil); err != nil || len(got) != 0 {
			t.Errorf("equal trees = %q, %v; want no differences", got, err)
		}
		got, err := repo.DiffNames(ctx, base, head, []string{".", ":(exclude,literal)registry"})
		if err != nil || !slices.Equal(got, []string{"new.txt", "old.txt"}) {
			t.Errorf("renamed file = %q, %v; want new.txt and old.txt", got, err)
		}
		if got, err := repo.DiffNames(ctx, base, "no-such-object", nil); err == nil {
			t.Errorf("missing object = %q, nil; want a git error", got)
		}
	}
}
