package carry_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/carry"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
)

// refused holds o to a refusal of kind before anything was written: exit 1, the REFUSED line
// naming kind, a Next line, and the checkout's HEAD, index and work tree as they were.
func refused(t *testing.T, o outcome, kind, dir, head, status string) {
	t.Helper()
	if o.code != 1 || !strings.Contains(o.printed, "legion-carry: REFUSED ["+kind+"]: ") || !strings.Contains(o.printed, "\nNext: ") {
		t.Fatalf("want exit 1 with a REFUSED [%s] line and a Next line:\n%s", kind, o)
	}
	if got := testrepo.Git(t, dir, "rev-parse", "HEAD"); got != head {
		t.Fatalf("HEAD moved from %s to %s", head, got)
	}
	if got := testrepo.Git(t, dir, "status", "--porcelain", "--untracked-files=all"); got != status {
		t.Fatalf("the refusal changed the tree:\nbefore %q\nafter  %q", status, got)
	}
}

// The carry refuses a modified tracked file, a merge in progress, and a rebase in progress, each
// sign of one on its own, before it writes anything.
func TestCarryRefusesDirtyOrRebase(t *testing.T) {
	testrepo.Isolate(t)
	for _, tc := range []struct {
		name, kind string
		plant      func(t *testing.T, h rename)
	}{
		{"a modified tracked file", "dirty-tree", func(t *testing.T, h rename) {
			testrepo.Write(t, h.dir, map[string]string{"README.md": "changed\n"})
		}},
		{"an untracked file", "dirty-tree", func(t *testing.T, h rename) {
			testrepo.Write(t, h.dir, map[string]string{"scratch.txt": "mine\n"})
		}},
		{"a merge in progress", "merge-in-progress", func(t *testing.T, h rename) {
			if err := os.WriteFile(filepath.Join(h.dir, ".git", "MERGE_HEAD"), []byte(h.upstream+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"a rebase-merge directory", "rebase-in-progress", func(t *testing.T, h rename) {
			if err := os.Mkdir(filepath.Join(h.dir, ".git", "rebase-merge"), 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		{"a rebase-apply directory", "rebase-in-progress", func(t *testing.T, h rename) {
			if err := os.Mkdir(filepath.Join(h.dir, ".git", "rebase-apply"), 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		{"a REBASE_HEAD", "rebase-in-progress", func(t *testing.T, h rename) {
			testrepo.Git(t, h.dir, "update-ref", "REBASE_HEAD", h.head)
		}},
		{"a real rebase stopped on a clean tree", "rebase-in-progress", func(t *testing.T, h rename) {
			if _, err := testrepo.Try(h.dir, "git", "-c", "sequence.editor=true", "rebase", "-i", "--exec", "false", h.base); err == nil {
				t.Fatal("the rebase did not stop")
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newRename(t, branchWork())
			tc.plant(t, h)
			head := testrepo.Git(t, h.dir, "rev-parse", "HEAD")
			status := testrepo.Git(t, h.dir, "status", "--porcelain", "--untracked-files=all")
			refused(t, runCarry(t, carry.Options{Dir: h.dir, Target: "main"}), tc.kind, h.dir, head, status)
		})
	}
}

// A criss-cross history has two merge bases, and the carry refuses it, naming both.
func TestCarryRefusesMultipleMergeBases(t *testing.T) {
	testrepo.Isolate(t)
	dir := testrepo.Init(t, map[string]string{"f.txt": "f\n"})
	base := testrepo.Git(t, dir, "rev-parse", "HEAD")
	x := testrepo.Commit(t, dir, map[string]string{"x.txt": "x\n"}, nil, "x")
	testrepo.Git(t, dir, "checkout", "-q", "-b", "y", base)
	y := testrepo.Commit(t, dir, map[string]string{"y.txt": "y\n"}, nil, "y")
	testrepo.Git(t, dir, "merge", "-q", "--no-edit", x)
	testrepo.Git(t, dir, "checkout", "-q", "main")
	testrepo.Git(t, dir, "merge", "-q", "--no-edit", y)
	testrepo.Git(t, dir, "checkout", "-q", "y")
	bases := strings.Fields(testrepo.Git(t, dir, "merge-base", "--all", "main", "y"))
	if len(bases) != 2 {
		t.Fatalf("the history has merge bases %v, not two", bases)
	}
	head := testrepo.Git(t, dir, "rev-parse", "HEAD")
	o := runCarry(t, carry.Options{Dir: dir, Target: "main"})
	refused(t, o, "multiple-merge-bases", dir, head, "")
	for _, b := range bases {
		if !strings.Contains(o.printed, b) {
			t.Fatalf("the refusal does not name merge base %s:\n%s", b, o)
		}
	}
}

// A branch that added a file at a path the move puts a moved file is refused before anything is
// written, naming the path, rather than having its file overwritten.
func TestCarryRefusesOccupiedDestination(t *testing.T) {
	testrepo.Isolate(t)
	h := newRename(t, map[string]string{newDir + "/asks.go": "package asks\n\n// ExistingDestination is the branch's own file.\nconst ExistingDestination = 1\n"})
	head := testrepo.Git(t, h.dir, "rev-parse", "HEAD")
	o := runCarry(t, carry.Options{Dir: h.dir, Target: "main"})
	refused(t, o, "occupied-destination", h.dir, head, "")
	if !strings.Contains(o.printed, newDir+"/asks.go") {
		t.Fatalf("the refusal does not name %s/asks.go:\n%s", newDir, o)
	}
	if content := testrepo.Read(t, h.dir, newDir+"/asks.go"); !strings.Contains(content, "ExistingDestination") {
		t.Fatalf("the branch's file was overwritten:\n%s", content)
	}
}

// twoSided is the rename with main editing the moved settle.go after the move, and the branch
// editing the same line under the old path: the carry moves the branch's edit to the new path,
// where it conflicts with main's.
func twoSided(t *testing.T) (rename, string) {
	t.Helper()
	h := newRename(t, map[string]string{oldDir + "/settle.go": strings.Replace(settleBase, `"settled"`, `"settled by the branch"`, 1)})
	testrepo.Git(t, h.dir, "checkout", "-q", "main")
	h.upstream = testrepo.Commit(t, h.dir, map[string]string{newDir + "/settle.go": strings.Replace(settleBase, `"settled"`, `"settled on main"`, 1)}, nil, "main edits the moved file")
	testrepo.Git(t, h.dir, "checkout", "-q", "branch")
	return h, newDir + "/settle.go"
}

// A two-sided conflict on a moved file exits 2, names the path and the next command, and leaves
// git's index holding stages 1 (T(B)), 2 (the branch side) and 3 (U), so git commit refuses.
func TestCarryRefusesTwoSidedConflictStagesIndex(t *testing.T) {
	testrepo.Isolate(t)
	h, path := twoSided(t)
	o := runCarry(t, carry.Options{Dir: h.dir, Target: "main"})
	if o.err != nil || o.code != 2 {
		t.Fatalf("want exit 2 for a conflict left:\n%s", o)
	}
	if !strings.Contains(o.stdout, "legion-carry: CONFLICT") || !strings.Contains(o.stdout, path) || !strings.Contains(o.stdout, "\nNext: ") {
		t.Fatalf("the report names no CONFLICT, no %s or no Next line:\n%s", path, o)
	}
	if len(o.result.Conflicted) != 1 || o.result.Conflicted[0] != path {
		t.Fatalf("Conflicted = %v, want [%s]", o.result.Conflicted, path)
	}
	baseBlob := testrepo.Git(t, h.dir, "rev-parse", h.base+":"+oldDir+"/settle.go")
	branchBlob := testrepo.Git(t, h.dir, "rev-parse", h.head+":"+oldDir+"/settle.go")
	upstreamBlob := testrepo.Git(t, h.dir, "rev-parse", h.upstream+":"+path)
	want := "100644 " + baseBlob + " 1\t" + path + "\n100644 " + branchBlob + " 2\t" + path + "\n100644 " + upstreamBlob + " 3\t" + path
	if got := testrepo.Git(t, h.dir, "ls-files", "--unmerged"); got != want {
		t.Fatalf("git ls-files --unmerged =\n%s\nwant\n%s", got, want)
	}
	if content := testrepo.Read(t, h.dir, path); !strings.Contains(content, "<<<<<<< ") || !strings.Contains(content, "||||||| ") {
		t.Fatalf("%s holds no diff3 markers:\n%s", path, content)
	}
	if got := testrepo.Git(t, h.dir, "rev-parse", "MERGE_HEAD"); got != h.upstream {
		t.Fatalf("MERGE_HEAD is %s, want U %s", got, h.upstream)
	}
	if _, err := testrepo.Try(h.dir, "git", "commit", "-q", "--no-edit"); err == nil {
		t.Fatal("git commit succeeded with the conflict unresolved")
	}
}

// The same conflict in a jj workspace, colocated and not, exits 2 and leaves @ as the merge
// [H, U] holding a jj conflict, which jj git push refuses, with no ref or bookmark of the carry's.
func TestCarryRefusesTwoSidedConflictJJNoPushableMarkers(t *testing.T) {
	testrepo.RequireJJ(t)
	testrepo.Isolate(t)
	h, path := twoSided(t)
	for _, mode := range []string{"--colocate", "--no-colocate"} {
		t.Run(mode, func(t *testing.T) {
			ws := filepath.Join(t.TempDir(), "ws")
			testrepo.JJ(t, filepath.Dir(ws), "git", "clone", mode, h.dir, ws)
			testrepo.JJ(t, ws, "new", h.head)
			o := runCarry(t, carry.Options{Dir: ws})
			if o.err != nil || o.code != 2 {
				t.Fatalf("want exit 2 for a conflict left:\n%s", o)
			}
			if !strings.Contains(o.stdout, "legion-carry: CONFLICT") || !strings.Contains(o.stdout, path) || !strings.Contains(o.stdout, "\nNext: ") {
				t.Fatalf("the report names no CONFLICT, no %s or no Next line:\n%s", path, o)
			}
			if got := testrepo.JJ(t, ws, "log", "--no-graph", "-r", "@", "-T", `conflict ++ " " ++ parents.map(|c| c.commit_id()).join(" ")`); got != "true "+h.head+" "+h.upstream {
				t.Fatalf("@ reads %q, want a conflict with parents %s %s", got, h.head, h.upstream)
			}
			if got := testrepo.JJ(t, ws, "file", "list", "-r", "@", "-T", `if(conflict, path ++ "\n")`); got != path {
				t.Fatalf("@'s conflicted paths are %q, want %s", got, path)
			}
			noLeftovers(t, ws)
			remote := t.TempDir()
			testrepo.Git(t, remote, "init", "-q", "--bare")
			testrepo.JJ(t, ws, "git", "remote", "add", "pushable", remote)
			testrepo.JJ(t, ws, "bookmark", "create", "carried", "-r", "@")
			if out, err := testrepo.Try(ws, "jj", "git", "push", "--dry-run", "--remote", "pushable", "--bookmark", "carried"); err == nil || !strings.Contains(err.Error(), "conflict") {
				t.Fatalf("jj git push --dry-run of the carried @ was not refused for its conflict: %v\n%s", err, out)
			}
		})
	}
}
