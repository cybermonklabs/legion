package cleangroups

import (
	"context"
	"maps"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// repo is a bare repository a test builds commits in with git's plumbing, under an environment of
// its own, so no variable or configuration of the process reaches git.
type repo struct {
	t   *testing.T
	dir string
	env []string
}

func newRepo(t *testing.T) *repo {
	t.Helper()
	r := &repo{t: t, dir: t.TempDir(), env: []string{
		"HOME=" + t.TempDir(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C",
		"GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.com", "GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.com",
	}}
	r.git(nil, "", "init", "--quiet", "--bare", "--initial-branch=main", ".")
	return r
}

func (r *repo) git(env []string, stdin string, args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = r.dir
	cmd.Env = append(slices.Clone(r.env), env...)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// commit writes a commit on parents (none for a root) whose tree is the first parent's with files
// written (a nil content removes the file). A bare repository has no work tree, so each entry goes
// into the index through --index-info, where mode 0 removes one.
func (r *repo) commit(files map[string]*string, parents ...string) string {
	r.t.Helper()
	env := []string{"GIT_INDEX_FILE=" + filepath.Join(r.t.TempDir(), "index")}
	if len(parents) > 0 {
		r.git(env, "", "read-tree", parents[0])
	}
	var entries strings.Builder
	for _, path := range slices.Sorted(maps.Keys(files)) {
		if files[path] == nil {
			entries.WriteString("0 " + strings.Repeat("0", 40) + "\t" + path + "\n")
			continue
		}
		blob := r.git(env, *files[path], "hash-object", "-w", "--stdin")
		entries.WriteString("100644 " + blob + "\t" + path + "\n")
	}
	r.git(env, entries.String(), "update-index", "--index-info")
	args := []string{"commit-tree", "-m", "fixture"}
	for _, parent := range parents {
		args = append(args, "-p", parent)
	}
	return r.git(env, "", append(args, r.git(env, "", "write-tree"))...)
}

const lines = "one\ntwo\nthree\nfour\nfive\nsix\nseven\neight\nnine\nten\n"

// countingGit counts the merges of two trees a Repository makes.
type countingGit struct {
	*Repository
	mu         sync.Mutex
	treeMerges int
}

func (c *countingGit) MergeTrees(ctx context.Context, base, ours, theirs string) (Merge, error) {
	c.mu.Lock()
	c.treeMerges++
	c.mu.Unlock()
	return c.Repository.MergeTrees(ctx, base, ours, theirs)
}

func openRepo(t *testing.T, r *repo) *countingGit {
	t.Helper()
	repository, err := OpenRepository(t.Context(), r.dir)
	if err != nil {
		t.Fatal(err)
	}
	return &countingGit{Repository: repository}
}

func statusOf(t *testing.T, g Grouping, number int) Status {
	t.Helper()
	for _, s := range g.Candidates {
		if s.Number == number {
			return s
		}
	}
	t.Fatalf("no status for #%d in %+v", number, g.Candidates)
	return Status{}
}

func roundMembers(g Grouping) [][]int {
	out := make([][]int, len(g.Rounds))
	for k, round := range g.Rounds {
		out[k] = round.Members
	}
	return out
}

// On a real repository: #1 conflicts with the base; #2 and #3 edit one line apart; #4 and #5
// change two files of one directory and are not merged with each other; #6 renames f.txt, #7
// edits it, which follows the rename, and #8 renames it elsewhere, which conflicts with #6.
// Round 1's chain holds #6's rename with #7's edit, one commit for each member on the one before.
func TestPlanOnARealRepository(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	fork := r.commit(map[string]*string{"x.txt": new("x\n"), "y.txt": new("y\n"), "f.txt": new(lines), "z/one.txt": new("1\n"), "z/two.txt": new("2\n")})
	base := r.commit(map[string]*string{"x.txt": new("x on main\n")}, fork)
	heads := map[int]string{
		1: r.commit(map[string]*string{"x.txt": new("x on #1\n")}, fork),
		2: r.commit(map[string]*string{"y.txt": new("y on #2\n")}, base),
		3: r.commit(map[string]*string{"y.txt": new("y on #3\n")}, base),
		4: r.commit(map[string]*string{"z/one.txt": new("one on #4\n")}, base),
		5: r.commit(map[string]*string{"z/two.txt": new("two on #5\n")}, base),
		6: r.commit(map[string]*string{"f.txt": nil, "g.txt": new(lines)}, base),
		7: r.commit(map[string]*string{"f.txt": new(strings.Replace(lines, "one", "ONE on #7", 1))}, base),
		8: r.commit(map[string]*string{"f.txt": nil, "h.txt": new(lines)}, base),
	}
	in := Input{Main: base, Base: base, Open: map[int]string{}}
	for n := 1; n <= 8; n++ {
		in.Candidates = append(in.Candidates, Candidate{Number: n, Head: heads[n], Rank: n})
	}
	git := openRepo(t, r)
	got, err := Plan(t.Context(), git, in, Options{})
	if err != nil {
		t.Fatal(err)
	}

	if want := [][]int{{2, 4, 5, 6, 7}, {3, 8}}; !slices.EqualFunc(roundMembers(got), want, slices.Equal) {
		t.Fatalf("rounds %v, want %v", roundMembers(got), want)
	}
	if got.Pairs != (Pairs{Total: 21, Probed: 4}) || git.treeMerges != 4 {
		t.Errorf("pairs %+v and %d merges of trees, want 4 of the 21 pairs merged: #2 with #3, and #6, #7 and #8 with each other", got.Pairs, git.treeMerges)
	}
	if len(got.Edges) != 2 || got.Edges[0].A != 2 || got.Edges[0].B != 3 || !slices.Equal(got.Edges[0].Files, []string{"y.txt"}) || got.Edges[1].A != 6 || got.Edges[1].B != 8 {
		t.Errorf("edges %+v, want #2-#3 in y.txt and #6-#8", got.Edges)
	}
	if s := statusOf(t, got, 1); s.Class != ClassBaseConflict || !slices.Equal(s.Files, []string{"x.txt"}) {
		t.Errorf("#1 stands %+v, want a conflict with the base in x.txt", s)
	}
	if s := statusOf(t, got, 3); s.Class != ClassRound1Conflict || !slices.Equal(s.Members, []int{2}) || !slices.Equal(s.Files, []string{"y.txt"}) {
		t.Errorf("#3 stands %+v, want a conflict with #2 of round 1 in y.txt", s)
	}
	if s := statusOf(t, got, 8); s.Class != ClassRound1Conflict || !slices.Contains(s.Members, 6) || !slices.Contains(s.Files, "h.txt") {
		t.Errorf("#8 stands %+v, want a conflict with #6 of round 1 naming h.txt", s)
	}

	if got.Chain.Tree != r.git(nil, "", "rev-parse", got.Chain.Head+"^{tree}") {
		t.Errorf("the chain's tree %s is not its head's", got.Chain.Tree)
	}
	if g := r.git(nil, "", "cat-file", "-p", got.Chain.Tree+":g.txt"); !strings.HasPrefix(g, "ONE on #7\n") {
		t.Errorf("the chain's g.txt starts %q, want #7's edit on #6's rename", g)
	}
	if files := r.git(nil, "", "ls-tree", "--name-only", got.Chain.Tree); strings.Contains(files, "f.txt") || strings.Contains(files, "h.txt") {
		t.Errorf("the chain's tree holds %q, want f.txt renamed to g.txt alone", files)
	}
	parent := base
	for _, link := range got.Chain.Links {
		if parents := r.git(nil, "", "rev-list", "--parents", "--max-count=1", link.Commit); parents != link.Commit+" "+parent {
			t.Errorf("#%d's link %s has the parents %q, want the one before it, %s", link.Number, link.Commit, parents, parent)
		}
		parent = link.Commit
	}
}

// Three candidates move a directory's two files out of it and add a file to it: each pair merges
// cleanly, and the three together conflict, since git then takes the directory as renamed and asks
// where the added file goes. Each also edits one shared file apart from the others, so every pair
// is merged for real. The chain check moves the one that lands last, naming the other two.
func TestTheChainCheckMovesAConflictOfThreeThatMergeCleanlyInPairs(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	base := r.commit(map[string]*string{"dir/a": new("a\n"), "dir/b": new("b\n"), "shared": new(lines)})
	heads := map[int]string{
		11: r.commit(map[string]*string{"dir/a": nil, "new/a": new("a\n"), "shared": new(strings.Replace(lines, "two", "TWO", 1))}, base),
		12: r.commit(map[string]*string{"dir/b": nil, "new/b": new("b\n"), "shared": new(strings.Replace(lines, "five", "FIVE", 1))}, base),
		13: r.commit(map[string]*string{"dir/c": new("c\n"), "shared": new(strings.Replace(lines, "eight", "EIGHT", 1))}, base),
	}
	in := Input{Main: base, Base: base}
	for n := 11; n <= 13; n++ {
		in.Candidates = append(in.Candidates, Candidate{Number: n, Head: heads[n], Rank: n})
	}
	got, err := Plan(t.Context(), openRepo(t, r), in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Pairs != (Pairs{Total: 3, Probed: 3}) || len(got.Edges) != 0 {
		t.Errorf("pairs %+v and edges %+v, want all three pairs merged and clean", got.Pairs, got.Edges)
	}
	if want := [][]int{{11, 12}, {13}}; !slices.EqualFunc(roundMembers(got), want, slices.Equal) {
		t.Fatalf("rounds %v, want %v", roundMembers(got), want)
	}
	if len(got.Moved) != 1 || got.Moved[0].Number != 13 || !slices.Equal(got.Moved[0].Members, []int{11, 12}) || !slices.Contains(got.Moved[0].Files, "dir/c") {
		t.Errorf("moved %+v, want #13 moved for dir/c after #11 and #12", got.Moved)
	}
	if s := statusOf(t, got, 13); s.Class != ClassRound1Conflict || !slices.Equal(s.Members, []int{11, 12}) {
		t.Errorf("#13 stands %+v, want a conflict with #11 and #12 of round 1", s)
	}
}

// #21 edits a line and #22, stacked on it, edits that line again: as trees over the base the two
// conflict, but #22 lands after #21 and merges over #21's head cleanly. #23 is stacked on #24,
// which is open and no candidate. #25 adds a migration older than the base's newest. #32 is based
// on #31's branch and branched from it before #31's last commit, so its head does not hold #31's:
// it lands after #31, measured from its fork point from #31's head, where measured from the
// default branch it would conflict with #31 in the line both edit.
func TestStacksAndMigrationsOnARealRepository(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	base := r.commit(map[string]*string{"s.txt": new("s\n"), "db/migrations/20260101000005_y.sql": new("y\n")})
	h21 := r.commit(map[string]*string{"s.txt": new("s on #21\n")}, base)
	h22 := r.commit(map[string]*string{"s.txt": new("s on #22\n")}, h21)
	h24 := r.commit(map[string]*string{"t.txt": new("t on #24\n")}, base)
	h23 := r.commit(map[string]*string{"u.txt": new("u on #23\n")}, h24)
	h25 := r.commit(map[string]*string{"db/migrations/20260101000001_x.sql": new("x\n")}, base)
	a1 := r.commit(map[string]*string{"s2.txt": new("s2 on #31\n")}, base)
	h31 := r.commit(map[string]*string{"a2.txt": new("a2 on #31\n")}, a1)
	h32 := r.commit(map[string]*string{"s2.txt": new("s2 on #32\n")}, a1)
	in := Input{Main: base, DefaultBranch: "main", Base: base, Open: map[int]string{24: h24}, Candidates: []Candidate{
		{Number: 21, Head: h21, Rank: 2}, {Number: 22, Head: h22, Rank: 1}, {Number: 23, Head: h23, Rank: 3}, {Number: 25, Head: h25, Rank: 4},
		{Number: 31, Head: h31, Rank: 5, BaseBranch: "main", HeadBranch: "feat/a"}, {Number: 32, Head: h32, Rank: 6, BaseBranch: "feat/a", HeadBranch: "feat/b"},
	}}
	got, err := Plan(t.Context(), openRepo(t, r), in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if want := [][]int{{21, 22, 25, 31, 32}}; !slices.EqualFunc(roundMembers(got), want, slices.Equal) || len(got.Edges) != 0 {
		t.Fatalf("rounds %v and edges %+v, want %v and no edge", roundMembers(got), got.Edges, want)
	}
	for file, want := range map[string]string{"s.txt": "s on #22", "s2.txt": "s2 on #32", "a2.txt": "a2 on #31"} {
		if s := r.git(nil, "", "cat-file", "-p", got.Chain.Tree+":"+file); s != want {
			t.Errorf("the chain's %s is %q, want %q", file, s, want)
		}
	}
	if s := statusOf(t, got, 23); s.Class != ClassHoldsUnlanded || !slices.Equal(s.Members, []int{24}) {
		t.Errorf("#23 stands %+v, want it to hold #24, open and no candidate", s)
	}
	want := []Renumber{{Number: 25, Directory: "db/migrations", Stamps: []string{"20260101000001"}, Newest: "20260101000005"}}
	if len(got.Rounds) != 1 || !slices.EqualFunc(got.Rounds[0].Renumbers, want, func(a, b Renumber) bool {
		return a.Number == b.Number && a.Directory == b.Directory && slices.Equal(a.Stamps, b.Stamps) && a.Newest == b.Newest && a.NewestFrom == b.NewestFrom
	}) {
		t.Errorf("renumbers %+v, want %+v", got.Rounds, want)
	}
}

// #41 forked from an older default branch, and #42, stacked on it, merged the newer one and then
// edits #41's line; #43 edits a file the newer default branch changed. Measured from #41's head,
// #42 would conflict with #43 in that file, which #42 never touched; measured from its fork point
// from the default branch, it would conflict with #41 in the line both add. Measured from #41
// with the default branch #42 merged, it merges cleanly after both.
func TestALayerThatMergedANewerDefaultBranchIsMeasuredFromItsOwnChange(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	old := r.commit(map[string]*string{"m.txt": new("m0\n")})
	base := r.commit(map[string]*string{"m.txt": new("m on main\n")}, old)
	h41 := r.commit(map[string]*string{"p.txt": new("p on #41\n")}, old)
	merged := r.commit(map[string]*string{"m.txt": new("m on main\n")}, h41, base)
	h42 := r.commit(map[string]*string{"p.txt": new("p on #42\n")}, merged)
	h43 := r.commit(map[string]*string{"m.txt": new("m on #43\n")}, base)
	in := Input{Main: base, Base: base, Open: map[int]string{}, Candidates: []Candidate{
		{Number: 41, Head: h41, Rank: 2}, {Number: 42, Head: h42, Rank: 3}, {Number: 43, Head: h43, Rank: 1},
	}}
	got, err := Plan(t.Context(), openRepo(t, r), in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if want := [][]int{{43, 41, 42}}; !slices.EqualFunc(roundMembers(got), want, slices.Equal) || len(got.Moved) != 0 || len(got.Edges) != 0 {
		t.Fatalf("rounds %v, moved %+v and edges %+v, want %v and nothing moved", roundMembers(got), got.Moved, got.Edges, want)
	}
	for file, want := range map[string]string{"m.txt": "m on #43", "p.txt": "p on #42"} {
		if s := r.git(nil, "", "cat-file", "-p", got.Chain.Tree+":"+file); s != want {
			t.Errorf("the chain's %s is %q, want %q", file, s, want)
		}
	}
}

// Missing names each id the clone holds no commit of, and Resolve names a commit in full.
func TestMissingAndResolveReadTheClone(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	base := r.commit(map[string]*string{"a": new("a\n")})
	repository, err := OpenRepository(t.Context(), r.dir)
	if err != nil {
		t.Fatal(err)
	}
	absent := strings.Repeat("0", 39) + "1"
	tree := r.git(nil, "", "rev-parse", base+"^{tree}")
	missing, err := repository.Missing(t.Context(), []string{base, absent, tree})
	if err != nil || !slices.Equal(missing, []string{absent, tree}) {
		t.Errorf("Missing answered %v, %v; want the absent id and the tree, which is no commit", missing, err)
	}
	r.git(nil, "", "update-ref", "refs/heads/main", base)
	if got, err := repository.Resolve(t.Context(), "main"); err != nil || got != base {
		t.Errorf("Resolve(main) answered %q, %v; want %s", got, err, base)
	}
	if _, err := OpenRepository(t.Context(), t.TempDir()); err == nil {
		t.Error("OpenRepository took a directory that is no repository")
	}
}
