package vcs_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/cybermonklabs/legion/tools/moves/internal/testrepo"
	"github.com/cybermonklabs/legion/tools/moves/internal/vcs"
)

func TestDetectTakesTheInnermostCheckout(t *testing.T) {
	testrepo.RequireJJ(t)
	t.Parallel()
	ctx := testrepo.Context(context.Background())

	t.Run("a git worktree inside a jj workspace", func(t *testing.T) {
		t.Parallel()
		h := jjHistory(t, true)
		inner := filepath.Join(h.dir, "inner")
		testrepo.Git(t, h.dir, "worktree", "add", "-q", "--detach", inner, h.head)
		co, err := vcs.Detect(ctx, inner)
		if err != nil {
			t.Fatal(err)
		}
		if co.Root() != inner || co.DefaultTarget() != "origin/main" {
			t.Fatalf("Detect(%s) = root %s, target %s; want the git worktree itself, target origin/main", inner, co.Root(), co.DefaultTarget())
		}
	})

	t.Run("a jj workspace inside a git checkout's tree", func(t *testing.T) {
		t.Parallel()
		outer := testrepo.Init(t, map[string]string{"f.txt": "f\n"})
		sub := filepath.Join(outer, "sub")
		testrepo.JJ(t, outer, "git", "init", "--no-colocate", "sub")
		co, err := vcs.Detect(ctx, sub)
		if err != nil {
			t.Fatal(err)
		}
		root, _ := filepath.EvalSymlinks(sub)
		if co.Root() != root || co.DefaultTarget() != `remote_bookmarks(exact:"main", exact:"origin")` {
			t.Fatalf("Detect(%s) = root %s, target %s; want the jj workspace and origin's main branch", sub, co.Root(), co.DefaultTarget())
		}
	})
}
