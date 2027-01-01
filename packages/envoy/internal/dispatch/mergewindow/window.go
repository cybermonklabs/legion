package mergewindow

import (
	"cmp"
	"context"
	"fmt"
	"iter"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Snapshot is one repository's window as Dispatch read it: its default branch and that branch's
// head, the checks its rules require, its open pull requests the window reads (LoadWindowSnapshot
// in delivery), the heads of its open merge groups, its merge queue as the last read of the queue
// found it, front first, with QueueUnread naming the queue where no read of it is recorded ("" where
// one is), the queue cap (QueueCaps.Apply), and the route's check producer.
// Unread says why the GitHub facts cannot be trusted as a whole ("" when they can).
// GitHubReadinessCompleteAt is the start of the last complete read of the readiness facts, or of
// the first read that listed every open pull request, nil before either; only whether it is set
// counts, not its age. GiveWay is whether GitHubReadBound
// has passed since the last read made while the window's events were caught up, or with no complete
// read (BuildSnapshot, GiveWayUnreadSince): every subject not queued then gives way (GivesWay). A
// read a pull request still owes makes only that pull request unread (PullRequest.ReadOwedSince).
// Published lists the heads whose queue place waits for a read and whose confirmed success the
// queue cap can keep (keptAsRecorded). The evaluator excludes unread and unresolved results.
// Rules is what the decision's read of the default branch's rules found beside the names they
// require (Evaluator.ReadBranchRules), or the recorded rules where the evaluator has no reader.
// Private is whether the last read of the repository found it private: false where it found it
// public or no read recorded it, so the check run
// writes rank text for every reader of a public repository (rankText). EventCIEvidence is whether
// the read took the repository's CI evidence in the event serving mode (ci_lane_serving): that mode
// is one for the whole read, so a repository with no pull request, or none whose facts were read,
// carries it too. Bot is the merge bot's facts of a repository whose bot mode is not off
// (BotView.Facts), nil for any other; the evaluator fills it too.
// RunningHolderLimit is the repository's running-holder limit (RunningHolderLimits.Apply).
// A zero limit disables running holders.
type Snapshot struct {
	Repo, DefaultBranch, BaseSHA string
	RequiredChecks               []string
	Rules                        BranchRules       `json:",omitzero"`
	Private                      bool              `json:",omitempty"`
	Producer                     AdmissionProducer `json:",omitzero"`
	Admission                    AdmissionPolicy   `json:",omitzero"`
	BotRoute                     bool              `json:",omitzero"`
	BotHeadChecks                bool              `json:",omitempty"`
	EventCIEvidence              bool              `json:",omitempty"`
	PullRequests                 []PullRequest
	MergeGroups                  []string
	Queue                        []QueueEntry
	QueueUnread                  string
	QueueCap                     int
	RunningHolderLimit           time.Duration `json:",omitempty"`
	Unread                       string
	GiveWay                      bool
	GitHubReadinessCompleteAt    *time.Time `json:",omitempty"`
	readAt                       *time.Time
	owedReadDue                  time.Time
	// rulesRead is whether the decision read the rules of the default branch (WithBranchRules),
	// rulesRetryAt when a read that failed is tried again, and rulesWaiting whether the decision
	// waits for that time without a read of its own (Evaluator.ReadBranchRules).
	rulesRead    bool
	rulesRetryAt time.Time
	rulesWaiting bool
	Published    []string
	Bot          *BotFacts `json:",omitempty"`
}

// BranchRules is what a read of a branch's rules found beside the names they require: by required
// status check, the integration_id of each App a rule takes it from alone (CheckApps, a check no
// rule pins to an App absent), whether a merge_queue rule applies (MergeQueue), and the merge
// methods every pull_request rule that names any allows (MergeMethods, nil where none names any,
// and empty where the rules allow no method in common; its JSON keeps the two apart). Version names
// what the read found (githubapp.BranchRulesOf): the same rules give the same Version whichever
// token read them, so two reads with one Version found the same rules. Read is false where no read
// of them answered; a reader then knows neither which App a check needs nor whether a merge queue
// applies.
type BranchRules struct {
	Read         bool
	CheckApps    map[string][]int64 `json:",omitempty"`
	MergeQueue   bool
	MergeMethods []string `json:",omitzero"`
	Version      string   `json:",omitempty"`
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
	// head on the default branch outside its stack, conflicts with it. A conflict with another pull
	// request of higher rank is information only (PullRequestVerdict.Information).
	Free VerdictKind = iota
	// Queued: it is in the merge queue, and queued work lands.
	Queued
	// ConflictsWithBase: its change conflicts with the default branch, so GitHub holds it until
	// the branch is merged in, and the window cannot judge it until then.
	ConflictsWithBase
	// MergeGroup: a merge group's commit, whose queued pull requests land.
	MergeGroup
	// Held: its merge would add a conflict to a ready pull request of higher rank or to a member of
	// a group that the merge bot tests or merges (inFlight).
	Held
	// NotJudged: a fact the verdict needs was not read.
	NotJudged
	// GivesWay: the repository's observation has expired (Snapshot.GiveWay).
	GivesWay
	// WaitsForCap: every other rule frees it, and the merge queue has no place for it at its
	// rank under the repository's queue cap.
	WaitsForCap
	// WaitsForLayer: every other rule frees it, and under the repository's queue cap it waits for
	// a layer below it in its stack that is neither in the merge queue nor freed, since GitHub's
	// merge queue takes a stack bottom layer first: it waits for that layer, not for the cap.
	WaitsForLayer
)

// Holder is a ready pull request of higher effective rank on the default branch, or a member of a
// group that the merge bot tests or merges, that a pull request's merge would add a
// conflict to: Number is the holder, Layer the layer of the landing run whose change conflicts
// (the pull request itself outside a stack), Files the files git names, and FileCount how many
// files conflict, which can be more than Files holds (conflicts.Answer.FileCount).
type Holder struct {
	Number, Layer int
	Files         []string
	FileCount     int
}

// InformationConflict is a conflict that a pull request's merge would add to a pull request of
// higher rank outside its stack that holds nothing in this window (window.informs): R12 shows it
// as information only, and it holds nobody, so it is no Holder. Number is the other pull request,
// Layer the layer of the landing run whose change conflicts (the pull request itself outside a
// stack), Files the files git names, and FileCount how many files conflict, which can be more
// than Files holds (conflicts.Answer.FileCount). Number and Layer are pull request numbers.
type InformationConflict struct {
	Number, Layer int
	Files         []string
	FileCount     int
}

// PullRequestVerdict is the window's verdict of one pull request, and its line in its head's
// summary. Wait is what a pull request that waits for the queue cap (WaitsForCap) waits on.
// Asked names, by a fact of Unread, a pull request that some outcome of that fact makes a holder
// of this one, so the title and the line can say that the window cannot tell whether it holds
// this one.
// Information lists the conflicts with higher-ranked pull requests outside this run's stack
// that cannot hold it (window.informs), with the conflicting layers and the files git names.
// Line is the verdict's own line, and it names no such conflict: the head's summary adds them
// after Line, as information only (R12), as far as the summary has room, so information changes
// neither Line nor Named, which the merge bot keeps as the evidence of its groups.
// Named is each other pull request that Line may name: empty where it names none, and nil where
// that is not known, since Line copies text that others choose or the answer of a failed read.
type PullRequestVerdict struct {
	Number              int
	Kind                VerdictKind
	Holders             []Holder
	Information         []InformationConflict
	Unread              []string
	Causes              map[string]string
	Asked               map[string]int
	PeerReadUntil       time.Time
	peerReadOnly        bool
	ConflictReadPending bool
	Wait                CapWait
	LowerLayer          int
	Line                string
	Named               []int
	confirmed           []Holder
	pulls               map[string]int
	information         string
	informationBrief    string
	// judgedNotJudged is whether the window judged this pull request Not judged and publishes it
	// as a conflict with the default branch (render), so the decision journal can record the
	// judgement rather than the published verdict (decisionsOf).
	judgedNotJudged bool
	judgedUnread    []string
}

func (v PullRequestVerdict) hasConfirmedHold() bool {
	return v.Kind == Held || len(v.confirmed) > 0
}

// UnreadOf is the number of the pull request whose fact of Unread fact is, and 0 where the window
// names none.
func (v PullRequestVerdict) UnreadOf(fact string) int {
	return v.pulls[fact]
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
//
// counted is the numbers of the pull requests in Length, Given, Needed and Above, some of them
// twice, and 0 for a queue entry that GitHub gave no pull request.
type CapWait struct {
	Length, Cap, Above int
	Taken              []int
	Given, Needed      int
	counted            []int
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
	waitsFor                         []string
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
	s                 Snapshot
	prs               []PullRequest
	readiness         []Readiness
	bases             map[string]string
	trunk             []string
	trunkKnown        []bool
	chain             [][]int
	reach             []map[int]bool
	sources           []rankSources
	runSources        [][]int
	unreadLayer       []Readiness
	strictQueueUnread []bool
	atHead            map[string][]int
	flying            []bool
	handWait          []int
	// staleLandings is each landing the conflict worker could not judge because the layer's own
	// stack is not up to date (staleAnswers), which a run reads of itself (judgeRun).
	staleLandings map[landingChange]bool
	running       []runningHold
	// peer is, of each pull request, whether a run may ask about a conflict with it (mayBeAsked),
	// read by refreshRanks once the window's facts are set.
	peer          []bool
	informed      Answers
	informedHeads map[string]bool
	// index is the window's completion index once read (completionIndex); refreshRanks clears it,
	// so a world reads its own.
	index *completionIndex
	windowHooks
}

type runningHold struct {
	ok     bool
	checks []RunningCheck
	ends   time.Time
}

type rankSources struct {
	judged, holds []int
}

func newWindow(s Snapshot) *window {
	prs := slices.Clone(s.PullRequests)
	slices.SortFunc(prs, func(a, b PullRequest) int { return cmp.Compare(a.Number, b.Number) })
	handWait := setHandTrunks(prs, s.DefaultBranch)
	w := &window{s: s, prs: prs, readiness: make([]Readiness, len(prs)), handWait: handWait,
		trunk: make([]string, len(prs)), trunkKnown: make([]bool, len(prs)), chain: make([][]int, len(prs)), reach: make([]map[int]bool, len(prs)),
		unreadLayer: make([]Readiness, len(prs)), atHead: map[string][]int{}, flying: make([]bool, len(prs)), running: make([]runningHold, len(prs))}
	w.strictQueueUnread = make([]bool, len(prs))
	byHeadRef := layersByHeadRef(prs)
	w.bases = indexedBaseHeads(prs, byHeadRef, s.DefaultBranch, s.BaseSHA)
	for i, p := range prs {
		w.readiness[i] = WindowReadiness(p, w.bases[p.BaseRef], s.Producer, s.Admission)
		layer := w.readiness[i]
		if s.Admission == RequireHeadCIOK && layer.Fact == UnreadQueue {
			w.readiness[i] = GitHubAdmission(p, w.bases[p.BaseRef], s.Producer, s.Admission)
		}
		if p.Draft && slices.Contains(p.Unread, UnreadState) {
			p.Draft = false
			layer = WindowReadiness(p, w.bases[p.BaseRef], s.Producer, s.Admission)
			if queuedAndRead(&p) {
				layer = p.unreadAs(UnreadState, fmt.Sprintf("the GitHub facts of #%d at its current head and base", p.Number))
			}
		}
		if awaitsAnswer(layer) {
			best, base := p.withBestAnswers(layer), w.bases[p.BaseRef]
			if r := GitHubAdmission(best, base, s.Producer, s.Admission); r.Reason != "" && !runningHoldOf(s, best, base).ok {
				layer = r
				if QueuePlaceUnread(p) {
					layer = p.unreadAs(UnreadQueue, fmt.Sprintf("the queue of #%d", p.Number))
				}
			}
		}
		if layer.Unread != "" && (!p.Draft || p.Queued || QueuePlaceUnread(p)) {
			w.unreadLayer[i] = layer
		}
		w.strictQueueUnread[i] = layer.Fact == UnreadQueue &&
			(s.Admission == RequireHeadCIOK || awaitsAnswer(w.readiness[i]))
		w.trunk[i], w.trunkKnown[i] = w.trunkRead(i)
		w.chain[i], w.reach[i] = w.walk(i, byHeadRef)
		w.atHead[p.Head] = append(w.atHead[p.Head], i)
		w.flying[i] = s.Bot != nil && p.Head != "" && slices.Contains(s.Bot.InFlight, HeadRef{Number: p.Number, Head: p.Head})
		w.running[i] = runningHoldOf(s, p, w.bases[p.BaseRef])
	}
	w.refreshRanks()
	return w
}

func (w *window) refreshRanks() {
	w.sources = make([]rankSources, len(w.prs))
	w.runSources = make([][]int, len(w.prs))
	for i := range w.prs {
		w.sources[i].judged = []int{i}
	}
	w.lend()
	for i := range w.prs {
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
	w.peer = make([]bool, len(w.prs))
	for q := range w.prs {
		w.peer[q] = w.mayBeAsked(q)
	}
	w.index = nil
}

func awaitsAnswer(r Readiness) bool {
	return r.Fact == UnreadReviews || r.Fact == UnreadMergeability
}

// withBestAnswers is pull request p as GitHub's best answers would leave it, where unread waits for
// its review or its conflict result: approved, with no conflict. GitHub's test merge comes with the
// conflict result, so until that answer the checks at the head are taken for the ones that count.
func (p PullRequest) withBestAnswers(unread Readiness) PullRequest {
	best := *p.GitHubReadiness
	best.Conflict, best.Review = MergeableYes, "APPROVED"
	if unread.Fact == UnreadMergeability && best.MergeChecks == nil {
		best.MergeChecks = &GitHubReadinessChecks{Commit: "unanswered"}
	}
	p.GitHubReadiness = &best
	return p
}

func runningHoldOf(s Snapshot, p PullRequest, base string) runningHold {
	if s.RunningHolderLimit <= 0 || p.RequiredCheckStart.IsZero() || p.RunningHolderEnded {
		return runningHold{}
	}
	checks, ok := RunningHolder(p, base, s.Producer, s.Admission)
	if !ok {
		return runningHold{}
	}
	if s.Bot != nil {
		if own := s.Bot.Takes[p.Number].OwnCI; own.Name != "" {
			checks = append(checks, own)
		}
	}
	return runningHold{ok: true, checks: checks, ends: p.RequiredCheckStart.Add(s.RunningHolderLimit)}
}

// layersByHeadRef indexes prs by head branch: each pull request that keeps a HeadRef, the layer a
// chain steps onto for that branch, by its place in prs. LoadWindowSnapshot keeps a HeadRef only
// for the layer it selected of each head branch (delivery's windowLayers), so no loaded snapshot
// names a branch twice; of a snapshot built otherwise, a branch that two pull requests name is
// left out, so no chain steps onto it and its head is the head of no base. newWindow walks the
// chains on it and BaseHeads reads each base branch's head from it, so the two pair the layers
// one way.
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

func (w *window) mayLendUnreadRank(i int) bool {
	p := &w.prs[i]
	if p.Draft || !w.trunkKnown[i] || w.trunk[i] != w.s.DefaultBranch {
		return false
	}
	if w.strictQueueUnread[i] || QueuePlaceUnread(*p) {
		return true
	}
	if w.unreadLayer[i].Unread == "" {
		return w.rankReady(i) && w.botUnread(i) != ""
	}
	if !w.mayLendRank(i) {
		return false
	}
	return w.s.Bot == nil || !w.flying[i] && !w.botLeavesOut(i)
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
		return w.handRun(run)
	}
	for _, x := range run {
		if other, read := w.nativeStack(x); read && other != stack {
			return nil
		}
	}
	return run
}

func (w *window) handRun(run []int) []int {
	if w.prs[run[len(run)-1]].HandTrunk == "" {
		return nil
	}
	var below StackPlace
	for k, x := range run {
		p := &w.prs[x]
		if !stackReadNow(p) {
			return nil
		}
		if p.Stack == nil {
			continue
		}
		if k > 0 && (w.prs[run[k-1]].Stack == nil || *p.Stack != below) {
			return nil
		}
		below = *p.Stack
	}
	return run
}

func stackReadNow(p *PullRequest) bool {
	return p.StackKnown && !slices.Contains(p.Unread, UnreadStack)
}

func (w *window) nativeStack(i int) (StackPlace, bool) {
	p := &w.prs[i]
	if p.Stack == nil || !stackReadNow(p) {
		return StackPlace{}, false
	}
	return *p.Stack, true
}

func trunkOf(p PullRequest, defaultBranch string) (string, bool) {
	if stackReadNow(&p) {
		if p.Stack != nil {
			return p.Stack.Trunk, true
		}
		if p.HandTrunk != "" {
			return p.HandTrunk, true
		}
		return p.BaseRef, true
	}
	if defaultBranch != "" && p.BaseRef == defaultBranch {
		return p.BaseRef, true
	}
	return "", false
}

func (w *window) trunkRead(i int) (string, bool) {
	if w.handWait[i] >= 0 {
		return "", false
	}
	return trunkOf(w.prs[i], w.s.DefaultBranch)
}

func (w *window) stackOwner(i int) int {
	if w.handWait[i] >= 0 {
		return w.handWait[i]
	}
	return i
}

func (w *window) stackFactOf(i int) (string, string, int) {
	o := &w.prs[w.stackOwner(i)]
	return fmt.Sprintf("the stack of #%d", o.Number), o.UnreadCauses[UnreadStack], o.Number
}

// HandChains is s with the HandTrunk of each of its pull requests set (setHandTrunks): a chain of
// pull requests made by hand, each based on the head branch of the one below, is a stack for the
// merge bot, which in land mode makes it a GitHub stack before it merges it (INFRA-7964 R14).
func HandChains(s Snapshot) Snapshot {
	s.PullRequests = slices.Clone(s.PullRequests)
	setHandTrunks(s.PullRequests, s.DefaultBranch)
	return s
}

func setHandTrunks(prs []PullRequest, defaultBranch string) []int {
	byHeadRef, based := layersByHeadRef(prs), basedOn(prs)
	waits := make([]int, len(prs))
	for i := range prs {
		prs[i].HandTrunk, waits[i] = handTrunk(prs, i, byHeadRef, based, defaultBranch)
	}
	return waits
}

func basedOn(prs []PullRequest) map[string]int {
	based := make(map[string]int, len(prs))
	for _, p := range prs {
		if p.BaseRef != "" && !p.CrossRepository {
			based[p.BaseRef]++
		}
	}
	return based
}

func handTrunk(prs []PullRequest, i int, byHeadRef, based map[string]int, defaultBranch string) (string, int) {
	p := &prs[i]
	if !stackReadNow(p) || p.Stack != nil || p.CrossRepository || p.BaseRef == "" || p.BaseRef == defaultBranch {
		return "", -1
	}
	seen := map[int]bool{i: true}
	for at := i; ; {
		branch := prs[at].BaseRef
		below, ok := byHeadRef[branch]
		if !ok || seen[below] || based[branch] > 1 {
			return "", -1
		}
		seen[below] = true
		at = below
		l := &prs[at]
		switch {
		case defaultBranch != "" && l.BaseRef == defaultBranch:
			return defaultBranch, -1
		case !stackReadNow(l):
			return "", at
		case l.Stack != nil:
			return l.Stack.Trunk, -1
		}
	}
}

// HandTopology is a repository's open pull requests as the window reads their chains made by hand
// (setHandTrunks), for a reader outside the window that must resolve them as the window does:
// delivery's readiness read, which reads the rules of a layer's trunk, and the readers that check
// those rules are the ones the layer is judged by (ReadHandTopology).
type HandTopology struct {
	prs           []PullRequest
	byNumber      map[int]int
	defaultBranch string
}

// NewHandTopology is the topology of prs, whose repository's default branch is defaultBranch.
func NewHandTopology(prs []PullRequest, defaultBranch string) HandTopology {
	t := HandTopology{prs: slices.Clone(prs), byNumber: make(map[int]int, len(prs)), defaultBranch: defaultBranch}
	setHandTrunks(t.prs, defaultBranch)
	for i, p := range t.prs {
		t.byNumber[p.Number] = i
	}
	return t
}

// TrunkOf is the HandTrunk the window gives pull request p beside the other pull requests of t:
// the branch the chain made by hand that p is a layer of lands on, read with p's base branch and
// stack in place of those t holds for p's number, and empty where p is no such layer. p's head
// branch, and whether it is from another repository, are what t holds, since the facts a reader has
// of p may not name them.
func (t HandTopology) TrunkOf(p PullRequest) string {
	k, held := t.byNumber[p.Number]
	if held {
		own := &t.prs[k]
		if own.BaseRef == p.BaseRef && stackReadNow(own) == stackReadNow(&p) && (own.Stack == nil) == (p.Stack == nil) {
			return own.HandTrunk
		}
	}
	prs, at := slices.Clone(t.prs), len(t.prs)
	if held {
		p.HeadRef, p.CrossRepository, at = prs[k].HeadRef, p.CrossRepository || prs[k].CrossRepository, k
		prs[k] = p
	} else {
		p.HeadRef = ""
		prs = append(prs, p)
	}
	trunk, _ := handTrunk(prs, at, layersByHeadRef(prs), basedOn(prs), t.defaultBranch)
	return trunk
}

// ReadHandTopology reads repo's HandTopology from the facts delivery's LoadEveryWindowSnapshot
// gives the window of a repository whose merge bot is on: each open pull request whose close is not
// read (closed_head), its base branch, its stack where it was read at its head and base, whether it
// is from another repository (CrossRepository, which no chain made by hand counts), the head
// branch of the one pull request delivery takes as the layer of that branch (windowLayers: from the
// repository itself, the lowest-numbered one known to be from it before one not known), and the
// default branch of the repository's row. The window of a repository whose merge bot is off holds
// fewer pull requests, so it can see no fork where this sees one: it may give a layer a HandTrunk
// this does not give, and then judges the layer by rules of a branch delivery did not read, which
// leaves the layer Not judged.
func ReadHandTopology(ctx context.Context, q store.Queryer, repo string) (HandTopology, error) {
	repo = strings.ToLower(repo)
	var defaultBranch string
	if err := q.QueryRow(ctx, `select coalesce((select default_branch from merge_window_repositories where repo = $1), '')`,
		repo).Scan(&defaultBranch); err != nil {
		return HandTopology{}, err
	}
	rows, err := q.Query(ctx, `
		select h.number, h.head_ref, h.base_ref, f.head_sha is not null,
			coalesce(f.stack_head, '') = h.head_sha and coalesce(f.stack_base, '') = h.base_ref
				and (f.stack_number is null) = (f.stack_base_ref is null),
			f.stack_number, f.stack_base_ref, coalesce(f.unread, '{}'), f.cross_repository
		from pull_request_heads h
		left join lateral (
			select * from pull_request_window_facts where repo = $1 and number = h.number limit 1
		) f on true
		where lower(h.repo) = $1 and h.state = 'open' and not coalesce(f.closed_head = f.head_sha, false)
		order by h.number`, repo)
	if err != nil {
		return HandTopology{}, err
	}
	defer rows.Close()
	type open struct {
		pr      PullRequest
		headRef string
		cross   *bool
	}
	var all []open
	for rows.Next() {
		var o open
		var facts, known bool
		var number *int
		var trunk *string
		if err := rows.Scan(&o.pr.Number, &o.headRef, &o.pr.BaseRef, &facts, &known, &number, &trunk, &o.pr.Unread, &o.cross); err != nil {
			return HandTopology{}, err
		}
		o.pr.CrossRepository = o.cross != nil && *o.cross
		switch {
		case !facts:
			o.pr.Unread = []string{UnreadState}
		case known:
			o.pr.StackKnown = true
			if number != nil {
				o.pr.Stack = &StackPlace{Number: *number, Trunk: *trunk}
			}
		}
		all = append(all, o)
	}
	if err := rows.Err(); err != nil {
		return HandTopology{}, err
	}
	layers := make(map[string]int, len(all))
	for i, o := range all {
		if o.cross != nil && *o.cross {
			continue
		}
		if taken, ok := layers[o.headRef]; ok && (all[taken].cross != nil || o.cross == nil) {
			continue
		}
		layers[o.headRef] = i
	}
	prs := make([]PullRequest, len(all))
	for i, o := range all {
		if layer, ok := layers[o.headRef]; ok && layer == i {
			o.pr.HeadRef = o.headRef
		}
		prs[i] = o.pr
	}
	return NewHandTopology(prs, defaultBranch), nil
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
	if w.s.Bot != nil {
		return true
	}
	if !w.mayLandOnDefault(i) {
		return false
	}
	if p.Queued {
		return true
	}
	o := p.gitHubReadinessAt(w.bases[p.BaseRef])
	hand := p.handLayer()
	if o != nil && !hand && (o.Review == "REVIEW_REQUIRED" || o.Review == "CHANGES_REQUESTED") {
		return false
	}
	r := w.readiness[i]
	if p.Draft {
		p.Draft = false
		r = WindowReadiness(p, w.bases[p.BaseRef], w.s.Producer, w.s.Admission)
	}
	if r.Ready || r.Unread != "" {
		return true
	}
	return o != nil && (hand || o.Review == "APPROVED" ||
		o.Review == "NONE" && o.Rules != nil && o.Rules.Reviews.Approvals == 0)
}

func (w *window) draft(i int) bool {
	p := w.prs[i]
	return p.Draft && !p.Queued && !QueuePlaceUnread(p)
}

func (w *window) mayLandOnDefault(i int) bool {
	return w.s.DefaultBranch == "" || !w.trunkKnown[i] || w.trunk[i] == w.s.DefaultBranch
}

func (w *window) queued(i int) bool {
	return queuedAndRead(&w.prs[i])
}

func (w *window) readyOnDefault(i int) bool {
	return !w.prs[i].Draft && w.readiness[i].Ready && w.trunkKnown[i] && w.trunk[i] == w.s.DefaultBranch && !w.stackUnread(i) && w.botTakes(i)
}

// mayLendRank is whether pull request i's own facts let its rank count: it is ready, only required
// checks that still run keep it from ready (runningHoldOf), or its readiness waits on a read.
func (w *window) mayLendRank(i int) bool {
	return (!w.prs[i].IssueBacklog || w.queued(i)) && (w.readiness[i].Ready || w.running[i].ok ||
		w.readiness[i].Unread != "" && (!awaitsAnswer(w.readiness[i]) || w.unreadLayer[i].Unread != ""))
}

func (w *window) rankReady(i int) bool {
	return w.readiness[i].Ready && w.mayLendRank(i)
}

func (w *window) holder(i int) bool {
	return w.mayLendRank(i) && w.readyOnDefault(i)
}

// stackUnread is whether pull request i is a layer of a stack whose run its stack does not show
// now: the merge bot leaves it out with its stack not read, so it holds nothing, and what it would
// hold is not judged (unread).
func (w *window) stackUnread(i int) bool {
	return len(w.chain[i]) > 1 && w.stackRun(i) == nil
}

func (w *window) botTakes(i int) bool {
	if w.s.Bot == nil || w.queued(i) {
		return true
	}
	return w.s.Bot.Takes[w.prs[i].Number].Take && !w.botExcludes(i)
}

func (w *window) maySetRank(i int) bool {
	return (w.rankReady(i) || w.readiness[i].Ready && len(w.chain[i]) > 1) &&
		w.trunkKnown[i] && w.trunk[i] == w.s.DefaultBranch && !w.queued(i) && !w.flying[i] || w.runningCandidate(i)
}

func (w *window) runningCandidate(i int) bool {
	return w.running[i].ok && !w.prs[i].IssueBacklog && w.trunkKnown[i] && w.trunk[i] == w.s.DefaultBranch &&
		!w.stackUnread(i) && !w.queued(i) && !w.flying[i]
}

func (w *window) runningHolder(i int) bool {
	if !w.runningCandidate(i) || w.holder(i) {
		return false
	}
	if w.s.Bot == nil {
		return len(w.running[i].checks) > 0
	}
	return w.s.Bot.Takes[w.prs[i].Number].Running && !w.botExcludes(i)
}

func (w *window) botUnread(i int) string {
	if w.s.Bot == nil || !w.maySetRank(i) || w.botExcludes(i) {
		return ""
	}
	return w.s.Bot.Takes[w.prs[i].Number].Unread
}

func (w *window) inFlight(i int) bool {
	return w.flying[i] && w.mayLandOnDefault(i) && !w.prs[i].Draft
}

func (w *window) sharesHead(i int) bool {
	return slices.ContainsFunc(w.atHead[w.prs[i].Head], func(j int) bool { return j != i && w.subject(j) && !w.draft(j) })
}

func (w *window) unread(i int) bool {
	p := w.prs[i]
	if !w.mayLendRank(i) || !w.mayLandOnDefault(i) && !QueuePlaceUnread(p) {
		return false
	}
	maybe := !p.Draft
	return maybe && (w.readiness[i].Unread != "" ||
		w.readiness[i].Ready && (!w.trunkKnown[i] || w.trunk[i] == w.s.DefaultBranch && w.stackUnread(i))) || w.botUnread(i) != "" || w.draftUnread(i)
}

func (w *window) draftUnread(i int) bool {
	return w.prs[i].Draft && w.queued(i) && w.unreadLayer[i].Unread != ""
}

func (w *window) queueUnread(i int) bool {
	p := &w.prs[i]
	return (!p.Draft || slices.Contains(p.Unread, UnreadState)) && w.mayLandOnDefault(i) && (queuePlaceUnread(p) || w.queued(i) && !w.trunkKnown[i])
}

func (w *window) mayHold(i int) bool {
	if w.ruledOut(i) {
		return false
	}
	if w.queueUnread(i) || w.inFlight(i) || w.runningHolder(i) {
		return true
	}
	return w.subject(i) && (w.readiness[i].Ready || w.readiness[i].Unread != "" || w.botUnread(i) != "")
}

func (w *window) ruledOut(i int) bool {
	p := &w.prs[i]
	if p.Queued || queuePlaceUnread(p) || w.flying[i] {
		return false
	}
	return w.refusedOutsideQueue(i)
}

// refusedOutsideQueue is whether a refusal no read can clear keeps pull request i out of every
// landing but the queue's. A required check that still runs is no such refusal: where only checks
// that run keep i from ready (runningHoldOf), only the merge bot can rule it out.
func (w *window) refusedOutsideQueue(i int) bool {
	if w.running[i].ok {
		return w.botLeavesOut(i)
	}
	p := outsideQueue(w.prs[i])
	if r := GitHubAdmission(p, w.bases[p.BaseRef], w.s.Producer, w.s.Admission); !r.Ready && r.Unread == "" {
		return true
	}
	return w.botLeavesOut(i)
}

func outsideQueue(p PullRequest) PullRequest {
	p.Queued, p.QueueHead = false, ""
	p.Unread = slices.DeleteFunc(slices.Clone(p.Unread), func(fact string) bool { return fact == UnreadQueue })
	return p
}

func (w *window) queueAlone(i int) bool {
	return w.strictQueueUnread[i] || w.readiness[i].Fact == UnreadQueue || !w.mayLendRank(i) || w.refusedOutsideQueue(i)
}

func (w *window) botLeavesOut(i int) bool {
	if w.s.Bot == nil {
		return false
	}
	p := w.prs[i]
	take, answered := w.s.Bot.Takes[p.Number]
	return BotRefuses(p) != "" || answered && !take.Take && !take.Running && take.Unread == "" || w.botExcludes(i)
}

// botExcludes is whether the bot takes neither pull request i nor, in its stack, a layer below it:
// a layer lands only with or after the layers below it.
func (w *window) botExcludes(i int) bool {
	excluded := func(k int) bool {
		return slices.Contains(w.s.Bot.Excluded, HeadRef{Number: w.prs[k].Number, Head: w.prs[k].Head})
	}
	return excluded(i) || slices.ContainsFunc(w.chain[i], excluded)
}

func (w *window) holderUnread(q int) bool {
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

// stackMates is whether pull requests i and j are layers of one stack as their stacks show it
// now: one GitHub stack read now at both heads (nativeStack), or one's validated stack run
// (stackRun) lands the other.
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
	x, q   int
	key    ConflictKey
	byRank bool
	noHead bool
}

func (w *window) pairs(i, x, q int) bool {
	head := w.prs[q].Head
	return q != i && (head == "" || head != w.prs[i].Head && head != w.prs[x].Head) && !w.sameStack(i, q) && !w.joinsStack(i, q)
}

func (w *window) ask(i, x, q int, ranks []int) (byRank, ok bool) {
	if !w.pairs(i, x, q) || !w.peer[q] {
		return false, false
	}
	byRank = !w.inFlight(i) && (w.mayLendRank(q) || w.runningHolder(q) || w.queueUnread(q)) && w.countsAgainstRun(q, ranks)
	return byRank, byRank || w.inFlight(q)
}

// mayBeAsked is whether a run may ask about a conflict with pull request q at all: q holds
// (holder), holds by its running checks (runningHolder), may hold on a fact not read
// (holderUnread), or is in a merge group (inFlight). None of the four reads the run or the layer
// that asks, so refreshRanks reads them once for each window, into peer, and ask and
// completionIndex read peer for each run and layer.
func (w *window) mayBeAsked(q int) bool {
	return w.holder(q) || w.runningHolder(q) || w.holderUnread(q) || w.inFlight(q)
}

func (w *window) questions(i int) []question {
	return slices.Collect(w.eachQuestion(i))
}

// eachQuestion yields the conflict questions of pull request i's run in questions' order: for
// each layer of its chain, each pull request the layer asks about (ask). judgeRun reads them once,
// so it ranges over them and builds no list.
func (w *window) eachQuestion(i int) iter.Seq[question] {
	return func(yield func(question) bool) {
		if w.queued(i) || !w.trunkKnown[i] || w.chain[i] == nil {
			return
		}
		below := ""
		for _, x := range w.chain[i] {
			ranks := w.layerRanks(x, w.runSources[i])
			for q := range w.prs {
				byRank, ok := w.ask(i, x, q, ranks)
				if !ok {
					continue
				}
				p := &w.prs[q]
				if p.Head == "" {
					if !yield(question{x: x, q: q, byRank: byRank, noHead: true}) {
						return
					}
					continue
				}
				if !yield(question{
					x: x, q: q, byRank: byRank,
					key: ConflictKey{Base: w.s.BaseSHA, Below: below, Head: w.prs[x].Head, Protected: p.Head},
				}) {
					return
				}
			}
			below = w.prs[x].Head
		}
	}
}

func (w *window) layerRanks(x int, runRanks []int) []int {
	if len(runRanks) == 0 {
		return w.sources[x].judged
	}
	return runRanks
}

func (w *window) countsAgainstRun(q int, ranks []int) bool {
	return slices.ContainsFunc(w.sources[q].judged, func(s int) bool {
		return (s == q || w.mayLendRank(s)) && w.rankCouldHold(s, ranks)
	})
}

func (w *window) rankCouldHold(source int, ranks []int) bool {
	return !slices.ContainsFunc(ranks, func(r int) bool { return !counts(w.prs[source].Rank, w.prs[r].Rank) })
}

func (w *window) mayOutrank(q int, ranks []int) bool {
	return slices.ContainsFunc(w.sources[q].judged, func(s int) bool {
		return (s == q || w.mayLendRank(s)) && w.mayBeAbove(s, ranks)
	})
}

func (w *window) mayBeAbove(s int, ranks []int) bool {
	return !slices.ContainsFunc(ranks, func(r int) bool { return !couldBeAbove(w.prs[s].Rank, w.prs[r].Rank) })
}

func couldBeAbove(a, b DeliveryRank) bool {
	return !a.Known || a.HasIssue && (!b.Known || compareEffective(a, b) == Above)
}

func (w *window) landsThroughHead(i, q int) bool {
	chain := w.chain[q]
	return slices.ContainsFunc(chain[:max(0, len(chain)-1)], func(layer int) bool { return w.prs[layer].Head == w.prs[i].Head })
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

func (w *window) addUnreadRanks(f *facts, places []int, peer bool) []string {
	var added []string
	for _, r := range places {
		rank := w.prs[r].Rank
		if !rank.Known {
			f.addRead(rank.Unread, "", w.prs[r].Number, peer && rank.LinkUnread)
			added = append(added, rank.Unread)
		}
	}
	return added
}

type subjectQuestions struct {
	number    int
	first     bool
	questions []conflicts.Question
}

func (w *window) subjectSets() []subjectQuestions {
	if w.s.Unread != "" {
		return nil
	}
	index := w.completionIndex()
	staged := w.stagedDecisionSubjects()
	var groups []subjectQuestions
	for _, i := range w.askOrder(staged) {
		g := subjectQuestions{number: w.prs[i].Number, first: staged[i] || w.readiness[i].Ready && w.botTakes(i)}
		seen := map[conflicts.Question]bool{}
		for _, q := range index.questions[i] {
			if q.noHead {
				continue
			}
			c := conflicts.Question{Below: q.key.Below, Head: q.key.Head, Protected: q.key.Protected}
			if !seen[c] {
				seen[c] = true
				g.questions = append(g.questions, c)
			}
		}
		if len(g.questions) > 0 {
			groups = append(groups, g)
		}
	}
	return groups
}

func (w *window) askOrder(staged map[int]bool) []int {
	var order []int
	for i := range w.prs {
		if w.subject(i) {
			order = append(order, i)
		}
	}
	first := func(x, y bool) int {
		switch {
		case x == y:
			return 0
		case x:
			return -1
		}
		return 1
	}
	slices.SortStableFunc(order, func(a, b int) int {
		if c := first(staged[a], staged[b]); c != 0 {
			return c
		}
		if c := first(w.readiness[a].Ready, w.readiness[b].Ready); c != 0 {
			return c
		}
		if c := postOrder(w.prs[a].Rank, w.prs[b].Rank); c != 0 {
			return c
		}
		return CompareAdmissionReadiness(Admission{Since: w.readiness[a].Since, Number: w.prs[a].Number}, Admission{Since: w.readiness[b].Since, Number: w.prs[b].Number})
	})
	return order
}

func (w *window) stagedDecisionSubjects() map[int]bool {
	if w.s.Bot == nil || len(w.s.Bot.InFlight) == 0 {
		return nil
	}
	priority := make(map[int]bool, len(w.s.Bot.InFlight))
	seen := map[string]bool{}
	for i := range w.prs {
		if !w.inFlight(i) {
			continue
		}
		priority[i] = true
		head := w.prs[i].Head
		sharing := w.atHead[head]
		if len(sharing) < 2 || seen[head] {
			continue
		}
		seen[head] = true
		members := make([]int, 0, len(sharing))
		for _, j := range sharing {
			if w.subject(j) {
				members = append(members, j)
			}
		}
		for _, k := range w.tops(members) {
			priority[members[k]] = true
		}
	}
	return priority
}

type judgement struct {
	kind             VerdictKind
	holders          []Holder
	confirmed        []Holder
	unread           facts
	subjectUnread    bool
	runUnread        bool
	unanswered       bool
	wait             CapWait
	asked            map[string]int
	peerReadOnly     bool
	conflictReadOnly bool
	lowerLayer       int
	// baseSettled is whether the worker found this run's landing to conflict with the default
	// branch while no fact of its own is unread and no question of its own is unanswered.
	baseSettled bool
}

type unreadFactKinds uint8

const (
	unreadOther unreadFactKinds = 1 << iota
	unreadPeer
	unreadConflict
)

func (j judgement) onlySameReads(f facts) bool {
	if len(f.names) == 0 {
		return false
	}
	for _, name := range f.names {
		if !slices.Contains(j.unread.names, name) {
			return false
		}
	}
	return true
}

type facts struct {
	names []string
	notes map[string]factNote
	kinds unreadFactKinds
}

type factNote struct {
	cause string
	pull  int
}

func factOf(fact, cause string, pull int) facts {
	var f facts
	f.add(fact, cause, pull)
	return f
}

func (f *facts) add(fact, cause string, pull int) { f.addRead(fact, cause, pull, false) }

func (f *facts) addRead(fact, cause string, pull int, peer bool) {
	kind := unreadOther
	if peer {
		kind = unreadPeer
	}
	f.addKind(fact, cause, pull, kind)
}

func (f *facts) addKind(fact, cause string, pull int, kind unreadFactKinds) {
	if fact == "" {
		return
	}
	f.kinds |= kind
	if !slices.Contains(f.names, fact) {
		f.names = append(f.names, fact)
	}
	note := f.notes[fact]
	if note.cause == "" {
		note.cause = cause
	}
	if note.pull == 0 {
		note.pull = pull
	}
	if note != (factNote{}) {
		if f.notes == nil {
			f.notes = map[string]factNote{}
		}
		f.notes[fact] = note
	}
}

func (f facts) causes() map[string]string {
	var causes map[string]string
	for fact, note := range f.notes {
		if note.cause != "" {
			if causes == nil {
				causes = map[string]string{}
			}
			causes[fact] = note.cause
		}
	}
	return causes
}

func (f facts) pulls() map[string]int {
	var pulls map[string]int
	for fact, note := range f.notes {
		if note.pull != 0 {
			if pulls == nil {
				pulls = map[string]int{}
			}
			pulls[fact] = note.pull
		}
	}
	return pulls
}

func (f *facts) merge(g facts) {
	f.kinds |= g.kinds
	for _, fact := range g.names {
		f.addKind(fact, g.notes[fact].cause, g.notes[fact].pull, 0)
	}
}

func (w *window) unreadFact(q int) (string, string) {
	p := w.prs[q]
	queue, cause := fmt.Sprintf("the queue of #%d", p.Number), p.UnreadCauses[UnreadQueue]
	if !w.mayLandOnDefault(q) || QueuePlaceUnread(p) && !w.flying[q] && w.refusedOutsideQueue(q) {
		return queue, cause
	}
	unread := w.unread(q)
	switch {
	case unread && (!w.trunkKnown[q] || w.chain[q] == nil || w.stackUnread(q)):
		fact, cause, _ := w.stackFactOf(q)
		return fact, cause
	case unread && w.strictQueueUnread[q]:
		return queue, cause
	case unread && w.draftUnread(q):
		return w.unreadLayer[q].Unread, w.unreadLayer[q].Cause
	case unread && w.readiness[q].Unread != "":
		return w.readiness[q].Unread, w.readiness[q].Cause
	case w.botUnread(q) != "":
		return w.botUnread(q), ""
	case unread || !QueuePlaceUnread(p):
		fact, cause, _ := w.stackFactOf(q)
		return fact, cause
	}
	return queue, cause
}

// UnreadRankFact names the read that p's delivery rank waits on while it is not known: Rank.Unread,
// or the delivery rank of p where Rank.Unread is empty. The window and the merge bot's answer of
// whether it takes p (BotTake.Unread) both give this name, so a check run names the read once.
func UnreadRankFact(p PullRequest) string {
	if p.Rank.Unread != "" {
		return p.Rank.Unread
	}
	return fmt.Sprintf("the delivery rank of #%d", p.Number)
}

func (w *window) addPeerUnread(f *facts, q question) string {
	fact, cause := w.unreadFact(q.q)
	p := w.prs[q.q]
	peer := false
	if !w.queueUnread(q.q) {
		r := w.readiness[q.q]
		switch r.Fact {
		case UnreadState, UnreadChecks, UnreadMergeability:
			peer = fact == r.Unread
		default:
			peer = p.Rank.LinkUnread && fact != "" && fact == w.botUnread(q.q)
		}
	}
	f.addRead(fact, cause, p.Number, peer)
	return fact
}

func recordAsked(asked map[string]int, number int, facts ...string) map[string]int {
	for _, fact := range facts {
		if fact == "" {
			continue
		}
		if asked == nil {
			asked = map[string]int{}
		}
		if _, held := asked[fact]; !held {
			asked[fact] = number
		}
	}
	return asked
}

func mergeAsked(into, from map[string]int) map[string]int {
	for fact, number := range from {
		if into == nil {
			into = map[string]int{}
		}
		if _, held := into[fact]; !held {
			into[fact] = number
		}
	}
	return into
}

func (w *window) canDeferPeerRead(i int) bool {
	p := w.prs[i]
	if !w.readiness[i].Ready || QueuePlaceUnread(p) {
		return false
	}
	if w.s.Bot == nil {
		return true
	}
	take, answered := w.s.Bot.Takes[p.Number]
	o := p.gitHubReadinessAt(w.bases[p.BaseRef])
	return o != nil && o.Conflict == MergeableYes && (!answered || take.Take)
}

func compareFacts(a, b string) int {
	for a != b {
		ap, an, aHas := strings.Cut(a, "#")
		bp, bn, bHas := strings.Cut(b, "#")
		if !aHas || !bHas || ap != bp {
			break
		}
		ai, bi := factNumberEnd(an), factNumberEnd(bn)
		if ai == 0 || bi == 0 {
			break
		}
		if n := cmp.Compare(ai, bi); n != 0 {
			return n
		}
		if n := cmp.Compare(an[:ai], bn[:bi]); n != 0 {
			return n
		}
		a, b = an[ai:], bn[bi:]
	}
	return cmp.Compare(a, b)
}

func factNumberEnd(s string) int {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	return i
}

type landingChange struct{ below, head string }

func (w *window) judgeRun(i int, a Answers, baseConflicts map[landingChange]bool) judgement {
	p := w.prs[i]
	if w.queued(i) {
		return judgement{kind: Queued}
	}
	if w.s.Unread != "" && !w.s.GiveWay {
		return judgement{kind: NotJudged, unread: factOf(w.s.Unread, "", 0), subjectUnread: true}
	}
	if w.s.Bot != nil && w.s.Bot.Unread != "" && !w.s.GiveWay {
		return judgement{kind: NotJudged, unread: factOf(w.s.Bot.Unread, "", 0), subjectUnread: true}
	}
	var unread facts
	unreadKind := NotJudged
	if w.s.GiveWay {
		unreadKind = GivesWay
		unread.add(w.s.Unread, "", 0)
	}
	if !w.trunkKnown[i] || w.chain[i] == nil {
		unread.add(w.stackFactOf(i))
		return judgement{kind: unreadKind, unread: unread, subjectUnread: true}
	}
	if !p.Rank.Known {
		unread.add(UnreadRankFact(p), "", p.Number)
	}
	unread.add(w.readiness[i].Unread, w.readiness[i].Cause, p.Number)
	if p.Draft && slices.Contains(p.Unread, UnreadState) {
		unread.add(fmt.Sprintf("the GitHub facts of #%d at its current head and base", p.Number), p.UnreadCauses[UnreadState], p.Number)
	}
	subjectUnread := len(unread.names) > 0
	runUnread := w.strictQueueUnread[i] && w.sharesHead(i)
	if runUnread {
		unread.add(w.unreadLayer[i].Unread, w.unreadLayer[i].Cause, p.Number)
	}
	var mayHold map[string]int
	var holders []Holder
	baseConflict := false
	unanswered := false
	if len(baseConflicts) > 0 || len(w.staleLandings) > 0 {
		below := ""
		for _, x := range w.chain[i] {
			head := w.prs[x].Head
			if baseConflicts[landingChange{below, head}] {
				baseConflict = true
			}
			// The worker's answer that a layer's landing is not up to date is a fact of the run
			// itself, so the run keeps it whatever peer's question carried it: a completion in
			// which no peer asks about that landing leaves the answer as it is.
			if w.staleLandings[landingChange{below, head}] {
				runUnread = true
				unread.add(fmt.Sprintf("the stack of #%d, not up to date", w.prs[x].Number), "", w.prs[x].Number)
			}
			below = head
		}
	}
	for q := range w.eachQuestion(i) {
		x, other := w.prs[q.x], w.prs[q.q]
		ranks := w.layerRanks(q.x, w.runSources[i])
		mayLand := w.mayHold(q.q) && !w.landsThroughHead(i, q.q) &&
			(w.inFlight(q.q) || q.byRank && w.mayOutrank(q.q, ranks))
		if q.noHead {
			fact := fmt.Sprintf("the state of #%d", other.Number)
			unread.add(fact, "", other.Number)
			if mayLand {
				mayHold = recordAsked(mayHold, other.Number, fact)
			}
			continue
		}
		answer, ok := a[q.key]
		switch {
		case !ok || !answered(answer):
			unanswered = unanswered || !staleStack(answer)
			holds := w.inFlight(q.q)
			if staleStack(answer) {
				runUnread = true
				unread.add(fmt.Sprintf("the stack of #%d, not up to date", x.Number), "", x.Number)
			} else if w.holderUnread(q.q) && !holds {
				fact, cause := w.unreadFact(q.q)
				unread.add(fact, cause, other.Number)
				if mayLand {
					mayHold = recordAsked(mayHold, other.Number, fact)
				}
				unanswered = true
			} else {
				fact := fmt.Sprintf("the conflict of #%d with #%d", x.Number, other.Number)
				unread.addKind(fact, "", x.Number, unreadConflict)
				if holds && mayLand {
					mayHold = recordAsked(mayHold, other.Number, fact)
				}
				if w.holderUnread(q.q) {
					peerFact, cause := w.unreadFact(q.q)
					unread.add(peerFact, cause, other.Number)
				}
				unanswered = true
			}
		case answer.Verdict == conflicts.VerdictConflict:
			if w.inFlight(q.q) || (w.holder(q.q) || w.runningHolder(q.q)) && q.byRank && w.outranks(q.q, ranks) {
				if !w.s.GiveWay {
					holders = append(holders, Holder{Number: other.Number, Layer: x.Number, Files: slices.Clone(answer.Files), FileCount: max(answer.FileCount, len(answer.Files))})
				}
				continue
			}
			if q.byRank {
				w.addUnreadRanks(&unread, ranks, false)
				peerRanks := w.addUnreadRanks(&unread, w.sources[q.q].holds, true)
				if mayLand {
					mayHold = recordAsked(mayHold, other.Number, peerRanks...)
				}
			}
			if w.holderUnread(q.q) {
				fact := w.addPeerUnread(&unread, q)
				if mayLand {
					mayHold = recordAsked(mayHold, other.Number, fact)
				}
			}
		}
	}
	baseSettled := baseConflict && !subjectUnread && !runUnread && !(w.s.BotHeadChecks && QueuePlaceUnread(p))
	switch {
	case w.s.GiveWay:
		return judgement{kind: GivesWay, unread: unread, subjectUnread: true}
	case unanswered:
		var confirmed []Holder
		if len(holders) > 0 && w.holdStands(i) {
			confirmed = holders
		}
		return judgement{kind: NotJudged, confirmed: confirmed, unread: unread, subjectUnread: true, unanswered: true, runUnread: runUnread, asked: mayHold,
			conflictReadOnly: unread.kinds == unreadConflict && !baseConflict && len(holders) == 0}
	case len(holders) > 0:
		return judgement{kind: Held, holders: holders, unread: unread, subjectUnread: subjectUnread, runUnread: runUnread, baseSettled: baseSettled, asked: mayHold}
	case len(unread.names) > 0:
		return judgement{kind: NotJudged, unread: unread, subjectUnread: subjectUnread, runUnread: runUnread, baseSettled: baseSettled, asked: mayHold,
			peerReadOnly: unread.kinds == unreadPeer && !baseConflict && w.canDeferPeerRead(i)}
	case baseConflict:
		return judgement{kind: ConflictsWithBase, baseSettled: baseSettled}
	}
	return judgement{kind: Free}
}

func (w *window) holdStands(i int) bool {
	if len(w.chain[i]) == 0 || len(w.atHead[w.prs[i].Head]) != 1 {
		return false
	}
	for u := range w.prs {
		if !slices.ContainsFunc(w.chain[i], func(layer int) bool { return u == layer || w.reach[u][layer] }) {
			continue
		}
		if w.readiness[u].Unread != "" || !w.trunkKnown[u] || w.stackUnread(u) || w.unstable(u) {
			return false
		}
	}
	return true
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

// evaluate is the window's verdict of each head: one for each head a subject is at, and one
// for each merge group, with a in place of the conflict worker. Each pull request counts at its
// effective rank: its own, and that of each ready upper layer of its stack that lands it. A
// head several subjects share is judged once, at the highest effective rank of its ready
// subjects: every subject at it shows the verdict of its top subjects, those of that rank, and
// where several share it the head is held only when every top is. A subject other than a draft
// keeps its own verdict there, whatever its top subjects', where it is queued or a fact of its own
// is not read: its rank, its readiness, its stack, an answer to a conflict question of its run,
// its stack not up to date at the head, or, under strict head checks, its queue place at the head,
// on which it is then Not judged. With no ready subject at it, each keeps its own verdict, and the
// head fails when one is Held or Not judged. If a subject is already queued, the shared check
// stays successful for that stay. A draft the queue does not hold is judged as any other pull
// request and holds nobody: no conflict with it holds a pull request, whatever its rank or a merge
// group in flight, and the queue cap gives it no place.
// The queue cap judges last (admit): of the heads every other rule passes, it frees those of the
// highest-ranked ready pull requests the queue has places for, and the others wait. Beside the
// verdicts, evaluate answers that order, the admission list.
func (w *window) evaluate(a Answers) Evaluation {
	w.staleLandings = w.staleAnswers(a)
	return w.evaluateCompletions(a)
}

// staleAnswers is each landing of a's answers, at the snapshot's base, that the worker could not
// judge because the layer's own stack is not up to date (staleStack).
func (w *window) staleAnswers(a Answers) map[landingChange]bool {
	var stale map[landingChange]bool
	for key, answer := range a {
		if key.Base == w.s.BaseSHA && staleStack(answer) {
			if stale == nil {
				stale = make(map[landingChange]bool)
			}
			stale[landingChange{key.Below, key.Head}] = true
		}
	}
	return stale
}

func (w *window) judgeHeads(a Answers, baseConflicts map[landingChange]bool, reuse func(string, []int) (headJudgement, bool)) []headJudgement {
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
		members := at[head]
		if reuse != nil {
			if h, ok := reuse(head, members); ok {
				judged[k] = h
				continue
			}
		}
		judged[k] = w.judgeHead(head, members, a, baseConflicts)
	}
	return judged
}

func (w *window) baseConflicts(a Answers) map[landingChange]bool {
	var baseConflicts map[landingChange]bool
	for key, answer := range a {
		if key.Base == w.s.BaseSHA && answer.Verdict == conflicts.VerdictChangeConflictsBase {
			if baseConflicts == nil {
				baseConflicts = make(map[landingChange]bool)
			}
			baseConflicts[landingChange{key.Below, key.Head}] = true
		}
	}
	return baseConflicts
}

func (w *window) renderPass(judged []headJudgement, admissions []Admission) Evaluation {
	verdicts := make([]HeadVerdict, 0, len(judged)+len(w.s.MergeGroups))
	for _, h := range judged {
		verdicts = append(verdicts, w.render(h))
	}
	for _, group := range w.s.MergeGroups {
		verdicts = append(verdicts, mergeGroupVerdict(group))
	}
	slices.SortFunc(verdicts, func(x, y HeadVerdict) int { return cmp.Compare(x.Head, y.Head) })
	return Evaluation{Heads: verdicts, Admissions: admissions}
}

// headJudgement is one head's verdict before its copy is written: its subjects (members, in
// number order), each one's judgement, the places in members of its top ready subjects (tops),
// the place of the queued subject that keeps its check successful (queued, -1 for none),
// whether the queue cap keeps the run published there (kept, decided in admit), and whether each
// member's own run is base-settled (judgement.baseSettled), which only render reads. Where a
// member keeps its own verdict because a fact of its own run is not read (ownRun, combineHead),
// shared holds what every member would show of its top subjects, which the queue cap reads
// (admit), so such a keep changes no other member's place or admission; shared and ownRun are
// nil where no member keeps one.
type headJudgement struct {
	head        string
	members     []int
	judged      []judgement
	shared      []judgement
	ownRun      []bool
	tops        []int
	queued      int
	kept        bool
	baseSettled []bool
}

// at is member m's verdict as the queue cap reads it: the verdict of the head's top subjects,
// whatever a keep of m's own unread run shows (headJudgement.shared).
func (h headJudgement) at(m int) judgement {
	if h.shared != nil {
		return h.shared[m]
	}
	return h.judged[m]
}

// keepsOwnRun is whether member m keeps its own verdict because a fact of its own run is not read.
func (h headJudgement) keepsOwnRun(m int) bool {
	return h.ownRun != nil && h.ownRun[m]
}

// give gives member m the verdict j, as the queue cap gives a wait (judgeFree), leaving a kept
// member's own verdict as it is.
func (h headJudgement) give(m int, j judgement) {
	if h.shared != nil {
		h.shared[m] = j
	}
	if !h.keepsOwnRun(m) {
		h.judged[m] = j
	}
}

func (w *window) judgeHead(head string, members []int, a Answers, baseConflicts map[landingChange]bool) headJudgement {
	own := make([]judgement, len(members))
	for k, i := range members {
		own[k] = w.judgeRun(i, a, baseConflicts)
	}
	return w.combineHead(head, members, own, w.tops(members))
}

func (w *window) combineHead(head string, members []int, own []judgement, tops []int) headJudgement {
	judged := slices.Clone(own)
	var shared []judgement
	var ownRunKept []bool
	if len(tops) > 0 {
		best := 2
		for _, k := range tops {
			best = min(best, score(own[k].kind))
		}
		var holders []Holder
		var unread facts
		unanswered := false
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
			if best == 1 && !own[k].peerReadOnly && !own[k].conflictReadOnly {
				unread.kinds |= unreadOther
			}
			unanswered = unanswered || own[k].unanswered
		}
		// mine is each member's own verdict, which a member that keeps its own unread run shows.
		mine := make([]judgement, len(members))
		ownRun := make([]bool, len(members))
		keeps := false
		for k, i := range members {
			// A member whose own run holds a fact that was not read keeps its own verdict, and no
			// list offers it (admit), whatever else of it is unread. A draft never lands, so it
			// shows its top subjects' verdict and fails no check of theirs.
			if own[k].runUnread && len(members) > 1 && !w.draft(i) {
				ownRun[k], keeps = true, true
			}
			switch {
			case w.queued(i), !w.draft(i) && (own[k].subjectUnread || own[k].unanswered):
				if best == 2 || best == 1 && unread.kinds != unreadConflict {
					judged[k].conflictReadOnly = false
				}
				mine[k] = judged[k]
				continue
			case best == 2:
				judged[k] = judgement{kind: Held, holders: holders, asked: own[k].asked}
			case best == 1:
				judged[k] = judgement{kind: NotJudged, unread: unread, unanswered: unanswered, asked: own[k].asked,
					peerReadOnly:     !unanswered && unread.kinds == unreadPeer && w.canDeferPeerRead(i) && (own[k].kind == Free || own[k].peerReadOnly),
					conflictReadOnly: unread.kinds == unreadConflict && (own[k].kind == Free || own[k].conflictReadOnly)}
			case score(own[k].kind) != 0:
				judged[k] = judgement{kind: Free}
			default:
				judged[k] = judgement{kind: own[k].kind}
			}
			mine[k] = own[k]
		}
		if keeps {
			shared, ownRunKept = judged, ownRun
			judged = slices.Clone(shared)
			for k := range members {
				if ownRun[k] {
					judged[k] = mine[k]
				}
			}
		}
	}
	queued := -1
	for k, j := range judged {
		if j.kind == Queued && (queued < 0 || slices.Contains(tops, k) && !slices.Contains(tops, queued)) {
			queued = k
		}
	}
	baseSettled := make([]bool, len(own))
	for k, j := range own {
		baseSettled[k] = j.baseSettled
	}
	return headJudgement{head: head, members: members, judged: judged, shared: shared, ownRun: ownRunKept, tops: tops, queued: queued, baseSettled: baseSettled}
}

// render is the check run of a judged head: its conclusion, its title and each subject's line of
// its summary, and whether the run published there is kept as it is (kept). It publishes a
// base-settled member that is Not judged and has no confirmed holder as a conflict with the default
// branch, with the conclusion action_required: GitHub holds that run until the default branch is
// merged in, whatever the unread fact says. Only the published verdict changes; the head's judgement, the replay and the queue cap's admissions keep Not judged.
func (w *window) render(h headJudgement) HeadVerdict {
	verdict := HeadVerdict{Head: h.head, Conclusion: "success", Kept: h.kept, PullRequests: make([]PullRequestVerdict, len(h.members)), Rank: w.postRank(h.members)}
	for k, i := range h.members {
		j := h.judged[k]
		published := j.kind == NotJudged && len(j.confirmed) == 0 && h.baseSettled[k]
		w.runBeforePublishBaseSettled(&published)
		if published {
			j = judgement{kind: ConflictsWithBase}
		}
		p := &verdict.PullRequests[k]
		*p = PullRequestVerdict{Number: w.prs[i].Number, Kind: j.kind, Holders: j.holders, confirmed: j.confirmed, Unread: j.unread.names, Causes: j.unread.causes(), pulls: j.unread.pulls(), Asked: j.asked, Wait: j.wait, LowerLayer: j.lowerLayer}
		if published {
			p.judgedNotJudged = true
			p.judgedUnread = h.judged[k].unread.names
		}
		p.peerReadOnly = j.peerReadOnly
		p.ConflictReadPending = j.conflictReadOnly
		switch {
		case p.hasConfirmedHold() || p.Kind == WaitsForCap || p.Kind == WaitsForLayer:
			verdict.Conclusion = "failure"
		case (published || p.Kind == NotJudged || p.Kind == GivesWay) && verdict.Conclusion == "success":
			verdict.Conclusion = unreadConclusion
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
		var names lineNames
		v.Line = w.line(i, *v, topNumbers, &names)
		if v.Kind != Queued && v.Kind != GivesWay {
			if v.Information = w.information(i); len(v.Information) > 0 {
				v.information, v.informationBrief = w.informationSentences(w.prs[i], v.Information), informationBrief(w.prs[i].Number, v.Information)
			}
		}
		if h.queued >= 0 && (v.Kind == Held || v.Kind == NotJudged) {
			v.Line += fmt.Sprintf(" This shared check cannot hold #%d while #%d is queued.", v.Number, queuedNumber)
		}
		v.Named = names.besides(v.Number)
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
		ranks := w.sources[i].judged
		above := slices.ContainsFunc(members, func(j int) bool {
			return w.readiness[j].Ready && w.ranksAbove(w.sources[j].judged, ranks, compareEffective)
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
