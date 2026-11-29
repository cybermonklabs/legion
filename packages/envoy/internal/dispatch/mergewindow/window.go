package mergewindow

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// Snapshot is one repository's window as Dispatch read it: its default branch and that branch's
// head, the checks its rules require, its open pull requests the window reads (LoadWindowSnapshot
// in delivery), the heads of its open merge groups, and, in Unread, why its GitHub facts cannot be
// trusted as a whole ("" when they can).
type Snapshot struct {
	Repo, DefaultBranch, BaseSHA string
	RequiredChecks               []string
	PullRequests                 []PullRequest
	MergeGroups                  []string
	Unread                       string // "" or "GitHub not read since <time>"
}

// ConflictKey names one conflict question at one base: does landing Head, on top of Below landed
// on Base ("" for nothing below), add a conflict to Protected.
type ConflictKey struct{ Base, Below, Head, Protected string }

// Answers holds the conflict worker's answers by their question.
type Answers map[ConflictKey]conflicts.Answer

// VerdictKind is what the window says of one pull request.
type VerdictKind int

const (
	// Free: no ready pull request of higher delivery rank conflicts with it.
	Free VerdictKind = iota
	// Queued: it is in the merge queue, and queued work lands (R4).
	Queued
	// ConflictsWithBase: its change conflicts with the default branch, so GitHub holds it until
	// the branch is merged in, and the window cannot judge it until then.
	ConflictsWithBase
	// MergeGroup: a merge group's commit, whose queued pull requests land.
	MergeGroup
	// Held: its merge would add a conflict to a ready pull request of higher rank (R3).
	Held
	// NotJudged: a fact the verdict needs was not read (R8).
	NotJudged
)

// Holder is a ready pull request of higher rank that a pull request's merge would add a conflict
// to: Number is the holder, Layer the layer of the landing run whose change conflicts (the pull
// request itself outside a stack), and Files the files git names.
type Holder struct {
	Number, Layer int
	Files         []string
}

// PullRequestVerdict is the window's verdict of one pull request, and its line in its head's
// summary.
type PullRequestVerdict struct {
	Number  int
	Kind    VerdictKind
	Holders []Holder
	Unread  []string
	Line    string
}

// HeadVerdict is the check run one head gets: GitHub keeps one verdict for a commit, so the pull
// requests that share a head share it (R6).
type HeadVerdict struct {
	Head, Conclusion, Title, Summary string
	PullRequests                     []PullRequestVerdict
}

// maxChain is the most layers a landing run may have: a longer chain is broken.
const maxChain = 30

// window is a snapshot read once for Needed and Evaluate: each pull request by its place, in
// number order, with what the rule reads of it.
type window struct {
	s          Snapshot
	prs        []PullRequest
	readiness  []Readiness
	trunk      []string
	trunkKnown []bool
	// chain is each pull request's landing run, bottom first; nil where it is broken.
	chain [][]int
	// reach is every layer each pull request's chain walked onto, a broken chain's included.
	reach []map[int]bool
}

func newWindow(s Snapshot) *window {
	prs := slices.Clone(s.PullRequests)
	slices.SortFunc(prs, func(a, b PullRequest) int { return cmp.Compare(a.Number, b.Number) })
	w := &window{s: s, prs: prs, readiness: make([]Readiness, len(prs)), trunk: make([]string, len(prs)),
		trunkKnown: make([]bool, len(prs)), chain: make([][]int, len(prs)), reach: make([]map[int]bool, len(prs))}
	// The open pull request a chain steps onto for a branch: the lowest number of those whose head
	// branch it is, which share its head. A pull request with no head branch of the repository (a
	// fork's, LoadWindowSnapshot) is no layer.
	byHeadRef := map[string]int{}
	for i, p := range prs {
		if _, ok := byHeadRef[p.HeadRef]; !ok && p.HeadRef != "" {
			byHeadRef[p.HeadRef] = i
		}
	}
	for i, p := range prs {
		w.readiness[i] = Ready(p, s.RequiredChecks)
		w.trunk[i], w.trunkKnown[i] = trunkOf(p, s.DefaultBranch)
		w.chain[i], w.reach[i] = w.walk(i, byHeadRef)
	}
	return w
}

// trunkOf is the branch p lands on: its stack's trunk, or its base outside a stack. A stack not
// read at p's head and base leaves the trunk unknown unless the base is the default branch.
func trunkOf(p PullRequest, defaultBranch string) (string, bool) {
	switch {
	case p.StackKnown && p.Stack != nil:
		return p.Stack.Trunk, true
	case p.StackKnown, defaultBranch != "" && p.BaseRef == defaultBranch:
		return p.BaseRef, true
	}
	return "", false
}

// walk follows pull request i's chain down by base branch to its trunk (the default branch
// where its trunk is unknown), and answers its layers bottom first, or nil where a step finds
// no open pull request or the chain passes maxChain, with every layer the walk reached.
func (w *window) walk(i int, byHeadRef map[string]int) ([]int, map[int]bool) {
	target := w.trunk[i]
	if !w.trunkKnown[i] {
		target = w.s.DefaultBranch
	}
	layers := []int{i}
	reach := map[int]bool{i: true}
	for at := i; w.prs[at].BaseRef != target; {
		below, ok := byHeadRef[w.prs[at].BaseRef]
		if !ok || len(layers) == maxChain || reach[below] {
			return nil, reach
		}
		layers = append(layers, below)
		reach[below] = true
		at = below
	}
	slices.Reverse(layers)
	return layers, reach
}

// subject is whether pull request i gets a verdict (Decision 4): open, not a draft, with a
// standing approval at any commit or a place in the queue, and landing on the default branch or
// on a trunk not read.
func (w *window) subject(i int) bool {
	p := w.prs[i]
	if !p.Queued && (p.Draft || len(p.Approvals) == 0) {
		return false
	}
	return !w.trunkKnown[i] || w.trunk[i] == w.s.DefaultBranch
}

// queued is whether pull request i is in the merge queue by a queue fact that was read.
func (w *window) queued(i int) bool {
	return w.prs[i].Queued && !slices.Contains(w.prs[i].Unread, UnreadQueue)
}

// holder is whether pull request i holds lower ones: ready, and landing on the default branch.
func (w *window) holder(i int) bool {
	return w.readiness[i].Ready && w.trunkKnown[i] && w.trunk[i] == w.s.DefaultBranch
}

// unread is whether pull request i may hold lower ones but a fact that says so was not read:
// its readiness names one, or it is ready on a trunk not read. A pull request with no standing
// approval and no queue place, neither of them unread, cannot be ready, whatever else is unread.
func (w *window) unread(i int) bool {
	p := w.prs[i]
	maybe := p.Queued || len(p.Approvals) > 0 || slices.Contains(p.Unread, UnreadReviews) || slices.Contains(p.Unread, UnreadQueue)
	return maybe && (w.readiness[i].Unread != "" || w.readiness[i].Ready && !w.trunkKnown[i])
}

// sameStack is whether pull requests i and j are in one stack: they share a stack read at their
// heads, or one's chain reaches the other.
func (w *window) sameStack(i, j int) bool {
	a, b := w.prs[i], w.prs[j]
	if a.StackKnown && b.StackKnown && a.Stack != nil && b.Stack != nil && a.Stack.Number == b.Stack.Number {
		return true
	}
	return w.reach[i][j] || w.reach[j][i]
}

// counts is whether q counts against layer x: q ranks above it, or either rank was not read.
func counts(q, x DeliveryRank) bool {
	return !q.Known || !x.Known || CompareRank(q, x) == Above
}

// question is one question step 4 asks for subject p: the layer x of its landing run and q.
type question struct {
	x, q int
	key  ConflictKey
}

// questions is every question step 4 asks for subject i, in the landing run's order and then
// q's number: for each layer x, each holder or unread q at another head, outside i's stack,
// that counts against x. A queued subject, and one whose trunk is unknown or whose chain is
// broken, asks none.
func (w *window) questions(i int) []question {
	if w.queued(i) || !w.trunkKnown[i] || w.chain[i] == nil {
		return nil
	}
	var asked []question
	below := ""
	for _, x := range w.chain[i] {
		for q := range w.prs {
			if q == i || w.prs[q].Head == w.prs[i].Head || w.prs[q].Head == w.prs[x].Head || w.sameStack(i, q) {
				continue
			}
			if !w.holder(q) && !w.unread(q) || !counts(w.prs[q].Rank, w.prs[x].Rank) {
				continue
			}
			asked = append(asked, question{x: x, q: q, key: ConflictKey{Base: w.s.BaseSHA, Below: below, Head: w.prs[x].Head, Protected: w.prs[q].Head}})
		}
		below = w.prs[x].Head
	}
	return asked
}

// Needed is every conflict question Evaluate reads for s, for holders and unread pull requests
// alike, each once, at s.BaseSHA.
func Needed(s Snapshot) []conflicts.Question {
	w := newWindow(s)
	seen := map[conflicts.Question]bool{}
	var needed []conflicts.Question
	for i := range w.prs {
		if !w.subject(i) {
			continue
		}
		for _, q := range w.questions(i) {
			c := conflicts.Question{Below: q.key.Below, Head: q.key.Head, Protected: q.key.Protected}
			if !seen[c] {
				seen[c] = true
				needed = append(needed, c)
			}
		}
	}
	return needed
}

// judgement is one subject's own verdict before its head is judged.
type judgement struct {
	kind    VerdictKind
	holders []Holder
	unread  []string
}

// facts collects unread facts in the order found, each once.
type facts []string

func (f *facts) add(fact string) {
	if fact != "" && !slices.Contains(*f, fact) {
		*f = append(*f, fact)
	}
}

// judge is subject i's own verdict, by Evaluate's step 4 and step 5.
func (w *window) judge(i int, a Answers) judgement {
	p := w.prs[i]
	if w.queued(i) {
		return judgement{kind: Queued}
	}
	if !w.trunkKnown[i] || w.chain[i] == nil {
		return judgement{kind: NotJudged, unread: []string{fmt.Sprintf("the stack of #%d", p.Number)}}
	}
	asked := w.questions(i)
	var unread facts
	if w.s.Unread != "" && len(asked) > 0 {
		unread.add(w.s.Unread)
	}
	var holders []Holder
	baseConflict := false
	for _, q := range asked {
		x, other := w.prs[q.x], w.prs[q.q]
		answer, ok := a[q.key]
		switch {
		case !ok || answer.Verdict != conflicts.VerdictConflict && answer.Verdict != conflicts.VerdictClean && answer.Verdict != conflicts.VerdictChangeConflictsBase:
			if w.unread(q.q) {
				unread.add(fmt.Sprintf("the state of #%d", other.Number))
			} else {
				unread.add(fmt.Sprintf("the conflict of #%d with #%d", x.Number, other.Number))
			}
		case answer.Verdict == conflicts.VerdictChangeConflictsBase:
			baseConflict = true
		case answer.Verdict == conflicts.VerdictConflict:
			if w.holder(q.q) && x.Rank.Known && other.Rank.Known {
				holders = append(holders, Holder{Number: other.Number, Layer: x.Number, Files: slices.Clone(answer.Files)})
				continue
			}
			if !x.Rank.Known {
				unread.add(x.Rank.Unread)
			}
			if !other.Rank.Known {
				unread.add(other.Rank.Unread)
			}
			if w.unread(q.q) {
				unread.add(fmt.Sprintf("the state of #%d", other.Number))
			}
		}
	}
	switch {
	case len(holders) > 0:
		return judgement{kind: Held, holders: holders, unread: unread}
	case len(unread) > 0:
		return judgement{kind: NotJudged, unread: unread}
	case baseConflict:
		return judgement{kind: ConflictsWithBase}
	}
	return judgement{kind: Free}
}

// score orders a verdict's weight at a shared head: a hold above an unread fact above a pass.
func score(k VerdictKind) int {
	switch k {
	case Held:
		return 2
	case NotJudged:
		return 1
	}
	return 0
}

// Evaluate is the window's verdict of each head of s: one for each head a subject is at, and one
// for each merge group, by the rule plan-window-md's "Evaluate's rule" states, with a in place
// of the conflict worker. A head several subjects share is judged once, at the rank of its
// highest-ranked ready subject (R6): every subject at it but a queued one shows the verdict of
// that top subject, and with tied tops the head is held only when every top is. With no ready
// subject at it, each keeps its own verdict, and the head fails when one is Held or Not judged.
func Evaluate(s Snapshot, a Answers) []HeadVerdict {
	w := newWindow(s)
	var heads []string
	at := map[string][]int{}
	for i, p := range w.prs {
		if !w.subject(i) {
			continue
		}
		if _, ok := at[p.Head]; !ok {
			heads = append(heads, p.Head)
		}
		at[p.Head] = append(at[p.Head], i)
	}
	verdicts := make([]HeadVerdict, 0, len(heads)+len(s.MergeGroups))
	for _, head := range heads {
		verdicts = append(verdicts, w.judgeHead(head, at[head], a))
	}
	for _, group := range s.MergeGroups {
		verdicts = append(verdicts, mergeGroupVerdict(group))
	}
	slices.SortFunc(verdicts, func(x, y HeadVerdict) int { return cmp.Compare(x.Head, y.Head) })
	return verdicts
}

// judgeHead is the verdict of head, at which the subjects members are, in number order.
func (w *window) judgeHead(head string, members []int, a Answers) HeadVerdict {
	own := make([]judgement, len(members))
	for k, i := range members {
		own[k] = w.judge(i, a)
	}
	tops := w.tops(members)
	judged := slices.Clone(own)
	if len(tops) > 0 {
		best := 2
		for _, k := range tops {
			best = min(best, score(own[k].kind))
		}
		var holders []Holder
		var unread facts
		for _, k := range tops {
			if score(own[k].kind) != best {
				continue
			}
			// Tied tops at one head meet one holder through one change, which each names as its
			// own layer: the holder is kept once for each head of a layer it conflicts with.
			for _, h := range own[k].holders {
				if !slices.ContainsFunc(holders, func(o Holder) bool { return o.Number == h.Number && w.headOfNumber(o.Layer) == w.headOfNumber(h.Layer) }) {
					holders = append(holders, h)
				}
			}
			for _, f := range own[k].unread {
				unread.add(f)
			}
		}
		for k, i := range members {
			switch {
			case w.queued(i):
			case best == 2:
				judged[k] = judgement{kind: Held, holders: holders}
			case best == 1:
				judged[k] = judgement{kind: NotJudged, unread: unread}
			case score(own[k].kind) != 0:
				judged[k] = judgement{kind: Free}
			default:
				judged[k] = judgement{kind: own[k].kind}
			}
		}
	}
	verdict := HeadVerdict{Head: head, Conclusion: "success", PullRequests: make([]PullRequestVerdict, len(members))}
	for k, i := range members {
		j := judged[k]
		verdict.PullRequests[k] = PullRequestVerdict{Number: w.prs[i].Number, Kind: j.kind, Holders: j.holders, Unread: j.unread}
		if j.kind == Held || j.kind == NotJudged {
			verdict.Conclusion = "failure"
		}
	}
	topNumbers := make([]int, len(tops))
	for n, k := range tops {
		topNumbers[n] = w.prs[members[k]].Number
	}
	for k, i := range members {
		verdict.PullRequests[k].Line = w.line(i, verdict.PullRequests[k], topNumbers)
	}
	verdict.Title = headTitle(verdict.PullRequests, w.s.DefaultBranch, topNumbers)
	verdict.Summary = summary(verdict.PullRequests)
	return verdict
}

// tops is the places in members of the ready subjects no ready subject at the head ranks
// strictly above: the rank the head is judged at. A rank not read is above none and below none.
func (w *window) tops(members []int) []int {
	var tops []int
	for k, i := range members {
		if !w.readiness[i].Ready {
			continue
		}
		above := slices.ContainsFunc(members, func(j int) bool {
			return w.readiness[j].Ready && w.prs[j].Rank.Known && w.prs[i].Rank.Known && CompareRank(w.prs[j].Rank, w.prs[i].Rank) == Above
		})
		if !above {
			tops = append(tops, k)
		}
	}
	return tops
}
