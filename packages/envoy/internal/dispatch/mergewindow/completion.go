package mergewindow

import (
	"cmp"
	"fmt"
	"maps"
	"slices"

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
	replayStack
	replayConflict
	replayRules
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
	open       map[landingChange][]question
	barren     map[string]bool
}

func (w *window) stackFact(i int) bool {
	return w.s.QueueCap > 0 && w.chain[i] != nil && (!w.trunkKnown[i] || slices.Contains(w.prs[i].Unread, UnreadStack))
}

func (w *window) settledDraft(i int) bool {
	return w.draft(i) && !slices.Contains(w.prs[i].Unread, UnreadState)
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

func queueFact(number int) string {
	return fmt.Sprintf("the queue of #%d", number)
}

// completionIndex shares one index between subjectSets and evaluateCompletions.
// evaluateCompletions filters a copy of its questions.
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
	var places int
	for i, p := range w.prs {
		if w.mayLandOnDefault(i) && !p.Draft && !w.queued(i) && mayJudge(i) && w.chain[i] != nil &&
			!slices.ContainsFunc(w.chain[i], func(j int) bool { return !mayJudge(j) }) {
			x.viable[i] = true
		}
		if w.subject(i) && !w.draft(i) && !w.queued(i) && !w.recorded(p.Number) {
			x.firstSeats[i] = slices.ContainsFunc(w.atHead[p.Head], func(j int) bool {
				return w.subject(j) && (w.queued(j) || w.onItsWayIn(j) || w.keptAsRecorded(j))
			})
			if x.viable[i] || x.firstSeats[i] {
				places++
			}
		}
		if w.unplacedQueue(i) {
			x.unplaced = append(x.unplaced, i)
		}
		if !w.queued(i) && (w.readyOnDefault(i) || w.mayLendUnreadRank(i) || w.stackFact(i) && mayJudge(i) && !w.settledDraft(i)) {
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
	var seen map[peerQuestion]bool
	for i := range w.prs {
		if !w.subject(i) || w.queued(i) || w.chain[i] == nil || !w.trunkKnown[i] && !w.stackFact(i) {
			continue
		}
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
		below := ""
		for _, layer := range w.chain[i] {
			for q, p := range w.prs {
				if !moves && !mutable[q] || p.Head == "" || !w.pairs(i, layer, q) || !w.mayLandOnDefault(q) ||
					w.inFlight(i) && !w.inFlight(q) || p.Draft && !slices.Contains(p.Unread, UnreadState) {
					continue
				}
				if !w.peer[q] && w.unreadLayer[q].Unread == "" && !w.stackFact(q) {
					continue
				}
				if !stacksMove && !w.inFlight(q) && !w.couldRankAbove(i, q, stackedOn[q]) {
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
		if w.settledDraft(sibling) {
			continue
		}
		aboveOrTied := func(j int) bool {
			return !w.prs[j].Rank.Known || CompareRank(w.prs[j].Rank, w.prs[i].Rank) != Below
		}
		if aboveOrTied(sibling) || slices.ContainsFunc(x.lenders[sibling], aboveOrTied) || slices.ContainsFunc(w.sources[sibling].holds, aboveOrTied) {
			return true
		}
	}
	return false
}

type factCollector struct {
	w     *window
	x     completionIndex
	a     Answers
	facts []replayFact
	ids   map[replayKey]int
	seen  []bool
	found bool
}

func (c *factCollector) add(key replayKey, cause string, member int) {
	c.found = true
	if c.seen == nil {
		return
	}
	if k, ok := c.ids[key]; ok {
		if !slices.Contains(c.facts[k].members, member) {
			c.facts[k].members = append(c.facts[k].members, member)
		}
		return
	}
	c.ids[key] = len(c.facts)
	c.facts = append(c.facts, replayFact{key: key, cause: cause, pull: c.w.prs[member].Number, members: []int{member}})
}

func (c *factCollector) addQueue(i int) {
	w, p := c.w, &c.w.prs[i]
	if w.trunkKnown[i] && QueuePlaceUnread(*p) && (p.QueueHead == "" || p.QueueHead == p.Head) {
		c.add(replayKey{kind: replayQueue, name: queueFact(p.Number)}, p.UnreadCauses[UnreadQueue], i)
	}
}

func (c *factCollector) addPR(i int) {
	if c.seen != nil {
		if c.seen[i] {
			return
		}
		c.seen[i] = true
	}
	w, p := c.w, &c.w.prs[i]
	if w.strictQueueUnread[i] {
		c.addQueue(i)
	}
	if r := w.unreadLayer[i]; r.Unread != "" && r.Fact != UnreadQueue && !w.readinessNeedsStack(i) {
		kind := replayReady
		if r.Fact == UnreadState && w.s.QueueCap > 0 && !p.Draft {
			kind = replayState
		}
		c.add(replayKey{kind: kind, name: r.Unread}, r.Cause, i)
	}
	if !p.Rank.Known {
		c.add(replayKey{kind: replayRank, name: UnreadRankFact(*p)}, "", i)
	}
	if w.stackFact(i) {
		name, cause, _ := w.stackFactOf(i)
		c.add(replayKey{kind: replayStack, name: name}, cause, w.stackOwner(i))
		if w.handWait[i] >= 0 && !w.queued(i) {
			c.add(replayKey{kind: replayRules, name: fmt.Sprintf("the effective rules for #%d", p.Number)}, "", i)
		}
	}
	offer := w.botUnread(i)
	if offer == "" && w.s.Bot != nil && w.unreadLayer[i].Unread != "" && w.mayLendUnreadRank(i) && !w.botLeavesOut(i) {
		if take, read := w.s.Bot.Takes[p.Number]; !read || take.Unread != "" {
			offer = fmt.Sprintf("whether the merge bot takes #%d", p.Number)
		}
	}
	if offer != "" {
		c.add(replayKey{kind: replayOffer, name: offer}, "", i)
	}
}

func (c *factCollector) addWithLenders(i int, own bool) {
	w := c.w
	c.addPR(i)
	for _, lender := range c.x.lenders[i] {
		if own && w.unreadLayer[lender].AwaitsGitHubStack {
			continue
		}
		c.addPR(lender)
		if w.s.QueueCap == 0 || w.queueAlone(lender) {
			c.addQueue(lender)
		}
	}
	for _, source := range w.sources[i].holds {
		if w.queued(source) {
			c.addPR(source)
		}
	}
}

func (c *factCollector) addRunRanks(i int, own bool) {
	w := c.w
	for _, layer := range w.chain[i] {
		c.addWithLenders(layer, own)
		if layer != i && (w.s.QueueCap == 0 || w.strictQueueUnread[layer]) {
			c.addQueue(layer)
		}
	}
}

func (c *factCollector) addRun(i int, own bool) {
	w := c.w
	c.addPR(i)
	if w.s.QueueCap == 0 || c.x.viable[i] {
		c.addRunRanks(i, own)
	}
	for _, q := range c.x.questions[i] {
		answer := c.a[q.key]
		if q.noHead || w.prs[q.q].Draft || staleStack(answer) {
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
		c.addRunRanks(i, own)
		c.addWithLenders(q.q, false)
	}
}

func (w *window) barrenHeads(x completionIndex, a Answers) map[string]bool {
	probe := &factCollector{w: w, x: x, a: a}
	bears := map[string]bool{}
	above := map[string][]string{}
	for head, members := range w.atHead {
		if head == "" {
			continue
		}
		probe.found = false
		for _, j := range members {
			if w.settledDraft(j) {
				continue
			}
			probe.addRun(j, false)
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

func (w *window) relevantFacts(x completionIndex, members []int, a Answers, trackQueueWait bool) ([]replayFact, []bool) {
	facts, relevant := w.collectFacts(x, members, a, trackQueueWait)
	if len(facts) > 0 && x.barren != nil {
		x.barren = nil
		facts, relevant = w.collectFacts(x, members, a, trackQueueWait)
	}
	return facts, relevant
}

func (w *window) collectFacts(x completionIndex, members []int, a Answers, trackQueueWait bool) ([]replayFact, []bool) {
	if others := slices.DeleteFunc(slices.Clone(members), w.settledDraft); len(others) > 0 {
		members = others
	}
	c := &factCollector{w: w, x: x, a: a, ids: map[replayKey]int{}, seen: make([]bool, len(w.prs))}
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
			c.addRun(j, false)
			addBelow(j)
		}
	}
	for _, i := range members {
		c.addRun(i, true)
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
	if trackQueueWait || x.underCap && slices.ContainsFunc(members, func(i int) bool { return x.viable[i] }) {
		for i, viable := range x.viable {
			if viable && !slices.Contains(members, i) && (trackQueueWait || w.capContends(x, members, i)) {
				c.addRun(i, false)
				if head := w.prs[i].Head; head != "" {
					addHead(head)
				}
			}
		}
	}
	group := !trackQueueWait && x.underCap && slices.ContainsFunc(members, func(i int) bool { return x.viable[i] })
	var places []int
	for _, q := range x.unplaced {
		if _, known := c.ids[replayKey{kind: replayQueue, name: queueFact(w.prs[q].Number)}]; known {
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
			places = append(places, q)
		}
	}
	if len(places) > 0 {
		p := &w.prs[places[0]]
		key := replayKey{kind: replayQueue, name: queueFact(p.Number)}
		c.ids[key] = len(c.facts)
		c.facts = append(c.facts, replayFact{key: key, cause: p.UnreadCauses[UnreadQueue], pull: p.Number, members: places})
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

func (w *window) world(facts []replayFact, values []int, ranks []DeliveryRank, rankValues []DeliveryRank, stacks []StackPlace, a Answers) (*window, Answers) {
	v := *w
	v.readiness = slices.Clone(w.readiness)
	// The world shares w's pull requests until a fact changes one (pr), so a world of answers,
	// readiness or offers alone copies none.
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
	var copiedQueue, copiedOffers, copiedAnswers bool
	var byHeadRef map[string]int
	for k, fact := range facts {
		if fact.key.kind != replayQueue {
			continue
		}
		for _, i := range fact.members {
			p := pr(i)
			p.Queued = values[k] != 0
			p.QueueHead = ""
			p.Unread = slices.DeleteFunc(slices.Clone(p.Unread), func(s string) bool { return s == UnreadQueue })
			if p.Queued {
				v.readiness[i] = Readiness{Ready: true, Basis: "queued"}
				if !v.recorded(p.Number) {
					if !copiedQueue {
						v.s.Queue, copiedQueue = slices.Clone(v.s.Queue), true
					}
					v.s.Queue = append(v.s.Queue, QueueEntry{Number: p.Number, Head: p.Head})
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
	var rules map[int]int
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
				if r != 0 && fact.key.kind == replayReady && w.unreadLayer[i].Fact == UnreadState {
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
			case replayRules:
				if rules == nil {
					rules = map[int]int{}
				}
				rules[i] = value
			case replayStack:
				if byHeadRef == nil {
					byHeadRef = layersByHeadRef(v.prs)
					v.trunk, v.trunkKnown = slices.Clone(w.trunk), slices.Clone(w.trunkKnown)
					v.chain, v.reach = slices.Clone(w.chain), slices.Clone(w.reach)
				}
				p := pr(i)
				p.StackKnown, p.Stack = true, nil
				if value != 0 {
					p.Stack = &stacks[value-1]
				}
				p.Unread = slices.DeleteFunc(slices.Clone(p.Unread), func(s string) bool { return s == UnreadStack })
				if w.readinessNeedsStack(i) && !v.queued(i) {
					v.readiness[i] = WindowReadiness(*p, v.bases[p.BaseRef], v.s.Producer, v.s.Admission)
				}
			}
		}
	}
	if byHeadRef != nil {
		v.handWait = setHandTrunks(v.prs, v.s.DefaultBranch)
		for i := range v.prs {
			p := &v.prs[i]
			v.trunk[i], v.trunkKnown[i] = v.trunkRead(i)
			v.chain[i], v.reach[i] = v.walk(i, byHeadRef)
			if p.HandTrunk != w.prs[i].HandTrunk && !v.queued(i) {
				v.readiness[i] = WindowReadiness(*p, v.bases[p.BaseRef], v.s.Producer, v.s.Admission)
				if value, ok := rules[i]; ok && v.readiness[i].Fact == UnreadReviewRules {
					v.readiness[i] = Readiness{Ready: value != 0}
				}
			}
		}
	}
	v.refreshRanks()
	return &v, a
}

func (w *window) stackCompletions(facts []replayFact, relevant []bool) []StackPlace {
	var stacks []StackPlace
	for i, needed := range relevant {
		if needed {
			if stack, read := w.nativeStack(i); read && stack.Trunk == w.s.DefaultBranch && !slices.Contains(stacks, stack) {
				stacks = append(stacks, stack)
			}
		}
	}
	var bases []string
	synthetic := 0
	for _, f := range facts {
		if f.key.kind != replayStack {
			continue
		}
		synthetic++
		stacks = append(stacks, StackPlace{Number: -synthetic, Trunk: w.s.DefaultBranch})
		for _, i := range f.members {
			if base := w.prs[i].BaseRef; base != "" && base != w.s.DefaultBranch && !slices.Contains(bases, base) {
				bases = append(bases, base)
			}
		}
	}
	for _, base := range bases {
		synthetic++
		stacks = append(stacks, StackPlace{Number: -synthetic, Trunk: base})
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
		stacks = w.stackCompletions(facts, relevant)
	}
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
	if !local {
		hasDomain := slices.ContainsFunc(inputs, func(f replayFact) bool {
			return f.key.kind == replayRank || f.key.kind == replayStack
		})
		for _, entry := range cache[key] {
			if (!hasDomain || slices.Equal(relevant, entry.relevant)) && slices.EqualFunc(inputs, entry.inputs, func(a, b replayFact) bool {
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

func (w *window) differingReplayFacts(inputs []replayFact, worlds []replayWorld, kinds []VerdictKind) facts {
	var unread facts
	name := func(f replayFact) {
		if f.key.kind != replayQueue {
			unread.add(f.key.name, f.cause, f.pull)
			return
		}
		for _, i := range f.members {
			p := &w.prs[i]
			unread.add(queueFact(p.Number), p.UnreadCauses[UnreadQueue], p.Number)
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

func (w *window) replayAsked(x completionIndex, i int, inputs []replayFact, worlds []replayWorld, held [][]int) map[string]int {
	var asked map[string]int
	for k, f := range inputs {
		if w.ownFact(x, i, f) {
			continue
		}
		owns := func(number int) bool {
			return slices.ContainsFunc(f.members, func(m int) bool { return w.prs[m].Number == number })
		}
		chosen := 0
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
					if q := w.byNumber(number); slices.Contains(held[n], number) || q < 0 || !w.mayHold(q) {
						continue
					}
					if chosen == 0 || owns(number) && !owns(chosen) || owns(number) == owns(chosen) && number < chosen {
						chosen = number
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
		trackQueueWait := false
		for m := range h.members {
			trackQueueWait = trackQueueWait || passIncomplete && h.at(m).kind == WaitsForCap
		}
		inputs, relevant := w.relevantFacts(x, h.members, a, trackQueueWait)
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
				subjectFacts.add(w.stackFactOf(i))
			}
			n := w.prs[i].Number
			var classes [maxCompletionWorlds]VerdictKind
			var held [maxCompletionWorlds][]int
			var first judgement
			agree := len(worlds) > 0
			for k, world := range worlds {
				pos := slices.IndexFunc(world.heads, func(j headJudgement) bool { return j.head == h.head })
				classes[k] = -1
				if pos >= 0 {
					wh := world.heads[pos]
					if j := slices.Index(wh.members, i); j >= 0 {
						verdict := wh.judged[j]
						waitNeedsHead := unreadHead && (verdict.kind == WaitsForCap || verdict.kind == WaitsForLayer)
						if len(subjectFacts.names) > 0 && (verdict.kind == Free || verdict.kind == ConflictsWithBase || waitNeedsHead) {
							verdict = judgement{kind: NotJudged, unread: subjectFacts, subjectUnread: true}
						}
						held[k] = holderNumbers(verdict)
						classes[k] = completionClass(verdict.kind)
						if k == 0 {
							first = verdict
							if first.kind == Queued {
								first.kind = Free
							}
						} else if !sameCompletionWait(first, verdict, passIncomplete) {
							agree = false
						}
					}
				}
				agree = agree && classes[k] >= 0 && classes[k] == classes[0]
			}
			if !agree {
				unread := w.differingReplayFacts(inputs, worlds, classes[:len(worlds)])
				original := h.judged[m]
				asked := original.asked
				if len(worlds) > 0 {
					asked = w.replayAsked(x, i, inputs, worlds, held[:len(worlds)])
					for _, name := range original.unread.names {
						number, possible := original.asked[name]
						if q := w.byNumber(number); possible && q >= 0 && w.untried(q, name) &&
							!slices.ContainsFunc(inputs, func(f replayFact) bool { return f.key.name == name }) {
							asked = recordAsked(asked, number, name)
							note := original.unread.notes[name]
							unread.add(name, note.cause, note.pull)
						}
					}
					slices.SortFunc(unread.names, compareFacts)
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
				sameCompletionWait(h.judged[m], first, passIncomplete) &&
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

func (w *window) untried(q int, fact string) bool {
	p := &w.prs[q]
	return p.Head == "" || fact == queueFact(p.Number) && p.QueueHead != "" && p.QueueHead != p.Head ||
		w.draftUnread(q) && fact == w.unreadLayer[q].Unread
}
