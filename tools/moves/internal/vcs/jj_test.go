package vcs_test

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/tools/moves/internal/gitx"
	"github.com/cybermonklabs/legion/tools/moves/internal/refuse"
	"github.com/cybermonklabs/legion/tools/moves/internal/testrepo"
	"github.com/cybermonklabs/legion/tools/moves/internal/vcs"
)

var jjHistoryTemplates [2]struct {
	sync.Once
	dir  string
	seed history
}

func TestMain(m *testing.M) {
	code := testrepo.Run(m)
	for i := range jjHistoryTemplates {
		if dir := jjHistoryTemplates[i].dir; dir != "" {
			if err := os.RemoveAll(dir); err != nil {
				fmt.Fprintln(os.Stderr, err)
				code = 1
			}
		}
	}
	os.Exit(code)
}

func jjHistory(t *testing.T, colocate bool) history {
	t.Helper()
	template := &jjHistoryTemplates[0]
	if colocate {
		template = &jjHistoryTemplates[1]
	}
	template.Do(func() {
		dir, err := os.MkdirTemp("", "moves-jj-history-")
		if err != nil {
			t.Fatal(err)
		}
		template.dir = dir
		template.seed = buildJJHistory(t, dir, colocate)
	})
	if template.seed.dir == "" {
		t.Fatal("another case could not initialize the Jujutsu history")
	}
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(template.dir)); err != nil {
		t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	h := template.seed
	h.dir = root
	return h
}

func buildJJHistory(t *testing.T, dir string, colocate bool) history {
	t.Helper()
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
	return history{dir: dir, base: base, head: head, upstream: upstream}
}

func dirRenameHistory(t *testing.T, colocate, content bool) history {
	t.Helper()
	return dirRenameHistoryAdding(t, colocate, content, "c.txt", "c by the branch\n")
}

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

func noCarryLeftovers(t *testing.T, dir string) {
	t.Helper()
	ctx := testrepo.Context(context.Background())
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
	t.Parallel()
	ctx := testrepo.Context(context.Background())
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

// The no-identity remedy gets copied into scripts and test sandboxes whose HOME and
// XDG_CONFIG_HOME are temporary while JJ_CONFIG still names the person's own config. jj writes
// `config set --user` into the first file that JJ_CONFIG names and that exists, whatever HOME is,
// and -R does not scope it, so the remedy names --repo, which writes this repository's own config
// and ignores JJ_CONFIG.
func TestJJNoIdentityRemedyLeavesThePersonsOwnConfig(t *testing.T) {
	// Not parallel: t.Setenv of HOME, XDG_CONFIG_HOME and JJ_CONFIG, and JJ_USER and JJ_EMAIL unset.
	testrepo.RequireJJ(t)
	h := jjHistory(t, true)
	m := cleanMerge(t, h)
	sandbox := t.TempDir()
	person := filepath.Join(sandbox, "person", ".config", "jj", "config.toml")
	const own = "# the person's own jj config, inherited through JJ_CONFIG\n[ui]\ncolor = \"never\"\n"
	for _, dir := range []string{filepath.Dir(person), filepath.Join(sandbox, "home"), filepath.Join(sandbox, "config")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(person, []byte(own), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", filepath.Join(sandbox, "home"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(sandbox, "config"))
	t.Setenv("JJ_CONFIG", person)
	for _, name := range []string{"JJ_USER", "JJ_EMAIL"} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}

	ctx := context.Background()
	co, err := vcs.Detect(ctx, h.dir)
	if err != nil {
		t.Fatal(err)
	}
	refusal := refusalOf(t, co.WriteClean(ctx, m, false), "no-identity")
	var remedies []string
	for i, part := range strings.Split(refusal.Next, "`") {
		if i%2 == 1 && strings.Contains(part, " config set ") {
			remedies = append(remedies, part)
		}
	}
	if len(remedies) != 2 {
		t.Fatalf("the no-identity Next %q names %d jj config set commands, want 2 (user.name and user.email)", refusal.Next, len(remedies))
	}
	fill := strings.NewReplacer("'<name>'", "'carry test'", "'<email>'", "'carry@example.invalid'")
	for _, remedy := range remedies {
		command := fill.Replace(remedy)
		if command == remedy {
			t.Fatalf("the remedy %q has no '<name>' or '<email>' to fill in", remedy)
		}
		cmd := exec.Command("sh", "-c", command)
		cmd.Dir = sandbox
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", command, err, out)
		}
	}
	got, err := os.ReadFile(person)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != own {
		t.Fatalf("following the no-identity remedy %q changed the person's own jj config %s, which JJ_CONFIG named while HOME and XDG_CONFIG_HOME were a sandbox's; it now holds:\n%s", refusal.Next, person, got)
	}
	if err := co.WriteClean(ctx, m, false); err != nil {
		t.Fatalf("the carry still refuses after the person follows its no-identity remedy: %v", err)
	}
	control := exec.Command("jj", "-R", h.dir, "config", "set", "--user", "user.name", "control")
	control.Dir = sandbox
	if out, err := control.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", control, err, out)
	}
	if got, err := os.ReadFile(person); err != nil || !strings.Contains(string(got), `name = "control"`) {
		t.Fatalf("a --user write in this sandbox did not reach %s, so this test cannot see the remedy write the person's config: %q, %v", person, got, err)
	}
}

func TestJJAdapter(t *testing.T) {
	testrepo.RequireJJ(t)
	t.Parallel()
	ctx := testrepo.Context(context.Background())
	for _, colocate := range []bool{true, false} {
		name := "no-colocate"
		if colocate {
			name = "colocate"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			t.Run("detects jj and starts from an empty working copy", func(t *testing.T) {
				t.Parallel()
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
				t.Parallel()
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
				t.Parallel()
				h := jjHistory(t, colocate)
				testrepo.JJ(t, h.dir, "new", h.head, h.upstream)
				co, _ := vcs.Detect(ctx, h.dir)
				_ = refusalOf(t, co.Refuse(ctx), "conflicted-working-copy")
			})

			t.Run("WriteClean makes the merge with parents H then U under an empty @", func(t *testing.T) {
				t.Parallel()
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
				t.Parallel()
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
				t.Parallel()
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

			t.Run("WriteConflict holds a conflict git found through a rename, the branch's edit kept", func(t *testing.T) {
				t.Parallel()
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

			for _, content := range []bool{false, true} {
				want := "new/c.txt"
				if content {
					want = "f.txt\nnew/c.txt"
				}
				t.Run("WriteConflict holds a one-stage file-location entry as a conflict, conflicted "+strings.ReplaceAll(want, "\n", " and "), func(t *testing.T) {
					t.Parallel()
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

			t.Run("WriteConflict holds a one-stage empty file as a conflict", func(t *testing.T) {
				t.Parallel()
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

			t.Run("WriteConflict holds a three-stage conflict with one empty side", func(t *testing.T) {
				t.Parallel()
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
				t.Parallel()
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
