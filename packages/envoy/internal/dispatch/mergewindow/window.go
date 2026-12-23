package mergewindow

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// Snapshot is one repository's window as Dispatch read it: its default branch and that branch's
// head, the checks its rules require, its open pull requests the window reads (LoadWindowSnapshot
// in delivery), the heads of its open merge groups, its merge queue as the last read of the queue
// found it, front first, with QueueUnread naming the queue where no read of it is recorded ("" where
// one is), the repository's queue cap (QueueCaps.Apply; 0 for none), the deployment's approval
// check as LoadWindowSnapshot in delivery loads it (Attributor.WithApprovalCheck; Name "" for
// none), which with RequiredChecks decides the repository's approval source
// (ApprovalCheck.CheckMode, Ready), and, in Unread, why its GitHub facts cannot be trusted as a
// whole ("" when they can). GiveWay is whether GitHubReadBound has passed with no complete read
// (BuildSnapshot, GiveWayUnreadSince): every subject not queued then gives way (GivesWay).
// Published is, of the heads of the pull requests whose queue move waits for a read, those at
// which a merge-window run is published (merge_window_verdicts), which a keep needs
// (keptAsRecorded); the evaluator fills it. Rules is what the last complete read of the default
// branch's rules found beside the names they require. Private is whether that read found the
// repository private: false where it found it public or no read recorded it, so the check run
// writes rank text for every reader of a public repository (rankText). Bot is the merge bot's
// facts of a repository whose bot mode is not off (BotView.Facts), nil for any other; the
// evaluator fills it too.
type Snapshot struct {
	Repo, DefaultBranch, BaseSHA string
	RequiredChecks               []string
	Rules                        BranchRules `json:",omitzero"`
	Private                      bool        `json:",omitempty"`
	BotHeadChecks                bool        `json:",omitempty"`
	ApprovalCheck                ApprovalCheck
	PullRequests                 []PullRequest
	MergeGroups                  []string
	Queue                        []QueueEntry
	QueueUnread                  string
	QueueCap                     int
	Unread                       string
	GiveWay                      bool
	readAt                       *time.Time
	Published                    []string
	Bot                          *BotFacts `json:",omitempty"`
	approvalCarry                map[conflicts.ForwardMergePair]rankEligibility
}

// BranchRules is what a complete read of a branch's rules found beside the names they require: by
// required status check, the integration_id of each App a rule takes it from alone (CheckApps, a
// check no rule pins to an App absent), and whether a merge_queue rule applies (MergeQueue). Read
// is false where no read recorded them, as a read of a release before them records neither; a
// reader then knows neither which App a check needs nor whether a merge queue applies.
type BranchRules struct {
	Read       bool
	CheckApps  map[string][]int64 `json:",omitempty"`
	MergeQueue bool
}

// ConflictKey names one conflict question at one base: does landing Head, on top of Below landed
// on Base ("" for nothing below), add a conflict to Protected.
type ConflictKey struct{ Base, Below, Head, Protected string }

// Answers holds the conflict worker's answers by their question.
type Answers map[ConflictKey]conflicts.Answer

func answered(a conflicts.Answer) bool {
	return a.Verdict == conflicts.VerdictConflict || a.Verdict == conflicts.VerdictClean || a.Verdict == conflicts.VerdictChangeConflictsBase
}

// VerdictKind is what the window says of one pull request.
type VerdictKind int

const (
	// Free: no ready pull request of higher delivery rank, and no merge-queue entry confirmed at its
	// head on the default branch outside its stack, conflicts with it.
	Free VerdictKind = iota
	// Queued: it is in the merge queue, and queued work lands.
	Queued
	// ConflictsWithBase: its change conflicts with the default branch, so GitHub holds it until
	// the branch is merged in, and the window cannot judge it until then.
	ConflictsWithBase
	// MergeGroup: a merge group's commit, whose queued pull requests land.
	MergeGroup
	// Held: its merge would add a conflict to a ready pull request of higher rank or to a
	// merge-queue entry confirmed at its head on the default branch (queueHolder).
	Held
	// NotJudged: a fact the verdict needs was not read.
	NotJudged
	// GivesWay: GitHubReadBound has passed with no complete read (Snapshot.GiveWay). The verdict
	// is a success that holds no head.
	GivesWay
	// WaitsForCap: every other rule frees it, and the merge queue has no place for it at its
	// rank under the repository's queue cap.
	WaitsForCap
	// WaitsForLayer: every other rule frees it, and under the repository's queue cap it waits for
	// a layer below it in its stack that is neither in the merge queue nor freed, since GitHub's
	// merge queue takes a stack bottom layer first: it waits for that layer, not for the cap.
	WaitsForLayer
)

// Holder is a ready pull request of higher effective rank on the default branch, or a merge-queue
// entry confirmed at its head on the default branch, that a pull request's merge would add a
// conflict to: Number is the holder, Layer the layer of the landing run whose change conflicts
// (the pull request itself outside a stack), and Files the files git names.
type Holder struct {
	Number, Layer int
	Files         []string
}

// PullRequestVerdict is the window's verdict of one pull request, and its line in its head's
// summary. Wait is what a pull request that waits for the queue cap (WaitsForCap) waits on.
type PullRequestVerdict struct {
	Number     int
	Kind       VerdictKind
	Holders    []Holder
	Unread     []string
	Causes     map[string]string
	Wait       CapWait
	LowerLayer int
	Line       string
}

// CapWait is what a pull request that waits for the queue cap (WaitsForCap) waits on when judged.
// Length is the queue's length and Cap is its cap. Length may reach or pass Cap.
//
// Taken lists the numbers of the pull requests that take a place first.
// Given counts the places given to heads above it in this pass.
// Needed counts the places its own head needs.
// Taken is complete before any wait is made and shared by the pass's waits.
//
// Above counts pull requests, ready or not,
// that wait above it: each that waits for the cap before it, and each layer that waits for layers
// below it that each wait for the cap or are so counted, since that layer takes a place right after
// them. A layer that waits for a layer below it that cannot be freed in the pass, or that is Not
// judged, takes no next place and is not counted.
type CapWait struct {
	Length, Cap, Above int
	Taken              []int
	Given, Needed      int
}

// HeadVerdict is the check run one head gets: GitHub keeps one verdict for a commit, so the pull
// requests that share a head share it. Rank is the delivery rank its post is ordered by
// (installationOrder): the highest effective rank of a pull request at the head that was read, by
// postOrder, and a rank not read where none was read or the head is a merge group's. Kept is
// whether the run published at the head stays as it is, nothing posted there, whatever the rest
// says: under a queue cap, a pull request at it that the recorded queue names has a queue move that
// waits for a read, a run is published there, and the head's own verdict is one the cap alone
// decides (kept).
type HeadVerdict struct {
	Head, Conclusion, Title, Summary string
	Kept                             bool
	PullRequests                     []PullRequestVerdict
	Rank                             DeliveryRank
}

// Evaluation is Evaluate's answer: the verdict of each head, and the admission list, the pull
// requests every rule of the window but the queue cap frees. The pass's log carries the list
// (admissionLog), and it is what a later enqueuer or a page of the repository's queue would read.
// While places are short, the list is in the order the cap gives them places (admit); else it is
// in the order of the heads.
type Evaluation struct {
	Judgement        int64
	PassAt           time.Time
	InputFingerprint string
	Heads            []HeadVerdict
	Admissions       []Admission
}

// Admission is one pull request of the admission list, at its head: Free where its head gets a
// success, WaitsForCap where it waits for a place, WaitsForLayer where it waits for a layer below
// it in its stack, NotJudged where the cap could not judge it or its head's check is Not judged,
// and Held where its head's check is held by another pull request at it; a pull request at a head
// kept as published (HeadVerdict.Kept) has none. Reason says why, in the words of its line. Rank
// is its effective rank, each rank it counts at with its board rank, naming an issue of a private
// project too, so only operators read it (admissionRank); Readiness is its readiness as its line
// says it; Since is when it became ready (zero where no time is recorded). The pass's log carries
// all of it (admissionLog).
type Admission struct {
	Number          int
	Head            string
	Kind            VerdictKind
	Reason          string
	Rank, Readiness string
	Since           time.Time
}

const maxChain = 30

type window struct {
	s          Snapshot
	checkMode  bool
	prs        []PullRequest
	readiness  []Readiness
	priority   []rankEligibility
	trunk      []string
	trunkKnown []bool
	chain      [][]int
	reach      []map[int]bool
	sources    []rankSources
	runSources [][]int
	atHead     map[string][]int
	flying     []bool
}

type rankSources struct {
	judged, holds []int
}

func newWindow(s Snapshot) *window {
	prs := slices.Clone(s.PullRequests)
	slices.SortFunc(prs, func(a, b PullRequest) int { return cmp.Compare(a.Number, b.Number) })
	w := &window{s: s, checkMode: s.ApprovalCheck.CheckMode(s.RequiredChecks), prs: prs, readiness: make([]Readiness, len(prs)), priority: make([]rankEligibility, len(prs)),
		trunk: make([]string, len(prs)), trunkKnown: make([]bool, len(prs)), chain: make([][]int, len(prs)), reach: make([]map[int]bool, len(prs)),
		sources: make([]rankSources, len(prs)), runSources: make([][]int, len(prs)), atHead: map[string][]int{}, flying: make([]bool, len(prs))}
	byHeadRef := layersByHeadRef(prs)
	required := s.RequiredChecks
	if s.BotHeadChecks {
		required = RequiredHeadChecks(required)
	}
	var approvalCheck ApprovalCheck
	if w.checkMode {
		approvalCheck = s.ApprovalCheck
	}
	for i, p := range prs {
		w.readiness[i] = ReadyWithChecks(p, s.RequiredChecks, required, s.Rules.CheckApps, s.ApprovalCheck)
		if s.BotHeadChecks && !queuedAndRead(p) && w.readiness[i].Ready {
			if name, failed := FirstUnsuccessfulCheck(p, required, s.Rules.CheckApps); failed {
				w.readiness[i] = Readiness{Failed: name, Reason: "the required check " + name + " has no successful run at " + p.Head[:min(7, len(p.Head))]}
			}
		}
		w.priority[i] = w.approvalRank(p, w.readiness[i])
		if settledNotReady(p, w.readiness[i], required, s.Rules.CheckApps, approvalCheck, s.BotHeadChecks) {
			w.priority[i] = rankExcluded
		}
		w.trunk[i], w.trunkKnown[i] = trunkOf(p, s.DefaultBranch)
		w.chain[i], w.reach[i] = w.walk(i, byHeadRef)
		w.sources[i].judged = []int{i}
		w.atHead[p.Head] = append(w.atHead[p.Head], i)
		w.flying[i] = s.Bot != nil && p.Head != "" && slices.Contains(s.Bot.InFlight, HeadRef{Number: p.Number, Head: p.Head})
	}
	w.lend()
	for i := range prs {
		for _, layer := range w.chain[i] {
			if !w.readiness[layer].Ready {
				continue
			}
			for _, source := range w.sources[layer].judged {
				if !slices.Contains(w.runSources[i], source) {
					w.runSources[i] = append(w.runSources[i], source)
				}
			}
		}
	}
	return w
}

func layersByHeadRef(prs []PullRequest) map[string]int {
	byHeadRef, ambiguous := map[string]int{}, map[string]bool{}
	for i, p := range prs {
		if p.HeadRef == "" {
			continue
		}
		if _, seen := byHeadRef[p.HeadRef]; seen {
			ambiguous[p.HeadRef] = true
		}
		byHeadRef[p.HeadRef] = i
	}
	for ref := range ambiguous {
		delete(byHeadRef, ref)
	}
	return byHeadRef
}

func (w *window) lend() {
	for u := range w.prs {
		if !w.readyOnDefault(u) {
			continue
		}
		run := w.stackRun(u)
		for _, layer := range run[:max(len(run)-1, 0)] {
			w.sources[layer].judged = append(w.sources[layer].judged, u)
		}
	}
	for i, sources := range w.sources {
		w.sources[i].holds = sources.judged
		if slices.ContainsFunc(sources.judged[1:], func(u int) bool { return !w.rankReady(u) }) {
			w.sources[i].holds = slices.DeleteFunc(slices.Clone(sources.judged), func(u int) bool {
				return u != i && !w.rankReady(u)
			})
		}
	}
}

func (w *window) stackLending() []deliveryrank.StackLending {
	var lending []deliveryrank.StackLending
	for lower := range w.prs {
		low := &w.prs[lower]
		if !low.Rank.Known || !low.Rank.HasIssue {
			continue
		}
		for _, u := range w.sources[lower].holds[1:] {
			up := &w.prs[u]
			if u == lower || !up.Rank.Known || !up.Rank.HasIssue || up.Rank.IssueKey == low.Rank.IssueKey {
				continue
			}
			stack, ok := w.nativeStack(u)
			if !ok || stack.Number <= 0 || stack.Trunk == "" {
				continue
			}
			lending = append(lending, deliveryrank.StackLending{
				Issue: low.Rank.IssueKey, PullRequest: deliveryrank.PullRequestRef{Repository: w.s.Repo, Number: low.Number},
				Lender: up.Rank.IssueKey, LenderPullRequest: deliveryrank.PullRequestRef{Repository: w.s.Repo, Number: up.Number},
				Stack: deliveryrank.StackRef{Repository: w.s.Repo, Number: stack.Number, Trunk: stack.Trunk},
			})
		}
	}
	return lending
}

func (w *window) stackRun(u int) []int {
	run := w.chain[u]
	if len(run) <= 1 {
		return run
	}
	stack, ok := w.nativeStack(u)
	if !ok {
		return nil
	}
	for _, x := range run {
		if other, read := w.nativeStack(x); read && other != stack {
			return nil
		}
	}
	return run
}

func stackReadNow(p PullRequest) bool {
	return p.StackKnown && !slices.Contains(p.Unread, UnreadStack)
}

func (w *window) nativeStack(i int) (StackPlace, bool) {
	p := w.prs[i]
	if p.Stack == nil || !stackReadNow(p) {
		return StackPlace{}, false
	}
	return *p.Stack, true
}

func trunkOf(p PullRequest, defaultBranch string) (string, bool) {
	if stackReadNow(p) {
		if p.Stack != nil {
			return p.Stack.Trunk, true
		}
		return p.BaseRef, true
	}
	if defaultBranch != "" && p.BaseRef == defaultBranch {
		return p.BaseRef, true
	}
	return "", false
}

// Trunk is where a pull request lands as the window reads its stack now: Known is whether its
// trunk was read (trunkOf), Branch is that trunk, and Run is its landing run of pull request
// numbers, bottom first and ending at the pull request itself, where its stack shows the run now
// (stackRun), nil where it shows none. A pull request based on its trunk is a run of itself.
type Trunk struct {
	Known  bool
	Branch string
	Run    []int
}

// Trunks is each pull request of s's Trunk, by number, read as the window reads it, so a reader
// outside the window takes a stack as the verdict and the rank do.
func Trunks(s Snapshot) map[int]Trunk {
	w := newWindow(s)
	trunks := make(map[int]Trunk, len(w.prs))
	for i, p := range w.prs {
		t := Trunk{Known: w.trunkKnown[i], Branch: w.trunk[i]}
		for _, layer := range w.stackRun(i) {
			t.Run = append(t.Run, w.prs[layer].Number)
		}
		trunks[p.Number] = t
	}
	return trunks
}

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

func (w *window) subject(i int) bool {
	p := w.prs[i]
	if !p.Queued && (p.Draft || w.s.Bot == nil && !w.approvalEvidence(p)) {
		return false
	}
	return w.mayLandOnDefault(i)
}

func (w *window) approvalEvidence(p PullRequest) bool {
	return approvalEvidence(w.checkMode, p)
}

func checkEvidence(p PullRequest) bool {
	return p.ApprovalCheck != nil || slices.Contains(p.Unread, UnreadApprovalCheck)
}

func (w *window) mayLandOnDefault(i int) bool {
	return w.s.DefaultBranch == "" || !w.trunkKnown[i] || w.trunk[i] == w.s.DefaultBranch
}

func (w *window) queued(i int) bool {
	return queuedAndRead(w.prs[i])
}

func (w *window) readyOnDefault(i int) bool {
	return w.readiness[i].Ready && w.trunkKnown[i] && w.trunk[i] == w.s.DefaultBranch && !w.stackUnread(i) && w.botTakes(i)
}
func (w *window) rankReady(i int) bool {
	return w.readiness[i].Ready && w.priority[i] == rankEligible
}

func (w *window) holder(i int) bool {
	return w.priority[i] == rankEligible && w.readyOnDefault(i)
}

func (w *window) stackUnread(i int) bool {
	return len(w.chain[i]) > 1 && w.stackRun(i) == nil
}

func (w *window) botTakes(i int) bool {
	if w.s.Bot == nil || w.queued(i) {
		return true
	}
	return w.s.Bot.Takes[w.prs[i].Number].Take
}

func (w *window) maySetRank(i int) bool {
	return (w.rankReady(i) || w.readiness[i].Ready && len(w.chain[i]) > 1) &&
		w.trunkKnown[i] && w.trunk[i] == w.s.DefaultBranch && !w.queued(i) && !w.flying[i]
}

func (w *window) botUnread(i int) string {
	if w.s.Bot == nil || !w.maySetRank(i) {
		return ""
	}
	return w.s.Bot.Takes[w.prs[i].Number].Unread
}

func (w *window) inFlight(i int) bool {
	return w.flying[i] && w.mayLandOnDefault(i)
}

func (w *window) unread(i int) bool {
	p := w.prs[i]
	switch {
	case w.priority[i] == rankExcluded, !w.mayLandOnDefault(i) && !QueuePlaceUnread(p):
		return false
	case w.priority[i] == rankCarryUnread:
		return true
	}
	maybe := p.Queued || w.approvalEvidence(p) || QueuePlaceUnread(p)
	return maybe && (w.readiness[i].Unread != "" ||
		w.readiness[i].Ready && (!w.trunkKnown[i] || w.trunk[i] == w.s.DefaultBranch && w.stackUnread(i))) || w.botUnread(i) != ""
}

func (w *window) queueHolder(i int) bool {
	return w.queued(i) && w.holder(i)
}

func (w *window) queueUnread(i int) bool {
	p := w.prs[i]
	return w.mayLandOnDefault(i) && (QueuePlaceUnread(p) || w.queued(i) && !w.trunkKnown[i])
}

func (w *window) queueEntry(q int) bool {
	return w.queueHolder(q) || w.queueUnread(q)
}

func (w *window) stateUnread(q int) bool {
	return w.unread(q) || w.queueUnread(q)
}

func (w *window) sameStack(i, j int) bool {
	if a, ok := w.nativeStack(i); ok {
		if b, ok := w.nativeStack(j); ok && a.Number == b.Number {
			return true
		}
	}
	return w.reach[i][j] || w.reach[j][i]
}

func (w *window) joinsStack(i, q int) bool {
	return slices.ContainsFunc(w.atHead[w.prs[i].Head], func(m int) bool { return m != i && w.stackMates(m, q) })
}

func (w *window) stackMates(i, j int) bool {
	if a, ok := w.nativeStack(i); ok {
		if b, ok := w.nativeStack(j); ok && a == b {
			return true
		}
	}
	return slices.Contains(w.stackRun(i), j) || slices.Contains(w.stackRun(j), i)
}

func counts(q, x DeliveryRank) bool {
	return !q.Known || !x.Known || compareEffective(q, x) == Above
}

type question struct {
	x, q      int
	key       ConflictKey
	byRank    bool
	queueHead bool
	noHead    bool
}

func (w *window) ask(i, x, q int) (byRank, ok bool) {
	p := w.prs[q]
	switch {
	case q == i:
		return false, false
	case p.Head != "" && (p.Head == w.prs[i].Head || p.Head == w.prs[x].Head):
		return false, false
	case !w.holder(q) && !w.stateUnread(q) && !w.inFlight(q):
		return false, false
	case w.sameStack(i, q) || w.joinsStack(i, q):
		return false, false
	}
	byRank = !w.inFlight(i) && w.priority[q] != rankExcluded && w.countsAgainstRun(q, i, x)
	return byRank, byRank || w.queueEntry(q) || w.inFlight(q)
}

func (w *window) askQueueHead(i, x, q int) bool {
	p := w.prs[q]
	return w.queueUnread(q) && p.QueueHead != "" && p.QueueHead != p.Head && p.QueueHead != w.prs[i].Head && p.QueueHead != w.prs[x].Head
}

func (w *window) questions(i int) []question {
	if w.queued(i) || !w.trunkKnown[i] || w.chain[i] == nil {
		return nil
	}
	var asked []question
	below := ""
	for _, x := range w.chain[i] {
		for q := range w.prs {
			byRank, ok := w.ask(i, x, q)
			if !ok {
				continue
			}
			p := w.prs[q]
			if p.Head == "" {
				asked = append(asked, question{x: x, q: q, noHead: true})
				continue
			}
			asked = append(asked, question{
				x: x, q: q, byRank: byRank,
				key: ConflictKey{Base: w.s.BaseSHA, Below: below, Head: w.prs[x].Head, Protected: p.Head},
			})
			if w.askQueueHead(i, x, q) {
				asked = append(asked, question{
					x: x, q: q, queueHead: true,
					key: ConflictKey{Base: w.s.BaseSHA, Below: below, Head: w.prs[x].Head, Protected: p.QueueHead},
				})
			}
		}
		below = w.prs[x].Head
	}
	return asked
}

func (w *window) runRanks(i, x int) []int {
	if len(w.runSources[i]) == 0 {
		return w.sources[x].judged
	}
	return w.runSources[i]
}

func (w *window) countsAgainstRun(q, i, x int) bool {
	ranks := w.runRanks(i, x)
	return slices.ContainsFunc(w.sources[q].judged, func(s int) bool {
		return (s == q || w.priority[s] != rankExcluded) && w.rankCouldHold(s, ranks)
	})
}

func (w *window) rankCouldHold(source int, ranks []int) bool {
	return !slices.ContainsFunc(ranks, func(r int) bool { return !counts(w.prs[source].Rank, w.prs[r].Rank) })
}

func (w *window) carryFact(i int) string {
	return fmt.Sprintf("whether the approval of #%d carries to its head", w.prs[i].Number)
}

func (w *window) outranks(q int, places []int) bool {
	return w.ranksAbove(w.sources[q].holds, places, compareEffective)
}

func (w *window) ranksAbove(sources, places []int, compare func(a, b DeliveryRank) Order) bool {
	return slices.ContainsFunc(sources, func(s int) bool {
		return w.prs[s].Rank.Known && !slices.ContainsFunc(places, func(r int) bool {
			return !w.prs[r].Rank.Known || compare(w.prs[s].Rank, w.prs[r].Rank) != Above
		})
	})
}

func (w *window) addUnreadRanks(f *facts, places []int) {
	for _, r := range places {
		if !w.prs[r].Rank.Known {
			f.add(w.prs[r].Rank.Unread, "")
		}
	}
}

// Needed is every conflict question Evaluate reads for s, for holders and unread pull requests
// alike, each once, at s.BaseSHA.
func Needed(s Snapshot) []conflicts.Question {
	return newWindow(s).needed()
}

func (w *window) needed() []conflicts.Question {
	seen := map[conflicts.Question]bool{}
	var needed []conflicts.Question
	for i := range w.prs {
		if !w.subject(i) {
			continue
		}
		for _, q := range w.questions(i) {
			if q.noHead {
				continue
			}
			c := conflicts.Question{Below: q.key.Below, Head: q.key.Head, Protected: q.key.Protected}
			if !seen[c] {
				seen[c] = true
				needed = append(needed, c)
			}
		}
	}
	return needed
}

type judgement struct {
	kind          VerdictKind
	holders       []Holder
	unread        facts
	subjectUnread bool
	wait          CapWait
	lowerLayer    int
}

type facts struct {
	names  []string
	causes map[string]string
}

func factOf(fact, cause string) facts {
	var f facts
	f.add(fact, cause)
	return f
}

func (f *facts) add(fact, cause string) {
	if fact == "" {
		return
	}
	if !slices.Contains(f.names, fact) {
		f.names = append(f.names, fact)
	}
	if _, kept := f.causes[fact]; cause != "" && !kept {
		if f.causes == nil {
			f.causes = map[string]string{}
		}
		f.causes[fact] = cause
	}
}

func (f *facts) merge(g facts) {
	for _, fact := range g.names {
		f.add(fact, g.causes[fact])
	}
}

func (w *window) unreadFact(q int) (string, string) {
	p := w.prs[q]
	if w.mayLandOnDefault(q) {
		switch {
		case w.priority[q] == rankCarryUnread:
			return w.carryFact(q), ""
		case w.unread(q) && w.readiness[q].Unread != "":
			return w.readiness[q].Unread, w.readiness[q].Cause
		case w.botUnread(q) != "":
			return w.botUnread(q), ""
		case w.unread(q) || !QueuePlaceUnread(p):
			return fmt.Sprintf("the stack of #%d", p.Number), p.UnreadCauses[UnreadStack]
		}
	}
	return fmt.Sprintf("the queue of #%d", p.Number), p.UnreadCauses[UnreadQueue]
}

func (w *window) judge(i int, a Answers) judgement {
	p := w.prs[i]
	if w.queued(i) {
		return judgement{kind: Queued}
	}
	if w.s.Unread != "" && !w.s.GiveWay {
		return judgement{kind: NotJudged, unread: factOf(w.s.Unread, ""), subjectUnread: true}
	}
	if w.s.Bot != nil && w.s.Bot.Unread != "" && !w.s.GiveWay {
		return judgement{kind: NotJudged, unread: factOf(w.s.Bot.Unread, ""), subjectUnread: true}
	}
	var unread facts
	unreadKind := NotJudged
	if w.s.GiveWay {
		unreadKind = GivesWay
		unread.add(w.s.Unread, "")
	}
	if !w.trunkKnown[i] || w.chain[i] == nil {
		unread.add(fmt.Sprintf("the stack of #%d", p.Number), p.UnreadCauses[UnreadStack])
		return judgement{kind: unreadKind, unread: unread, subjectUnread: true}
	}
	if !p.Rank.Known {
		reason := p.Rank.Unread
		if reason == "" {
			reason = fmt.Sprintf("the delivery rank of #%d", p.Number)
		}
		unread.add(reason, "")
	}
	unread.add(w.readiness[i].Unread, w.readiness[i].Cause)
	subjectUnread := len(unread.names) > 0
	asked := w.questions(i)
	var holders []Holder
	baseConflict := false
	for _, q := range asked {
		x, other := w.prs[q.x], w.prs[q.q]
		if q.noHead {
			unread.add(fmt.Sprintf("the state of #%d", other.Number), "")
			continue
		}
		answer, ok := a[q.key]
		switch {
		case !ok || !answered(answer):
			if staleStack(answer) {
				unread.add(fmt.Sprintf("the stack of #%d, not up to date", x.Number), "")
			} else if w.stateUnread(q.q) {
				unread.add(w.unreadFact(q.q))
			} else {
				unread.add(fmt.Sprintf("the conflict of #%d with #%d", x.Number, other.Number), "")
			}
		case answer.Verdict == conflicts.VerdictChangeConflictsBase:
			baseConflict = true
		case answer.Verdict == conflicts.VerdictConflict:
			ranks := w.runRanks(i, q.x)
			if !q.queueHead && (w.queueHolder(q.q) || w.inFlight(q.q) || w.holder(q.q) && q.byRank && w.outranks(q.q, ranks)) {
				if !w.s.GiveWay {
					holders = append(holders, Holder{Number: other.Number, Layer: x.Number, Files: slices.Clone(answer.Files)})
				}
				continue
			}
			if q.byRank {
				w.addUnreadRanks(&unread, ranks)
				w.addUnreadRanks(&unread, w.sources[q.q].holds)
				for _, lender := range w.sources[q.q].judged[1:] {
					if w.priority[lender] == rankCarryUnread && w.rankCouldHold(lender, ranks) {
						unread.add(w.carryFact(lender), "")
					}
				}
			}
			if w.stateUnread(q.q) {
				unread.add(w.unreadFact(q.q))
			}
		}
	}
	switch {
	case w.s.GiveWay:
		return judgement{kind: GivesWay, unread: unread, subjectUnread: true}
	case len(holders) > 0:
		return judgement{kind: Held, holders: holders, unread: unread, subjectUnread: subjectUnread}
	case len(unread.names) > 0:
		return judgement{kind: NotJudged, unread: unread, subjectUnread: subjectUnread}
	case baseConflict:
		return judgement{kind: ConflictsWithBase}
	}
	return judgement{kind: Free}
}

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
// for each merge group, with a in place of the conflict worker. Each pull request counts at its
// effective rank: its own, and that of each ready upper layer of its stack that lands it. A
// head several subjects share is judged once, at the highest effective rank of its ready
// subjects: every subject at it but a queued one shows the verdict of its top subjects, those of
// that rank, and where several share it the head is held only when every top is. With no ready
// subject at it, each keeps its own verdict, and the head fails when one is Held or Not judged.
// If a subject is already queued, the shared check stays successful for that stay.
// The queue cap judges last (admit): of the heads every other rule passes, it frees those of the
// highest-ranked ready pull requests the queue has places for, and the others wait. Beside the
// verdicts, Evaluate answers that order, the admission list.
func Evaluate(s Snapshot, a Answers) Evaluation {
	return newWindow(s).evaluate(a)
}

func (w *window) evaluate(a Answers) Evaluation {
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
	judged := make([]headJudgement, len(heads))
	for k, head := range heads {
		judged[k] = w.judgeHead(head, at[head], a)
	}
	admissions := w.admit(judged)
	verdicts := make([]HeadVerdict, 0, len(heads)+len(w.s.MergeGroups))
	for _, h := range judged {
		verdicts = append(verdicts, w.render(h))
	}
	for _, group := range w.s.MergeGroups {
		verdicts = append(verdicts, mergeGroupVerdict(group))
	}
	slices.SortFunc(verdicts, func(x, y HeadVerdict) int { return cmp.Compare(x.Head, y.Head) })
	return Evaluation{Heads: verdicts, Admissions: admissions}
}

type headJudgement struct {
	head    string
	members []int
	judged  []judgement
	tops    []int
	queued  int
	kept    bool
}

func (w *window) judgeHead(head string, members []int, a Answers) headJudgement {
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
			for _, h := range own[k].holders {
				if !slices.ContainsFunc(holders, func(o Holder) bool { return o.Number == h.Number && w.headOfNumber(o.Layer) == w.headOfNumber(h.Layer) }) {
					holders = append(holders, h)
				}
			}
			unread.merge(own[k].unread)
		}
		for k, i := range members {
			switch {
			case w.queued(i), own[k].subjectUnread:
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
	queued := -1
	for k, j := range judged {
		if j.kind == Queued && (queued < 0 || slices.Contains(tops, k) && !slices.Contains(tops, queued)) {
			queued = k
		}
	}
	return headJudgement{head: head, members: members, judged: judged, tops: tops, queued: queued}
}

func (w *window) render(h headJudgement) HeadVerdict {
	verdict := HeadVerdict{Head: h.head, Conclusion: "success", Kept: h.kept, PullRequests: make([]PullRequestVerdict, len(h.members)), Rank: w.postRank(h.members)}
	for k, i := range h.members {
		j := h.judged[k]
		verdict.PullRequests[k] = PullRequestVerdict{Number: w.prs[i].Number, Kind: j.kind, Holders: j.holders, Unread: j.unread.names, Causes: j.unread.causes, Wait: j.wait, LowerLayer: j.lowerLayer}
		if j.kind == Held || j.kind == NotJudged || j.kind == WaitsForCap || j.kind == WaitsForLayer {
			verdict.Conclusion = "failure"
		}
	}
	topNumbers := make([]int, len(h.tops))
	for n, k := range h.tops {
		topNumbers[n] = w.prs[h.members[k]].Number
	}
	queuedNumber := 0
	if h.queued >= 0 {
		queuedNumber = verdict.PullRequests[h.queued].Number
		verdict.Conclusion = "success"
		verdict.Title = fmt.Sprintf("In the merge queue: #%d lands", queuedNumber)
	} else {
		verdict.Title = headTitle(verdict.PullRequests, w.s.DefaultBranch, topNumbers)
	}
	for k, i := range h.members {
		v := &verdict.PullRequests[k]
		v.Line = w.line(i, *v, topNumbers)
		if h.queued >= 0 && (v.Kind == Held || v.Kind == NotJudged) {
			v.Line += fmt.Sprintf(" This shared check cannot hold #%d while #%d is queued.", v.Number, queuedNumber)
		}
	}
	verdict.Summary = summary(verdict.PullRequests)
	return verdict
}

func (w *window) tops(members []int) []int {
	var tops []int
	for k, i := range members {
		if !w.readiness[i].Ready {
			continue
		}
		above := slices.ContainsFunc(members, func(j int) bool {
			return w.readiness[j].Ready && w.ranksAbove(w.sources[j].judged, w.sources[i].judged, compareEffective)
		})
		if !above {
			tops = append(tops, k)
		}
	}
	return tops
}

func (w *window) postRank(members []int) DeliveryRank {
	var top DeliveryRank
	for _, i := range members {
		for _, s := range w.sources[i].judged {
			if postOrder(w.prs[s].Rank, top) < 0 {
				top = w.prs[s].Rank
			}
		}
	}
	return top
}
