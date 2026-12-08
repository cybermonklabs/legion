package check_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/check"
	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
)

// The comparison excludes only the map's registry directory, never all of tools/. Pure
// renames name both paths, and unreadable git objects are errors, not regeneration mismatches.
func TestMapTestGitDiff(t *testing.T) {
	testrepo.Isolate(t)
	ctx := context.Background()
	x := newRepoOf(t, map[string]string{
		"tools/old/a.txt":   "a\n",
		"tools/outside.txt": "outside\n",
		"README.md":         "readme\n",
	})
	m := manifest.Manifest{
		ID: moveID, Kind: manifest.FileRename,
		Sources: []string{"tools/old"}, Destinations: []string{"tools/new"},
		Writes: []string{"tools/old", "tools/new"},
	}
	good := testrepo.MoveCommit(t, x.r, x.main, m)
	mapAtHead := loaded(t, x, good)
	if err := check.CheckRegenerates(ctx, x.r, good, x.main, mapAtHead); err != nil {
		t.Fatalf("the map applied to its base fails: %v", err)
	}
	ownDirectory := edit(t, x, good, map[string]string{mapAtHead.Dir + "/notes.txt": "registry data\n"})
	if err := check.CheckRegenerates(ctx, x.r, commitOn(t, x, ownDirectory, x.main), x.main, mapAtHead); err != nil {
		t.Fatalf("the map's own registry directory was not excluded: %v", err)
	}
	for _, tc := range []struct {
		name    string
		files   map[string]string
		rename  bool
		paths   []string
		wording string
	}{
		{"hand edit inside writes", map[string]string{"tools/new/a.txt": "hand edit\n"}, false,
			[]string{"tools/new/a.txt"}, "the head differs from what the map makes of the merge base"},
		{"change outside writes", map[string]string{"tools/outside.txt": "hand edit\n"}, false,
			[]string{"tools/outside.txt"}, "outside the map's writes"},
		{"only a renamed file", nil, true,
			[]string{"tools/new/a.txt", "tools/new/renamed.txt"}, "the head differs from what the map makes of the merge base"},
		{"sibling registry directory", map[string]string{mapAtHead.Dir + "-sibling/notes.txt": "not this map\n"}, false,
			[]string{mapAtHead.Dir + "-sibling/notes.txt"}, "outside the map's writes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := edit(t, x, good, tc.files)
			if tc.rename {
				oid := testrepo.Git(t, x.dir, "rev-parse", good+":tools/new/a.txt")
				var err error
				tree, err = x.r.EditTree(ctx, tree, []gitx.Edit{
					{Path: "tools/new/a.txt", Delete: true},
					{Path: "tools/new/renamed.txt", Mode: "100644", OID: oid},
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			err := check.CheckRegenerates(ctx, x.r, commitOn(t, x, tree, x.main), x.main, mapAtHead)
			var mismatch *check.RegenerationMismatch
			if !errors.As(err, &mismatch) {
				t.Fatalf("CheckRegenerates = %T %v, want *check.RegenerationMismatch", err, err)
			}
			for _, p := range append(tc.paths, tc.wording) {
				if !strings.Contains(err.Error(), p) {
					t.Errorf("mismatch does not name %q: %v", p, err)
				}
			}
		})
	}
	for _, tc := range []struct{ name, head, main string }{
		{"missing head", "no-such-head", x.main},
		{"missing main", good, "no-such-main"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := check.CheckRegenerates(ctx, x.r, tc.head, tc.main, mapAtHead)
			var mismatch *check.RegenerationMismatch
			if err == nil || errors.As(err, &mismatch) {
				t.Fatalf("git error = %T %v, want an error other than RegenerationMismatch", err, err)
			}
		})
	}
	t.Run("git diff cannot read the head tree", func(t *testing.T) {
		tree := edit(t, x, good, map[string]string{"unreadable-tree.txt": "unique head tree\n"})
		head := commitOn(t, x, tree, x.main)
		if err := os.Remove(filepath.Join(x.r.GitDir, "objects", tree[:2], tree[2:])); err != nil {
			t.Fatal(err)
		}
		err := check.CheckRegenerates(ctx, x.r, head, x.main, mapAtHead)
		var mismatch *check.RegenerationMismatch
		if err == nil || errors.As(err, &mismatch) {
			t.Fatalf("unreadable tree = %T %v, want a git error, not RegenerationMismatch", err, err)
		}
	})
}
