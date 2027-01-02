package mergewindow

import (
	"cmp"
	"fmt"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

const maxCompletionFacts = 4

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
	replayStack
	replayConflict
	replayEntry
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
}

type completionIndex struct {
	questions  [][]question
	lenders    [][]int
	viable     []bool
	firstSeats []bool
	underCap   bool
	unplaced   []int
	incomplete bool
	open       map[landingChange][]question
	barren     map[string]bool
}

func (w *window) stackFact(i int) bool {
	return w.s.QueueCap > 0 && w.chain[i] != nil && (!w.trunkKnown[i] || slices.Contains(w.prs[i].Unread, UnreadStack))
}

func (w *window) settledDraft(i int) bool {
	return w.draft(i) && !StateUnread(w.prs[i])
}

func (w *window) readinessMayRead(i int) bool {
	p := &w.prs[i]
	_, indexed := w.bases[p.BaseRef]
	return indexed || StateUnread(*p)
}

func (w *window) queueFact(i int) bool {
	p := &w.prs[i]
	return (w.trunkKnown[i] || w.stackFact(i)) && QueuePlaceUnread(*p) && (p.QueueHead == "" || p.QueueHead == p.Head)
}

func (w *window) mayTakeOnceStacked(i int) bool {
	p := &w.prs[i]
	if !w.stackFact(i) || p.Draft && !StateUnread(*p) || w.flying[i] || w.queued(i) || !w.mayLendRank(i) {
		return false
	}
	return w.takeMayMatter(i)
}

func (w *window) takeMayMatter(i int) bool {
	r := w.unreadLayer[i]
	return w.readiness[i].Ready || r.Unread != "" && r.Fact != UnreadQueue && !w.refusedOnceUnqueued(i) || w.running[i].ok
}

func (w *window) refusedOnceUnqueued(i int) bool {
	if !QueuePlaceUnread(w.prs[i]) {
		return false
	}
	p := outsideQueue(w.prs[i])
	r := GitHubAdmission(p, w.bases[p.BaseRef], w.s.Producer, w.s.Admission)
	return !r.Ready && r.Unread == ""
}

func (w *window) tiesAtBest(x completionIndex, q int) bool {
	issue := func(s int) bool { return !w.prs[s].Rank.Known || w.prs[s].Rank.HasIssue }
	return !slices.ContainsFunc(w.sources[q].judged, issue) && !slices.ContainsFunc(x.lenders[q], issue)
}
func (w *window) unstable(i int) bool {
	return !w.prs[i].Rank.Known || w.unreadLayer[i].Unread != "" || QueuePlaceUnread(w.prs[i]) ||
		w.botUnread(i) != "" || w.stackFact(i)
}

func (w *window) readinessNeedsStack(i int) bool {
	p := &w.prs[i]
	switch w.readiness[i].Fact {
	case UnreadState:
		return w.bases[p.BaseRef] == "" && (!w.trunkKnown[i] || w.chain[i] == nil)
	case UnreadReviewRules:
		return slices.Contains(p.Unread, UnreadStack)
	}
	return false
}

func (w *window) stackedReadiness(i int) Readiness {
	p := w.prs[i]
	p.Unread = slices.DeleteFunc(slices.Clone(p.Unread), func(s string) bool { return s == UnreadStack })
	p.Stack, p.StackKnown = &StackPlace{Trunk: w.s.DefaultBranch}, true
	return w.bestAnswersLayer(p, WindowReadiness(p, w.bases[p.BaseRef], w.s.Producer, w.s.Admission))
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

func (w *window) mayShareRun(members []int, facts []replayFact, relevant []bool, i int) bool {
	mates := []int{i}
	if head := w.prs[i].Head; head != "" {
		mates = w.atHead[head]
	}
	var run []int
	for _, m := range members {
		if w.movesWithPlace(m, i) {
			return true
		}
		run = append(append(run, m), w.chain[m]...)
	}
	unread := func(group []int) bool {
		return slices.ContainsFunc(facts, func(f replayFact) bool {
			return f.key.kind == replayStack && slices.ContainsFunc(f.members, func(l int) bool { return slices.Contains(group, l) })
		})
	}
	placed := func(group []int) bool {
		return slices.ContainsFunc(group, func(j int) bool {
			stack, ok := w.nativeStack(j)
			return ok && relevant[j] && stack.Trunk == w.s.DefaultBranch
		})
	}
	return unread(run) && placed(mates) || unread(mates) && placed(run)
}

func queueFactName(number int) string {
	return fmt.Sprintf("the queue of #%d", number)
}

func botTakeFact(number int) string {
	return fmt.Sprintf("whether the merge bot takes #%d", number)
}

// completionIndex shares one index between subjectSets and evaluateCompletions.
// replayIndex filters a copy of its questions.
func (w *window) completionIndex() completionIndex {
	if w.index == nil {
		x := w.indexCompletions()
		w.index = &x
	}
	return *w.index
}

func (w *window) indexCompletions() completionIndex {
	x := completionIndex{
		questions: make([][]question, len(w.prs)), lenders: make([][]int, len(w.prs)),
		viable: make([]bool, len(w.prs)), firstSeats: make([]bool, len(w.prs)),
	}
	mayJudge := func(i int) bool { return w.subject(i) || w.unreadLayer[i].Unread != "" }
	replayPeers := make([]bool, len(w.prs))
	var places int
	for i, p := range w.prs {
		if w.mayLandOnDefault(i) && (!p.Draft || StateUnread(p)) && !w.queued(i) && mayJudge(i) && w.chain[i] != nil &&
			!slices.ContainsFunc(w.chain[i], func(j int) bool { return !mayJudge(j) }) {
			x.viable[i] = true
		}
		counted := false
		atQueuedHead := p.Draft && StateUnread(p) && w.mayLandOnDefault(i) && w.placesFirst(p.Head)
		if (w.subject(i) && !w.draft(i) || p.Draft && (x.viable[i] || atQueuedHead)) && !w.queued(i) && !w.recorded(p.Number) {
			x.firstSeats[i] = w.placesFirst(p.Head)
			if x.viable[i] || x.firstSeats[i] {
				places++
				counted = true
			}
		}
		if w.unplacedQueue(i) {
			x.unplaced = append(x.unplaced, i)
		} else if !counted && w.queueFact(i) && !w.recorded(p.Number) {
			places++
		}
		unreadStack := w.stackFact(i)
		replayPeers[i] = (w.peer[i] || w.unreadLayer[i].Unread != "" || unreadStack) && !w.botRulesOut(i)
		if !w.queued(i) && (w.readyOnDefault(i) || w.mayLendUnreadRank(i)) ||
			unreadStack && replayPeers[i] && mayJudge(i) && !w.settledDraft(i) {
			run := w.stackRun(i)
			if unreadStack {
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
		if w.botRulesOut(i) {
			continue
		}
		stacksMove = stacksMove || w.stackFact(i)
		if !w.mayLand(i) {
			continue
		}
		for _, layer := range w.chain[i] {
			if layer != i {
				stackedOn[layer] = append(stackedOn[layer], i)
			}
		}
	}
	against := make([]int8, len(w.prs))
	var seen map[peerQuestion]bool
	for i := range w.prs {
		capDraft := x.underCap && w.prs[i].Draft && x.viable[i]
		if !w.subject(i) && !capDraft || w.queued(i) || w.chain[i] == nil || !w.trunkKnown[i] && !w.stackFact(i) {
			continue
		}
		clear(against)
		x.questions[i] = w.questions(i)
		if seen == nil {
			seen = make(map[peerQuestion]bool, len(x.questions[i]))
		} else {
			clear(seen)
		}
		for _, q := range x.questions[i] {
			seen[peerQuestion{q.key, q.q}] = true
		}
		moves := slices.ContainsFunc(w.chain[i], func(layer int) bool { return mutable[layer] })
		runsMove := stacksMove || w.stackFact(i)
		below := ""
		for _, layer := range w.chain[i] {
			for q, p := range w.prs {
				if !moves && !mutable[q] || p.Head == "" || !w.pairs(i, layer, q) || !w.mayLandOnDefault(q) ||
					w.inFlight(i) && !w.inFlight(q) || p.Draft && !StateUnread(p) ||
					!w.inFlight(q) && !w.memberDraftUnread(q) && w.tiesAtBest(x, q) {
					continue
				}
				if !replayPeers[q] {
					continue
				}
				if !runsMove && !w.inFlight(q) && !w.memberDraftUnread(q) && !w.couldRankAbove(i, q, stackedOn[q], against) &&
					(w.s.QueueCap == 0 || !w.placesFirst(p.Head)) {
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

// couldRankAbove is whether q could rank above i's run, or above another pull request at the head
// of one of the run's layers, which holds the run where it is held, once the facts that are unread
// now are read. Each of those is judged at the rank of one of the layers of its own run, whatever
// ranks upper layers lend it beside that one (layerRanks), and q ranks by itself or by a pull
// request stacked on it. Where none of those counts against any of those layers, no reading lets q
// hold i by rank. Only a stack fact changes which pull requests stand on which.
func (w *window) couldRankAbove(i, q int, stackedOnQ []int, against []int8) bool {
	countsAgainstTheRun := func(source int) bool {
		if against[source] == 0 {
			against[source] = -1
			if w.countsAgainstTheRun(i, source) {
				against[source] = 1
			}
		}
		return against[source] > 0
	}
	return countsAgainstTheRun(q) || slices.ContainsFunc(stackedOnQ, countsAgainstTheRun)
}

func (w *window) countsAgainstTheRun(i, source int) bool {
	against := func(j int) bool { return counts(w.prs[source].Rank, w.prs[j].Rank) }
	return slices.ContainsFunc(w.chain[i], func(layer int) bool {
		head := w.prs[layer].Head
		return against(layer) || head != "" && slices.ContainsFunc(w.atHead[head], func(j int) bool {
			return !w.settledDraft(j) && (against(j) || slices.ContainsFunc(w.chain[j], against))
		})
	})
}

func (w *window) placesFirst(head string) bool {
	return slices.ContainsFunc(w.atHead[head], func(j int) bool {
		return w.onItsWayIn(j) || w.subject(j) && (w.queued(j) || w.keptAsRecorded(j))
	})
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
		if w.settledDraft(sibling) {
			continue
		}
		aboveOrTied := func(j int) bool {
			return !w.prs[j].Rank.Known || CompareRank(w.prs[j].Rank, w.prs[i].Rank) != Below
		}
		if aboveOrTied(sibling) || slices.ContainsFunc(w.sources[sibling].judged, aboveOrTied) || slices.ContainsFunc(x.lenders[sibling], aboveOrTied) ||
			slices.ContainsFunc(w.sources[sibling].holds, aboveOrTied) {
			return true
		}
	}
	return false
}

type factCollector struct {
	w      *window
	x      completionIndex
	a      Answers
	facts  []replayFact
	ids    map[replayKey]int
	seen   []bool
	offers []bool
	found  bool
}

func (c *factCollector) add(key replayKey, cause string, member int) {
	c.found = true
	if c.ids == nil {
		return
	}
	if k, ok := c.ids[key]; ok {
		if !slices.Contains(c.facts[k].members, member) {
			c.facts[k].members = append(c.facts[k].members, member)
		}
		return
	}
	if key.kind == replayOffer {
		if c.offers[member] {
			return
		}
		c.offers[member] = true
	}
	c.ids[key] = len(c.facts)
	c.facts = append(c.facts, replayFact{key: key, cause: cause, pull: c.w.prs[member].Number, members: []int{member}})
}

func (c *factCollector) addQueue(i int) {
	if c.w.queueFact(i) {
		p := &c.w.prs[i]
		c.add(replayKey{kind: replayQueue, name: queueFactName(p.Number)}, p.UnreadCauses[UnreadQueue], i)
	}
}

func (c *factCollector) addPR(i int) {
	if c.seen != nil {
		if c.seen[i] {
			return
		}
		c.seen[i] = true
	}
	c.addFacts(i, true)
}

func (c *factCollector) addFacts(i int, rank bool) {
	w, p := c.w, &c.w.prs[i]
	w.countFactRead()
	if w.strictQueueUnread[i] {
		c.addQueue(i)
	}
	r := w.unreadLayer[i]
	if w.readinessNeedsStack(i) {
		r = Readiness{}
		if w.stackFact(i) {
			r = w.stackedReadiness(i)
			if r.Fact == UnreadQueue {
				c.addQueue(i)
			}
		}
	}
	if r.Unread != "" && r.Fact != UnreadQueue && !w.queued(i) && (!w.memberDraftUnread(i) || w.s.QueueCap > 0) && w.readinessMayRead(i) {
		kind := replayReady
		if r.Fact == UnreadState && w.s.QueueCap > 0 && !p.Draft {
			kind = replayState
		}
		c.add(replayKey{kind: kind, name: r.Unread}, r.Cause, i)
	}
	if rank && !p.Rank.Known {
		c.add(replayKey{kind: replayRank, name: UnreadRankFact(*p)}, "", i)
	}
	c.addStack(i)
	offer := ""
	if w.botUnread(i) != "" {
		offer = w.s.Bot.Takes[p.Number].Unread
	}
	if offer == "" && w.s.Bot != nil && (w.unreadLayer[i].Unread != "" && w.mayLendUnreadRank(i) && w.takeMayMatter(i) || w.mayTakeOnceStacked(i)) &&
		!w.botLeavesOut(i) {
		if take, read := w.s.Bot.Takes[p.Number]; !read || take.Unread != "" {
			offer = botTakeFact(p.Number)
		}
	}
	if offer != "" {
		c.add(replayKey{kind: replayOffer, name: offer}, w.answerCause(i, offer), i)
	}
	if take, _ := w.botTake(i); take.Unread == "" && offer == "" {
		return
	}
	for _, k := range slices.Sorted(maps.Keys(w.reach[i])) {
		if k == i {
			continue
		}
		switch fact, cause, wait := w.lowerTake(k); wait {
		case lowerAnswer:
			c.add(replayKey{kind: replayOffer, name: fact}, cause, k)
		case lowerQueue:
			c.addQueue(k)
		case lowerFacts:
			c.addQueue(k)
			if !w.queueAlone(k) {
				c.addPR(k)
				c.add(replayKey{kind: replayOffer, name: botTakeFact(w.prs[k].Number)}, "", k)
			}
		}
	}
}

func (c *factCollector) addStack(i int) {
	if p := &c.w.prs[i]; c.w.stackFact(i) {
		c.add(replayKey{kind: replayStack, name: fmt.Sprintf("the stack of #%d", p.Number)}, p.UnreadCauses[UnreadStack], i)
	}
}

func (c *factCollector) addWithLenders(i int) {
	w := c.w
	c.addPR(i)
	for _, lender := range c.x.lenders[i] {
		c.addPR(lender)
		if w.s.QueueCap == 0 || w.queueAlone(lender) || w.stackFact(lender) && !w.mayTakeOnceStacked(lender) {
			c.addQueue(lender)
		}
	}
	for _, source := range w.sources[i].holds {
		if w.queued(source) {
			c.addPR(source)
		}
	}
}

func (c *factCollector) addHeadMates(i int) {
	if head := c.w.prs[i].Head; head != "" {
		for _, m := range c.w.atHead[head] {
			switch {
			case m == i:
			case c.w.settledDraft(m):
				c.addStack(m)
			case c.w.readinessMayLend(m) || c.w.stackFact(m):
				c.addWithLenders(m)
			case c.seen == nil || !c.seen[m]:
				c.addFacts(m, false)
			}
		}
	}
}

func (c *factCollector) addRunRanks(i int) {
	w := c.w
	for _, layer := range w.chain[i] {
		c.addWithLenders(layer)
		if layer != i && (w.s.QueueCap == 0 || w.strictQueueUnread[layer]) {
			c.addQueue(layer)
		}
	}
}

func (c *factCollector) addRun(i int) {
	w := c.w
	c.addPR(i)
	c.addHeadMates(i)
	if w.s.QueueCap == 0 || c.x.viable[i] {
		c.addRunRanks(i)
	}
	for _, q := range c.x.questions[i] {
		answer := c.a[q.key]
		if q.noHead || w.prs[q.q].Draft && !StateUnread(w.prs[q.q]) || staleStack(answer) {
			continue
		}
		if !w.mayLandOnDefault(q.q) {
			continue
		}
		c.addQueue(q.q)
		if !answered(answer) {
			name := fmt.Sprintf("the conflict of #%d with #%d", w.prs[q.x].Number, w.prs[q.q].Number)
			c.add(replayKey{kind: replayConflict, name: name, question: q.key}, "", q.x)
		}
		c.addRunRanks(i)
		c.addWithLenders(q.q)
	}
}

func (w *window) barrenHeads(x completionIndex, a Answers) map[string]bool {
	probe := &factCollector{w: w, x: x, a: a, seen: make([]bool, len(w.prs))}
	bears := map[string]bool{}
	above := map[string][]string{}
	for head, members := range w.atHead {
		if head == "" {
			continue
		}
		probe.found = false
		clear(probe.seen)
		for _, j := range members {
			if w.settledDraft(j) {
				continue
			}
			probe.addRun(j)
			for _, layer := range w.chain[j] {
				if below := w.prs[layer].Head; layer != j && below != "" && below != head && !w.queued(layer) {
					above[below] = append(above[below], head)
				}
			}
		}
		if probe.found {
			bears[head] = true
		}
	}
	var next []string
	for head := range bears {
		next = append(next, head)
	}
	for len(next) > 0 {
		below := next[len(next)-1]
		next = next[:len(next)-1]
		for _, head := range above[below] {
			if !bears[head] {
				bears[head] = true
				next = append(next, head)
			}
		}
	}
	barren := make(map[string]bool, len(w.atHead))
	for head := range w.atHead {
		if !bears[head] {
			barren[head] = true
		}
	}
	return barren
}

func (w *window) relevantFacts(x completionIndex, members []int, a Answers, waits, places bool) ([]replayFact, []bool) {
	facts, relevant := w.collectFacts(x, members, a, waits, places)
	if len(facts) > 0 && x.barren != nil {
		x.barren = nil
		facts, relevant = w.collectFacts(x, members, a, waits, places)
	}
	return facts, relevant
}

func (w *window) collectFacts(x completionIndex, members []int, a Answers, waits, places bool) ([]replayFact, []bool) {
	if others := slices.DeleteFunc(slices.Clone(members), w.settledDraft); len(others) > 0 {
		members = others
	}
	trackQueueWait := waits && x.incomplete
	c := &factCollector{w: w, x: x, a: a, ids: map[replayKey]int{}, seen: make([]bool, len(w.prs)), offers: make([]bool, len(w.prs))}
	visited := map[string]bool{}
	var addHead func(string)
	addBelow := func(i int) {
		for _, layer := range w.chain[i] {
			if head := w.prs[layer].Head; layer != i && head != "" && head != w.prs[i].Head && !w.queued(layer) {
				addHead(head)
			}
		}
	}
	addHead = func(head string) {
		if visited[head] || len(c.facts) > maxCompletionFacts || x.barren[head] {
			return
		}
		visited[head] = true
		for _, j := range w.atHead[head] {
			if w.settledDraft(j) {
				continue
			}
			c.addRun(j)
			addBelow(j)
		}
	}
	for _, i := range members {
		c.addRun(i)
		below := ""
		for _, layer := range w.chain[i] {
			head := w.prs[layer].Head
			for _, q := range x.open[landingChange{below, head}] {
				name := fmt.Sprintf("the conflict of #%d with #%d", w.prs[q.x].Number, w.prs[q.q].Number)
				c.add(replayKey{kind: replayConflict, name: name, question: q.key}, "", q.x)
			}
			below = head
		}
	}
	if w.s.QueueCap > 0 {
		for _, i := range members {
			visited[w.prs[i].Head] = true
		}
		for _, i := range members {
			addBelow(i)
		}
	}
	contends := x.underCap && slices.ContainsFunc(members, func(i int) bool { return x.viable[i] })
	if places && (trackQueueWait || contends) {
		for i, viable := range x.viable {
			switch {
			case slices.Contains(members, i):
			case viable && (trackQueueWait || w.capContends(x, members, i)):
				c.addRun(i)
				if head := w.prs[i].Head; head != "" {
					addHead(head)
				}
			case !viable && x.firstSeats[i] && StateUnread(w.prs[i]):
				c.addPR(i)
				if r := w.unreadLayer[i]; r.Fact == UnreadState && w.readinessNeedsStack(i) && !w.stackFact(i) {
					c.add(replayKey{kind: replayState, name: r.Unread}, r.Cause, i)
				}
			}
		}
	}
	waitStands := waits && !slices.ContainsFunc(c.facts, w.endedStack)
	group := places && !trackQueueWait && contends
	skipUnplaced := group || trackQueueWait && waitStands && !slices.ContainsFunc(members, func(i int) bool {
		return slices.ContainsFunc(w.chain[i], func(layer int) bool { return layer != i && !w.queued(layer) })
	})
	var entering []int
	if places && w.s.QueueCap > 0 {
		if len(members) > 1 {
			for _, i := range members {
				if !w.recorded(w.prs[i].Number) {
					c.addQueue(i)
				}
			}
		}
		if contends || x.underCap && slices.ContainsFunc(members, func(i int) bool { return x.firstSeats[i] }) {
			for i := range w.prs {
				if !slices.Contains(members, i) && !w.recorded(w.prs[i].Number) && !(skipUnplaced && slices.Contains(x.unplaced, i)) {
					if !(w.prs[i].Draft && !w.prs[i].Queued) && w.subject(i) && w.onItsWayIn(i) && !w.strictQueueUnread[i] && w.queueFact(i) {
						entering = append(entering, i)
					} else {
						c.addQueue(i)
					}
				}
			}
		}
	}
	var grouped []int
	for _, q := range x.unplaced {
		if _, known := c.ids[replayKey{kind: replayQueue, name: queueFactName(w.prs[q].Number)}]; known {
			continue
		}
		switch {
		case slices.ContainsFunc(members, func(i int) bool { return w.movesWithPlace(i, q) }):
			c.addQueue(q)
		case !group:
		case slices.ContainsFunc(members, func(i int) bool {
			return slices.ContainsFunc(w.chain[i], func(layer int) bool { return slices.Contains(x.lenders[layer], q) })
		}):
			c.addQueue(q)
		default:
			grouped = append(grouped, q)
		}
	}
	if len(grouped) > 0 {
		p := &w.prs[grouped[0]]
		key := replayKey{kind: replayQueue, name: queueFactName(p.Number)}
		c.ids[key] = len(c.facts)
		c.facts = append(c.facts, replayFact{key: key, cause: p.UnreadCauses[UnreadQueue], pull: p.Number, members: grouped})
	}
	for _, i := range entering {
		p := &w.prs[i]
		name := queueFactName(p.Number)
		if _, known := c.ids[replayKey{kind: replayQueue, name: name}]; known {
			continue
		}
		switch {
		case w.mayShareRun(members, c.facts, c.seen, i):
			c.addQueue(i)
		case !waitStands:
			c.add(replayKey{kind: replayEntry, name: name}, p.UnreadCauses[UnreadQueue], i)
		}
	}
	facts := c.facts
	for i := range facts {
		slices.Sort(facts[i].members)
	}
	slices.SortFunc(facts, func(a, b replayFact) int {
		x, y := a.key, b.key
		return cmp.Or(cmp.Compare(x.kind, y.kind), cmp.Compare(x.name, y.name),
			cmp.Compare(x.question.Below, y.question.Below), cmp.Compare(x.question.Head, y.question.Head),
			cmp.Compare(x.question.Protected, y.question.Protected))
	})
	return facts, c.seen
}

func (w *window) world(facts []replayFact, values []int, ranks []DeliveryRank, rankValues []DeliveryRank, stacks [][]StackPlace, a Answers) (*window, Answers) {
	v := *w
	v.readiness = slices.Clone(w.readiness)
	// The world shares w's pull requests until a fact changes one (pr), so a world of answers,
	// offers or readiness alone copies none, unless a reading makes a pull request a draft or no draft.
	copiedPrs := false
	pr := func(i int) *PullRequest {
		if !copiedPrs {
			v.prs, copiedPrs = slices.Clone(w.prs), true
		}
		return &v.prs[i]
	}
	if len(ranks) > 0 {
		for i := range v.prs {
			pr(i).Rank = ranks[i]
		}
	}
	var copiedQueue, copiedOffers, copiedAnswers, copiedReads bool
	var replayedReadiness map[int]bool
	var byHeadRef map[string]int
	var entered, placedAt []int
	for k, fact := range facts {
		if fact.key.kind != replayQueue && (fact.key.kind != replayEntry || values[k] == 0) {
			continue
		}
		for _, i := range fact.members {
			p := pr(i)
			placedAt = append(placedAt, i)
			p.Queued = values[k] != 0
			p.QueueHead = ""
			p.Unread = slices.DeleteFunc(slices.Clone(p.Unread), func(s string) bool { return s == UnreadQueue })
			if p.Queued {
				v.readiness[i] = Readiness{Ready: true, Basis: "queued"}
				if !v.recorded(p.Number) {
					entered = append(entered, i)
				}
			} else if w.strictQueueUnread[i] || w.readiness[i].Fact == UnreadQueue {
				base := v.bases[p.BaseRef]
				r := GitHubAdmission(*p, base, v.s.Producer, v.s.Admission)
				if awaitsAnswer(r) {
					r = GitHubAdmission(p.withBestAnswers(r), base, v.s.Producer, v.s.Admission)
				}
				v.readiness[i] = r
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
				if replayedReadiness == nil {
					replayedReadiness = map[int]bool{}
				}
				replayedReadiness[i] = true
				if QueuePlaceUnread(w.prs[i]) && !QueuePlaceUnread(v.prs[i]) {
					base := v.bases[v.prs[i].BaseRef]
					if r := GitHubAdmission(v.prs[i], base, w.s.Producer, w.s.Admission); !r.Ready && r.Unread == "" {
						v.readiness[i] = r
						continue
					}
				}
				r := value
				if fact.key.kind == replayState {
					if value == 0 {
						pr(i).Draft = true
						v.readiness[i] = Readiness{}
						continue
					}
					r--
				}
				v.readiness[i] = Readiness{Ready: r != 0}
				if r != 0 && w.prs[i].Draft && w.unreadLayer[i].Fact == UnreadState {
					pr(i).Draft = false
				}
			case replayRank:
				pr(i).Rank = rankValues[value]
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
				p := pr(i)
				p.StackKnown, p.Stack = true, nil
				if value != 0 {
					p.Stack = &stacks[k][value-1]
				}
				p.Unread = slices.DeleteFunc(slices.Clone(p.Unread), func(s string) bool { return s == UnreadStack })
				v.trunk[i], v.trunkKnown[i] = trunkOf(*p, v.s.DefaultBranch)
				if w.queued(i) && v.s.DefaultBranch != "" {
					v.trunk[i], v.trunkKnown[i] = v.s.DefaultBranch, true
				}
				v.chain[i], v.reach[i] = v.walk(i, byHeadRef)
				if w.readinessNeedsStack(i) && !v.queued(i) {
					if !copiedReads {
						v.unreadLayer, v.strictQueueUnread, v.running = slices.Clone(w.unreadLayer), slices.Clone(w.strictQueueUnread), slices.Clone(w.running)
						copiedReads = true
					}
					replayed := v.readiness[i]
					v.readFacts(i)
					if replayedReadiness[i] {
						v.readiness[i] = replayed
					}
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
	copiedPlaced := false
	for _, i := range placedAt {
		if v.unreadLayer[i].Fact != UnreadQueue || v.queued(i) {
			continue
		}
		if !copiedPlaced {
			v.placed, copiedPlaced = map[int]Readiness{}, true
		}
		p := v.prs[i]
		_, v.placed[i] = v.readLayer(&p, WindowReadiness(p, v.bases[p.BaseRef], v.s.Producer, v.s.Admission))
	}
	v.refreshRanks()
	return &v, a
}

func (w *window) stackCompletions(facts []replayFact, relevant []bool) [][]StackPlace {
	stacks := make([][]StackPlace, len(facts))
	if !slices.ContainsFunc(facts, func(f replayFact) bool { return f.key.kind == replayStack }) {
		return stacks
	}
	var read []StackPlace
	seen := make(map[StackPlace]bool)
	for i, needed := range relevant {
		if stack, ok := w.nativeStack(i); needed && ok && stack.Trunk == w.s.DefaultBranch && !seen[stack] {
			seen[stack] = true
			read = append(read, stack)
		}
	}
	count := 0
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

func (w *window) endedStack(f replayFact) bool {
	return f.key.kind == replayStack && len(f.members) == 1 && w.prs[f.members[0]].StackUnreadEnded
}

func (w *window) staleStackWorlds(i int, inputs []replayFact, worlds []replayWorld, verdictIn func(replayWorld) (judgement, bool)) []replayWorld {
	if len(worlds) == 0 {
		return worlds
	}
	var stale [maxCompletionFacts]bool
	masked := false
	for k, f := range inputs {
		if w.endedStack(f) && !w.ownStackLayer(i, f.members[0]) {
			stale[k], masked = true, true
		}
	}
	if !masked {
		return worlds
	}
	atDefault := func(choices [maxCompletionFacts]int) [maxCompletionFacts]int {
		for k, on := range stale {
			if on {
				choices[k] = 0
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

func (w *window) ownStackLayer(i, l int) bool {
	return i == l || w.prs[i].Head == w.prs[l].Head || slices.Contains(w.chain[l], i) || slices.Contains(w.chain[i], l)
}

func (w *window) eachCompletion(facts []replayFact, stacks [][]StackPlace, relevant []bool, a Answers, limit int, visit func(*window, Answers, [maxCompletionFacts]int)) bool {
	if len(facts) > maxCompletionFacts {
		return false
	}
	var width [maxCompletionFacts]int
	product := 1
	rankCount := 0
	for i, f := range facts {
		switch f.key.kind {
		case replayRank:
			rankCount++
			continue
		case replayState:
			width[i] = 3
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
			if head := w.prs[i].Head; head != "" {
				for _, m := range w.atHead[head] {
					changed[m] = true
				}
			}
		}
	}
	lower := slices.Clone(changed)
	for u := range w.prs {
		for k := range w.reach[u] {
			if k != u && lower[k] {
				changed[u] = true
				break
			}
		}
	}
	touched := func(i int) bool {
		return changed[i] || slices.ContainsFunc(x.lenders[i], func(l int) bool { return changed[l] }) ||
			slices.ContainsFunc(w.sources[i].holds, func(s int) bool { return changed[s] })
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
	stacks := w.stackCompletions(inputs, relevant)
	if !local {
		hasRank := slices.ContainsFunc(inputs, func(f replayFact) bool { return f.key.kind == replayRank })
		for _, entry := range cache[key] {
			if (!hasRank || slices.Equal(relevant, entry.relevant)) && slices.EqualFunc(stacks, entry.stacks, slices.Equal[[]StackPlace]) &&
				slices.EqualFunc(inputs, entry.inputs, func(a, b replayFact) bool {
					return slices.Equal(a.members, b.members)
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
	judged := 0
	limit := maxCompletionWorlds
	if w.replayed >= replayBudget {
		limit = baseCompletionWorlds
	}
	w.eachCompletion(inputs, stacks, relevant, a, limit, func(v *window, answers Answers, values [maxCompletionFacts]int) {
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
				judged += len(members)
			}
		} else {
			heads = v.judgeHeads(answers, conflicts, reuse)
			judged += len(v.prs)
		}
		admissions := v.admit(heads)
		worlds = append(worlds, replayWorld{values, heads, admissions})
	})
	w.replayed += judged
	if !local {
		cache[key] = append(cache[key], replaySet{inputs, relevant, stacks, worlds})
	}
	return worlds
}

func (w *window) differingReplayFacts(inputs []replayFact, worlds []replayWorld, differ func(m, n int) bool) facts {
	unread := w.decidingReplayFacts(inputs, worlds, differ)
	if len(unread.names) == 0 {
		for _, f := range inputs {
			w.nameReplayFact(&unread, f)
		}
		slices.SortFunc(unread.names, compareFacts)
	}
	return unread
}

func (w *window) decidingReplayFacts(inputs []replayFact, worlds []replayWorld, differ func(m, n int) bool) facts {
	var unread facts
	for k, f := range inputs {
		decides := false
		for m, world := range worlds {
			left := world.choices
			left[k] = 0
			for n, other := range worlds[:m] {
				right := other.choices
				right[k] = 0
				if left == right && differ(m, n) {
					decides = true
					break
				}
			}
		}
		if decides {
			w.nameReplayFact(&unread, f)
		}
	}
	slices.SortFunc(unread.names, compareFacts)
	return unread
}

func (w *window) nameReplayFact(unread *facts, f replayFact) {
	if f.key.kind != replayQueue {
		unread.add(f.key.name, f.cause, f.pull)
		return
	}
	for _, i := range f.members {
		p := &w.prs[i]
		unread.add(queueFactName(p.Number), p.UnreadCauses[UnreadQueue], p.Number)
	}
}

func sameNames(a, b []string) bool {
	return len(a) == len(b) && !slices.ContainsFunc(a, func(name string) bool { return !slices.Contains(b, name) })
}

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

func (w *window) mayHoldOnceUndrafted(q int) bool {
	p := w.prs[q]
	return p.Draft && StateUnread(p) && w.unreadLayer[q].Unread != "" && w.mayLandOnDefault(q)
}

func (w *window) ownQueueFact(i int, original judgement, inputs []replayFact) int {
	if !w.onItsWayIn(i) || w.strictQueueUnread[i] || original.kind == ConflictsWithBase {
		return -1
	}
	return slices.IndexFunc(inputs, func(f replayFact) bool { return f.key.kind == replayQueue && slices.Contains(f.members, i) })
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

func namedHolders(j judgement) []int {
	var numbers []int
	for _, fact := range j.unread.names {
		if n, asked := j.asked[fact]; asked && !slices.Contains(numbers, n) {
			numbers = append(numbers, n)
		}
	}
	return numbers
}

func (w *window) samePeerReads(i int, original judgement, unread facts, inputs []replayFact) bool {
	if !original.peerReadOnly && (original.kind != Free || !w.canDeferPeerRead(i)) || len(unread.names) == 0 {
		return false
	}
	for _, name := range unread.names {
		if slices.Contains(original.unread.names, name) {
			continue
		}
		if !slices.ContainsFunc(inputs, func(f replayFact) bool {
			if f.key.name != name || len(f.members) != 1 {
				return false
			}
			q := f.members[0]
			switch f.key.kind {
			case replayOffer:
				fact := w.unreadLayer[q].Unread
				return w.botUnread(q) == "" && (slices.Contains(original.unread.names, fact) ||
					w.mayHoldOnceUndrafted(q) && slices.Contains(unread.names, fact))
			case replayReady:
				return w.mayHoldOnceUndrafted(q)
			}
			return false
		}) {
			return false
		}
	}
	return true
}

func (w *window) replayIndex(a Answers) (x completionIndex, passIncomplete, unstable bool) {
	settled := map[landingChange]bool{}
	for key, answer := range a {
		if key.Base == w.s.BaseSHA && answered(answer) {
			settled[landingChange{key.Below, key.Head}] = true
		}
	}
	x = w.completionIndex()
	x.questions = slices.Clone(x.questions)
	for i, qs := range x.questions {
		x.questions[i] = slices.DeleteFunc(slices.Clone(qs), func(q question) bool {
			return a[q.key].Verdict == conflicts.VerdictClean
		})
	}
	for _, qs := range x.questions {
		for _, q := range qs {
			if q.noHead || answered(a[q.key]) {
				continue
			}
			passIncomplete = true
			if staleStack(a[q.key]) {
				continue
			}
			if x.open == nil {
				x.open = make(map[landingChange][]question)
			}
			landing := landingChange{q.key.Below, q.key.Head}
			if !settled[landing] && !slices.ContainsFunc(x.open[landing], func(o question) bool { return o.key == q.key }) {
				x.open[landing] = append(x.open[landing], q)
			}
		}
	}
	x.incomplete = passIncomplete
	for i := range w.prs {
		unstable = unstable || w.unstable(i)
	}
	if w.s.QueueCap > 0 && (passIncomplete || unstable) {
		x.barren = w.barrenHeads(x, a)
	}
	return x, passIncomplete, unstable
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
	x, passIncomplete, unstable := w.replayIndex(a)
	cache := make(map[[maxCompletionFacts]replayKey][]replaySet)
	byNumber := make(map[int]Admission, len(admissions))
	for _, c := range admissions {
		byNumber[c.Number] = c
	}
	for k := range judged {
		if !passIncomplete && !unstable {
			break
		}
		h := &judged[k]
		if h.queued >= 0 || h.kept {
			continue
		}
		waits := false
		for m := range h.members {
			waits = waits || h.at(m).kind == WaitsForCap
		}
		inputs, relevant := w.relevantFacts(x, h.members, a, waits, !w.queueEntryHolds(*h))
		if len(inputs) == 0 {
			continue
		}
		worlds := w.replayWorlds(cache, inputs, relevant, a, base, x, raw, h.head)
		for m, i := range h.members {
			if h.judged[m].unanswered || w.readiness[i].Fact == UnreadChecks && h.judged[m].kind == NotJudged {
				continue
			}
			var subjectFacts facts
			needsStack := w.readinessNeedsStack(i)
			unreadHead := w.readiness[i].Fact == UnreadState && !needsStack
			followsTops := w.draft(i) && len(h.tops) > 0
			if !w.strictQueueUnread[i] && !followsTops {
				w.addUnreadRanks(&subjectFacts, []int{i}, false)
				if !needsStack {
					subjectFacts.add(w.readiness[i].Unread, w.readiness[i].Cause, w.prs[i].Number)
				}
			}
			if w.stackFact(i) && (!w.trunkKnown[i] || w.stackUnread(i)) && !followsTops {
				p := &w.prs[i]
				subjectFacts.add(fmt.Sprintf("the stack of #%d", p.Number), p.UnreadCauses[UnreadStack], p.Number)
			}
			n := w.prs[i].Number
			own := w.ownQueueFact(i, h.judged[m], inputs)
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
				if own >= 0 && verdict.kind == WaitsForCap {
					verdict = judgement{kind: Free}
				}
				waitNeedsHead := unreadHead && (verdict.kind == WaitsForCap || verdict.kind == WaitsForLayer)
				if len(subjectFacts.names) > 0 && (verdict.kind == Free || verdict.kind == ConflictsWithBase || waitNeedsHead) {
					verdict = judgement{kind: NotJudged, unread: subjectFacts, subjectUnread: true}
				}
				return verdict, true
			}
			worlds := w.staleStackWorlds(i, inputs, worlds, verdictIn)
			if own >= 0 {
				worlds = slices.DeleteFunc(slices.Clone(worlds), func(world replayWorld) bool { return world.choices[own] != 0 })
			}
			var classes [maxCompletionWorlds]VerdictKind
			var held, named [maxCompletionWorlds][]int
			var asks [maxCompletionWorlds]map[string]int
			var unreadIn [maxCompletionWorlds][]string
			var waiting []judgement
			var first judgement
			agree := len(worlds) > 0
			for k, world := range worlds {
				classes[k] = -1
				if verdict, ok := verdictIn(world); ok {
					held[k] = holderNumbers(verdict)
					named[k] = namedHolders(verdict)
					asks[k] = verdict.asked
					unreadIn[k] = verdict.unread.names
					classes[k] = completionClass(verdict.kind)
					if verdict.kind == NotJudged {
						waiting = append(waiting, verdict)
					}
					if k == 0 {
						first = verdict
						if first.kind == Queued {
							first.kind = Free
						}
					} else if !sameCompletionWait(first, verdict, passIncomplete) {
						agree = false
					}
				}
				agree = agree && classes[k] >= 0 && classes[k] == classes[0]
			}
			namedInAWorld := func(name string) bool {
				for k := range worlds {
					if classes[k] < 0 || classes[k] == NotJudged && slices.Contains(unreadIn[k], name) {
						return true
					}
				}
				return len(worlds) == 0
			}
			differ := func(m, n int) bool {
				return classes[m] != classes[n] || classes[m] == NotJudged && !sameNames(unreadIn[m], unreadIn[n])
			}
			if replayTrace != nil {
				replayTrace(fmt.Sprintf("pr=%d agree=%v original kind=%d unread=%v asked=%v", n, agree, h.judged[m].kind, h.judged[m].unread.names, h.judged[m].asked))
				for k, f := range inputs {
					replayTrace(fmt.Sprintf("input %d kind=%d %q members=%v pull=%d", k, f.key.kind, f.key.name, f.members, f.pull))
				}
				for k, world := range worlds {
					replayTrace(fmt.Sprintf("world %d choices=%v class=%d unread=%v asks=%v", k, world.choices[:min(len(inputs), maxCompletionFacts)], classes[k], unreadIn[k], asks[k]))
				}
			}
			if !agree {
				unread := w.differingReplayFacts(inputs, worlds, differ)
				original := h.judged[m]
				asked := original.asked
				if len(worlds) > 0 {
					asked = w.replayAsked(x, i, inputs, worlds, unread, held[:len(worlds)], named[:len(worlds)])
				}
				// A fact the replay did not try stays named where a world it tried still waits on
				// it, also where only such a world notes it, and where it tried nothing at all (more
				// inputs than maxCompletionFacts).
				asked = w.keepUntried(append([]judgement{original}, waiting...), inputs, namedInAWorld, &unread, asked)
				slices.SortFunc(unread.names, compareFacts)
				h.judged[m] = judgement{kind: NotJudged, unread: unread, asked: asked,
					peerReadOnly:     w.samePeerReads(i, original, unread, inputs),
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
				sameCompletionWait(h.judged[m], first, passIncomplete) &&
				(!exists || original.Kind == first.kind || own >= 0) {
				continue
			}
			original := h.judged[m]
			first.asked = mergeAsked(nil, first.asked)
			for _, asked := range asks[1:len(worlds)] {
				first.asked = w.mergeOwnAsked(first.asked, asked)
			}
			first.asked = w.mergeOwnAsked(first.asked, original.asked)
			if first.kind == NotJudged {
				unread := first.unread.clone()
				first.asked = w.keepUntried(append([]judgement{original}, waiting...), inputs, namedInAWorld, &unread, first.asked)
				if deciding := w.decidingReplayFacts(inputs, worlds, differ); len(deciding.names) > 0 {
					first.asked = mergeAsked(first.asked, w.replayAsked(x, i, inputs, worlds, deciding, held[:len(worlds)], named[:len(worlds)]))
					unread.merge(deciding)
				}
				if len(unread.names) > len(first.unread.names) {
					slices.SortFunc(unread.names, compareFacts)
				}
				first.unread = unread
			}
			first.peerReadOnly = first.kind == NotJudged && w.samePeerReads(i, original, first.unread, inputs)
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

func sameCompletionWait(a, b judgement, exact bool) bool {
	switch {
	case a.kind == WaitsForLayer || b.kind == WaitsForLayer:
		return a.kind == b.kind && a.lowerLayer == b.lowerLayer
	case exact && a.kind == WaitsForCap:
		x, y := a.wait, b.wait
		return x.Length == y.Length && x.Cap == y.Cap && x.Above == y.Above && x.Given == y.Given &&
			x.Needed == y.Needed && slices.Equal(x.Taken, y.Taken)
	default:
		return true
	}
}

var replayTrace func(string)

func (w *window) keepUntried(from []judgement, inputs []replayFact, named func(string) bool, unread *facts, asked map[string]int) map[string]int {
	for _, j := range from {
		for _, name := range j.unread.names {
			number, possible := j.asked[name]
			if q := w.byNumber(number); possible && q >= 0 && w.untried(q, name) && named(name) &&
				!slices.ContainsFunc(inputs, func(f replayFact) bool { return f.key.name == name }) {
				asked = recordAsked(asked, number, name)
				note := j.unread.notes[name]
				unread.add(name, note.cause, note.pull)
			}
		}
	}
	return asked
}

func (w *window) untried(q int, fact string) bool {
	if w.prs[q].Head == "" || (w.draftUnread(q) || w.memberDraftUnread(q)) && fact == w.unreadLayer[q].Unread {
		return true
	}
	for k := range w.reach[q] {
		if w.olderQueueFact(k, fact) {
			return true
		}
	}
	return false
}

func (w *window) olderQueueFact(k int, fact string) bool {
	p := &w.prs[k]
	return fact == queueFactName(p.Number) && p.QueueHead != "" && p.QueueHead != p.Head
}

func (w *window) queueEntryHolds(h headJudgement) bool {
	for m := range h.members {
		if j := h.judged[m]; j.kind != Held || !slices.ContainsFunc(j.holders, func(holder Holder) bool {
			q := w.byNumber(holder.Number)
			return q >= 0 && w.queued(q) && w.holder(q)
		}) {
			return false
		}
	}
	return len(h.members) > 0
}
