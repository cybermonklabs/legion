package carry_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/carry"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/splittest"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
)

const (
	splitID     = "20261201150000-guide"
	splitShared = "docs/guide.md"
	splitDir    = "docs/guide"
	// splitGuide is the shared file before the move: a preamble and three entries, two of them
	// with a comment line of their own.
	splitGuide = "# The guide.\nRead each entry.\n\n# Alpha's reason.\nentry alpha\n  value 1\n\nentry beta\n  value 2\n\n# Gamma's reason.\nentry gamma\n  value 3\n"
)

func splitGuideMap(settle ...string) manifest.Manifest {
	return splittest.Map(splitID, splitShared, splitDir, "^entry ", settle...)
}

func entryPath(name string) string { return splitDir + "/entry-" + name }

// split is a history with a file_split on main: B holds the shared guide; main is the move, made
// as a move pull request makes it, and then main's own edits of the split files (U); H is a
// branch from B.
type split struct {
	dir, base, upstream, head string
}

// newSplit builds the history in a git repository, with main at U and the branch checked out at
// H. onMain and removeOnMain are main's edits after the move (none for U the move itself), and
// onBranch is H's change of the shared file and any other path over B.
func newSplit(t *testing.T, m manifest.Manifest, onMain map[string]string, removeOnMain []string, onBranch map[string]string) split {
	t.Helper()
	dir := testrepo.Init(t, map[string]string{splitShared: splitGuide, "README.md": "readme\n"})
	r := openRepo(t, dir)
	s := split{dir: dir, base: testrepo.Git(t, dir, "rev-parse", "HEAD")}
	s.upstream = splittest.MoveCommit(t, r, s.base, m)
	testrepo.Git(t, dir, "checkout", "-q", "--detach")
	testrepo.Git(t, dir, "update-ref", "refs/heads/main", s.upstream)
	if onMain != nil || removeOnMain != nil {
		testrepo.Git(t, dir, "checkout", "-q", "main")
		s.upstream = testrepo.Commit(t, dir, onMain, removeOnMain, "main edits the split files")
	}
	testrepo.Git(t, dir, "checkout", "-q", "-b", "branch", s.base)
	s.head = testrepo.Commit(t, dir, onBranch, nil, "branch work")
	return s
}

// splitBranchWork edits the guide's preamble and entry beta's value, and adds entry delta between
// beta and gamma; main edits entry alpha's value after the move.
func splitBranchWork() (map[string]string, map[string]string) {
	onMain := map[string]string{entryPath("alpha"): "# Alpha's reason.\nentry alpha\n  value 1 on main\n\n"}
	onBranch := map[string]string{splitShared: "# The guide.\nRead each entry twice.\n\n# Alpha's reason.\nentry alpha\n  value 1\n\nentry beta\n  value 2 by the branch\n\nentry delta\n  value 4\n\n# Gamma's reason.\nentry gamma\n  value 3\n"}
	return onMain, onBranch
}

// checkSplitCarried holds the tree of rev to the split carried: main's edit of alpha, the
// branch's edit of beta, its new entry delta, gamma as it was, and the skeleton with the branch's
// preamble edit and delta's line.
func checkSplitCarried(t *testing.T, dir, rev string) {
	t.Helper()
	want := map[string]string{
		entryPath("alpha"): "# Alpha's reason.\nentry alpha\n  value 1 on main\n\n",
		entryPath("beta"):  "entry beta\n  value 2 by the branch\n\n",
		entryPath("delta"): "entry delta\n  value 4\n\n",
		entryPath("gamma"): "# Gamma's reason.\nentry gamma\n  value 3\n",
		splitShared:        "# The guide.\nRead each entry twice.\n\n@entry docs/guide/entry-alpha\n@entry docs/guide/entry-beta\n@entry docs/guide/entry-delta\n@entry docs/guide/entry-gamma\n",
	}
	r := openRepo(t, dir)
	for p, content := range want {
		if got, ok := splitShow(r, rev, p); !ok || got != content {
			t.Fatalf("%s at %s = %q (present %v), want %q", p, rev, got, ok, content)
		}
	}
	var docs []string
	for _, p := range testrepo.Paths(t, dir, rev) {
		if strings.HasPrefix(p, "docs/") {
			docs = append(docs, p)
		}
	}
	if !slices.Equal(docs, []string{splitShared, entryPath("alpha"), entryPath("beta"), entryPath("delta"), entryPath("gamma")}) {
		t.Fatalf("the carried tree holds %v under docs/", docs)
	}
}

// A branch that edits the shared file's preamble and one of its entries, and adds an entry,
// carries clean over the split into the per-entry files, keeping main's edit of another entry made
// after the move; an ordinary git merge of the same commits conflicts. In a jj workspace,
// colocated and not, the carry gives the same tree.
func TestTransformedBaseCarrySplit(t *testing.T) {
	testrepo.Isolate(t)
	onMain, onBranch := splitBranchWork()
	s := newSplit(t, splitGuideMap(), onMain, nil, onBranch)
	o := runCarry(t, carry.Options{Dir: s.dir, Target: "main"})
	if o.err != nil || o.code != 0 {
		t.Fatalf("the carry did not carry clean:\n%s", o)
	}
	if !slices.Equal(o.result.Moves, []string{splitID}) {
		t.Fatalf("Moves = %v, want [%s]", o.result.Moves, splitID)
	}
	if p1, p2 := testrepo.Git(t, s.dir, "rev-parse", "HEAD^1"), testrepo.Git(t, s.dir, "rev-parse", "HEAD^2"); p1 != s.head || p2 != s.upstream {
		t.Fatalf("the carry's merge has parents %s %s, want H %s and U %s", p1, p2, s.head, s.upstream)
	}
	checkSplitCarried(t, s.dir, "HEAD")
	if status := testrepo.Git(t, s.dir, "status", "--porcelain"); status != "" {
		t.Fatalf("the checkout is not clean after the carry: %s", status)
	}
	want := testrepo.Git(t, s.dir, "rev-parse", "HEAD^{tree}")

	plain := t.TempDir()
	testrepo.Git(t, plain, "clone", "-q", "--no-local", s.dir, ".")
	testrepo.Git(t, plain, "checkout", "-q", s.head)
	if out, err := testrepo.Try(plain, "git", "merge", "--no-edit", "origin/main"); err == nil {
		t.Fatalf("an ordinary git merge of the same commits merged clean, so this test shows nothing the carry adds:\n%s", out)
	}

	t.Run("jj", func(t *testing.T) {
		testrepo.RequireJJ(t)
		for _, mode := range []string{"--colocate", "--no-colocate"} {
			t.Run(mode, func(t *testing.T) {
				ws := filepath.Join(t.TempDir(), "ws")
				testrepo.JJ(t, filepath.Dir(ws), "git", "clone", mode, s.dir, ws)
				testrepo.JJ(t, ws, "new", s.head)
				// The carry runs the splitter in the workspace's own store, on B's copy and on H's,
				// rather than reusing the git carry's runs.
				runs := filepath.Join(t.TempDir(), "runs")
				t.Setenv("SPLITTEST_RUNS", runs)
				o := runCarry(t, carry.Options{Dir: ws})
				if o.err != nil || o.code != 0 {
					t.Fatalf("the jj carry did not carry clean:\n%s", o)
				}
				if ran, _ := os.ReadFile(runs); string(ran) != "run\nrun\n" {
					t.Fatalf("the jj carry ran the splitter %d times, want 2 (B's copy and H's)", strings.Count(string(ran), "run\n"))
				}
				if parents := testrepo.JJ(t, ws, "log", "--no-graph", "-r", "@-", "-T", `parents.map(|c| c.commit_id()).join(" ")`); parents != s.head+" "+s.upstream {
					t.Fatalf("the jj merge has parents %s, want %s %s", parents, s.head, s.upstream)
				}
				merge := testrepo.JJ(t, ws, "log", "--no-graph", "-r", "@-", "-T", "commit_id")
				got, err := openRepo(t, ws).Tree(context.Background(), merge)
				if err != nil {
					t.Fatal(err)
				}
				if got != want {
					t.Fatalf("the jj carry gave tree %s, the git carry %s", got, want)
				}
				noLeftovers(t, ws)
			})
		}
	})
}

// malformedMove commits on parent a move that applied m to the shared file and ships, under the
// same id, the map shipped: a move whose splitter the carry then runs is shipped's, not m's.
func malformedMove(t *testing.T, dir, parent string, m, shipped manifest.Manifest) string {
	t.Helper()
	r := openRepo(t, dir)
	moved, _ := splittest.WithRegistry(t, r, splittest.MoveTree(t, r, parent+"^{tree}", m), shipped)
	commit, err := r.CommitTree(context.Background(), nil, moved, []string{parent}, "move "+m.ID+"\n")
	if err != nil {
		t.Fatal(err)
	}
	return commit
}

// The carry refuses, with exit 1 and before writing anything, a splitter that exits non-zero, one
// that writes a path outside the map's writes, and one whose output is not the protocol's, listing
// every offending line of each in one refusal.
func TestCarryRefusesMalformedSplit(t *testing.T) {
	testrepo.Isolate(t)

	t.Run("the splitter exits non-zero", func(t *testing.T) {
		// The branch writes two entries the guide already has: the splitter refuses both lines.
		branch := map[string]string{splitShared: splitGuide + "\nentry beta\n  again\n\nentry alpha\n  again\n"}
		s := newSplit(t, splitGuideMap(), nil, nil, branch)
		o := runCarry(t, carry.Options{Dir: s.dir, Target: "main"})
		refused(t, o, "splitter-failed", s.dir, s.head, "")
		for _, want := range []string{"line 15: entry entry-beta again, first at line 8", "line 18: entry entry-alpha again, first at line 5", "exit status 1", splitShared} {
			if !strings.Contains(o.printed, want) {
				t.Fatalf("the refusal does not say %q:\n%s", want, o)
			}
		}
	})

	t.Run("the splitter writes outside the map's writes", func(t *testing.T) {
		m := splitGuideMap()
		m.Writes = []string{splitShared, entryPath("alpha"), entryPath("beta"), entryPath("gamma")}
		branch := map[string]string{splitShared: splitGuide + "\nentry delta\n  value 4\n\nentry epsilon\n  value 5\n"}
		s := newSplit(t, m, nil, nil, branch)
		o := runCarry(t, carry.Options{Dir: s.dir, Target: "main"})
		refused(t, o, "split-outside-writes", s.dir, s.head, "")
		for _, want := range []string{entryPath("delta"), entryPath("epsilon")} {
			if !strings.Contains(o.printed, want) {
				t.Fatalf("the refusal does not name %s:\n%s", want, o)
			}
		}
	})

	// shipping is a history whose move ships the splitter command splitter, and a branch that
	// does not touch the shared file.
	shipping := func(t *testing.T, splitter []string) (dir, head string) {
		t.Helper()
		dir = testrepo.Init(t, map[string]string{splitShared: splitGuide, "README.md": "readme\n"})
		base := testrepo.Git(t, dir, "rev-parse", "HEAD")
		shipped := splitGuideMap()
		shipped.Splitter = splitter
		upstream := malformedMove(t, dir, base, splitGuideMap(), shipped)
		testrepo.Git(t, dir, "checkout", "-q", "--detach")
		testrepo.Git(t, dir, "update-ref", "refs/heads/main", upstream)
		testrepo.Git(t, dir, "checkout", "-q", "-b", "branch", base)
		return dir, testrepo.Commit(t, dir, map[string]string{"README.md": "the branch's readme\n"}, nil, "branch work")
	}

	for _, tc := range []struct {
		name, script string
		says         []string
	}{
		{
			name:   "records that break the protocol",
			script: `printf 'docs/guide/a\0A\0/etc/passwd\0B\0docs/guide/a\0A again\0docs/guide/../escape\0C\0docs/other.md\0skeleton\0'`,
			says: []string{
				"record 2 (/etc/passwd)", "record 3 (docs/guide/a)", "record 4 (docs/guide/../escape)",
				"record 5 (docs/other.md)", splitShared,
			},
		},
		{name: "a dot path", script: `printf '.\0entry\0docs/guide.md\0skeleton\0'`, says: []string{"record 1 (.): not a clean repository-relative path"}},
		{name: "no output", script: `cat > /dev/null`, says: []string{"wrote nothing", splitShared}},
		{name: "a path with no content", script: `printf 'docs/guide/a\0A\0docs/guide.md\0'`, says: []string{"record 2 (docs/guide.md)", "no content"}},
		{name: "no final NUL", script: `printf 'docs/guide.md\0skeleton'`, says: []string{"NUL"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, head := shipping(t, []string{"sh", "-c", tc.script})
			o := runCarry(t, carry.Options{Dir: dir, Target: "main"})
			refused(t, o, "malformed-split", dir, head, "")
			for _, want := range tc.says {
				if !strings.Contains(o.printed, want) {
					t.Fatalf("the refusal does not say %q:\n%s", want, o)
				}
			}
		})
	}

	// A splitter that cannot start said nothing about the shared file: the carry fails before
	// writing, naming the command, rather than blaming a copy of the file.
	t.Run("a splitter that cannot start", func(t *testing.T) {
		dir, head := shipping(t, []string{"legion-carry-test-no-such-splitter"})
		o := runCarry(t, carry.Options{Dir: dir, Target: "main"})
		if o.code != 1 || !strings.Contains(o.printed, "legion-carry: FAILED: ") || strings.Contains(o.printed, "REFUSED") ||
			!strings.Contains(o.printed, "legion-carry-test-no-such-splitter") {
			t.Fatalf("want exit 1 with a FAILED line naming the splitter command, and no refusal:\n%s", o)
		}
		if got := testrepo.Git(t, dir, "rev-parse", "HEAD"); got != head {
			t.Fatalf("HEAD moved from %s to %s", head, got)
		}
		if status := testrepo.Git(t, dir, "status", "--porcelain", "--untracked-files=all"); status != "" {
			t.Fatalf("the failure changed the tree: %q", status)
		}
	})

	// A map the transform cannot run is at fault itself, not the merge base the carry transforms
	// first: the carry gives the map's own refusal, and names no carry to the move's parent and no
	// merge by hand.
	t.Run("a settle rule the carry does not know", func(t *testing.T) {
		dir := testrepo.Init(t, map[string]string{splitShared: splitGuide, "README.md": "readme\n"})
		base := testrepo.Git(t, dir, "rev-parse", "HEAD")
		upstream := malformedMove(t, dir, base, splitGuideMap(), splitGuideMap("nonsense"))
		testrepo.Git(t, dir, "checkout", "-q", "--detach")
		testrepo.Git(t, dir, "update-ref", "refs/heads/main", upstream)
		testrepo.Git(t, dir, "checkout", "-q", "-b", "branch", base)
		head := testrepo.Commit(t, dir, map[string]string{"README.md": "the branch's readme\n"}, nil, "branch work")
		o := runCarry(t, carry.Options{Dir: dir, Target: "main"})
		refused(t, o, "bad-move-map", dir, head, "")
		file := manifest.RegistryDir + "/" + splitID + "/manifest.json"
		testrepo.Contains(t, "the refusal", o.printed, `settle rule "nonsense" is none of`, "Next: fix "+file+" and run the command again")
		for _, unwanted := range []string{"cannot take map", "by hand", "&& legion-carry"} {
			if strings.Contains(o.printed, unwanted) {
				t.Fatalf("the refusal of the map itself says %q, as if the merge base were at fault:\n%s", unwanted, o)
			}
		}
	})
}
