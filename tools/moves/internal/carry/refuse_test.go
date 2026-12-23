package carry_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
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

	// jj can clear the rebase state when it imports Git's moved HEAD. Check both the
	// primary colocated checkout and the linked Git worktree that `jj workspace add` creates.
	for _, tc := range []struct {
		name   string
		linked bool
	}{
		{"a git rebase stopped in a colocated jj workspace", false},
		{"a git rebase stopped in a linked colocated jj workspace", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testrepo.RequireJJ(t)
			h := newRename(t, branchWork())
			root := t.TempDir()
			ws := filepath.Join(root, "primary")
			testrepo.JJ(t, root, "git", "clone", "--colocate", h.dir, ws)
			if tc.linked {
				linked := filepath.Join(root, "linked")
				testrepo.JJ(t, ws, "workspace", "add", "-r", h.head, linked)
				ws = linked
			} else {
				testrepo.JJ(t, ws, "new", h.head)
			}
			testrepo.Git(t, ws, "checkout", "-q", "-b", "work")
			if _, err := testrepo.Try(ws, "git", "-c", "sequence.editor=true", "rebase", "-i", "--force-rebase", "--exec", "false", h.base); err == nil {
				t.Fatal("the rebase did not stop")
			}
			state := testrepo.Git(t, ws, "rev-parse", "--path-format=absolute", "--git-path", "rebase-merge")
			if _, err := os.Stat(state); err != nil {
				t.Fatalf("the fixture did not leave a rebase in progress: %v", err)
			}
			o := runCarry(t, carry.Options{Dir: ws})
			if o.code != 1 || !strings.Contains(o.printed, "REFUSED [rebase-in-progress]") {
				t.Fatalf("want a rebase-in-progress refusal:\n%s", o)
			}
			if _, err := os.Stat(state); err != nil {
				t.Fatalf("git's rebase state is gone after the refusal: %v", err)
			}
			next := "`git -C '" + ws + "' rebase --abort`"
			if !strings.Contains(o.printed, next) {
				t.Fatalf("the refusal's Next line does not name %s:\n%s", next, o)
			}
			testrepo.Git(t, ws, "rebase", "--abort")
			if branch := testrepo.Git(t, ws, "symbolic-ref", "--short", "HEAD"); branch != "work" {
				t.Fatalf("after `git rebase --abort` HEAD is on %q, want work", branch)
			}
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
	if !strings.Contains(o.stdout, "the first side (<<<<<<<) is main") || !strings.Contains(o.stdout, "the last (>>>>>>>) your branch") {
		t.Fatalf("the git report does not say which marker side is which:\n%s", o.stdout)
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

// largerTargetChange is twoSided with main rewriting the whole of the moved settle.go after the
// move, so the target's change is larger than the branch's one-line edit and jj picks the other
// side as its +++++++ snapshot.
func largerTargetChange(t *testing.T) (rename, string) {
	t.Helper()
	h := newRename(t, map[string]string{oldDir + "/settle.go": strings.Replace(settleBase, `"settled"`, `"settled by the branch"`, 1)})
	testrepo.Git(t, h.dir, "checkout", "-q", "main")
	h.upstream = testrepo.Commit(t, h.dir, map[string]string{newDir + "/settle.go": "package asks\n\n// Settle settles an ask, as main now does.\nfunc Settle() string {\n\ts := \"settled\"\n\ts += \" on main\"\n\ts += \", twice over\"\n\treturn s\n}\n"}, nil, "main rewrites the moved file")
	testrepo.Git(t, h.dir, "checkout", "-q", "branch")
	return h, newDir + "/settle.go"
}

// The same conflict in a jj workspace, colocated and not, exits 2 and leaves @ as the merge
// [H, U] holding a jj conflict, which jj git push refuses, with no ref or bookmark of the carry's.
// The report names the sides as jj labels them and the resolve tools that take each, checked
// against the markers jj writes and the versions those tools give, where the branch's change is
// the smaller and where the target's is.
func TestCarryRefusesTwoSidedConflictJJNoPushableMarkers(t *testing.T) {
	testrepo.RequireJJ(t)
	testrepo.Isolate(t)
	for _, shape := range []struct {
		name    string
		history func(t *testing.T) (rename, string)
		branch  string
		target  string
		// targetSnapshot is whether jj shows the target as the +++++++ snapshot here.
		targetSnapshot bool
	}{
		{"one line each", twoSided, `"settled by the branch"`, `"settled on main"`, false},
		{"the target's change larger", largerTargetChange, `"settled by the branch"`, `", twice over"`, true},
	} {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			h, path := shape.history(t)
			testrepo.Git(t, h.dir, "tag", "main", h.head)
			for _, mode := range []string{"--colocate", "--no-colocate"} {
				ws := filepath.Join(t.TempDir(), "ws")
				testrepo.JJ(t, filepath.Dir(ws), "git", "clone", mode, h.dir, ws)
				testrepo.JJ(t, ws, "new", h.head)
				o := runCarry(t, carry.Options{Dir: ws})
				if o.err != nil || o.code != 2 {
					t.Fatalf("%s: want exit 2 for a conflict left:\n%s", mode, o)
				}
				if !strings.Contains(o.stdout, "legion-carry: CONFLICT") || !strings.Contains(o.stdout, path) || !strings.Contains(o.stdout, "\nNext: ") {
					t.Fatalf("%s: the report names no CONFLICT, no %s or no Next line:\n%s", mode, path, o)
				}
				if got := testrepo.JJ(t, ws, "log", "--no-graph", "-r", "@", "-T", `conflict ++ " " ++ parents.map(|c| c.commit_id()).join(" ")`); got != "true "+h.head+" "+h.upstream {
					t.Fatalf("%s: @ reads %q, want a conflict with parents %s %s", mode, got, h.head, h.upstream)
				}
				if got := testrepo.JJ(t, ws, "file", "list", "-r", "@", "-T", `if(conflict, path ++ "\n")`); got != path {
					t.Fatalf("%s: @'s conflicted paths are %q, want %s", mode, got, path)
				}
				// The labels the report names are the labels jj writes on each side.
				const revision = `remote_bookmarks(exact:"main", exact:"origin")`
				target, branch := "legion-carry: the target, "+revision, "legion-carry: your branch with the moves applied"
				for _, phrase := range []string{
					fmt.Sprintf("the target is the side labelled %q", target),
					fmt.Sprintf("your branch with the moves applied is the side labelled %q or with @'s own description %q", branch, "Merge "+revision+" into the branch"),
					"jj picks per conflict which side it shows as the +++++++ snapshot",
					"resolve --tool :ours <path>` takes your branch's version and `--tool :theirs` the target's",
				} {
					if !strings.Contains(o.stdout, phrase) {
						t.Fatalf("%s: the report does not say %q:\n%s", mode, phrase, o.stdout)
					}
				}
				content := testrepo.Read(t, ws, path)
				branchLabelled := strings.Contains(content, "\""+branch+"\"") || strings.Contains(content, "\"Merge "+revision+" into the branch\" (restore destination)")
				if !strings.Contains(content, "\""+target+"\"") || !branchLabelled {
					t.Fatalf("%s: %s's markers do not carry the labels the report names:\n%s", mode, path, content)
				}
				snapshot := ""
				for line := range strings.Lines(content) {
					if strings.HasPrefix(line, "+++++++ ") {
						snapshot = line
					}
				}
				if strings.Contains(snapshot, target) != shape.targetSnapshot {
					t.Fatalf("%s: jj's +++++++ snapshot side is %q here; this shape expects the target there: %v, so it does not show what it is for:\n%s", mode, snapshot, shape.targetSnapshot, content)
				}
				if strings.Contains(o.stdout, "(<<<<<<<) is") {
					t.Fatalf("%s: the jj report claims which side git's <<<<<<< marker holds:\n%s", mode, o.stdout)
				}
				// The resolve tools the report names give the sides it says they give.
				for tool, want := range map[string]string{":ours": shape.branch, ":theirs": shape.target} {
					testrepo.JJ(t, ws, "new", "@")
					testrepo.JJ(t, ws, "resolve", "--tool", tool, "root-file:\""+path+"\"")
					if got := testrepo.Read(t, ws, path); !strings.Contains(got, want) || strings.Contains(got, "<<<<<<<") {
						t.Fatalf("%s: `jj resolve --tool %s` gave %s as\n%s\nwant the side holding %s", mode, tool, path, got, want)
					}
					testrepo.JJ(t, ws, "abandon", "@")
					testrepo.JJ(t, ws, "edit", "@-")
				}
				noLeftovers(t, ws)
				remote := t.TempDir()
				testrepo.Git(t, remote, "init", "-q", "--bare")
				testrepo.JJ(t, ws, "git", "remote", "add", "pushable", remote)
				testrepo.JJ(t, ws, "bookmark", "create", "carried", "-r", "@")
				if out, err := testrepo.Try(ws, "jj", "git", "push", "--dry-run", "--remote", "pushable", "--bookmark", "carried"); err == nil || !strings.Contains(err.Error(), "conflict") {
					t.Fatalf("%s: jj git push --dry-run of the carried @ was not refused for its conflict: %v\n%s", mode, err, out)
				}
			}
		})
	}
}

// dirRenamedOnMain is the rename with main renaming the directory from to to after the move, and
// the branch, holding branch, adding the file added under from: git's merge-tree, with
// merge.directoryRenames=conflict, conflicts at to/<file> with the branch's version alone, and
// jj's merge there is a clean add. settleConflict also makes both sides edit settle.go's line, as
// twoSided does, a conflict inside the move.
func dirRenamedOnMain(t *testing.T, from, to, added string, settleConflict bool) rename {
	t.Helper()
	branch := map[string]string{from + "/" + added: "package x\n\n// Added by the branch.\n"}
	if settleConflict {
		branch[oldDir+"/settle.go"] = strings.Replace(settleBase, `"settled"`, `"settled by the branch"`, 1)
	}
	h := newRename(t, branch)
	testrepo.Git(t, h.dir, "checkout", "-q", "main")
	testrepo.Git(t, h.dir, "mv", from, to)
	var files map[string]string
	if settleConflict {
		files = map[string]string{newDir + "/settle.go": strings.Replace(settleBase, `"settled"`, `"settled on main"`, 1)}
	}
	h.upstream = testrepo.Commit(t, h.dir, files, nil, "main renames "+from+" to "+to)
	testrepo.Git(t, h.dir, "checkout", "-q", "branch")
	return h
}

// jjCarry carries h in a new jj workspace cloned from it, with @ an empty commit on H.
func jjCarry(t *testing.T, h rename, mode string) (string, outcome) {
	t.Helper()
	ws := filepath.Join(t.TempDir(), "ws")
	testrepo.JJ(t, filepath.Dir(ws), "git", "clone", mode, h.dir, ws)
	testrepo.JJ(t, ws, "new", h.head)
	return ws, runCarry(t, carry.Options{Dir: ws})
}

// renamedWithEdit is the rename with main renaming api/api.go to api/renamed.go and editing its
// last line after the move, while the branch edits the same line in api/api.go: git's merge-tree
// follows the rename and conflicts at api/renamed.go.
func renamedWithEdit(t *testing.T) rename {
	t.Helper()
	h := newRename(t, map[string]string{"api/api.go": strings.Replace(apiBase, "asks.Followers()", "2 * asks.Followers()", 1)})
	testrepo.Git(t, h.dir, "checkout", "-q", "main")
	testrepo.Git(t, h.dir, "mv", "api/api.go", "api/renamed.go")
	moved := testrepo.Read(t, h.dir, "api/renamed.go")
	h.upstream = testrepo.Commit(t, h.dir, map[string]string{"api/renamed.go": strings.Replace(moved, "asks.Followers()", "asks.Followers() + 1", 1)}, nil, "main renames api.go and edits its last line")
	testrepo.Git(t, h.dir, "checkout", "-q", "branch")
	return h
}

// gitConflicted lists the paths git's index holds unmerged in dir.
func gitConflicted(t *testing.T, dir string) []string {
	t.Helper()
	var paths []string
	for line := range strings.Lines(testrepo.Git(t, dir, "ls-files", "--unmerged")) {
		if _, p, ok := strings.Cut(strings.TrimRight(line, "\n"), "\t"); ok && !slices.Contains(paths, p) {
			paths = append(paths, p)
		}
	}
	slices.Sort(paths)
	return paths
}

// A jj carry leaves exactly the paths git's carry leaves conflicted, and exits 2 where git does:
// a one-stage file-location entry (a file the branch added under a directory main renamed, which
// jj's merge alone would take clean), outside and inside the move's writes; the same beside a
// content conflict in the move; and a conflict git finds through a rename, whose branch edit jj
// keeps in the conflict. jj's merge decides no path's content.
func TestCarryJJConflictsWhereGitDoes(t *testing.T) {
	testrepo.RequireJJ(t)
	testrepo.Isolate(t)
	for _, tc := range []struct {
		name    string
		history func(t *testing.T) rename
		want    []string
		keep    map[string]string
	}{
		{"a file-location entry outside the move", func(t *testing.T) rename {
			return dirRenamedOnMain(t, "internal/other", "internal/elsewhere", "p.go", false)
		}, []string{"internal/elsewhere/p.go"}, map[string]string{"internal/elsewhere/p.go": "// Added by the branch."}},
		{"a file-location entry inside the move's writes", func(t *testing.T) rename {
			return dirRenamedOnMain(t, "api", "internal/dispatch/api", "new.go", false)
		}, []string{"internal/dispatch/api/new.go"}, map[string]string{"internal/dispatch/api/new.go": "// Added by the branch."}},
		{"a file-location entry beside a conflict in the move", func(t *testing.T) rename {
			return dirRenamedOnMain(t, "internal/other", "internal/elsewhere", "p.go", true)
		}, []string{"internal/dispatch/modules/asks/settle.go", "internal/elsewhere/p.go"}, map[string]string{newDir + "/settle.go": "settled by the branch"}},
		{"a conflict through a rename", renamedWithEdit, []string{"api/renamed.go"}, map[string]string{"api/renamed.go": "2 * asks.Followers()"}},
		{"an empty .gitkeep the branch adds under a directory main renamed", func(t *testing.T) rename {
			h := newRename(t, map[string]string{"internal/other/.gitkeep": ""})
			testrepo.Git(t, h.dir, "checkout", "-q", "main")
			testrepo.Git(t, h.dir, "mv", "internal/other", "internal/elsewhere")
			h.upstream = testrepo.Commit(t, h.dir, nil, nil, "main renames internal/other")
			testrepo.Git(t, h.dir, "checkout", "-q", "branch")
			return h
		}, []string{"internal/elsewhere/.gitkeep"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := tc.history(t)
			for _, mode := range []string{"--colocate", "--no-colocate"} {
				ws, j := jjCarry(t, h, mode)
				if j.err != nil || j.code != 2 || !slices.Equal(j.result.Conflicted, tc.want) {
					t.Fatalf("%s: want exit 2 with %v conflicted:\n%s", mode, tc.want, j)
				}
				if got := testrepo.JJ(t, ws, "file", "list", "-r", "@", "-T", `if(conflict, path ++ "\n")`); got != strings.Join(tc.want, "\n") {
					t.Fatalf("%s: @'s conflicted paths are %q, want %v", mode, got, tc.want)
				}
				for p, text := range tc.keep {
					if content := testrepo.Read(t, ws, p); !strings.Contains(content, text) {
						t.Fatalf("%s: %s's conflict lost %q:\n%s", mode, p, text, content)
					}
				}
				noLeftovers(t, ws)
			}
			g := runCarry(t, carry.Options{Dir: h.dir, Target: "main"})
			if g.err != nil || g.code != 2 || !slices.Equal(g.result.Conflicted, tc.want) || !slices.Equal(gitConflicted(t, h.dir), tc.want) {
				t.Fatalf("git: want exit 2 with %v unmerged in the index, as jj left them:\n%s", tc.want, g)
			}
		})
	}
}
