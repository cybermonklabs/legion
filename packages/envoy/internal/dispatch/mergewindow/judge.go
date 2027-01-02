package mergewindow

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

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
		unread.add(fmt.Sprintf("the stack of #%d", p.Number), p.UnreadCauses[UnreadStack], p.Number)
		return judgement{kind: unreadKind, unread: unread, subjectUnread: true}
	}
	if !p.Rank.Known {
		unread.add(UnreadRankFact(p), "", p.Number)
	}
	unread.add(w.readiness[i].Unread, w.readiness[i].Cause, p.Number)
	if p.Draft && StateUnread(p) {
		fact := fmt.Sprintf("the GitHub facts of #%d at its current head and base", p.Number)
		if p.ReadOwedSince != nil {
			fact = p.owedReadFact()
		}
		unread.add(fact, p.UnreadCauses[UnreadState], p.Number)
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
			(w.inFlight(q.q) || w.memberDraftUnread(q.q) || q.byRank)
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
		above := slices.ContainsFunc(w.chain[i], func(layer int) bool { return w.reach[u][layer] })
		if !above || !slices.Contains(w.chain[i], u) && !w.mayLand(u) {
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
// nil where no member keeps one. ownRunOnly is whether each member shows its own verdict only for
// such an unread fact, being no top subject and held by no fact of its own subject or answer, so
// that once the head has a top subject its admissions read, in that member's place, the verdict of
// the top subjects (PullRequestVerdict.OwnRun); it is nil where no member does.
type headJudgement struct {
	head        string
	members     []int
	judged      []judgement
	shared      []judgement
	ownRun      []bool
	ownRunOnly  []bool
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
	var ownRunOnly []bool
	for k, i := range members {
		if own[k].runUnread && len(members) > 1 && !w.draft(i) && !own[k].subjectUnread && !own[k].unanswered && !slices.Contains(tops, k) {
			if ownRunOnly == nil {
				ownRunOnly = make([]bool, len(members))
			}
			ownRunOnly[k] = true
		}
	}
	return headJudgement{head: head, members: members, judged: judged, shared: shared, ownRun: ownRunKept, ownRunOnly: ownRunOnly, tops: tops, queued: queued, baseSettled: baseSettled}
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
		*p = PullRequestVerdict{Number: w.prs[i].Number, Kind: j.kind, Holders: j.holders, confirmed: j.confirmed, Unread: j.unread.names, Causes: j.unread.causes(), pulls: j.unread.pulls(), Asked: listedAsked(j.asked, j.unread), Wait: j.wait, LowerLayer: j.lowerLayer,
			OwnRun: h.ownRunOnly != nil && h.ownRunOnly[k]}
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

func listedAsked(asked map[string]int, unread facts) map[string]int {
	var kept map[string]int
	for fact, n := range asked {
		if slices.Contains(unread.names, fact) {
			kept = recordAsked(kept, n, fact)
		}
	}
	return kept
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
