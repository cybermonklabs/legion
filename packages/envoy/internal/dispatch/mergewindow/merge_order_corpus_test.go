package mergewindow_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// updateCorpus is this package's -update flag: TestMergeOrderNoOrderLeavesVerdicts writes
// corpusPath from Evaluate rather than comparing Evaluate with it.
var updateCorpus = flag.Bool("update", false, "rewrite testdata/no_order_verdicts.json from Evaluate, at the commit "+corpusBaseEnv+" names")

const (
	// corpusPath holds the verdicts of the corpus as the merged base gave them.
	corpusPath = "testdata/no_order_verdicts.json"
	// corpusBaseEnv names the commit the verdicts are judged at. Only -update reads it, and
	// writes it into the file.
	corpusBaseEnv = "MERGE_ORDER_CORPUS_BASE"
	// corpusRewrite is the command that writes corpusPath, with corpusBaseEnv set.
	corpusRewrite = "go -C packages/envoy test ./internal/dispatch/mergewindow -run '^TestMergeOrderNoOrderLeavesVerdicts$' -update"
	// corpusSize is how many snapshots the corpus holds.
	corpusSize = 1000
	// corpusMinimum is how many heads of the corpus each class of corpusClasses must have.
	corpusMinimum = 20
)

// corpusSeed seeds the one PCG stream the whole corpus is drawn from.
var corpusSeed = [2]uint64{20261205, 1}

// corpusAbout is the file's about field.
const corpusAbout = "Each head's merge-window verdict (conclusion, title and summary, the parts of the check run the window posts) " +
	"that mergewindow.Evaluate gives for the 1,000 snapshots TestMergeOrderNoOrderLeavesVerdicts " +
	"(packages/envoy/internal/dispatch/mergewindow/merge_order_corpus_test.go) generates from seed, " +
	"one list per snapshot in the order Evaluate answers, judged with no merge order at the commit named in base. " +
	"The test compares every verdict with this file. It was written at that commit, before the window read any merge order, by: " +
	corpusBaseEnv + "=<base> " + corpusRewrite + ". " +
	"A verdict that differs is one a change judges differently where no merge order applies: fix the change, and never rewrite this file to match it."

// corpusVerdict is one head's verdict as the file holds it: what the posted check run carries.
type corpusVerdict struct {
	Head       string `json:"head"`
	Conclusion string `json:"conclusion"`
	Title      string `json:"title"`
	Summary    string `json:"summary"`
}

// corpusFile is the file's shape.
type corpusFile struct {
	About    string            `json:"about"`
	Base     string            `json:"base"`
	Seed     [2]uint64         `json:"seed"`
	Verdicts [][]corpusVerdict `json:"verdicts"`
}

// corpusClasses are the kinds of head the corpus must hold corpusMinimum of: each conclusion, each
// title the window gives, each priority, both projects and each readiness basis a line prints, the
// lines that read effective ranks (a lent rank, a head judged at another pull request's rank, a
// queued alias, a lower layer's conflict), and an unread fact of each source.
var corpusClasses = []struct {
	name string
	is   func(corpusVerdict) bool
}{
	{"conclusion success", func(v corpusVerdict) bool { return v.Conclusion == "success" }},
	{"conclusion failure", func(v corpusVerdict) bool { return v.Conclusion == "failure" }},
	{"title Held by", corpusTitleStarts("Held by ")},
	{"title Not judged:", corpusTitleStarts("Not judged: ")},
	{"title Not judged: GitHub not read yet", func(v corpusVerdict) bool { return v.Title == "Not judged: GitHub not read yet" }},
	{"title In the merge queue", corpusTitleStarts("In the merge queue: ")},
	{"title Could not judge", corpusTitleStarts(gaveWayPrefix)},
	{"title of a pass", corpusTitleStarts("No ready pull request of higher delivery rank conflicts with #")},
	{"title of a conflict with main", func(v corpusVerdict) bool {
		return strings.HasSuffix(v.Title, " conflicts with main: GitHub holds it until main is merged in")
	}},
	{"title of a merge group", func(v corpusVerdict) bool { return v.Title == mergeGroupTitle }},
	{"rank P0", corpusSummaryHas("(P0, ")},
	{"rank P1", corpusSummaryHas("(P1, ")},
	{"rank P2", corpusSummaryHas("(P2, ")},
	{"rank P3", corpusSummaryHas("(P3, ")},
	{"rank P4", corpusSummaryHas("(P4, ")},
	{"rank of no priority", corpusSummaryHas("(no priority, ")},
	{"rank of no issue", corpusSummaryHas("(no Dispatch issue")},
	{"project ACME", corpusSummaryHas(", ACME-")},
	{"project OTHER", corpusSummaryHas(", OTHER-")},
	{"ready by approval", corpusSummaryHas("; approved at ")},
	{"ready by queue place", corpusSummaryHas("; queued)")},
	{"not ready", corpusSummaryHas("; not ready)")},
	{"a lent rank", corpusSummaryHas(", at the rank of #")},
	{"a head judged at another's rank", corpusSummaryHas(" It shares its head with #")},
	{"a queued alias", corpusSummaryHas(" This shared check cannot hold #")},
	{"a lower layer's conflict", corpusSummaryHas(": its merge lands #")},
	{"unread: a stack not up to date", corpusSummaryHas(", not up to date")},
	{"unread: a stack", func(v corpusVerdict) bool { return corpusStackNotRead.MatchString(v.Summary) }},
	{"unread: a rank", corpusSummaryHas("the Dispatch issue of #")},
	{"unread: a queue place", corpusSummaryHas("the queue of #")},
	{"unread: a state", corpusSummaryHas("the state of #")},
	{"unread: reviews", corpusSummaryHas("the reviews of #")},
	{"unread: checks", corpusSummaryHas("the checks of #")},
	{"unread: an approval carry", corpusSummaryHas("the approval carry of #")},
	{"unread: a conflict", corpusSummaryHas("the conflict of #")},
}

// corpusTitleStarts is whether a head's title starts with prefix.
func corpusTitleStarts(prefix string) func(corpusVerdict) bool {
	return func(v corpusVerdict) bool { return strings.HasPrefix(v.Title, prefix) }
}

// corpusSummaryHas is whether a head's summary holds text.
func corpusSummaryHas(text string) func(corpusVerdict) bool {
	return func(v corpusVerdict) bool { return strings.Contains(v.Summary, text) }
}

// corpusStackNotRead finds a stack not read in a summary, as against one not up to date.
var corpusStackNotRead = regexp.MustCompile(`the stack of #\d+[.;]`)

// TestMergeOrderNoOrderLeavesVerdicts holds Evaluate, over snapshots with no merge order, to the
// verdicts the merged base gave them before the window read any merge order. corpusGenerator
// draws corpusSize snapshots and their conflict answers from corpusSeed: pull requests at shared
// heads, stack runs, queued entries, unread facts, two projects and ranks of every priority. Each
// head's conclusion, title and summary must equal corpusPath, which corpusRewrite wrote at the
// commit its base field names. The generator sets no field the merge order adds to Snapshot, so
// after that change the corpus is still judged with no order input, and a verdict that differs is
// a change of the window where no order applies, which the change must fix rather than rewrite the
// file. The corpus holds corpusMinimum heads of each of corpusClasses.
//
// Negative control: making counts answer true for every pair of ranks fails it, naming the first
// snapshot and head whose verdict differs.
func TestMergeOrderNoOrderLeavesVerdicts(t *testing.T) {
	t.Parallel()
	snapshots, got := corpusJudge()
	corpusRequireClasses(t, got)
	if *updateCorpus {
		base := os.Getenv(corpusBaseEnv)
		if base == "" {
			t.Fatalf("set %s to the commit the verdicts are judged at, the merged base before any change of the merge order, to write %s", corpusBaseEnv, corpusPath)
		}
		data, err := corpusEncode(corpusFile{About: corpusAbout, Base: base, Seed: corpusSeed, Verdicts: got})
		if err != nil {
			t.Fatalf("encode the corpus: %v", err)
		}
		if err := os.WriteFile(corpusPath, data, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s: the verdicts of %d snapshots at %s, %d bytes", corpusPath, len(got), base, len(data))
		return
	}
	data, err := os.ReadFile(corpusPath)
	if err != nil {
		t.Fatalf("read %s, which %s=<base> %s writes at the merged base: %v", corpusPath, corpusBaseEnv, corpusRewrite, err)
	}
	var want corpusFile
	if err := json.Unmarshal(data, &want); err != nil {
		t.Fatalf("decode %s: %v", corpusPath, err)
	}
	if want.Seed != corpusSeed {
		t.Fatalf("%s was written from seed %v, and this corpus is drawn from %v", corpusPath, want.Seed, corpusSeed)
	}
	if len(want.Verdicts) != len(got) {
		t.Fatalf("%s holds the verdicts of %d snapshots, and the corpus has %d", corpusPath, len(want.Verdicts), len(got))
	}
	differing, first := 0, -1
	var diff string
	for k := range got {
		if d := corpusDiff(want.Verdicts[k], got[k]); d != "" {
			differing++
			if first < 0 {
				first, diff = k, d
			}
		}
	}
	if differing > 0 {
		input, err := json.Marshal(snapshots[first])
		if err != nil {
			t.Fatalf("encode snapshot %d: %v", first, err)
		}
		t.Fatalf("Evaluate judges %d of %d snapshots with no merge order differently from %s, written at the merged base %s.\n"+
			"The first is snapshot %d, %s\nSnapshot %d: %s",
			differing, len(got), corpusPath, want.Base, first, diff, first, input)
	}
}

// corpusJudge draws the corpus and answers each snapshot's verdicts, one list per snapshot in
// Evaluate's order.
func corpusJudge() ([]mergewindow.Snapshot, [][]corpusVerdict) {
	g := &corpusGenerator{src: rand.NewPCG(corpusSeed[0], corpusSeed[1])}
	snapshots := make([]mergewindow.Snapshot, corpusSize)
	verdicts := make([][]corpusVerdict, corpusSize)
	for k := range corpusSize {
		s, a := g.snapshot()
		snapshots[k] = s
		heads := mergewindow.Evaluate(s, a).Heads
		verdicts[k] = make([]corpusVerdict, 0, len(heads))
		for _, h := range heads {
			verdicts[k] = append(verdicts[k], corpusVerdict{Head: h.Head, Conclusion: h.Conclusion, Title: h.Title, Summary: h.Summary})
		}
	}
	return snapshots, verdicts
}

// corpusRequireClasses logs how many heads of verdicts each class of corpusClasses has, and fails
// for a class with fewer than corpusMinimum.
func corpusRequireClasses(t *testing.T, verdicts [][]corpusVerdict) {
	t.Helper()
	heads := 0
	counts := make([]int, len(corpusClasses))
	for _, snapshot := range verdicts {
		for _, v := range snapshot {
			heads++
			for c, class := range corpusClasses {
				if class.is(v) {
					counts[c]++
				}
			}
		}
	}
	t.Logf("%d heads in %d snapshots", heads, len(verdicts))
	for c, class := range corpusClasses {
		t.Logf("%-45s %5d", class.name, counts[c])
		if counts[c] < corpusMinimum {
			t.Errorf("the corpus holds %d heads of the class %q, fewer than %d", counts[c], class.name, corpusMinimum)
		}
	}
}

// corpusDiff names the first head of one snapshot whose verdict differs between want, the file's,
// and got, Evaluate's, and how; "" where none does.
func corpusDiff(want, got []corpusVerdict) string {
	for k := range max(len(want), len(got)) {
		switch {
		case k >= len(got):
			return fmt.Sprintf("head %s: the file holds its verdict, and Evaluate gives none", want[k].Head)
		case k >= len(want):
			return fmt.Sprintf("head %s: Evaluate gives a verdict the file does not hold", got[k].Head)
		case want[k].Head != got[k].Head:
			return fmt.Sprintf("head %s: Evaluate gives a verdict of head %s in its place", want[k].Head, got[k].Head)
		}
		for _, field := range []struct{ name, want, got string }{
			{"conclusion", want[k].Conclusion, got[k].Conclusion},
			{"title", want[k].Title, got[k].Title},
			{"summary", want[k].Summary, got[k].Summary},
		} {
			if field.want != field.got {
				return fmt.Sprintf("head %s: its %s differs.\nThe file: %q\nEvaluate: %q", want[k].Head, field.name, field.want, field.got)
			}
		}
	}
	return ""
}

// corpusEncode is the file's bytes in the form Biome's formatter keeps: two-space indents, each
// verdict an object of its own lines, and the seed on one line.
func corpusEncode(c corpusFile) ([]byte, error) {
	about, err := corpusJSON(c.About, "")
	if err != nil {
		return nil, err
	}
	base, err := corpusJSON(c.Base, "")
	if err != nil {
		return nil, err
	}
	verdicts, err := corpusJSON(c.Verdicts, "  ")
	if err != nil {
		return nil, err
	}
	return fmt.Appendf(nil, "{\n  \"about\": %s,\n  \"base\": %s,\n  \"seed\": [%d, %d],\n  \"verdicts\": %s\n}\n",
		about, base, c.Seed[0], c.Seed[1], verdicts), nil
}

// corpusJSON is v as JSON with no HTML escapes, indented by two spaces under prefix where prefix
// is not "", and on one line where it is.
func corpusJSON(v any, prefix string) (string, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if prefix != "" {
		e.SetIndent(prefix, "  ")
	}
	if err := e.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(b.String(), "\n"), nil
}

// corpusGenerator draws the corpus from one PCG stream. It reads only the stream's Uint64, whose
// algorithm math/rand/v2 fixes, and reduces each draw itself, so no change of the package's other
// methods between Go releases changes the corpus.
type corpusGenerator struct{ src *rand.PCG }

// intn is a draw of 0..n-1.
func (g *corpusGenerator) intn(n int) int { return int(g.src.Uint64() % uint64(n)) }

// chance is true percent times in 100.
func (g *corpusGenerator) chance(percent int) bool { return g.intn(100) < percent }

// pick is n distinct places of 0..size-1, in the order drawn.
func (g *corpusGenerator) pick(size, n int) []int {
	places := make([]int, size)
	for i := range places {
		places[i] = i
	}
	for i := range n {
		j := i + g.intn(size-i)
		places[i], places[j] = places[j], places[i]
	}
	return places[:n]
}

// commit is a commit no other of the snapshot's commits is: ten hex digits.
func (g *corpusGenerator) commit(used map[string]bool) string {
	for {
		c := fmt.Sprintf("%010x", g.src.Uint64()>>24)
		if !used[c] {
			used[c] = true
			return c
		}
	}
}

// corpusReadSince is the earliest start of a last complete read an unread repository names.
var corpusReadSince = time.Date(2026, 12, 5, 8, 0, 0, 0, time.UTC)

// snapshot draws one snapshot of acme/widgets in the shapes LoadWindowSnapshot and the evaluator
// give, and the conflict worker's answers to its questions. A few repositories are not read yet,
// or not read past GitHubReadBound, so their snapshots give way.
func (g *corpusGenerator) snapshot() (mergewindow.Snapshot, mergewindow.Answers) {
	used := map[string]bool{}
	s := mergewindow.Snapshot{Repo: "acme/widgets"}
	since := "GitHub not read since " + corpusReadSince.Add(time.Duration(g.intn(600))*time.Minute).Format(time.RFC3339)
	switch roll := g.intn(100); {
	case roll < 4:
		// No complete read yet, within the bound of the window's first pass.
		s.Unread = "GitHub not read yet"
	case roll < 7:
		// No complete read yet, past the bound.
		s.Unread, s.GiveWay = since, true
	default:
		s.DefaultBranch, s.BaseSHA = "main", g.commit(used)
		s.RequiredChecks = [][]string{{"ci-ok"}, {"ci-ok"}, {"ci-ok", "lint"}, nil}[g.intn(4)]
		if roll < 11 {
			// The last complete read started past the bound.
			s.Unread, s.GiveWay = since, true
		}
	}
	n := 1 + g.intn(7)
	prs := make([]mergewindow.PullRequest, n)
	for j, place := range g.pick(60, n) {
		number, head := place+1, g.commit(used)
		prs[j] = mergewindow.PullRequest{
			Number: number, Head: head, FactsHead: head, ChecksHead: head,
			HeadRef: fmt.Sprintf("b%d", number), BaseRef: "main", StackKnown: true,
		}
	}
	if n >= 2 && g.chance(55) {
		g.stack(prs, g.pick(n, 2+g.intn(min(n-1, 3))))
	}
	// queuedAliases are pull requests another shares its head with that enter the queue there.
	var queuedAliases []int
	if n >= 2 && g.chance(35) {
		for range 1 + g.intn(2) {
			pair := g.pick(n, 2)
			from, to := &prs[pair[0]], &prs[pair[1]]
			to.Head, to.FactsHead, to.ChecksHead = from.Head, from.Head, from.Head
			if g.chance(40) {
				// A fork's pull request, or a branch the reader did not select: no layer's branch.
				to.HeadRef = ""
			}
			if g.chance(30) {
				queuedAliases = append(queuedAliases, pair[0])
			}
		}
	}
	for j := range prs {
		g.facts(&prs[j], prs[:j], used)
	}
	for _, j := range queuedAliases {
		// A queue read found it at its head; a pull request with no facts row or no head has no
		// queue place to read.
		if p := &prs[j]; p.Head != "" && p.FactsHead != "" {
			p.Queued, p.QueueHead = true, p.Head
			p.Unread = slices.DeleteFunc(p.Unread, func(fact string) bool { return fact == mergewindow.UnreadQueue })
		}
	}
	s.PullRequests = prs
	switch roll := g.intn(100); {
	case roll < 3:
		s.MergeGroups = []string{g.commit(used), g.commit(used)}
	case roll < 17:
		s.MergeGroups = []string{g.commit(used)}
	}
	salt, conflictShare := g.src.Uint64(), 10+g.intn(35)
	return s, corpusAnswers(s, salt, conflictShare)
}

// stack makes the pull requests at members, bottom first, layers of one GitHub stack: each based
// on the branch of the layer below it, the bottom on the stack's trunk. Some layers' stacks were
// not read at their head and base, were read before a read that failed, are read in another stack
// or in none, and some chains break at a base branch no open pull request has.
func (g *corpusGenerator) stack(prs []mergewindow.PullRequest, members []int) {
	number, trunk := 100+g.intn(100), "main"
	if g.chance(10) {
		trunk = "release"
	}
	for k, j := range members {
		p := &prs[j]
		p.BaseRef = trunk
		if k > 0 {
			p.BaseRef = prs[members[k-1]].HeadRef
		}
		p.Stack = &mergewindow.StackPlace{Number: number, Trunk: trunk}
		switch roll := g.intn(100); {
		case roll < 7:
			p.StackKnown, p.Stack = false, nil
		case roll < 12:
			p.Unread = append(p.Unread, mergewindow.UnreadStack)
		case roll < 16:
			p.Stack = &mergewindow.StackPlace{Number: number + 1, Trunk: trunk}
		case roll < 19:
			p.Stack = nil
		}
	}
	if g.chance(6) {
		prs[members[len(members)-1]].BaseRef = fmt.Sprintf("gone-%d", number)
	}
}

// corpusBoards are the board ranks the corpus's issues take, few enough that two issues of one
// project share one.
var corpusBoards = []string{"A", "H", "M", "N", "T", "Z"}

// facts draws pull request p's rank and the facts Dispatch read of it: a draft, approvals at its
// head, at an older commit its head carries by forward merges or at one it does not, failed
// checks, checks and facts read at an older head or not at all, a queue place read at its head,
// at an older head or not read, other unread facts, no facts row, and no head commit.
func (g *corpusGenerator) facts(p *mergewindow.PullRequest, earlier []mergewindow.PullRequest, used map[string]bool) {
	p.Rank = g.rank(p.Number, earlier)
	p.Draft = g.chance(7)
	switch roll := g.intn(100); {
	case roll < 55:
		p.Approvals = []mergewindow.Approval{{Reviewer: "alice", Commit: p.Head}}
	case roll < 63:
		older := g.commit(used)
		p.Approvals = []mergewindow.Approval{{Reviewer: "alice", Commit: older}}
		p.CarriedFrom = map[string]bool{older: true}
	case roll < 70:
		p.Approvals = []mergewindow.Approval{{Reviewer: "alice", Commit: g.commit(used)}}
	case roll < 75:
		p.Approvals = []mergewindow.Approval{{Reviewer: "bob", Commit: g.commit(used)}, {Reviewer: "alice", Commit: p.Head}}
	}
	if g.chance(12) {
		p.FailedChecks = [][]string{{"ci-ok"}, {"lint"}, {mergewindow.CheckRunName}, {"CodeQL", "ci-ok"}}[g.intn(4)]
	}
	switch roll := g.intn(100); {
	case roll < 5:
		p.ChecksHead = ""
	case roll < 10:
		p.ChecksHead = g.commit(used)
	}
	if g.chance(5) {
		p.FactsHead = g.commit(used)
	}
	switch roll := g.intn(100); {
	case roll < 14:
		p.Queued, p.QueueHead = true, p.Head
		switch sub := g.intn(100); {
		case sub < 20:
			// The last queue read found it queued at an older head.
			p.QueueHead = g.commit(used)
			p.Unread = append(p.Unread, mergewindow.UnreadQueue)
		case sub < 30:
			// A later queue read failed.
			p.Unread = append(p.Unread, mergewindow.UnreadQueue)
		}
		if g.chance(30) {
			p.Approvals, p.CarriedFrom = nil, nil
		}
	case roll < 18:
		p.Unread = append(p.Unread, mergewindow.UnreadQueue)
		if g.chance(50) {
			p.QueueHead = g.commit(used)
		}
	}
	for _, fact := range []string{mergewindow.UnreadReviews, mergewindow.UnreadChecks, mergewindow.UnreadCarry} {
		if g.chance(3) {
			p.Unread = append(p.Unread, fact)
		}
	}
	switch roll := g.intn(100); {
	case roll < 3:
		// No facts row: the head row and its reviews alone, and the state unread.
		*p = mergewindow.PullRequest{
			Number: p.Number, Head: p.Head, HeadRef: p.HeadRef, BaseRef: p.BaseRef,
			Approvals: p.Approvals, Rank: p.Rank, Unread: []string{mergewindow.UnreadState},
		}
	case roll < 4:
		// A head row with no head commit, queued or with its queue place unread.
		p.Head, p.FactsHead, p.ChecksHead, p.QueueHead = "", "", "", ""
		p.Approvals, p.CarriedFrom, p.Queued, p.Unread = nil, nil, true, nil
		if g.chance(50) {
			p.Queued, p.Unread = false, []string{mergewindow.UnreadQueue}
		}
	}
}

// rank draws the delivery rank of pull request number: not read, no issue, the issue of an
// earlier pull request, or an issue of one of two projects at priority 0 to 4 or none.
func (g *corpusGenerator) rank(number int, earlier []mergewindow.PullRequest) mergewindow.DeliveryRank {
	switch roll := g.intn(100); {
	case roll < 7:
		return mergewindow.DeliveryRank{Unread: fmt.Sprintf("the Dispatch issue of #%d", number)}
	case roll < 15:
		return mergewindow.DeliveryRank{Known: true}
	case roll < 25 && len(earlier) > 0:
		if r := earlier[g.intn(len(earlier))].Rank; r.HasIssue {
			return r
		}
	}
	project := "ACME"
	if g.chance(40) {
		project = "OTHER"
	}
	r := mergewindow.DeliveryRank{
		Known: true, HasIssue: true, Project: project,
		IssueKey: fmt.Sprintf("%s-%d", project, 1+g.intn(400)), BoardRank: corpusBoards[g.intn(len(corpusBoards))],
	}
	if priority := g.intn(6); priority < 5 {
		r.Priority = &priority
	}
	return r
}

// corpusFiles are the files a conflict answer names, a backtick and a space among them.
var corpusFiles = []string{"go.mod", "internal/app/app.go", "docs/guide.md", "web/src/page.tsx", "a`b.txt", "notes and plans.md"}

// corpusStaleError is the conflict worker's error for a question whose lower layer its head does
// not hold.
const corpusStaleError = conflicts.StackNotUpToDatePrefix + " below is not an ancestor of head, so head's landing is not judged until head holds below"

// corpusAnswers is the conflict worker's answers for s: one for every question Evaluate could
// ask, landing any head on nothing or on any other head, against any other head or queue head,
// each drawn from salt and the question alone, so that no change of which questions Evaluate asks,
// or in what order, changes an answer. Some questions get no answer.
func corpusAnswers(s mergewindow.Snapshot, salt uint64, conflictShare int) mergewindow.Answers {
	var heads, protected []string
	for _, p := range s.PullRequests {
		if p.Head != "" && !slices.Contains(heads, p.Head) {
			heads = append(heads, p.Head)
		}
	}
	protected = slices.Clone(heads)
	for _, p := range s.PullRequests {
		if p.QueueHead != "" && !slices.Contains(protected, p.QueueHead) {
			protected = append(protected, p.QueueHead)
		}
	}
	a := mergewindow.Answers{}
	for _, below := range append([]string{""}, heads...) {
		for _, head := range heads {
			for _, guarded := range protected {
				if head == below || guarded == head {
					continue
				}
				key := mergewindow.ConflictKey{Base: s.BaseSHA, Below: below, Head: head, Protected: guarded}
				if answer, ok := corpusAnswer(key, salt, conflictShare); ok {
					a[key] = answer
				}
			}
		}
	}
	return a
}

// corpusAnswer is the answer to key, drawn from salt and key: none, a conflict of the change with
// the base, an error (a stack not up to date, twice as often, where key lands on a lower layer,
// else a failed read), a conflict in conflictShare of 100, else clean.
func corpusAnswer(key mergewindow.ConflictKey, salt uint64, conflictShare int) (conflicts.Answer, bool) {
	h := fnv.New64a()
	for _, part := range []string{key.Base, key.Below, key.Head, key.Protected} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	src := rand.NewPCG(salt, h.Sum64())
	draw := func(n int) int { return int(src.Uint64() % uint64(n)) }
	answer := conflicts.Answer{
		Question: conflicts.Question{Below: key.Below, Head: key.Head, Protected: key.Protected},
		Verdict:  conflicts.VerdictClean, Files: []string{}, Method: conflicts.MethodVersion,
	}
	errorsEnd := 20
	if key.Below != "" {
		errorsEnd = 26
	}
	switch roll := draw(100); {
	case roll < 8:
		return conflicts.Answer{}, false
	case roll < 14:
		answer.Verdict = conflicts.VerdictChangeConflictsBase
	case roll < errorsEnd:
		answer.Verdict, answer.Error = conflicts.VerdictError, "fetch the head: exit status 128"
		if key.Below != "" {
			answer.Error = corpusStaleError
		}
	case roll < errorsEnd+conflictShare:
		answer.Verdict = conflicts.VerdictConflict
		for range draw(3) {
			if file := corpusFiles[draw(len(corpusFiles))]; !slices.Contains(answer.Files, file) {
				answer.Files = append(answer.Files, file)
			}
		}
		slices.Sort(answer.Files)
		answer.FileCount = len(answer.Files)
	}
	return answer, true
}
