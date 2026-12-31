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

// maxCompletionWorlds is the most outcomes one replay tries while the pass's replays have judged
// fewer than replayBudget pull requests in all, each outcome judging every pull request of the
// window (window.replayed); from then on a replay tries at most baseCompletionWorlds, so a large
// window costs about what it did when every replay tried 16.
const (
	maxCompletionWorlds  = 64
	baseCompletionWorlds = 16
	replayBudget         = 1 << 18
)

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
	pull    int
	members []int
	times   []time.Time
}

type completionIndex struct {
	questions  [][]question
	lenders    [][]int
	viable     []bool
	firstSeats []bool
	underCap   bool
	unplaced   []int
}

func (w *window) stackFact(i int) bool {
	return w.s.QueueCap > 0 && w.chain[i] != nil && (!w.trunkKnown[i] || slices.Contains(w.prs[i].Unread, UnreadStack))
}

// queueFact is whether the replay can try the queue place of pull request i: it is unread at i's
// head, and i's trunk is read or its stack is a fact the replay tries.
func (w *window) queueFact(i int) bool {
	p := &w.prs[i]
	return (w.trunkKnown[i] || w.stackFact(i)) && QueuePlaceUnread(*p) && (p.QueueHead == "" || p.QueueHead == p.Head)
}

// mayTakeOnceStacked is whether the merge bot may take layer i once its stack is read, where its
// answer can change an outcome (takeMayMatter): the replay tries its stack (stackFact); and i is
// not a known draft, in flight, queued or excluded by a fact it read. The bot is asked only about
// a layer whose trunk is known (maySetRank), so the replay tries its answer too.
func (w *window) mayTakeOnceStacked(i int) bool {
	p := &w.prs[i]
	if !w.stackFact(i) || p.Draft && !p.stateUnread() || w.flying[i] || w.queued(i) || w.priority[i] == rankExcluded {
		return false
	}
	return w.takeMayMatter(i)
}

// takeMayMatter is whether the merge bot's answer for i can change an outcome: i is ready, may
// become ready by a fact other than its queue place, or holds lower work while a required check
// runs. Where only its queue place can make it ready, only the queue can land it, and the bot's
// answer changes nothing: so too where its queue place is unread and a fact it read refuses it
// outside the queue (refusedOnceUnqueued), whatever its other unread facts read, since an outcome
// that leaves it out of the queue excludes it (world).
func (w *window) takeMayMatter(i int) bool {
	r := w.unreadLayer[i]
	return w.readiness[i].Ready || r.Unread != "" && r.Fact != UnreadQueue && !w.refusedOnceUnqueued(i) || w.running[i].ok
}

// refusedOnceUnqueued is whether i's queue place is unread and a fact i read refuses it in an
// outcome that reads it outside the queue: a required check that did not pass while only facts of
// its approval are unread (settledNotReady), or its approval itself (approvalRefused). The replay
// excludes i in such an outcome (world), so only the queue can land it.
func (w *window) refusedOnceUnqueued(i int) bool {
	if !QueuePlaceUnread(w.prs[i]) {
		return false
	}
	p := outsideQueue(w.prs[i])
	checks, approval := w.headChecks()
	return settledNotReady(p, w.unreadLayer[i], checks, w.s.Rules.CheckApps, approval, w.s.BotHeadChecks) || approvalRefused(p, approval, w.checkMode)
}

// tiesAtBest is whether no rank that q may hold at in any outcome of the replay can be above
// another: each rank it holds at as read now (sources.judged: its own, and that of each layer
// that lends it one, a queued layer among them) and that of each layer that may lend it one
// (lenders: a queued layer whose stack is unread among them) are known, with no Dispatch issue.
// Such a pull request holds nothing by its rank, so only the queue or a flight lands it ahead of
// another.
func (w *window) tiesAtBest(x completionIndex, q int) bool {
	issue := func(s int) bool { return !w.prs[s].Rank.Known || w.prs[s].Rank.HasIssue }
	return !slices.ContainsFunc(w.sources[q].judged, issue) && !slices.ContainsFunc(x.lenders[q], issue)
}

func (w *window) unstable(i int) bool {
	return !w.prs[i].Rank.Known || w.unreadLayer[i].Unread != "" || QueuePlaceUnread(w.prs[i]) ||
		w.botUnread(i) != "" || w.priority[i] == rankCarryUnread || w.stackFact(i)
}

func (w *window) unplacedQueue(i int) bool {
	p := &w.prs[i]
	return w.s.QueueCap > 0 && !p.Draft && QueuePlaceUnread(*p) && (p.QueueHead == "" || p.QueueHead == p.Head) &&
		w.trunkKnown[i] && w.mayLandOnDefault(i) && !w.subject(i) && !w.recorded(p.Number)
}

func (w *window) movesWithPlace(i, q int) bool {
	head := w.prs[q].Head
	return w.sameStack(i, q) || slices.Contains(w.chain[q], i) || head != "" && head == w.prs[i].Head ||
		slices.ContainsFunc(w.chain[i], func(layer int) bool { return layer == q || head != "" && w.prs[layer].Head == head })
}

func queueFactName(number int) string {
	return fmt.Sprintf("the queue of #%d", number)
}

func (w *window) completionIndex() completionIndex {
	x := completionIndex{
		questions: make([][]question, len(w.prs)), lenders: make([][]int, len(w.prs)),
		viable: make([]bool, len(w.prs)), firstSeats: make([]bool, len(w.prs)),
	}
	mayJudge := func(i int) bool { return w.subject(i) || w.unreadLayer[i].Unread != "" }
	var places int
	for i, p := range w.prs {
		// A draft whose state at its head is unread may be ready, and so take a place.
		if w.mayLandOnDefault(i) && (!p.Draft || p.stateUnread()) && !w.queued(i) && mayJudge(i) && w.chain[i] != nil &&
			!slices.ContainsFunc(w.chain[i], func(j int) bool { return !mayJudge(j) }) {
			x.viable[i] = true
		}
		counted := false
		if (w.subject(i) || p.Draft && x.viable[i]) && !w.queued(i) && !w.recorded(p.Number) {
			// A pull request at a head that the queue holds takes a place first (queuecap.go). A draft
			// whose state is unread may be ready there, and a pull request whose queue place is unread
			// may be in the queue whatever else it reads, so either may make a first seat.
			x.firstSeats[i] = slices.ContainsFunc(w.atHead[p.Head], func(j int) bool {
				return w.onItsWayIn(j) || w.subject(j) && (w.queued(j) || w.keptAsRecorded(j))
			})
			if x.viable[i] || x.firstSeats[i] {
				places++
				counted = true
			}
		}
		// A pull request whose queue place is unread may be in the queue, where it takes a place.
		if !counted && w.queueFact(i) && !w.unplacedQueue(i) {
			places++
		}
		if w.unplacedQueue(i) {
			x.unplaced = append(x.unplaced, i)
		}
		// A layer that the queue holds lends its rank as read now (sources, lend), but one whose
		// stack is unread lends none there, so it counts here too: it may lend once that stack is read.
		if !w.queued(i) && (w.readyOnDefault(i) || w.mayLendUnreadRank(i)) || w.stackFact(i) && mayJudge(i) {
			run := w.stackRun(i)
			if w.stackFact(i) {
				run = w.chain[i]
			}
			for _, lower := range run[:max(0, len(run)-1)] {
				x.lenders[lower] = append(x.lenders[lower], i)
			}
		}
	}
	x.underCap = w.s.QueueCap != 0 && places+len(w.s.Queue)+len(x.unplaced) > w.s.QueueCap
	var mutable = make([]bool, len(w.prs))
	stacksMove, stackedOn := false, make([][]int, len(w.prs))
	for i := range w.prs {
		mutable[i] = w.unstable(i) || slices.ContainsFunc(x.lenders[i], w.unstable)
		stacksMove = stacksMove || w.stackFact(i)
		for _, layer := range w.chain[i] {
			if layer != i {
				stackedOn[layer] = append(stackedOn[layer], i)
			}
		}
	}
	// A draft whose state is unread that may take a cap place (viable) is judged in an outcome
	// where its state reads ready, and its verdict decides whether it takes that place, so the
	// window asks its conflict questions too (askOrder).
	for i := range w.prs {
		capDraft := x.underCap && w.prs[i].Draft && x.viable[i]
		if !w.subject(i) && !capDraft || w.queued(i) || w.chain[i] == nil || !w.trunkKnown[i] && !w.stackFact(i) {
			continue
		}
		x.questions[i] = w.questions(i)
		seen := make(map[peerQuestion]bool, len(x.questions[i]))
		for _, q := range x.questions[i] {
			seen[peerQuestion{q.key, q.q}] = true
		}
		moves := slices.ContainsFunc(w.chain[i], func(layer int) bool { return mutable[layer] })
		below := ""
		for _, layer := range w.chain[i] {
			for q, p := range w.prs {
				if !moves && !mutable[q] || q == i || p.Head == "" || p.Head == w.prs[i].Head || p.Head == w.prs[layer].Head ||
					!w.mayLandOnDefault(q) || w.sameStack(i, q) || w.joinsStack(i, q) ||
					w.inFlight(i) && !w.queueEntry(q) && !w.inFlight(q) ||
					!w.queueEntry(q) && !w.inFlight(q) && w.tiesAtBest(x, q) {
					continue
				}
				if !w.holder(q) && !w.runningHolder(q) && !w.holderUnread(q) && !w.inFlight(q) && w.unreadLayer[q].Unread == "" && !w.stackFact(q) {
					continue
				}
				if !stacksMove && !w.queueEntry(q) && !w.inFlight(q) && !w.couldRankAbove(i, q, stackedOn[q]) {
					continue
				}
				key := ConflictKey{Base: w.s.BaseSHA, Below: below, Head: w.prs[layer].Head, Protected: p.Head}
				if peer := (peerQuestion{key, q}); !seen[peer] {
					seen[peer] = true
					x.questions[i] = append(x.questions[i], question{x: layer, q: q, key: key})
				}
			}
			below = w.prs[layer].Head
		}
	}
	return x
}

type peerQuestion struct {
	key ConflictKey
	q   int
}

// couldRankAbove is whether q could rank above i's run once the facts that are unread now are
// read. The run is always judged at the rank of one of its own layers, whatever ranks upper layers
// lend it beside that one (layerRanks), and q ranks by itself or by a pull request stacked on it.
// Where none of those counts against any layer of the run, no reading lets q hold i by rank. Only a
// stack fact changes which pull requests stand on which.
func (w *window) couldRankAbove(i, q int, stackedOnQ []int) bool {
	countsAgainstALayer := func(source int) bool {
		return slices.ContainsFunc(w.chain[i], func(layer int) bool { return counts(w.prs[source].Rank, w.prs[layer].Rank) })
	}
	return countsAgainstALayer(q) || slices.ContainsFunc(stackedOnQ, countsAgainstALayer)
}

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

// relevantFacts is the unread facts the replay of the head whose subjects are members tries, and
// each pull request whose facts it reads. Where places, the queue cap's places may decide the head,
// so it tries the facts of each pull request that may take a place above it too (capContends).
func (w *window) relevantFacts(x completionIndex, members []int, a Answers, trackQueueWait, places bool) ([]replayFact, []bool) {
	var facts []replayFact
	ids := map[replayKey]int{}
	add := func(key replayKey, cause string, member int) {
		if k, ok := ids[key]; ok {
			if !slices.Contains(facts[k].members, member) {
				facts[k].members = append(facts[k].members, member)
			}
			return
		}
		ids[key] = len(facts)
		facts = append(facts, replayFact{key: key, cause: cause, pull: w.prs[member].Number, members: []int{member}})
	}
	addQueue := func(i int) {
		if w.queueFact(i) {
			p := &w.prs[i]
			add(replayKey{kind: replayQueue, name: queueFactName(p.Number)}, p.UnreadCauses[UnreadQueue], i)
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
				kind = replayState
			}
			add(replayKey{kind: kind, name: r.Unread}, r.Cause, i)
		}
		if !p.Rank.Known {
			add(replayKey{kind: replayRank, name: UnreadRankFact(*p)}, "", i)
		}
		if w.stackFact(i) {
			add(replayKey{kind: replayStack, name: fmt.Sprintf("the stack of #%d", p.Number)}, p.UnreadCauses[UnreadStack], i)
		}
		offer := w.botUnread(i)
		if offer == "" && w.s.Bot != nil && (w.unreadLayer[i].Unread != "" && w.mayLendUnreadRank(i) && w.takeMayMatter(i) || w.mayTakeOnceStacked(i)) &&
			!w.botLeavesOut(i) {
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
			if w.s.QueueCap == 0 || w.queueAlone(lender) || w.stackFact(lender) && !w.mayTakeOnceStacked(lender) {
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
			if q.noHead || w.prs[q.q].Draft && !w.prs[q.q].stateUnread() || staleStack(answer) {
				continue
			}
			if !w.mayLandOnDefault(q.q) {
				continue
			}
			addQueue(q.q)
			if !answered(answer) {
				name := fmt.Sprintf("the conflict of #%d with #%d", w.prs[q.x].Number, w.prs[q.q].Number)
				add(replayKey{kind: replayConflict, name: name, question: q.key}, "", q.x)
			}
			addRunRanks()
			addWithLenders(q.q)
		}
	}
	for _, i := range members {
		addRun(i)
	}
	group := !trackQueueWait && x.underCap && slices.ContainsFunc(members, func(i int) bool { return x.viable[i] })
	if places && w.s.QueueCap > 0 {
		// Under a queue cap, the queue place of a pull request at this head decides whether the queue
		// gives the head its place or the head waits for one of the cap's.
		if len(members) > 1 {
			for _, i := range members {
				addQueue(i)
			}
		}
		// And where the places may run out, a pull request whose queue place is unread may take one
		// in the queue, so each such queue place decides whether a place is left for this head. Where
		// the places of others are tried together (group, below), those go there.
		if x.underCap && slices.ContainsFunc(members, func(i int) bool { return x.viable[i] || x.firstSeats[i] }) {
			for i := range w.prs {
				if !group || !slices.Contains(x.unplaced, i) {
					addQueue(i)
				}
			}
		}
	}
	if places && (trackQueueWait || x.underCap && slices.ContainsFunc(members, func(i int) bool { return x.viable[i] })) {
		for i, viable := range x.viable {
			if viable && !slices.Contains(members, i) && (trackQueueWait || w.capContends(x, members, i)) {
				addRun(i)
			}
		}
	}
	var grouped []int
	for _, q := range x.unplaced {
		if _, known := ids[replayKey{kind: replayQueue, name: queueFactName(w.prs[q].Number)}]; known {
			continue
		}
		switch {
		case slices.ContainsFunc(members, func(i int) bool { return w.movesWithPlace(i, q) }):
			addQueue(q)
		case !group:
		case slices.ContainsFunc(members, func(i int) bool {
			return slices.ContainsFunc(w.chain[i], func(layer int) bool { return slices.Contains(x.lenders[layer], q) })
		}):
			addQueue(q)
		default:
			grouped = append(grouped, q)
		}
	}
	if len(grouped) > 0 {
		p := &w.prs[grouped[0]]
		key := replayKey{kind: replayQueue, name: queueFactName(p.Number)}
		ids[key] = len(facts)
		facts = append(facts, replayFact{key: key, cause: p.UnreadCauses[UnreadQueue], pull: p.Number, members: grouped})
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

func (w *window) world(facts []replayFact, values []int, ranks []DeliveryRank, rankValues []DeliveryRank, stacks [][]StackPlace, a Answers) (*window, Answers) {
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
	var entered []int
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
					entered = append(entered, i)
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
				if !QueuePlaceUnread(v.prs[i]) && w.refusedOnceUnqueued(i) {
					v.priority[i] = rankExcluded
					continue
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
				if r != 0 && w.prs[i].Draft && w.prs[i].stateUnread() {
					v.prs[i].Draft = false
				}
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
				v.s.Bot.Takes[v.prs[i].Number] = BotTake{Take: value != 0, Running: value != 0}
			case replayStack:
				if byHeadRef == nil {
					byHeadRef = layersByHeadRef(v.prs)
					v.trunk, v.trunkKnown = slices.Clone(w.trunk), slices.Clone(w.trunkKnown)
					v.chain, v.reach = slices.Clone(w.chain), slices.Clone(w.reach)
				}
				p := &v.prs[i]
				p.StackKnown, p.Stack = true, nil
				if value != 0 {
					p.Stack = &stacks[k][value-1]
				}
				p.Unread = slices.DeleteFunc(slices.Clone(p.Unread), func(s string) bool { return s == UnreadStack })
				v.trunk[i], v.trunkKnown[i] = trunkOf(*p, v.s.DefaultBranch)
				v.chain[i], v.reach[i] = v.walk(i, byHeadRef)
			case replayCarry:
				if v.queued(i) {
					continue
				}
				v.priority[i] = rankExcluded
				if value != 0 {
					v.priority[i] = rankEligible
				}
			}
		}
	}
	for _, i := range entered {
		if v.trunkKnown[i] && v.trunk[i] != v.s.DefaultBranch {
			continue
		}
		if !copiedQueue {
			v.s.Queue, copiedQueue = slices.Clone(v.s.Queue), true
		}
		v.s.Queue = append(v.s.Queue, QueueEntry{Number: v.prs[i].Number, Head: v.prs[i].Head})
	}
	v.refreshRanks()
	return &v, a
}

// stackCompletions is, for each fact of facts that is the stack of a layer whose stack is unread,
// the stacks the replay tries for it (nil for each other fact). A layer read into a stack lands
// only in the stack of each layer below it (stackRun), so where a layer below it is read in a
// stack now, the replay tries that stack where it is on the default branch and every layer below
// that is read is in it, and one stack that no pull request is read in, which lands the layer in no
// run, as any other stack would. It also tries each stack on the default branch that is read now
// of a pull request the replay reads: there too the layer lands in no run, but a same-stack check
// (sameStack, stackMates, joinsStack) tells that stack from any other, so a pull request at the
// layer's head, for one, does not ask about a peer read in it. For another layer it tries each
// such stack, and one stack that no pull request is read in for each such fact, so two of them may
// share a stack or not.
func (w *window) stackCompletions(facts []replayFact, relevant []bool) [][]StackPlace {
	var read []StackPlace
	for i, needed := range relevant {
		if stack, ok := w.nativeStack(i); needed && ok && stack.Trunk == w.s.DefaultBranch && !slices.Contains(read, stack) {
			read = append(read, stack)
		}
	}
	count := 0
	stacks := make([][]StackPlace, len(facts))
	for k, f := range facts {
		if f.key.kind != replayStack {
			continue
		}
		i := f.members[0]
		var below []StackPlace
		for _, layer := range w.chain[i] {
			if stack, ok := w.nativeStack(layer); ok && layer != i && !slices.Contains(below, stack) {
				below = append(below, stack)
			}
		}
		if len(below) == 0 {
			count++
			continue
		}
		if len(below) == 1 && below[0].Trunk == w.s.DefaultBranch {
			stacks[k] = append(stacks[k], below[0])
		}
		for _, stack := range read {
			if !slices.Contains(stacks[k], stack) {
				stacks[k] = append(stacks[k], stack)
			}
		}
		stacks[k] = append(stacks[k], StackPlace{Number: -1, Trunk: w.s.DefaultBranch})
	}
	shared := slices.Clone(read)
	for n := range count {
		shared = append(shared, StackPlace{Number: -n - 1, Trunk: w.s.DefaultBranch})
	}
	for k, f := range facts {
		if f.key.kind == replayStack && stacks[k] == nil {
			stacks[k] = shared
		}
	}
	return stacks
}

func (w *window) eachCompletion(facts []replayFact, relevant []bool, a Answers, limit int, visit func(*window, Answers, [maxCompletionFacts]int)) bool {
	if len(facts) > maxCompletionFacts {
		return false
	}
	var width [maxCompletionFacts]int
	product := 1
	rankCount := 0
	stacks := w.stackCompletions(facts, relevant)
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
			width[i] = 1 + len(stacks[i])
		default:
			width[i] = 2
		}
		if width[i] > limit/product {
			return false
		}
		product *= width[i]
	}
	var ranks, rankValues []DeliveryRank
	if rankCount > 0 {
		var ok bool
		ranks, rankValues, ok = completionRankDomains(w.prs, relevant, rankCount, limit/product)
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

// replaySet is the outcomes (worlds) of one replay of inputs. The outcomes depend on the pull
// requests whose facts the replay reads (relevant) only through the stacks it tries for each stack
// fact (stackCompletions) and the ranks it tries for each rank fact (completionRankDomains), so a
// later replay of the same inputs reuses them where those agree: the same stacks, and where it tries
// a rank, the same pull requests read.
type replaySet struct {
	inputs   []replayFact
	relevant []bool
	stacks   [][]StackPlace
	worlds   []replayWorld
}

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
			j.judged, j.shared = slices.Clone(j.judged), slices.Clone(j.shared)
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
	var stacks [][]StackPlace
	if !local {
		hasRank := slices.ContainsFunc(inputs, func(f replayFact) bool { return f.key.kind == replayRank })
		if slices.ContainsFunc(inputs, func(f replayFact) bool { return f.key.kind == replayStack }) {
			stacks = w.stackCompletions(inputs, relevant)
		}
		for _, entry := range cache[key] {
			if (!hasRank || slices.Equal(relevant, entry.relevant)) && slices.EqualFunc(stacks, entry.stacks, slices.Equal[[]StackPlace]) &&
				slices.EqualFunc(inputs, entry.inputs, func(a, b replayFact) bool {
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
	limit := maxCompletionWorlds
	if w.replayed >= replayBudget {
		limit = baseCompletionWorlds
	}
	w.eachCompletion(inputs, relevant, a, limit, func(v *window, answers Answers, values [maxCompletionFacts]int) {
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
	w.replayed += len(worlds) * len(w.prs)
	if !local {
		cache[key] = append(cache[key], replaySet{inputs, relevant, stacks, worlds})
	}
	return worlds
}

// staleStackDefaults is, for each fact of inputs that is the stack of a layer whose stack has stayed
// unread at every judgement for GitHubReadBound (StackUnreadEnded), the outcome that the replay
// judges the other pull requests by (staleStackWorlds), and -1 for each other fact. That outcome is
// 0: GitHub answers that the layer is in no stack, so it lands alone on its base branch. A layer
// above another then lands on no default branch and holds nothing, and a layer based on the default
// branch holds by its own rank alone, as the window reads it now.
func (w *window) staleStackDefaults(inputs []replayFact) [maxCompletionFacts]int {
	var defaults [maxCompletionFacts]int
	for k := range defaults {
		defaults[k] = -1
	}
	if len(inputs) > maxCompletionFacts {
		return defaults
	}
	for k, f := range inputs {
		if f.key.kind == replayStack && len(f.members) == 1 && w.prs[f.members[0]].StackUnreadEnded {
			defaults[k] = 0
		}
	}
	return defaults
}

// staleStackWorlds is the outcomes that decide subject i: after that bound, an unread stack holds
// only its own layers (the layer, the layers below and above it, and the pull requests at its head)
// and the pull requests that an outcome of it holds. So where every stack in stale (its
// staleStackDefaults) that is not i's own holds i in no outcome, i is judged by the outcomes that
// take each such stack at its default alone, and goes on whatever place those stacks would take
// once read. An outcome holds i by such a stack where its verdict and that of the outcome that
// differs from it only in those stacks, taken at their defaults, differ in more than a place under
// the queue cap (staleHolds): then i is judged by every outcome, so it waits for that stack as
// before the wait ended. Without the outcome that differs only so (more facts or outcomes than the
// replay tries), i is judged by every outcome too.
func (w *window) staleStackWorlds(i int, inputs []replayFact, stale [maxCompletionFacts]int, worlds []replayWorld,
	verdictIn func(replayWorld) (judgement, bool)) []replayWorld {
	if len(worlds) == 0 || len(inputs) > maxCompletionFacts {
		return worlds
	}
	var mask [maxCompletionFacts]bool
	masked := false
	for k, f := range inputs {
		if stale[k] >= 0 && !w.ownStackLayer(i, f.members[0]) {
			mask[k], masked = true, true
		}
	}
	if !masked {
		return worlds
	}
	atDefault := func(choices [maxCompletionFacts]int) [maxCompletionFacts]int {
		for k, on := range mask {
			if on {
				choices[k] = stale[k]
			}
		}
		return choices
	}
	byChoices := make(map[[maxCompletionFacts]int]replayWorld, len(worlds))
	for _, world := range worlds {
		byChoices[world.choices] = world
	}
	var defaults []replayWorld
	for _, world := range worlds {
		at := atDefault(world.choices)
		if at == world.choices {
			defaults = append(defaults, world)
			continue
		}
		d, found := byChoices[at]
		if !found {
			return worlds
		}
		got, ok := verdictIn(world)
		want, okd := verdictIn(d)
		if !ok || !okd || staleHolds(got, want) {
			return worlds
		}
	}
	return defaults
}

// staleHolds is whether verdict got, of an outcome that reads a stale stack otherwise than its
// default, and verdict want, of the outcome that differs only in taking it at its default
// (staleStackWorlds), differ in more than a place under the queue cap: in kind, where either is
// neither Free nor a wait for the cap (Held, Not judged, a wait for a lower layer, a conflict with
// the base branch), in the lower layer waited for, or in a holder or a named pull request that got
// has and want lacks. A difference in a cap place alone goes on, as the end of the wait means; a
// hold that only the default outcome gives stays not judged, as before the wait ended.
func staleHolds(got, want judgement) bool {
	goesOn := func(k VerdictKind) bool { return k == Free || k == Queued || k == WaitsForCap }
	if !(goesOn(got.kind) && goesOn(want.kind)) &&
		(got.kind != want.kind || got.kind == WaitsForLayer && got.lowerLayer != want.lowerLayer) {
		return true
	}
	more := func(a, b []int) bool {
		return slices.ContainsFunc(a, func(n int) bool { return !slices.Contains(b, n) })
	}
	return more(holderNumbers(got), holderNumbers(want)) || more(namedHolders(got), namedHolders(want))
}

// ownStackLayer is whether pull request i is one of layer l's own: l itself, a layer below or above
// it, or a pull request at its head.
func (w *window) ownStackLayer(i, l int) bool {
	return i == l || w.prs[i].Head == w.prs[l].Head || slices.Contains(w.chain[l], i) || slices.Contains(w.chain[i], l)
}

func (w *window) differingReplayFacts(inputs []replayFact, worlds []replayWorld, kinds []VerdictKind) facts {
	var unread facts
	name := func(f replayFact) {
		if f.key.kind != replayQueue {
			unread.add(f.key.name, f.cause, f.pull)
			return
		}
		for _, i := range f.members {
			p := &w.prs[i]
			unread.add(queueFactName(p.Number), p.UnreadCauses[UnreadQueue], p.Number)
		}
	}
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
				name(f)
			}
		}
	}
	if len(unread.names) == 0 {
		for _, f := range inputs {
			name(f)
		}
	}
	slices.SortFunc(unread.names, compareFacts)
	return unread
}

// replayAsked names, for each fact of the verdict (unread) that is not the subject's own, a pull
// request that the fact can make hold the subject: one that holds it in an outcome (held) and not
// in the outcome that differs only in that fact, or one that an outcome names as a possible holder
// (named) where the outcome that differs only in that fact neither holds it nor names it. Such a
// pull request may hold as the window reads it now (mayHold), once its stack is read
// (mayTakeOnceStacked): a layer whose trunk is unread holds nothing now, or once its state is read
// (mayHoldOnceUndrafted): a draft as last read holds nothing now.
func (w *window) replayAsked(x completionIndex, i int, inputs []replayFact, worlds []replayWorld, unread facts, held, named [][]int) map[string]int {
	var asked map[string]int
	for k, f := range inputs {
		if w.ownFact(x, i, f) || !slices.Contains(unread.names, f.key.name) {
			continue
		}
		owns := func(number int) bool {
			return slices.ContainsFunc(f.members, func(m int) bool { return w.prs[m].Number == number })
		}
		chosen := 0
		choose := func(number int) {
			if q := w.byNumber(number); q < 0 || w.ruledOut(q) || !w.mayHold(q) && !w.mayTakeOnceStacked(q) && !w.mayHoldOnceUndrafted(q) {
				return
			}
			if chosen == 0 || owns(number) && !owns(chosen) || owns(number) == owns(chosen) && number < chosen {
				chosen = number
			}
		}
		for m, world := range worlds {
			left := world.choices
			left[k] = 0
			for n, other := range worlds {
				right := other.choices
				right[k] = 0
				if n == m || left != right {
					continue
				}
				for _, number := range held[m] {
					if !slices.Contains(held[n], number) {
						choose(number)
					}
				}
				for _, number := range named[m] {
					if !slices.Contains(held[m], number) && !slices.Contains(held[n], number) && !slices.Contains(named[n], number) {
						choose(number)
					}
				}
			}
		}
		if chosen != 0 {
			asked = recordAsked(asked, chosen, f.key.name)
		}
	}
	return asked
}

// mayHoldOnceUndrafted is whether q, a draft as last read whose state at its head is unread, may
// hold once that state is read: the failed read of the state includes the draft flag, its
// readiness without that flag waits for an unread fact (newWindow's unreadLayer), and it may land
// on the default branch.
func (w *window) mayHoldOnceUndrafted(q int) bool {
	p := w.prs[q]
	return p.Draft && p.stateUnread() && w.unreadLayer[q].Unread != "" && w.mayLandOnDefault(q)
}

func (w *window) ownFact(x completionIndex, i int, f replayFact) bool {
	if f.key.kind == replayConflict {
		return true
	}
	return slices.ContainsFunc(f.members, func(m int) bool {
		return w.prs[m].Head == w.prs[i].Head || slices.ContainsFunc(w.chain[i], func(layer int) bool {
			return m == layer || slices.Contains(x.lenders[layer], m)
		})
	})
}

func holderNumbers(j judgement) []int {
	var numbers []int
	for _, h := range slices.Concat(j.holders, j.confirmed) {
		if !slices.Contains(numbers, h.Number) {
			numbers = append(numbers, h.Number)
		}
	}
	return numbers
}

// namedHolders is each pull request that j names as a possible holder (asked) by one of its unread
// facts.
func namedHolders(j judgement) []int {
	var numbers []int
	for _, fact := range j.unread.names {
		if n, asked := j.asked[fact]; asked && !slices.Contains(numbers, n) {
			numbers = append(numbers, n)
		}
	}
	return numbers
}

func (w *window) samePeerReads(original judgement, unread facts, inputs []replayFact) bool {
	if !original.peerReadOnly || len(unread.names) == 0 {
		return false
	}
	for _, name := range unread.names {
		if slices.Contains(original.unread.names, name) {
			continue
		}
		if !slices.ContainsFunc(inputs, func(f replayFact) bool {
			if f.key.kind != replayOffer || f.key.name != name || len(f.members) != 1 {
				return false
			}
			i := f.members[0]
			return w.botUnread(i) == "" && slices.Contains(original.unread.names, w.unreadLayer[i].Unread)
		}) {
			return false
		}
	}
	return true
}

func (w *window) evaluateCompletions(a Answers) Evaluation {
	base := w.baseConflicts(a)
	judged := w.judgeHeads(a, base, nil)
	var raw map[string]headJudgement
	if w.s.QueueCap != 0 {
		raw = make(map[string]headJudgement, len(judged))
		for _, h := range judged {
			h.judged, h.shared = slices.Clone(h.judged), slices.Clone(h.shared)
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
	passIncomplete := false
	for _, qs := range x.questions {
		if slices.ContainsFunc(qs, func(q question) bool { return !q.noHead && !answered(a[q.key]) }) {
			passIncomplete = true
			break
		}
	}
	for k := range judged {
		h := &judged[k]
		if h.queued >= 0 || h.kept {
			continue
		}
		trackQueueWait := false
		for m := range h.members {
			trackQueueWait = trackQueueWait || passIncomplete && h.at(m).kind == WaitsForCap
		}
		inputs, relevant := w.relevantFacts(x, h.members, a, trackQueueWait, !w.queueEntryHolds(*h))
		if len(inputs) == 0 {
			continue
		}
		worlds := w.replayWorlds(cache, inputs, relevant, a, base, x, raw, h.head)
		stale := w.staleStackDefaults(inputs)
		for m, i := range h.members {
			if h.judged[m].unanswered || w.readiness[i].Fact == UnreadChecks && h.judged[m].kind == NotJudged {
				continue
			}
			var subjectFacts facts
			if !w.strictQueueUnread[i] {
				w.addUnreadRanks(&subjectFacts, []int{i}, false)
				subjectFacts.add(w.readiness[i].Unread, w.readiness[i].Cause, w.prs[i].Number)
			}
			if w.stackFact(i) && (!w.trunkKnown[i] || w.stackUnread(i)) {
				p := &w.prs[i]
				subjectFacts.add(fmt.Sprintf("the stack of #%d", p.Number), p.UnreadCauses[UnreadStack], p.Number)
			}
			n := w.prs[i].Number
			verdictIn := func(world replayWorld) (judgement, bool) {
				pos := slices.IndexFunc(world.heads, func(j headJudgement) bool { return j.head == h.head })
				if pos < 0 {
					return judgement{}, false
				}
				wh := world.heads[pos]
				j := slices.Index(wh.members, i)
				if j < 0 {
					return judgement{}, false
				}
				verdict := wh.judged[j]
				if len(subjectFacts.names) > 0 && (verdict.kind == Free || verdict.kind == ConflictsWithBase) {
					verdict = judgement{kind: NotJudged, unread: subjectFacts, subjectUnread: true}
				}
				return verdict, true
			}
			worlds := w.staleStackWorlds(i, inputs, stale, worlds, verdictIn)
			var classes [maxCompletionWorlds]VerdictKind
			var held, named [maxCompletionWorlds][]int
			var first judgement
			agree := len(worlds) > 0
			for k, world := range worlds {
				classes[k] = -1
				if verdict, ok := verdictIn(world); ok {
					held[k] = holderNumbers(verdict)
					named[k] = namedHolders(verdict)
					classes[k] = completionClass(verdict.kind)
					if k == 0 {
						first = verdict
						if first.kind == Queued {
							first.kind = Free
						}
					} else if passIncomplete && !sameCompletionWait(first, verdict) {
						agree = false
					}
				}
				agree = agree && classes[k] >= 0 && classes[k] == classes[0]
			}
			if !agree {
				unread := w.differingReplayFacts(inputs, worlds, classes[:len(worlds)])
				original := h.judged[m]
				asked := original.asked
				if len(worlds) > 0 {
					asked = w.replayAsked(x, i, inputs, worlds, unread, held[:len(worlds)], named[:len(worlds)])
				}
				h.judged[m] = judgement{kind: NotJudged, unread: unread, asked: asked,
					peerReadOnly:     w.samePeerReads(original, unread, inputs),
					conflictReadOnly: original.conflictReadOnly && original.onlySameReads(unread)}
				if len(worlds) == 0 && original.kind == Held && w.holdStands(i) {
					h.judged[m].confirmed = original.holders
				}
				h.kept = false
				if c, exists := byNumber[n]; exists && original.kind != NotJudged {
					byNumber[n] = w.admission(i, h.head, NotJudged, c.Reason)
				}
				continue
			}
			if original, exists := byNumber[n]; h.judged[m].kind == first.kind && first.kind != NotJudged &&
				(!passIncomplete || sameCompletionWait(h.judged[m], first)) &&
				(!exists || original.Kind == first.kind) {
				continue
			}
			original := h.judged[m]
			first.asked = mergeAsked(mergeAsked(nil, first.asked), original.asked)
			first.peerReadOnly = first.kind == NotJudged && w.samePeerReads(original, first.unread, inputs)
			first.conflictReadOnly = first.kind == NotJudged && original.conflictReadOnly && original.onlySameReads(first.unread)
			h.judged[m] = first
			if _, exists := byNumber[n]; first.kind == NotJudged && !exists {
				continue
			}
			for _, c := range worlds[0].admissions {
				if c.Number == n {
					byNumber[n] = w.admission(i, h.head, first.kind, c.Reason)
					break
				}
			}
		}
		kind := headKind(*h)
		holdMovingSiblings := w.s.Bot != nil && w.s.QueueCap > 0 && kind == NotJudged &&
			slices.ContainsFunc(h.members, w.onItsWayIn)
		for _, i := range h.members {
			n := w.prs[i].Number
			if c, ok := byNumber[n]; ok {
				if w.onItsWayIn(i) || holdMovingSiblings && c.Kind == Free {
					c.Kind = kind
					byNumber[n] = c
				}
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
	return w.renderPass(judged, w.capHeld(judged, combined))
}

func sameCompletionWait(a, b judgement) bool {
	switch a.kind {
	case WaitsForCap:
		x, y := a.wait, b.wait
		return x.Length == y.Length && x.Cap == y.Cap && x.Above == y.Above && x.Given == y.Given &&
			x.Needed == y.Needed && slices.Equal(x.Taken, y.Taken)
	case WaitsForLayer:
		return a.lowerLayer == b.lowerLayer
	default:
		return true
	}
}

// queueEntryHolds is whether a read queue entry holds every member of head h (queueHolder): such a
// hold stands whatever the queue cap's places read, so the replay of h tries no fact that decides
// only those places (relevantFacts), which could only put it past the facts it tries.
func (w *window) queueEntryHolds(h headJudgement) bool {
	for m := range h.members {
		if j := h.judged[m]; j.kind != Held || !slices.ContainsFunc(j.holders, func(holder Holder) bool {
			q := w.byNumber(holder.Number)
			return q >= 0 && w.queueHolder(q)
		}) {
			return false
		}
	}
	return len(h.members) > 0
}
