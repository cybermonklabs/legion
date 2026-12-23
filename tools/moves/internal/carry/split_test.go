package carry_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/carry"
	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/splittest"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
	"github.com/sjawhar/legion/tools/moves/internal/transform"
	"github.com/sjawhar/legion/tools/moves/internal/vcs"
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
	t.Run("a branch that edits the preamble and an entry, and adds an entry", func(t *testing.T) {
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
	})

	wholeFileMerges(t)
}

const (
	// wholeGuide is the shared file before the move of the whole-file merges: a preamble and three
	// entries of three values, two of them with a comment line of their own. Its entries start at
	// lines 5, 11 and 16 of its 20.
	wholeGuide = "Guide preamble.\nRead each entry.\nThen read it again.\n\n" +
		"# Alpha's reason.\nentry alpha\n  value 1\n  value 1b\n  value 1c\n\n" +
		"entry beta\n  value 2\n  value 2b\n  value 2c\n\n" +
		"# Gamma's reason.\nentry gamma\n  value 3\n  value 3b\n  value 3c\n"
	// pyReport is a Python module with import lines above and between its two functions, which
	// start at lines 3 and 11 of its 12.
	pyReport = "import os\n\ndef alpha():\n    a = os.sep\n    b = a * 2\n    c = b * 2\n    return c\n\nimport json\n\ndef beta():\n    return json.dumps(1)\n"
	// goGuide is a Go file of two functions, which start at lines 5 and 12 of its 15.
	goGuide = "package guide\n\nimport \"fmt\"\n\n// Alpha prints alpha.\nfunc Alpha() {\n\tfmt.Println(\"alpha 1\")\n\tfmt.Println(\"alpha 2\")\n\tfmt.Println(\"alpha 3\")\n}\n\n" +
		"// Beta prints beta.\nfunc Beta() {\n\tfmt.Println(\"beta\")\n}\n"
)

func joinedGuideMap() manifest.Manifest {
	return splittest.JoinedMap(splitID, splitShared, splitDir, "^entry ")
}

func edited(t *testing.T, s string, pairs ...string) string {
	t.Helper()
	for i := 0; i+1 < len(pairs); i += 2 {
		if !strings.Contains(s, pairs[i]) {
			t.Fatalf("%q holds no %q", s, pairs[i])
		}
		s = strings.Replace(s, pairs[i], pairs[i+1], 1)
	}
	return s
}

// wholeMap is one map of a whole-file merge's history: B holds base at m's shared file, main
// edits the split files after the move as the split of main, the whole file those edits give, and
// H changes the shared file to branch.
type wholeMap struct {
	m                  manifest.Manifest
	base, main, branch string
}

func newWholeSplit(t *testing.T, m manifest.Manifest, base, mainWhole, branchWhole string) split {
	t.Helper()
	return newWholeSplits(t, wholeMap{m: m, base: base, main: mainWhole, branch: branchWhole})
}

func newWholeSplits(t *testing.T, whole ...wholeMap) split {
	t.Helper()
	files := map[string]string{"README.md": "readme\n"}
	branch := map[string]string{}
	var splits []mainSplit
	for _, w := range whole {
		files[w.m.Sources[0]] = w.base
		branch[w.m.Sources[0]] = w.branch
		splits = append(splits, mainSplit{m: w.m, main: w.main})
	}
	return newSplitHistory(t, files, branch, splits, nil)
}

// mainSplit is a map whose split files main edits after the move, as the split of main, the whole
// file those edits give.
type mainSplit struct {
	m    manifest.Manifest
	main string
}

// newSplitHistory builds the history of splits in a git repository, with main at U and the branch
// checked out at H: B holds files; main is the move of each map of splits, then the move of each
// map of later, then main's edits of each map's split files; H writes branch over B.
func newSplitHistory(t *testing.T, files, branch map[string]string, splits []mainSplit, later []manifest.Manifest) split {
	t.Helper()
	dir := testrepo.Init(t, files)
	r := openRepo(t, dir)
	s := split{dir: dir, base: testrepo.Git(t, dir, "rev-parse", "HEAD")}
	moved := s.base
	for _, sp := range splits {
		moved = splittest.MoveCommit(t, r, moved, sp.m)
	}
	for _, l := range later {
		moved = testrepo.MoveCommit(t, r, moved, l)
	}
	tree := moved
	for _, sp := range splits {
		tree = splitTreeOf(t, r, tree, sp.m, sp.main)
	}
	upstream, err := r.CommitTree(context.Background(), nil, tree, []string{moved}, "main edits the split files\n")
	if err != nil {
		t.Fatal(err)
	}
	s.upstream = upstream
	testrepo.Git(t, dir, "checkout", "-q", "--detach")
	testrepo.Git(t, dir, "update-ref", "refs/heads/main", s.upstream)
	testrepo.Git(t, dir, "checkout", "-q", "-b", "branch", s.base)
	s.head = testrepo.Commit(t, dir, branch, nil, "branch work")
	return s
}

func onMain(t *testing.T, s *split, files map[string]string, remove, executable []string) {
	t.Helper()
	testrepo.Git(t, s.dir, "checkout", "-q", "main")
	for _, p := range executable {
		if err := os.Chmod(filepath.Join(s.dir, filepath.FromSlash(p)), 0o755); err != nil {
			t.Fatal(err)
		}
		testrepo.Git(t, s.dir, "update-index", "--chmod=+x", "--", p)
	}
	s.upstream = testrepo.Commit(t, s.dir, files, remove, "main changes the split's layout")
	testrepo.Git(t, s.dir, "checkout", "-q", "branch")
}

func splitTreeOf(t *testing.T, r *gitx.Repo, rev string, m manifest.Manifest, whole string) string {
	t.Helper()
	ctx := context.Background()
	loaded, err := manifest.Read(ctx, r, rev, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := r.LsTree(ctx, rev)
	if err != nil {
		t.Fatal(err)
	}
	blob, err := r.HashBlob(ctx, []byte(whole))
	if err != nil {
		t.Fatal(err)
	}
	_, files, err := transform.MapEntries(ctx, r, entries, m)
	if err != nil {
		t.Fatal(err)
	}
	edits := []gitx.Edit{{Path: m.Sources[0], Mode: "100644", OID: blob}}
	for _, e := range files {
		edits = append(edits, gitx.Edit{Path: e.Path, Delete: true})
	}
	tree, err := r.EditTree(ctx, rev, edits)
	if err != nil {
		t.Fatal(err)
	}
	// This helper computes the split of whole, not the optional patch or formatter phases.
	loaded.Patches, loaded.BazelFormat = nil, false
	split, err := transform.Apply(ctx, r, tree, loaded.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	return split
}

func mapFiles(t *testing.T, r *gitx.Repo, rev string, m manifest.Manifest) map[string]string {
	t.Helper()
	ctx := context.Background()
	entries, err := r.LsTree(ctx, rev)
	if err != nil {
		t.Fatal(err)
	}
	skeleton, files, err := transform.MapEntries(ctx, r, entries, m)
	if err != nil {
		t.Fatal(err)
	}
	if skeleton >= 0 {
		files = append(files, entries[skeleton])
	}
	held := map[string]string{}
	for _, e := range files {
		content, _ := splitShow(r, rev, e.Path)
		held[e.Path] = content
	}
	return held
}

// checkSplitOf holds the files of m at rev to the split of whole, the file the merge before the
// move gives.
func checkSplitOf(t *testing.T, s split, rev string, m manifest.Manifest, whole string) {
	t.Helper()
	r := openRepo(t, s.dir)
	if got, want := mapFiles(t, r, rev, m), mapFiles(t, r, splitTreeOf(t, r, s.upstream, m, whole), m); !maps.Equal(got, want) {
		t.Fatalf("the files of map %s at %s are\n%q\nwant the split of\n%s\nwhich is\n%q", m.ID, rev, got, whole, want)
	}
}

// checkWholeConflict holds a carry over s to the conflict of each map's whole files, decided at
// base lines run: exit 2 with only the shared files in conflict, each staged as the three whole
// files (stage 2 the branch's, stage 3 main's), and no file under the map's destinations.
func checkWholeConflict(t *testing.T, s split, o outcome, run string, whole ...wholeMap) {
	t.Helper()
	var shared []string
	for _, w := range whole {
		shared = append(shared, w.m.Sources[0])
	}
	slices.Sort(shared)
	if unmerged := testrepo.Git(t, s.dir, "diff", "--name-only", "--diff-filter=U"); o.err != nil || o.code != 2 || unmerged != strings.Join(shared, "\n") {
		t.Fatalf("want exit 2 with %v alone in conflict, and the unmerged paths are %q:\n%s", shared, unmerged, o)
	}
	r := openRepo(t, s.dir)
	for _, w := range whole {
		p, dest := w.m.Sources[0], w.m.Destinations[0]
		testrepo.Contains(t, "the carry's report", o.stdout, "legion-carry: MERGED WHOLE [conflict]: map "+w.m.ID+": "+p+": base lines "+run+"\n")
		mainBlob, err := r.HashBlob(context.Background(), []byte(w.main))
		if err != nil {
			t.Fatal(err)
		}
		want := strings.Join([]string{
			"100644 " + testrepo.Git(t, s.dir, "rev-parse", s.base+":"+p) + " 1\t" + p,
			"100644 " + testrepo.Git(t, s.dir, "rev-parse", s.head+":"+p) + " 2\t" + p,
			"100644 " + mainBlob + " 3\t" + p,
		}, "\n")
		if got := testrepo.Git(t, s.dir, "ls-files", "-s", "--", p, dest); got != want {
			t.Fatalf("the index holds\n%s\nwant\n%s", got, want)
		}
		if content := testrepo.Read(t, s.dir, p); !strings.Contains(content, "<<<<<<< ") || !strings.Contains(content, ">>>>>>> ") {
			t.Fatalf("%s holds no conflict markers:\n%s", p, content)
		}
		if _, err := os.Stat(filepath.Join(s.dir, filepath.FromSlash(dest))); !os.IsNotExist(err) {
			t.Fatalf("the work tree still holds %s: %v", dest, err)
		}
	}
}

func runCarryCommand(t *testing.T, bin, dir string, args ...string) outcome {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	var exit *exec.ExitError
	if err := cmd.Run(); err != nil && !errors.As(err, &exit) {
		t.Fatalf("%s %s: %v", bin, strings.Join(args, " "), err)
	}
	return outcome{stdout: stdout.String(), printed: stderr.String(), code: cmd.ProcessState.ExitCode()}
}

func finishCommand(t *testing.T, o outcome) string {
	t.Helper()
	i := strings.LastIndex(o.stdout, "\nNext: ")
	if i < 0 {
		t.Fatalf("the report has no Next line:\n%s", o)
	}
	next, _, _ := strings.Cut(o.stdout[i+1:], "\n")
	_, after, ok := strings.Cut(next, ", then `")
	command, _, closed := strings.Cut(after, "`")
	if !ok || !closed {
		t.Fatalf("the last Next line gives no command to run once the conflicts are resolved: %s", next)
	}
	return command
}

func runShell(t *testing.T, dir, bin, command string) {
	t.Helper()
	cmd := exec.Command("sh", "-c", command)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "PATH="+filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", command, err, out)
	}
}

// wholeFileMerges are the subtests of TestTransformedBaseCarrySplit whose target, already split,
// moves an entry boundary where the branch changes lines, or changes the split's layout: where
// the map names a joiner, U joins and splits back to itself, and the boundaries U and T(H) give
// differ between two adjacent anchors where both change lines, the carry merges the three whole
// files and splits a clean result, and the tree is the split of the merge before the move.
// Everywhere else it merges the entries one by one, as before, and says why.
func wholeFileMerges(t *testing.T) {
	bin := testrepo.LegionCarry(t, "../../cmd/legion-carry")
	boundaryMain := edited(t, wholeGuide, "  value 1\n", "  value 1\nentry alpha-two\n")
	boundaryBranch := edited(t, wholeGuide, "  value 1c\n", "  value 1c by the branch\n")
	editedMain := edited(t, boundaryMain, "  value 2b\n", "  value 2b on main\n") + "\nentry delta\n  value 4\n"
	pyMain := edited(t, pyReport, "    a = os.sep\n", "    a = os.sep\n    return alpha_tail(a)\n\n\ndef alpha_tail(a):\n")
	pyBranch := []string{"    c = b * 2\n", "    c = b * 3\n", "import json\n", "import json\nimport sys\n"}
	goMain := edited(t, goGuide, "\tfmt.Println(\"alpha 1\")\n", "\tfmt.Println(\"alpha 1\")\n\talphaTail()\n}\n\nfunc alphaTail() {\n")
	goBranch := []string{`"alpha 3"`, `"alpha 3, by the branch"`}
	goDefinition := []string{"import \"fmt\"\n", "import \"fmt\"\n\nconst greeting = \"hello\"\n", `fmt.Println("alpha 3")`, `fmt.Println(greeting)`}
	sole := "Sole preamble.\n\nentry solo\n  value 1\n  value 2\n  value 3\n"
	pyMap := splittest.PythonMap(splitID, "lib/report.py", "lib/report")
	goMap := splittest.GoMap(splitID, "guide/guide.go", "guide/funcs")

	for _, tc := range []struct {
		name               string
		m                  manifest.Manifest
		base, main, branch string
		// run is the first run of base lines that decides the merge whole, and want the file the
		// merge of the whole files gives, as the merge before the move does.
		run, want string
	}{
		{
			name: "a new boundary inside an entry the head edits",
			m:    joinedGuideMap(), base: wholeGuide, main: boundaryMain, branch: boundaryBranch,
			run: "5-10", want: edited(t, boundaryMain, "  value 1c\n", "  value 1c by the branch\n"),
		},
		{
			name: "a boundary before the first entry",
			m:    joinedGuideMap(), base: wholeGuide,
			main:   edited(t, wholeGuide, "Guide preamble.\n", "Guide preamble.\nentry intro\n"),
			branch: edited(t, wholeGuide, "Then read it again.\n", "Then read it twice.\n"),
			run:    "1-4", want: edited(t, wholeGuide, "Guide preamble.\n", "Guide preamble.\nentry intro\n", "Then read it again.\n", "Then read it twice.\n"),
		},
		{
			name: "an entry renamed by its start line",
			m:    joinedGuideMap(), base: wholeGuide,
			main:   edited(t, wholeGuide, "entry beta\n", "entry beta-renamed\n"),
			branch: edited(t, wholeGuide, "  value 2c\n", "  value 2c by the branch\n"),
			run:    "5-15", want: edited(t, wholeGuide, "entry beta\n", "entry beta-renamed\n", "  value 2c\n", "  value 2c by the branch\n"),
		},
		{
			name: "a renamed sole entry",
			m:    joinedGuideMap(), base: sole,
			main:   edited(t, sole, "entry solo\n", "entry only\n"),
			branch: edited(t, sole, "  value 3\n", "  value 3 by the branch\n"),
			run:    "1-6", want: edited(t, sole, "entry solo\n", "entry only\n", "  value 3\n", "  value 3 by the branch\n"),
		},
		{
			name: "a renamed last entry",
			m:    joinedGuideMap(), base: wholeGuide,
			main:   edited(t, wholeGuide, "entry gamma\n", "entry gamma-renamed\n"),
			branch: edited(t, wholeGuide, "  value 3c\n", "  value 3c by the branch\n"),
			run:    "11-20", want: edited(t, wholeGuide, "entry gamma\n", "entry gamma-renamed\n", "  value 3c\n", "  value 3c by the branch\n"),
		},
		{
			name: "a target whose entries main edited after the move",
			m:    joinedGuideMap(), base: wholeGuide, main: editedMain, branch: boundaryBranch,
			run: "5-10", want: edited(t, editedMain, "  value 1c\n", "  value 1c by the branch\n"),
		},
		{
			// The skeleton keeps the module's own import lines, and puts an import of each entry in
			// its place; the branch adds an import between the entries.
			name: "a Python split whose skeleton keeps its import lines and whose splitter writes imports between entries",
			m:    pyMap, base: pyReport, main: pyMain, branch: edited(t, pyReport, pyBranch...),
			run: "3-10", want: edited(t, pyMain, pyBranch...),
		},
		{
			// The splitter refuses anything but a whole Go file, so only a merge of whole files
			// gives it something to split.
			name: "a Go split whose splitter parses only a whole file",
			m:    goMap, base: goGuide, main: goMain, branch: edited(t, goGuide, goBranch...),
			run: "5-11", want: edited(t, goMain, goBranch...),
		},
		{
			// The branch declares greeting in the skeleton and uses it in the lines main moved into
			// the new function alphaTail.
			name: "a definition the head adds outside the moved lines and uses inside them",
			m:    goMap, base: goGuide, main: goMain, branch: edited(t, goGuide, goDefinition...),
			run: "5-11", want: edited(t, goMain, goDefinition...),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newWholeSplit(t, tc.m, tc.base, tc.main, tc.branch)
			o := runCarry(t, carry.Options{Dir: s.dir, Target: "main"})
			if o.err != nil || o.code != 0 {
				t.Fatalf("the carry did not merge clean:\n%s", o)
			}
			testrepo.Contains(t, "the carry's report", o.stdout, "legion-carry: MERGED WHOLE [clean]: map "+splitID+": "+tc.m.Sources[0]+": base lines "+tc.run+"\n")
			if strings.Contains(o.stdout, "NOT MERGED WHOLE") {
				t.Fatalf("the carry says it did not merge the map whole:\n%s", o)
			}
			checkSplitOf(t, s, "HEAD", tc.m, tc.want)
			if p1, p2 := testrepo.Git(t, s.dir, "rev-parse", "HEAD^1"), testrepo.Git(t, s.dir, "rev-parse", "HEAD^2"); p1 != s.head || p2 != s.upstream {
				t.Fatalf("the carry's merge has parents %s %s, want H %s and U %s", p1, p2, s.head, s.upstream)
			}
			if status := testrepo.Git(t, s.dir, "status", "--porcelain"); status != "" {
				t.Fatalf("the checkout is not clean after the carry: %s", status)
			}
		})
	}

	// main joins entry beta to entry alpha, so U lacks one of the base's entry starts, and the
	// branch edits beta's last value and the preamble: the merged whole file keeps both, alpha
	// holds what was beta, and entry beta leaves the tree.
	t.Run("a clean whole-file merge", func(t *testing.T) {
		t.Parallel()
		m := joinedGuideMap()
		s := newWholeSplit(t, m, wholeGuide,
			edited(t, wholeGuide, "  value 1c\n\nentry beta\n", "  value 1c\n"),
			edited(t, wholeGuide, "Read each entry.\n", "Read each entry twice.\n", "  value 2c\n", "  value 2c by the branch\n"))
		o := runCarry(t, carry.Options{Dir: s.dir, Target: "main"})
		if o.err != nil || o.code != 0 {
			t.Fatalf("the carry did not merge clean:\n%s", o)
		}
		testrepo.Contains(t, "the carry's report", o.stdout, "legion-carry: MERGED WHOLE [clean]: map "+splitID+": "+splitShared+": base lines 5-15\n")
		want := map[string]string{
			splitShared:        "Guide preamble.\nRead each entry twice.\nThen read it again.\n\n@entry docs/guide/entry-alpha\n@entry docs/guide/entry-gamma\n",
			entryPath("alpha"): "# Alpha's reason.\nentry alpha\n  value 1\n  value 1b\n  value 1c\n  value 2\n  value 2b\n  value 2c by the branch\n\n",
			entryPath("gamma"): "# Gamma's reason.\nentry gamma\n  value 3\n  value 3b\n  value 3c\n",
		}
		if got := mapFiles(t, openRepo(t, s.dir), "HEAD", m); !maps.Equal(got, want) {
			t.Fatalf("the carried files are\n%q\nwant\n%q", got, want)
		}
		if p1, p2 := testrepo.Git(t, s.dir, "rev-parse", "HEAD^1"), testrepo.Git(t, s.dir, "rev-parse", "HEAD^2"); p1 != s.head || p2 != s.upstream {
			t.Fatalf("the carry's merge has parents %s %s, want H %s and U %s", p1, p2, s.head, s.upstream)
		}
	})

	// The merge base and the branch hold the shared file with no entry, so their splits write the
	// skeleton alone, and main adds the first entry: the merge of the whole files is clean, as the
	// merge before the move is.
	t.Run("a first entry that main adds where the merge base and the branch hold none", func(t *testing.T) {
		t.Parallel()
		m := joinedGuideMap()
		base := "Preamble.\n\nbody 1\nbody 2\nbody 3\nbody 4\nbody 5\nbody 6\nbody 7\nbody 8\nbody 9\nbody 10\n"
		main := edited(t, base, "body 2\n", "body 2\nentry alpha\n")
		s := newWholeSplit(t, m, base, main, edited(t, base, "body 8\n", "body 8 by the branch\n"))
		o := runCarryCommand(t, bin, s.dir, "-C", s.dir, "main")
		if o.code != 0 {
			t.Fatalf("legion-carry did not merge clean:\n%s", o)
		}
		testrepo.Contains(t, "the carry's report", o.stdout, "legion-carry: MERGED WHOLE [clean]: map "+splitID+": "+splitShared+": base lines 1-12\n")
		checkSplitOf(t, s, "HEAD", m, edited(t, main, "body 8\n", "body 8 by the branch\n"))
		if p1, p2 := testrepo.Git(t, s.dir, "rev-parse", "HEAD^1"), testrepo.Git(t, s.dir, "rev-parse", "HEAD^2"); p1 != s.head || p2 != s.upstream {
			t.Fatalf("the carry's merge has parents %s %s, want H %s and U %s", p1, p2, s.head, s.upstream)
		}
	})

	// Each side adds an entry right after entry beta: two starts at one point with different paths,
	// so the whole files merge, and conflict as the merge before the move does.
	t.Run("two entries added at one point, one by each side", func(t *testing.T) {
		t.Parallel()
		main := edited(t, wholeGuide, "  value 2c\n\n", "  value 2c\n\nentry delta\n  value 4\n\n")
		w := wholeMap{m: joinedGuideMap(), base: wholeGuide, main: main, branch: edited(t, wholeGuide, "  value 2c\n\n", "  value 2c\n\nentry epsilon\n  value 5\n\n")}
		s := newWholeSplits(t, w)
		o := runCarry(t, carry.Options{Dir: s.dir, Target: "main"})
		checkWholeConflict(t, s, o, "11-15", w)
		testrepo.Contains(t, splitShared, testrepo.Read(t, s.dir, splitShared), "entry delta\n  value 4\n", "entry epsilon\n  value 5\n")
	})

	// In each of two maps' files main moves a boundary inside entry alpha and edits the value the
	// branch edits, so both maps' whole files conflict. The author resolves each shared file, the
	// first map's with no entry left, so its apply writes nothing, and runs the command the last
	// Next line gives, which finishes the merge and splits each resolved file into its move's
	// layout; apply run again on that layout joins it, splits it again, and changes nothing.
	t.Run("conflicted whole-file merges of two maps, finished as the last Next line says", func(t *testing.T) {
		t.Parallel()
		mainWhole := edited(t, boundaryMain, "  value 1c\n", "  value 1c on main\n", "  value 2b\n", "  value 2b on main\n")
		branchWhole := edited(t, boundaryBranch, "Read each entry.\n", "Read each entry twice.\n")
		notes := splittest.JoinedMap("20261201160000-notes", "docs/notes.md", "docs/notes", "^entry ")
		twoMaps := []wholeMap{
			{m: joinedGuideMap(), base: wholeGuide, main: mainWhole, branch: branchWhole},
			{m: notes, base: wholeGuide, main: mainWhole, branch: branchWhole},
		}
		both := edited(t, mainWhole, "Read each entry.\n", "Read each entry twice.\n")
		resolved := map[string]string{
			splitShared: edited(t, both, "entry alpha\n", "", "entry alpha-two\n", "", "entry beta\n", "", "entry gamma\n", "",
				"  value 1c on main\n", "  value 1c on main and by the branch\n"),
			notes.Sources[0]: edited(t, both, "  value 1c on main\n", "  value 1c by the branch\n"),
		}
		s := newWholeSplits(t, twoMaps...)
		o := runCarryCommand(t, bin, s.dir, "-C", s.dir, "main")
		checkWholeConflict(t, s, o, "5-10", twoMaps...)

		testrepo.Write(t, s.dir, resolved)
		for p := range resolved {
			testrepo.Git(t, s.dir, "add", "--", p)
		}
		runShell(t, s.dir, bin, finishCommand(t, o))
		for _, w := range twoMaps {
			checkSplitOf(t, s, "HEAD", w.m, resolved[w.m.Sources[0]])
		}
		merge := testrepo.Git(t, s.dir, "rev-list", "--merges", "HEAD")
		if p1, p2 := testrepo.Git(t, s.dir, "rev-parse", merge+"^1"), testrepo.Git(t, s.dir, "rev-parse", merge+"^2"); p1 != s.head || p2 != s.upstream {
			t.Fatalf("the resolved merge has parents %s %s, want H %s and U %s", p1, p2, s.head, s.upstream)
		}
		if below := testrepo.Git(t, s.dir, "rev-parse", "HEAD~2"); below != merge {
			t.Fatalf("HEAD~2 is %s, want the merge %s under one commit of each map's split", below, merge)
		}
		if status := testrepo.Git(t, s.dir, "status", "--porcelain", "--untracked-files=all"); status != "" {
			t.Fatalf("the checkout is not clean after the recovery: %s", status)
		}
		want := testrepo.Git(t, s.dir, "rev-parse", "HEAD^{tree}")
		for _, w := range twoMaps {
			if out, err := testrepo.Try(s.dir, bin, "apply", "-C", s.dir, w.m.ID); err != nil {
				t.Fatalf("legion-carry apply %s on the move's layout: %v\n%s", w.m.ID, err, out)
			}
		}
		if status := testrepo.Git(t, s.dir, "status", "--porcelain", "--untracked-files=all"); status != "" {
			t.Fatalf("apply on the move's layout changed it: %s", status)
		}

		t.Run("jj", func(t *testing.T) {
			testrepo.RequireJJ(t)
			for _, mode := range []string{"--colocate", "--no-colocate"} {
				t.Run(mode, func(t *testing.T) {
					t.Parallel()
					ws := filepath.Join(t.TempDir(), "ws")
					testrepo.JJ(t, filepath.Dir(ws), "git", "clone", mode, s.dir, ws)
					testrepo.JJ(t, ws, "new", s.head)
					o := runCarryCommand(t, bin, ws, "-C", ws)
					if o.code != 2 {
						t.Fatalf("want exit 2 with the shared files in conflict:\n%s", o)
					}
					testrepo.Write(t, ws, resolved)
					runShell(t, ws, bin, finishCommand(t, o))
					if parents := testrepo.JJ(t, ws, "log", "--no-graph", "-r", "@---", "-T", `parents.map(|c| c.commit_id()).join(" ")`); parents != s.head+" "+s.upstream {
						t.Fatalf("@---, under one commit of each map's split, has parents %s, want the merge's %s %s", parents, s.head, s.upstream)
					}
					last := testrepo.JJ(t, ws, "log", "--no-graph", "-r", "@-", "-T", "commit_id")
					got, err := openRepo(t, ws).Tree(context.Background(), last)
					if err != nil {
						t.Fatal(err)
					}
					if got != want {
						t.Fatalf("the jj recovery gave tree %s, the git recovery %s", got, want)
					}
					noLeftovers(t, ws)
				})
			}
		})
	})

	t.Run("a refused apply retries the repaired whole-file resolution", func(t *testing.T) {
		m := joinedGuideMap()
		mainWhole := edited(t, boundaryMain, "  value 1c\n", "  value 1c on main\n", "  value 2b\n", "  value 2b on main\n")
		w := wholeMap{m: m, base: wholeGuide, main: mainWhole,
			branch: edited(t, boundaryBranch, "Read each entry.\n", "Read each entry twice.\n")}
		s := newWholeSplits(t, w)
		o := runCarryCommand(t, bin, s.dir, "-C", s.dir, "main")
		checkWholeConflict(t, s, o, "5-10", w)

		repaired := edited(t, mainWhole, "Read each entry.\n", "Read each entry twice.\n", "  value 1c on main\n", "  value 1c by the branch\n")
		testrepo.Write(t, s.dir, map[string]string{splitShared: repaired + "\nentry alpha\n  duplicate\n"})
		testrepo.Git(t, s.dir, "add", "--", splitShared)
		t.Setenv("PATH", filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"))
		refused := runCarryCommand(t, "sh", s.dir, "-c", finishCommand(t, o))
		if refused.code != 1 || !strings.Contains(refused.printed, "REFUSED [splitter-failed]") {
			t.Fatalf("the recovery must stop at apply's splitter refusal:\n%s", refused)
		}
		_, next, ok := strings.Cut(refused.printed, "\nNext: ")
		next, _, _ = strings.Cut(next, "\n")
		want := "run `legion-carry -C " + vcs.ShellQuoted(s.dir) + " apply " + vcs.ShellQuoted(m.ID) + "` again"
		if !ok || !strings.Contains(next, want) || strings.Contains(next, "run legion-carry") {
			t.Fatalf("apply's Next must retry the same apply command, want %s:\n%s", want, next)
		}
		_, after, ok := strings.Cut(next, "run `")
		retry, _, closed := strings.Cut(after, "`")
		if !ok || !closed {
			t.Fatalf("apply's Next gives no retry command: %s", next)
		}

		testrepo.Commit(t, s.dir, map[string]string{splitShared: repaired}, nil, "repair the duplicate entry")
		runShell(t, s.dir, bin, retry)
		testrepo.Git(t, s.dir, "commit", "-q", "-m", "split the repaired resolution")
		checkSplitOf(t, s, "HEAD", m, repaired)
	})

	// In each case below the map keeps the merge of its entries one by one, as before, and the
	// carry says why: main moved a boundary inside entry alpha, so that merge conflicts there.
	for _, tc := range []struct {
		name string
		m    manifest.Manifest
		// layout is main's change to the split after its boundary move, on main's tree.
		layout func(t *testing.T, s *split)
		says   string
		check  func(t *testing.T, s split)
	}{
		{
			name: "a target that does not join",
			m:    joinedGuideMap(),
			layout: func(t *testing.T, s *split) {
				onMain(t, s, map[string]string{splitDir + "/notes": "main's notes, which no skeleton line names\n"}, nil, nil)
			},
			says: "the target does not join: it failed: exit status 1; it wrote: join: entry docs/guide/notes: no skeleton line names it",
		},
		{
			name:   "a map with no joiner",
			m:      splittest.Map(splitID, splitShared, splitDir, "^entry "),
			layout: func(*testing.T, *split) {},
			says:   "the map names no joiner",
		},
		{
			name: "a target where main renamed an entry file and a boundary changes elsewhere",
			m:    joinedGuideMap(),
			layout: func(t *testing.T, s *split) {
				// git show's output, as testrepo.Show gives it, has lost its final newline.
				skeleton := edited(t, testrepo.Show(t, s.dir, "main", splitShared)+"\n", "@entry "+entryPath("gamma")+"\n", "@entry "+splitDir+"/gamma-file\n")
				gamma := testrepo.Show(t, s.dir, "main", entryPath("gamma")) + "\n"
				onMain(t, s, map[string]string{splitDir + "/gamma-file": gamma, splitShared: skeleton}, []string{entryPath("gamma")}, nil)
			},
			says: "splitting the target's joined docs/guide.md does not give the target back: " +
				"docs/guide.md: the target holds other bytes there than the split writes; " +
				"docs/guide/entry-gamma: the split writes it, and the target does not hold it; docs/guide/gamma-file: the target holds it, and the split does not write it",
			check: func(t *testing.T, s split) {
				if got := testrepo.Git(t, s.dir, "ls-files", "--", splitDir+"/gamma-file", entryPath("gamma")); got != splitDir+"/gamma-file" {
					t.Fatalf("the index holds %q, want main's renamed %s/gamma-file alone", got, splitDir)
				}
			},
		},
		{
			name: "a target where main made an entry executable and a boundary changes elsewhere",
			m:    joinedGuideMap(),
			layout: func(t *testing.T, s *split) {
				onMain(t, s, nil, nil, []string{entryPath("gamma")})
			},
			says: "splitting the target's joined docs/guide.md does not give the target back: " +
				"docs/guide/entry-gamma: the target holds it with mode 100755, and the split writes mode 100644",
			check: func(t *testing.T, s split) {
				if got := testrepo.Git(t, s.dir, "ls-files", "-s", "--", entryPath("gamma")); !strings.HasPrefix(got, "100755 ") {
					t.Fatalf("the index holds %q, want main's executable %s", got, entryPath("gamma"))
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newWholeSplit(t, tc.m, wholeGuide, boundaryMain, boundaryBranch)
			tc.layout(t, &s)
			o := runCarry(t, carry.Options{Dir: s.dir, Target: "main"})
			if o.err != nil || o.code != 2 || !slices.Contains(o.result.Conflicted, entryPath("alpha")) {
				t.Fatalf("want exit 2 with %s in conflict, as the merge entry by entry leaves it:\n%s\nConflicted: %v", entryPath("alpha"), o, o.result.Conflicted)
			}
			// The line goes on with what the joiner wrote on standard error, where it failed: go
			// run adds its own "exit status 1".
			testrepo.Contains(t, "the carry's report", o.stdout, "legion-carry: NOT MERGED WHOLE: map "+splitID+": "+tc.says)
			if strings.Contains(o.stdout, "legion-carry: MERGED WHOLE") {
				t.Fatalf("the carry merged the map whole:\n%s", o)
			}
			if tc.check != nil {
				tc.check(t, s)
			}
		})
	}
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
// that writes a path outside the map's writes, one whose output is not the protocol's, and a split
// that the map's joiner does not join back into the shared file, listing every offending line of
// each in one refusal.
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

	// shipping is a history whose merge base holds guide at the shared file, whose move ships its
	// map as ship changes it, and whose branch does not touch the shared file.
	shipping := func(t *testing.T, guide string, ship func(*manifest.Manifest)) (dir, head string) {
		t.Helper()
		dir = testrepo.Init(t, map[string]string{splitShared: guide, "README.md": "readme\n"})
		base := testrepo.Git(t, dir, "rev-parse", "HEAD")
		shipped := splitGuideMap()
		ship(&shipped)
		upstream := malformedMove(t, dir, base, splitGuideMap(), shipped)
		testrepo.Git(t, dir, "checkout", "-q", "--detach")
		testrepo.Git(t, dir, "update-ref", "refs/heads/main", upstream)
		testrepo.Git(t, dir, "checkout", "-q", "-b", "branch", base)
		return dir, testrepo.Commit(t, dir, map[string]string{"README.md": "the branch's readme\n"}, nil, "branch work")
	}
	splitter := func(argv ...string) func(*manifest.Manifest) {
		return func(m *manifest.Manifest) { m.Splitter = argv }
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
			dir, head := shipping(t, splitGuide, splitter("sh", "-c", tc.script))
			o := runCarry(t, carry.Options{Dir: dir, Target: "main"})
			refused(t, o, "malformed-split", dir, head, "")
			for _, want := range tc.says {
				if !strings.Contains(o.printed, want) {
					t.Fatalf("the refusal does not say %q:\n%s", want, o)
				}
			}
		})
	}

	// A map that names a joiner holds each split to its join, before anything is written: a joiner
	// that gives other bytes back, exits non-zero, or writes output that is not the protocol's
	// fails the split it does not join back, a split of a file with no entry included.
	for _, tc := range []struct {
		name, guide, script string
		says                []string
	}{
		{
			name:   "a joiner that does not give the split back",
			guide:  splitGuide,
			script: `cat > /dev/null; printf '%s\0' 'not the guide' docs/guide/entry-alpha 1 docs/guide/entry-beta 1 docs/guide/entry-gamma 1`,
			says:   []string{"does not join the split of " + splitShared, "back into that file: it gave back 13 bytes", "which differ from line 1 on"},
		},
		{
			name:   "a joiner that exits non-zero",
			guide:  splitGuide,
			script: `cat > /dev/null; echo 'no join here' >&2; exit 3`,
			says:   []string{"does not join the split of " + splitShared, "it failed: exit status 3", "no join here"},
		},
		{
			name:   "a joiner that exits non-zero on a file with no entry",
			guide:  "# The guide.\nNo entry yet.\n",
			script: `cat > /dev/null; echo 'no join here' >&2; exit 3`,
			says:   []string{"does not join the split of " + splitShared, "it failed: exit status 3", "no join here"},
		},
		{
			name:   "a joiner whose output is not the protocol's",
			guide:  splitGuide,
			script: `cat > /dev/null; printf '%s\0' 'the guide' docs/guide/entry-beta x`,
			says: []string{"not the joiner protocol's", `start 1 (docs/guide/entry-beta): "x" is no decimal line number`,
				`the starts name the entries ["docs/guide/entry-beta"], and the joiner was given ["docs/guide/entry-alpha", "docs/guide/entry-beta", "docs/guide/entry-gamma"]`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, head := shipping(t, tc.guide, func(m *manifest.Manifest) { m.Joiner = []string{"sh", "-c", tc.script} })
			o := runCarry(t, carry.Options{Dir: dir, Target: "main"})
			refused(t, o, "malformed-split", dir, head, "")
			testrepo.Contains(t, "the refusal", o.printed, tc.says...)
		})
	}

	t.Run("an empty joiner", func(t *testing.T) {
		dir, head := shipping(t, splitGuide, func(m *manifest.Manifest) { m.Joiner = []string{""} })
		o := runCarry(t, carry.Options{Dir: dir, Target: "main"})
		refused(t, o, "bad-move-map", dir, head, "")
		testrepo.Contains(t, "the refusal", o.printed, "joiner is empty")
	})

	// A splitter that cannot start said nothing about the shared file: the carry fails before
	// writing, naming the command, rather than blaming a copy of the file.
	t.Run("a splitter that cannot start", func(t *testing.T) {
		dir, head := shipping(t, splitGuide, splitter("legion-carry-test-no-such-splitter"))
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

// newWholePatchSplit adds a full-index patch to the joined split of w, and records the
// original native head patch conflict before any final merge can replace it.
func newWholePatchSplit(t *testing.T, w wholeMap, patched string) (split, manifest.Manifest, gitx.MergeResult) {
	t.Helper()
	ctx := context.Background()
	m := w.m
	s := newWholeSplit(t, m, w.base, w.main, w.branch)
	r := openRepo(t, s.dir)
	kind := splitTreeOf(t, r, s.upstream, m, w.base)
	postimage := splitTreeOf(t, r, s.upstream, m, patched)
	branchKind := splitTreeOf(t, r, s.upstream, m, w.branch)
	diff, err := r.Run(ctx, nil, "diff", "--full-index", "--no-ext-diff", kind, postimage)
	if err != nil {
		t.Fatal(err)
	}
	native, err := r.ApplyPatch(ctx, branchKind, diff)
	if err != nil || native.Clean || !slices.Equal(native.Conflicted, []string{entryPath("alpha")}) {
		t.Fatalf("fixture must produce a native patch conflict at entry alpha: %+v, %v", native, err)
	}
	return s, onMainPatched(t, &s, m, s.base, string(diff)), native
}

// onMainPatched commits m to main with diff as its one patch on patchesBase, and returns the
// map it commits.
func onMainPatched(t *testing.T, s *split, m manifest.Manifest, patchesBase, diff string) manifest.Manifest {
	t.Helper()
	m.Patches, m.PatchesBase = []string{"change.diff"}, patchesBase
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	registry := manifest.RegistryDir + "/" + m.ID + "/"
	onMain(t, s, map[string]string{registry + "manifest.json": string(data), registry + "change.diff": diff}, nil, nil)
	return m
}

// The whole-file recovery must split the author's resolved content without applying a patch
// again at an entry path the target's new boundary no longer puts that hunk in. Where the map
// also sets bazel_format, the Next line leaves the split uncommitted for the standard formatter
// steps it names, and commits it only by a separate command.
func TestCarrySplitWholePatchRecovery(t *testing.T) {
	testrepo.Isolate(t)
	bin := testrepo.LegionCarry(t, "../../cmd/legion-carry")
	t.Run("original entry merge attributes", func(t *testing.T) {
		base := edited(t, wholeGuide, "  value 1b\n", "  value 1b\n"+
			strings.Repeat("  spacer\n", 6)+"  clean base\n"+
			strings.Repeat("  spacer\n", 6)+"  branch base\n"+strings.Repeat("  spacer\n", 6))
		patched := edited(t, base, "  value 1c\n", "  value 1c from patch\n", "  clean base\n", "  clean patch\n")
		head := edited(t, base, "  value 1c\n", "  value 1c from branch\n", "  branch base\n", "  branch independent\n",
			"  value 3b\n", "  value 3b from branch\n")
		target := edited(t, patched, "  value 1\n", "  value 1\nentry alpha-two\n", "  value 2b\n", "  value 2b on target\n",
			"  value 1c from patch\n", "  value 1c from target\n", "  value 3b\n", "  value 3b from target\n")
		s, m, native := newWholePatchSplit(t, wholeMap{m: joinedGuideMap(), base: base, main: target, branch: head}, patched)
		testrepo.Write(t, s.dir, map[string]string{
			".git/info/attributes": splitShared + " -merge\n" + entryPath("alpha") + " merge=text\n",
		})
		o := runCarryCommand(t, bin, s.dir, "-C", s.dir, "--no-commit", "main")
		if o.code != 2 {
			t.Fatalf("whole patched file must conflict before recovery:\n%s", o)
		}
		testrepo.Contains(t, "whole-file report", o.stdout, "legion-carry: MERGED WHOLE [conflict]: map "+m.ID+": "+splitShared+":")
		if strings.Contains(o.stdout, "legion-carry: NOT MERGED WHOLE:") {
			t.Fatalf("attribute case fell back to an entry merge:\n%s", o)
		}
		const companion = ".legion-carry-patch-0"
		if got := gitConflicted(t, s.dir); !slices.Equal(got, []string{companion, splitShared}) {
			t.Fatalf("conflicted paths = %q, want companion and whole file:\n%s", got, o)
		}
		stages := testrepo.Git(t, s.dir, "ls-files", "-u", "--", companion)
		if strings.Count(stages, "\n")+1 != len(native.Stages) {
			t.Fatalf("companion stages do not match the native conflict:\n%s", stages)
		}
		for _, stage := range native.Stages {
			testrepo.Contains(t, "original native patch stage", stages,
				stage.Mode+" "+stage.OID+" "+strconv.Itoa(stage.Number)+"\t"+companion)
		}
		content := testrepo.Read(t, s.dir, companion)
		checkWholePatchMarkers(t, companion, content, "  value 1c from patch\n", "  value 1c from branch\n")
		testrepo.Contains(t, "native patch clean hunks", content, "  clean patch\n", "  branch independent\n")
		testrepo.Contains(t, "companion association", o.stdout,
			"\""+companion+"\" holds map "+m.ID+"'s at \""+splitShared+"\"")
		if got := testrepo.Git(t, s.dir, "ls-files", "--", splitDir); got != "" {
			t.Fatalf("whole-file conflict left split entries tracked:\n%s", got)
		}
		if out, err := testrepo.Try(s.dir, "git", "commit", "-m", "must refuse unresolved whole patch"); err == nil {
			t.Fatalf("git committed unresolved stages:\n%s", out)
		}
		resolved := edited(t, target, "  value 1c from target\n", "  value 1c resolved from branch and patch\n",
			"  branch base\n", "  branch independent\n", "  value 3b from target\n", "  value 3b from target and branch\n")
		testrepo.Write(t, s.dir, map[string]string{splitShared: resolved})
		testrepo.Git(t, s.dir, "add", "--", splitShared)
		removed, quoted := false, false
		next := strings.LastIndex(o.stdout, "\nNext: ")
		if next < 0 {
			t.Fatalf("carry gives no recovery command:\n%s", o)
		}
		for command := range strings.SplitSeq(o.stdout[next:], "`") {
			if quoted && strings.Contains(command, " rm -q -- ") && strings.Contains(command, companion) {
				runShell(t, s.dir, bin, command)
				removed = true
			}
			quoted = !quoted
		}
		if !removed {
			t.Fatalf("Next gives no companion removal command:\n%s", o)
		}
		finish := finishCommand(t, o)
		testrepo.Contains(t, "kind-only recovery", finish, " apply --kind-only "+m.ID)
		runShell(t, s.dir, bin, finish)
		checkSplitOf(t, s, "HEAD", m, resolved)
		if got := testrepo.Git(t, s.dir, "status", "--porcelain", "--untracked-files=all"); got != "" {
			t.Fatalf("recovery left changes or conflicts: %s", got)
		}
		if got := testrepo.Read(t, s.dir, "README.md"); got != "readme\n" {
			t.Fatalf("recovery changed unrelated README.md: %q", got)
		}
		if _, err := os.Lstat(filepath.Join(s.dir, companion)); !os.IsNotExist(err) {
			t.Fatalf("recovery left a companion: %v", err)
		}
	})
	patched := edited(t, wholeGuide, "  value 1c\n", "  value 1c from patch\n")
	target := edited(t, patched, "  value 1\n", "  value 1\nentry alpha-two\n", "  value 2b\n", "  value 2b on target\n")
	head := edited(t, wholeGuide, "  value 1c\n", "  value 1c from branch\n")
	resolved := edited(t, target, "  value 1c from patch\n", "  value 1c resolved from branch and patch\n")
	recoverInEachCheckout := func(t *testing.T, bazelFormat bool) {
		guide := joinedGuideMap()
		guide.BazelFormat = bazelFormat
		fixture, m, _ := newWholePatchSplit(t, wholeMap{m: guide, base: wholeGuide, main: target, branch: head}, patched)
		for _, mode := range []string{"git", "--colocate", "--no-colocate"} {
			t.Run(mode, func(t *testing.T) {
				if mode != "git" {
					testrepo.RequireJJ(t)
				}
				s := fixture
				remoteBefore := testrepo.Git(t, s.dir, "show-ref")
				dir, onto := t.TempDir(), "origin/main"
				if mode == "git" {
					testrepo.Git(t, dir, "clone", "-q", "--no-local", s.dir, ".")
					testrepo.Git(t, dir, "checkout", "-q", s.head)
				} else {
					dir = filepath.Join(dir, "ws")
					testrepo.JJ(t, filepath.Dir(dir), "git", "clone", mode, s.dir, dir)
					testrepo.JJ(t, dir, "new", s.head)
					onto = "main@origin"
				}
				o := runCarryCommand(t, bin, dir, "-C", dir, "--no-commit", onto)
				if o.code != 2 {
					t.Fatalf("whole patched file must conflict before recovery:\n%s", o)
				}
				if got := testrepo.Git(t, s.dir, "show-ref"); got != remoteBefore {
					t.Fatalf("carry changed fixture refs:\nbefore %s\nafter %s", remoteBefore, got)
				}
				s.dir = dir
				testrepo.Write(t, dir, map[string]string{splitShared: resolved})
				if mode == "git" {
					testrepo.Git(t, dir, "add", "--", splitShared)
				}
				if bazelFormat {
					recoverFormattingPending(t, s, o, m, mode == "git", bin, resolved)
				} else {
					runShell(t, dir, bin, finishCommand(t, o))
				}
				rev := "HEAD"
				if mode != "git" {
					rev = testrepo.JJ(t, dir, "log", "--no-graph", "-r", "@-", "-T", "commit_id")
					if got := testrepo.JJ(t, dir, "log", "--no-graph", "-r", "@-", "-T", "conflict"); got != "false" {
						t.Fatalf("recovered jj result still conflicts: %s", got)
					}
					noLeftovers(t, dir)
				} else if got := testrepo.Git(t, dir, "status", "--porcelain", "--untracked-files=all"); got != "" {
					t.Fatalf("recovery left changes or conflicts: %s", got)
				}
				checkSplitOf(t, s, rev, m, resolved)
				if got := testrepo.Read(t, dir, "README.md"); got != "readme\n" {
					t.Fatalf("recovery changed unrelated README.md: %q", got)
				}
				if _, err := os.Lstat(filepath.Join(dir, ".legion-carry-patch-0")); !os.IsNotExist(err) {
					t.Fatalf("recovery left a companion: %v", err)
				}
			})
		}
	}
	recoverInEachCheckout(t, false)
	t.Run("formatting pending", func(t *testing.T) { recoverInEachCheckout(t, true) })
}

// recoverFormattingPending runs, in s.dir, the commands that the Next line of o gives one by one
// for a whole-file conflict of the patched map m with bazel_format: the merge-finish, then the
// kind-only split, which must leave its result uncommitted on that merge for the standard steps
// the line names before the last command, the split's commit.
func recoverFormattingPending(t *testing.T, s split, o outcome, m manifest.Manifest, git bool, bin, resolved string) {
	t.Helper()
	testrepo.Contains(t, "the carry's report", o.stdout, "legion-carry: FORMATTING PENDING: map "+m.ID+":")
	finish := finishCommand(t, o)
	next, _, _ := strings.Cut(o.stdout[strings.LastIndex(o.stdout, "\nNext: ")+1:], "\n")
	_, after, _ := strings.Cut(next, "`"+finish+"`")
	// What follows the merge-finish alternates prose and quoted commands.
	steps := strings.SplitN(after, "`", 5)
	if len(steps) != 5 || !strings.Contains(steps[1], " apply --kind-only "+m.ID) {
		t.Fatalf("Next gives no kind-only split of map %s and separate commit after the merge-finish command %q: %s", m.ID, finish, next)
	}
	splitCommand, between, commit := steps[1], steps[2], steps[3]
	testrepo.Contains(t, "the steps Next gives between the split and its commit", between,
		"buildozer", "Gazelle", "buildifier", "dependency/build", "Formatting left pending by a patch conflict")
	tip := func() string {
		if git {
			return testrepo.Git(t, s.dir, "rev-parse", "HEAD")
		}
		return testrepo.JJ(t, s.dir, "log", "--no-graph", "-r", "@-", "-T", "commit_id")
	}
	parents := func(rev string) string {
		if git {
			return testrepo.Git(t, s.dir, "log", "-1", "--format=%P", rev)
		}
		return testrepo.JJ(t, s.dir, "log", "--no-graph", "-r", rev, "-T", `parents.map(|c| c.commit_id()).join(" ")`)
	}

	runShell(t, s.dir, bin, finish)
	merge := tip()
	if got := parents(merge); got != s.head+" "+s.upstream {
		t.Fatalf("the merge-finish command left a commit with parents %s, want only the merge of H %s and U %s", got, s.head, s.upstream)
	}
	runShell(t, s.dir, bin, splitCommand)
	if got := tip(); got != merge {
		t.Fatalf("the split command moved the branch from the merge %s to %s before the standard steps", merge, got)
	}
	var staged string
	if git {
		staged = testrepo.Git(t, s.dir, "write-tree")
	} else {
		if got := testrepo.JJ(t, s.dir, "log", "--no-graph", "-r", "@", "-T", "description"); got != "" {
			t.Fatalf("the split command described @ before the standard steps: %q", got)
		}
		staged = testrepo.JJ(t, s.dir, "log", "--no-graph", "-r", "@", "-T", "commit_id")
	}
	checkSplitOf(t, s, staged, m, resolved)
	runShell(t, s.dir, bin, commit)
	if got := parents(tip()); got != merge {
		t.Fatalf("the split's commit has parents %s, want the merge %s", got, merge)
	}
}

// Native patch choices must survive replacing the entry merge with a whole-file merge.
// An unresolved whole-file result also retains the original entry conflict at a companion.
func TestCarrySplitWholePatchConflict(t *testing.T) {
	testrepo.Isolate(t)
	bin := testrepo.LegionCarry(t, "../../cmd/legion-carry")
	base := edited(t, wholeGuide, "  value 1b\n", "  value 1b\n"+
		strings.Repeat("  spacer\n", 6)+"  clean base\n"+
		strings.Repeat("  spacer\n", 6)+"  branch base\n"+strings.Repeat("  spacer\n", 6))
	patched := edited(t, base, "  value 1c\n", "  value 1c from patch\n", "  clean base\n", "  clean patch\n")
	branch := edited(t, base, "  value 1c\n", "  value 1c from branch\n", "  branch base\n", "  branch independent\n")
	for _, tc := range []struct {
		name            string
		ordinary, third bool
	}{
		{name: "target agrees with head probe"},
		{name: "target agrees with head probe and an ordinary conflict", ordinary: true},
		{name: "target has a third choice and an ordinary conflict", ordinary: true, third: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := joinedGuideMap()
			target := edited(t, patched, "  value 1\n", "  value 1\nentry alpha-two\n", "  value 2b\n", "  value 2b on target\n")
			targetChoice := "  value 1c from branch\n"
			if tc.third {
				targetChoice = "  value 1c from target\n"
			}
			target = edited(t, target, "  value 1c from patch\n", targetChoice)
			head := branch
			if tc.ordinary {
				target = edited(t, target, "  value 3b\n", "  value 3b from target\n")
				head = edited(t, head, "  value 3b\n", "  value 3b from branch\n")
			}
			s, _, native := newWholePatchSplit(t, wholeMap{m: m, base: base, main: target, branch: head}, patched)

			o := runCarryCommand(t, bin, s.dir, "-C", s.dir, "--no-commit", "main")
			if o.code != 2 {
				t.Fatalf("native patch conflict must survive the whole-file merge:\n%s", o)
			}
			const companion = ".legion-carry-patch-0"
			wantPaths := []string{splitShared}
			if tc.third {
				wantPaths = []string{companion, splitShared}
			}
			if got := gitConflicted(t, s.dir); !slices.Equal(got, wantPaths) {
				t.Fatalf("conflicted paths = %q, want %q:\n%s", got, wantPaths, o)
			}
			for _, stage := range []struct{ number, choice, ordinary string }{
				{"1", "  value 1c\n", "  value 3b\n"},
				{"2", "  value 1c from branch\n", "  value 3b from branch\n"},
				{"3", "  value 1c from patch\n", "  value 3b from target\n"},
			} {
				if tc.third && stage.number == "3" {
					stage.choice = targetChoice
				}
				got := testrepo.Git(t, s.dir, "show", ":"+stage.number+":"+splitShared) + "\n"
				testrepo.Contains(t, "whole stage "+stage.number, got, stage.choice)
				if tc.ordinary {
					testrepo.Contains(t, "ordinary stage "+stage.number, got, stage.ordinary)
				}
				if strings.Contains(got, "<<<<<<< ") || strings.Contains(got, ">>>>>>> ") {
					t.Fatalf("whole stage %s contains marker text:\n%s", stage.number, got)
				}
			}
			content := testrepo.Read(t, s.dir, splitShared)
			testrepo.Contains(t, "whole conflict", content, "entry alpha-two\n", "  clean patch\n", "  branch independent\n", "  value 2b on target\n")
			first := "  value 1c from patch\n"
			if tc.third {
				first = targetChoice
			}
			checkWholePatchMarkers(t, splitShared, content, first, "  value 1c from branch\n")
			if tc.ordinary {
				testrepo.Contains(t, "ordinary conflict", content, "  value 3b from target\n", "  value 3b from branch\n")
			}
			if got := testrepo.Git(t, s.dir, "ls-files", "--", splitDir); got != "" {
				t.Fatalf("whole-file conflict left split entries tracked:\n%s", got)
			}
			if tc.third {
				stages := testrepo.Git(t, s.dir, "ls-files", "-u", "--", companion)
				if strings.Count(stages, "\n")+1 != len(native.Stages) {
					t.Fatalf("companion stages do not match the native conflict:\n%s", stages)
				}
				for _, stage := range native.Stages {
					testrepo.Contains(t, "original native patch stage", stages,
						stage.Mode+" "+stage.OID+" "+strconv.Itoa(stage.Number)+"\t"+companion)
				}
				patchContent := testrepo.Read(t, s.dir, companion)
				checkWholePatchMarkers(t, companion, patchContent, "  value 1c from patch\n", "  value 1c from branch\n")
				testrepo.Contains(t, "native patch clean hunks", patchContent, "  clean patch\n", "  branch independent\n")
				associated := false
				for line := range strings.Lines(o.stdout) {
					if strings.Contains(line, splitShared) && strings.Contains(line, companion) && strings.Contains(line, splitID) {
						associated = true
					}
				}
				if !associated {
					t.Fatalf("the report does not associate the whole file, its patch companion and map:\n%s", o)
				}
			}
			if out, err := testrepo.Try(s.dir, "git", "commit", "-m", "must refuse unresolved whole patch"); err == nil {
				t.Fatalf("git committed unresolved stages:\n%s", out)
			}

			resolved := edited(t, target, targetChoice, "  value 1c from patch\n", "  branch base\n", "  branch independent\n")
			if tc.ordinary {
				resolved = edited(t, resolved, "  value 3b from target\n", "  value 3b from target and branch\n")
			}
			testrepo.Write(t, s.dir, map[string]string{splitShared: resolved})
			testrepo.Git(t, s.dir, "add", "--", splitShared)
			if tc.third {
				removed := false
				next := strings.LastIndex(o.stdout, "\nNext: ")
				if next < 0 {
					t.Fatalf("carry gives no recovery command:\n%s", o)
				}
				quoted := false
				for command := range strings.SplitSeq(o.stdout[next:], "`") {
					if quoted && strings.Contains(command, " rm -q -- ") && strings.Contains(command, companion) {
						runShell(t, s.dir, bin, command)
						removed = true
					}
					quoted = !quoted
				}
				if !removed {
					t.Fatalf("Next gives no companion removal command:\n%s", o)
				}
			}
			runShell(t, s.dir, bin, finishCommand(t, o))
			checkSplitOf(t, s, "HEAD", m, resolved)
			if got := testrepo.Read(t, s.dir, "README.md"); got != "readme\n" {
				t.Fatalf("recovery changed unrelated README.md: %q", got)
			}
			if got := testrepo.Git(t, s.dir, "status", "--porcelain", "--untracked-files=all"); got != "" {
				t.Fatalf("recovery left changes: %s", got)
			}
			if _, err := os.Lstat(filepath.Join(s.dir, companion)); !os.IsNotExist(err) {
				t.Fatalf("recovery left a generated companion: %v", err)
			}
		})
	}
}

// A patched map's whole-file merge takes the merge base's own whole file as its base where the
// map's patches_base is a later commit of main: generating the kind transform of patches_base for
// the patch preimages records no whole file over the merge base's. Main changes line X of the
// shared file between the merge base B and patches_base C1, outside the patch and every other
// edit, and the branch forks at B and leaves X as B has it; the carried file keeps main's X.
func TestCarrySplitWholePatchMergesOverTheMergeBaseNotPatchesBase(t *testing.T) {
	testrepo.Isolate(t)
	ctx := context.Background()
	m := joinedGuideMap()
	mainLine := edited(t, wholeGuide, "  value 2c\n", "  value 2c on main\n")
	patched := edited(t, mainLine, "  value 3b\n", "  value 3b from patch\n")
	target := edited(t, patched, "  value 1\n", "  value 1\nentry alpha-two\n")
	head := edited(t, wholeGuide, "  value 1c\n", "  value 1c by the branch\n")

	dir := testrepo.Init(t, map[string]string{splitShared: wholeGuide, "README.md": "readme\n"})
	r := openRepo(t, dir)
	s := split{dir: dir, base: testrepo.Git(t, dir, "rev-parse", "HEAD")}
	patchesBase := testrepo.Commit(t, dir, map[string]string{splitShared: mainLine}, nil, "main edits the guide before the move")
	moved := splittest.MoveCommit(t, r, patchesBase, m)
	diff, err := r.Run(ctx, nil, "diff", "--full-index", "--no-ext-diff",
		splitTreeOf(t, r, moved, m, mainLine), splitTreeOf(t, r, moved, m, patched))
	if err != nil {
		t.Fatal(err)
	}
	for _, side := range []string{wholeGuide, head} {
		if applied, err := r.ApplyPatch(ctx, splitTreeOf(t, r, moved, m, side), diff); err != nil || !applied.Clean {
			t.Fatalf("fixture: the patch must apply clean to the split of\n%s\ngot %+v, %v", side, applied, err)
		}
	}
	if s.upstream, err = r.CommitTree(ctx, nil, splitTreeOf(t, r, moved, m, target), []string{moved}, "main edits the split files\n"); err != nil {
		t.Fatal(err)
	}
	testrepo.Git(t, dir, "checkout", "-q", "--detach")
	testrepo.Git(t, dir, "update-ref", "refs/heads/main", s.upstream)
	testrepo.Git(t, dir, "checkout", "-q", "-b", "branch", s.base)
	s.head = testrepo.Commit(t, dir, map[string]string{splitShared: head}, nil, "branch work")
	m = onMainPatched(t, &s, m, patchesBase, string(diff))

	o := runCarry(t, carry.Options{Dir: s.dir, Target: "main"})
	if o.err != nil || o.code != 0 {
		t.Fatalf("the carry did not merge clean:\n%s", o)
	}
	testrepo.Contains(t, "the carry's report", o.stdout, "legion-carry: MERGED WHOLE [clean]: map "+splitID+": "+splitShared+": base lines 5-10\n")
	if got, _ := splitShow(r, "HEAD", entryPath("beta")); !strings.Contains(got, "  value 2c on main\n") {
		t.Fatalf("the carried entry beta is %q: the whole-file merge undid main's edit made before patches_base", got)
	}
	checkSplitOf(t, s, "HEAD", m, edited(t, target, "  value 1c\n", "  value 1c by the branch\n"))
}

func checkWholePatchMarkers(t *testing.T, path, content, first, last string) {
	t.Helper()
	a := strings.Index(content, "<<<<<<< ")
	b := strings.Index(content, "||||||| ")
	c := strings.Index(content, "=======\n")
	d := strings.Index(content, ">>>>>>> ")
	if a < 0 || !(a < b && b < c && c < d) {
		t.Fatalf("%s holds no native diff3 conflict:\n%s", path, content)
	}
	testrepo.Contains(t, path+" target/patch marker side", content[a:b], first)
	testrepo.Contains(t, path+" branch marker side", content[c:d], last)
}

// Kind-only apply uses the existing apply path, including its onto proof, but never replays
// a patch or evaluates native formatting on an author's already-resolved whole file.
func TestApplyKindOnly(t *testing.T) {
	testrepo.Isolate(t)
	ctx := context.Background()
	bin := testrepo.LegionCarry(t, "../../cmd/legion-carry")
	// The shared file is a .bzl file, so the split changes a Bazel file: where an apply leaves
	// bazel_format on, it then runs its tools rather than returning with nothing to format.
	const shared = "docs/guide.bzl"
	patched := edited(t, wholeGuide, "  value 1c\n", "  value 1c from patch\n")
	target := edited(t, patched, "  value 1\n", "  value 1\nentry alpha-two\n")
	head := edited(t, wholeGuide, "  value 1c\n", "  value 1c from branch\n")
	s, m, _ := newWholePatchSplit(t, wholeMap{m: splittest.JoinedMap(splitID, shared, splitDir, "^entry "), base: wholeGuide, main: target, branch: head}, patched)
	testrepo.Git(t, s.dir, "checkout", "-q", "main")
	var remove []string
	for path := range mapFiles(t, openRepo(t, s.dir), "HEAD", m) {
		if path != shared {
			remove = append(remove, path)
		}
	}
	m.BazelFormat = true
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	before := testrepo.Commit(t, s.dir, map[string]string{
		shared: target,
		manifest.RegistryDir + "/" + m.ID + "/manifest.json": string(data),
	}, remove, "resolved whole file with formatting pending")
	r := openRepo(t, s.dir)
	want := splitTreeOf(t, r, before, m, target)
	plain := runCarryCommand(t, bin, s.dir, "-C", s.dir, "apply", m.ID)
	if plain.code != 1 || testrepo.Git(t, s.dir, "status", "--porcelain") != "" {
		t.Fatalf("normal apply must still refuse the conflicting patch before writing:\n%s", plain)
	}
	// Stand-ins for the Bazel tools log each run and change no file, so an apply that reaches
	// bazel_format still writes the expected tree, and each form below fails on its own.
	tools, runs := t.TempDir(), filepath.Join(t.TempDir(), "runs.log")
	for _, tool := range []string{"bazel", "buildozer", "buildifier"} {
		if err := os.WriteFile(filepath.Join(tools, tool), []byte("#!/bin/sh\necho \"$0 $*\" >> \"$STAND_IN_LOG\"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", tools+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("STAND_IN_LOG", runs)
	noBazelToolRan := func(form string) {
		t.Helper()
		ran, err := os.ReadFile(runs)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if len(ran) > 0 {
			t.Errorf("%s ran Bazel tools:\n%s", form, ran)
		}
		if err := os.Remove(runs); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	kind := runCarryCommand(t, bin, s.dir, "-C", s.dir, "apply", "--kind-only", m.ID)
	noBazelToolRan("apply --kind-only")
	if kind.code != 0 {
		t.Fatalf("kind-only apply must split without applying patches or running native formatting:\n%s", kind)
	}
	if got := testrepo.Git(t, s.dir, "write-tree"); got != want {
		t.Fatalf("kind-only tree = %s, want split-only %s", got, want)
	}
	moveHead := testrepo.Commit(t, s.dir, nil, nil, "split the resolved whole file")
	blob, err := r.HashBlob(ctx, []byte("new target readme\n"))
	if err != nil {
		t.Fatal(err)
	}
	tree, err := r.EditTree(ctx, before, []gitx.Edit{{Path: "README.md", Mode: "100644", OID: blob}})
	if err != nil {
		t.Fatal(err)
	}
	onto, err := r.CommitTree(ctx, nil, tree, []string{before}, "target advances\n")
	if err != nil {
		t.Fatal(err)
	}
	want = splitTreeOf(t, r, onto, m, target)
	refresh := runCarryCommand(t, bin, s.dir, "-C", s.dir, "apply", "--kind-only", m.ID, onto)
	noBazelToolRan("apply --kind-only onto a new target")
	if refresh.code != 0 {
		t.Fatalf("kind-only onto must keep the existing apply proof without running patches or formatting:\n%s", refresh)
	}
	if got := testrepo.Git(t, s.dir, "write-tree"); got != want {
		t.Fatalf("kind-only onto tree = %s, want %s", got, want)
	}
	testrepo.Git(t, s.dir, "commit", "-q", "--no-edit")
	if parents := testrepo.Git(t, s.dir, "log", "-1", "--format=%P"); parents != moveHead+" "+onto {
		t.Fatalf("kind-only onto parents = %s, want %s %s", parents, moveHead, onto)
	}
}
