package cleangroups

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// fakeGit answers Plan's probes from rules over pull-request numbers. A head is "h<n>", a tree
// "t:<n>,<n>..." and a commit "c:<n>,<n>...", each listing the candidates merged in; the base is
// "base" and the main commit "main".
type fakeGit struct {
	paths         map[int][]string    // paths a candidate changes
	adds          map[int][]string    // paths a candidate adds
	baseConflicts map[int][]string    // files a candidate conflicts with the base in
	forks         map[int][]string    // fork points where not the one "fork"
	holds         map[int][]int       // the other heads a candidate's head holds
	baseFiles     map[string][]string // the base's files under each directory
	rules         []fakeRule

	missingAncestors map[string][]string

	mu         sync.Mutex
	treeMerges [][2]int
	mergeBases map[string]string // the merge base of each merge, by "onto head"
}

// fakeRule makes a merge that brings members together conflict in files. A treesOnly rule holds
// only for a merge of two trees over the base, as two stacked layers conflict there.
type fakeRule struct {
	members   []int
	files     []string
	treesOnly bool
}

func numbersOf(id string) []int {
	_, list, ok := strings.Cut(id, ":")
	if !ok || list == "" {
		return nil
	}
	var out []int
	for _, field := range strings.Split(list, ",") {
		n, _ := strconv.Atoi(field)
		out = append(out, n)
	}
	return out
}

func headNumber(head string) int {
	n, _ := strconv.Atoi(strings.TrimPrefix(head, "h"))
	return n
}

func setID(prefix string, numbers []int) string {
	numbers = slices.Clone(numbers)
	slices.Sort(numbers)
	numbers = slices.Compact(numbers)
	words := make([]string, len(numbers))
	for k, n := range numbers {
		words[k] = strconv.Itoa(n)
	}
	return prefix + ":" + strings.Join(words, ",")
}

func (f *fakeGit) conflicts(set []int, n int, trees bool) []string {
	var files []string
	for _, rule := range f.rules {
		if rule.treesOnly && !trees || n != 0 && !slices.Contains(rule.members, n) {
			continue
		}
		if !slices.ContainsFunc(rule.members, func(m int) bool { return !slices.Contains(set, m) }) {
			files = append(files, rule.files...)
		}
	}
	slices.Sort(files)
	return slices.Compact(files)
}

func (f *fakeGit) Merge(_ context.Context, onto, head, mergeBase string) (Merge, error) {
	n := headNumber(head)
	f.mu.Lock()
	f.mergeBases[onto+" "+head] = mergeBase
	f.mu.Unlock()
	if onto == "base" {
		if files := f.baseConflicts[n]; files != nil {
			return Merge{Conflicts: files}, nil
		}
	}
	set := append(numbersOf(onto), n)
	if files := f.conflicts(set, n, false); files != nil {
		return Merge{Conflicts: files}, nil
	}
	return Merge{Tree: setID("t", set)}, nil
}

func (f *fakeGit) MergeTrees(_ context.Context, base, ours, theirs string) (Merge, error) {
	a, b := numbersOf(ours), numbersOf(theirs)
	f.mu.Lock()
	f.treeMerges = append(f.treeMerges, [2]int{min(a[0], b[0]), max(a[0], b[0])})
	f.mu.Unlock()
	if files := f.conflicts(append(a, b...), 0, true); files != nil {
		return Merge{Conflicts: files}, nil
	}
	return Merge{Tree: setID("t", append(a, b...))}, nil
}

func (f *fakeGit) Changes(_ context.Context, from, to string) ([]Change, error) {
	var out []Change
	before := numbersOf(from)
	for _, n := range numbersOf(to) {
		if slices.Contains(before, n) {
			continue
		}
		for _, path := range f.paths[n] {
			out = append(out, Change{Path: path})
		}
		for _, path := range f.adds[n] {
			out = append(out, Change{Path: path, Added: true})
		}
	}
	return out, nil
}

func (f *fakeGit) Files(_ context.Context, treeish, dir string) ([]string, error) {
	return f.baseFiles[dir], nil
}

// ForkPoints answers "fork" from the main commit and "fp<n>" from a candidate's head, but where
// forks names others.
func (f *fakeGit) ForkPoints(_ context.Context, main, head string) ([]string, error) {
	if forks, ok := f.forks[headNumber(head)]; ok {
		return forks, nil
	}
	if slices.Contains(f.holds[headNumber(head)], headNumber(main)) {
		return []string{main}, nil
	}
	if main != "main" && main != "base" {
		return []string{fmt.Sprintf("fp%d", headNumber(head))}, nil
	}
	return []string{"fork"}, nil
}

func (f *fakeGit) Unique(_ context.Context, commit, base string) ([]string, error) {
	out := []string{commit}
	for _, m := range f.holds[headNumber(commit)] {
		out = append(out, fmt.Sprintf("h%d", m))
	}
	return out, nil
}

// Contains assumes ancestry except where a fixture lists a missing ancestor.
func (f *fakeGit) Contains(_ context.Context, commit, ancestor string) (bool, error) {
	return !slices.Contains(f.missingAncestors[commit], ancestor), nil
}

// Edited finds no edit, so a tangled file stays tangled.
func (f *fakeGit) Edited(context.Context, string, []string, string) (bool, error) {
	return false, nil
}

func (f *fakeGit) Commit(_ context.Context, parent, tree string, number int, head string) (string, error) {
	return setID("c", numbersOf(tree)), nil
}

// SameTree finds no commit with the main commit's tree, so a base that lacks it is refused.
func (f *fakeGit) SameTree(context.Context, string, string) (string, error) {
	return "", nil
}

func (f *fakeGit) Bridge(context.Context, string, string) (string, error) {
	return "", errors.New("fakeGit writes no bridge")
}

// queue is a queue with one candidate for each way to stand, each listed in the test below.
func queue() (Input, *fakeGit) {
	git := &fakeGit{
		paths: map[int][]string{
			2: {"two"}, 3: {"y"}, 4: {"y"}, 5: {"z/five"}, 6: {"z/six"}, 7: {"pkg/w.go"}, 8: {"pkg/w.go"},
			9: {"pkg/w.go"}, 10: {"pkg/ten.go"}, 12: {"twelve"}, 14: {"s.go"}, 15: {"s.go"}, 16: {"z/five"},
			17: {"t.go"}, 18: {"t.go"}, 19: {"pkg/w.go"}, 23: {"pkg/twentythree"}, 24: {"pkg/twentyfour"},
		},
		adds: map[int][]string{
			20: {"db/migrations/20260101000002_b.sql"},
			21: {"db/migrations/20260101000001_a.sql"},
			22: {"db/migrations/20251201000000_c.sql"},
		},
		baseConflicts: map[int][]string{1: {"x"}},
		forks:         map[int][]string{13: {"f1", "f2"}},
		holds:         map[int][]int{12: {500}, 14: {15}},
		baseFiles:     map[string][]string{"db/migrations": {"db/migrations/20251231000000_old.sql", "db/migrations/README"}},
		rules: []fakeRule{
			{members: []int{3, 4}, files: []string{"y"}},
			{members: []int{7, 8, 9}, files: []string{"pkg/w.go"}},
			{members: []int{9, 19}, files: []string{"pkg/w.go"}},
			{members: []int{14, 15}, files: []string{"s.go"}, treesOnly: true},
			{members: []int{5, 16}, files: []string{"z/five"}},
			{members: []int{17, 18}, files: []string{"t.go"}, treesOnly: true},
		},
		mergeBases: map[string]string{},
	}
	var cands []Candidate
	for n := 1; n <= 26; n++ {
		c := Candidate{Number: n, Head: fmt.Sprintf("h%d", n), Rank: n, HeadBranch: fmt.Sprintf("b%d", n)}
		switch n {
		case 2:
			c.After = []int{1}
		case 3:
			c.BaseBranch = "main"
		case 10:
			c.After = []int{9}
		case 11:
			c.Hold = "owner hold"
		case 16:
			c.Required = true
		case 23:
			c.BaseBranch = "b7"
		case 24:
			c.BaseBranch = "b9"
		case 25:
			c.BaseBranch = "release/x"
		case 26:
			c.BaseBranch = "b1"
		}
		cands = append(cands, c)
	}
	return Input{Main: "base", DefaultBranch: "main", Base: "base", Candidates: cands, Open: map[int]string{500: "h500", 14: "h14"}}, git
}

// Plan sorts a queue into rounds and says, for every candidate, where it stands:
//   - #1 conflicts with the base, and #2, which must land after it, waits, as does #26, based on
//     #1's branch; #11 is held; #12 holds the head of #500, open and no candidate; #13 has two
//     fork points; #25 is based on a branch that is neither main nor a candidate's;
//   - #3 and #4 conflict, and #3 ranks better; required #16 takes the round over #5 though
//     #5 ranks better;
//   - #5 and #6 change paths that cannot meet, and are not merged with each other;
//   - #7, #8 and #9 merge cleanly in pairs and conflict together, so the chain check moves #9,
//     #10, which must land after it, and #24, based on #9's branch; then #19, which conflicted
//     only with #9 and #24, rides round 1;
//   - #14's head holds #15's: it lands after #15 though it ranks better, merged over #15's head,
//     and does not conflict with it, though as trees over the base the two would;
//   - #23 is based on an older revision of #7's branch: this first run measures #23 over its
//     fork point from #7's head and lets it ride after #7;
//   - #17 and #18 conflict as trees but merge cleanly in a chain: #18 joins round 1 by the repair,
//     at its place in landing order;
//   - #20, #21 and #22 add migrations: they land oldest stamp first, and #22's stamp is older than
//     the base's newest.
func TestPlanSortsAQueueAndSaysWhereEachCandidateStands(t *testing.T) {
	t.Parallel()
	in, git := queue()
	got, err := Plan(t.Context(), git, in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	round1 := []int{16, 3, 6, 7, 8, 15, 14, 17, 18, 19, 22, 21, 20, 23}
	if len(got.Rounds) != 2 || !slices.Equal(got.Rounds[0].Members, round1) || !slices.Equal(got.Rounds[1].Members, []int{9, 10, 24, 4, 5}) {
		t.Fatalf("rounds %+v, want round 1 %v and the moved members first in round 2 [9 10 24 4 5]", got.Rounds, round1)
	}
	wantRenumbers := []Renumber{{Number: 22, Directory: "db/migrations", Stamps: []string{"20251201000000"}, Newest: "20251231000000", NewestFrom: 0}}
	if !reflect.DeepEqual(got.Rounds[0].Renumbers, wantRenumbers) || len(got.Rounds[1].Renumbers) != 0 {
		t.Errorf("renumbers %+v and %+v, want %+v and none", got.Rounds[0].Renumbers, got.Rounds[1].Renumbers, wantRenumbers)
	}
	wantEdges := []Edge{{3, 4, []string{"y"}}, {5, 16, []string{"z/five"}}, {9, 19, []string{"pkg/w.go"}}, {17, 18, []string{"t.go"}}, {19, 24, []string{"pkg/w.go"}}}
	if !reflect.DeepEqual(got.Edges, wantEdges) {
		t.Errorf("edges %+v, want %+v", got.Edges, wantEdges)
	}
	if got.Pairs != (Pairs{Total: 171, Probed: 19}) {
		t.Errorf("pairs %+v, want 171 of which 19 probed", got.Pairs)
	}
	for _, pair := range [][2]int{{5, 6}, {14, 15}, {7, 23}, {9, 24}} {
		if slices.Contains(git.treeMerges, pair) {
			t.Errorf("merged #%d and #%d as trees %v: #5 and #6 cannot meet, and the others are stacks", pair[0], pair[1], git.treeMerges)
		}
	}
	wantMoved := []Move{
		{Number: 9, Members: []int{7, 8}, Files: []string{"pkg/w.go"}, Reason: "conflicts in pkg/w.go when merged onto round 1's chain after #7, #8"},
		{Number: 10, Members: []int{9}, Files: []string{}, Reason: "must land after #9, which the chain check moved out of round 1"},
		{Number: 24, Members: []int{9}, Files: []string{}, Reason: "must land after #9, which the chain check moved out of round 1"},
	}
	if !reflect.DeepEqual(got.Moved, wantMoved) {
		t.Errorf("moved %+v, want %+v", got.Moved, wantMoved)
	}
	if !slices.Equal(got.Repaired, []int{18}) {
		t.Errorf("repaired %v, want [18]", got.Repaired)
	}
	if want := setID("c", round1); got.Chain.Head != want || got.Chain.Tree != setID("t", round1) || len(got.Chain.Links) != len(round1) {
		t.Errorf("chain %+v, want head %s with a link for each member", got.Chain, want)
	}
	for k, link := range got.Chain.Links {
		if link.Number != round1[k] || link.Commit != setID("c", round1[:k+1]) {
			t.Errorf("link %d is %+v, want #%d at %s", k, link, round1[k], setID("c", round1[:k+1]))
		}
	}
	if mb := git.mergeBases[setID("c", []int{16, 3, 6, 7, 8, 15})+" h14"]; mb != "h15" {
		t.Errorf("#14 merged onto the chain over %q, want #15's head", mb)
	}
	if mb := git.mergeBases["c:15 h14"]; mb != "h15" {
		t.Errorf("#14 merged onto #15's merge over %q, want #15's head", mb)
	}
	if mb := git.mergeBases["base h3"]; mb != "fork" {
		t.Errorf("#3 merged onto the base over %q, want its fork point", mb)
	}
	if mb := git.mergeBases["c:7 h23"]; mb != "fp23" {
		t.Errorf("#23 merged onto #7's merge over %q, want its fork point from #7's head", mb)
	}
	if mb := git.mergeBases[setID("c", round1[:len(round1)-1])+" h23"]; mb != "fp23" {
		t.Errorf("#23 merged onto the chain over %q, want its fork point from #7's head", mb)
	}
	for probe := range git.mergeBases {
		if strings.HasSuffix(probe, " h26") {
			t.Errorf("#26 was merged in %q, though it is based on #1, which conflicts with the base", probe)
		}
	}

	want := map[int]Status{
		1:  {Number: 1, Class: ClassBaseConflict, Do: DoMergeBase, Members: []int{}, Files: []string{"x"}, Reason: "conflicts with the base in x"},
		2:  {Number: 2, Class: ClassWaits, Do: DoWait, Members: []int{1}, Files: []string{}, Reason: "must land after #1, which rides no round on this base"},
		4:  {Number: 4, Round: 2, Class: ClassRound1Conflict, Do: DoWait, Members: []int{3}, Files: []string{"y"}, Reason: "conflicts with round 1 (#3) in y: merge the default branch once round 1 has landed on it"},
		5:  {Number: 5, Round: 2, Class: ClassRound1Conflict, Do: DoWait, Members: []int{16}, Files: []string{"z/five"}, Reason: "conflicts with round 1 (#16) in z/five: merge the default branch once round 1 has landed on it"},
		9:  {Number: 9, Round: 2, Class: ClassRound1Conflict, Do: DoWait, Members: []int{19}, Files: []string{"pkg/w.go"}, Reason: "conflicts with round 1 (#19) in pkg/w.go: merge the default branch once round 1 has landed on it"},
		10: {Number: 10, Round: 2, Class: ClassWaits, Do: DoWait, Members: []int{9}, Files: []string{}, Reason: "merges cleanly onto round 1's chain head and must land after #9"},
		11: {Number: 11, Class: ClassHeld, Do: DoWait, Members: []int{}, Files: []string{}, Reason: "held: owner hold"},
		12: {Number: 12, Class: ClassHoldsUnlanded, Do: DoWait, Members: []int{500}, Files: []string{}, Reason: "holds the head of #500, an open pull request that is no candidate: it lands after it"},
		13: {Number: 13, Class: ClassForkPoints, Do: DoMergeMain, Members: []int{}, Files: []string{}, Reason: "has 2 merge bases with the default branch: merge the default branch (main)"},
		24: {Number: 24, Round: 2, Class: ClassWaits, Do: DoWait, Members: []int{9}, Files: []string{}, Reason: "must land after #9, which rides a later round"},
		25: {Number: 25, Class: ClassOtherBase, Do: DoWait, Members: []int{}, Files: []string{}, Reason: "its base branch release/x is neither the default branch nor the head branch of a candidate or landed pull request"},
		26: {Number: 26, Class: ClassWaits, Do: DoWait, Members: []int{1}, Files: []string{}, Reason: "must land after #1, which rides no round on this base"},
	}
	for _, n := range round1 {
		want[n] = Status{Number: n, Round: 1, Class: ClassRound1, Do: DoNothing, Members: []int{}, Files: []string{}, Reason: "rides round 1"}
	}
	if len(got.Candidates) != 26 {
		t.Fatalf("%d statuses, want one for each of the 26 candidates", len(got.Candidates))
	}
	for i, status := range got.Candidates {
		if status.Number != i+1 || !reflect.DeepEqual(status, want[i+1]) {
			t.Errorf("status %d is %+v, want %+v", i+1, status, want[i+1])
		}
	}
}

// The plan of one input is the same whatever the order of its candidates and on every run, under
// many concurrent probes.
func TestThePlanIsTheSameWhateverTheOrderOfTheCandidates(t *testing.T) {
	t.Parallel()
	in, git := queue()
	first, err := Plan(t.Context(), git, in, Options{Workers: 1})
	if err != nil {
		t.Fatal(err)
	}
	want, _ := json.Marshal(first)
	rng := rand.New(rand.NewPCG(9486, 4))
	for trial := range 20 {
		shuffled, git := queue()
		rng.Shuffle(len(shuffled.Candidates), func(a, b int) {
			shuffled.Candidates[a], shuffled.Candidates[b] = shuffled.Candidates[b], shuffled.Candidates[a]
		})
		got, err := Plan(t.Context(), git, shuffled, Options{Workers: 16})
		if err != nil {
			t.Fatal(err)
		}
		if again, _ := json.Marshal(got); string(again) != string(want) {
			t.Fatalf("trial %d: the plan differs:\n%s\nwant\n%s", trial, again, want)
		}
	}
}

// failingGit is fakeGit whose Unique fails, as git does on a clone it cannot read.
type failingGit struct{ *fakeGit }

func (failingGit) Unique(context.Context, string, string) ([]string, error) {
	return nil, errors.New("git rev-list failed")
}

// Plan refuses an input it cannot plan with an InputError naming what is wrong, and answers a
// failure of git as no InputError.
func TestPlanRefusesAnInputItCannotPlan(t *testing.T) {
	t.Parallel()
	head := func(n int) string { return fmt.Sprintf("h%d", n) }
	refused := func(t *testing.T, in Input, opts Options, words string) {
		t.Helper()
		_, err := Plan(t.Context(), &fakeGit{mergeBases: map[string]string{}}, in, opts)
		var refusal *InputError
		if !errors.As(err, &refusal) || !strings.Contains(err.Error(), words) {
			t.Fatalf("Plan answered %v, want an InputError saying %q", err, words)
		}
	}
	for _, row := range []struct {
		name  string
		in    Input
		words string
	}{
		{"no base", Input{Main: "main"}, "the main commit and the base are both needed"},
		{"no main", Input{Base: "base"}, "the main commit and the base are both needed"},
		{"a number that is not positive", Input{Main: "main", Base: "base", Candidates: []Candidate{{Number: 0, Head: head(0)}}}, "candidate number 0 is not positive"},
		{"no head", Input{Main: "main", Base: "base", Candidates: []Candidate{{Number: 1}}}, "#1 has no head"},
		{"a number twice", Input{Main: "main", Base: "base", Candidates: []Candidate{{Number: 1, Head: head(1)}, {Number: 1, Head: head(1)}}}, "#1 is listed twice"},
		{"after itself", Input{Main: "main", Base: "base", Candidates: []Candidate{{Number: 1, Head: head(1), After: []int{1}}}}, "#1 must land after itself"},
		{"after no candidate", Input{Main: "main", Base: "base", Candidates: []Candidate{{Number: 1, Head: head(1), After: []int{2}}}}, "#1 must land after #2, which is no candidate"},
		{"a cycle", Input{Main: "main", Base: "base", Candidates: []Candidate{{Number: 1, Head: head(1), After: []int{2}}, {Number: 2, Head: head(2), After: []int{1}}}}, "must land after itself, through its After and the heads it holds"},
		{"an open head that is empty", Input{Main: "main", Base: "base", Open: map[int]string{7: ""}}, "open pull request #7 has no head"},
		{"an open head that differs", Input{Main: "main", Base: "base", Candidates: []Candidate{{Number: 1, Head: head(1)}}, Open: map[int]string{1: "h9"}}, "#1's head is h1 as a candidate and h9 as an open pull request"},
		{"a base branch without the default branch's name", Input{Main: "main", Base: "base", Candidates: []Candidate{{Number: 1, Head: head(1), BaseBranch: "main"}}}, "#1 names the base branch main, and the input names no default branch"},
		{"a head branch that is its own base", Input{Main: "main", Base: "base", DefaultBranch: "main", Candidates: []Candidate{{Number: 1, Head: head(1), BaseBranch: "x", HeadBranch: "x"}}}, "#1's head branch x is its own base branch"},
		{"a head branch twice", Input{Main: "main", Base: "base", Candidates: []Candidate{{Number: 1, Head: head(1), HeadBranch: "x"}, {Number: 2, Head: head(2), HeadBranch: "x"}}}, "#1 and #2 both name the head branch x"},
		{"a cycle of base branches", Input{Main: "main", Base: "base", DefaultBranch: "main", Candidates: []Candidate{{Number: 1, Head: head(1), BaseBranch: "b", HeadBranch: "a"}, {Number: 2, Head: head(2), BaseBranch: "a", HeadBranch: "b"}}}, "is based on its own head branch through the base branches below it"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			refused(t, row.in, Options{}, row.words)
		})
	}
	t.Run("a migrations pattern without two groups", func(t *testing.T) {
		t.Parallel()
		refused(t, Input{Main: "main", Base: "base"}, Options{Migrations: regexp.MustCompile(`migrations/[0-9]+`)}, "has 0 groups")
	})
	t.Run("a failure of git", func(t *testing.T) {
		t.Parallel()
		in := Input{Main: "main", Base: "base", Candidates: []Candidate{{Number: 1, Head: head(1)}}}
		_, err := Plan(t.Context(), failingGit{&fakeGit{mergeBases: map[string]string{}}}, in, Options{})
		var refusal *InputError
		if err == nil || errors.As(err, &refusal) {
			t.Fatalf("Plan answered %v, want a failure that is no InputError", err)
		}
	})
}

func TestUnrelatedAfterPredecessorOfABranchLayerGetsAnEdge(t *testing.T) {
	t.Parallel()
	in := Input{Base: "main", Main: "main", DefaultBranch: "main", Candidates: []Candidate{
		{Number: 10, Head: "h10"},
		{Number: 20, Head: "h20", HeadBranch: "lower"},
		{Number: 30, Head: "h30", BaseBranch: "lower", After: []int{10}},
	}}
	git := &fakeGit{
		paths:      map[int][]string{10: {"shared"}, 30: {"shared"}},
		rules:      []fakeRule{{members: []int{10, 30}, files: []string{"shared"}}},
		mergeBases: map[string]string{},
	}
	got, err := Plan(t.Context(), git, in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if want := []Edge{{10, 30, []string{"shared"}}}; !reflect.DeepEqual(got.Edges, want) {
		t.Fatalf("edges %+v, want %+v", got.Edges, want)
	}
}

func TestRepairRetriesInRankOrder(t *testing.T) {
	t.Parallel()
	in := Input{Base: "main", Main: "main", Candidates: []Candidate{
		{Number: 1, Head: "h1", Rank: 0},
		{Number: 2, Head: "h2", Rank: 1},
		{Number: 3, Head: "h3", Rank: 2},
	}}
	git := &fakeGit{
		paths: map[int][]string{1: {"shared"}, 2: {"shared"}, 3: {"shared"}},
		rules: []fakeRule{
			{members: []int{1, 2}, files: []string{"shared"}, treesOnly: true},
			{members: []int{1, 3}, files: []string{"shared"}, treesOnly: true},
			{members: []int{2, 3}, files: []string{"shared"}},
		},
		mergeBases: map[string]string{},
	}
	got, err := Plan(t.Context(), git, in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Repaired, []int{2}) {
		t.Fatalf("repaired %v, want only the lower-rank #2", got.Repaired)
	}
}

// Of two candidates that conflict, round 1 takes the better rank even where its number is higher,
// and the lower number only between equal ranks.
func TestRound1BreaksTiesByRankBeforeNumber(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		cands []Candidate
		want  int
	}{
		{"rank decides", []Candidate{{Number: 1, Head: "h1", Rank: 2}, {Number: 2, Head: "h2", Rank: 1}}, 2},
		{"number decides an equal rank", []Candidate{{Number: 5, Head: "h5", Rank: 1}, {Number: 4, Head: "h4", Rank: 1}}, 4},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			a, b := test.cands[0].Number, test.cands[1].Number
			git := &fakeGit{
				paths:      map[int][]string{a: {"shared"}, b: {"shared"}},
				rules:      []fakeRule{{members: []int{a, b}, files: []string{"shared"}}},
				mergeBases: map[string]string{},
			}
			got, err := Plan(t.Context(), git, Input{Base: "main", Main: "main", Candidates: test.cands}, Options{})
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Rounds) == 0 || !slices.Equal(got.Rounds[0].Members, []int{test.want}) {
				t.Fatalf("rounds %+v, want round 1 [%d]", got.Rounds, test.want)
			}
		})
	}
}

func TestThePlanRejectsConflictsWithinTheRequiredSet(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		rule   []int
		first  []Candidate
		number string
	}{
		{"pair with a prerequisite", []int{1, 2}, []Candidate{
			{Number: 1, Head: "h1", Required: true},
			{Number: 2, Head: "h2"},
			{Number: 3, Head: "h3", Required: true, After: []int{2}},
		}, "#1, #2"},
		{"chain only", []int{1, 2, 3}, []Candidate{
			{Number: 1, Head: "h1", Required: true},
			{Number: 2, Head: "h2", Required: true},
			{Number: 3, Head: "h3", Required: true},
		}, "#1, #2, #3"},
	} {
		t.Run(test.name, func(t *testing.T) {
			git := &fakeGit{paths: map[int][]string{1: {"shared"}, 2: {"shared"}, 3: {"shared"}},
				rules: []fakeRule{{members: test.rule, files: []string{"shared"}}}, mergeBases: map[string]string{}}
			got, err := Plan(t.Context(), git, Input{Base: "main", Main: "main", Candidates: test.first}, Options{})
			var refusal *InputError
			if !errors.As(err, &refusal) || !strings.Contains(err.Error(), test.number) || !strings.Contains(err.Error(), "shared") || len(got.Chain.Links) != 0 {
				t.Fatalf("plan %+v, error %v; want impossible requirements naming %s and shared", got, err, test.number)
			}
		})
	}
}

func TestAnOptionalMigrationMovesRatherThanARequiredMember(t *testing.T) {
	t.Parallel()
	in := Input{Base: "main", Main: "main", Candidates: []Candidate{
		{Number: 1, Head: "h1", Rank: 1}, {Number: 2, Head: "h2", Rank: 2},
		{Number: 3, Head: "h3", Rank: 3, Required: true},
	}}
	git := &fakeGit{
		adds:  map[int][]string{1: {"migrations/20260101000001_a.sql"}, 2: {"migrations/20260101000002_b.sql"}, 3: {"migrations/20260101000003_c.sql"}},
		rules: []fakeRule{{members: []int{1, 2, 3}, files: []string{"shared"}}}, mergeBases: map[string]string{},
	}
	got, err := Plan(t.Context(), git, in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Rounds) != 2 || !slices.Equal(got.Rounds[0].Members, []int{1, 3}) || !slices.Equal(got.Rounds[1].Members, []int{2}) ||
		len(got.Moved) != 1 || got.Moved[0].Number != 2 {
		t.Errorf("rounds %+v, moved %+v; want #2 moved to keep required #3", got.Rounds, got.Moved)
	}
}

func TestAnEmptyFirstRoundStillReportsUnavailableRequirements(t *testing.T) {
	t.Parallel()
	in := Input{Base: "main", Main: "main", Candidates: []Candidate{
		{Number: 7, Head: "h7", Hold: "owner hold", Required: true},
		{Number: 8, Head: "h8", After: []int{7}, Required: true},
	}}
	got, err := Plan(t.Context(), &fakeGit{mergeBases: map[string]string{}}, in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Rounds) != 1 || len(got.Rounds[0].Members) != 0 || !slices.Equal(got.Rounds[0].UnmetRequired, []int{7, 8}) ||
		statusOf(t, got, 7).Class != ClassHeld || statusOf(t, got, 8).Class != ClassWaits {
		t.Errorf("rounds %+v, candidates %+v; want both requirements noted and existing statuses preserved", got.Rounds, got.Candidates)
	}
}

func TestARoundReportsItsExhaustedSearchBudget(t *testing.T) {
	t.Parallel()
	in := Input{Base: "main", Main: "main", Candidates: []Candidate{
		{Number: 1, Head: "h1", Rank: 1}, {Number: 2, Head: "h2", Rank: 2}, {Number: 3, Head: "h3", Rank: 3},
	}}
	git := &fakeGit{paths: map[int][]string{1: {"shared"}, 2: {"shared"}, 3: {"shared"}},
		rules:      []fakeRule{{members: []int{1, 2}, files: []string{"shared"}}, {members: []int{1, 3}, files: []string{"shared"}}},
		mergeBases: map[string]string{}}
	got, err := Plan(t.Context(), git, in, Options{ExactNodes: 1})
	if err != nil {
		t.Fatal(err)
	}
	round := got.Rounds[0]
	if !slices.Equal(round.Members, []int{2, 3}) || !slices.Equal(round.Parts, []Part{{Candidates: 3, Chosen: 2, Method: MethodApproximate}}) ||
		!strings.Contains(round.Approximate, "a part of 3 candidates") || !strings.Contains(round.Approximate, "budget of 1 nodes") ||
		!strings.Contains(round.Approximate, "not proven largest") {
		t.Errorf("round %+v, want the seed and an explicit budget reason", round)
	}
}

func TestRoundTwoReservesCompatibleMovesInRankOrder(t *testing.T) {
	t.Parallel()
	p, err := newPlanner(nil, Input{Candidates: []Candidate{
		{Number: 2, Head: "h2", Rank: 1}, {Number: 1, Head: "h1", Rank: 2},
		{Number: 3, Head: "h3", Rank: 3, After: []int{1}}, {Number: 4, Head: "h4", Rank: 4},
	}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.closeAfter(); err != nil {
		t.Fatal(err)
	}
	p.adj[p.index[2]].set(p.index[3])
	p.adj[p.index[3]].set(p.index[2])
	rest := bitset{0b1111}
	want := []int{2, 4}
	got := p.numbers(p.roundTwoRequirements(rest, []Move{{Number: 3}, {Number: 4}, {Number: 2}}).members())
	if !slices.Equal(got, want) {
		t.Errorf("round 2 reserves %v, want %v: #2 outranks #3, and #4 fits", got, want)
	}
}

type orderSensitiveGit struct{ *fakeGit }

func (g orderSensitiveGit) Commit(_ context.Context, parent, _ string, number int, _ string) (string, error) {
	if strings.HasPrefix(parent, "c:") {
		return parent + "," + strconv.Itoa(number), nil
	}
	return "c:" + strconv.Itoa(number), nil
}

func (g orderSensitiveGit) Merge(ctx context.Context, onto, head, mergeBase string) (Merge, error) {
	if (onto == "c:2" || onto == "c:2,1") && head == "h3" {
		return Merge{Conflicts: []string{"shared"}}, nil
	}
	return g.fakeGit.Merge(ctx, onto, head, mergeBase)
}

func TestRepairRetriesAfterRebuildingInLandingOrder(t *testing.T) {
	t.Parallel()
	in := Input{Base: "main", Main: "main", Candidates: []Candidate{
		{Number: 1, Head: "h1", Rank: 1},
		{Number: 2, Head: "h2", Rank: 2},
		{Number: 3, Head: "h3", Rank: 3},
	}}
	git := orderSensitiveGit{&fakeGit{
		paths: map[int][]string{1: {"shared"}, 2: {"shared"}, 3: {"shared"}},
		rules: []fakeRule{
			{members: []int{1, 2}, files: []string{"shared"}, treesOnly: true},
			{members: []int{2, 3}, files: []string{"shared"}, treesOnly: true},
			{members: []int{1, 3}, files: []string{"shared"}, treesOnly: true},
		},
		mergeBases: map[string]string{},
	}}
	// The exact solver initially picks #2 over #1 and #3, which both go through repair.
	in.Candidates[0].Rank = 2
	in.Candidates[1].Rank = 1
	git.adds = map[int][]string{
		1: {"migrations/20260101000000_a.sql"},
		2: {"migrations/20260101000001_b.sql"},
	}
	got, err := Plan(t.Context(), git, in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Repaired, []int{1, 3}) || got.Chain.Head != "c:1,2,3" {
		t.Fatalf("repaired %v, chain %s; want [1 3] and c:1,2,3", got.Repaired, got.Chain.Head)
	}
}

func TestCleanLaterCandidateDoesNotWaitForAnUnnamedPullRequest(t *testing.T) {
	t.Parallel()
	p, err := newPlanner(nil, Input{Candidates: []Candidate{{Number: 1, Head: "h1"}}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	p.anc[0] = newBitset(1)
	got := p.laterStatus(0, 2, newBitset(1), &Merge{Tree: "tree"})
	if len(got.Members) != 0 || strings.Contains(got.Reason, "must land after") || !strings.Contains(got.Reason, "merges cleanly") {
		t.Fatalf("status %+v implies a dependency where there is none", got)
	}
}

type failingPairGit struct {
	*fakeGit
	err error
}

func (g failingPairGit) MergeTrees(context.Context, string, string, string) (Merge, error) {
	return Merge{}, g.err
}

func TestPlanReportsAnOperationalPairFailureWithBothNumbers(t *testing.T) {
	t.Parallel()
	in := Input{Base: "main", Main: "main", Candidates: []Candidate{{Number: 13, Head: "h13"}, {Number: 27, Head: "h27"}}}
	cause := errors.New("git cannot read an object")
	git := failingPairGit{&fakeGit{paths: map[int][]string{13: {"shared"}, 27: {"shared"}}, mergeBases: map[string]string{}}, cause}
	got, err := Plan(t.Context(), git, in, Options{})
	if !errors.Is(err, cause) || !strings.Contains(err.Error(), "#13") || !strings.Contains(err.Error(), "#27") || !reflect.DeepEqual(got, Grouping{}) {
		t.Fatalf("Plan returned %+v, %v; want no plan and an error naming #13 and #27 that wraps %v", got, err, cause)
	}
}

func TestLandedHeadsAndBranchesAreNotWaitingOnOpenPullRequests(t *testing.T) {
	t.Parallel()
	in := Input{Base: "base", Main: "main", DefaultBranch: "main", Open: map[int]string{1: "h9", 2: "h2"},
		Landed: []Landed{
			{Number: 1, Head: "h1", HeadBranch: "lower", Commit: strings.Repeat("a", 40)},
			{Number: 2, Head: "h2", Commit: strings.Repeat("b", 40)},
		},
		Candidates: []Candidate{
			{Number: 3, Head: "h3", BaseBranch: "lower", After: []int{1}},
			{Number: 4, Head: "h4"},
		},
	}
	git := &fakeGit{
		holds:      map[int][]int{4: {2, 9}},
		mergeBases: map[string]string{},
	}
	got, err := Plan(t.Context(), git, in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Rounds) != 1 || !slices.Equal(got.Rounds[0].Members, []int{3, 4}) {
		t.Fatalf("rounds %+v, want both layers in round 1", got.Rounds)
	}
	for probe, want := range map[string]string{"base h3": "fork", "base h4": "fork", "c:3 h4": "fork"} {
		if got := git.mergeBases[probe]; got != want {
			t.Errorf("merge %q used base %q, want %q", probe, got, want)
		}
	}
	git.missingAncestors = map[string][]string{"fork": {in.Landed[0].Commit, in.Landed[1].Commit}}
	got, err = Plan(t.Context(), git, in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	assertNeedsCurrentBase(t, got, 3, 1, in.Base)
	assertNeedsCurrentBase(t, got, 4, 2, in.Base)
}

func TestRound1ConflictReportsOnlyConfirmedPairMembersWhenKnown(t *testing.T) {
	t.Parallel()
	in := Input{Base: "main", Main: "main", Candidates: []Candidate{
		{Number: 1, Head: "h1"}, {Number: 2, Head: "h2"}, {Number: 3, Head: "h3"},
	}}
	git := &fakeGit{
		paths:      map[int][]string{1: {"shared"}, 2: {"shared"}, 3: {"shared"}},
		rules:      []fakeRule{{members: []int{1, 3}, files: []string{"shared"}}},
		mergeBases: map[string]string{},
	}
	got, err := Plan(t.Context(), git, in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if s := statusOf(t, got, 3); s.Class != ClassRound1Conflict || !slices.Equal(s.Members, []int{1}) {
		t.Fatalf("status %+v, want only the confirmed conflict with #1, not #2 which also edited shared", s)
	}
}
