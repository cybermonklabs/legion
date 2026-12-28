package mergewindow

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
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
// writes rank text for every reader of a public repository (rankText). EventCIEvidence is whether
// the read took the repository's CI evidence in the event serving mode (ci_lane_serving): that mode
// is one for the whole read, so a repository with no pull request, or none whose facts were read,
// carries it too. Bot is the merge bot's facts of a repository whose bot mode is not off
// (BotView.Facts), nil for any other; the evaluator fills it too.
type Snapshot struct {
	Repo, DefaultBranch, BaseSHA string
	RequiredChecks               []string
	Rules                        BranchRules `json:",omitzero"`
	Private                      bool        `json:",omitempty"`
	BotHeadChecks                bool        `json:",omitempty"`
	EventCIEvidence              bool        `json:",omitempty"`
	ApprovalCheck                ApprovalCheck
	PullRequests                 []PullRequest
	MergeGroups                  []string
	Queue                        []QueueEntry
	QueueUnread                  string // "", or "the merge queue of <repo>"
	QueueCap                     int
	Unread                       string // "", "GitHub not read yet", or "GitHub not read since <time>"
	GiveWay                      bool
	GitHubReadinessCompleteAt    *time.Time `json:",omitempty"`
	// readAt is the start of the last complete read (SnapshotInput.ReadAt) that BuildSnapshot
	// built the snapshot from, for the moment it gives way (giveWayAt).
	readAt        *time.Time
	Published     []string
	Bot           *BotFacts `json:",omitempty"`
	approvalCarry map[conflicts.ForwardMergePair]rankEligibility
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
	Number  int
	Kind    VerdictKind
	Holders []Holder
	Unread  []string
	// Causes is, by an entry of Unread, the answer of the read that left that fact unread, where
	// one is recorded: the line names it, the title does not.
	Causes              map[string]string
	PeerReadUntil       time.Time
	peerReadOnly        bool
	ConflictReadPending bool
	Wait                CapWait
	// LowerLayer is, for a pull request that waits for a layer below it in its stack
	// (WaitsForLayer), the number of that layer, neither in the merge queue nor freed, which it
	// cannot enter the queue before; 0 for every other verdict.
	LowerLayer int
	Line       string
	// confirmed is, for a Not judged pull request that is held whatever the unread facts say
	// (holdStands), the holders its answered questions name. They may not be all of its holders, so
	// the verdict stays Not judged and only the check run's words name them.
	confirmed []Holder
	// judgedNotJudged is whether the window judged this pull request Not judged and publishes it
	// as a conflict with the default branch (render), so the decision journal can record the
	// judgement rather than the published verdict (decisionsOf).
	judgedNotJudged bool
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
	// waitsFor is the facts not read that this verdict waits for: the pass writes nothing to the
	// head's check run for them (Evaluator.waitForFacts).
	waitsFor     []string
	PullRequests []PullRequestVerdict
	Rank         DeliveryRank
}

// Evaluation is Evaluate's answer: the verdict of each head, and the admission list, the pull
// requests every rule of the window but the queue cap frees. The pass's log carries the list
// (admissionLog), and it is what a later enqueuer or a page of the repository's queue would read.
// While places are short, the list is in the order the cap gives them places (admit); else it is
// in the order of the heads.
type Evaluation struct {
	// Judgement is issued inside the evaluator's lease only when the bot wants
	// metadata. It is zero for pure evaluations, mode-off repos and allocation
	// failures; that does not invalidate the window's Heads or Admissions.
	Judgement int64
	// PassAt is read from the database with Judgement in the same statement.
	PassAt time.Time
	// InputFingerprint is the evaluator's canonical input, matching merge_window_passes.pending
	// or completed.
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

// maxChain is the most layers a landing run may have: a longer chain is broken.
const maxChain = 30

// window holds a snapshot's pull requests in number order, with the facts and effective ranks
// the rule reads. The evaluator uses one window for both the questions and the verdicts.
type window struct {
	s Snapshot
	// checkMode is whether the snapshot's repository takes its approval from the approval check
	// (ApprovalCheck.CheckMode), read once from the snapshot.
	checkMode  bool
	prs        []PullRequest
	readiness  []Readiness
	priority   []rankEligibility
	trunk      []string
	trunkKnown []bool
	// chain is each pull request's landing run, bottom first; nil where it is broken.
	chain [][]int
	// reach is every layer each pull request's chain walked onto, a broken chain's included.
	reach []map[int]bool
	// A lower layer's own check serves upper layers too, but an ineligible upper
	// layer cannot give it a rank with which to hold another pull request.
	sources []rankSources
	// runSources is the effective ranks of the ready layers of each pull request's landing run,
	// each place once; nil where no layer of the run is ready.
	runSources        [][]int
	unreadLayer       []Readiness
	strictQueueUnread []bool
	// atHead is the places of the pull requests at each head.
	atHead map[string][]int
	// flying is whether each pull request is a member of a group of the merge bot in flight at
	// its head (BotFacts.InFlight).
	flying []bool
	// judgedOnly leaves out render's publication of a base-settled run (render), so a test can
	// compare what the window publishes with what it judged (export_test.go).
	judgedOnly bool
	// staleLandings is each landing the conflict worker could not judge because the layer's own
	// stack is not up to date (staleAnswers), which a run reads of itself (judgeRun).
	staleLandings map[landingChange]bool
}

type rankSources struct {
	judged, holds []int
}

func newWindow(s Snapshot) *window {
	prs := slices.Clone(s.PullRequests)
	slices.SortFunc(prs, func(a, b PullRequest) int { return cmp.Compare(a.Number, b.Number) })
	w := &window{s: s, checkMode: s.ApprovalCheck.CheckMode(s.RequiredChecks), prs: prs, readiness: make([]Readiness, len(prs)), priority: make([]rankEligibility, len(prs)),
		trunk: make([]string, len(prs)), trunkKnown: make([]bool, len(prs)), chain: make([][]int, len(prs)), reach: make([]map[int]bool, len(prs)),
		unreadLayer: make([]Readiness, len(prs)), atHead: map[string][]int{}, flying: make([]bool, len(prs))}
	w.strictQueueUnread = make([]bool, len(prs))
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
				if QueuePlaceUnread(p) {
					w.strictQueueUnread[i] = true
					w.unreadLayer[i] = p.unreadAs(UnreadQueue, fmt.Sprintf("the queue of #%d", p.Number))
				}
				w.readiness[i] = Readiness{Failed: name, Reason: "the required check " + name + " has no successful run at " + p.Head[:min(7, len(p.Head))]}
			}
		}
		w.priority[i] = w.approvalRank(p, w.readiness[i])
		settled := settledNotReady(p, w.readiness[i], required, s.Rules.CheckApps, approvalCheck, s.BotHeadChecks)
		if settled {
			w.priority[i] = rankExcluded
		}
		layer := w.readiness[i]
		if p.Draft && p.stateUnread() {
			undrafted := p
			undrafted.Draft = false
			layer = ReadyWithChecks(undrafted, s.RequiredChecks, required, s.Rules.CheckApps, s.ApprovalCheck)
			settled = settledNotReady(p, layer, required, s.Rules.CheckApps, approvalCheck, s.BotHeadChecks)
		}
		if layer.Unread != "" && !settled && !approvalRefused(p, s.ApprovalCheck, w.checkMode) && (p.Queued || w.approvalEvidence(p) || QueuePlaceUnread(p)) {
			w.unreadLayer[i] = layer
		}
		w.trunk[i], w.trunkKnown[i] = trunkOf(p, s.DefaultBranch)
		w.chain[i], w.reach[i] = w.walk(i, byHeadRef)
		w.atHead[p.Head] = append(w.atHead[p.Head], i)
		w.flying[i] = s.Bot != nil && p.Head != "" && slices.Contains(s.Bot.InFlight, HeadRef{Number: p.Number, Head: p.Head})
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

// lend adds to each pull request the ranks it inherits. A ready upper layer that lands on the
// default branch lends its rank to each layer below it in its validated stack run (stackRun):
// GitHub reads a lower layer's one check for a request of that layer alone and for the whole
// stack, so the lower layer counts at the higher of its own rank and that one for both. A layer
// above the lender lends to the same layers, so a rank passes through every layer between. Every
// snapshot lends anew, so a layer that is no longer ready, or no longer lands the lower layer,
// lends nothing more. The rank lent is the upper layer's issue's whole rank, its inheritance from
// each unfinished issue that waits on it included.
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
	if w.unreadLayer[i].Unread == "" {
		return w.rankReady(i) && w.botUnread(i) != ""
	}
	if w.strictQueueUnread[i] || QueuePlaceUnread(*p) {
		return true
	}
	if w.priority[i] == rankExcluded {
		return false
	}
	if w.s.Bot == nil {
		return true
	}
	if w.flying[i] || slices.Contains(w.s.Bot.Excluded, HeadRef{Number: p.Number, Head: p.Head}) {
		return false
	}
	offer, read := w.s.Bot.Takes[p.Number]
	return !read || offer.Take || offer.Unread != ""
}

func (w *window) lenderFact(i int) (string, string) {
	if r := w.unreadLayer[i]; r.Unread != "" {
		return r.Unread, r.Cause
	}
	return w.botUnread(i), ""
}

// stackLending records every eligible ready upper layer that lends to each open lower pull
// request. Both ranks must be known and name different issues, and the lender's GitHub stack
// must have been read now. The answer selects among these facts using the caller's readable
// rank inputs, never the window's own effective ranks. Completion supplies the stored pass time.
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

// stackRun is u's landing run where u's stack shows it now, else nil: u's intact chain of
// in-repository layers (walk) down to the trunk of u's GitHub stack as read now (nativeStack),
// with no layer of it read now in another stack. A layer below u needs no stack read of its own:
// the reconcile reads a stack only while a pull request is approved or queued, so a bottom layer
// can hold only the read of no stack its opening gave. A run of u alone needs no
// stack. A stack not read now, a broken or ambiguous chain, and a layer read now in another stack
// give no run, so no rank and no success come of a guessed membership.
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

// nativeStack is pull request i's GitHub stack as read now: read at its head and base, and no
// later read of it failed. A failed read leaves the earlier read in place, which is stale.
func (w *window) nativeStack(i int) (StackPlace, bool) {
	p := w.prs[i]
	if p.Stack == nil || !stackReadNow(p) {
		return StackPlace{}, false
	}
	return *p.Stack, true
}

// trunkOf is the branch p lands on. A failed stack read leaves the trunk unknown
// unless the pull request is directly based on the default branch.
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

// subject is whether pull request i gets a verdict: open, not a draft, landing on the default
// branch or a trunk not read, and, for a repository with no bot facts (Snapshot.Bot), with the
// approval evidence its repository's mode reads (approvalEvidence) or a place in the queue. A
// repository whose bot mode is not off judges each such pull request, ready or not (spec R12),
// since its verdict decides whether its CI tests. In review mode a pull request whose reviews were
// not read may hold an approval no read has returned yet, so it gets a verdict, Not judged while
// Ready answers its reviews unread, rather than leave a head it shares to the verdicts of the
// others alone; and its state is not read (unread), so a lower-ranked pull request whose change
// conflicts with it gets no new success. That holds unless GitHub answers it CONFLICTING at its
// head and base: outside the queue, Ready refuses it on that conflict before it reads its reviews
// (ApprovalReadiness), so it holds nothing, and a lower-ranked pull request whose change conflicts
// with it can get a success.
func (w *window) subject(i int) bool {
	p := w.prs[i]
	if !p.Queued && (p.Draft || w.s.Bot == nil && !w.approvalEvidence(p)) {
		return false
	}
	return w.mayLandOnDefault(i)
}

// approvalEvidence is whether p holds the approval evidence its repository's mode reads, or that
// evidence was not read (the package's approvalEvidence, in w's mode).
func (w *window) approvalEvidence(p PullRequest) bool {
	return approvalEvidence(w.checkMode, p)
}

// checkEvidence is the approval evidence of a pull request in check mode, as a standing approval
// at any commit is in review mode: a run of the approval check read at Head
// (PullRequest.ApprovalCheck), whatever its App or conclusion, which Ready judges, or that check
// not read.
func checkEvidence(p PullRequest) bool {
	return p.ApprovalCheck != nil || slices.Contains(p.Unread, UnreadApprovalCheck)
}

// mayLandOnDefault is whether pull request i lands on the default branch or a trunk not read.
func (w *window) mayLandOnDefault(i int) bool {
	return w.s.DefaultBranch == "" || !w.trunkKnown[i] || w.trunk[i] == w.s.DefaultBranch
}

// queued is whether pull request i is in the merge queue by a queue fact that was read.
func (w *window) queued(i int) bool {
	return queuedAndRead(w.prs[i])
}

func (w *window) readyOnDefault(i int) bool {
	return (!w.prs[i].Draft || w.queued(i)) && w.readiness[i].Ready && w.trunkKnown[i] && w.trunk[i] == w.s.DefaultBranch && !w.stackUnread(i) && w.botTakes(i)
}
func (w *window) rankReady(i int) bool {
	return w.readiness[i].Ready && w.priority[i] == rankEligible
}

// holder is whether pull request i holds lower ones: ready, landing on the default branch, for a
// layer of a stack on a run its stack shows now (stackRun), and one the merge bot would take
// (botTakes).
func (w *window) holder(i int) bool {
	return w.priority[i] == rankEligible && w.readyOnDefault(i)
}

// stackUnread is whether pull request i is a layer of a stack whose run its stack does not show
// now: the merge bot leaves it out with its stack not read, so it holds nothing, and what it would
// hold is not judged (unread).
func (w *window) stackUnread(i int) bool {
	return len(w.chain[i]) > 1 && w.stackRun(i) == nil
}

// botTakes is whether the merge bot would take pull request i (BotView.WouldTake): true for a
// repository with no bot facts, and for a queued pull request, whose queued work lands.
func (w *window) botTakes(i int) bool {
	if w.s.Bot == nil || w.queued(i) {
		return true
	}
	return w.s.Bot.Takes[w.prs[i].Number].Take
}

// maySetRank identifies candidates the merge bot must judge for a subject-side stack rank or a hold.
// Queued pull requests and groups in flight need no offer from the merge bot.
func (w *window) maySetRank(i int) bool {
	return (w.rankReady(i) || w.readiness[i].Ready && len(w.chain[i]) > 1) &&
		w.trunkKnown[i] && w.trunk[i] == w.s.DefaultBranch && !w.queued(i) && !w.flying[i]
}

// botUnread is the fact the merge bot could not read of pull request i, which may hold lower
// ones by rank: "" where it read every fact, and where i holds by no rank.
func (w *window) botUnread(i int) string {
	if w.s.Bot == nil || !w.maySetRank(i) {
		return ""
	}
	return w.s.Bot.Takes[w.prs[i].Number].Unread
}

// inFlight is whether pull request i is a member of a group the merge bot tests or merges, at
// its head, that may land on the default branch: it holds a conflicting pull request at any rank,
// since the bot cancels no running group, so the member merges first.
func (w *window) inFlight(i int) bool {
	return w.flying[i] && w.mayLandOnDefault(i)
}

func (w *window) sharesHead(i int) bool {
	return slices.ContainsFunc(w.atHead[w.prs[i].Head], func(j int) bool { return j != i && w.subject(j) })
}

// unread is whether pull request i may hold lower ones but a fact that says so was not read:
// its readiness names one that no fact read settles (settledNotReady), it is ready on a trunk not
// read, it is a ready layer on the default branch whose stack shows no run now (stackUnread), or
// the merge bot could not read whether it would take it (botUnread). A pull request with no queue
// place and no approval evidence of its repository's mode (approvalEvidence: in review mode a
// standing approval, in check mode a run of the approval check), neither of them unread, cannot be
// ready, whatever else is unread; nor can one whose required check, read at its head, has not
// passed, whatever its state, its reviews or its approval check say. A pull request that lands on
// a known trunk other than the default branch (mayLandOnDefault) holds nothing, whatever of it is
// unread, since were it ready it could hold no pull request there (holder), unless its queue place
// is unread.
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

// queueHolder is whether pull request i is an entry of the merge queue by a queue read that found
// it at its head, landing on the default branch: it holds a conflicting pull request outside the
// queue and outside its stack at any rank.
func (w *window) queueHolder(i int) bool {
	return w.queued(i) && w.holder(i)
}

// queueUnread is whether pull request i may land on the default branch and may be an entry of
// the queue, because its queue place was not read at its head or it is queued on a trunk not
// read.
func (w *window) queueUnread(i int) bool {
	p := w.prs[i]
	return w.mayLandOnDefault(i) && (QueuePlaceUnread(p) || w.queued(i) && !w.trunkKnown[i])
}

// queueEntry is whether pull request q is a confirmed or unread entry of the merge queue: it is
// asked about at any rank.
func (w *window) queueEntry(q int) bool {
	return w.queueHolder(q) || w.queueUnread(q)
}

// place was not read.
func (w *window) holderUnread(q int) bool {
	return w.unread(q) || w.queueUnread(q)
}

// sameStack is whether the current stack reads agree or one's chain reaches the other.
func (w *window) sameStack(i, j int) bool {
	if a, ok := w.nativeStack(i); ok {
		if b, ok := w.nativeStack(j); ok && a.Number == b.Number {
			return true
		}
	}
	return w.reach[i][j] || w.reach[j][i]
}

// joinsStack is whether q is in the stack of another pull request at i's head. i's merge lands
// that pull request's change, which q's stack lands as one of its layers, so q holds nothing of i
// through the head they share, as it holds nothing of that layer. It reads only facts read
// now (stackMates), so a stack or a chain that was not read gives no new success.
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

// counts is whether rank q counts against rank x in a hold: either is not read, or q's effective
// rank is above x's (compareEffective). A q that shares x's effective rank does not count.
func counts(q, x DeliveryRank) bool {
	return !q.Known || !x.Known || compareEffective(q, x) == Above
}

// question names a layer x of a subject's landing run and a possible holder q. byRank is
// countsAgainstRun for a question about q's Head, and false for a queueHead question. queueHead
// marks a question about q's last-read QueueHead; such a question never holds. noHead marks a q
// with no head commit (key is empty and Needed skips it, while judge reads q's state as not read).
type question struct {
	x, q      int
	key       ConflictKey
	byRank    bool
	queueHead bool
	noHead    bool
}

// ask is whether subject i's layer x asks about pull request q, and whether q counts against the
// run by delivery rank. A member of a group in flight is asked about at any rank, and a subject
// that is one is asked only about those and the entries of the merge queue, since it merges
// first.
func (w *window) ask(i, x, q int, ranks []int) (byRank, ok bool) {
	p := w.prs[q]
	switch {
	case q == i:
		// A pull request does not hold itself.
		return false, false
	case p.Head != "" && (p.Head == w.prs[i].Head || p.Head == w.prs[x].Head):
		// Two pull requests at one head share one change and one verdict.
		return false, false
	case !w.holder(q) && !w.holderUnread(q) && !w.inFlight(q):
		return false, false
	case w.sameStack(i, q) || w.joinsStack(i, q):
		// Layers of one stack, or of another pull request's stack at i's head, do not hold one another.
		return false, false
	}
	byRank = !w.inFlight(i) && w.priority[q] != rankExcluded && w.countsAgainstRun(q, ranks)
	return byRank, byRank || w.queueEntry(q) || w.inFlight(q)
}

// askQueueHead is whether subject i's layer x also asks about pull request q's last-read
// QueueHead, beside q's Head.
func (w *window) askQueueHead(i, x, q int) bool {
	p := w.prs[q]
	return w.queueUnread(q) && p.QueueHead != "" && p.QueueHead != p.Head && p.QueueHead != w.prs[i].Head && p.QueueHead != w.prs[x].Head
}

// A queued or broken landing run asks nothing, and no pull request in the run's stack, or in the
// stack of another pull request at its head, is asked about. A pull request with no head commit
// emits a noHead entry instead of a conflict question, so Needed skips it and judge reads its
// state as not read. A queue-unread pull request whose QueueHead is not empty and differs from its
// Head, from the subject's head and from layer x's head also gets a second question protecting
// QueueHead (askQueueHead).
func (w *window) questions(i int) []question {
	if w.queued(i) || !w.trunkKnown[i] || w.chain[i] == nil {
		return nil
	}
	var asked []question
	below := ""
	for _, x := range w.chain[i] {
		ranks := w.layerRanks(x, w.runSources[i])
		for q := range w.prs {
			byRank, ok := w.ask(i, x, q, ranks)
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

func (w *window) layerRanks(x int, runRanks []int) []int {
	if len(runRanks) == 0 {
		return w.sources[x].judged
	}
	return runRanks
}

// countsAgainstRun is whether q counts against layer x of i's run: one rank q counts at counts
// against every rank the run is judged at (counts). A hold compares effective ranks alone, and two
// different issues can share one, as an unfinished start prerequisite shares the rank of each
// issue it blocks. So that is whether the highest effective rank q counts at is strictly above
// the highest the run is judged at, where a rank not read on either side may be above any: a q at
// the run's highest effective rank counts against nothing of it.
func (w *window) countsAgainstRun(q int, ranks []int) bool {
	sources := w.sources[q]
	return slices.ContainsFunc(sources.judged, func(s int) bool {
		return (s == q || w.priority[s] != rankExcluded) && w.rankCouldHold(s, ranks)
	})
}

func (w *window) rankCouldHold(source int, ranks []int) bool {
	return !slices.ContainsFunc(ranks, func(r int) bool { return !counts(w.prs[source].Rank, w.prs[r].Rank) })
}

func (w *window) carryFact(i int) string {
	return fmt.Sprintf("whether the approval of #%d carries to its head", w.prs[i].Number)
}

// outranks is whether q's effective rank is above every rank of places, each read, as a hold
// compares them (compareEffective): one rank q counts at, read, is above each of them. A rank not
// read is above none and below none, and an effective rank another issue shares is not above it.
func (w *window) outranks(q int, places []int) bool {
	return w.ranksAbove(w.sources[q].holds, places, compareEffective)
}

// ranksAbove is whether one of the ranks of sources, read, is above every rank of places, each
// read, by compare: compareEffective for a hold (outranks), and CompareRank, the total order, for
// the order in which the queue cap gives places (capOrder).
func (w *window) ranksAbove(sources, places []int, compare func(a, b DeliveryRank) Order) bool {
	return slices.ContainsFunc(sources, func(s int) bool {
		return w.prs[s].Rank.Known && !slices.ContainsFunc(places, func(r int) bool {
			return !w.prs[r].Rank.Known || compare(w.prs[s].Rank, w.prs[r].Rank) != Above
		})
	})
}

func (w *window) addUnreadRanks(f *facts, places []int, peer bool) {
	for _, r := range places {
		rank := w.prs[r].Rank
		if !rank.Known {
			f.addRead(rank.Unread, "", peer && rank.LinkUnread)
		}
	}
}

// Needed is the union of conflict questions of the possible readings of the snapshot.
func Needed(s Snapshot) []conflicts.Question {
	return newWindow(s).needed()
}

func (w *window) needed() []conflicts.Question {
	var needed []conflicts.Question
	for _, g := range w.neededBySubject() {
		needed = append(needed, g.questions...)
	}
	return needed
}

type subjectQuestions struct {
	number    int
	first     bool
	questions []conflicts.Question
}

func (w *window) neededBySubject() []subjectQuestions {
	return w.bySubject(map[conflicts.Question]bool{})
}

func (w *window) subjectSets() []subjectQuestions {
	return w.bySubject(nil)
}

func (w *window) bySubject(seen map[conflicts.Question]bool) []subjectQuestions {
	if w.s.Unread != "" {
		return nil
	}
	index := w.completionIndex()
	staged := w.stagedDecisionSubjects()
	var groups []subjectQuestions
	for _, i := range w.askOrder(staged) {
		g := subjectQuestions{number: w.prs[i].Number, first: staged[i] || w.readiness[i].Ready && w.botTakes(i)}
		own := seen
		if own == nil {
			own = map[conflicts.Question]bool{}
		}
		for _, q := range index.questions[i] {
			if q.noHead {
				continue
			}
			c := conflicts.Question{Below: q.key.Below, Head: q.key.Head, Protected: q.key.Protected}
			if !own[c] {
				own[c] = true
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

// judgement is one subject's own verdict before its head is judged, and, where the queue cap
// makes it wait, what it waits on: a place in the queue (wait, WaitsForCap) or a layer below it in
type judgement struct {
	kind             VerdictKind
	holders          []Holder
	confirmed        []Holder
	unread           facts
	subjectUnread    bool
	runUnread        bool
	unanswered       bool
	wait             CapWait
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
	names  []string
	causes map[string]string
	kinds  unreadFactKinds
}

func factOf(fact, cause string) facts {
	var f facts
	f.add(fact, cause)
	return f
}

// Shared-head aggregation must not replace a fact's first recorded cause.
func (f *facts) add(fact, cause string) { f.addRead(fact, cause, false) }

func (f *facts) addRead(fact, cause string, peer bool) {
	kind := unreadOther
	if peer {
		kind = unreadPeer
	}
	f.addKind(fact, cause, kind)
}

func (f *facts) addKind(fact, cause string, kind unreadFactKinds) {
	if fact == "" {
		return
	}
	f.kinds |= kind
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
	f.kinds |= g.kinds
	for _, fact := range g.names {
		f.addKind(fact, g.causes[fact], 0)
	}
}

// A dependent names the same readiness fact and cause as the pull request it waits on, else the
// fact the merge bot could not read of it (botUnread). One that lands on a known trunk other than
// the default branch holds only by its unread queue place (unread), so a dependent names its queue.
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

func PendingMergeability(number int) string {
	return fmt.Sprintf("GitHub's mergeable answer of #%d", number)
}

func (w *window) addPeerUnread(f *facts, q question) {
	fact, cause := w.unreadFact(q.q)
	p := w.prs[q.q]
	peer := false
	if !q.queueHead && !w.queueUnread(q.q) && w.priority[q.q] != rankCarryUnread {
		switch w.readiness[q.q].Fact {
		case UnreadState, UnreadChecks:
			peer = true
		default:
			peer = p.Rank.LinkUnread && fact != "" && fact == w.botUnread(q.q) ||
				p.Mergeable == MergeableUnknown && fact == PendingMergeability(p.Number)
		}
	}
	f.addRead(fact, cause, peer)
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
	return p.Mergeable == MergeableYes && (!answered || take.Take)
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
		return judgement{kind: NotJudged, unread: factOf(w.s.Unread, ""), subjectUnread: true}
	}
	if w.s.Bot != nil && w.s.Bot.Unread != "" && !w.s.GiveWay {
		// Any pull request may be a member in flight, which holds at any rank.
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
	runUnread := w.strictQueueUnread[i] && w.sharesHead(i)
	if runUnread {
		unread.add(w.unreadLayer[i].Unread, w.unreadLayer[i].Cause)
	}
	asked := w.questions(i)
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
				unread.add(fmt.Sprintf("the stack of #%d, not up to date", w.prs[x].Number), "")
			}
			below = head
		}
	}
	for _, q := range asked {
		x, other := w.prs[q.x], w.prs[q.q]
		if q.noHead {
			unread.add(fmt.Sprintf("the state of #%d", other.Number), "")
			continue
		}
		answer, ok := a[q.key]
		switch {
		case !ok || !answered(answer):
			unanswered = unanswered || !staleStack(answer)
			if staleStack(answer) {
				runUnread = true
				unread.add(fmt.Sprintf("the stack of #%d, not up to date", x.Number), "")
			} else if w.holderUnread(q.q) {
				unread.add(w.unreadFact(q.q))
				unanswered = true
			} else {
				unread.addKind(fmt.Sprintf("the conflict of #%d with #%d", x.Number, other.Number), "", unreadConflict)
				unanswered = true
			}
		case answer.Verdict == conflicts.VerdictConflict:
			// A confirmed merge-queue holder and a member of a group in flight hold at any rank, and a
			// ready holder whose effective rank is strictly above every effective rank the run is
			// judged at holds it (outranks), by its head commit (never by an older QueueHead, whose
			// queue place was not read); a ready holder at the run's effective rank, another issue's
			// that shares it, holds nothing. Else a rank not read, or the holder's state not read, is
			// what is missing.
			ranks := w.layerRanks(q.x, w.runSources[i])
			if !q.queueHead && (w.queueHolder(q.q) || w.inFlight(q.q) || w.holder(q.q) && q.byRank && w.outranks(q.q, ranks)) {
				if !w.s.GiveWay {
					holders = append(holders, Holder{Number: other.Number, Layer: x.Number, Files: slices.Clone(answer.Files)})
				}
				continue
			}
			if q.byRank {
				w.addUnreadRanks(&unread, ranks, false)
				w.addUnreadRanks(&unread, w.sources[q.q].holds, true)
				for _, lender := range w.sources[q.q].judged[1:] {
					if w.priority[lender] == rankCarryUnread && w.rankCouldHold(lender, ranks) {
						unread.add(w.carryFact(lender), "")
					}
				}
			}
			if w.holderUnread(q.q) {
				w.addPeerUnread(&unread, q)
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
		return judgement{kind: NotJudged, confirmed: confirmed, unread: unread, subjectUnread: true, unanswered: true, runUnread: runUnread,
			conflictReadOnly: unread.kinds == unreadConflict && !baseConflict && len(holders) == 0}
	case len(holders) > 0:
		return judgement{kind: Held, holders: holders, unread: unread, subjectUnread: subjectUnread, runUnread: runUnread, baseSettled: baseSettled}
	case len(unread.names) > 0:
		return judgement{kind: NotJudged, unread: unread, subjectUnread: subjectUnread, runUnread: runUnread, baseSettled: baseSettled,
			peerReadOnly: unread.kinds == unreadPeer && !baseConflict && w.canDeferPeerRead(i)}
	case baseConflict:
		return judgement{kind: ConflictsWithBase, baseSettled: baseSettled}
	}
	return judgement{kind: Free}
}

// holdStands is whether nothing unread can lift a hold that pull request i's answered questions
// name: i is alone at its head, and every fact is read of i, of each layer its merge lands and of
// each pull request above one of those, which could lend it a higher rank. A conflict question with no
// answer can only add a holder, and so can any other unread fact but one of the holder: the stack of
// a layer below the holder, or the holder's own issue where a layer above lends it the rank it holds
// by, can end its claim. A Held verdict stands beside such a fact too.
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
// for each merge group, with a in place of the conflict worker. Each pull request counts at its
// effective rank: its own, and that of each ready upper layer of its stack that lands it. A
// head several subjects share is judged once, at the highest effective rank of its ready
// subjects: every subject at it shows the verdict of its top subjects, those of that rank, and
// where several share it the head is held only when every top is. A subject keeps its own
// verdict there, whatever its top subjects', where it is queued or a fact of its own is not read:
// its rank, its readiness, its stack, an answer to a conflict question of its run, its stack not
// up to date at the head, or, under strict head checks, its queue place at the head, on which it
// is then Not judged. With no ready subject at it, each keeps its own verdict, and the head fails
// when one is Held or Not judged. If a subject is already queued, the shared check stays
// successful for that stay.
// The queue cap judges last (admit): of the heads every other rule passes, it frees those of the
// highest-ranked ready pull requests the queue has places for, and the others wait. Beside the
// verdicts, Evaluate answers that order, the admission list.
func Evaluate(s Snapshot, a Answers) Evaluation {
	return newWindow(s).evaluate(a)
}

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

// judgeHead is the verdict of head, at which the subjects members are, in number order.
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
			// Tied tops at one head meet one holder through one change, which each names as its
			// own layer: the holder is kept once for each head of a layer it conflicts with.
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
			// list offers it (admit), whatever else of it is unread.
			if own[k].runUnread && len(members) > 1 {
				ownRun[k], keeps = true, true
			}
			switch {
			// A shared passing check would let the unread member enter the queue, too.
			case w.queued(i), own[k].subjectUnread, own[k].unanswered:
				if best == 2 || best == 1 && unread.kinds != unreadConflict {
					judged[k].conflictReadOnly = false
				}
				mine[k] = judged[k]
				continue
			case best == 2:
				judged[k] = judgement{kind: Held, holders: holders}
			case best == 1:
				judged[k] = judgement{kind: NotJudged, unread: unread, unanswered: unanswered,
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
// base-settled member that is Not judged as a conflict with the default branch: GitHub holds that
// run until the default branch is merged in, whatever the unread fact says. Only the published
// verdict changes; the head's judgement, the replay and the queue cap's admissions keep Not judged.
func (w *window) render(h headJudgement) HeadVerdict {
	verdict := HeadVerdict{Head: h.head, Conclusion: "success", Kept: h.kept, PullRequests: make([]PullRequestVerdict, len(h.members)), Rank: w.postRank(h.members)}
	for k, i := range h.members {
		j := h.judged[k]
		published := j.kind == NotJudged && h.baseSettled[k] && !w.judgedOnly
		if published {
			j = judgement{kind: ConflictsWithBase}
		}
		verdict.PullRequests[k] = PullRequestVerdict{Number: w.prs[i].Number, Kind: j.kind, Holders: j.holders, confirmed: j.confirmed, Unread: j.unread.names, Causes: j.unread.causes, Wait: j.wait, LowerLayer: j.lowerLayer}
		verdict.PullRequests[k].judgedNotJudged = published
		verdict.PullRequests[k].peerReadOnly = j.peerReadOnly
		verdict.PullRequests[k].ConflictReadPending = j.conflictReadOnly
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

// tops is the places in members of the ready subjects whose effective rank no other ready subject
// at the head is above (outranks): the subjects of the highest effective rank, at which the head
// is judged, every one of them where several issues share it. A rank not read is above none and
// below none.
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

// postRank is the rank a head's post is ordered by: the highest of the effective ranks of members
// that was read, by postOrder, and a rank not read where none was.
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
