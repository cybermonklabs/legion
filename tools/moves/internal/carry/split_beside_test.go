package carry_test

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/carry"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/splittest"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
)

// besideGuideMap splits docs/guide.md, joined back, into entry files beside it in docs, which its
// destination docs/entry-* selects, among docs' other files.
func besideGuideMap() manifest.Manifest {
	return splittest.Beside(splittest.JoinedMap(splitID, splitShared, "docs", "^entry "), "docs/entry-*")
}

// newBesideSplit builds the history of a split by m in a git repository, with main at U and the
// branch checked out at H: B holds files; main is m's move, then the move of each map of later,
// then main's edits of m's split files, as the split of mainWhole; H writes branch over B.
func newBesideSplit(t *testing.T, m manifest.Manifest, later []manifest.Manifest, files, branch map[string]string, mainWhole string) split {
	t.Helper()
	dir := testrepo.Init(t, files)
	r := openRepo(t, dir)
	s := split{dir: dir, base: testrepo.Git(t, dir, "rev-parse", "HEAD")}
	moved := splittest.MoveCommit(t, r, s.base, m)
	for _, l := range later {
		moved = testrepo.MoveCommit(t, r, moved, l)
	}
	upstream, err := r.CommitTree(context.Background(), nil, splitTreeOf(t, r, moved, m, mainWhole), []string{moved}, "main edits the split files\n")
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

// docsFiles is every file under docs at rev, with its content.
func docsFiles(t *testing.T, s split, rev string) map[string]string {
	t.Helper()
	r := openRepo(t, s.dir)
	files := map[string]string{}
	for _, p := range testrepo.Paths(t, s.dir, rev) {
		if strings.HasPrefix(p, "docs/") {
			files[p], _ = splitShow(r, rev, p)
		}
	}
	return files
}

// A split whose destination is a glob beside the shared file carries as a split into a
// directory does: entry by entry where the entry boundaries agree, and merged whole where main
// moves one inside lines the branch changes. The directory's other files are no entries: the
// carry merges them as any other file. A later map that writes a path the glob selects may change
// what the split's files are, so the map then keeps the merge entry by entry.
func TestCarryAcrossABesideSplit(t *testing.T) {
	testrepo.Isolate(t)
	m := besideGuideMap()

	t.Run("entry by entry", func(t *testing.T) {
		_, onBranch := splitBranchWork()
		onBranch["docs/index.md"] = "index, by the branch\n"
		s := newBesideSplit(t, m, nil,
			map[string]string{splitShared: splitGuide, "docs/index.md": "index\n", "README.md": "readme\n"},
			onBranch, edited(t, splitGuide, "  value 1\n", "  value 1 on main\n"))
		o := runCarry(t, carry.Options{Dir: s.dir, Target: "main"})
		if o.err != nil || o.code != 0 {
			t.Fatalf("the carry did not carry clean:\n%s", o)
		}
		if strings.Contains(o.stdout, "MERGED WHOLE") {
			t.Fatalf("the carry says it merged the map whole, or why it did not, where the entry boundaries agree:\n%s", o)
		}
		want := map[string]string{
			"docs/entry-alpha": "# Alpha's reason.\nentry alpha\n  value 1 on main\n\n",
			"docs/entry-beta":  "entry beta\n  value 2 by the branch\n\n",
			"docs/entry-delta": "entry delta\n  value 4\n\n",
			"docs/entry-gamma": "# Gamma's reason.\nentry gamma\n  value 3\n",
			"docs/guide.md":    "# The guide.\nRead each entry twice.\n\n@entry docs/entry-alpha\n@entry docs/entry-beta\n@entry docs/entry-delta\n@entry docs/entry-gamma\n",
			"docs/index.md":    "index, by the branch\n",
		}
		if got := docsFiles(t, s, "HEAD"); !maps.Equal(got, want) {
			t.Fatalf("the carried files under docs are\n%q\nwant\n%q", got, want)
		}
	})

	boundaryMain := edited(t, wholeGuide, "  value 1\n", "  value 1\nentry alpha-two\n")
	boundaryBranch := edited(t, wholeGuide, "  value 1c\n", "  value 1c by the branch\n")

	t.Run("merged whole", func(t *testing.T) {
		s := newBesideSplit(t, m, nil,
			map[string]string{splitShared: wholeGuide, "docs/index.md": "index\n", "README.md": "readme\n"},
			map[string]string{splitShared: boundaryBranch, "docs/index.md": "index, by the branch\n"}, boundaryMain)
		o := runCarry(t, carry.Options{Dir: s.dir, Target: "main"})
		if o.err != nil || o.code != 0 {
			t.Fatalf("the carry did not merge clean:\n%s", o)
		}
		testrepo.Contains(t, "the carry's report", o.stdout, "legion-carry: MERGED WHOLE [clean]: map "+splitID+": "+splitShared+": base lines 5-10\n")
		checkSplitOf(t, s, "HEAD", m, edited(t, boundaryMain, "  value 1c\n", "  value 1c by the branch\n"))
		got := docsFiles(t, s, "HEAD")
		if index := got["docs/index.md"]; index != "index, by the branch\n" {
			t.Fatalf("docs/index.md = %q, want the branch's", index)
		}
		if paths := slices.Sorted(maps.Keys(got)); !slices.Equal(paths, []string{"docs/entry-alpha", "docs/entry-alpha-two", "docs/entry-beta", "docs/entry-gamma", "docs/guide.md", "docs/index.md"}) {
			t.Fatalf("the carried tree holds %v under docs", paths)
		}
	})

	// The later map moves a directory to docs/entry-zeta: a path the glob selects, though the
	// files it moves there are below it, which the glob does not select.
	t.Run("a later map that writes a path the glob selects", func(t *testing.T) {
		later := manifest.Manifest{
			ID: "20261201160000-zeta", Kind: manifest.FileRename,
			Sources: []string{"lib/zeta"}, Destinations: []string{"docs/entry-zeta"},
			Writes: []string{"lib/zeta", "docs/entry-zeta"},
		}
		s := newBesideSplit(t, m, []manifest.Manifest{later},
			map[string]string{splitShared: wholeGuide, "lib/zeta/notes.md": "zeta\n", "README.md": "readme\n"},
			map[string]string{splitShared: boundaryBranch}, boundaryMain)
		o := runCarry(t, carry.Options{Dir: s.dir, Target: "main"})
		if o.err != nil || o.code != 2 || !slices.Contains(o.result.Conflicted, "docs/entry-alpha") {
			t.Fatalf("want exit 2 with docs/entry-alpha in conflict, as the merge entry by entry leaves it:\n%s\nConflicted: %v", o, o.result.Conflicted)
		}
		testrepo.Contains(t, "the carry's report", o.stdout,
			"legion-carry: NOT MERGED WHOLE: map "+splitID+": map "+later.ID+", which applies after it, writes its shared file or its destinations\n")
		if strings.Contains(o.stdout, "legion-carry: MERGED WHOLE") {
			t.Fatalf("the carry merged the map whole:\n%s", o)
		}
	})
}
