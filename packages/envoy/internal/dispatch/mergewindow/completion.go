package mergewindow

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

const maxCompletionFacts = 4
const maxCompletionWorlds = 16

type replayKind uint8

const (
	replayReady replayKind = iota
	replayState
	replayQueue
	replayRank
	replayOffer
	replayCarry
	replayStack
	replayConflict
)

type replayKey struct {
	kind     replayKind
	name     string
	question ConflictKey
}

type replayFact struct {
	key     replayKey
	cause   string
	members []int
	times   []time.Time
}

// completionIndex describes which changes can meet or compete for a place. It does not
// decide any verdict: each assignment runs the ordinary window and cap instead.
type completionIndex struct {
	questions  [][]question
	lenders    [][]int
	viable     []bool
	firstSeats []bool
	underCap   bool
}

func (w *window) stackFact(i int) bool {
	// The unread-stack completion answers who can claim a cap place. Without a
	// cap, the existing unread-stack hold and publication rules still apply.
	return w.s.QueueCap > 0 && w.chain[i] != nil && (!w.trunkKnown[i] || slices.Contains(w.prs[i].Unread, UnreadStack))
}

func (w *window) completionIndex() completionIndex {
	x := completionIndex{
		questions: make([][]question, len(w.prs)), lenders: make([][]int, len(w.prs)),
		viable: make([]bool, len(w.prs)), firstSeats: make([]bool, len(w.prs)),
	}
	mayJudge := func(i int) bool { return w.subject(i) || w.unreadLayer[i].Unread != "" }
	var places int
	for i, p := range w.prs {
		if w.mayLandOnDefault(i) && !p.Draft && !w.queued(i) && mayJudge(i) && w.chain[i] != nil &&
			!slices.ContainsFunc(w.chain[i], func(j int) bool { return !mayJudge(j) }) {
			x.viable[i] = true
		}
		if w.subject(i) && !w.queued(i) && !w.recorded(p.Number) {
			x.firstSeats[i] = slices.ContainsFunc(w.atHead[p.Head], func(j int) bool {
				return w.subject(j) && (w.queued(j) || w.onItsWayIn(j) || w.keptAsRecorded(j))
			})
			if x.viable[i] || x.firstSeats[i] {
				places++
			}
		}
		if !w.queued(i) && (w.readyOnDefault(i) || w.mayLendUnreadRank(i) || w.stackFact(i) && mayJudge(i)) {
			run := w.stackRun(i)
			if w.stackFact(i) {
				run = w.chain[i] // A read may confirm this run on the default branch.
			}
			for _, lower := range run[:max(0, len(run)-1)] {
				x.lenders[lower] = append(x.lenders[lower], i)
			}
		}
	}
	x.underCap = w.s.QueueCap != 0 && places+len(w.s.Queue) > w.s.QueueCap
	unstable := func(i int) bool {
		return !w.prs[i].Rank.Known || w.unreadLayer[i].Unread != "" || QueuePlaceUnread(w.prs[i]) ||
			w.botUnread(i) != "" || w.priority[i] == rankCarryUnread || w.stackFact(i)
	}
	var mutable = make([]bool, len(w.prs))
	for i := range w.prs {
		mutable[i] = unstable(i) || slices.ContainsFunc(x.lenders[i], unstable)
	}
	for i := range w.prs {
		if !w.subject(i) || w.queued(i) || w.chain[i] == nil || !w.trunkKnown[i] && !w.stackFact(i) {
			continue
		}
		x.questions[i] = w.questions(i)
		seen := make(map[ConflictKey]bool, len(x.questions[i]))
		for _, q := range x.questions[i] {
			seen[q.key] = true
		}
		// An unread rank or readiness may change which holder is above a run. Ask at
		// both heads without assuming its rank; the replay still decides which count.
		moves := slices.ContainsFunc(w.chain[i], func(layer int) bool { return mutable[layer] })
		below := ""
		for _, layer := range w.chain[i] {
			for q, p := range w.prs {
				if !moves && !mutable[q] || q == i || p.Head == "" || p.Head == w.prs[i].Head || p.Head == w.prs[layer].Head ||
					!w.mayLandOnDefault(q) || w.sameStack(i, q) || w.joinsStack(i, q) ||
					w.inFlight(i) && !w.queueEntry(q) && !w.inFlight(q) {
					continue
				}
				if !w.holder(q) && !w.holderUnread(q) && !w.inFlight(q) && w.unreadLayer[q].Unread == "" && !w.stackFact(q) {
					continue
				}
				key := ConflictKey{Base: w.s.BaseSHA, Below: below, Head: w.prs[layer].Head, Protected: p.Head}
				if !seen[key] {
					seen[key] = true
					x.questions[i] = append(x.questions[i], question{x: layer, q: q, key: key})
				}
			}
			below = w.prs[layer].Head
		}
	}
	return x
}

func (w *window) completionQuestions() []conflicts.Question {
	if w.s.Unread != "" {
		return nil
	}
	x := w.completionIndex()
	seen := map[conflicts.Question]bool{}
	var questions []conflicts.Question
	for _, run := range x.questions {
		for _, q := range run {
			if q.noHead {
				continue
			}
			key := conflicts.Question{Below: q.key.Below, Head: q.key.Head, Protected: q.key.Protected}
			if !seen[key] {
				seen[key] = true
				questions = append(questions, key)
			}
		}
	}
	return questions
}

// capContends excludes a head only when a read-ready standalone subject is
// strictly ahead of every rank the contender could take. A move or a shared
// queued head can take seats before this order.
func (w *window) capContends(x completionIndex, members []int, contender int) bool {
	if len(members) != 1 || x.firstSeats[contender] {
		return true
	}
	i := members[0]
	if len(w.chain[i]) != 1 || !w.rankReady(i) || !w.prs[i].Rank.Known || w.strictQueueUnread[i] {
		return true
	}
	for _, sibling := range w.atHead[w.prs[contender].Head] {
		aboveOrTied := func(j int) bool {
			return !w.prs[j].Rank.Known || CompareRank(w.prs[j].Rank, w.prs[i].Rank) != Below
		}
		if aboveOrTied(sibling) || slices.ContainsFunc(x.lenders[sibling], aboveOrTied) {
			return true
		}
	}
	return false
}

// relevantFacts are the facts of the shared head's runs, contenders for the same scarce
// places and their layers, and the possible holders of those runs with a conflict not
// ruled out. Include upper lenders only through a run or holder they could give a rank.
func (w *window) relevantFacts(x completionIndex, members []int, a Answers) ([]replayFact, []bool) {
	var facts []replayFact
	ids := map[replayKey]int{}
	add := func(key replayKey, cause string, member int) {
		if k, ok := ids[key]; ok {
			if member >= 0 && !slices.Contains(facts[k].members, member) {
				facts[k].members = append(facts[k].members, member)
			}
			return
		}
		ids[key] = len(facts)
		f := replayFact{key: key, cause: cause}
		if member >= 0 {
			f.members = []int{member}
		}
		facts = append(facts, f)
	}
	addQueue := func(i int) {
		p := &w.prs[i]
		// A read entry at an old head does not establish a queue place for this head.
		if w.trunkKnown[i] && QueuePlaceUnread(*p) && (p.QueueHead == "" || p.QueueHead == p.Head) {
			add(replayKey{kind: replayQueue, name: fmt.Sprintf("the queue of #%d", p.Number)}, p.UnreadCauses[UnreadQueue], i)
		}
	}
	seen := make([]bool, len(w.prs))
	addPR := func(i int) {
		if seen[i] {
			return
		}
		seen[i] = true
		p := &w.prs[i]
		if w.strictQueueUnread[i] {
			addQueue(i)
		}
		if r := w.unreadLayer[i]; r.Unread != "" && r.Fact != UnreadQueue {
			kind := replayReady
			if r.Fact == UnreadState && w.s.QueueCap > 0 && !p.Draft {
				// A read draft state can remove an open request from the cap.
				kind = replayState
			}
			add(replayKey{kind: kind, name: r.Unread}, r.Cause, i)
		}
		if !p.Rank.Known {
			name := p.Rank.Unread
			if name == "" {
				name = fmt.Sprintf("the delivery rank of #%d", p.Number)
			}
			add(replayKey{kind: replayRank, name: name}, "", i)
		}
		if w.stackFact(i) {
			add(replayKey{kind: replayStack, name: fmt.Sprintf("the stack of #%d", p.Number)}, p.UnreadCauses[UnreadStack], i)
		}
		offer := w.botUnread(i)
		if offer == "" && w.s.Bot != nil && w.unreadLayer[i].Unread != "" && w.mayLendUnreadRank(i) {
			if _, read := w.s.Bot.Takes[p.Number]; !read {
				offer = fmt.Sprintf("whether the merge bot takes #%d", p.Number)
			}
		}
		if offer != "" {
			add(replayKey{kind: replayOffer, name: offer}, "", i)
		}
		if w.priority[i] == rankCarryUnread {
			add(replayKey{kind: replayCarry, name: w.carryFact(i)}, "", i)
		}
	}
	addWithLenders := func(i int) {
		addPR(i)
		for _, lender := range x.lenders[i] {
			addPR(lender)
			if w.s.QueueCap == 0 || w.strictQueueUnread[lender] {
				addQueue(lender)
			}
		}
	}
	addRun := func(i int) {
		addPR(i)
		addRunRanks := func() {
			for _, layer := range w.chain[i] {
				addWithLenders(layer)
				if layer != i && (w.s.QueueCap == 0 || w.strictQueueUnread[layer]) {
					addQueue(layer)
				}
			}
		}
		if w.s.QueueCap == 0 || x.viable[i] {
			addRunRanks()
		}
		for _, q := range x.questions[i] {
			answer := a[q.key]
			if q.noHead || w.prs[q.q].Draft || staleStack(answer) {
				continue
			}
			if !w.mayLandOnDefault(q.q) {
				// A read off-default trunk rules out a rank hold, but it does not
				// settle an unread queue place. Keep the ordinary unread verdict.
				continue
			}
			addQueue(q.q)
			if !answered(answer) {
				name := fmt.Sprintf("the conflict of #%d with #%d", w.prs[q.x].Number, w.prs[q.q].Number)
				add(replayKey{kind: replayConflict, name: name, question: q.key}, "", -1)
			}
			addRunRanks()
			addWithLenders(q.q)
		}
	}
	for _, i := range members {
		addRun(i)
	}
	if x.underCap && slices.ContainsFunc(members, func(i int) bool { return x.viable[i] }) {
		for i, viable := range x.viable {
			if viable && !slices.Contains(members, i) && w.capContends(x, members, i) {
				addRun(i)
			}
		}
	}
	for k := range facts {
		f := &facts[k]
		if (f.key.kind != replayReady && f.key.kind != replayState) || !x.underCap {
			continue
		}
		for _, i := range f.members {
			for q, viable := range x.viable {
				if viable && q != i && CompareRank(w.prs[i].Rank, w.prs[q].Rank) == Equal {
					at := w.readiness[q].Since
					if !at.IsZero() {
						f.times = append(f.times, at.Add(-time.Nanosecond), at, at.Add(time.Nanosecond))
					} else {
						// A recorded readiness time sorts before a missing time.
						for _, approval := range w.prs[i].Approvals {
							if !approval.At.IsZero() {
								f.times = append(f.times, approval.At)
								break
							}
						}
					}
				}
			}
		}
		slices.SortFunc(f.times, time.Time.Compare)
		f.times = slices.CompactFunc(f.times, time.Time.Equal)
	}
	for i := range facts {
		slices.Sort(facts[i].members)
	}
	slices.SortFunc(facts, func(a, b replayFact) int {
		x, y := a.key, b.key
		return cmp.Or(cmp.Compare(x.kind, y.kind), cmp.Compare(x.name, y.name),
			cmp.Compare(x.question.Below, y.question.Below), cmp.Compare(x.question.Head, y.question.Head),
			cmp.Compare(x.question.Protected, y.question.Protected))
	})
	return facts, seen
}

func (w *window) world(facts []replayFact, values []int, ranks []DeliveryRank, rankValues []DeliveryRank, stacks []StackPlace, a Answers) (*window, Answers) {
	v := *w
	v.prs = slices.Clone(w.prs)
	v.readiness = slices.Clone(w.readiness)
	v.priority = slices.Clone(w.priority)
	if len(ranks) > 0 {
		for i := range v.prs {
			v.prs[i].Rank = ranks[i]
		}
	}
	var copiedQueue, copiedOffers, copiedAnswers bool
	var byHeadRef map[string]int
	for k, fact := range facts {
		if fact.key.kind != replayQueue {
			continue
		}
		for _, i := range fact.members {
			p := &v.prs[i]
			p.Queued = values[k] != 0
			p.QueueHead = ""
			p.Unread = slices.DeleteFunc(slices.Clone(p.Unread), func(s string) bool { return s == UnreadQueue })
			if p.Queued {
				v.readiness[i] = Readiness{Ready: true, Basis: "queued"}
				v.priority[i] = rankEligible
				if !v.recorded(p.Number) {
					if !copiedQueue {
						v.s.Queue, copiedQueue = slices.Clone(v.s.Queue), true
					}
					v.s.Queue = append(v.s.Queue, QueueEntry{Number: p.Number, Head: p.Head})
				}
			} else if w.readiness[i].Fact == UnreadQueue {
				v.readiness[i] = Readiness{}
			}
		}
	}
	for k, fact := range facts {
		value := values[k]
		if fact.key.kind == replayConflict {
			if !copiedAnswers {
				a = maps.Clone(a)
				if a == nil {
					a = Answers{}
				}
				copiedAnswers = true
			}
			key := fact.key.question
			a[key] = conflicts.Answer{Verdict: [3]conflicts.Verdict{conflicts.VerdictClean, conflicts.VerdictConflict, conflicts.VerdictChangeConflictsBase}[value]}
			continue
		}
		for _, i := range fact.members {
			switch fact.key.kind {
			case replayReady, replayState:
				if v.queued(i) {
					continue
				}
				if QueuePlaceUnread(w.prs[i]) && !QueuePlaceUnread(v.prs[i]) {
					checks := w.s.RequiredChecks
					if w.s.BotHeadChecks {
						checks = RequiredHeadChecks(checks)
					}
					approval := w.s.ApprovalCheck
					if !w.checkMode {
						approval = ApprovalCheck{}
					}
					if settledNotReady(v.prs[i], w.unreadLayer[i], checks, w.s.Rules.CheckApps, approval, w.s.BotHeadChecks) ||
						approvalRefused(v.prs[i], approval, w.checkMode) {
						v.priority[i] = rankExcluded
						continue // A queue read of "not queued" restores the read refusal.
					}
				}
				r := value
				if fact.key.kind == replayState {
					if value == 0 {
						v.prs[i].Draft = true
						v.readiness[i] = Readiness{}
						continue
					}
					r--
				}
				v.readiness[i] = Readiness{Ready: r != 0}
				if r > 1 {
					v.readiness[i].Since = fact.times[r-2]
				}
			case replayRank:
				v.prs[i].Rank = rankValues[value]
			case replayOffer:
				if !copiedOffers {
					bot := *v.s.Bot
					bot.Takes = maps.Clone(bot.Takes)
					if bot.Takes == nil {
						bot.Takes = map[int]BotTake{}
					}
					v.s.Bot, copiedOffers = &bot, true
				}
				v.s.Bot.Takes[v.prs[i].Number] = BotTake{Take: value != 0}
			case replayStack:
				if byHeadRef == nil {
					byHeadRef = layersByHeadRef(v.prs)
					v.trunk, v.trunkKnown = slices.Clone(w.trunk), slices.Clone(w.trunkKnown)
					v.chain, v.reach = slices.Clone(w.chain), slices.Clone(w.reach)
				}
				p := &v.prs[i]
				p.StackKnown, p.Stack = true, nil
				if value != 0 {
					p.Stack = &stacks[value-1]
				}
				p.Unread = slices.DeleteFunc(slices.Clone(p.Unread), func(s string) bool { return s == UnreadStack })
				v.trunk[i], v.trunkKnown[i] = trunkOf(*p, v.s.DefaultBranch)
				v.chain[i], v.reach[i] = v.walk(i, byHeadRef)
			case replayCarry:
				v.priority[i] = rankExcluded
				if value != 0 {
					v.priority[i] = rankEligible
				}
			}
		}
	}
	v.refreshRanks()
	return &v, a
}

// Replay need only distinguish no stack, the relevant read stack identities on
// the default trunk, and the equality patterns of as-yet unseen identities.
// A non-default stack, like no stack on a non-default base, cannot enter.
func (w *window) stackCompletions(relevant []bool, count int) []StackPlace {
	var stacks []StackPlace
	for i, needed := range relevant {
		if needed {
			if stack, read := w.nativeStack(i); read && stack.Trunk == w.s.DefaultBranch && !slices.Contains(stacks, stack) {
				stacks = append(stacks, stack)
			}
		}
	}
	for i := range count {
		// Negative identities are distinct from the real ones and never published.
		stacks = append(stacks, StackPlace{Number: -i - 1, Trunk: w.s.DefaultBranch})
	}
	return stacks
}

func (w *window) eachCompletion(facts []replayFact, relevant []bool, a Answers, visit func(*window, Answers, [maxCompletionFacts]int)) bool {
	if len(facts) > maxCompletionFacts {
		return false
	}
	var width [maxCompletionFacts]int
	product := 1
	rankCount, stackCount := 0, 0
	for _, fact := range facts {
		if fact.key.kind == replayStack {
			stackCount++
		}
	}
	var stacks []StackPlace
	if stackCount != 0 {
		stacks = w.stackCompletions(relevant, stackCount)
	}
	for i, f := range facts {
		switch f.key.kind {
		case replayRank:
			rankCount++
			continue
		case replayReady:
			width[i] = 2 + len(f.times)
		case replayState:
			width[i] = 3 + len(f.times)
		case replayConflict:
			width[i] = 3
		case replayStack:
			width[i] = 1 + len(stacks)
		default:
			width[i] = 2
		}
		if width[i] > maxCompletionWorlds/product {
			return false
		}
		product *= width[i]
	}
	var ranks, rankValues []DeliveryRank
	if rankCount > 0 {
		var ok bool
		ranks, rankValues, ok = completionRankDomains(w.prs, relevant, rankCount, maxCompletionWorlds/product)
		if !ok {
			return false
		}
		for i, f := range facts {
			if f.key.kind == replayRank {
				width[i] = len(rankValues)
				product *= width[i]
			}
		}
	}
	for n := range product {
		var values [maxCompletionFacts]int
		for i := range facts {
			values[i], n = n%width[i], n/width[i]
		}
		v, answers := w.world(facts, values[:len(facts)], ranks, rankValues, stacks, a)
		visit(v, answers, values)
	}
	return true
}

func completionClass(kind VerdictKind) VerdictKind {
	switch kind {
	case Queued:
		return Free
	case WaitsForLayer:
		return WaitsForCap
	default:
		return kind
	}
}

type replayWorld struct {
	choices    [maxCompletionFacts]int
	heads      []headJudgement
	admissions []Admission
}

type replaySet struct {
	inputs   []replayFact
	relevant []bool
	worlds   []replayWorld
}

// reusableHeads retains the raw verdict, before the cap. A run can change if
// a member, its layers, a possible holder, or one of their lenders changes.
func (w *window) reusableHeads(x completionIndex, raw map[string]headJudgement, inputs []replayFact) func(string, []int) (headJudgement, bool) {
	changed := make([]bool, len(w.prs))
	var answers []ConflictKey
	for _, f := range inputs {
		if f.key.kind == replayConflict {
			answers = append(answers, f.key.question)
			continue
		}
		for _, i := range f.members {
			changed[i] = true
		}
	}
	touched := func(i int) bool {
		return changed[i] || slices.ContainsFunc(x.lenders[i], func(l int) bool { return changed[l] })
	}
	affected := func(i int) bool {
		if touched(i) || slices.ContainsFunc(w.chain[i], touched) ||
			slices.ContainsFunc(x.questions[i], func(q question) bool {
				return touched(q.q) || slices.Contains(answers, q.key)
			}) {
			return true
		}
		below := ""
		for _, layer := range w.chain[i] {
			head := w.prs[layer].Head
			// A changed base-conflict answer applies even to a run that did not ask it.
			if slices.ContainsFunc(answers, func(q ConflictKey) bool { return q.Below == below && q.Head == head }) {
				return true
			}
			below = head
		}
		return false
	}
	reuse := make(map[string]headJudgement, len(raw))
	for head, h := range raw {
		if !slices.ContainsFunc(h.members, affected) {
			reuse[head] = h
		}
	}
	return func(head string, members []int) (headJudgement, bool) {
		j, ok := reuse[head]
		if ok && slices.Equal(j.members, members) {
			j.judged = slices.Clone(j.judged) // admit writes cap decisions.
			return j, true
		}
		return headJudgement{}, false
	}
}

func (w *window) replayWorlds(cache map[[maxCompletionFacts]replayKey][]replaySet, inputs []replayFact, relevant []bool,
	a Answers, base map[landingChange]bool, x completionIndex, raw map[string]headJudgement, head string) []replayWorld {
	if len(inputs) > maxCompletionFacts {
		return nil
	}
	var key [maxCompletionFacts]replayKey
	for k, f := range inputs {
		key[k] = f.key
	}
	local := w.s.QueueCap == 0
	if !local {
		hasDomain := slices.ContainsFunc(inputs, func(f replayFact) bool {
			return f.key.kind == replayRank || f.key.kind == replayStack
		})
		for _, entry := range cache[key] {
			if (!hasDomain || slices.Equal(relevant, entry.relevant)) && slices.EqualFunc(inputs, entry.inputs, func(a, b replayFact) bool {
				return slices.Equal(a.members, b.members) && slices.EqualFunc(a.times, b.times, time.Time.Equal)
			}) {
				return entry.worlds
			}
		}
	}
	var reuse func(string, []int) (headJudgement, bool)
	if !local {
		reuse = w.reusableHeads(x, raw, inputs)
	}
	var worlds []replayWorld
	w.eachCompletion(inputs, relevant, a, func(v *window, answers Answers, values [maxCompletionFacts]int) {
		conflicts := base
		copied := false
		for k, f := range inputs {
			if f.key.kind == replayConflict && values[k] == 2 {
				if !copied {
					conflicts = maps.Clone(base)
					if conflicts == nil {
						conflicts = make(map[landingChange]bool)
					}
					copied = true
				}
				conflicts[landingChange{f.key.question.Below, f.key.question.Head}] = true
			}
		}
		var heads []headJudgement
		if local {
			var members []int
			for _, i := range v.atHead[head] {
				if v.subject(i) {
					members = append(members, i)
				}
			}
			if len(members) > 0 {
				heads = append(heads, v.judgeHead(head, members, answers, conflicts))
			}
		} else {
			heads = v.judgeHeads(answers, conflicts, reuse)
		}
		admissions := v.admit(heads)
		worlds = append(worlds, replayWorld{values, heads, admissions})
	})
	if !local {
		cache[key] = append(cache[key], replaySet{inputs, relevant, worlds})
	}
	return worlds
}

func differingReplayFacts(inputs []replayFact, worlds []replayWorld, kinds []VerdictKind) facts {
	var unread facts
	if len(worlds) != 0 {
		for k, f := range inputs {
			decides := false
			for m, world := range worlds {
				left := world.choices
				left[k] = 0
				for n, other := range worlds[:m] {
					right := other.choices
					right[k] = 0
					if kinds[m] != kinds[n] && left == right {
						decides = true
						break
					}
				}
			}
			if decides {
				unread.add(f.key.name, f.cause)
			}
		}
	}
	if len(unread.names) == 0 {
		for _, f := range inputs {
			unread.add(f.key.name, f.cause)
		}
	}
	slices.SortFunc(unread.names, compareFacts)
	return unread
}

// evaluateCompletions is the single replay for unread readiness, rank, and conflict facts.
// Every assignment uses the same read judgement and cap allocation as a fully read pass.
func (w *window) evaluateCompletions(a Answers) Evaluation {
	base := w.baseConflicts(a)
	judged := w.judgeHeads(a, base, nil)
	var raw map[string]headJudgement
	if w.s.QueueCap != 0 {
		raw = make(map[string]headJudgement, len(judged))
		for _, h := range judged {
			h.judged = slices.Clone(h.judged)
			raw[h.head] = h
		}
	}
	admissions := w.admit(judged)
	if w.s.GiveWay || w.s.Unread != "" || w.s.QueueCap > 0 && w.s.QueueUnread != "" {
		return w.renderPass(judged, admissions)
	}
	x := w.completionIndex()
	for i, qs := range x.questions {
		x.questions[i] = slices.DeleteFunc(qs, func(q question) bool {
			return a[q.key].Verdict == conflicts.VerdictClean
		})
	}
	cache := make(map[[maxCompletionFacts]replayKey][]replaySet)
	byNumber := make(map[int]Admission, len(admissions))
	for _, c := range admissions {
		byNumber[c.Number] = c
	}
	for k := range judged {
		h := &judged[k]
		if h.queued >= 0 || h.kept {
			continue
		}
		inputs, relevant := w.relevantFacts(x, h.members, a)
		if len(inputs) == 0 {
			continue
		}
		worlds := w.replayWorlds(cache, inputs, relevant, a, base, x, raw, h.head)
		for m, i := range h.members {
			if h.judged[m].unanswered || w.readiness[i].Fact == UnreadChecks && h.judged[m].kind == NotJudged {
				continue
			}
			// Filling in the subject's own rank or approval can change a hold,
			// but cannot by itself authorize a new passing check.
			var subjectFacts facts
			if !w.strictQueueUnread[i] {
				w.addUnreadRanks(&subjectFacts, []int{i})
				subjectFacts.add(w.readiness[i].Unread, w.readiness[i].Cause)
			}
			if w.stackFact(i) && (!w.trunkKnown[i] || w.stackUnread(i)) {
				p := &w.prs[i]
				subjectFacts.add(fmt.Sprintf("the stack of #%d", p.Number), p.UnreadCauses[UnreadStack])
			}
			n := w.prs[i].Number
			var classes [maxCompletionWorlds]VerdictKind
			var first judgement
			agree := len(worlds) > 0
			for k, world := range worlds {
				pos := slices.IndexFunc(world.heads, func(j headJudgement) bool { return j.head == h.head })
				classes[k] = -1 // no subject in this reading
				if pos >= 0 {
					wh := world.heads[pos]
					if j := slices.Index(wh.members, i); j >= 0 {
						verdict := wh.judged[j]
						if len(subjectFacts.names) > 0 && (verdict.kind == Free || verdict.kind == ConflictsWithBase) {
							verdict = judgement{kind: NotJudged, unread: subjectFacts, subjectUnread: true}
						}
						classes[k] = completionClass(verdict.kind)
						if k == 0 {
							first = verdict
							if first.kind == Queued {
								first.kind = Free // Only a read queue entry keeps this title.
							}
						}
					}
				}
				agree = agree && classes[k] >= 0 && classes[k] == classes[0]
			}
			if !agree {
				unread := differingReplayFacts(inputs, worlds, classes[:len(worlds)])
				original := h.judged[m]
				h.judged[m] = judgement{kind: NotJudged, unread: unread}
				h.kept = false
				if c, exists := byNumber[n]; exists && original.kind != NotJudged {
					byNumber[n] = w.admission(i, h.head, NotJudged, c.Reason)
				}
				continue
			}
			if original, exists := byNumber[n]; h.judged[m].kind == first.kind && first.kind != NotJudged &&
				(!exists || original.Kind == first.kind) {
				continue // Keep read holder, wait and admission details.
			}
			h.judged[m] = first
			if _, exists := byNumber[n]; first.kind == NotJudged && !exists {
				// A hypothetical admission does not make an unread subject a
				// candidate for the merge bot.
				continue
			}
			for _, c := range worlds[0].admissions {
				if c.Number == n {
					byNumber[n] = w.admission(i, h.head, first.kind, c.Reason)
					break
				}
			}
		}
		for _, i := range h.members {
			if !w.onItsWayIn(i) {
				continue
			}
			n := w.prs[i].Number
			if c, ok := byNumber[n]; ok {
				c.Kind = headKind(*h)
				byNumber[n] = c
			}
		}
	}
	var combined []Admission
	for _, c := range admissions {
		if chosen, exists := byNumber[c.Number]; exists {
			combined = append(combined, chosen)
			delete(byNumber, c.Number)
		}
	}
	for _, i := range w.prs {
		if c, exists := byNumber[i.Number]; exists {
			combined = append(combined, c)
		}
	}
	return w.renderPass(judged, combined)
}
