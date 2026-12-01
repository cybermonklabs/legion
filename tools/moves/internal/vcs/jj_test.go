package vcs_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
	"github.com/sjawhar/legion/tools/moves/internal/vcs"
)

// jjHistory is gitHistory in a jj workspace: main is a bookmark on U, and @ is an empty commit
// on H, as a branch owner's workspace stands when it takes main forward.
func jjHistory(t *testing.T, colocate bool) history {
	t.Helper()
	dir := t.TempDir()
	mode := "--no-colocate"
	if colocate {
		mode = "--colocate"
	}
	testrepo.JJ(t, dir, "git", "init", mode, ".")
	id := func() string { return testrepo.JJ(t, dir, "log", "--no-graph", "-r", "@", "-T", "commit_id") }
	testrepo.Write(t, dir, map[string]string{"f.txt": "l1\nl2\nl3\n", "g.txt": "g\n"})
	testrepo.JJ(t, dir, "describe", "-m", "base")
	base := id()
	testrepo.JJ(t, dir, "new")
	testrepo.Write(t, dir, map[string]string{"f.txt": "l1\nU\nl3\n", "u.txt": "u\n"})
	testrepo.JJ(t, dir, "describe", "-m", "upstream")
	upstream := id()
	testrepo.JJ(t, dir, "bookmark", "create", "main", "-r", "@")
	testrepo.JJ(t, dir, "new", base)
	testrepo.Write(t, dir, map[string]string{"f.txt": "l1\nH\nl3\n", "h.txt": "h\n"})
	testrepo.JJ(t, dir, "describe", "-m", "branch")
	head := id()
	testrepo.JJ(t, dir, "new")
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return history{dir: root, base: base, head: head, upstream: upstream}
}

// dirRenameHistory is a jj workspace whose target U renames old/ to new/ while the branch H adds
// old/c.txt, as jjHistory stands. With content, both sides also edit line 2 of f.txt.
func dirRenameHistory(t *testing.T, colocate, content bool) history {
	t.Helper()
	dir := t.TempDir()
	mode := "--no-colocate"
	if colocate {
		mode = "--colocate"
	}
	testrepo.JJ(t, dir, "git", "init", mode, ".")
	id := func() string { return testrepo.JJ(t, dir, "log", "--no-graph", "-r", "@", "-T", "commit_id") }
	testrepo.Write(t, dir, map[string]string{"f.txt": "l1\nl2\nl3\n", "old/a.txt": "a\n", "old/b.txt": "b\n"})
	testrepo.JJ(t, dir, "describe", "-m", "base")
	base := id()
	testrepo.JJ(t, dir, "new")
	testrepo.Write(t, dir, map[string]string{"new/a.txt": "a\n", "new/b.txt": "b\n"})
	if err := os.RemoveAll(filepath.Join(dir, "old")); err != nil {
		t.Fatal(err)
	}
	if content {
		testrepo.Write(t, dir, map[string]string{"f.txt": "l1\nU\nl3\n"})
	}
	testrepo.JJ(t, dir, "describe", "-m", "the target renames old/ to new/")
	upstream := id()
	testrepo.JJ(t, dir, "bookmark", "create", "main", "-r", "@")
	testrepo.JJ(t, dir, "new", base)
	testrepo.Write(t, dir, map[string]string{"old/c.txt": "c by the branch\n"})
	if content {
		testrepo.Write(t, dir, map[string]string{"f.txt": "l1\nH\nl3\n"})
	}
	testrepo.JJ(t, dir, "describe", "-m", "the branch adds old/c.txt")
	head := id()
	testrepo.JJ(t, dir, "new")
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return history{dir: root, base: base, head: head, upstream: upstream}
}

// noCarryLeftovers fails the test where a ref or bookmark the carry names is left behind.
func noCarryLeftovers(t *testing.T, dir string) {
	t.Helper()
	ctx := context.Background()
	r, err := gitx.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	refs, err := r.Line(ctx, "for-each-ref", "refs/heads/legion-carry/")
	if err != nil || refs != "" {
		t.Fatalf("refs under refs/heads/legion-carry/ are left: %q, %v", refs, err)
	}
	if bookmarks := testrepo.JJ(t, dir, "bookmark", "list", "--all", "-T", `name ++ "\n"`); strings.Contains(bookmarks, "legion-carry") {
		t.Fatalf("legion-carry bookmarks are left:\n%s", bookmarks)
	}
}

func parentsOf(t *testing.T, dir, revset string) string {
	t.Helper()
	return testrepo.JJ(t, dir, "log", "--no-graph", "-r", revset, "-T", `parents.map(|c| c.commit_id()).join(" ")`)
}

func TestJJAdapter(t *testing.T) {
	testrepo.RequireJJ(t)
	testrepo.Isolate(t)
	ctx := context.Background()
	for _, colocate := range []bool{true, false} {
		name := "no-colocate"
		if colocate {
			name = "colocate"
		}
		t.Run(name, func(t *testing.T) {
			t.Run("detects jj and starts from an empty working copy", func(t *testing.T) {
				h := jjHistory(t, colocate)
				co, err := vcs.Detect(ctx, h.dir)
				if err != nil {
					t.Fatal(err)
				}
				if co.Root() != h.dir || co.DefaultTarget() != "main@origin" {
					t.Fatalf("Root %s, DefaultTarget %s; want %s and main@origin", co.Root(), co.DefaultTarget(), h.dir)
				}
				if err := co.Refuse(ctx); err != nil {
					t.Fatalf("Refuse on an empty working copy: %v", err)
				}
				head, upstream, err := co.Heads(ctx, "main")
				if err != nil || head != h.head || upstream != h.upstream {
					t.Fatalf("Heads(main) = %s, %s, %v; want %s and %s", head, upstream, err, h.head, h.upstream)
				}
			})

			t.Run("refuses a working copy that holds changes", func(t *testing.T) {
				h := jjHistory(t, colocate)
				testrepo.Write(t, h.dir, map[string]string{"g.txt": "changed\n"})
				co, _ := vcs.Detect(ctx, h.dir)
				refusal := refusalOf(t, co.Refuse(ctx), "dirty-working-copy")
				if !strings.Contains(refusal.Reason, "g.txt") || !strings.Contains(refusal.Next, "new") {
					t.Fatalf("the refusal names no g.txt or no jj new: %+v", refusal)
				}
			})

			t.Run("refuses a conflicted working copy", func(t *testing.T) {
				h := jjHistory(t, colocate)
				testrepo.JJ(t, h.dir, "new", h.head, h.upstream)
				co, _ := vcs.Detect(ctx, h.dir)
				_ = refusalOf(t, co.Refuse(ctx), "conflicted-working-copy")
			})

			t.Run("WriteClean makes the merge with parents H then U under an empty @", func(t *testing.T) {
				h := jjHistory(t, colocate)
				co, _ := vcs.Detect(ctx, h.dir)
				if _, _, err := co.Heads(ctx, "main"); err != nil {
					t.Fatal(err)
				}
				tree := mergedTree(t, h)
				if err := co.WriteClean(ctx, tree, h.head, h.upstream, false); err != nil {
					t.Fatal(err)
				}
				if got := parentsOf(t, h.dir, "@-"); got != h.head+" "+h.upstream {
					t.Fatalf("@- has parents %s, want %s %s", got, h.head, h.upstream)
				}
				merge := testrepo.JJ(t, h.dir, "log", "--no-graph", "-r", "@-", "-T", "commit_id")
				if got := rev(t, h.dir, merge+"^{tree}"); got != tree {
					t.Fatalf("the merge's tree is %s, want %s", got, tree)
				}
				if empty := testrepo.JJ(t, h.dir, "log", "--no-graph", "-r", "@", "-T", "empty"); empty != "true" {
					t.Fatal("@ is not empty after a clean carry")
				}
				noCarryLeftovers(t, h.dir)
			})

			t.Run("WriteConflict leaves a jj conflict in @ that jj git push refuses", func(t *testing.T) {
				h := jjHistory(t, colocate)
				co, _ := vcs.Detect(ctx, h.dir)
				if _, _, err := co.Heads(ctx, "main"); err != nil {
					t.Fatal(err)
				}
				left, err := co.WriteConflict(ctx, conflictOf(t, co, h))
				if err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(left, []string{"f.txt"}) {
					t.Fatalf("WriteConflict left %v conflicted, want [f.txt]", left)
				}
				if conflict := testrepo.JJ(t, h.dir, "log", "--no-graph", "-r", "@", "-T", "conflict"); conflict != "true" {
					t.Fatal("@ holds no jj conflict")
				}
				if got := testrepo.JJ(t, h.dir, "file", "list", "-r", "@", "-T", `if(conflict, path ++ "\n")`); got != "f.txt" {
					t.Fatalf("@'s conflicted paths are %q, want f.txt", got)
				}
				if got := parentsOf(t, h.dir, "@"); got != h.head+" "+h.upstream {
					t.Fatalf("@ has parents %s, want %s %s", got, h.head, h.upstream)
				}
				if content := testrepo.Read(t, h.dir, "u.txt"); content != "u\n" {
					t.Fatalf("u.txt, which merged clean, is %q", content)
				}
				noCarryLeftovers(t, h.dir)
				remote := t.TempDir()
				testrepo.Git(t, remote, "init", "-q", "--bare")
				testrepo.JJ(t, h.dir, "git", "remote", "add", "origin", remote)
				testrepo.JJ(t, h.dir, "bookmark", "create", "carried", "-r", "@")
				out, err := testrepo.Try(h.dir, "jj", "git", "push", "--dry-run", "--remote", "origin", "--bookmark", "carried")
				if err == nil || !strings.Contains(err.Error(), "conflict") {
					t.Fatalf("jj git push --dry-run of the carried @ was not refused for its conflict: %v\n%s", err, out)
				}
			})

			// git's merge-tree follows the target's rename of f.txt and conflicts at renamed.txt,
			// a path the branch and the base do not hold: a jj merge of the three whole trees sees
			// an add there and merges it clean, so jj must be handed git's own three versions.
			t.Run("WriteConflict holds a conflict git found through a rename", func(t *testing.T) {
				h := jjHistory(t, colocate)
				testrepo.JJ(t, h.dir, "new", h.upstream)
				testrepo.Write(t, h.dir, map[string]string{"renamed.txt": "l1\nU\nl3\n"})
				if err := os.Remove(filepath.Join(h.dir, "f.txt")); err != nil {
					t.Fatal(err)
				}
				testrepo.JJ(t, h.dir, "describe", "-m", "the target renames f.txt")
				h.upstream = testrepo.JJ(t, h.dir, "log", "--no-graph", "-r", "@", "-T", "commit_id")
				testrepo.JJ(t, h.dir, "bookmark", "set", "main", "-r", "@")
				testrepo.JJ(t, h.dir, "new", h.head)
				co, _ := vcs.Detect(ctx, h.dir)
				if _, _, err := co.Heads(ctx, "main"); err != nil {
					t.Fatal(err)
				}
				c := conflictOf(t, co, h)
				if !slices.ContainsFunc(c.Stages, func(s gitx.Stage) bool { return s.Path == "renamed.txt" }) {
					t.Fatalf("merge-tree did not conflict at renamed.txt, so this case shows nothing: %+v", c.Stages)
				}
				if _, err := co.WriteConflict(ctx, c); err != nil {
					t.Fatal(err)
				}
				if got := testrepo.JJ(t, h.dir, "file", "list", "-r", "@", "-T", `if(conflict, path ++ "\n")`); got != "renamed.txt" {
					t.Fatalf("@'s conflicted paths are %q, want renamed.txt", got)
				}
				if got := parentsOf(t, h.dir, "@"); got != h.head+" "+h.upstream {
					t.Fatalf("@ has parents %s, want %s %s", got, h.head, h.upstream)
				}
				noCarryLeftovers(t, h.dir)
			})

			// The target renames old/ to new/ and the branch adds old/c.txt: git's merge-tree, with
			// merge.directoryRenames=conflict, conflicts at new/c.txt with the branch's version
			// alone, and jj's merge of git's three versions there is a clean add.
			t.Run("WriteConflict takes jj's merge where no move writes the path", func(t *testing.T) {
				h := dirRenameHistory(t, colocate, true)
				co, _ := vcs.Detect(ctx, h.dir)
				if _, _, err := co.Heads(ctx, "main"); err != nil {
					t.Fatal(err)
				}
				c := conflictOf(t, co, h)
				if !slices.ContainsFunc(c.Stages, func(s gitx.Stage) bool { return s.Path == "new/c.txt" }) {
					t.Fatalf("merge-tree did not conflict at new/c.txt, so this case shows nothing: %+v", c.Stages)
				}
				c.Moved = func(p string) bool { return p == "f.txt" }
				left, err := co.WriteConflict(ctx, c)
				if err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(left, []string{"f.txt"}) {
					t.Fatalf("WriteConflict left %v conflicted, want [f.txt]", left)
				}
				if got := testrepo.JJ(t, h.dir, "file", "list", "-r", "@", "-T", `if(conflict, path ++ "\n")`); got != "f.txt" {
					t.Fatalf("@'s conflicted paths are %q, want f.txt", got)
				}
				if content := testrepo.Read(t, h.dir, "new/c.txt"); content != "c by the branch\n" {
					t.Fatalf("new/c.txt is %q, want jj's merge, the branch's file", content)
				}
				if got := parentsOf(t, h.dir, "@"); got != h.head+" "+h.upstream {
					t.Fatalf("@ has parents %s, want %s %s", got, h.head, h.upstream)
				}
				noCarryLeftovers(t, h.dir)
			})

			t.Run("WriteConflict writes the merge clean where jj's merge settles every path", func(t *testing.T) {
				h := dirRenameHistory(t, colocate, false)
				co, _ := vcs.Detect(ctx, h.dir)
				if _, _, err := co.Heads(ctx, "main"); err != nil {
					t.Fatal(err)
				}
				left, err := co.WriteConflict(ctx, conflictOf(t, co, h))
				if err != nil || len(left) != 0 {
					t.Fatalf("WriteConflict = %v, %v; want no path left", left, err)
				}
				if got := parentsOf(t, h.dir, "@-"); got != h.head+" "+h.upstream {
					t.Fatalf("@- has parents %s, want %s %s", got, h.head, h.upstream)
				}
				if state := testrepo.JJ(t, h.dir, "log", "--no-graph", "-r", "@", "-T", `empty ++ " " ++ conflict`); state != "true false" {
					t.Fatalf("@ reads %q, want an empty commit with no conflict on the merge", state)
				}
				if got := testrepo.JJ(t, h.dir, "file", "show", "-r", "@-", "root-file:\"new/c.txt\""); got != "c by the branch" {
					t.Fatalf("the merge's new/c.txt is %q", got)
				}
				noCarryLeftovers(t, h.dir)
			})

			t.Run("WriteConflict refuses a path a move writes that jj merges clean", func(t *testing.T) {
				h := dirRenameHistory(t, colocate, true)
				co, _ := vcs.Detect(ctx, h.dir)
				if _, _, err := co.Heads(ctx, "main"); err != nil {
					t.Fatal(err)
				}
				c := conflictOf(t, co, h)
				c.Moved = func(p string) bool { return strings.HasPrefix(p, "new/") }
				_, err := co.WriteConflict(ctx, c)
				refusal := refusalOf(t, err, "jj-merges-clean")
				if refusal.Subject != "new/c.txt" {
					t.Fatalf("the refusal names %q, want new/c.txt", refusal.Subject)
				}
				if state := testrepo.JJ(t, h.dir, "log", "--no-graph", "-r", "@", "-T", `empty ++ " " ++ parents.map(|c| c.commit_id()).join(" ")`); state != "true "+h.head {
					t.Fatalf("@ moved: it reads %q, want an empty commit on %s", state, h.head)
				}
				noCarryLeftovers(t, h.dir)
			})

			t.Run("WriteTree puts a tree in @", func(t *testing.T) {
				h := jjHistory(t, colocate)
				co, _ := vcs.Detect(ctx, h.dir)
				tree := rev(t, h.dir, h.upstream+"^{tree}")
				if err := co.WriteTree(ctx, tree); err != nil {
					t.Fatal(err)
				}
				current := testrepo.JJ(t, h.dir, "log", "--no-graph", "-r", "@", "-T", "commit_id")
				if got := rev(t, h.dir, current+"^{tree}"); got != tree {
					t.Fatalf("@ holds %s, want %s", got, tree)
				}
				if got := parentsOf(t, h.dir, "@"); got != h.head {
					t.Fatalf("@ has parents %s, want %s", got, h.head)
				}
				noCarryLeftovers(t, h.dir)
			})
		})
	}
}
