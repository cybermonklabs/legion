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
// branch's rules found beside the names they require. Bot is the merge bot's facts of a repository
// whose bot mode is not off (BotView.Facts), nil for any other; the evaluator fills it too.
type Snapshot struct {
	Repo, DefaultBranch, BaseSHA string
	RequiredChecks               []string
	Rules                        BranchRules `json:",omitzero"`
	BotHeadChecks                bool        `json:",omitempty"`
	ApprovalCheck                ApprovalCheck
	PullRequests                 []PullRequest
	MergeGroups                  []string
	Queue                        []QueueEntry
	QueueUnread                  string // "", or "the merge queue of <repo>"
	QueueCap                     int
	Unread                       string // "", "GitHub not read yet", or "GitHub not read since <time>"
	GiveWay                      bool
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
	Causes map[string]string
	Wait   CapWait
	// LowerLayer is, for a pull request that waits for a layer below it in its stack
	// (WaitsForLayer), the number of that layer, neither in the merge queue nor freed, which it
	// cannot enter the queue before; 0 for every other verdict.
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
	runSources [][]int
	// unreadLayer is the readiness of each pull request that may be ready though its readiness names
	// a fact not read, zero for any other: no fact read settles it not ready, neither a required
	// check that has not passed at its head (settledNotReady) nor its approval (approvalRefused), and
	// it holds a queue place or the approval evidence of its repository's mode, either of them
	// perhaps not read (approvalEvidence). A draft flag beside a state not read settles nothing,
	// since a read of the state that fails leaves the flag of the last one: such a pull request's
	// readiness here is the one without the flag.
	unreadLayer []Readiness
	// strictQueueUnread marks an otherwise ready subject that fails a strict head check, but
	// could still be ready if queued. Only this readiness fact is completed for the subject itself.
	strictQueueUnread []bool
	// atHead is the places of the pull requests at each head.
	atHead map[string][]int
	// flying is whether each pull request is a member of a group of the merge bot in flight at
	// its head (BotFacts.InFlight).
	flying []bool
}

type rankSources struct {
	judged, holds []int
	unreadLenders []int
}

func newWindow(s Snapshot) *window {
	prs := slices.Clone(s.PullRequests)
	slices.SortFunc(prs, func(a, b PullRequest) int { return cmp.Compare(a.Number, b.Number) })
	w := &window{s: s, checkMode: s.ApprovalCheck.CheckMode(s.RequiredChecks), prs: prs, readiness: make([]Readiness, len(prs)), priority: make([]rankEligibility, len(prs)),
		trunk: make([]string, len(prs)), trunkKnown: make([]bool, len(prs)), chain: make([][]int, len(prs)), reach: make([]map[int]bool, len(prs)),
		sources: make([]rankSources, len(prs)), runSources: make([][]int, len(prs)), unreadLayer: make([]Readiness, len(prs)), atHead: map[string][]int{}, flying: make([]bool, len(prs))}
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
					// A queued pull request is ready whatever its checks say (ReadyWithChecks).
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
		switch {
		case w.readyOnDefault(u):
			run := w.stackRun(u)
			for _, layer := range run[:max(len(run)-1, 0)] {
				w.sources[layer].judged = append(w.sources[layer].judged, u)
			}
		case w.mayLendUnreadRank(u):
			run := w.stackRun(u)
			for _, layer := range run[:max(len(run)-1, 0)] {
				w.sources[layer].unreadLenders = append(w.sources[layer].unreadLenders, u)
			}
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

// mayLendUnreadRank reports whether i could lend its rank to a holder if ready. The merge bot does not
// ask for an offer while readiness is unread, so an absent offer does not rule out lending.
func (w *window) mayLendUnreadRank(i int) bool {
	p := &w.prs[i]
	if p.Draft || !w.trunkKnown[i] || w.trunk[i] != w.s.DefaultBranch {
		return false
	}
	if w.unreadLayer[i].Unread == "" {
		return w.rankReady(i) && w.botUnread(i) != ""
	}
	if w.strictQueueUnread[i] || QueuePlaceUnread(*p) {
		return true // An entry confirmed in the queue needs no offer or approval-rank check.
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
	return w.readiness[i].Ready && w.trunkKnown[i] && w.trunk[i] == w.s.DefaultBranch && !w.stackUnread(i) && w.botTakes(i)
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

// unread is whether pull request i may hold lower ones but a fact that says so was not read:
// its readiness names one that no fact read settles (settledNotReady), it is ready on a trunk not
// read, it is a ready layer on the default branch whose stack shows no run now (stackUnread), or
// the merge bot could not read whether it would take it (botUnread). A pull request with no queue
// place and no approval evidence of its repository's mode (approvalEvidence: in review mode a
// standing approval, in check mode a run of the approval check), neither of them unread, cannot be
// ready, whatever else is unread; nor can one whose required check, read at its head, has not
// passed, whatever its state, its reviews or its approval check say.
func (w *window) unread(i int) bool {
	switch w.priority[i] {
	case rankExcluded:
		return false
	case rankCarryUnread:
		return true
	}
	p := w.prs[i]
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

// holderUnread is whether a fact that decides whether pull request q holds by rank or by queue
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

// questions reads every layer a merge lands at the run's ranks (runRanks), or at each layer's own
// effective rank when the run has none. It asks about confirmed and unread entries of the merge
// queue that may land on the default branch at any rank (ask, queueEntry).
// A queued or broken landing run asks nothing, and no pull request in the run's stack, or in the
// stack of another pull request at its head, is asked about. A pull request with no head commit
// emits a noHead entry instead of a conflict question, so Needed skips it and judge reads its
// state as not read. A queue-unread pull request whose QueueHead is not empty and differs from its
// Head, from the subject's head and from layer x's head also gets a second question protecting
// QueueHead (askQueueHead).
func (w *window) questions(i int, runRanks, loans []int) []question {
	if w.queued(i) || !w.trunkKnown[i] || w.chain[i] == nil {
		return nil
	}
	var asked []question
	below := ""
	for _, x := range w.chain[i] {
		ranks := w.layerRanks(x, runRanks, loans)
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

// runRanks is the effective ranks of the run's read-ready and assumed-ready layers.
func (w *window) runRanks(i int, ready, loans []int) []int {
	ranks := w.runSources[i]
	if len(loans) != 0 {
		for _, layer := range w.chain[i] {
			if w.readiness[layer].Ready || slices.Contains(ready, layer) {
				ranks = w.borrowedRanks(ranks, w.sources[layer].unreadLenders, loans)
			}
		}
	}
	copied := false
	for _, layer := range ready {
		for _, source := range w.sources[layer].judged {
			if slices.Contains(ranks, source) {
				continue
			}
			if !copied {
				buf := make([]int, len(ranks), len(ranks)+len(ready))
				copy(buf, ranks)
				ranks, copied = buf, true
			}
			ranks = append(ranks, source)
		}
	}
	return ranks
}

func (w *window) layerRanks(x int, runRanks, loans []int) []int {
	if len(runRanks) == 0 {
		sources := w.sources[x]
		return w.borrowedRanks(sources.judged, sources.unreadLenders, loans)
	}
	return runRanks
}

// borrowedRanks does not change the stored ranks: a loan counts only in its completion.
func (w *window) borrowedRanks(ranks, lenders, loans []int) []int {
	copied := false
	for _, lender := range lenders {
		if !slices.Contains(loans, lender) || slices.Contains(ranks, lender) {
			continue
		}
		if !copied {
			buf := make([]int, len(ranks), len(ranks)+len(loans))
			copy(buf, ranks)
			ranks, copied = buf, true
		}
		ranks = append(ranks, lender)
	}
	return ranks
}

// maxUnreadLayers is the most layers below a pull request whose readiness was not read that judge
// completes: past it, too many sets of them would be judged, and the pull request is Not judged.
const maxUnreadLayers = 4

// unreadLowerLayers lists the layers below i that might be ready.
func (w *window) unreadLowerLayers(i int) (layers []int) {
	if w.chain[i] == nil {
		return nil
	}
	for _, layer := range w.chain[i][:len(w.chain[i])-1] {
		if w.unreadLayer[layer].Unread != "" {
			layers = append(layers, layer)
		}
	}
	return layers
}

// eachReadySet visits all lower-layer completions. When the subject could also be ready,
// it supplies each completion with the subject counted ready.
func (w *window) eachReadySet(i int, layers []int, visit func(ready, withSubject []int)) {
	var buf [maxUnreadLayers + 1]int
	for mask := range 1 << len(layers) {
		ready := buf[:0]
		for k, layer := range layers {
			if mask&(1<<k) != 0 {
				ready = append(ready, layer)
			}
		}
		var withSubject []int
		if w.strictQueueUnread[i] || w.unreadLayer[i].Unread != "" {
			withSubject = append(ready, i)
		}
		visit(ready, withSubject)
	}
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
	}) || slices.ContainsFunc(sources.unreadLenders, func(s int) bool { return w.rankCouldHold(s, ranks) })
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

func (w *window) addUnreadRanks(f *facts, places []int) {
	for _, r := range places {
		if !w.prs[r].Rank.Known {
			f.add(w.prs[r].Rank.Unread, "")
		}
	}
}

// Needed is every conflict question Evaluate reads for s, for holders and unread pull requests
// alike, with each set of unread layers judge counts ready (eachReadySet), each once, at s.BaseSHA.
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
		askRun := func(ready []int) {
			for _, q := range w.questions(i, w.runRanks(i, ready, nil), nil) {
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
		layers := w.unreadLowerLayers(i)
		if len(layers) > maxUnreadLayers {
			askRun(nil)
		} else {
			w.eachReadySet(i, layers, func(ready, withSubject []int) {
				askRun(ready)
				if len(withSubject) > 0 {
					askRun(withSubject)
				}
			})
		}
	}
	return needed
}

// judgement is one subject's own verdict before its head is judged, and, where the queue cap
// makes it wait, what it waits on: a place in the queue (wait, WaitsForCap) or a layer below it in
// its stack (lowerLayer, WaitsForLayer).
type judgement struct {
	kind          VerdictKind
	holders       []Holder
	unread        facts
	subjectUnread bool
	wait          CapWait
	lowerLayer    int
}

// Keep discovery order until the facts of different readiness completions are combined.
type facts struct {
	names  []string
	causes map[string]string
}

func factOf(fact, cause string) facts {
	var f facts
	f.add(fact, cause)
	return f
}

// Shared-head aggregation must not replace a fact's first recorded cause.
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

// A dependent names the same readiness fact and cause as the pull request it waits on, else the
// fact the merge bot could not read of it (botUnread).
func (w *window) unreadFact(q int) (string, string) {
	p := w.prs[q]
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
	return fmt.Sprintf("the queue of #%d", p.Number), p.UnreadCauses[UnreadQueue]
}

// judge is subject i's verdict before subjects at a shared head are combined. A subject of a
// repository unread past GitHubReadBound (Snapshot.GiveWay) gives way regardless of any hold,
// with the repository's unread-since text first so the title remains stable. A repository not
// read yet is Not judged within the bound; a queued subject stays queued either way. A verdict
// holds for every completion of the unread lower layers' readiness and of the subject's own
// unread readiness when it could be ready. If the verdicts differ, or more than four lower
// layers have unread readiness, the subject is Not judged.
func (w *window) judge(i int, a Answers, baseConflicts map[landingChange]bool, loans []int) judgement {
	j := w.judgeRun(i, a, baseConflicts, nil, loans)
	if j.kind == Queued || j.kind == GivesWay {
		return j
	}
	layers := w.unreadLowerLayers(i)
	if len(layers) == 0 && !w.strictQueueUnread[i] && w.unreadLayer[i].Unread == "" {
		return j
	}
	agree := len(layers) <= maxUnreadLayers
	ownChanges := false
	var subjectReadyKind VerdictKind
	if agree {
		w.eachReadySet(i, layers, func(ready, withSubject []int) {
			kind := j.kind
			if len(ready) != 0 {
				next := w.judgeRun(i, a, baseConflicts, ready, loans)
				kind = next.kind
				agree = agree && kind == j.kind
				j.unread.merge(next.unread)
			}
			if len(withSubject) != 0 {
				next := w.judgeRun(i, a, baseConflicts, withSubject, loans)
				if len(ready) == 0 {
					subjectReadyKind = next.kind
				} else {
					agree = agree && next.kind == subjectReadyKind
				}
				ownChanges = ownChanges || next.kind != kind
				j.unread.merge(next.unread)
			}
		})
	}
	if !agree || ownChanges {
		j.kind, j.holders = NotJudged, nil
		j.subjectUnread = j.subjectUnread || ownChanges
		if !agree {
			for _, layer := range layers {
				j.unread.add(w.lenderFact(layer))
			}
		}
		if ownChanges {
			r := w.unreadLayer[i]
			j.unread.add(r.Unread, r.Cause)
		}
	}
	slices.SortFunc(j.unread.names, compareFacts)
	return j
}

// compareFacts uses text order except for pull request numbers after '#'.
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

// A change that conflicts with the base does so regardless of the head the question protects.
type landingChange struct{ below, head string }

// judgeRun is judge's verdict of subject i with the layers ready counted ready.
func (w *window) judgeRun(i int, a Answers, baseConflicts map[landingChange]bool, ready, loans []int) judgement {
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
	runRanks := w.runRanks(i, ready, loans)
	asked := w.questions(i, runRanks, loans)
	var holders []Holder
	baseConflict := false
	if len(baseConflicts) > 0 {
		below := ""
		for _, x := range w.chain[i] {
			head := w.prs[x].Head
			if baseConflicts[landingChange{below, head}] {
				baseConflict = true
				break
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
			if staleStack(answer) {
				unread.add(fmt.Sprintf("the stack of #%d, not up to date", x.Number), "")
			} else if w.holderUnread(q.q) {
				unread.add(w.unreadFact(q.q))
			} else {
				unread.add(fmt.Sprintf("the conflict of #%d with #%d", x.Number, other.Number), "")
			}
		case answer.Verdict == conflicts.VerdictConflict:
			// A confirmed merge-queue holder and a member of a group in flight hold at any rank, and a
			// ready holder whose effective rank is strictly above every effective rank the run is
			// judged at holds it (outranks), by its head commit (never by an older QueueHead, whose
			// queue place was not read); a ready holder at the run's effective rank, another issue's
			// that shares it, holds nothing. Else a rank not read, or the holder's state not read, is
			// what is missing.
			ranks := w.layerRanks(q.x, runRanks, loans)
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
				for _, lender := range w.sources[q.q].unreadLenders {
					if w.rankCouldHold(lender, ranks) {
						unread.add(w.lenderFact(lender))
					}
				}
			}
			if w.holderUnread(q.q) {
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
	var baseConflicts map[landingChange]bool
	for key, answer := range a {
		if key.Base == w.s.BaseSHA && answer.Verdict == conflicts.VerdictChangeConflictsBase {
			if baseConflicts == nil {
				baseConflicts = make(map[landingChange]bool)
			}
			baseConflicts[landingChange{key.Below, key.Head}] = true
		}
	}
	for k, head := range heads {
		judged[k] = w.judgeHead(head, at[head], a, baseConflicts)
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

// headJudgement is one head's verdict before its copy is written: its subjects (members, in
// number order), each one's judgement, the places in members of its top ready subjects (tops),
// the place of the queued subject that keeps its check successful (queued, -1 for none), and
// whether the queue cap keeps the run published there (kept, decided in admit).
type headJudgement struct {
	head    string
	members []int
	judged  []judgement
	tops    []int
	queued  int
	kept    bool
}

// judgeHead is the verdict of head, at which the subjects members are, in number order.
func (w *window) judgeHead(head string, members []int, a Answers, baseConflicts map[landingChange]bool) headJudgement {
	judge := func(loans []int) headJudgement {
		own := make([]judgement, len(members))
		for k, i := range members {
			// A lender in the run is governed by the run's own readiness completions.
			active := loans
			if slices.ContainsFunc(loans, func(l int) bool { return slices.Contains(w.chain[i], l) }) {
				active = slices.DeleteFunc(slices.Clone(loans), func(l int) bool { return slices.Contains(w.chain[i], l) })
			}
			own[k] = w.judge(i, a, baseConflicts, active)
		}
		return w.combineHead(head, members, own, w.tops(members, loans))
	}
	h := judge(nil)
	if h.queued >= 0 || w.s.GiveWay {
		return h
	}
	var lenders []int
	for _, i := range members {
		for _, x := range w.chain[i] {
			for _, l := range w.sources[x].unreadLenders {
				if !slices.Contains(w.chain[i], l) && !slices.Contains(lenders, l) && w.rankCouldHold(l, w.sources[x].judged) {
					lenders = append(lenders, l)
				}
			}
		}
	}
	if len(lenders) == 0 {
		return h
	}
	var changed []facts
	compare := func(loans []int) {
		next := judge(loans)
		for k, base := range h.judged {
			if base.kind == next.judged[k].kind {
				continue
			}
			if changed == nil {
				changed = make([]facts, len(members))
			}
			for _, l := range loans {
				changed[k].add(w.lenderFact(l))
			}
		}
	}
	// For an unshared head, loans only add ranks to a run: checking its highest
	// possible ranks finds any change to an existing pass or hold.
	switch {
	case len(members) == 1:
		compare(lenders)
	case len(lenders) <= maxUnreadLayers:
		eachLoanCompletion(lenders, compare)
	default:
		// Past the limit no set of loans is judged, as past maxUnreadLayers below a pull request.
		changed = make([]facts, len(members))
		for k := range members {
			for _, l := range lenders {
				changed[k].add(w.lenderFact(l))
			}
		}
	}
	for k, f := range changed {
		if len(f.names) > 0 {
			f.merge(h.judged[k].unread)
			slices.SortFunc(f.names, compareFacts)
			h.judged[k] = judgement{kind: NotJudged, unread: f}
		}
	}
	return h
}

// eachLoanCompletion visits the nonempty subsets without copying the selection at each step.
func eachLoanCompletion(lenders []int, visit func([]int)) {
	selected := make([]int, 0, len(lenders))
	var choose func(int)
	choose = func(start int) {
		for k := start; k < len(lenders); k++ {
			selected = append(selected, lenders[k])
			visit(selected)
			choose(k + 1)
			selected = selected[:len(selected)-1]
		}
	}
	choose(0)
}

func (w *window) combineHead(head string, members []int, own []judgement, tops []int) headJudgement {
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
			unread.merge(own[k].unread)
		}
		for k, i := range members {
			switch {
			// A shared passing check would let the unread member enter the queue, too.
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

// render is the check run of a judged head: its conclusion, its title and each subject's line of
// its summary, and whether the run published there is kept as it is (kept).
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

// tops is the places in members of the ready subjects whose effective rank no other ready subject
// at the head is above (outranks): the subjects of the highest effective rank, at which the head
// is judged, every one of them where several issues share it. A rank not read is above none and
// below none.
func (w *window) tops(members, loans []int) []int {
	var tops []int
	for k, i := range members {
		if !w.readiness[i].Ready {
			continue
		}
		ranks := w.borrowedRanks(w.sources[i].judged, w.sources[i].unreadLenders, loans)
		above := slices.ContainsFunc(members, func(j int) bool {
			return w.readiness[j].Ready && w.ranksAbove(w.borrowedRanks(w.sources[j].judged, w.sources[j].unreadLenders, loans), ranks, compareEffective)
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
