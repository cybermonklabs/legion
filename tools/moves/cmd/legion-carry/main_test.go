package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/moves/internal/check"
	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
	"github.com/sjawhar/legion/tools/moves/internal/vcs"
)

const (
	moveID = "20261201120000-asks"
	oldDir = "internal/asks"
	newDir = "internal/modules/asks"
	aBase  = "package asks\n\n// one\nfunc One() int { return 1 }\n\n// two\nfunc Two() int { return 2 }\n"
)

func asksMap() manifest.Manifest {
	return manifest.Manifest{
		ID: moveID, Kind: manifest.FileRename,
		Sources: []string{oldDir}, Destinations: []string{newDir},
		Writes: []string{oldDir, newDir, "api"},
	}
}

func baseFiles() map[string]string {
	return map[string]string{
		"go.mod":          "module example.com/m\n\ngo 1.27\n",
		oldDir + "/a.go":  aBase,
		"api/api.go":      "package api\n\nimport \"example.com/m/internal/asks\"\n\nvar N = asks.One()\n",
		"README.md":       "readme\n",
		"other/other.txt": "o\n",
	}
}

type cli struct {
	code           int
	stdout, stderr string
}

func (c cli) String() string {
	return "exit " + string(rune('0'+c.code)) + "\nstdout:\n" + c.stdout + "stderr:\n" + c.stderr
}

func legionCarry(args ...string) cli {
	var stdout, stderr bytes.Buffer
	code := execute(args, &stdout, &stderr)
	return cli{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

func repoOf(t *testing.T, dir string) *gitx.Repo {
	t.Helper()
	r, err := gitx.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// The clean carry's commit is a merge whose first parent is H and second U, so pushing it is a
// fast-forward of the branch; with no map in B..U the same command makes an ordinary merge. Where
// H is an ancestor of U it is still that merge, never a commit whose one parent is U.
func TestLocalCarryFastForwardMergeCommit(t *testing.T) {
	testrepo.Isolate(t)
	for _, withMove := range []bool{true, false} {
		name := "over a move"
		if !withMove {
			name = "with no map in B..U, an ordinary merge"
		}
		t.Run(name, func(t *testing.T) {
			dir := testrepo.Init(t, baseFiles())
			base := testrepo.Git(t, dir, "rev-parse", "HEAD")
			upstream := testrepo.Commit(t, dir, map[string]string{"other/other.txt": "main\n"}, nil, "main work")
			testrepo.Git(t, dir, "checkout", "-q", "-b", "branch", base)
			if withMove {
				upstream = testrepo.MoveCommit(t, repoOf(t, dir), upstream, asksMap())
				testrepo.Git(t, dir, "update-ref", "refs/heads/main", upstream)
			}
			head := testrepo.Commit(t, dir, map[string]string{oldDir + "/a.go": strings.Replace(aBase, "// two", "// two, by the branch", 1)}, nil, "branch work")

			out := legionCarry("-C", dir, "main")
			if out.code != 0 {
				t.Fatalf("legion-carry did not carry clean:\n%s", out)
			}
			if p1, p2 := testrepo.Git(t, dir, "rev-parse", "HEAD^1"), testrepo.Git(t, dir, "rev-parse", "HEAD^2"); p1 != head || p2 != upstream {
				t.Fatalf("the carried commit has parents %s %s, want H %s then U %s", p1, p2, head, upstream)
			}
			if _, err := testrepo.Try(dir, "git", "merge-base", "--is-ancestor", head, "HEAD"); err != nil {
				t.Fatalf("the carried commit does not descend from H: %v", err)
			}
			file := oldDir + "/a.go"
			if withMove {
				file = newDir + "/a.go"
			}
			if content := testrepo.Show(t, dir, "HEAD", file); !strings.Contains(content, "by the branch") {
				t.Fatalf("%s lost the branch's edit:\n%s", file, content)
			}
			if !withMove && !strings.Contains(out.stdout, "no move map") {
				t.Fatalf("the report does not say it made an ordinary merge:\n%s", out)
			}
		})
	}

	// The branch is at B and main has commits after it, so H is an ancestor of U: git commit
	// would drop H from a merge's parents unless the merge state asks for both.
	t.Run("H an ancestor of U", func(t *testing.T) {
		for _, withMove := range []bool{true, false} {
			name := "over a move"
			if !withMove {
				name = "with no map in B..U"
			}
			t.Run(name, func(t *testing.T) {
				dir := testrepo.Init(t, baseFiles())
				head := testrepo.Git(t, dir, "rev-parse", "HEAD")
				upstream := testrepo.Commit(t, dir, map[string]string{"other/other.txt": "main\n"}, nil, "main work")
				testrepo.Git(t, dir, "checkout", "-q", "-b", "branch", head)
				if withMove {
					upstream = testrepo.MoveCommit(t, repoOf(t, dir), upstream, asksMap())
					testrepo.Git(t, dir, "update-ref", "refs/heads/main", upstream)
				}

				out := legionCarry("-C", dir, "main")
				if out.code != 0 {
					t.Fatalf("legion-carry did not carry clean:\n%s", out)
				}
				p1, _ := testrepo.Try(dir, "git", "rev-parse", "-q", "--verify", "HEAD^1")
				p2, _ := testrepo.Try(dir, "git", "rev-parse", "-q", "--verify", "HEAD^2")
				if p1 != head || p2 != upstream {
					t.Fatalf("the carried commit has parents %q %q, want H %s then U %s", p1, p2, head, upstream)
				}
				if p3, err := testrepo.Try(dir, "git", "rev-parse", "-q", "--verify", "HEAD^3"); err == nil {
					t.Fatalf("the carried commit has a third parent %s", p3)
				}
				if want := "parents " + gitx.Short(head) + " then " + gitx.Short(upstream); !strings.Contains(out.stdout, want) {
					t.Fatalf("the report does not say %q:\n%s", want, out)
				}
			})
		}
	})
}

// A stacked child carries onto its parent's carried head P', with B = merge-base(P_old, C), after
// the parent carried onto main.
func TestLocalCarryStackedParentFirst(t *testing.T) {
	testrepo.Isolate(t)
	dir := testrepo.Init(t, baseFiles())
	base := testrepo.Git(t, dir, "rev-parse", "HEAD")
	testrepo.Git(t, dir, "checkout", "-q", "-b", "parent")
	parentOld := testrepo.Commit(t, dir, map[string]string{oldDir + "/a.go": strings.Replace(aBase, "// one", "// one, by the parent", 1)}, nil, "parent work")
	testrepo.Git(t, dir, "checkout", "-q", "-b", "child")
	child := testrepo.Commit(t, dir, map[string]string{
		oldDir + "/a.go":     strings.Replace(strings.Replace(aBase, "// one", "// one, by the parent", 1), "// two", "// two, by the child", 1),
		oldDir + "/child.go": "package asks\n\nfunc Child() {}\n",
	}, nil, "child work")
	upstream := testrepo.MoveCommit(t, repoOf(t, dir), base, asksMap())
	testrepo.Git(t, dir, "update-ref", "refs/heads/main", upstream)

	testrepo.Git(t, dir, "checkout", "-q", "parent")
	if out := legionCarry("-C", dir, "main"); out.code != 0 {
		t.Fatalf("the parent did not carry clean:\n%s", out)
	}
	parentNew := testrepo.Git(t, dir, "rev-parse", "HEAD")

	testrepo.Git(t, dir, "checkout", "-q", "child")
	if b := testrepo.Git(t, dir, "merge-base", child, parentNew); b != parentOld {
		t.Fatalf("merge-base(C, P') is %s, want P_old %s", b, parentOld)
	}
	out := legionCarry("-C", dir, parentNew)
	if out.code != 0 {
		t.Fatalf("the child did not carry clean onto its parent's carried head:\n%s", out)
	}
	if p1, p2 := testrepo.Git(t, dir, "rev-parse", "HEAD^1"), testrepo.Git(t, dir, "rev-parse", "HEAD^2"); p1 != child || p2 != parentNew {
		t.Fatalf("the child's carry has parents %s %s, want C %s then P' %s", p1, p2, child, parentNew)
	}
	a := testrepo.Show(t, dir, "HEAD", newDir+"/a.go")
	if !strings.Contains(a, "by the parent") || !strings.Contains(a, "by the child") {
		t.Fatalf("%s/a.go lost an edit:\n%s", newDir, a)
	}
	if !strings.Contains(strings.Join(testrepo.Paths(t, dir, "HEAD"), "\n"), newDir+"/child.go") {
		t.Fatalf("the child's new file is not at %s/child.go", newDir)
	}

	// main moves lib/a to lib/b, then lib/b to lib/c, the second map's ID the earlier one. The
	// parent's carry merge brings both maps at once, and the child, which adds a caller of
	// lib/a, carries over it with the maps in main's order.
	t.Run("two dependent maps that one carry merge brings", func(t *testing.T) {
		dir := testrepo.Init(t, map[string]string{"go.mod": "module example.com/m\n\ngo 1.27\n", "lib/a/x.go": "package a\n\n// X is a value.\nconst X = 1\n"})
		base := testrepo.Git(t, dir, "rev-parse", "HEAD")
		testrepo.Git(t, dir, "checkout", "-q", "-b", "parent")
		testrepo.Commit(t, dir, map[string]string{"p.txt": "p\n"}, nil, "parent work")
		testrepo.Git(t, dir, "checkout", "-q", "-b", "child")
		testrepo.Commit(t, dir, map[string]string{"api/n.go": "package api\n\nimport \"example.com/m/lib/a\"\n\nvar N = a.X\n"}, nil, "child adds a caller of lib/a")
		first := manifest.Manifest{ID: "20261201130000-b", Kind: manifest.FileRename, Sources: []string{"lib/a"}, Destinations: []string{"lib/b"}, Writes: []string{"lib", "api"}}
		second := manifest.Manifest{ID: "20261201120000-a", Kind: manifest.FileRename, Sources: []string{"lib/b"}, Destinations: []string{"lib/c"}, Writes: []string{"lib", "api"}}
		r := repoOf(t, dir)
		upstream := testrepo.MoveCommit(t, r, testrepo.MoveCommit(t, r, base, first), second)
		testrepo.Git(t, dir, "update-ref", "refs/heads/main", upstream)

		testrepo.Git(t, dir, "checkout", "-q", "parent")
		if out := legionCarry("-C", dir, "main"); out.code != 0 {
			t.Fatalf("the parent did not carry clean:\n%s", out)
		}
		testrepo.Git(t, dir, "checkout", "-q", "child")
		out := legionCarry("-C", dir, "parent")
		if out.code != 0 || !strings.Contains(out.stdout, "20261201130000-b, 20261201120000-a") {
			t.Fatalf("the child did not carry clean over both maps in main's order:\n%s", out)
		}
		if n := testrepo.Show(t, dir, "HEAD", "api/n.go"); !strings.Contains(n, `"example.com/m/lib/c"`) {
			t.Fatalf("the child's caller is not on lib/c, where both moves put lib/a:\n%s", n)
		}
		for _, p := range testrepo.Paths(t, dir, "HEAD") {
			if strings.HasPrefix(p, "lib/a/") || strings.HasPrefix(p, "lib/b/") {
				t.Fatalf("%s is left on a moved path", p)
			}
		}
	})
}

// After the parent squash-merged into main and main edited the parent's lines, the child carries
// onto main over --base <the parent's last head it holds>; over merge-base(main, C) it would
// re-merge the parent's commits against their squash and conflict.
func TestLocalCarrySquashedParentExplicitBase(t *testing.T) {
	testrepo.Isolate(t)
	dir := testrepo.Init(t, baseFiles())
	base := testrepo.Git(t, dir, "rev-parse", "HEAD")
	withParent := strings.Replace(aBase, "// one", "// one, by the parent", 1)
	testrepo.Git(t, dir, "checkout", "-q", "-b", "parent")
	parentOld := testrepo.Commit(t, dir, map[string]string{oldDir + "/a.go": withParent}, nil, "parent work on café")
	testrepo.Git(t, dir, "checkout", "-q", "-b", "child")
	child := testrepo.Commit(t, dir, map[string]string{oldDir + "/a.go": strings.Replace(withParent, "// two", "// two, by the child", 1)}, nil, "child work")

	testrepo.Git(t, dir, "checkout", "-q", "main")
	testrepo.Git(t, dir, "merge", "-q", "--squash", "parent")
	testrepo.Git(t, dir, "commit", "-q", "-m", "the parent, squashed")
	testrepo.Commit(t, dir, map[string]string{oldDir + "/a.go": strings.Replace(aBase, "// one", "// one, by the parent, edited on main", 1)}, nil, "main edits the parent's line")
	mainTip := testrepo.Git(t, dir, "rev-parse", "HEAD")
	testrepo.Git(t, dir, "checkout", "-q", "child")
	upstream := testrepo.MoveCommit(t, repoOf(t, dir), mainTip, asksMap())
	testrepo.Git(t, dir, "update-ref", "refs/heads/main", upstream)
	if b := testrepo.Git(t, dir, "merge-base", child, upstream); b != base {
		t.Fatalf("merge-base(C, main) is %s, want the base before the parent %s", b, base)
	}

	out := legionCarry("-C", dir, "--base", parentOld, "main")
	if out.code != 0 {
		t.Fatalf("the child did not carry clean over --base %s:\n%s", parentOld, out)
	}
	if p1, p2 := testrepo.Git(t, dir, "rev-parse", "HEAD^1"), testrepo.Git(t, dir, "rev-parse", "HEAD^2"); p1 != child || p2 != upstream {
		t.Fatalf("the carry has parents %s %s, want C %s then U %s", p1, p2, child, upstream)
	}
	a := testrepo.Show(t, dir, "HEAD", newDir+"/a.go")
	if !strings.Contains(a, "edited on main") || !strings.Contains(a, "by the child") || strings.Count(a, "// one") != 1 {
		t.Fatalf("%s/a.go is not main's edit with the child's:\n%s", newDir, a)
	}
	if !strings.Contains(out.stdout, "treated as already in main") ||
		!strings.Contains(out.stdout, "\n  \"") || !strings.Contains(out.stdout, `parent work on caf\u00e9"`) {
		t.Fatalf("the report does not quote each base commit it treats as already in main:\n%s", out)
	}
}

// A --base that holds every commit of the branch's own first-parent history would merge nothing of
// the branch: refused before anything is written, so the branch's work is never dropped.
func TestLocalCarryRefusesABaseThatHoldsTheBranch(t *testing.T) {
	testrepo.Isolate(t)
	dir := testrepo.Init(t, baseFiles())
	base := testrepo.Git(t, dir, "rev-parse", "HEAD")
	upstream := testrepo.MoveCommit(t, repoOf(t, dir), base, asksMap())
	testrepo.Git(t, dir, "checkout", "-q", "-b", "branch")
	testrepo.Git(t, dir, "update-ref", "refs/heads/main", upstream)
	head := testrepo.Commit(t, dir, map[string]string{"README.md": "readme, by the branch\n", "api/n.go": "package api\n"}, nil, "branch work")
	out := legionCarry("-C", dir, "--base", "HEAD", "main")
	if out.code != 1 || !strings.Contains(out.stderr, "REFUSED [base-holds-branch]") || !strings.Contains(out.stderr, "\nNext: ") {
		t.Fatalf("want a base-holds-branch refusal:\n%s", out)
	}
	if got := testrepo.Git(t, dir, "rev-parse", "HEAD"); got != head {
		t.Fatalf("HEAD moved from %s to %s", head, got)
	}
	if status := testrepo.Git(t, dir, "status", "--porcelain"); status != "" {
		t.Fatalf("the refusal changed the tree: %s", status)
	}
}

// apply makes a move's moved files from its map, and takes main forward as the merge of main into
// the move: each head passes the move's own map test as TestRegistryMoves runs it (check.Head),
// which reads the map from the head, so a head that lost the move's registry directory fails.
func TestApplyMakesTheMoveAndTakesMainForward(t *testing.T) {
	testrepo.Isolate(t)
	ctx := context.Background()
	dir := testrepo.Init(t, baseFiles())
	testrepo.Git(t, dir, "checkout", "-q", "-b", "move")
	testrepo.Write(t, dir, map[string]string{manifest.RegistryDir + "/" + moveID + "/manifest.json": mapJSON(t, asksMap())})
	testrepo.Git(t, dir, "add", "-A")
	testrepo.Git(t, dir, "commit", "-q", "-m", "the move's map")
	holds := func(what string) {
		t.Helper()
		report, err := check.Head(ctx, dir, "main")
		if err != nil || !slices.Equal(report.Moves, []string{moveID}) || len(report.Problems) != 0 {
			t.Fatalf("%s: the move's own map test reads moves %v, problems %v, err %v; want [%s] and no problem", what, report.Moves, report.Problems, err, moveID)
		}
	}

	out := legionCarry("apply", "-C", dir, moveID)
	if out.code != 0 {
		t.Fatalf("apply failed:\n%s", out)
	}
	testrepo.Git(t, dir, "commit", "-q", "-m", "the move")
	move := testrepo.Git(t, dir, "rev-parse", "HEAD")
	holds("the move apply made")

	testrepo.Git(t, dir, "checkout", "-q", "main")
	mainNext := testrepo.Commit(t, dir, map[string]string{oldDir + "/late.go": "package asks\n\nfunc Late() {}\n", "api/late.go": "package api\n\nimport \"example.com/m/internal/asks\"\n\nvar L = asks.Late\n"}, nil, "main adds under the source")

	t.Run("an unknown onto target keeps the apply invocation", func(t *testing.T) {
		const target = "retry-target's-tip"
		const onto = "origin/" + target
		outside := t.TempDir()
		checkout := filepath.Join(outside, "run legion-carry again's checkout")
		testrepo.Git(t, outside, "clone", "-q", "--no-local", "--branch", "move", dir, checkout)
		bin := testrepo.LegionCarry(t, ".")
		refused := exec.Command(bin, "-C", checkout, "apply", moveID, onto)
		refused.Dir = outside
		output, err := refused.CombinedOutput()
		if err == nil || refused.ProcessState.ExitCode() != 1 || !bytes.Contains(output, []byte("REFUSED [unknown-target]")) {
			t.Fatalf("apply must refuse the missing onto target with exit 1: %v\n%s", err, output)
		}
		_, after, ok := strings.Cut(string(output), "\nNext: `")
		fetch, after, fetched := strings.Cut(after, "`, then run `")
		retry, _, closed := strings.Cut(after, "` again")
		want := "legion-carry -C " + vcs.ShellQuoted(checkout) + " apply " + vcs.ShellQuoted(moveID) + " " + vcs.ShellQuoted(onto)
		if !ok || !fetched || !closed || fetch != "git -C "+vcs.ShellQuoted(checkout)+" fetch origin" || retry != want {
			t.Fatalf("apply must keep the fetch prerequisite and the same quoted invocation, want %s:\n%s", want, output)
		}
		testrepo.Git(t, dir, "update-ref", "refs/heads/"+target, mainNext)
		recover := exec.Command("sh", "-c", fetch+" && "+retry)
		recover.Dir = outside
		recover.Env = append(os.Environ(), "PATH="+filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"))
		if output, err := recover.CombinedOutput(); err != nil {
			t.Fatalf("fetch and apply retry from outside the checkout: %v\n%s", err, output)
		}
		if got := testrepo.Git(t, checkout, "rev-parse", "MERGE_HEAD"); got != mainNext {
			t.Fatalf("the retry left MERGE_HEAD %s, want onto %s", got, mainNext)
		}
		testrepo.Git(t, checkout, "commit", "-q", "--no-edit")
		if report, err := check.Head(ctx, checkout, "origin/main"); err != nil || !slices.Equal(report.Moves, []string{moveID}) || len(report.Problems) != 0 {
			t.Fatalf("the retried move fails its map test: %+v, %v", report, err)
		}
		if late := testrepo.Show(t, checkout, "HEAD", "api/late.go"); !strings.Contains(late, "internal/modules/asks") {
			t.Fatalf("the retry lost the target's new caller:\n%s", late)
		}
	})

	t.Run("an unrelated edit is not discarded", func(t *testing.T) {
		testrepo.Git(t, dir, "checkout", "-q", "-b", "move-with-extra", "move")
		edited := testrepo.Commit(t, dir, map[string]string{"unrelated.txt": "keep me\n"}, nil, "an unrelated edit")
		got := legionCarry("apply", "-C", dir, moveID, "main")
		if got.code != 1 || !strings.Contains(got.stderr, "REFUSED [unverified-move-head]") ||
			!strings.Contains(got.stderr, "make sure the branch contains only the move and its map") ||
			!strings.Contains(got.stderr, "unrelated.txt") {
			t.Fatalf("apply must refuse the verified mismatch with cleanup advice:\n%s", got)
		}
		if head := testrepo.Git(t, dir, "rev-parse", "HEAD"); head != edited {
			t.Fatalf("apply moved HEAD to %s, want %s", head, edited)
		}
		if status := testrepo.Git(t, dir, "status", "--porcelain"); status != "" {
			t.Fatalf("apply changed the checkout:\n%s", status)
		}
	})
	if t.Failed() {
		return
	}
	testrepo.Git(t, dir, "checkout", "-q", "move")
	out = legionCarry("apply", "-C", dir, moveID, "main")
	if out.code != 0 {
		t.Fatalf("apply onto main failed:\n%s", out)
	}
	if got := testrepo.Git(t, dir, "rev-parse", "MERGE_HEAD"); got != mainNext {
		t.Fatalf("apply onto main left MERGE_HEAD %s, want main %s", got, mainNext)
	}
	testrepo.Git(t, dir, "commit", "-q", "--no-edit")
	if p1, p2 := testrepo.Git(t, dir, "rev-parse", "HEAD^1"), testrepo.Git(t, dir, "rev-parse", "HEAD^2"); p1 != move || p2 != mainNext {
		t.Fatalf("the refreshed move has parents %s %s, want the move %s then main %s", p1, p2, move, mainNext)
	}
	holds("the move refreshed by apply")
	if late := testrepo.Show(t, dir, "HEAD", "api/late.go"); !strings.Contains(late, "internal/modules/asks") {
		t.Fatalf("main's new caller was not carried to the new path:\n%s", late)
	}
}

// An unrelated history is not a map mismatch: apply keeps the history refusal and leaves the
// branch exactly as it was, rather than advising an unrelated map cleanup.
func TestApplyKeepsTheHistoryRefusalBeforeWriting(t *testing.T) {
	testrepo.Isolate(t)
	ctx := context.Background()
	dir := testrepo.Init(t, baseFiles())
	testrepo.Git(t, dir, "checkout", "-q", "-b", "move")
	testrepo.Write(t, dir, map[string]string{manifest.RegistryDir + "/" + moveID + "/manifest.json": mapJSON(t, asksMap())})
	testrepo.Git(t, dir, "add", "-A")
	testrepo.Git(t, dir, "commit", "-q", "-m", "the move's map")
	head := testrepo.Git(t, dir, "rev-parse", "HEAD")

	r := repoOf(t, dir)
	unrelated, err := r.CommitTree(ctx, nil, head+"^{tree}", nil, "an unrelated root\n")
	if err != nil {
		t.Fatal(err)
	}
	testrepo.Git(t, dir, "update-ref", "refs/heads/unrelated", unrelated)

	got := legionCarry("apply", "-C", dir, moveID, "unrelated")
	if got.code != 1 || !strings.Contains(got.stderr, "REFUSED [no-merge-base]") ||
		strings.Contains(got.stderr, "unverified-move-head") {
		t.Fatalf("apply must retain the history refusal instead of cleanup advice:\n%s", got)
	}
	if now := testrepo.Git(t, dir, "rev-parse", "HEAD"); now != head {
		t.Fatalf("history refusal moved HEAD from %s to %s", head, now)
	}
	if status := testrepo.Git(t, dir, "status", "--porcelain"); status != "" {
		t.Fatalf("history refusal changed the checkout:\n%s", status)
	}
}

func TestApplyKeepsTheTransformRefusalWhenRefreshing(t *testing.T) {
	testrepo.Isolate(t)
	files := baseFiles()
	files[newDir+"/a.go"] = "package asks\n\n// A different file already lives here.\n"
	dir := testrepo.Init(t, files)
	testrepo.Git(t, dir, "checkout", "-q", "-b", "move")
	head := testrepo.Commit(t, dir, map[string]string{
		manifest.RegistryDir + "/" + moveID + "/manifest.json": mapJSON(t, asksMap()),
	}, nil, "the move's map")
	testrepo.Git(t, dir, "checkout", "-q", "main")
	testrepo.Commit(t, dir, map[string]string{"README.md": "main changed\n"}, nil, "main advances")
	testrepo.Git(t, dir, "checkout", "-q", "move")

	direct := legionCarry("apply", "-C", dir, moveID)
	refresh := legionCarry("apply", "-C", dir, moveID, "main")
	retry := "legion-carry -C " + vcs.ShellQuoted(dir) + " apply " + vcs.ShellQuoted(moveID)
	wantDirect := "run `" + retry + "` again"
	wantRefresh := "run `" + retry + " 'main'` again"
	if direct.code != 1 || !strings.Contains(direct.stderr, "REFUSED [occupied-destination]") ||
		!strings.Contains(direct.stderr, wantDirect) || refresh.code != direct.code ||
		refresh.stderr != strings.ReplaceAll(direct.stderr, wantDirect, wantRefresh) {
		t.Fatalf("refresh must keep the transform's refusal and prerequisites, with its own retry:\ndirect: %s\nrefresh: %s", direct, refresh)
	}
	if got := testrepo.Git(t, dir, "rev-parse", "HEAD"); got != head {
		t.Fatalf("refusal moved HEAD from %s to %s", head, got)
	}
	if got := testrepo.Git(t, dir, "status", "--porcelain"); got != "" {
		t.Fatalf("refusal changed the checkout:\n%s", got)
	}

	t.Run("a go_decl_extract map keeps the apply retry", func(t *testing.T) {
		const (
			id          = "20261201120000-anchors"
			modelDir    = "internal/model"
			anchorsDir  = "wire/anchors"
			anchorsFile = anchorsDir + "/anchor.go"
		)
		dir := testrepo.Init(t, map[string]string{
			"go.mod":               "module example.com/m\n\ngo 1.27\n",
			"README.md":            "readme\n",
			modelDir + "/model.go": "package model\n\n// Anchor identifies a document mark.\ntype Anchor struct {\n\tVersion int\n}\n",
			anchorsFile:            "package anchors\n\n// A different file already lives here.\n",
		})
		testrepo.Git(t, dir, "checkout", "-q", "-b", "move")
		head := testrepo.Commit(t, dir, map[string]string{
			manifest.RegistryDir + "/" + id + "/manifest.json": mapJSON(t, manifest.Manifest{
				ID: id, Kind: manifest.GoDeclExtract,
				Sources: []string{modelDir}, Destinations: []string{anchorsFile},
				SourcePackage: "example.com/m/" + modelDir, DestPackage: "example.com/m/" + anchorsDir,
				Types: []string{"Anchor"}, Aliases: true,
				Reads: []string{modelDir}, Writes: []string{modelDir, anchorsDir},
			}),
		}, nil, "the move's map")
		testrepo.Git(t, dir, "checkout", "-q", "main")
		testrepo.Commit(t, dir, map[string]string{"README.md": "main changed\n"}, nil, "main advances")
		testrepo.Git(t, dir, "checkout", "-q", "move")

		direct := legionCarry("apply", "-C", dir, id)
		refresh := legionCarry("apply", "-C", dir, id, "main")
		retry := "legion-carry -C " + vcs.ShellQuoted(dir) + " apply " + vcs.ShellQuoted(id)
		wantDirect := "run `" + retry + "` again"
		wantRefresh := "run `" + retry + " 'main'` again"
		for _, run := range []struct {
			name, want string
			out        cli
		}{{"apply", wantDirect, direct}, {"apply onto main", wantRefresh, refresh}} {
			_, next, _ := strings.Cut(run.out.stderr, "\nNext: ")
			next, _, _ = strings.Cut(next, "\n")
			if run.out.code != 1 || !strings.Contains(run.out.stderr, "REFUSED [occupied-destination]: "+anchorsFile+": ") ||
				!strings.Contains(next, run.want) {
				t.Errorf("%s must refuse the occupied destination with exit 1 and a Next line that says to %s:\n%s", run.name, run.want, run.out)
			}
		}
		if got := testrepo.Git(t, dir, "rev-parse", "HEAD"); got != head {
			t.Fatalf("refusal moved HEAD from %s to %s", head, got)
		}
		if got := testrepo.Git(t, dir, "status", "--porcelain"); got != "" {
			t.Fatalf("refusal changed the checkout:\n%s", got)
		}
	})
}

// A command line the program does not take is refused like any other refusal: exit 1, with a
// Next line, never exit 2, which means conflicts left.
func TestUsageIsARefusal(t *testing.T) {
	for _, args := range [][]string{{"a", "b"}, {"--no-such-flag"}, {"apply"}, {"specifiers", "HEAD", "main"}, {"specifiers", "--", "../outside"}} {
		out := legionCarry(args...)
		if out.code != 1 || !strings.Contains(out.stderr, "legion-carry: REFUSED [usage]") || !strings.Contains(out.stderr, "\nNext: ") {
			t.Fatalf("legion-carry %v:\n%s", args, out)
		}
	}
}

// A SIGTERM ends the command through deferred cleanup after the bridge accepts a parse.
func TestASignalEndsTheCommandThroughItsDeferredCalls(t *testing.T) {
	testrepo.RequireBun(t)
	testrepo.Isolate(t)
	dir := testrepo.Init(t, map[string]string{
		"lib/lib.ts":  "export const x = 1;\n",
		"app/main.ts": "import { x } from \"../lib/lib\";\nexport const y = x;\n",
	})
	bin := testrepo.LegionCarry(t, ".")

	tmp := t.TempDir()
	readyPath := filepath.Join(t.TempDir(), "readiness")
	if err := syscall.Mkfifo(readyPath, 0o600); err != nil {
		t.Fatal(err)
	}
	ready, err := os.OpenFile(readyPath, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer ready.Close()
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatal(err)
	}
	bun, err = filepath.Abs(bun)
	if err != nil {
		t.Fatal(err)
	}
	shim := t.TempDir()
	const launcher = `#!/bin/sh
if [ "$#" = 3 ] && [ "$1" = --no-install ]; then
  IFS= read -r request || exit 2
  printf x > "$CARRY_TEST_BRIDGE_READY"
  IFS= read -r release
else
  exec "$CARRY_TEST_REAL_BUN" "$@"
fi
`
	if err := os.WriteFile(filepath.Join(shim, "bun"), []byte(launcher), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "specifiers", "-C", dir)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "TMPDIR="+tmp, "PATH="+shim+string(os.PathListSeparator)+os.Getenv("PATH"),
		"CARRY_TEST_BRIDGE_READY="+readyPath, "CARRY_TEST_REAL_BUN="+bun)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(ended)
	}()
	defer func() {
		cancel()
		<-ended
	}()
	acknowledged := make(chan error, 1)
	go func() {
		var marker [1]byte
		_, err := io.ReadFull(ready, marker[:])
		if err == nil && marker[0] != 'x' {
			err = fmt.Errorf("unexpected bridge readiness byte %q", marker[0])
		}
		acknowledged <- err
	}()
	select {
	case err := <-acknowledged:
		if err != nil {
			t.Fatal(err)
		}
	case <-ended:
		t.Fatalf("legion-carry specifiers ended before the bridge received its parse request: %s", stderr.String())
	}
	if len(bridgeDirs(t, tmp)) == 0 {
		t.Fatal("the bridge acknowledged a parse without a temporary directory")
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	<-ended
	if state := cmd.ProcessState; !state.Exited() || state.ExitCode() == 0 {
		t.Errorf("after SIGTERM, legion-carry specifiers ended as %s, want an exit of its own with a non-zero code:\n%s", state, stderr.String())
	}
	if left := bridgeDirs(t, tmp); len(left) > 0 {
		t.Errorf("after SIGTERM, %s still holds %s:\n%s", tmp, strings.Join(left, ", "), stderr.String())
	}
}

// bridgeDirs are the names of the entries of dir that a bridge's temporary directory has.
func bridgeDirs(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "legion-carry-ts-") {
			names = append(names, e.Name())
		}
	}
	return names
}

// A shallow clone with a remote has no visible common history. Carry and apply must return the
// same typed refusal.
func TestCarryAndApplyAgreeOnIncompleteHistory(t *testing.T) {
	testrepo.Isolate(t)
	source := testrepo.Init(t, baseFiles())
	base := testrepo.Git(t, source, "rev-parse", "HEAD")
	testrepo.Git(t, source, "checkout", "-q", "-b", "move", base)
	testrepo.Write(t, source, map[string]string{manifest.RegistryDir + "/" + moveID + "/manifest.json": mapJSON(t, asksMap())})
	testrepo.Git(t, source, "add", "-A")
	testrepo.Git(t, source, "commit", "-q", "-m", "the move's map")
	testrepo.Git(t, source, "checkout", "-q", "main")
	testrepo.Commit(t, source, map[string]string{"README.md": "target\n"}, nil, "target")

	parent := t.TempDir()
	shallow := filepath.Join(parent, "shallow")
	testrepo.Git(t, parent, "clone", "-q", "--no-local", "--depth=1", "--no-single-branch", source, shallow)
	testrepo.Git(t, shallow, "checkout", "-q", "--detach", "origin/move")
	if got := testrepo.Git(t, shallow, "rev-parse", "--is-shallow-repository"); got != "true" {
		t.Fatalf("clone shallow state = %q, want true", got)
	}
	if got, err := testrepo.Try(shallow, "git", "merge-base", "HEAD", "origin/main"); err == nil || got != "" {
		t.Fatalf("shallow clone unexpectedly has a visible merge base %q: %v", got, err)
	}

	carried := legionCarry("-C", shallow, "origin/main")
	applied := legionCarry("apply", "-C", shallow, moveID, "origin/main")
	if carried.code != 1 || applied.code != 1 || !strings.Contains(carried.stderr, "REFUSED [incomplete-history]") ||
		carried.stderr != applied.stderr {
		t.Fatalf("carry and apply must agree on the recoverable shallow-history refusal:\ncarry: %s\napply: %s", carried, applied)
	}
}

func mapJSON(t *testing.T, m manifest.Manifest) string {
	t.Helper()
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return string(data) + "\n"
}
