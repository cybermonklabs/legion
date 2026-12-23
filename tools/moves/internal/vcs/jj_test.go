package vcs_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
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
	return dirRenameHistoryAdding(t, colocate, content, "c.txt", "c by the branch\n")
}

// dirRenameHistoryAdding is dirRenameHistory with the branch adding old/<name> holding added.
func dirRenameHistoryAdding(t *testing.T, colocate, content bool, name, added string) history {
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
	testrepo.Write(t, dir, map[string]string{"old/" + name: added})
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

func TestJJMissingOriginTargetSaysToFetch(t *testing.T) {
	testrepo.RequireJJ(t)
	testrepo.Isolate(t)
	ctx := context.Background()
	h := jjHistory(t, true)
	origin := filepath.Join(t.TempDir(), "origin.git")
	testrepo.Git(t, h.dir, "tag", "main", h.base)
	testrepo.Git(t, h.dir, "update-ref", "refs/heads/release", h.upstream)
	testrepo.Git(t, h.dir, "clone", "--quiet", "--bare", h.dir, origin)
	testrepo.JJ(t, h.dir, "git", "remote", "add", "origin", origin)
	if tag := testrepo.JJ(t, h.dir, "log", "--no-graph", "-r", `tags(exact:"main")`, "-T", "commit_id"); tag != h.base {
		t.Fatalf("the same-name tag points to %q, want %s", tag, h.base)
	}
	co, err := vcs.Detect(ctx, h.dir)
	if err != nil {
		t.Fatal(err)
	}
	targets := []string{co.DefaultTarget(), `remote_bookmarks(exact:"release", exact:"origin")`}
	for _, target := range targets {
		_, _, err = co.Heads(ctx, target)
		refusal := refusalOf(t, err, "unknown-target")
		if want := "`jj -R " + vcs.ShellQuoted(co.Root()) + " git fetch`"; !strings.Contains(refusal.Next, want) {
			t.Errorf("missing %s remedy %q does not tell the operator to run %s", target, refusal.Next, want)
		}
		if !strings.Contains(refusal.Reason, "names 0 commits") {
			t.Errorf("missing %s refusal reports the wrong count: %s", target, refusal.Reason)
		}
	}
	testrepo.JJ(t, h.dir, "git", "fetch")
	for _, target := range targets {
		head, upstream, err := co.Heads(ctx, target)
		if err != nil || head != h.head || upstream != h.upstream {
			t.Fatalf("after fetch, Heads(%s) = (%s, %s, %v), want (%s, %s, nil)", target, head, upstream, err, h.head, h.upstream)
		}
	}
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
			// Each mode uses its own temporary workspaces and the parent's read-only configuration.
			t.Parallel()
			t.Run("detects jj and starts from an empty working copy", func(t *testing.T) {
				h := jjHistory(t, colocate)
				co, err := vcs.Detect(ctx, h.dir)
				if err != nil {
					t.Fatal(err)
				}
				if co.Root() != h.dir || co.DefaultTarget() != `remote_bookmarks(exact:"main", exact:"origin")` {
					t.Fatalf("Root %s, DefaultTarget %s; want %s and origin's main branch", co.Root(), co.DefaultTarget(), h.dir)
				}
				if err := co.Refuse(ctx); err != nil {
					t.Fatalf("Refuse on an empty working copy: %v", err)
				}
				head, upstream, err := co.Heads(ctx, "main")
				if err != nil || head != h.head || upstream != h.upstream {
					t.Fatalf("Heads(main) = %s, %s, %v; want %s and %s", head, upstream, err, h.head, h.upstream)
				}
			})

			t.Run("refuses a working copy that holds changes with an ASCII path literal", func(t *testing.T) {
				h := jjHistory(t, colocate)
				const changed = "dir/name with café.txt"
				testrepo.Write(t, h.dir, map[string]string{changed: "changed\n"})
				co, _ := vcs.Detect(ctx, h.dir)
				refusal := refusalOf(t, co.Refuse(ctx), "dirty-working-copy")
				const want = `"dir/name with caf\u00e9.txt"`
				if !strings.Contains(refusal.Reason, want) || strings.Contains(refusal.Reason, changed) || !strings.Contains(refusal.Next, "new") {
					t.Fatalf("the refusal did not safely name the modified path or jj new: %+v", refusal)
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
				m := cleanMerge(t, h)
				tree := m.Tree
				if err := co.WriteClean(ctx, m, false); err != nil {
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
				if err := co.WriteConflict(ctx, conflictOf(t, co, h)); err != nil {
					t.Fatal(err)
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

			t.Run("WriteConflict rejects invalid stages before changing the workspace", func(t *testing.T) {
				for _, stage := range []int{0, 4} {
					h := jjHistory(t, colocate)
					co, _ := vcs.Detect(ctx, h.dir)
					c := conflictOf(t, co, h)
					c.Stages[0].Number = stage
					before := testrepo.JJ(t, h.dir, "log", "--no-graph", "-r", "@", "-T", "commit_id")

					err := co.WriteConflict(ctx, c)
					if code := refuse.Print(io.Discard, err); code != 1 {
						t.Fatalf("WriteConflict with stage %d returned exit %d, want 1 for an untouched workspace: %v", stage, code, err)
					}
					if after := testrepo.JJ(t, h.dir, "log", "--no-graph", "-r", "@", "-T", "commit_id"); after != before {
						t.Fatalf("stage %d moved @ from %s to %s", stage, before, after)
					}
					if empty := testrepo.JJ(t, h.dir, "log", "--no-graph", "-r", "@", "-T", "empty"); empty != "true" {
						t.Fatalf("stage %d left a non-empty working copy", stage)
					}
					noCarryLeftovers(t, h.dir)
				}
			})

			// git's merge-tree follows the target's rename of f.txt, whose line 2 it also edits,
			// and conflicts at renamed.txt with the branch's edit of that line: jj holds the
			// conflict, the branch's edit in it.
			t.Run("WriteConflict holds a conflict git found through a rename, the branch's edit kept", func(t *testing.T) {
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
				c := conflictOf(t, co, h)
				if !slices.ContainsFunc(c.Stages, func(s gitx.Stage) bool { return s.Path == "renamed.txt" }) {
					t.Fatalf("merge-tree did not conflict at renamed.txt, so this case shows nothing: %+v", c.Stages)
				}
				if err := co.WriteConflict(ctx, c); err != nil {
					t.Fatal(err)
				}
				if got := testrepo.JJ(t, h.dir, "file", "list", "-r", "@", "-T", `if(conflict, path ++ "\n")`); got != "renamed.txt" {
					t.Fatalf("@'s conflicted paths are %q, want renamed.txt", got)
				}
				if content := testrepo.Read(t, h.dir, "renamed.txt"); !strings.Contains(content, "H\n") || !strings.Contains(content, "U\n") {
					t.Fatalf("renamed.txt's conflict does not hold both edits:\n%s", content)
				}
				if got := parentsOf(t, h.dir, "@"); got != h.head+" "+h.upstream {
					t.Fatalf("@ has parents %s, want %s %s", got, h.head, h.upstream)
				}
				noCarryLeftovers(t, h.dir)
			})

			// The target renames old/ to new/ and the branch adds old/c.txt: git's merge-tree, with
			// merge.directoryRenames=conflict, reports one stage, the branch's file at new/c.txt,
			// which jj's merge of git's versions alone would take clean. jj holds it as a conflict,
			// alone and beside a content conflict, exactly where git leaves one.
			for _, content := range []bool{false, true} {
				want := "new/c.txt"
				if content {
					want = "f.txt\nnew/c.txt"
				}
				t.Run("WriteConflict holds a one-stage file-location entry as a conflict, conflicted "+strings.ReplaceAll(want, "\n", " and "), func(t *testing.T) {
					h := dirRenameHistory(t, colocate, content)
					co, _ := vcs.Detect(ctx, h.dir)
					c := conflictOf(t, co, h)
					if i := slices.IndexFunc(c.Stages, func(s gitx.Stage) bool { return s.Path == "new/c.txt" }); i < 0 || slices.ContainsFunc(c.Stages, func(s gitx.Stage) bool { return s.Path == "new/c.txt" && s.Number != 3 }) {
						t.Fatalf("merge-tree did not report new/c.txt at stage 3 alone, so this case shows nothing: %+v", c.Stages)
					}
					if err := co.WriteConflict(ctx, c); err != nil {
						t.Fatal(err)
					}
					if got := testrepo.JJ(t, h.dir, "file", "list", "-r", "@", "-T", `if(conflict, path ++ "\n")`); got != want {
						t.Fatalf("@'s conflicted paths are %q, want %q", got, want)
					}
					if state := testrepo.JJ(t, h.dir, "log", "--no-graph", "-r", "@", "-T", `conflict ++ " " ++ parents.map(|c| c.commit_id()).join(" ")`); state != "true "+h.head+" "+h.upstream {
						t.Fatalf("@ reads %q, want a conflict with parents %s %s", state, h.head, h.upstream)
					}
					if file := testrepo.Read(t, h.dir, "new/c.txt"); !strings.Contains(file, "c by the branch") {
						t.Fatalf("new/c.txt's conflict does not hold the branch's file:\n%s", file)
					}
					noCarryLeftovers(t, h.dir)
				})
			}

			// The branch adds an empty old/.gitkeep under the directory the target renames: one
			// stage at new/.gitkeep, an empty file. A forced base that were empty too would equal
			// the branch's side and lose the file with no conflict.
			t.Run("WriteConflict holds a one-stage empty file as a conflict", func(t *testing.T) {
				h := dirRenameHistoryAdding(t, colocate, false, ".gitkeep", "")
				co, _ := vcs.Detect(ctx, h.dir)
				c := conflictOf(t, co, h)
				if len(c.Stages) != 1 || c.Stages[0].Path != "new/.gitkeep" {
					t.Fatalf("merge-tree did not report new/.gitkeep alone, so this case shows nothing: %+v", c.Stages)
				}
				if err := co.WriteConflict(ctx, c); err != nil {
					t.Fatal(err)
				}
				if got := testrepo.JJ(t, h.dir, "file", "list", "-r", "@", "-T", `if(conflict, path ++ "\n")`); got != "new/.gitkeep" {
					t.Fatalf("@'s conflicted paths are %q, want new/.gitkeep", got)
				}
				noCarryLeftovers(t, h.dir)
			})

			// Three stages, one side empty: the branch empties f.txt and the target edits its line 2.
			t.Run("WriteConflict holds a three-stage conflict with one empty side", func(t *testing.T) {
				h := jjHistory(t, colocate)
				testrepo.JJ(t, h.dir, "edit", h.head)
				testrepo.Write(t, h.dir, map[string]string{"f.txt": ""})
				testrepo.JJ(t, h.dir, "new")
				h.head = testrepo.JJ(t, h.dir, "log", "--no-graph", "-r", "@-", "-T", "commit_id")
				co, _ := vcs.Detect(ctx, h.dir)
				c := conflictOf(t, co, h)
				if len(c.Stages) != 3 || c.Stages[0].Path != "f.txt" {
					t.Fatalf("merge-tree did not report three stages of f.txt, so this case shows nothing: %+v", c.Stages)
				}
				if err := co.WriteConflict(ctx, c); err != nil {
					t.Fatal(err)
				}
				if got := testrepo.JJ(t, h.dir, "file", "list", "-r", "@", "-T", `if(conflict, path ++ "\n")`); got != "f.txt" {
					t.Fatalf("@'s conflicted paths are %q, want f.txt", got)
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
