package mergewindow

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"time"
)

// Snapshot is one repository's window as Dispatch read it: its default branch and that branch's
// head, the checks its rules require, its open pull requests the window reads (LoadWindowSnapshot
// in delivery), the heads of its open merge groups, its merge queue as the last read of the queue
// found it, front first, with QueueUnread naming the queue where no read of it is recorded ("" where
// one is), the queue cap (QueueCaps.Apply), and the route's check producer.
// Unread says why the GitHub facts cannot be trusted as a whole ("" when they can).
// GitHubReadinessCompleteAt is the start of the last readiness read that came to the end of its
// full read of the open pull requests, also where each confirming list saw the open pull requests
// move; each open pull request that read did not answer is unread. It is nil before one; only
// whether it is set counts, not its age. GiveWay is whether
// GitHubReadBound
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

//carry:part verdict.go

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
	// staleLandings is each landing the conflict worker could not judge because the layer's own
	// stack is not up to date (staleAnswers), which a run reads of itself (judgeRun).
	staleLandings map[landingChange]bool
	running       []runningHold
	replayed      int
	placed        map[int]Readiness
	// peer is, of each pull request, whether a run may ask about a conflict with it (mayBeAsked),
	// read by refreshRanks once the window's facts are set.
	peer          []bool
	takes         []botAnswer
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
	w := &window{s: s, prs: prs, readiness: make([]Readiness, len(prs)),
		trunk: make([]string, len(prs)), trunkKnown: make([]bool, len(prs)), chain: make([][]int, len(prs)), reach: make([]map[int]bool, len(prs)),
		unreadLayer: make([]Readiness, len(prs)), atHead: map[string][]int{}, flying: make([]bool, len(prs)), running: make([]runningHold, len(prs))}
	w.strictQueueUnread = make([]bool, len(prs))
	byHeadRef := layersByHeadRef(prs)
	w.bases = indexedBaseHeads(prs, byHeadRef, s.DefaultBranch, s.BaseSHA)
	for i, p := range prs {
		w.readFacts(i)
		w.trunk[i], w.trunkKnown[i] = trunkOf(p, s.DefaultBranch)
		w.chain[i], w.reach[i] = w.walk(i, byHeadRef)
		w.atHead[p.Head] = append(w.atHead[p.Head], i)
		w.flying[i] = s.Bot != nil && p.Head != "" && slices.Contains(s.Bot.InFlight, HeadRef{Number: p.Number, Head: p.Head})
	}
	w.refreshRanks()
	return w
}

func (w *window) readFacts(i int) {
	s, p := w.s, w.prs[i]
	base := w.bases[p.BaseRef]
	layer := WindowReadiness(p, base, s.Producer, s.Admission)
	w.readiness[i] = layer
	if s.Admission == RequireHeadCIOK && layer.Fact == UnreadQueue {
		w.readiness[i] = GitHubAdmission(p, base, s.Producer, s.Admission)
	}
	layer, unread := w.readLayer(&p, layer)
	w.unreadLayer[i] = unread
	w.strictQueueUnread[i] = layer.Fact == UnreadQueue &&
		(s.Admission == RequireHeadCIOK || awaitsAnswer(w.readiness[i]))
	w.running[i] = runningHoldOf(s, p, base)
}

func (w *window) readLayer(p *PullRequest, layer Readiness) (Readiness, Readiness) {
	s, base := w.s, w.bases[p.BaseRef]
	if p.Draft && StateUnread(*p) {
		p.Draft = false
		layer = WindowReadiness(*p, base, s.Producer, s.Admission)
		if queuedAndRead(p) {
			layer = GitHubAdmission(*p, base, s.Producer, s.Admission)
		}
	}
	layer = w.bestAnswersLayer(*p, layer)
	if layer.Unread != "" && (!p.Draft || p.Queued || queuePlaceUnread(p)) {
		return layer, layer
	}
	return layer, Readiness{}
}

func (w *window) bestAnswersLayer(p PullRequest, layer Readiness) Readiness {
	if !awaitsAnswer(layer) {
		return layer
	}
	s, base := w.s, w.bases[p.BaseRef]
	best := p.withBestAnswers(layer)
	if r := GitHubAdmission(best, base, s.Producer, s.Admission); r.Reason != "" && !runningHoldOf(s, best, base).ok {
		layer = r
		if QueuePlaceUnread(p) {
			layer = p.unreadAs(UnreadQueue, fmt.Sprintf("the queue of #%d", p.Number))
		}
	}
	return layer
}

//carry:part stack_ranks.go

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
	return runningHold{ok: true, checks: checks, ends: p.RequiredCheckStart.Add(s.RunningHolderLimit)}
}

//carry:part stack_ranks.go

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
	if o != nil && (o.Review == "REVIEW_REQUIRED" || o.Review == "CHANGES_REQUESTED") {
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
	return o != nil && (o.Review == "APPROVED" ||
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
	return (!w.prs[i].IssueBacklog || w.queued(i)) && w.readinessMayLend(i)
}

func (w *window) readinessMayLend(i int) bool {
	r := w.readiness[i]
	if p := &w.prs[i]; p.Draft && StateUnread(*p) {
		r = w.unreadLayer[i]
	}
	return r.Ready || w.running[i].ok || r.Unread != "" && (!awaitsAnswer(r) || w.unreadLayer[i].Unread != "")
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
	take, _ := w.botTake(i)
	return take.Take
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
	take, _ := w.botTake(i)
	return take.Running
}

func (w *window) botUnread(i int) string {
	if w.s.Bot == nil || !w.maySetRank(i) {
		return ""
	}
	take, _ := w.botTake(i)
	return take.Unread
}

// inFlight is whether pull request i is a member of a group that the merge bot tests or merges,
// and so holds at any rank: a draft holds nobody.
func (w *window) inFlight(i int) bool {
	return w.flying[i] && w.mayLandOnDefault(i) && !w.prs[i].Draft
}

// memberDraftUnread is whether pull request i is a member of such a group that was last read as a
// draft and whose state is not read now (StateUnread): whether it holds (inFlight) waits on that
// read, so a conflict with it leaves the pull request it may hold Not judged, as a queued draft's
// does (draftUnread).
func (w *window) memberDraftUnread(i int) bool {
	p := w.prs[i]
	return w.flying[i] && w.mayLandOnDefault(i) && p.Draft && StateUnread(p) && w.unreadLayer[i].Unread != ""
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
	own := maybe && (w.readiness[i].Unread != "" ||
		w.readiness[i].Ready && (!w.trunkKnown[i] || w.trunk[i] == w.s.DefaultBranch && w.stackUnread(i))) || w.botUnread(i) != "" || w.draftUnread(i)
	return own && !w.ruledOut(i)
}

func (w *window) draftUnread(i int) bool {
	return w.prs[i].Draft && w.queued(i) && w.unreadLayer[i].Unread != ""
}

func (w *window) queueUnread(i int) bool {
	p := &w.prs[i]
	return (!p.Draft || StateUnread(*p)) && w.mayLandOnDefault(i) && (queuePlaceUnread(p) || w.queued(i) && !w.trunkKnown[i])
}

func (w *window) mayHold(i int) bool {
	if w.ruledOut(i) {
		return false
	}
	if w.queueUnread(i) || w.inFlight(i) || w.memberDraftUnread(i) || w.runningHolder(i) {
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

func (w *window) botRulesOut(i int) bool {
	return w.ruledOut(i) && w.botLeavesOut(i)
}

func (w *window) mayLand(i int) bool {
	if !w.ruledOut(i) {
		return true
	}
	for u := range w.prs {
		if u != i && w.reach[u][i] && !w.ruledOut(u) {
			return true
		}
	}
	return false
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
	p.Queued, p.QueueHead, p.Draft = false, "", p.Draft && !StateUnread(p)
	p.Unread = slices.DeleteFunc(slices.Clone(p.Unread), func(fact string) bool { return fact == UnreadQueue })
	return p
}

func (w *window) queueAlone(i int) bool {
	return w.strictQueueUnread[i] || w.readiness[i].Fact == UnreadQueue || !w.mayLendRank(i) || w.refusedOutsideQueue(i) ||
		w.refusedOnceUnqueued(i)
}

func (w *window) botLeavesOut(i int) bool {
	if w.s.Bot == nil {
		return false
	}
	take, answered := w.botTake(i)
	return BotRefuses(w.prs[i]) != "" || answered && take.Declines()
}

func (w *window) botTake(i int) (BotTake, bool) {
	if w.takes == nil {
		return BotTake{}, false
	}
	return w.takes[i].BotTake, w.takes[i].answered
}

type botAnswer struct {
	BotTake
	answered bool
	cause    string
	lower    []lowerRead
}

type lowerRead struct {
	fact, cause string
}

func (w *window) readBotTake(i int) botAnswer {
	if w.botExcludes(i) {
		return botAnswer{answered: true}
	}
	lower, refused := w.lowerReads(i)
	if refused {
		return botAnswer{answered: true}
	}
	take, answered := w.s.Bot.Takes[w.prs[i].Number]
	switch {
	case len(lower) == 0:
	case take.Take || take.Running && w.running[i].ok:
		return botAnswer{BotTake: BotTake{Unread: lower[0].fact}, answered: true, cause: lower[0].cause, lower: lower}
	case take.Unread != "" || !answered:
		return botAnswer{BotTake: take, answered: answered, cause: w.answerCause(i, take.Unread), lower: lower}
	}
	return botAnswer{BotTake: take, answered: answered, cause: w.answerCause(i, take.Unread)}
}

func (w *window) lowerReads(i int) ([]lowerRead, bool) {
	if len(w.reach[i]) <= 1 {
		return nil, false
	}
	var lower []lowerRead
	for _, layer := range slices.Sorted(maps.Keys(w.reach[i])) {
		if layer == i {
			continue
		}
		unread, cause, wait := w.lowerTake(layer)
		if wait == lowerRefused {
			return nil, true
		}
		if unread != "" && !slices.ContainsFunc(lower, func(r lowerRead) bool { return r.fact == unread }) {
			lower = append(lower, lowerRead{unread, cause})
		}
	}
	return lower, false
}

func (w *window) alsoUnread(q int, fact string) []lowerRead {
	if w.takes == nil || fact == "" || w.flying[q] {
		return nil
	}
	if fact == queueFactName(w.prs[q].Number) {
		if w.refusedOutsideQueue(q) {
			return nil
		}
	} else if fact != w.botUnread(q) && fact != w.readiness[q].Unread && fact != w.unreadLayer[q].Unread {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(w.takes[q].lower), func(lower lowerRead) bool { return lower.fact == fact })
}

type lowerWait int

const (
	lowerNoWait lowerWait = iota
	lowerRefused
	lowerAnswer
	lowerQueue
	lowerFacts
)

func (w *window) lowerTake(k int) (string, string, lowerWait) {
	p := &w.prs[k]
	if w.queued(k) || w.flying[k] {
		return "", "", lowerNoWait
	}
	take, answered := w.s.Bot.Takes[p.Number]
	if w.botExcludes(k) || BotRefuses(*p) != "" || answered && take.Declines() {
		if w.queueUnread(k) {
			return queueFactName(p.Number), p.UnreadCauses[UnreadQueue], lowerQueue
		}
		return "", "", lowerRefused
	}
	layer := w.unreadLayer[k]
	if at, read := w.placed[k]; read {
		layer = at
	}
	switch {
	case answered && take.Unread != "":
		return take.Unread, w.answerCause(k, take.Unread), lowerAnswer
	case answered || w.running[k].ok || layer.Unread == "":
		return "", "", lowerNoWait
	}
	return layer.Unread, layer.Cause, lowerFacts
}

func (w *window) answerCause(i int, fact string) string {
	if p := &w.prs[i]; fact == queueFactName(p.Number) {
		return p.UnreadCauses[UnreadQueue]
	}
	return ""
}

func (w *window) botExcludes(i int) bool {
	p := &w.prs[i]
	return slices.Contains(w.s.Bot.Excluded, HeadRef{Number: p.Number, Head: p.Head})
}

func (w *window) holderUnread(q int) bool {
	return w.unread(q) || w.queueUnread(q) || w.memberDraftUnread(q)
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

//carry:part questions.go

//carry:part unread_facts.go

//carry:part questions.go

//carry:part judge.go

//carry:part unread_facts.go

//carry:part judge.go

//carry:part unread_facts.go

//carry:part judge.go
