package mergewindow

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
)

func (w *window) readinessMayRead(i int) bool {
	p := &w.prs[i]
	_, indexed := w.bases[p.BaseRef]
	return indexed || StateUnread(*p)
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

func (w *window) stackedReadiness(i int) Readiness {
	p := w.prs[i]
	p.Unread = slices.DeleteFunc(slices.Clone(p.Unread), func(s string) bool { return s == UnreadStack })
	p.Stack, p.StackKnown = &StackPlace{Trunk: w.s.DefaultBranch}, true
	return w.bestAnswersLayer(p, WindowReadiness(p, w.bases[p.BaseRef], w.s.Producer, w.s.Admission))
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
	w.factReads++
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
	if r.Unread != "" && r.Fact != UnreadQueue && !w.queued(i) && (!w.memberDraftUnread(i) || w.s.QueueCap > 0) && w.readinessMayRead(i) && !w.staleStackAnswer(i, r) {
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
	if offer == "" && w.s.Bot != nil && !staleStackFact(w.unreadLayer[i]) && (w.unreadLayer[i].Unread != "" && w.mayLendUnreadRank(i) && w.takeMayMatter(i) || w.mayTakeOnceStacked(i)) &&
		!w.botLeavesOut(i) {
		if take, read := w.s.Bot.Takes[p.Number]; !read || take.Unread != "" {
			offer = botTakeFact(p.Number)
		}
	}
	if offer != "" {
		c.add(replayKey{kind: replayOffer, name: offer}, "", i)
	}
	if take, _ := w.botTake(i); take.Unread == "" && offer == "" {
		return
	}
	for _, k := range slices.Sorted(maps.Keys(w.reach[i])) {
		if k == i {
			continue
		}
		switch fact, wait := w.lowerTake(k); wait {
		case lowerAnswer:
			c.add(replayKey{kind: replayOffer, name: fact}, "", k)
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
