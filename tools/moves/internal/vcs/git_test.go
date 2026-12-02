package vcs_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
	"github.com/sjawhar/legion/tools/moves/internal/vcs"
)

// history is a repository whose main (U) and branch (H) both changed line 2 of f.txt from their
// merge base, with a file of their own each, so a merge of the two conflicts on f.txt alone.
type history struct {
	dir, base, head, upstream string
}

func gitHistory(t *testing.T) history { return gitHistoryAt(t, "f.txt") }

func gitHistoryAt(t *testing.T, file string) history {
	t.Helper()
	dir := testrepo.Init(t, map[string]string{file: "l1\nl2\nl3\n", "g.txt": "g\n"})
	base := testrepo.Git(t, dir, "rev-parse", "HEAD")
	upstream := testrepo.Commit(t, dir, map[string]string{file: "l1\nU\nl3\n", "u.txt": "u\n"}, nil, "upstream")
	testrepo.Git(t, dir, "checkout", "-q", "-b", "branch", base)
	head := testrepo.Commit(t, dir, map[string]string{file: "l1\nH\nl3\n", "h.txt": "h\n"}, nil, "branch")
	return history{dir: dir, base: base, head: head, upstream: upstream}
}

func refusalOf(t *testing.T, err error, kind string) *refuse.Refusal {
	t.Helper()
	var refusal *refuse.Refusal
	if !errors.As(err, &refusal) || refusal.Kind != kind {
		t.Fatalf("got %v, want a %s refusal", err, kind)
	}
	if refusal.Next == "" {
		t.Fatalf("the %s refusal has no Next line: %+v", kind, refusal)
	}
	return refusal
}

func TestGitAdapter(t *testing.T) {
	testrepo.Isolate(t)
	ctx := context.Background()

	t.Run("detects git and starts from a clean tree", func(t *testing.T) {
		h := gitHistory(t)
		co, err := vcs.Detect(ctx, filepath.Join(h.dir))
		if err != nil {
			t.Fatal(err)
		}
		root, _ := filepath.EvalSymlinks(h.dir)
		if co.Root() != root || co.DefaultTarget() != "origin/main" {
			t.Fatalf("Root %s, DefaultTarget %s; want %s and origin/main", co.Root(), co.DefaultTarget(), root)
		}
		if err := co.Refuse(ctx); err != nil {
			t.Fatalf("Refuse on a clean tree: %v", err)
		}
		head, upstream, err := co.Heads(ctx, "main")
		if err != nil || head != h.head || upstream != h.upstream {
			t.Fatalf("Heads(main) = %s, %s, %v; want %s and %s", head, upstream, err, h.head, h.upstream)
		}
		_, _, err = co.Heads(ctx, "origin/main")
		_ = refusalOf(t, err, "unknown-target")
	})

	t.Run("refuses a modified tracked file with an ASCII path literal", func(t *testing.T) {
		const changed = "dir/name with café.txt"
		h := gitHistoryAt(t, changed)
		testrepo.Write(t, h.dir, map[string]string{changed: "changed\n"})
		co, _ := vcs.Detect(ctx, h.dir)
		refusal := refusalOf(t, co.Refuse(ctx), "dirty-tree")
		const want = `"dir/name with caf\u00e9.txt"`
		if !strings.Contains(refusal.Reason, " M "+want) || strings.Contains(refusal.Reason, changed) || !strings.Contains(refusal.Next, "stash -u") {
			t.Fatalf("the refusal did not safely name the modified path or its stash command: %+v", refusal)
		}
	})

	t.Run("refuses an untracked file with an ASCII path literal", func(t *testing.T) {
		h := gitHistory(t)
		const changed = "dir/name with café.txt"
		testrepo.Write(t, h.dir, map[string]string{changed: "changed\n"})
		co, _ := vcs.Detect(ctx, h.dir)
		refusal := refusalOf(t, co.Refuse(ctx), "dirty-tree")
		const want = `"dir/name with caf\u00e9.txt"`
		if !strings.Contains(refusal.Reason, "?? "+want) || strings.Contains(refusal.Reason, changed) {
			t.Fatalf("the refusal did not safely name the untracked path: %+v", refusal)
		}
	})

	t.Run("refuses a renamed tracked file with both ASCII path literals", func(t *testing.T) {
		const oldName = "dir/old name café.txt"
		const newName = "dir/new name café.txt"
		h := gitHistoryAt(t, oldName)
		testrepo.Git(t, h.dir, "mv", oldName, newName)
		co, _ := vcs.Detect(ctx, h.dir)
		refusal := refusalOf(t, co.Refuse(ctx), "dirty-tree")
		const oldLiteral = `"dir/old name caf\u00e9.txt"`
		const newLiteral = `"dir/new name caf\u00e9.txt"`
		if !strings.Contains(refusal.Reason, "R  "+newLiteral+" (from "+oldLiteral+")") ||
			strings.Contains(refusal.Reason, oldName) || strings.Contains(refusal.Reason, newName) {
			t.Fatalf("the refusal did not safely name the rename: %+v", refusal)
		}
	})

	t.Run("refuses a merge in progress", func(t *testing.T) {
		h := gitHistory(t)
		if err := os.WriteFile(filepath.Join(h.dir, ".git", "MERGE_HEAD"), []byte(h.upstream+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		co, _ := vcs.Detect(ctx, h.dir)
		refusal := refusalOf(t, co.Refuse(ctx), "merge-in-progress")
		if !strings.Contains(refusal.Next, "merge --abort") {
			t.Fatalf("Next names no merge --abort: %s", refusal.Next)
		}
	})

	for _, state := range []string{"rebase-merge", "rebase-apply", "REBASE_HEAD"} {
		t.Run("refuses a rebase in progress shown by "+state, func(t *testing.T) {
			h := gitHistory(t)
			if state == "REBASE_HEAD" {
				testrepo.Git(t, h.dir, "update-ref", "REBASE_HEAD", h.head)
			} else if err := os.Mkdir(filepath.Join(h.dir, ".git", state), 0o755); err != nil {
				t.Fatal(err)
			}
			co, _ := vcs.Detect(ctx, h.dir)
			refusal := refusalOf(t, co.Refuse(ctx), "rebase-in-progress")
			if !strings.Contains(refusal.Next, "rebase --abort") {
				t.Fatalf("Next names no rebase --abort: %s", refusal.Next)
			}
		})
	}

	t.Run("a real rebase stopped on a clean tree is refused", func(t *testing.T) {
		h := gitHistory(t)
		if _, err := testrepo.Try(h.dir, "git", "-c", "sequence.editor=true", "rebase", "-i", "--exec", "false", h.base); err == nil {
			t.Fatal("the rebase did not stop")
		}
		if status := testrepo.Git(t, h.dir, "status", "--porcelain"); status != "" {
			t.Fatalf("the stopped rebase left changes, so this case is no rebase-only case: %s", status)
		}
		co, _ := vcs.Detect(ctx, h.dir)
		_ = refusalOf(t, co.Refuse(ctx), "rebase-in-progress")
	})

	t.Run("writes the merge in the checkout's object store", func(t *testing.T) {
		h := gitHistory(t)
		co, err := vcs.Detect(ctx, h.dir)
		if err != nil {
			t.Fatal(err)
		}
		m := cleanMerge(t, h)
		foreign := t.TempDir()
		t.Run("unrelated object store in the environment", func(t *testing.T) {
			t.Setenv("GIT_OBJECT_DIRECTORY", foreign)
			t.Setenv("GIT_ALTERNATE_OBJECT_DIRECTORIES", foreign)
			if err := co.WriteClean(ctx, m, false); err != nil {
				t.Fatal(err)
			}
		})
		if got := testrepo.Git(t, h.dir, "rev-parse", "HEAD^{tree}"); got != m.Tree {
			t.Fatalf("HEAD tree = %s, want %s", got, m.Tree)
		}
	})

	t.Run("WriteClean commits the merge with parents H then U", func(t *testing.T) {
		h := gitHistory(t)
		co, _ := vcs.Detect(ctx, h.dir)
		m := cleanMerge(t, h)
		tree := m.Tree
		if err := co.WriteClean(ctx, m, false); err != nil {
			t.Fatal(err)
		}
		if p1, p2 := testrepo.Git(t, h.dir, "rev-parse", "HEAD^1"), testrepo.Git(t, h.dir, "rev-parse", "HEAD^2"); p1 != h.head || p2 != h.upstream {
			t.Fatalf("parents %s %s, want %s %s", p1, p2, h.head, h.upstream)
		}
		if got := testrepo.Git(t, h.dir, "rev-parse", "HEAD^{tree}"); got != tree {
			t.Fatalf("the merge's tree is %s, want %s", got, tree)
		}
		if status := testrepo.Git(t, h.dir, "status", "--porcelain"); status != "" {
			t.Fatalf("the tree is not clean after the commit: %s", status)
		}
	})

	t.Run("WriteClean with noCommit leaves the merge staged", func(t *testing.T) {
		h := gitHistory(t)
		co, _ := vcs.Detect(ctx, h.dir)
		m := cleanMerge(t, h)
		tree := m.Tree
		if err := co.WriteClean(ctx, m, true); err != nil {
			t.Fatal(err)
		}
		if got := testrepo.Git(t, h.dir, "rev-parse", "HEAD"); got != h.head {
			t.Fatalf("HEAD moved to %s", got)
		}
		if got := testrepo.Git(t, h.dir, "write-tree"); got != tree {
			t.Fatalf("the index holds %s, want %s", got, tree)
		}
		if got := testrepo.Git(t, h.dir, "rev-parse", "MERGE_HEAD"); got != h.upstream {
			t.Fatalf("MERGE_HEAD is %s, want %s", got, h.upstream)
		}
		testrepo.Git(t, h.dir, "commit", "-q", "--no-edit")
		if p2 := testrepo.Git(t, h.dir, "rev-parse", "HEAD^2"); p2 != h.upstream {
			t.Fatalf("git commit made a merge whose second parent is %s, want %s", p2, h.upstream)
		}
	})

	t.Run("WriteConflict maps merge-tree target and branch stages to Git's theirs and ours stages", func(t *testing.T) {
		h := gitHistory(t)
		co, _ := vcs.Detect(ctx, h.dir)
		c := conflictOf(t, co, h)
		if err := co.WriteConflict(ctx, c); err != nil {
			t.Fatal(err)
		}
		stages := testrepo.Git(t, h.dir, "ls-files", "-u")
		want := strings.Join([]string{
			"100644 " + testrepo.Git(t, h.dir, "rev-parse", h.base+":f.txt") + " 1\tf.txt",
			"100644 " + testrepo.Git(t, h.dir, "rev-parse", h.head+":f.txt") + " 2\tf.txt",
			"100644 " + testrepo.Git(t, h.dir, "rev-parse", h.upstream+":f.txt") + " 3\tf.txt",
		}, "\n")
		if stages != want {
			t.Fatalf("git ls-files -u =\n%s\nwant\n%s", stages, want)
		}
		if content := testrepo.Read(t, h.dir, "f.txt"); !strings.Contains(content, "|||||||") {
			t.Fatalf("f.txt holds no diff3 markers:\n%s", content)
		}
		if content := testrepo.Read(t, h.dir, "u.txt"); content != "u\n" {
			t.Fatalf("u.txt, which merged clean, is %q", content)
		}
		if got := testrepo.Git(t, h.dir, "rev-parse", "MERGE_HEAD"); got != h.upstream {
			t.Fatalf("MERGE_HEAD is %s, want %s", got, h.upstream)
		}
		if _, err := testrepo.Try(h.dir, "git", "commit", "-q", "--no-edit"); err == nil {
			t.Fatal("git commit succeeded with the conflict unresolved")
		}
		for i := range c.Stages {
			c.Stages[i].Path = "line\nbreak.txt"
		}
		if next := co.Next(vcs.Conflicted, c); strings.Contains(next, "\n") {
			t.Fatalf("conflict guidance prints a raw path: %q", next)
		}
	})

	t.Run("WriteConflict rejects an invalid stage before changing checkout state", func(t *testing.T) {
		h := gitHistory(t)
		co, _ := vcs.Detect(ctx, h.dir)
		c := conflictOf(t, co, h)
		c.Stages[0].Number = 4
		beforeIndex := testrepo.Git(t, h.dir, "write-tree")
		if status := testrepo.Git(t, h.dir, "status", "--porcelain=v1", "--untracked-files=all"); status != "" {
			t.Fatalf("the fixture is not clean before WriteConflict: %s", status)
		}
		for _, name := range []string{"MERGE_HEAD", "MERGE_MSG"} {
			if _, err := os.Stat(filepath.Join(h.dir, ".git", name)); !os.IsNotExist(err) {
				t.Fatalf("%s exists before WriteConflict: %v", name, err)
			}
		}

		err := co.WriteConflict(ctx, c)
		var failure *refuse.Failure
		if !errors.As(err, &failure) {
			t.Fatalf("WriteConflict with stage 4 = %v, want a failure", err)
		}
		if !strings.Contains(failure.Error(), "stage 4") {
			t.Fatalf("the failure does not name the invalid stage: %+v", failure)
		}
		if !strings.Contains(failure.Next, "nothing was written") || strings.Contains(failure.Next, "reset --hard") {
			t.Fatalf("the failure gives destructive recovery for an untouched checkout: %+v", failure)
		}
		if got := testrepo.Git(t, h.dir, "write-tree"); got != beforeIndex {
			t.Fatalf("the index changed from %s to %s", beforeIndex, got)
		}
		if status := testrepo.Git(t, h.dir, "status", "--porcelain=v1", "--untracked-files=all"); status != "" {
			t.Fatalf("the work tree changed: %s", status)
		}
		for _, name := range []string{"MERGE_HEAD", "MERGE_MSG"} {
			if _, err := os.Stat(filepath.Join(h.dir, ".git", name)); !os.IsNotExist(err) {
				t.Fatalf("%s exists after WriteConflict: %v", name, err)
			}
		}
	})

	t.Run("writes ASCII path literals to the merge message", func(t *testing.T) {
		const conflicted = "dir/conflict name café.txt"
		h := gitHistoryAt(t, conflicted)
		co, _ := vcs.Detect(ctx, h.dir)
		if err := co.WriteConflict(ctx, conflictOf(t, co, h)); err != nil {
			t.Fatal(err)
		}
		message := testrepo.Read(t, h.dir, ".git/MERGE_MSG")
		const want = "#\t\"dir/conflict name caf\\u00e9.txt\"\n"
		if !strings.Contains(message, want) || strings.Contains(message, conflicted) {
			t.Fatalf("MERGE_MSG did not safely name the conflicted path:\n%s", message)
		}
	})

	t.Run("WriteTree puts a tree in the index and work tree, uncommitted", func(t *testing.T) {
		h := gitHistory(t)
		co, _ := vcs.Detect(ctx, h.dir)
		tree := testrepo.Git(t, h.dir, "rev-parse", h.upstream+"^{tree}")
		if err := co.WriteTree(ctx, tree); err != nil {
			t.Fatal(err)
		}
		if got := testrepo.Git(t, h.dir, "rev-parse", "HEAD"); got != h.head {
			t.Fatalf("HEAD moved to %s", got)
		}
		if got := testrepo.Git(t, h.dir, "write-tree"); got != tree {
			t.Fatalf("the index holds %s, want %s", got, tree)
		}
		if _, err := os.Stat(filepath.Join(h.dir, "h.txt")); !os.IsNotExist(err) {
			t.Fatalf("h.txt, which the tree does not hold, is still in the work tree: %v", err)
		}
		if content := testrepo.Read(t, h.dir, "u.txt"); content != "u\n" {
			t.Fatalf("u.txt is %q", content)
		}
	})
}
