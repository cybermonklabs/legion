package cleangroups

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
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
		"GIT_AUTHOR_DATE=2000-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2000-01-01T00:00:00Z",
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

// commitEntry writes a commit on parents whose tree is the first parent's with path set to data in
// mode. Its entry goes through --index-info -z, so path may hold any byte but NUL, a newline too.
func (r *repo) commitEntry(path, mode, data string, parents ...string) string {
	r.t.Helper()
	env := []string{"GIT_INDEX_FILE=" + filepath.Join(r.t.TempDir(), "index")}
	if len(parents) > 0 {
		r.git(env, "", "read-tree", parents[0])
	}
	blob := r.git(env, data, "hash-object", "-w", "--stdin")
	r.git(env, mode+" "+blob+"\t"+path+"\x00", "update-index", "-z", "--index-info")
	args := []string{"commit-tree", "-m", "fixture"}
	for _, parent := range parents {
		args = append(args, "-p", parent)
	}
	return r.git(env, "", append(args, r.git(env, "", "write-tree"))...)
}

func (r *repo) squash(head, parent string) string {
	r.t.Helper()
	tree := r.git(nil, "", "rev-parse", head+"^{tree}")
	return r.git(nil, "", "commit-tree", tree, "-p", parent, "-m", "synthetic squash")
}

const lines = "one\ntwo\nthree\nfour\nfive\nsix\nseven\neight\nnine\nten\n"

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
	t.Cleanup(func() {
		if err := repository.Close(); err != nil {
			t.Error(err)
		}
	})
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

// assertHeldForSquash checks that number waits for the synthetic base to land on the default
// branch, its squash there not making the tree the plan tests in files.
func assertHeldForSquash(t *testing.T, got Grouping, number int, files ...string) {
	t.Helper()
	s := statusOf(t, got, number)
	if s.Round != 0 || s.Class != ClassBaseConflict || s.Do != DoMergeBase || !slices.Equal(s.Files, files) ||
		!strings.Contains(s.Reason, "squash") || !strings.Contains(s.Reason, "once it has landed on the default branch") {
		t.Errorf("#%d stands %+v, want it held for a squash that differs in %v until the base lands", number, s, files)
	}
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

// Missing names each id the clone holds no commit of, and Resolve names a commit in full. An id
// with a newline in it is missing too, and cannot split git's batch into an extra request.
func TestMissingAndResolveReadTheClone(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	base := r.commit(map[string]*string{"a": new("a\n")})
	repository := openRepo(t, r)
	absent := strings.Repeat("0", 39) + "1"
	tree := r.git(nil, "", "rev-parse", base+"^{tree}")
	split := absent + "\n" + base
	missing, err := repository.Missing(t.Context(), []string{base, absent, split, tree})
	if err != nil || !slices.Equal(missing, []string{absent, split, tree}) {
		t.Errorf("Missing answered %q, %v; want the absent id, the id with a newline and the tree, which is no commit", missing, err)
	}
	r.git(nil, "", "update-ref", "refs/heads/main", base)
	if got, err := repository.Resolve(t.Context(), "main"); err != nil || got != base {
		t.Errorf("Resolve(main) answered %q, %v; want %s", got, err, base)
	}
	if _, err := OpenRepository(t.Context(), t.TempDir()); err == nil {
		t.Error("OpenRepository took a directory that is no repository")
	}
}

// parseMergeTree refuses an answer whose message names more paths than follow it, however large
// the count, rather than read past the end.
func TestParseMergeTreeRefusesAMessageLongerThanTheAnswer(t *testing.T) {
	t.Parallel()
	tree := strings.Repeat("a", 40)
	for _, count := range []string{"2", "9223372036854775807"} {
		out := tree + "\x00f\x00\x00" + count + "\x00CONFLICT (content)\x00text\x00"
		if m, err := parseMergeTree([]byte(out), true); err == nil {
			t.Errorf("a message of %s paths read as %+v", count, m)
		}
	}
}

// #2 merged round 1's chain head with its own version of f. Over that chain the planner would
// test #2's version, but #2's squash onto the default branch merges over its fork from it, where
// the chain's f and #2's conflict: #2 waits for the chain to land.
func TestACandidateThatMergedTheChainWaitsForItToLand(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	main := r.commit(map[string]*string{"f": new("main\n")})
	lower := r.commit(map[string]*string{"f": new("lower\n")}, main)
	git := openRepo(t, r)
	first, err := Plan(t.Context(), git, Input{Base: main, Main: main, Candidates: []Candidate{{Number: 1, Head: lower}}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	own := r.commit(map[string]*string{"f": new("candidate\n")}, main)
	resolved := r.commit(nil, own, first.Chain.Head)
	got, err := Plan(t.Context(), git, Input{Base: first.Chain.Head, Main: main, Candidates: []Candidate{{Number: 2, Head: resolved}}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	assertHeldForSquash(t, got, 2, "f")
	if len(got.Rounds) != 0 {
		t.Errorf("rounds %v, want none", roundMembers(got))
	}
}

func TestCloneLocalMergeDriverCannotResolveAConflict(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	base := r.commit(map[string]*string{"f": new("base\n")})
	ours := r.commit(map[string]*string{"f": new("ours\n")}, base)
	theirs := r.commit(map[string]*string{"f": new("theirs\n")}, base)
	r.git(nil, "", "config", "merge.ours.driver", "true")
	if err := os.WriteFile(filepath.Join(r.dir, "info", "attributes"), []byte("* merge=ours\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := openRepo(t, r).Merge(t.Context(), ours, theirs, base)
	if err != nil || !slices.Equal(got.Conflicts, []string{"f"}) {
		t.Fatalf("merge %+v, %v; want a conflict in f despite the clone's merge driver", got, err)
	}
}

func TestChainLinksForTwoCandidatesAtOneHeadKeepTheirOwnNumbers(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	base := r.commit(map[string]*string{"f": new("base\n")})
	shared := r.commit(map[string]*string{"f": new("shared\n")}, base)
	in := Input{Base: base, Main: base, DefaultBranch: "main", Candidates: []Candidate{
		{Number: 1, Head: shared, HeadBranch: "one"}, {Number: 2, Head: shared, HeadBranch: "two"},
	}}
	git := openRepo(t, r)
	p, err := newPlanner(git, in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	tree := r.git(nil, "", "rev-parse", shared+"^{tree}")
	var ids [2]string
	for i := range 2 {
		chain := Chain{Head: base}
		if err := p.extend(t.Context(), &chain, i, tree); err != nil {
			t.Fatal(err)
		}
		ids[i] = chain.Links[0].Commit
		message := r.git(nil, "", "show", "-s", "--format=%s", ids[i])
		if want := fmt.Sprintf("merge group: #%d at %s", i+1, shared); message != want {
			t.Errorf("link %d names %q, want %q", i+1, message, want)
		}
	}
	if ids[0] == ids[1] {
		t.Errorf("both links use commit %s", ids[0])
	}
	first, err := Plan(t.Context(), git, in, Options{Workers: 1})
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(in.Candidates)
	again, err := Plan(t.Context(), git, in, Options{Workers: 4})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Chain.Links) != 2 || !slices.Equal(first.Chain.Links, again.Chain.Links) {
		t.Fatalf("same-head candidates produced links %v and %v; want both to ride with stable commits", first.Chain.Links, again.Chain.Links)
	}
}

func TestARequiredCandidateSurvivesAConflictOfThree(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	base := r.commit(map[string]*string{"dir/a": new("a\n"), "dir/b": new("b\n")})
	moveA := r.commit(map[string]*string{"dir/a": nil, "new/a": new("a\n")}, base)
	moveB := r.commit(map[string]*string{"dir/b": nil, "new/b": new("b\n")}, base)
	addC := r.commit(map[string]*string{"dir/c": new("c\n")}, base)
	got, err := Plan(t.Context(), openRepo(t, r), Input{Base: base, Main: base, Candidates: []Candidate{
		{Number: 1, Head: moveA, Rank: 1},
		{Number: 2, Head: moveB, Rank: 2},
		{Number: 3, Head: addC, Rank: 3, Required: true},
	}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Rounds) == 0 || got.Rounds[0].Members[0] != 3 {
		t.Fatalf("rounds %v, moved %+v; want required #3 to land first", roundMembers(got), got.Moved)
	}
}

func TestThePathFilterLeavesDirectoryRenameConflictsForTheChain(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	base := r.commit(map[string]*string{"dir/a": new("a\n")})
	rename := r.commit(map[string]*string{"dir/a": nil, "new/a": new("a\n")}, base)
	add := r.commit(map[string]*string{"dir/b": new("b\n")}, base)
	got, err := Plan(t.Context(), openRepo(t, r), Input{Base: base, Main: base, Candidates: []Candidate{
		{Number: 1, Head: rename}, {Number: 2, Head: add},
	}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Pairs.Probed != 0 || len(got.Edges) != 0 || !slices.Equal(got.Rounds[0].Members, []int{1}) {
		t.Fatalf("pairs %+v, edges %+v, rounds %v; want no pair probe and only #1 in the chain", got.Pairs, got.Edges, roundMembers(got))
	}
	if s := statusOf(t, got, 2); !slices.Equal(s.Members, []int{1}) || !strings.Contains(s.Reason, "changes") {
		t.Errorf("status %+v, want #1 named as a path contributor, not a confirmed pair conflict", s)
	}
}

func TestBranchLayerConflictTellsItsOwnerToMergeTheLowerBranch(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	base := r.commit(map[string]*string{"f": new("base\n")})
	fork := r.commit(map[string]*string{"g": new("common\n")}, base)
	lower := r.commit(map[string]*string{"f": new("lower\n")}, fork)
	upper := r.commit(map[string]*string{"f": new("upper\n")}, fork)
	got, err := Plan(t.Context(), openRepo(t, r), Input{Base: base, Main: base, DefaultBranch: "main", Candidates: []Candidate{
		{Number: 1, Head: lower, HeadBranch: "lower"}, {Number: 2, Head: upper, BaseBranch: "lower"},
	}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if s := statusOf(t, got, 2); s.Class != ClassBaseConflict || s.Do != DoMergeBaseBranch || !slices.Equal(s.Members, []int{1}) ||
		!slices.Equal(s.Files, []string{"f"}) || !strings.Contains(s.Reason, "#1") {
		t.Fatalf("status %+v, want a merge of lower branch #1, with conflict file f", s)
	}
}

func TestALayerThatReaddsAMigrationGetsItsOwnRenumber(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	const migration = "migrations/20260101000001_a.sql"
	base := r.commit(map[string]*string{"migrations/20260101000005_b.sql": new("newer\n")})
	first := r.commit(map[string]*string{migration: new("first\n")}, base)
	second := r.commit(map[string]*string{migration: nil}, first)
	third := r.commit(map[string]*string{migration: new("third\n")}, second)
	got, err := Plan(t.Context(), openRepo(t, r), Input{Base: base, Main: base, DefaultBranch: "main", Candidates: []Candidate{
		{Number: 1, Head: first, HeadBranch: "first"},
		{Number: 2, Head: second, BaseBranch: "first", HeadBranch: "second"},
		{Number: 3, Head: third, BaseBranch: "second"},
	}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if rs := got.Rounds[0].Renumbers; len(rs) != 2 || rs[0].Number != 1 || rs[1].Number != 3 || !slices.Equal(rs[1].Stamps, []string{"20260101000001"}) {
		t.Fatalf("renumbers %+v, want #1 and #3 to renumber the migration each adds", rs)
	}
}

func TestAFileAndDirectoryPairIsProbed(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	base := r.commit(map[string]*string{"x": new("base\n")})
	file := r.commit(map[string]*string{"a": new("file\n")}, base)
	dir := r.commit(map[string]*string{"a/b": new("child\n")}, base)
	got, err := Plan(t.Context(), openRepo(t, r), Input{Base: base, Main: base, Candidates: []Candidate{
		{Number: 1, Head: file}, {Number: 2, Head: dir},
	}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Pairs.Probed != 1 || len(got.Edges) != 1 || got.Edges[0].A != 1 || got.Edges[0].B != 2 {
		t.Fatalf("pairs %+v, edges %+v; want a real pair probe and an edge #1–#2", got.Pairs, got.Edges)
	}
}

func TestCrissCrossForkPointsRequireMergingMain(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	root := r.commit(map[string]*string{"x": new("root\n")})
	a := r.commit(map[string]*string{"a": new("a\n")}, root)
	b := r.commit(map[string]*string{"b": new("b\n")}, root)
	main := r.commit(map[string]*string{"b": new("b\n")}, a, b)
	head := r.commit(map[string]*string{"a": new("a\n")}, b, a)
	got, err := Plan(t.Context(), openRepo(t, r), Input{Base: main, Main: main, Candidates: []Candidate{{Number: 1, Head: head}}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if s := statusOf(t, got, 1); s.Class != ClassForkPoints || s.Do != DoMergeMain || len(got.Rounds) != 0 {
		t.Fatalf("status %+v, rounds %v; want a request to merge the default branch and no round", s, roundMembers(got))
	}
}

func TestAStackWithAmbiguousMainForksRequiresMergingMain(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	root := r.commit(map[string]*string{"f": new("main\n")})
	lower := r.commit(map[string]*string{"f": new("lower\n")}, root)
	squash := r.squash(lower, root)
	left := r.commit(map[string]*string{"p": new("keep\n")}, squash)
	right := r.commit(map[string]*string{"q": new("keep\n")}, squash)
	main := r.commit(map[string]*string{"q": new("keep\n")}, left, right)
	shared := r.commit(map[string]*string{"p": new("keep\n"), "q": new("keep\n")}, lower, left, right)
	head := r.commit(map[string]*string{"own": new("approved\n")}, shared)
	if got := r.git(nil, "", "merge-base", "--all", lower, head); got != lower {
		t.Fatalf("fork with lower %s, want one fork at %s", got, lower)
	}
	if got := strings.Fields(r.git(nil, "", "merge-base", "--all", main, head)); len(got) != 2 || !slices.Contains(got, left) || !slices.Contains(got, right) {
		t.Fatalf("forks with main %q, want the two side commits", got)
	}

	in := Input{Base: main, Main: main, DefaultBranch: "main",
		Landed:     []Landed{{Number: 1, Head: lower, HeadBranch: "lower", Commit: squash}},
		Candidates: []Candidate{{Number: 2, Head: head, BaseBranch: "lower"}},
	}
	git := openRepo(t, r)
	got, err := Plan(t.Context(), git, in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	s := statusOf(t, got, 2)
	if s.Class != ClassForkPoints || s.Do != DoMergeMain || len(s.Members) != 0 ||
		!strings.Contains(s.Reason, "has 2 merge bases with the default branch") || !strings.Contains(s.Reason, "merge the default branch (main)") {
		t.Errorf("status %+v, want two forks with main and an instruction to merge main, not #1", s)
	}
	if len(got.Rounds) != 0 || len(got.Chain.Links) != 0 {
		t.Errorf("rounds %v and chain %+v, want no riders", roundMembers(got), got.Chain)
	}

	updated := r.commit(nil, head, main)
	in.Candidates[0].Head = updated
	got, err = Plan(t.Context(), git, in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	want := r.git(nil, "", "rev-parse", updated+"^{tree}")
	if s := statusOf(t, got, 2); s.Class != ClassRound1 || len(got.Chain.Links) != 1 || got.Chain.Tree != want {
		t.Errorf("status %+v, chain %+v; want only #2 with tree %s after merging main", s, got.Chain, want)
	}
}

func TestAStackWithAmbiguousLowerForksRequiresMergingTheLowerBranch(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	root := r.commit(map[string]*string{"f": new("root\n")})
	left := r.commit(map[string]*string{"p": new("keep\n")}, root)
	right := r.commit(map[string]*string{"q": new("keep\n")}, root)
	lower := r.commit(map[string]*string{"q": new("keep\n"), "f": new("lower\n")}, left, right)
	main := r.commit(map[string]*string{"main": new("keep\n")}, root)
	head := r.commit(map[string]*string{"p": new("keep\n"), "q": new("keep\n")}, main, left, right)
	got, err := Plan(t.Context(), openRepo(t, r), Input{Base: main, Main: main, DefaultBranch: "main", Candidates: []Candidate{
		{Number: 1, Head: lower, HeadBranch: "lower"},
		{Number: 2, Head: head, BaseBranch: "lower"},
	}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	s := statusOf(t, got, 2)
	if s.Class != ClassForkPoints || s.Do != DoMergeBaseBranch || !slices.Equal(s.Members, []int{1}) ||
		!strings.Contains(s.Reason, "has 2 merge bases with #1's head") || !strings.Contains(s.Reason, "merge branch lower") {
		t.Errorf("status %+v, want two forks with #1 and an instruction to merge branch lower", s)
	}
	if len(got.Rounds) != 1 || !slices.Equal(got.Rounds[0].Members, []int{1}) || len(got.Chain.Links) != 1 {
		t.Errorf("rounds %v and chain %+v, want only #1 to ride", roundMembers(got), got.Chain)
	}
}

func TestAnAmbiguousTransitiveForkNamesTheBranchToMerge(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	root := r.commit(map[string]*string{"root": new("keep\n")})
	landed := r.commit(map[string]*string{"d": new("keep\n")}, root)
	main := r.squash(landed, root)
	left := r.commit(map[string]*string{"p": new("keep\n")}, root)
	right := r.commit(map[string]*string{"q": new("keep\n")}, root)
	a := r.commit(map[string]*string{"q": new("keep\n"), "a": new("new A change\n")}, left, right)
	b := r.commit(map[string]*string{"b": new("keep\n")}, left)
	upper := r.commit(map[string]*string{"q": new("keep\n"), "d": new("keep\n"), "own": new("approved\n")}, b, right, landed, main)
	if forks := strings.Fields(r.git(nil, "", "merge-base", "--all", upper, a)); len(forks) != 2 || !slices.Contains(forks, left) || !slices.Contains(forks, right) {
		t.Fatalf("forks with A %v, want the two historical sides", forks)
	}
	if fork := r.git(nil, "", "merge-base", "--all", upper, b); fork != b {
		t.Fatalf("fork with B %s, want B's current head %s", fork, b)
	}
	in := Input{Base: main, Main: main, DefaultBranch: "main",
		Landed: []Landed{{Number: 1, Head: landed, Commit: main}},
		Candidates: []Candidate{
			{Number: 2, Head: a, HeadBranch: "A"},
			{Number: 3, Head: b, HeadBranch: "B", BaseBranch: "A"},
			{Number: 4, Head: upper, BaseBranch: "B"},
		},
	}
	git := openRepo(t, r)
	got, err := Plan(t.Context(), git, in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	s := statusOf(t, got, 4)
	if s.Class != ClassForkPoints || s.Do != DoMergeBaseBranch || !slices.Equal(s.Members, []int{2}) ||
		s.Reason != "has 2 merge bases with #2's head (branch A): merge branch A" {
		t.Errorf("status %+v, want the two forks with A and an instruction to merge A", s)
	}
	if len(got.Rounds) != 1 || !slices.Equal(got.Rounds[0].Members, []int{2, 3}) || len(got.Chain.Links) != 2 {
		t.Errorf("rounds %v and chain %+v, want only #2 and #3 to ride", roundMembers(got), got.Chain)
	}

	updated := r.commit(map[string]*string{"a": new("new A change\n")}, upper, a)
	in.Candidates[2].Head = updated
	got, err = Plan(t.Context(), git, in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	want := r.git(nil, "", "rev-parse", updated+"^{tree}")
	if len(got.Rounds) != 1 || !slices.Equal(got.Rounds[0].Members, []int{2, 3, 4}) || got.Chain.Tree != want {
		t.Errorf("rounds %v and chain %+v; want all three with tree %s after merging A", roundMembers(got), got.Chain, want)
	}
}

// #2 merged its landed lower layer's squash with a resolution of its own. Its squash onto the
// default branch merges over its fork from it, where the landed f and #2's conflict: #2 waits for
// the base to land rather than ride with a resolution its squash cannot make.
func TestALandedBranchLayerWithItsOwnResolutionWaitsForTheBaseToLand(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	main := r.commit(map[string]*string{"f": new("main\n")})
	lower := r.commit(map[string]*string{"f": new("lower\n")}, main)
	squash := r.commit(map[string]*string{"f": new("landed resolution\n")}, main)
	upper := r.commit(map[string]*string{"f": new("approved upper resolution\n")}, lower, squash)
	got, err := Plan(t.Context(), openRepo(t, r), Input{Base: squash, Main: main, DefaultBranch: "main",
		Landed:     []Landed{{Number: 1, Head: lower, HeadBranch: "lower", Commit: squash}},
		Candidates: []Candidate{{Number: 2, Head: upper, BaseBranch: "lower"}},
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	assertHeldForSquash(t, got, 2, "f")
}

func TestAStackLayerDoesNotLoseItsResolutionWhenTheStackBaseConflicts(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	root := r.commit(map[string]*string{"f": new("root\n")})
	main := r.commit(map[string]*string{"f": new("main\n")}, root)
	lower := r.commit(map[string]*string{"f": new("lower\n")}, root)
	squash := r.commit(map[string]*string{"f": new("lower\n")}, main)
	upper := r.commit(map[string]*string{"f": new("main\n"), "g": new("own change\n")}, lower, main)
	got, err := Plan(t.Context(), openRepo(t, r), Input{Base: squash, Main: main, DefaultBranch: "main", Candidates: []Candidate{
		{Number: 1, Head: lower, HeadBranch: "lower"}, {Number: 2, Head: upper, BaseBranch: "lower"},
	}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if s := statusOf(t, got, 2); s.Class != ClassBaseConflict || s.Do != DoMergeBaseBranch || !slices.Equal(s.Files, []string{"f"}) {
		t.Fatalf("status %+v; want refusal rather than replacing the upper's approved change in f", s)
	}
}

// #3 reverts both of its lower heads' changes. With both lower layers still active it rides; once
// either has landed in a synthetic base, #3's squash onto the default branch merges over their
// fork from it, where the revert is no change, so it would keep the landed version: #3 waits for
// the base to land.
func TestAnUpperLayerCanRevertEitherIndependentLowerHead(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	main := r.commit(map[string]*string{"a": new("a0\n"), "b": new("b0\n")})
	a := r.commit(map[string]*string{"a": new("a1\n")}, main)
	b := r.commit(map[string]*string{"b": new("b1\n")}, main)
	both := r.commit(map[string]*string{"b": new("b1\n")}, a, b)
	upper := r.commit(map[string]*string{"a": new("a0\n"), "b": new("b0\n"), "own": new("upper\n")}, both)
	squashA := r.squash(a, main)
	squashB := r.squash(both, squashA)
	if got := r.git(nil, "", "merge-base", "--all", squashB, upper); got != main {
		t.Fatalf("landed fixture's fork is %s, want main %s: the upper must hold the original heads, not a squash", got, main)
	}
	upperWithSquashA := r.commit(nil, upper, squashA)
	upperWithBothSquashes := r.commit(nil, upper, squashB)
	newMain := r.commit(map[string]*string{"fresh": new("main\n")}, main)
	upperWithMain := r.commit(map[string]*string{"fresh": new("main\n")}, upper, newMain)
	fresh := r.commit(map[string]*string{"fresh": new("independent edit\n")}, newMain)
	for _, test := range []struct {
		name  string
		in    Input
		want  []int
		held  []string // the files #3's squash differs in, where it waits
		fresh string
	}{
		{"active", Input{Base: main, Main: main, Candidates: []Candidate{
			{Number: 1, Head: a}, {Number: 2, Head: b}, {Number: 3, Head: upper},
		}}, []int{1, 2, 3}, nil, ""},
		{"landed", Input{Base: squashB, Main: main, Landed: []Landed{{Number: 1, Head: a, Commit: squashA}, {Number: 2, Head: b, Commit: squashB}},
			Candidates: []Candidate{{Number: 3, Head: upperWithBothSquashes}}},
			nil, []string{"a", "b"}, ""},
		{"mixed", Input{Base: squashA, Main: main, Landed: []Landed{{Number: 1, Head: a, Commit: squashA}},
			Candidates: []Candidate{{Number: 2, Head: b}, {Number: 3, Head: upperWithSquashA}}},
			[]int{2}, []string{"a", "b"}, ""},
		{"newer main", Input{Base: newMain, Main: newMain, Candidates: []Candidate{
			{Number: 1, Head: a}, {Number: 2, Head: b}, {Number: 3, Head: upperWithMain},
			{Number: 4, Head: fresh, Rank: -1},
		}}, []int{4, 1, 2, 3}, nil, "independent edit"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			r := &repo{t: t, dir: r.dir, env: r.env}
			got, err := Plan(t.Context(), openRepo(t, r), test.in, Options{})
			if err != nil {
				t.Fatal(err)
			}
			if want := [][]int{test.want}; test.want == nil && len(got.Rounds) != 0 ||
				test.want != nil && !slices.EqualFunc(roundMembers(got), want, slices.Equal) {
				t.Fatalf("rounds %v, want %v", roundMembers(got), test.want)
			}
			if test.held != nil {
				assertHeldForSquash(t, got, 3, test.held...)
				return
			}
			for file, want := range map[string]string{"a": "a0", "b": "b0", "own": "upper"} {
				if content := r.git(nil, "", "cat-file", "-p", got.Chain.Tree+":"+file); content != want {
					t.Errorf("%s: got %q, want approved content %q", file, content, want)
				}
			}
			if test.fresh != "" {
				if content := r.git(nil, "", "cat-file", "-p", got.Chain.Tree+":fresh"); content != test.fresh {
					t.Errorf("fresh: got %q, want %q", content, test.fresh)
				}
			}
		})
	}
}

// #4 holds its landed lower layer #1 and that layer's later amendment #2, and changes src/f
// again. Its squash onto the default branch merges over its fork from it, where the landed src/f
// and #4's conflict: #4 waits for the base to land.
func TestALandedStackLayerWaitsForTheBaseToLand(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	main := r.commit(map[string]*string{"src/f": new("main\n")})
	lo := r.commit(map[string]*string{"src/f": new("lower\n")}, main)
	mid := r.commit(map[string]*string{"src/f": new("amended\n")}, lo)
	c1 := r.squash(lo, main)
	c2 := r.squash(mid, c1)
	c3 := r.commit(map[string]*string{"src/g": new("keep me\n")}, c2)
	upper := r.commit(map[string]*string{"src/f": new("upper\n")}, lo, c2)
	got, err := Plan(t.Context(), openRepo(t, r), Input{Main: main, Base: c3, DefaultBranch: "main",
		Landed:     []Landed{{Number: 1, Head: lo, HeadBranch: "lower", Commit: c1}, {Number: 2, Head: mid, Commit: c2}},
		Candidates: []Candidate{{Number: 4, Head: upper, BaseBranch: "lower"}},
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	assertHeldForSquash(t, got, 4, "src/f")
}

func TestAStackLayerDoesNotRestoreAChangeRevertedAfterItsSyntheticFork(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	main := r.commit(map[string]*string{"f": new("main\n")})
	pre := r.commit(map[string]*string{"unrelated": new("first\n")}, main)
	c1 := r.squash(pre, main)
	lower := r.commit(map[string]*string{"f": new("lower\n")}, main)
	c2 := r.commit(map[string]*string{"f": new("lower\n")}, c1)
	revert := r.commit(map[string]*string{"f": new("main\n"), "z": new("show advance\n")}, lower)
	c3 := r.commit(map[string]*string{"f": new("main\n"), "z": new("show advance\n")}, c2)
	combined := r.commit(map[string]*string{"unrelated": new("first\n")}, lower, c1)
	upper := r.commit(map[string]*string{"own": new("approved\n")}, combined)
	git := openRepo(t, r)
	in := Input{Main: main, Base: c3, DefaultBranch: "main",
		Landed: []Landed{
			{Number: 1, Head: pre, Commit: c1}, {Number: 2, Head: lower, HeadBranch: "lower", Commit: c2},
			{Number: 3, Head: revert, Commit: c3},
		},
		Candidates: []Candidate{{Number: 4, Head: upper, BaseBranch: "lower"}},
	}
	got, err := Plan(t.Context(), git, in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	assertNeedsCurrentBase(t, got, 4, 2, c3)
	in.Candidates[0].Head = r.commit(map[string]*string{"own": new("approved\n")}, c3, upper)
	got, err = Plan(t.Context(), git, in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if s := statusOf(t, got, 4); s.Class != ClassRound1 {
		t.Fatalf("status %+v; want a clean merge", s)
	}
	for file, want := range map[string]string{"f": "main", "z": "show advance", "own": "approved"} {
		if content := r.git(nil, "", "cat-file", "-p", got.Chain.Tree+":"+file); content != want {
			t.Errorf("%s: got %q, want %q", file, content, want)
		}
	}
}

func TestProbeCanFetchMissingBlobsFromALocalPromisor(t *testing.T) {
	t.Parallel()
	origin := newRepo(t)
	root := origin.commit(map[string]*string{"f": new(lines)})
	main := origin.commit(map[string]*string{"f": new(strings.Replace(lines, "one", "MAIN", 1))}, root)
	head := origin.commit(map[string]*string{"f": new(strings.Replace(lines, "ten", "HEAD", 1))}, root)
	origin.git(nil, "", "update-ref", "refs/heads/main", main)
	origin.git(nil, "", "update-ref", "refs/heads/candidate", head)
	origin.git(nil, "", "config", "uploadpack.allowFilter", "true")
	for _, mode := range []string{"local config", "included config"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			clone := &repo{t: t, dir: t.TempDir(), env: origin.env}
			clone.git(nil, "", "clone", "--quiet", "--no-checkout", "--filter=blob:none", "file://"+origin.dir, ".")
			if mode == "included config" {
				config := filepath.Join(clone.dir, ".git", "promisor.conf")
				for _, field := range []string{"url", "promisor", "partialclonefilter"} {
					key := "remote.origin." + field
					value := clone.git(nil, "", "config", "--local", "--get", key)
					clone.git(nil, "", "config", "--file", config, key, value)
				}
				clone.git(nil, "", "config", "--local", "--remove-section", "remote.origin")
				clone.git(nil, "", "config", "--local", "include.path", "promisor.conf")
				if value := clone.git(nil, "", "config", "--local", "--includes", "--get", "remote.origin.promisor"); value != "true" {
					t.Fatalf("included remote.origin.promisor is %q, want true", value)
				}
			}
			blob := origin.git(nil, "", "rev-parse", root+":f")
			cmd := exec.Command("git", "cat-file", "--batch-check")
			cmd.Dir = clone.dir
			cmd.Env = append(slices.Clone(clone.env), "GIT_NO_LAZY_FETCH=1")
			cmd.Stdin = strings.NewReader(blob + "\n" + root + "\n")
			out, err := cmd.Output()
			if err != nil || !strings.HasPrefix(string(out), blob+" missing\n"+root+" commit ") {
				t.Fatalf("blobless control returned %q, %v; want missing blob and present commit", out, err)
			}
			got, err := Plan(t.Context(), openRepo(t, clone), Input{Main: main, Base: main, Candidates: []Candidate{{Number: 1, Head: head}}}, Options{})
			if err != nil {
				t.Fatal(err)
			}
			if s := statusOf(t, got, 1); s.Class != ClassRound1 {
				t.Fatalf("status %+v; want the candidate to merge in the partial clone", s)
			}
			want := strings.TrimSpace(strings.NewReplacer("one", "MAIN", "ten", "HEAD").Replace(lines))
			if content := clone.git(nil, "", "cat-file", "-p", got.Chain.Tree+":f"); content != want {
				t.Errorf("merged file %q, want %q", content, want)
			}
		})
	}
}

func TestRepairInsertsACandidateBeforeANewerMigrationEvenWhenAppendConflicts(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	main := r.commit(map[string]*string{"f": new("main\n")})
	lower := r.commit(map[string]*string{"f": new("common\n")}, main)
	const older = "migrations/20250101000001_independent.sql"
	const newer = "migrations/20250101000002_upper.sql"
	upper := r.commit(map[string]*string{"f": new("upper\n"), newer: new("newer\n")}, lower)
	independent := r.commit(map[string]*string{"f": new("common\n"), older: new("older\n")}, main)
	got, err := Plan(t.Context(), openRepo(t, r), Input{Main: main, Base: main, Candidates: []Candidate{
		{Number: 1, Head: lower, Rank: 1}, {Number: 2, Head: upper, Rank: 2},
		{Number: 3, Head: independent, Rank: 3},
	}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Rounds) != 1 || !slices.Equal(got.Rounds[0].Members, []int{1, 3, 2}) {
		t.Fatalf("rounds %v; want migration order [1 3 2]", roundMembers(got))
	}
	for file, want := range map[string]string{"f": "upper", older: "older", newer: "newer"} {
		if content := r.git(nil, "", "cat-file", "-p", got.Chain.Tree+":"+file); content != want {
			t.Errorf("%s: got %q, want %q", file, content, want)
		}
	}
}

func TestARequiredCandidatesPredecessorLandsFirst(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	main := r.commit(map[string]*string{"dir/a": new("a\n"), "dir/b": new("b\n")})
	a := r.commit(map[string]*string{"dir/a": nil, "new/a": new("a\n")}, main)
	b := r.commit(map[string]*string{"dir/b": nil, "new/b": new("b\n")}, main)
	c := r.commit(map[string]*string{"dir/c": new("c\n")}, main)
	got, err := Plan(t.Context(), openRepo(t, r), Input{Main: main, Base: main, Candidates: []Candidate{
		{Number: 1, Head: a, Rank: 1},
		{Number: 2, Head: b, Rank: 2},
		{Number: 3, Head: c, Rank: 3, After: []int{2}, Required: true},
	}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if round := got.Rounds[0].Members; len(round) < 2 || !slices.Equal(round[:2], []int{2, 3}) {
		t.Fatalf("rounds %v; want required #3 and its dependency #2 first", roundMembers(got))
	}
}

func TestAChainMoveTakesTheNextRoundOverAHigherRankLeftover(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	main := r.commit(map[string]*string{"dir/a": new("a\n"), "dir/b": new("b\n"), "shared": new(lines)})
	a := r.commit(map[string]*string{"dir/a": nil, "new/a": new("a\n"), "shared": new(strings.Replace(lines, "one", "A", 1))}, main)
	b := r.commit(map[string]*string{"dir/b": nil, "new/b": new("b\n"), "shared": new(strings.Replace(lines, "five", "B", 1))}, main)
	c := r.commit(map[string]*string{"dir/c": new("c\n"), "shared": new(strings.Replace(lines, "ten", "C", 1))}, main)
	d := r.commit(map[string]*string{"shared": new(strings.NewReplacer("one", "D one", "ten", "D ten").Replace(lines))}, main)
	got, err := Plan(t.Context(), openRepo(t, r), Input{Main: main, Base: main, Candidates: []Candidate{
		{Number: 11, Head: a, Rank: 1}, {Number: 12, Head: b, Rank: 2},
		{Number: 13, Head: c, Rank: 4}, {Number: 14, Head: d, Rank: 3},
	}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if want := [][]int{{11, 12}, {13}, {14}}; !slices.EqualFunc(roundMembers(got), want, slices.Equal) || len(got.Moved) != 1 || got.Moved[0].Number != 13 {
		t.Fatalf("rounds %v, moved %+v; want %v with #13 moved", roundMembers(got), got.Moved, want)
	}
}

// #5 sits on its lower layers' landed squashes. Where its f is the base's, the squash keeps it and
// #5 rides with it; where #5 changes f again after the landed amendment, its squash onto the
// default branch conflicts there, and #5 waits for the base to land.
func TestAStackedSquashInTheSharedForkIsNotFoldedAgain(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, change, want string
		rides              bool
	}{
		{"revert", "main\n", "second\n", true},
		{"amend", "amended\n", "upper\n", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			r := newRepo(t)
			main := r.commit(map[string]*string{"f": new("main\n")})
			a := r.commit(map[string]*string{"f": new("first\n")}, main)
			b := r.commit(map[string]*string{"f": new("second\n")}, a)
			follow := r.commit(map[string]*string{"f": &test.change}, b)
			s1 := r.squash(a, main)
			s2 := r.squash(b, s1)
			s3 := r.squash(follow, s2)
			later := r.commit(map[string]*string{"z": new("keep\n")}, main)
			s4 := r.commit(map[string]*string{"z": new("keep\n")}, s3)
			upper := r.commit(map[string]*string{"f": &test.want, "own": new("approved\n")}, b, s3)
			got, err := Plan(t.Context(), openRepo(t, r), Input{Main: main, Base: s4, DefaultBranch: "main",
				Landed: []Landed{
					{Number: 1, Head: a, Commit: s1}, {Number: 2, Head: b, HeadBranch: "lower", Commit: s2},
					{Number: 3, Head: follow, Commit: s3}, {Number: 4, Head: later, Commit: s4},
				},
				Candidates: []Candidate{{Number: 5, Head: upper, BaseBranch: "lower"}},
			}, Options{})
			if err != nil {
				t.Fatal(err)
			}
			if !test.rides {
				assertHeldForSquash(t, got, 5, "f")
				return
			}
			if s := statusOf(t, got, 5); s.Class != ClassRound1 {
				t.Fatalf("status %+v, want #5 in round 1", s)
			}
			for file, want := range map[string]string{"f": strings.TrimSpace(test.want), "z": "keep", "own": "approved"} {
				if content := r.git(nil, "", "cat-file", "-p", got.Chain.Tree+":"+file); content != want {
					t.Errorf("%s: got %q, want approved content %q", file, content, want)
				}
			}
		})
	}
}

func TestAnUnrelatedNoOpSquashDoesNotHideALaterLowerLayer(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	const original = "line 1\nline 2\nline 3\nline 4\nline 5\nline 6\nline 7\nline 8\nline 9\nline 10\nline 11\nline 12\nline 13\n"
	lowerText := strings.Replace(original, "line 2\n", "lower\n", 1)
	afterRevert := strings.Replace(original, "line 11\n", "independent\n", 1)
	main := r.commit(map[string]*string{"f": new(original)})
	temp := r.commit(map[string]*string{"f": &lowerText, "other": new("keep\n")}, main)
	duplicate := r.git(nil, "", "commit-tree", temp+"^{tree}", "-p", main, "-m", "different approved head")
	lower := r.commit(map[string]*string{"f": &lowerText}, main)
	undoTemp := r.commit(map[string]*string{"f": new(original)}, temp)
	undoLower := r.commit(map[string]*string{"f": &afterRevert}, lower)
	s1 := r.squash(temp, main)
	s2 := r.squash(duplicate, s1)
	s3 := r.squash(undoTemp, s2)
	s4 := r.commit(map[string]*string{"f": &lowerText}, s3)
	s5 := r.commit(map[string]*string{"f": &afterRevert}, s4)
	combined := r.commit(map[string]*string{"other": new("keep\n")}, lower, s3)
	upper := r.commit(map[string]*string{"own": new("approved\n")}, combined)
	git := openRepo(t, r)
	in := Input{Main: main, Base: s5, DefaultBranch: "main",
		Landed: []Landed{
			{Number: 1, Head: temp, Commit: s1}, {Number: 2, Head: duplicate, Commit: s2}, {Number: 3, Head: undoTemp, Commit: s3},
			{Number: 4, Head: lower, HeadBranch: "lower", Commit: s4}, {Number: 5, Head: undoLower, Commit: s5},
		},
		Candidates: []Candidate{{Number: 6, Head: upper, BaseBranch: "lower"}},
	}
	got, err := Plan(t.Context(), git, in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	assertNeedsCurrentBase(t, got, 6, 4, s5)
	in.Candidates[0].Head = r.commit(map[string]*string{"own": new("approved\n")}, s5, upper)
	got, err = Plan(t.Context(), git, in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if s := statusOf(t, got, 6); s.Class != ClassRound1 {
		t.Fatalf("status %+v, want #6 in round 1", s)
	}
	for file, want := range map[string]string{"f": strings.TrimSpace(afterRevert), "other": "keep", "own": "approved"} {
		if content := r.git(nil, "", "cat-file", "-p", got.Chain.Tree+":"+file); content != want {
			t.Errorf("%s: got %q, want %q", file, content, want)
		}
	}
}

func assertNeedsCurrentBase(t *testing.T, got Grouping, upper, lower int, base string) {
	t.Helper()
	s := statusOf(t, got, upper)
	if s.Round != 0 || s.Class != ClassBaseConflict || s.Do != DoMergeBase || !slices.Equal(s.Members, []int{lower}) ||
		len(s.Files) != 0 || !strings.Contains(s.Reason, fmt.Sprintf("does not hold #%d's squash", lower)) ||
		!strings.Contains(s.Reason, "merge the current base") {
		t.Errorf("status %+v, want a request for #%d to merge the base because it lacks #%d's squash", s, upper, lower)
	}
	if len(got.Rounds) != 0 || len(got.Chain.Links) != 0 || got.Chain.Head != base {
		t.Errorf("rounds %+v and chain %+v, want no riders and the unchanged base %s", got.Rounds, got.Chain, base)
	}
}

func TestAMixedUpperMustMergeTheBaseAfterItsLowerLands(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	root := r.commit(map[string]*string{"f": new("main\n")})
	a0 := r.commit(map[string]*string{"f": new("temporary\n")}, root)
	a1 := r.commit(map[string]*string{"f": new("main\n"), "a": new("keep\n")}, a0)
	s1 := r.squash(a1, root)
	b := r.commit(map[string]*string{"b": new("keep\n")}, a0)
	s2 := r.commit(map[string]*string{"b": new("keep\n")}, s1)
	integration := r.commit(map[string]*string{"f": new("main\n"), "a": new("keep\n")}, b, s1)
	upper := r.commit(map[string]*string{"f": new("temporary\n"), "own": new("approved\n")}, integration)
	updated := r.commit(nil, upper, s2)
	a := Landed{Number: 1, Head: a1, HeadBranch: "A", Commit: s1}
	lower := Landed{Number: 2, Head: b, HeadBranch: "B", Commit: s2}
	candidate := Candidate{Number: 3, Head: upper, BaseBranch: "B"}
	git := openRepo(t, r)
	before, err := Plan(t.Context(), git, Input{Main: s1, Base: s1, DefaultBranch: "main", Landed: []Landed{a},
		Candidates: []Candidate{{Number: 2, Head: b, HeadBranch: "B", BaseBranch: "A"}, candidate},
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	assertNeedsCurrentBase(t, before, 2, 1, s1)
	if s := statusOf(t, before, 3); s.Class != ClassBaseConflict || s.Do != DoMergeMain || !slices.Equal(s.Members, []int{2}) ||
		!strings.Contains(s.Reason, "once #2 has landed on the default branch, merge the default branch") || strings.Contains(s.Reason, "branch B") {
		t.Errorf("status %+v, want #3 to merge the default branch once #2 has landed on it, not its branch", s)
	}
	want := r.git(nil, "", "rev-parse", r.commit(map[string]*string{"f": new("temporary\n"), "own": new("approved\n")}, s2)+"^{tree}")
	for _, test := range []struct {
		name string
		main string
	}{{"default", s2}, {"synthetic", s1}} {
		t.Run(test.name, func(t *testing.T) {
			in := Input{Main: test.main, Base: s2, DefaultBranch: "main", Landed: []Landed{a, lower}, Candidates: []Candidate{candidate}}
			got, err := Plan(t.Context(), git, in, Options{})
			if err != nil {
				t.Fatal(err)
			}
			assertNeedsCurrentBase(t, got, 3, 2, s2)

			in.Candidates[0].Head = updated
			got, err = Plan(t.Context(), git, in, Options{})
			if err != nil {
				t.Fatal(err)
			}
			if s := statusOf(t, got, 3); s.Class != ClassRound1 || len(got.Chain.Links) != 1 || got.Chain.Tree != want {
				t.Errorf("status %+v, chain %+v; want only #3 with tree %s after it merges the base", s, got.Chain, want)
			}
		})
	}
}

func TestASharedForkBetweenTwoLandedStackLayersRequiresTheCurrentBase(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	main := r.commit(map[string]*string{"f": new("main\n")})
	a := r.commit(map[string]*string{"f": new("first\n")}, main)
	b := r.commit(map[string]*string{"f": new("main\n"), "b-marker": new("B\n")}, a)
	other := r.commit(map[string]*string{"other": new("keep\n")}, main)
	s1 := r.squash(a, main)
	s2 := r.squash(b, s1)
	s3 := r.commit(map[string]*string{"other": new("keep\n")}, s2)
	upper := r.commit(map[string]*string{"f": new("first\n"), "own": new("approved\n")}, b, s1)
	child := r.commit(map[string]*string{"child": new("must wait\n")}, upper)
	in := Input{Main: main, Base: s3, DefaultBranch: "main",
		Landed: []Landed{
			{Number: 1, Head: a, HeadBranch: "A", Commit: s1},
			{Number: 2, Head: b, HeadBranch: "B", Commit: s2},
			{Number: 3, Head: other, Commit: s3},
		},
		Candidates: []Candidate{
			{Number: 4, Head: upper, BaseBranch: "B"},
			{Number: 5, Head: child},
		},
	}
	git := openRepo(t, r)
	got, err := Plan(t.Context(), git, in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	assertNeedsCurrentBase(t, got, 4, 2, s3)
	assertMixedStackRefusal(t, got, 5, 4, 2)
	in.Main = s1
	got, err = Plan(t.Context(), git, in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	assertNeedsCurrentBase(t, got, 4, 2, s3)
	in.Main = main
	in.Candidates = in.Candidates[:1]
	in.Candidates[0].Head = r.commit(map[string]*string{"f": new("first\n"), "own": new("approved\n")}, s3, upper)
	got, err = Plan(t.Context(), git, in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if s := statusOf(t, got, 4); s.Class != ClassRound1 {
		t.Fatalf("status %+v after the owner merged the current base, want #4 in round 1", s)
	}
	for file, want := range map[string]string{"f": "first", "b-marker": "B", "other": "keep", "own": "approved"} {
		if content := r.git(nil, "", "cat-file", "-p", got.Chain.Tree+":"+file); content != want {
			t.Errorf("%s: got %q, want %q", file, content, want)
		}
	}
}

func TestAnySquashOfTheSameApprovedHeadCanRepresentItInTheSharedFork(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	main := r.commit(map[string]*string{"f": new("main\n")})
	head := r.commit(map[string]*string{"f": new("lower\n")}, main)
	undo := r.commit(map[string]*string{"f": new("main\n")}, head)
	undoWithOther := r.commit(map[string]*string{"f": new("main\n"), "z": new("keep\n")}, head)
	s1 := r.squash(head, main)
	s2 := r.squash(undo, s1)
	s3 := r.squash(head, s2)
	s4 := r.squash(undoWithOther, s3)
	upper := r.commit(map[string]*string{"f": new("lower\n"), "own": new("approved\n")}, head, s2)
	git := openRepo(t, r)
	for _, branch := range []string{"main", "later"} {
		t.Run(branch, func(t *testing.T) {
			t.Parallel()
			r := &repo{t: t, dir: r.dir, env: r.env}
			got, err := Plan(t.Context(), git, Input{Main: main, Base: s4, DefaultBranch: "main",
				Landed: []Landed{
					{Number: 3, Head: head, HeadBranch: "earlier", Commit: s1}, {Number: 2, Head: undo, Commit: s2},
					{Number: 1, Head: head, HeadBranch: "later", Commit: s3}, {Number: 4, Head: undoWithOther, Commit: s4},
				},
				Candidates: []Candidate{{Number: 5, Head: upper, BaseBranch: branch}},
			}, Options{})
			if err != nil {
				t.Fatal(err)
			}
			if s := statusOf(t, got, 5); s.Class != ClassRound1 {
				t.Fatalf("status %+v; want #5 to ride because its fork contains the earlier squash", s)
			}
			for file, want := range map[string]string{"f": "lower", "z": "keep", "own": "approved"} {
				if content := r.git(nil, "", "cat-file", "-p", got.Chain.Tree+":"+file); content != want {
					t.Errorf("%s: got %q, want %q", file, content, want)
				}
			}
		})
	}
}

func TestAnUpperLayerKeepsItsRestorationAfterMainRevertedALandedLower(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	root := r.commit(map[string]*string{"f": new("main\n")})
	lower := r.commit(map[string]*string{"f": new("lower\n")}, root)
	squash := r.squash(lower, root)
	undo := r.commit(map[string]*string{"f": new("main\n"), "audit": new("reverted\n")}, lower)
	main := r.squash(undo, squash)
	synthetic := r.commit(map[string]*string{"z": new("keep\n")}, main)
	active := r.commit(map[string]*string{"middle": new("active\n"), "f": new("main\n"), "audit": new("reverted\n")}, lower, main)
	landed := []Landed{{Number: 1, Head: lower, HeadBranch: "lower", Commit: squash}, {Number: 8, Head: undo, Commit: main}}
	git := openRepo(t, r)

	for _, test := range []struct {
		name  string
		base  string
		mixed bool
	}{
		{"default", main, false},
		{"synthetic", synthetic, false},
		{"default with an active lower", main, true},
		{"synthetic with an active lower", synthetic, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			parent, branch := lower, "lower"
			additions := map[string]*string{"f": new("lower\n"), "own": new("approved\n")}
			var candidates []Candidate
			wantMembers := []int{3}
			if test.mixed {
				parent, branch = active, "middle"
				candidates = append(candidates, Candidate{Number: 2, Head: active, BaseBranch: "lower", HeadBranch: branch})
				additions = map[string]*string{"middle": new("active\n")}
				wantMembers = []int{2}
			}
			adopted := r.commit(map[string]*string{"f": new("main\n"), "audit": new("reverted\n")}, parent, main)
			upper := r.commit(map[string]*string{"f": new("lower\n"), "own": new("approved\n")}, adopted)
			candidates = append(candidates, Candidate{Number: 3, Head: upper, BaseBranch: branch})
			got, err := Plan(t.Context(), git, Input{Main: main, Base: test.base, DefaultBranch: "main", Landed: landed, Candidates: candidates}, Options{})
			if err != nil {
				t.Fatal(err)
			}
			if test.mixed {
				assertMixedStackRefusal(t, got, 3, 2, 1)
			}
			if len(got.Rounds) != 1 || !slices.Equal(got.Rounds[0].Members, wantMembers) {
				t.Fatalf("rounds %v, want %v", roundMembers(got), wantMembers)
			}
			want := r.git(nil, "", "rev-parse", r.commit(additions, test.base)+"^{tree}")
			if got.Chain.Tree != want {
				t.Errorf("tree %s (f=%q), want %s with only the admitted changes", got.Chain.Tree, r.git(nil, "", "cat-file", "-p", got.Chain.Tree+":f"), want)
			}
		})
	}
}

// #3, on the active #2, holds the landed #1, which reverted #2's f. The planner folds #2 in below
// #3 and tests the revert, but #3's squash onto the default branch, after #2's, merges over their
// fork from it, where the revert is no change: #3 waits for the base to land, and #2 rides.
func TestASyntheticForkStillFoldsAnActiveAncestorOfALandedHead(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	main := r.commit(map[string]*string{"f": new("main\n")})
	head := r.commit(map[string]*string{"f": new("lower\n")}, main)
	undo := r.commit(map[string]*string{"f": new("main\n"), "z": new("keep\n")}, head)
	squash := r.squash(undo, main)
	upper := r.commit(map[string]*string{"own": new("approved\n")}, undo, squash)
	got, err := Plan(t.Context(), openRepo(t, r), Input{Main: main, Base: squash, DefaultBranch: "main",
		Landed: []Landed{{Number: 1, Head: undo, Commit: squash}},
		Candidates: []Candidate{
			{Number: 2, Head: head, HeadBranch: "active"},
			{Number: 3, Head: upper, BaseBranch: "active"},
		},
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Rounds) != 1 || !slices.Equal(got.Rounds[0].Members, []int{2}) {
		t.Fatalf("rounds %v, want only the active lower to ride", roundMembers(got))
	}
	assertHeldForSquash(t, got, 3, "f")
}

// #2 is active on the landed #1 and reverts #1's f; #3 is on #2. #3 is refused as a mixed stack,
// and #2's squash onto the default branch merges over its fork from it, where the revert is no
// change, so #2 waits for the base to land too.
func TestAnActiveLowerOnALandedHeadWaitsForTheBaseToLand(t *testing.T) {
	t.Parallel()
	for _, shape := range []string{"branches", "held heads"} {
		t.Run(shape, func(t *testing.T) {
			t.Parallel()
			r := newRepo(t)
			main := r.commit(map[string]*string{"f": new("main\n")})
			a := r.commit(map[string]*string{"f": new("first\n")}, main)
			other := r.commit(map[string]*string{"other": new("keep\n")}, main)
			s1 := r.squash(a, main)
			b := r.commit(map[string]*string{"f": new("main\n"), "b-marker": new("B\n")}, a, s1)
			base := r.commit(map[string]*string{"other": new("keep\n")}, s1)
			c := r.commit(map[string]*string{"f": new("first\n"), "own": new("approved\n")}, b, s1)
			in := Input{Main: main, Base: base, DefaultBranch: "main",
				Landed: []Landed{{Number: 1, Head: a, HeadBranch: "A", Commit: s1}, {Number: 9, Head: other, Commit: base}},
				Candidates: []Candidate{
					{Number: 3, Head: c, Rank: 1},
					{Number: 2, Head: b, Rank: 2, HeadBranch: "B"},
				},
			}
			if shape == "branches" {
				in.Candidates[0].BaseBranch, in.Candidates[1].BaseBranch = "B", "A"
			}
			git := openRepo(t, r)
			got, err := Plan(t.Context(), git, in, Options{Workers: 2})
			if err != nil {
				t.Fatal(err)
			}
			assertMixedStackRefusal(t, got, 3, 2, 1)
			assertHeldForSquash(t, got, 2, "f")
			if len(got.Rounds) != 0 || len(got.Chain.Links) != 0 {
				t.Fatalf("rounds %v, want none", roundMembers(got))
			}
		})
	}
}

func TestAnUpperLayerAboveAnActiveLayerOnALandedBranchMustWait(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	root := r.commit(map[string]*string{"f": new("main\n")})
	d := r.commit(map[string]*string{"d": new("keep\n")}, root)
	sd := r.squash(d, root)
	a0 := r.commit(map[string]*string{"f": new("temporary\n")}, root)
	a1 := r.commit(map[string]*string{"f": new("main\n"), "a": new("keep\n")}, a0)
	main := r.commit(map[string]*string{"a": new("keep\n")}, sd)
	b := r.commit(map[string]*string{"b": new("keep\n")}, a0)
	merged := r.commit(map[string]*string{"d": new("keep\n")}, b, d, sd)
	upper := r.commit(map[string]*string{"own": new("approved\n")}, merged)
	child := r.commit(map[string]*string{"child": new("later\n")}, upper)
	git := openRepo(t, r)
	for _, branch := range []string{"B", "main"} {
		t.Run(branch, func(t *testing.T) {
			got, err := Plan(t.Context(), git, Input{Main: main, Base: main, DefaultBranch: "main",
				Landed: []Landed{{Number: 1, Head: d, Commit: sd}, {Number: 2, Head: a1, HeadBranch: "A", Commit: main}},
				Candidates: []Candidate{
					{Number: 3, Head: b, BaseBranch: "A", HeadBranch: "B"}, {Number: 4, Head: upper, BaseBranch: branch},
					{Number: 5, Head: child},
				},
			}, Options{})
			if err != nil {
				t.Fatal(err)
			}
			assertNeedsCurrentBase(t, got, 3, 2, main)
			assertMixedStackRefusal(t, got, 4, 3, 2)
			assertMixedStackRefusal(t, got, 5, 3, 2)
		})
	}
}

func assertMixedStackRefusal(t *testing.T, got Grouping, upper, active, landed int) {
	t.Helper()
	s := statusOf(t, got, upper)
	if s.Round != 0 || s.Class != ClassBaseConflict || s.Do != DoMergeMain ||
		!slices.Equal(s.Members, []int{active}) || len(s.Files) != 0 ||
		!strings.Contains(s.Reason, fmt.Sprintf("lower layer #%d is itself on landed #%d", active, landed)) ||
		!strings.Contains(s.Reason, fmt.Sprintf("once #%d has landed on the default branch, merge the default branch", active)) {
		t.Errorf("status %+v, want #%d to merge the default branch once #%d has landed on it", s, upper, active)
	}
}

// #2 holds #1's head and #3 holds #2's, each changing f again. Over the synthetic base #1 rides,
// but #2's squash onto the default branch after #1's merges over their fork from it, where #1's f
// and #2's conflict: #2 waits for the base to land, and #3 waits for #2.
func TestSyntheticFoldAppliesEveryActiveAncestorBeforeItsDescendants(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	main := r.commit(map[string]*string{"f": new("main\n")})
	a := r.commit(map[string]*string{"f": new("first\n")}, main)
	b := r.commit(map[string]*string{"f": new("second\n")}, a)
	other := r.commit(map[string]*string{"other": new("keep\n")}, main)
	base := r.squash(other, main)
	c := r.commit(map[string]*string{"f": new("main\n"), "own": new("approved\n"), "other": new("keep\n")}, b, base)
	got, err := Plan(t.Context(), openRepo(t, r), Input{Main: main, Base: base, Candidates: []Candidate{
		{Number: 3, Head: c}, {Number: 2, Head: b}, {Number: 1, Head: a},
	}}, Options{Workers: 3})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Rounds) != 1 || !slices.Equal(got.Rounds[0].Members, []int{1}) {
		t.Fatalf("rounds %v, want only #1", roundMembers(got))
	}
	assertHeldForSquash(t, got, 2, "f")
	if s := statusOf(t, got, 3); s.Class != ClassWaits || !slices.Equal(s.Members, []int{2}) {
		t.Errorf("#3 stands %+v, want it to wait for #2", s)
	}
}

func TestHistoricalActiveLowerUsesItsOwnForkOnlyOnTheFirstRun(t *testing.T) {
	t.Parallel()
	for _, shape := range []string{"first run", "branch layer", "held-head layer", "no shared chain"} {
		t.Run(shape, func(t *testing.T) {
			t.Parallel()
			r := newRepo(t)
			main := r.commit(map[string]*string{"f": new("main\n"), "x": new("original\n")})
			upstream := r.commit(map[string]*string{"x": new("shared\n")}, main)
			squash := r.squash(upstream, main)
			b0 := r.commit(map[string]*string{"f": new("lower\n")}, main)
			b1 := r.commit(map[string]*string{"x": new("shared\n"), "b": new("new lower change\n")}, b0, upstream, squash)
			upper := r.commit(map[string]*string{"own": new("approved\n"), "x": new("original\n")}, b0, squash)
			in := Input{Base: squash, Main: main, DefaultBranch: "main", Candidates: []Candidate{
				{Number: 2, Head: b1, HeadBranch: "lower"},
				{Number: 3, Head: upper, BaseBranch: "lower"},
			}}
			if shape == "first run" {
				in.Main, in.Base = upstream, upstream
				in.Candidates[0].Head = r.commit(map[string]*string{"b": new("new lower change\n")}, b0)
				in.Candidates[1].Head = r.commit(map[string]*string{"own": new("approved\n")}, b0, upstream)
			} else {
				in.Landed = []Landed{{Number: 1, Head: upstream, HeadBranch: "first", Commit: squash}}
				if shape != "held-head layer" {
					in.Candidates[0].BaseBranch = "first"
				}
				if shape == "no shared chain" {
					in.Candidates[1].Head = r.commit(map[string]*string{"own": new("approved\n")}, b0)
				}
			}
			git := openRepo(t, r)
			got, err := Plan(t.Context(), git, in, Options{})
			if err != nil {
				t.Fatal(err)
			}
			wantMembers := []int{2, 3}
			if shape != "first run" {
				assertMixedStackRefusal(t, got, 3, 2, 1)
				if len(got.Rounds) != 1 || !slices.Equal(got.Rounds[0].Members, []int{2}) || len(got.Chain.Links) != 1 {
					t.Fatalf("rounds %v, chain %+v; want only #2 to ride", roundMembers(got), got.Chain)
				}
				if shape == "no shared chain" {
					return
				}
				in.Base = got.Chain.Head
				in.Landed = append(in.Landed, Landed{Number: 2, Head: b1, HeadBranch: "lower", Commit: in.Base})
				in.Candidates = in.Candidates[1:]
				in.Candidates[0].Head = r.commit(map[string]*string{"x": new("original\n"), "own": new("approved\n")}, in.Base, upper, b1)
				got, err = Plan(t.Context(), git, in, Options{})
				if err != nil {
					t.Fatal(err)
				}
				// The upper merged the chain head, which holds #2's x; its squash onto the
				// default branch merges over main, where its x is no change.
				assertHeldForSquash(t, got, 3, "x")
				if len(got.Rounds) != 0 {
					t.Fatalf("rounds %v, want none", roundMembers(got))
				}
				return
			}
			if len(got.Rounds) != 1 || !slices.Equal(got.Rounds[0].Members, wantMembers) {
				t.Fatalf("rounds %v, want %v", roundMembers(got), wantMembers)
			}
			for file, want := range map[string]string{"x": "original", "f": "lower", "b": "new lower change", "own": "approved"} {
				if content := r.git(nil, "", "cat-file", "-p", got.Chain.Tree+":"+file); content != want {
					t.Errorf("%s: got %q, want %q", file, content, want)
				}
			}
		})
	}
}

func TestHistoricalActiveLowerWithMultipleMainForksRequiresAnUpdate(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	root := r.commit(map[string]*string{"f": new("main\n")})
	left := r.commit(map[string]*string{"left": new("left\n")}, root)
	right := r.commit(map[string]*string{"right": new("right\n")}, root)
	old := r.commit(map[string]*string{"right": new("right\n"), "f": new("lower\n")}, left, right)
	upstreamA := r.commit(map[string]*string{"right": new("right\n"), "a": new("upstream A\n")}, left, right)
	upstreamB := r.commit(map[string]*string{"left": new("left\n")}, right, left)
	main := r.commit(map[string]*string{}, upstreamA, upstreamB)
	lower := r.commit(map[string]*string{"a": new("upstream A\n")}, old, upstreamA)
	upper := r.commit(map[string]*string{"own": new("approved\n")}, old, upstreamB)

	if forks := strings.Fields(r.git(nil, "", "merge-base", "--all", main, old)); len(forks) != 2 {
		t.Fatalf("historical fork points %v, want two", forks)
	}
	got, err := Plan(t.Context(), openRepo(t, r), Input{Base: main, Main: main, DefaultBranch: "main", Candidates: []Candidate{
		{Number: 2, Head: lower, HeadBranch: "lower"}, {Number: 3, Head: upper, BaseBranch: "lower"},
	}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	s := statusOf(t, got, 3)
	if s.Round != 0 || s.Class != ClassBaseConflict || s.Do != DoMergeBaseBranch || !slices.Equal(s.Members, []int{2}) ||
		!strings.Contains(s.Reason, "2 merge bases with the default branch") || !strings.Contains(s.Reason, "merge branch lower") {
		t.Errorf("status %+v, want #3 to merge branch lower", s)
	}
	if len(got.Rounds) != 1 || !slices.Equal(got.Rounds[0].Members, []int{2}) || len(got.Chain.Links) != 1 {
		t.Errorf("rounds %v, chain %+v; want only #2 to ride", roundMembers(got), got.Chain)
	}
}

// #2 sits on the squash of #1, which the landed #9 reverted in the base; #3 is on #2 from an older
// revision. #2's squash onto the default branch merges over main, where #1's x is #2's change, so
// it would restore what #9 reverted: #2 waits for the base to land, and #3 waits for #2.
func TestHistoricalActiveLowerOnSyntheticBaseRequiresAnUpdate(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	main := r.commit(map[string]*string{"f": new("main\n"), "x": new("original\n")})
	a := r.commit(map[string]*string{"x": new("shared\n")}, main)
	s0 := r.squash(a, main)
	b0 := r.commit(map[string]*string{"f": new("lower\n")}, s0)
	b1 := r.commit(map[string]*string{"b": new("keep B\n")}, b0)
	undo := r.commit(map[string]*string{"x": new("original\n")}, a)
	base := r.squash(undo, s0)
	merged := r.commit(map[string]*string{"x": new("original\n")}, b0, base)
	upper := r.commit(map[string]*string{"x": new("shared\n"), "own": new("approved\n")}, merged)

	got, err := Plan(t.Context(), openRepo(t, r), Input{Main: main, Base: base, DefaultBranch: "main",
		Landed: []Landed{{Number: 1, Head: a, Commit: s0}, {Number: 9, Head: undo, Commit: base}},
		Candidates: []Candidate{
			{Number: 2, Head: b1, BaseBranch: "main", HeadBranch: "B"},
			{Number: 3, Head: upper, BaseBranch: "B"},
		},
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	assertHeldForSquash(t, got, 2, "x")
	if s := statusOf(t, got, 3); s.Class != ClassWaits || !slices.Equal(s.Members, []int{2}) {
		t.Errorf("#3 stands %+v, want it to wait for #2", s)
	}
	if len(got.Rounds) != 0 || len(got.Chain.Links) != 0 {
		t.Errorf("rounds %v, chain %+v; want none", roundMembers(got), got.Chain)
	}
}

// #2 is on the landed #1 and shares two forks with the base, so it must merge the base once that
// has landed. Merging the chain instead does not let it ride: its squash onto the default branch
// still merges over its fork from that branch, where #1's f and #2's conflict.
func TestLandedStackWithMultipleChainForksRequiresTheCurrentBase(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	root := r.commit(map[string]*string{"f": new("main\n")})
	main := r.commit(map[string]*string{"main": new("keep\n")}, root)
	lower := r.commit(map[string]*string{"f": new("lower\n")}, root)
	stage := r.squash(lower, root)
	base := r.commit(map[string]*string{"main": new("keep\n"), "chain": new("keep\n")}, stage, main)
	upper := r.commit(map[string]*string{"f": new("upper\n"), "main": new("keep\n")}, lower, stage, main)
	if forks := strings.Fields(r.git(nil, "", "merge-base", "--all", base, upper)); len(forks) != 2 {
		t.Fatalf("chain fork points %v, want two", forks)
	}
	in := Input{Base: base, Main: main, DefaultBranch: "main",
		Landed:     []Landed{{Number: 1, Head: lower, HeadBranch: "lower", Commit: stage}},
		Candidates: []Candidate{{Number: 2, Head: upper, BaseBranch: "lower"}},
	}
	git := openRepo(t, r)
	got, err := Plan(t.Context(), git, in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	s := statusOf(t, got, 2)
	if s.Round != 0 || s.Class != ClassBaseConflict || s.Do != DoMergeBase || !slices.Equal(s.Members, []int{1}) ||
		!strings.Contains(s.Reason, "no single shared fork") || !strings.Contains(s.Reason, "merge the current base") {
		t.Errorf("status %+v, want #2 to merge the base before riding", s)
	}
	if len(got.Rounds) != 0 || len(got.Chain.Links) != 0 || got.Chain.Head != base {
		t.Errorf("rounds %v and chain %+v, want the unchanged base", roundMembers(got), got.Chain)
	}

	in.Candidates[0].Head = r.commit(map[string]*string{"f": new("upper\n")}, base, upper)
	got, err = Plan(t.Context(), git, in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	assertHeldForSquash(t, got, 2, "f")
}

func TestExplicitMainForkAvoidsAConflictFromMultipleChainForks(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	root := r.commit(map[string]*string{"f": new("root\n")})
	main := r.commit(map[string]*string{"f": new("main\n")}, root)
	oldStage := r.commit(map[string]*string{"f": new("old staging\n")}, root)
	oldChain := r.commit(map[string]*string{"f": new("chain resolution\n")}, oldStage, main)
	base := r.commit(map[string]*string{"base": new("keep\n")}, oldChain)
	head := r.commit(map[string]*string{"own": new("approved\n")}, main, oldStage)

	gotForks := strings.Fields(r.git(nil, "", "merge-base", "--all", base, head))
	wantForks := []string{main, oldStage}
	slices.Sort(gotForks)
	slices.Sort(wantForks)
	if !slices.Equal(gotForks, wantForks) {
		t.Fatalf("implicit forks %v, want the incomparable main and old staging commits %v", gotForks, wantForks)
	}
	assertImplicitMergeConflicts(t, r, base, head)
	assertExplicitPlanKeepsChainAndCandidate(t, r, main, base, head)
}

// #1 merged two commits the base reaches only through a later merge: another pull request's
// branch after it merged an earlier chain, and a newer chain's commit. Those two are its merge
// bases with the base, and git merges #1 over them. #2 is #1's merge with an edit of a of its own.
// A squash onto the default branch merges over the fork from that branch, which credits #1 with
// the chains' change of a, so #1 rides only where its squash makes the tree git's merge makes: not
// where the chain changed a again, which the squash conflicts in, nor where the chain reverted a,
// which the squash would restore. #2's squash conflicts in a in every case.
func TestACandidateWithSeveralSharedForksMergesOverThemAll(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		chain *string // the chain's a after the group, nil for no change
		rides bool
	}{
		{"the squash agrees", nil, true},
		{"the squash conflicts", new("a2\n"), false},
		{"the squash differs", new("a0\n"), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			r := newRepo(t)
			main := r.commit(map[string]*string{"a": new("a0\n"), "b": new("b0\n"), "e": new("e0\n")})
			earlier := r.commit(map[string]*string{"a": new("a1\n")}, main)
			branch := r.commit(map[string]*string{"e": new("e1\n")}, main)
			synced := r.commit(map[string]*string{"a": new("a1\n")}, branch, earlier)
			newer := r.commit(map[string]*string{"b": new("b1\n")}, earlier)
			base := r.commit(map[string]*string{"e": new("e1\n")}, newer, synced)
			if test.chain != nil {
				base = r.commit(map[string]*string{"a": test.chain}, base)
			}
			both := r.commit(map[string]*string{"b": new("b1\n")}, synced, newer)
			clean := r.commit(map[string]*string{"own": new("approved\n")}, both)
			conflicting := r.commit(map[string]*string{"a": new("a on #2\n")}, both)

			forks := strings.Fields(r.git(nil, "", "merge-base", "--all", base, clean))
			want := []string{synced, newer}
			slices.Sort(forks)
			slices.Sort(want)
			if !slices.Equal(forks, want) {
				t.Fatalf("#1's merge bases with the base are %v, want the synced branch and the newer chain commit %v", forks, want)
			}
			r.git(nil, "", "merge-tree", "--write-tree", base, clean)

			got, err := Plan(t.Context(), openRepo(t, r), Input{Main: main, Base: base,
				Candidates: []Candidate{{Number: 1, Head: clean}, {Number: 2, Head: conflicting}},
			}, Options{})
			if err != nil {
				t.Fatal(err)
			}
			if s := statusOf(t, got, 2); s.Class != ClassBaseConflict || !slices.Equal(s.Files, []string{"a"}) {
				t.Errorf("#2 stands %+v, want it held for a in its merge or its squash", s)
			}
			s := statusOf(t, got, 1)
			if !test.rides {
				if s.Class != ClassBaseConflict || s.Do != DoMergeBase || !slices.Equal(s.Files, []string{"a"}) || !strings.Contains(s.Reason, "squash") {
					t.Fatalf("#1 stands %+v, want it held for a squash that differs in a", s)
				}
				return
			}
			if s.Class != ClassRound1 {
				t.Fatalf("#1 stands %+v, want round 1 over its shared forks", s)
			}
			tree := r.git(nil, "", "rev-parse", r.commit(map[string]*string{"own": new("approved\n")}, base)+"^{tree}")
			if got.Chain.Tree != tree {
				t.Errorf("chain tree %s, want %s (the base with only #1's file added)", got.Chain.Tree, tree)
			}
		})
	}
}

// A candidate's revert across its shared forks is a change of its own. git's merge over the forks
// conflicts where the chain changed the same lines again, and a merge over the main fork, where the
// revert is no change, would drop it. In the first case the candidate reverts a, which its two
// shared forks agree on and the chain changed again. In the others it takes one fork's side of f,
// where the forks conflict with each other, and also keeps the main fork's q, which the other fork
// changed and the chain kept, or the main fork's a, which the other fork changed and the chain
// changed again; or it takes the other fork's side of f, where the chain took the main fork's.
// No candidate may ride with the chain's version.
func TestARevertAcrossSharedForksIsNotDropped(t *testing.T) {
	t.Parallel()
	assertConflict := func(t *testing.T, r *repo, main, base, head string, files []string) {
		t.Helper()
		cmd := exec.Command("git", "merge-tree", "--write-tree", "--merge-base="+main, "--", base, head)
		cmd.Dir, cmd.Env = r.dir, r.env
		if out, err := cmd.Output(); err != nil {
			t.Fatalf("git merge-tree over the main fork returned %v, %q; want the clean merge that drops the candidate's version", err, out)
		}
		got, err := Plan(t.Context(), openRepo(t, r), Input{Main: main, Base: base, Candidates: []Candidate{{Number: 1, Head: head}}}, Options{})
		if err != nil {
			t.Fatal(err)
		}
		if s := statusOf(t, got, 1); s.Class != ClassBaseConflict || !slices.Equal(s.Files, files) || len(got.Rounds) != 0 {
			t.Fatalf("#1 stands %+v with rounds %v, want a conflict with the base in %v", s, roundMembers(got), files)
		}
	}
	t.Run("on a file the forks agree on", func(t *testing.T) {
		t.Parallel()
		r := newRepo(t)
		main := r.commit(map[string]*string{"a": new("a0\n"), "b": new("b0\n"), "e": new("e0\n")})
		earlier := r.commit(map[string]*string{"a": new("a1\n")}, main)
		synced := r.commit(map[string]*string{"a": new("a1\n")}, r.commit(map[string]*string{"e": new("e1\n")}, main), earlier)
		newer := r.commit(map[string]*string{"b": new("b1\n")}, earlier)
		base := r.commit(map[string]*string{"a": new("a2\n"), "e": new("e1\n")}, newer, synced)
		head := r.commit(map[string]*string{"a": new("a0\n"), "b": new("b1\n")}, synced, newer)
		assertConflict(t, r, main, base, head, []string{"a"})
	})
	t.Run("beside a file the forks conflict in", func(t *testing.T) {
		t.Parallel()
		r := newRepo(t)
		root := r.commit(map[string]*string{"f": new("root\n"), "q": new("q0\n")})
		main := r.commit(map[string]*string{"f": new("main\n")}, root)
		oldStage := r.commit(map[string]*string{"f": new("old staging\n"), "q": new("q1\n")}, root)
		base := r.commit(map[string]*string{"f": new("chain resolution\n"), "base": new("keep\n")}, oldStage, main)
		head := r.commit(map[string]*string{"own": new("approved\n")}, main, oldStage)
		assertConflict(t, r, main, base, head, []string{"f"})
	})
	t.Run("on a file the forks agree on, beside one they conflict in", func(t *testing.T) {
		t.Parallel()
		r := newRepo(t)
		root := r.commit(map[string]*string{"f": new("root\n"), "a": new("a0\n")})
		main := r.commit(map[string]*string{"f": new("main\n")}, root)
		oldStage := r.commit(map[string]*string{"f": new("old staging\n"), "a": new("a1\n")}, root)
		base := r.commit(map[string]*string{"f": new("chain resolution\n"), "a": new("a2\n")}, oldStage, main)
		head := r.commit(map[string]*string{"own": new("approved\n")}, main, oldStage)
		assertConflict(t, r, main, base, head, []string{"a", "f"})
	})
	t.Run("on a file the forks conflict in, from the other fork", func(t *testing.T) {
		t.Parallel()
		r := newRepo(t)
		root := r.commit(map[string]*string{"f": new("root\n")})
		main := r.commit(map[string]*string{"f": new("main\n")}, root)
		oldStage := r.commit(map[string]*string{"f": new("old staging\n")}, root)
		base := r.commit(map[string]*string{"f": new("main\n"), "base": new("keep\n")}, oldStage, main)
		head := r.commit(map[string]*string{"f": new("old staging\n"), "own": new("approved\n")}, main, oldStage)
		assertConflict(t, r, main, base, head, []string{"f"})
	})
	t.Run("on a file the forks conflict in, edited after it joined them", func(t *testing.T) {
		t.Parallel()
		r := newRepo(t)
		root := r.commit(map[string]*string{"f": new("root\n")})
		main := r.commit(map[string]*string{"f": new("main\n")}, root)
		oldStage := r.commit(map[string]*string{"f": new("old staging\n")}, root)
		base := r.commit(map[string]*string{"f": new("chain resolution\n"), "base": new("keep\n")}, oldStage, main)
		joined := r.commit(map[string]*string{"f": new("old staging\n")}, main, oldStage)
		head := r.commit(map[string]*string{"f": new("main\n"), "own": new("approved\n")}, joined)
		assertConflict(t, r, main, base, head, []string{"f"})
	})
	for _, revertFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("on a file the forks conflict in, edited before a merge that keeps it, revert parent first %t", revertFirst), func(t *testing.T) {
			t.Parallel()
			r := newRepo(t)
			root := r.commit(map[string]*string{"f": new("root\n")})
			main := r.commit(map[string]*string{"f": new("main\n")}, root)
			oldStage := r.commit(map[string]*string{"f": new("old staging\n")}, root)
			base := r.commit(map[string]*string{"f": new("chain resolution\n")}, oldStage, main)
			joined := r.commit(map[string]*string{"f": new("old staging\n")}, main, oldStage)
			reverted := r.commit(map[string]*string{"f": new("main\n"), "own": new("approved\n")}, joined)
			sibling := r.commit(map[string]*string{"additional": new("sibling change\n")}, main)
			parents := []string{reverted, sibling}
			if !revertFirst {
				parents = []string{sibling, reverted}
			}
			head := r.commit(map[string]*string{"additional": new("sibling change\n"), "f": new("main\n"), "own": new("approved\n")}, parents...)
			edited, err := openRepo(t, r).Edited(t.Context(), head, []string{main, oldStage}, "f")
			if err != nil || !edited {
				t.Fatalf("Edited answered %t, %v; want the revert %s behind the merge that keeps f", edited, err, reverted)
			}
			assertConflict(t, r, main, base, head, []string{"f"})
		})
	}
}

// The candidate's own merge writes a version of the file neither parent has: other bytes, or the
// same bytes as one parent in another mode, under a path that may hold a newline. That merge is an
// edit, so git's conflict over the two forks stands.
func TestAMergeThatWritesItsOwnVersionIsAnEdit(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, path, earlier, mode string }{
		{"in its bytes", "f", "earlier main\n", "100644"},
		{"in its mode", "f", "main\n", "100755"},
		{"under a path with a newline", "f\nline", "earlier main\n", "100644"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			r := newRepo(t)
			root := r.commitEntry(test.path, "100644", "root\n")
			earlier := r.commitEntry(test.path, test.mode, test.earlier, root)
			main := r.commitEntry(test.path, "100644", "main\n", earlier)
			oldStage := r.commitEntry(test.path, "100644", "old staging\n", root)
			base := r.commitEntry(test.path, "100644", "chain resolution\n", oldStage, main)
			first := r.commit(nil, earlier, oldStage)
			second := r.commit(nil, oldStage, main)
			head := r.commitEntry(test.path, "100644", "main\n", first, second)
			if forks := strings.Fields(r.git(nil, "", "merge-base", "--all", base, head)); len(forks) != 2 {
				t.Fatalf("the head's merge bases with the base are %v, want two", forks)
			}
			git := openRepo(t, r)
			if edited, err := git.Edited(t.Context(), head, []string{main, oldStage}, test.path); err != nil || !edited {
				t.Fatalf("Edited answered %t, %v; want the head's own merge, which matches neither parent", edited, err)
			}
			got, err := Plan(t.Context(), git, Input{Main: main, Base: base, Candidates: []Candidate{{Number: 1, Head: head}}}, Options{})
			if err != nil {
				t.Fatal(err)
			}
			if s := statusOf(t, got, 1); s.Class != ClassBaseConflict || !slices.Equal(s.Files, []string{test.path}) || len(got.Rounds) != 0 {
				t.Fatalf("#1 stands %+v with rounds %v, want git's conflict in %q", s, roundMembers(got), test.path)
			}
		})
	}
}

// The default branch took a landed group as squash commits, the last with the tree the group's
// chain tested (oldStage), and the chain went on from that tested commit: the base holds the
// default branch's tree but not its tip. Merged over its fork from the default branch, a candidate
// on that tip conflicts in f, which the chain changed again. The planner lands the rounds on a
// bridge, the base's tree on the parents base and the tip, over which it merges cleanly.
func TestPlanBridgesAChainThatHoldsTheDefaultBranchTipsTree(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	root := r.commit(map[string]*string{"f": new("root\n")})
	oldStage := r.commit(map[string]*string{"f": new("staged edit\n")}, root)
	main := r.squash(oldStage, root)
	base := r.commit(map[string]*string{"f": new("chain resolution\n"), "base": new("keep\n")}, oldStage)
	head := r.commit(map[string]*string{"own": new("approved\n")}, main)

	stagingTree := r.git(nil, "", "rev-parse", oldStage+"^{tree}")
	if main == oldStage || r.git(nil, "", "rev-parse", main+"^{tree}") != stagingTree {
		t.Fatal("main and the old staging commit must be distinct commits with the same tree")
	}
	if got := r.git(nil, "", "merge-base", "--all", base, head); got != root {
		t.Fatalf("implicit base %s, want the root %s before the equivalent squash and staging changes", got, root)
	}
	assertImplicitMergeConflicts(t, r, base, head)
	got, err := Plan(t.Context(), openRepo(t, r), Input{Main: main, Base: base,
		Candidates: []Candidate{{Number: 1, Head: head}},
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if want := (Bridge{Commit: got.Base, From: base, Match: oldStage}); got.Bridge == nil || *got.Bridge != want {
		t.Errorf("bridge %+v, want %+v", got.Bridge, want)
	}
	if parents := strings.Fields(r.git(nil, "", "rev-list", "--parents", "-n", "1", got.Base)); !slices.Equal(parents, []string{got.Base, base, main}) {
		t.Errorf("the plan's base %s has the parents %v, want the given base %s and main %s", got.Base, parents[1:], base, main)
	}
	if tree := r.git(nil, "", "rev-parse", got.Base+"^{tree}"); tree != r.git(nil, "", "rev-parse", base+"^{tree}") {
		t.Errorf("the plan's base has the tree %s, want the given base's", tree)
	}
	if s := statusOf(t, got, 1); s.Class != ClassRound1 {
		t.Fatalf("#1 stands %+v, want round 1 over the bridge", s)
	}
	if want := r.git(nil, "", "rev-parse", r.commit(map[string]*string{"own": new("approved\n")}, base)+"^{tree}"); got.Chain.Tree != want {
		t.Errorf("chain tree %s, want %s (the base with only the approved file added)", got.Chain.Tree, want)
	}
	if fork := r.git(nil, "", "merge-base", main, got.Chain.Head); fork != main {
		t.Errorf("round 1's chain head %s does not hold main %s", got.Chain.Head, main)
	}
}

// A default branch tip whose tree no commit of the base's history has holds a change the chain
// never tested, which a bridge of the base's tree would drop: the planner refuses it.
func TestPlanRefusesAChainThatLacksTheDefaultBranchTipsTree(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	root := r.commit(map[string]*string{"f": new("root\n")})
	oldStage := r.commit(map[string]*string{"f": new("staged edit\n")}, root)
	main := r.commit(map[string]*string{"g": new("untested\n")}, r.squash(oldStage, root))
	base := r.commit(map[string]*string{"f": new("chain resolution\n"), "base": new("keep\n")}, oldStage)
	head := r.commit(map[string]*string{"own": new("approved\n")}, main)
	_, err := Plan(t.Context(), openRepo(t, r), Input{Main: main, Base: base,
		Candidates: []Candidate{{Number: 1, Head: head}},
	}, Options{})
	var refusal *InputError
	if !errors.As(err, &refusal) || !strings.Contains(err.Error(), base) || !strings.Contains(err.Error(), main) {
		t.Fatalf("error %v, want an input refusal naming base %s and main %s", err, base, main)
	}
}

// A bridge can change a candidate's merge base. On a staging commit whose tree the default
// branch's tip has, the candidate's fork with the bridge is that staging commit, while its squash
// onto the default branch merges over their older fork. There f, which the candidate reverts and the
// default branch changed again, keeps the default branch's version, so the tree tested over the
// bridge is not the tree the squash makes: the candidate must not ride. Nor may it ride in a later
// plan on the first plan's chain head, which holds the default branch's tip and needs no bridge.
func TestABridgedCandidateWhoseSquashDiffersDoesNotRide(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	root := r.commit(map[string]*string{"f": new("root\n")})
	shared := r.commit(map[string]*string{"f": new("shared\n")}, root)
	main := r.commit(map[string]*string{"f": new("shared\n")}, r.commit(map[string]*string{"f": new("root\n")}, shared))
	staging := r.squash(main, root)
	base := r.commit(map[string]*string{"chain": new("keep\n")}, staging)
	head := r.commit(map[string]*string{"f": new("root\n"), "own": new("approved\n")}, staging)
	if fork := r.git(nil, "", "merge-base", main, head); fork != root {
		t.Fatalf("the squash's merge base is %s, want the root %s", fork, root)
	}
	got, err := Plan(t.Context(), openRepo(t, r), Input{Main: main, Base: base, Candidates: []Candidate{{Number: 1, Head: head}}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Bridge == nil || got.Bridge.Match != staging {
		t.Fatalf("bridge %+v, want one over the staging commit %s", got.Bridge, staging)
	}
	held := func(t *testing.T, got Grouping) {
		t.Helper()
		if s := statusOf(t, got, 1); s.Class != ClassBaseConflict || s.Do != DoMergeBase || !slices.Equal(s.Files, []string{"f"}) ||
			!strings.Contains(s.Reason, "squash") || len(got.Rounds) != 0 {
			t.Fatalf("#1 stands %+v with rounds %v, want it held for a squash that differs in f", s, roundMembers(got))
		}
	}
	held(t, got)
	again, err := Plan(t.Context(), openRepo(t, r), Input{Main: main, Base: got.Chain.Head, Candidates: []Candidate{{Number: 1, Head: head}}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if again.Bridge != nil {
		t.Fatalf("bridge %+v on a base that holds main, want none", again.Bridge)
	}
	held(t, again)
}

// A pull request retargeted to the default branch after its lower layer landed still holds the
// lower layer's head, so it takes the stack path over the landed layer. Its squash merges over
// its fork from the default branch all the same, and keeps the default branch's f where the
// planner, over its fork from the bridge, would test the revert to root: the layer must not ride,
// with or without the record of the landed lower layer.
func TestALayerOverALandedLowerIsCheckedAsItsSquash(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	root := r.commit(map[string]*string{"f": new("root\n")})
	shared := r.commit(map[string]*string{"f": new("shared\n")}, root)
	main := r.commit(map[string]*string{"f": new("shared\n")}, r.commit(map[string]*string{"f": new("root\n")}, shared))
	staging := r.squash(main, root)
	lower := r.commit(map[string]*string{"low": new("lower\n")}, root)
	squash := r.commit(map[string]*string{"low": new("lower\n")}, staging)
	base := r.commit(map[string]*string{"chain": new("keep\n")}, squash)
	head := r.commit(map[string]*string{"f": new("root\n"), "own": new("approved\n")}, lower, squash)
	git := openRepo(t, r)
	for _, landed := range [][]Landed{{{Number: 7, Head: lower, HeadBranch: "lower", Commit: squash}}, nil} {
		got, err := Plan(t.Context(), git, Input{Main: main, Base: base, DefaultBranch: "main", Landed: landed,
			Candidates: []Candidate{{Number: 1, Head: head, BaseBranch: "main"}},
		}, Options{})
		if err != nil {
			t.Fatal(err)
		}
		if got.Bridge == nil {
			t.Fatal("no bridge, want one over the staging commit")
		}
		if s := statusOf(t, got, 1); s.Class != ClassBaseConflict || !slices.Equal(s.Files, []string{"f"}) || !strings.Contains(s.Reason, "squash") || len(got.Rounds) != 0 {
			t.Fatalf("with landed %+v, #1 stands %+v with rounds %v, want it held for a squash that differs in f", landed, s, roundMembers(got))
		}
	}
}

// Over a bridge a stacked layer lands after the layer below it, retargeted to the default branch,
// so its squash merges over its fork from the default branch, not over the lower layer's head. #2
// reverts x, which its lower layer #1 changed: over #1's head the revert is #2's change, while over
// the default branch's tip it is no change and the squash keeps #1's x. #2 must not ride with the
// revert the squash would drop. #3, on the same lower layer, adds a file of its own, which both
// merges keep: it rides.
func TestABridgedStackLayerWhoseSquashDiffersDoesNotRide(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	root := r.commit(map[string]*string{"f": new("root\n"), "x": new("x0\n")})
	tested := r.commit(map[string]*string{"f": new("tested\n")}, root)
	main := r.squash(tested, root)
	base := r.commit(map[string]*string{"chain": new("keep\n")}, tested)
	lower := r.commit(map[string]*string{"x": new("x1\n")}, main)
	upper := r.commit(map[string]*string{"x": new("x0\n"), "own": new("approved\n")}, lower)
	cmd := exec.Command("git", "merge-tree", "--write-tree", "--merge-base="+main, "--", r.commit(map[string]*string{"x": new("x1\n")}, base), upper)
	cmd.Dir, cmd.Env = r.dir, r.env
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git merge-tree over the default branch's tip returned %v, %q; want the clean squash", err, out)
	}
	if x := r.git(nil, "", "cat-file", "-p", strings.TrimSpace(string(out))+":x"); x != "x1" {
		t.Fatalf("the squash's x is %q, want #1's x1, which drops #2's revert", x)
	}
	got, err := Plan(t.Context(), openRepo(t, r), Input{Main: main, Base: base, DefaultBranch: "main", Candidates: []Candidate{
		{Number: 1, Head: lower, BaseBranch: "main", HeadBranch: "lower"},
		{Number: 2, Head: upper, BaseBranch: "lower"},
		{Number: 3, Head: r.commit(map[string]*string{"third": new("approved\n")}, lower), BaseBranch: "lower"},
	}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Bridge == nil {
		t.Fatal("no bridge, want one over the tested commit")
	}
	if s := statusOf(t, got, 2); s.Class != ClassBaseConflict || !slices.Equal(s.Files, []string{"x"}) || !strings.Contains(s.Reason, "squash") {
		t.Fatalf("#2 stands %+v, want it held for a squash that differs in x", s)
	}
	if want := [][]int{{1, 3}}; !slices.EqualFunc(roundMembers(got), want, slices.Equal) {
		t.Errorf("rounds %v, want %v", roundMembers(got), want)
	}
}

func assertImplicitMergeConflicts(t *testing.T, r *repo, base, head string) {
	t.Helper()
	cmd := exec.Command("git", "merge-tree", "--write-tree", "-z", "--name-only", "--", base, head)
	cmd.Dir, cmd.Env = r.dir, r.env
	out, err := cmd.Output()
	if !exitOne(err) {
		t.Fatalf("git merge-tree without an explicit base returned %v, %q; want a conflict", err, out)
	}
	merge, err := parseMergeTree(out, true)
	if err != nil || !slices.Equal(merge.Conflicts, []string{"f"}) {
		t.Fatalf("git merge-tree without an explicit base: %+v, %v; want the false conflict in f", merge, err)
	}
}

func assertExplicitPlanKeepsChainAndCandidate(t *testing.T, r *repo, main, base, head string) {
	t.Helper()
	got, err := Plan(t.Context(), openRepo(t, r), Input{Main: main, Base: base,
		Candidates: []Candidate{{Number: 1, Head: head}},
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if s := statusOf(t, got, 1); s.Class != ClassRound1 || len(s.Files) != 0 {
		t.Fatalf("status %+v, want no conflict when the planner names the main fork", s)
	}
	want := r.git(nil, "", "rev-parse", r.commit(map[string]*string{"own": new("approved\n")}, base)+"^{tree}")
	if got.Chain.Tree != want {
		t.Errorf("chain tree %s, want %s (the chain with only the approved file added)", got.Chain.Tree, want)
	}
}
