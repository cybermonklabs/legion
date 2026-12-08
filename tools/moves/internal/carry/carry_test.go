package carry_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/tools/moves/internal/carry"
	"github.com/cybermonklabs/legion/tools/moves/internal/manifest"
	"github.com/cybermonklabs/legion/tools/moves/internal/testrepo"
	"github.com/cybermonklabs/legion/tools/moves/internal/transform"
)

// The caller's GIT_* variables do not change what the carry computes or where it writes:
// GIT_LITERAL_PATHSPECS would hide every Go file from the import rewrite, and GIT_DIR and
// GIT_INDEX_FILE would point git at another store and index.
func TestCarryIgnoresTheCallersGitEnvironment(t *testing.T) {
	testrepo.Isolate(t)
	h := newRename(t, branchWork())
	for name, value := range map[string]string{
		"GIT_LITERAL_PATHSPECS": "1",
		"GIT_DIR":               filepath.Join(t.TempDir(), "elsewhere.git"),
		"GIT_INDEX_FILE":        filepath.Join(t.TempDir(), "elsewhere-index"),
	} {
		t.Setenv(name, value)
	}
	o := runCarry(t, carry.Options{Dir: h.dir, Target: "main"})
	for _, name := range []string{"GIT_LITERAL_PATHSPECS", "GIT_DIR", "GIT_INDEX_FILE"} {
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	if o.err != nil || o.code != 0 {
		t.Fatalf("the carry did not carry clean with the caller's GIT_* variables set:\n%s", o)
	}
	checkCarried(t, h.dir, "HEAD")
}

// A global git configuration that changes merge results does not change the carry's merge: it
// defines a merge driver that fails every file, named by the repository's own .gitattributes and
// by a global attributes file, and the carry gives the same tree and exit as an isolated run.
func TestCarryIgnoresTheCallersGitConfig(t *testing.T) {
	testrepo.Isolate(t)
	history := func(t *testing.T) rename {
		dir := testrepo.Init(t, map[string]string{".gitattributes": "f.txt merge=evil\n", "f.txt": "a\nb\nc\nd\ne\n"})
		base := testrepo.Git(t, dir, "rev-parse", "HEAD")
		upstream := testrepo.Commit(t, dir, map[string]string{"f.txt": "A\nb\nc\nd\ne\n"}, nil, "main edits line 1")
		testrepo.Git(t, dir, "checkout", "-q", "-b", "branch", base)
		head := testrepo.Commit(t, dir, map[string]string{"f.txt": "a\nb\nc\nd\nE\n"}, nil, "the branch edits line 5")
		return rename{dir: dir, base: base, upstream: upstream, head: head}
	}
	isolated := history(t)
	if o := runCarry(t, carry.Options{Dir: isolated.dir, Target: "main"}); o.err != nil || o.code != 0 {
		t.Fatalf("the isolated carry did not carry clean:\n%s", o)
	}
	hostile := history(t)
	// The person's own global configuration, read from $HOME as git reads it by default: the
	// caller's GIT_CONFIG_GLOBAL is unset, so only the carry's own setting keeps it out.
	home := t.TempDir()
	attributes := filepath.Join(home, "hostile.attributes")
	testrepo.Write(t, home, map[string]string{
		"hostile.attributes": "* merge=evil\n",
		".gitconfig":         "[core]\n\tattributesFile = " + attributes + "\n[merge \"evil\"]\n\tdriver = false\n",
	})
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("GIT_CONFIG_GLOBAL", "")
	if err := os.Unsetenv("GIT_CONFIG_GLOBAL"); err != nil {
		t.Fatal(err)
	}
	if out, err := testrepo.Try(hostile.dir, "git", "merge-tree", "--write-tree", hostile.head, hostile.upstream); err == nil {
		t.Fatalf("plain git merge-tree merged clean under the hostile configuration, so it changes nothing here:\n%s", out)
	}
	o := runCarry(t, carry.Options{Dir: hostile.dir, Target: "main"})
	if o.err != nil || o.code != 0 {
		t.Fatalf("the carry under a hostile global git configuration did not carry clean:\n%s", o)
	}
	if want, got := testrepo.Git(t, isolated.dir, "rev-parse", "HEAD^{tree}"), testrepo.Git(t, hostile.dir, "rev-parse", "HEAD^{tree}"); got != want {
		t.Fatalf("the hostile run's tree is %s, the isolated run's %s", got, want)
	}
	if content := testrepo.Show(t, hostile.dir, "HEAD", "f.txt"); content != "A\nb\nc\nd\nE" {
		t.Fatalf("f.txt is %q, want both edits", content)
	}
}

// A global attributes file at git's default location, $XDG_CONFIG_HOME/git/attributes, which git
// reads with no configuration at all, does not change the carry's merge: it names the built-in
// binary merge driver for every path, under which plain git merge-tree conflicts on a file both
// sides edited, and the carry still merges both edits.
func TestCarryIgnoresTheCallersGlobalAttributes(t *testing.T) {
	testrepo.Isolate(t)
	dir := testrepo.Init(t, map[string]string{"f.txt": "a\nb\nc\nd\ne\n"})
	base := testrepo.Git(t, dir, "rev-parse", "HEAD")
	testrepo.Commit(t, dir, map[string]string{"f.txt": "A\nb\nc\nd\ne\n"}, nil, "main edits line 1")
	testrepo.Git(t, dir, "checkout", "-q", "-b", "branch", base)
	testrepo.Commit(t, dir, map[string]string{"f.txt": "a\nb\nc\nd\nE\n"}, nil, "the branch edits line 5")
	home := t.TempDir()
	testrepo.Write(t, home, map[string]string{".config/git/attributes": "* merge=binary\n"})
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	if out, err := testrepo.Try(dir, "git", "merge-tree", "--write-tree", "branch", "main"); err == nil {
		t.Fatalf("plain git merge-tree merged clean under the default-location attributes file, so it changes nothing here:\n%s", out)
	}
	o := runCarry(t, carry.Options{Dir: dir, Target: "main"})
	if o.err != nil || o.code != 0 {
		t.Fatalf("the carry under a default-location global attributes file did not carry clean:\n%s", o)
	}
	if content := testrepo.Show(t, dir, "HEAD", "f.txt"); content != "A\nb\nc\nd\nE" {
		t.Fatalf("f.txt is %q, want both edits", content)
	}
}

// checkCarried holds the tree of rev, in the store dir reads, to the rename carried: nothing left
// under the old directory, the branch's edit and new file at the new one, every import on the new
// path, the existing caller keeping both its imports, and the doc rewritten.
func checkCarried(t *testing.T, dir, rev string) {
	t.Helper()
	paths := testrepo.Paths(t, dir, rev)
	for _, p := range paths {
		if strings.HasPrefix(p, oldDir+"/") {
			t.Fatalf("%s is left at the old path; tree holds %v", p, paths)
		}
	}
	show := func(p string) string { return testrepo.Show(t, dir, rev, p) }
	if !strings.Contains(show(newDir+"/settle.go"), "settled by the branch") {
		t.Fatalf("the branch's edit did not reach %s/settle.go:\n%s", newDir, show(newDir+"/settle.go"))
	}
	if !slices.Contains(paths, newDir+"/new.go") {
		t.Fatalf("the branch's new file is not at %s/new.go; tree holds %v", newDir, paths)
	}
	for _, p := range []string{"api/caller.go", "api/api.go"} {
		if content := show(p); strings.Contains(content, `"`+oldPkg+`"`) || !strings.Contains(content, `"`+newPkg+`"`) {
			t.Fatalf("%s does not import the new path alone:\n%s", p, content)
		}
	}
	if api := show("api/api.go"); !strings.Contains(api, `"example.com/m/internal/other"`) {
		t.Fatalf("the branch's added import was lost from api/api.go:\n%s", api)
	}
	if notes := show("docs/notes.md"); notes != "Asks live in internal/dispatch/modules/asks." {
		t.Fatalf("docs/notes.md = %q", notes)
	}
}

// A branch that edits a file under the moved directory, adds a file there and adds a caller of
// the old import path carries clean over the move, and every file and import ends at the new
// path; an ordinary git merge of the same commits conflicts.
func TestTransformedBaseCarryRename(t *testing.T) {
	testrepo.Isolate(t)
	h := newRename(t, branchWork())
	o := runCarry(t, carry.Options{Dir: h.dir, Target: "main"})
	if o.err != nil || o.code != 0 {
		t.Fatalf("the carry did not carry clean:\n%s", o)
	}
	if !slices.Equal(o.result.Moves, []string{asksID}) {
		t.Fatalf("Moves = %v, want [%s]", o.result.Moves, asksID)
	}
	if p1, p2 := testrepo.Git(t, h.dir, "rev-parse", "HEAD^1"), testrepo.Git(t, h.dir, "rev-parse", "HEAD^2"); p1 != h.head || p2 != h.upstream {
		t.Fatalf("the carry's merge has parents %s %s, want H %s and U %s", p1, p2, h.head, h.upstream)
	}
	checkCarried(t, h.dir, "HEAD")
	if status := testrepo.Git(t, h.dir, "status", "--porcelain"); status != "" {
		t.Fatalf("the checkout is not clean after the carry: %s", status)
	}
	if !strings.Contains(o.stdout, asksID) || !strings.Contains(o.stdout, "Next: ") {
		t.Fatalf("the carry's report names no move or no Next line:\n%s", o.stdout)
	}

	plain := t.TempDir()
	testrepo.Git(t, plain, "clone", "-q", "--no-local", h.dir, ".")
	testrepo.Git(t, plain, "checkout", "-q", h.head)
	if out, err := testrepo.Try(plain, "git", "merge", "--no-edit", "origin/main"); err == nil {
		t.Fatalf("an ordinary git merge of the same commits merged clean, so this test shows nothing the carry adds:\n%s", out)
	}
}

// Two maps in B..U, the second renaming the directory the first made, compose in U's first-parent
// order, whatever their IDs: the second map's ID is the earlier one.
func TestTransformedBaseCarryTwoMoveComposition(t *testing.T) {
	testrepo.Isolate(t)
	ctx := context.Background()
	dir := testrepo.Init(t, map[string]string{"one/f.txt": "l1\nl2\nl3\n", "one/keep.txt": "k\n", "docs/where.md": "Files live in one/f.txt.\n"})
	h := rename{dir: dir, base: testrepo.Git(t, dir, "rev-parse", "HEAD")}
	r := openRepo(t, dir)
	first := manifest.Manifest{ID: "20261201130000-first", Kind: manifest.FileRename, Sources: []string{"one"}, Destinations: []string{"two"}, NonGoTargets: []string{"docs/**"}, Writes: []string{"one", "two", "docs"}}
	second := manifest.Manifest{ID: "20261201120000-second", Kind: manifest.FileRename, Sources: []string{"two"}, Destinations: []string{"three"}, NonGoTargets: []string{"docs/**"}, Writes: []string{"two", "three", "docs"}}
	m1 := testrepo.MoveCommit(t, r, h.base, first)
	h.upstream = testrepo.MoveCommit(t, r, m1, second)
	testrepo.Git(t, dir, "update-ref", "refs/heads/main", h.upstream)
	testrepo.Git(t, dir, "checkout", "-q", "-b", "branch", h.base)
	h.head = testrepo.Commit(t, dir, map[string]string{"one/f.txt": "l1\nl2 by the branch\nl3\n", "one/g.txt": "g\n"}, nil, "branch work")

	loaded, err := manifest.Enumerate(ctx, r, h.base, h.upstream)
	if err != nil {
		t.Fatal(err)
	}
	composed, err := transform.Compose(ctx, r, h.head+"^{tree}", loaded)
	if err != nil {
		t.Fatal(err)
	}
	once, err := transform.Apply(ctx, r, h.head+"^{tree}", first)
	if err != nil {
		t.Fatal(err)
	}
	twice, err := transform.Apply(ctx, r, once, second)
	if err != nil {
		t.Fatal(err)
	}
	if composed != twice {
		t.Fatalf("the composed tree %s differs from T_second(T_first(H)) %s: maps applied as %v", composed, twice, loaded)
	}

	o := runCarry(t, carry.Options{Dir: dir, Target: "main"})
	if o.err != nil || o.code != 0 {
		t.Fatalf("the carry did not carry clean:\n%s", o)
	}
	if !slices.Equal(o.result.Moves, []string{first.ID, second.ID}) {
		t.Fatalf("Moves = %v, want [%s %s]", o.result.Moves, first.ID, second.ID)
	}
	paths := testrepo.Paths(t, dir, "HEAD")
	if !slices.Equal(paths, []string{"docs/where.md", "three/f.txt", "three/g.txt", "three/keep.txt", manifest.RegistryDir + "/" + second.ID + "/manifest.json", manifest.RegistryDir + "/" + first.ID + "/manifest.json"}) {
		slices.Sort(paths)
		t.Fatalf("the carried tree holds %v", paths)
	}
	if f := testrepo.Show(t, dir, "HEAD", "three/f.txt"); f != "l1\nl2 by the branch\nl3" {
		t.Fatalf("three/f.txt = %q", f)
	}
	if where := testrepo.Show(t, dir, "HEAD", "docs/where.md"); where != "Files live in three/f.txt." {
		t.Fatalf("docs/where.md = %q", where)
	}
}

// The rename carried in a jj workspace, colocated and not, gives the tree the git carry gives.
func TestTransformedBaseCarryJJWorkspace(t *testing.T) {
	testrepo.RequireJJ(t)
	testrepo.Isolate(t)
	h := newRename(t, branchWork())
	gitClone := t.TempDir()
	testrepo.Git(t, gitClone, "clone", "-q", "--no-local", h.dir, ".")
	testrepo.Git(t, gitClone, "checkout", "-q", h.head)
	if o := runCarry(t, carry.Options{Dir: gitClone}); o.err != nil || o.code != 0 {
		t.Fatalf("the git carry failed:\n%s", o)
	}
	want := testrepo.Git(t, gitClone, "rev-parse", "HEAD^{tree}")

	for _, mode := range []string{"--colocate", "--no-colocate"} {
		t.Run(mode, func(t *testing.T) {
			ws := filepath.Join(t.TempDir(), "ws")
			testrepo.JJ(t, filepath.Dir(ws), "git", "clone", mode, h.dir, ws)
			testrepo.JJ(t, ws, "new", h.head)
			o := runCarry(t, carry.Options{Dir: ws})
			if o.err != nil || o.code != 0 {
				t.Fatalf("the jj carry did not carry clean:\n%s", o)
			}
			merge := testrepo.JJ(t, ws, "log", "--no-graph", "-r", "@-", "-T", "commit_id")
			if parents := testrepo.JJ(t, ws, "log", "--no-graph", "-r", "@-", "-T", `parents.map(|c| c.commit_id()).join(" ")`); parents != h.head+" "+h.upstream {
				t.Fatalf("the jj merge has parents %s, want %s %s", parents, h.head, h.upstream)
			}
			r := openRepo(t, ws)
			got, err := r.Tree(context.Background(), merge)
			if err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Fatalf("the jj carry gave tree %s, the git carry %s", got, want)
			}
			noLeftovers(t, ws)
		})
	}
}

// A normal Git conflict keeps the repository path unchanged in Result and in the work tree, while
// the report displays it as an ASCII-only literal.
func TestCarryReportsConflictedPathsAsASCIILiterals(t *testing.T) {
	testrepo.Isolate(t)
	const conflicted = "conflicts/name with café.txt"
	dir := testrepo.Init(t, map[string]string{conflicted: "base\n"})
	base := testrepo.Git(t, dir, "rev-parse", "HEAD")
	testrepo.Commit(t, dir, map[string]string{conflicted: "target\n"}, nil, "target")
	testrepo.Git(t, dir, "checkout", "-q", "-b", "branch", base)
	testrepo.Commit(t, dir, map[string]string{conflicted: "branch\n"}, nil, "branch")

	o := runCarry(t, carry.Options{Dir: dir, Target: "main"})
	if o.err != nil || o.code != 2 {
		t.Fatalf("carry = %s, want an unresolved conflict", o)
	}
	if !slices.Equal(o.result.Conflicted, []string{conflicted}) {
		t.Fatalf("Conflicted = %q, want the repository path %q", o.result.Conflicted, conflicted)
	}
	if content := testrepo.Read(t, dir, conflicted); !strings.Contains(content, "<<<<<<< ") {
		t.Fatalf("the repository path holds no conflict markers:\n%s", content)
	}
	const want = "  \"conflicts/name with caf\\u00e9.txt\"\n"
	if !strings.Contains(o.stdout, want) || strings.Contains(o.stdout, conflicted) {
		t.Fatalf("the conflict report did not display the path as %s:\n%s", want, o.stdout)
	}
}
