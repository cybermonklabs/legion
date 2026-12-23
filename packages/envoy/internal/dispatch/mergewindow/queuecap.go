package mergewindow

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

// QueueCaps is each repository's queue cap, by the repository's name as the window's repository
// list names it, read from the setting that sets the caps (ParseQueueCaps). A repository it does
// not name has no cap.
type QueueCaps map[string]int

// ParseQueueCaps reads the caps' setting, raw: comma-separated `owner/name=<cap>` entries, each
// owner/name trimmed and lowercased as repos, the window's repository list, names it, one of
// repos and named once, and each cap a whole number of at least 1. A blank raw names no cap. Any
// other entry is refused, naming it.
func ParseQueueCaps(raw string, repos []string) (QueueCaps, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	caps := QueueCaps{}
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		name, value, ok := strings.Cut(entry, "=")
		if !ok {
			return nil, fmt.Errorf("entry %q: want owner/name=<cap>", entry)
		}
		repo := strings.ToLower(strings.TrimSpace(name))
		limit, err := strconv.Atoi(strings.TrimSpace(value))
		switch {
		case err != nil || limit < 1:
			return nil, fmt.Errorf("entry %q: the cap must be a whole number of at least 1", entry)
		case !slices.Contains(repos, repo):
			return nil, fmt.Errorf("entry %q: %s is not one of the merge window's repositories", entry, repo)
		}
		if _, named := caps[repo]; named {
			return nil, fmt.Errorf("entry %q: %s is named twice", entry, repo)
		}
		caps[repo] = limit
	}
	return caps, nil
}

// Apply is s with its repository's cap only while its required checks name CheckRunName. It is
// the one place a cap enters a snapshot, so the evaluator and tail removal read the setting alike.
func (caps QueueCaps) Apply(s Snapshot) Snapshot {
	s.QueueCap = 0
	if slices.Contains(s.RequiredChecks, CheckRunName) {
		s.QueueCap = caps[s.Repo]
	}
	return s
}

// capCandidate is a head the queue cap ranks. Its subjects pass every other rule, or could
// pass in the hypothetical allocation (chooseCapWithPossible). Each takes a place if it passes.
// ready is whether one of them is ready; sources is the effective ranks of the
// ready ones, or of every one where none is ready, each place once; since is the earliest time a
// ready one became ready (zero where none, or no time recorded); number is the lowest number
// among them. below is the layers under them in their landing runs (chain), bottom first, at
// another head and not queued: GitHub queues a layer of a stack with every layer below it, and a
// layer enters only after those below it.
type capCandidate struct {
	head        int
	subjects    []int
	ready       bool
	sources     []int
	lenders     []int
	since       time.Time
	number      int
	below       []int
	unread      facts
	unreadRank  bool
	unreadSince bool
	firstSince  bool // This completion gives the candidate the earliest readiness time.
	firstSeat   bool // Shares a head with a member whose place is already charged.
}

// possibleCapMember is the policy filter for subjects a possible head could free.
func possibleCapMember(j judgement) bool {
	return j.kind == NotJudged
}

// candidate is head h as the cap ranks it. A held head cannot take a place.
func (w *window) candidate(k int, h headJudgement, possible bool, freed map[int]bool) (capCandidate, bool) {
	c := capCandidate{head: k}
	mayBeReady := func(i int) bool {
		return w.rankReady(i) || possible && w.unreadLayer[i].Unread != ""
	}
	for m, j := range h.judged {
		if j.kind == Held || j.kind == NotJudged && (!possible || !possibleCapMember(j)) {
			return capCandidate{}, false
		}
		if j.kind != Free && !possibleCapMember(j) {
			continue
		}
		if possible {
			c.unread.merge(j.unread)
		}
		i := h.members[m]
		if possible && (freed[i] || w.onItsWayIn(i) || w.recorded(w.prs[i].Number)) {
			continue // The recorded queue or taken already counts this member's place.
		}
		c.subjects = append(c.subjects, i)
		c.ready = c.ready || mayBeReady(i)
	}
	for _, i := range c.subjects {
		for _, x := range w.chain[i] {
			if x != i && w.prs[x].Head != h.head && !w.queued(x) && !slices.Contains(c.below, x) {
				c.below = append(c.below, x)
			}
		}
		ready := mayBeReady(i)
		c.unreadSince = c.unreadSince || possible && w.unreadLayer[i].Unread != ""
		if c.ready && !ready {
			continue
		}
		for _, s := range w.sources[i].holds {
			if !slices.Contains(c.sources, s) {
				c.sources = append(c.sources, s)
			}
		}
		for _, l := range w.sources[i].unreadLenders {
			if !slices.Contains(c.lenders, l) {
				c.lenders = append(c.lenders, l)
			}
		}
		if since := w.readiness[i].Since; ready && !since.IsZero() && (c.since.IsZero() || since.Before(c.since)) {
			c.since = since
		}
	}
	if len(c.subjects) > 0 {
		c.number = w.prs[c.subjects[0]].Number
	}
	return c, len(c.subjects) > 0
}

// onItsWayIn is whether subject i may be in the merge queue though no read says so: a move of it
// waits for a read of its queue place (QueuePlaceUnread), and the recorded queue does not name it, as
// after an enqueue the queue has not been read since. The cap keeps its verdict, since a failure
// would stand on a pull request GitHub may already hold in its queue. One the record names is
// keptAsRecorded.
func (w *window) onItsWayIn(i int) bool {
	return !w.queued(i) && QueuePlaceUnread(w.prs[i]) && !w.recorded(w.prs[i].Number)
}

// keptAsRecorded is whether, under a queue cap, subject i is a pull request the recorded queue
// names whose queue move waits for a read (QueuePlaceUnread): a dequeue or an ejection, a late delivery
// of an enqueue the read already found, or a re-enqueue after a push; a run is published at its
// head (Snapshot.Published); and the queue record and GitHub's facts are read. Its head keeps that
// run (kept) where the head's own verdict is one the cap alone decides.
func (w *window) keptAsRecorded(i int) bool {
	p := w.prs[i]
	return w.s.QueueCap > 0 && w.s.QueueUnread == "" && w.s.Unread == "" && !w.queued(i) &&
		QueuePlaceUnread(p) && w.recorded(p.Number) && slices.Contains(w.s.Published, p.Head)
}

// kept is whether head h keeps the run published there until the queue read answers: a subject
// at it is keptAsRecorded, and the head's own verdict is one the cap alone decides (headKind Free,
// never held or not judged). The cap then neither frees nor holds its subjects, and the kept
// pull request's entry counts against the cap as the record says. Otherwise the head gets the
// window's own verdict.
func (w *window) kept(h headJudgement) bool {
	return headKind(h) == Free && slices.ContainsFunc(h.members, w.keptAsRecorded)
}

// recorded is whether the recorded queue names pull request n.
func (w *window) recorded(n int) bool {
	return slices.ContainsFunc(w.s.Queue, func(e QueueEntry) bool { return e.Number == n })
}

// headKind is the verdict head h's check gives, as its title names it: Free where a subject at it
// is queued or none is held or not judged, else Held where one is held, else NotJudged.
func headKind(h headJudgement) VerdictKind {
	if h.queued >= 0 {
		return Free
	}
	kind := Free
	for _, j := range h.judged {
		switch j.kind {
		case Held:
			return Held
		case NotJudged:
			kind = NotJudged
		}
	}
	return kind
}

// admit is the queue cap, the window's last rule, applied to heads as every other rule judged
// them, and the admission list it answers. A pull request every other rule frees takes a place in
// the queue, and the queue has as many places as its cap leaves beside its entries, every entry
// counted: one a client put in against a held verdict, and one GitHub names no pull request for,
// too. Some places are taken first, since the cap cannot hold their checks: a pull request on its
// way into the queue (onItsWayIn) takes one and keeps its verdict, and so does each pull request
// every other rule frees at its head, while a pull request at the head of a queued one takes one
// whatever its verdict, since that head's check stays a success. Each of them is logged by its
// head's verdict (headKind). The cap judges no pull request at a head kept as published (kept),
// and every other one there that may ride that run takes a place; for the layers above them, each
// of them and each pull request kept as recorded is settled, as a queued one is. A head already
// Not judged can take a place only in a possible allocation (chooseCapWithPossible). If there
// is room for every candidate, including the possible ones, and no candidate is blocked by a
// lower layer, no rank is compared. While places are short, a candidate whose effective rank
// was not read is Not judged and takes no place in the actual allocation; other candidates
// take places in the order capOrder
// gives them, ready ones first, each a place for each pull request it frees, until one finds too
// few: it and every head after it wait for the cap. A head that takes more places than the cap
// takes them when it is first and the queue is empty, as a smaller head would find room there. A
// pull request that is not ready so takes no place a ready one needs, and holds no success that
// would let it in the moment it turns ready while a ready one waits. Under a cap, a layer of a
// stack is never freed while a layer below it (capCandidate.below) is neither queued nor freed in
// the same pass: where that layer is freed, it was freed earlier in the pass and took its own
// place; where it cannot be, the layer above waits for that layer, not for the cap (WaitsForLayer),
// even behind the head that found too few, and while the line still runs it holds no place and
// stops no one. Each wait for the cap names the queue's length and cap, the places taken first
// and the pull requests that take them, the places given to heads above it in this pass, and the
// places its head needs. A wait for the cap counts above it (CapWait.Above) each pull request that
// waits for the cap before it, and each layer that waits for layers below it that each wait for
// the cap or are so counted, since that layer takes a place right after them; a layer that waits
// for a layer below it that cannot be freed in this pass, or that is Not judged, takes no next
// place and is not counted. With a cap and the queue not read, the queue's length is not known,
// and every head is Not judged, naming the queue.
func (w *window) admit(heads []headJudgement) []Admission {
	var admissions []Admission
	var candidates []capCandidate
	var possible []capCandidate
	// freed is the places settled for the layers above them: each pull request the cap frees, each
	// kept as recorded, each charged a place at a head kept as published or at the head of one
	// queued or on its way in, and each on its way in whose own verdict is Free. One on its way in
	// whose own verdict is not Free is charged a place and is not settled.
	freed := map[int]bool{}
	var taken []int
	for k, h := range heads {
		if w.kept(h) {
			heads[k].kept = true
			for m, i := range h.members {
				switch {
				case w.keptAsRecorded(i):
					freed[i] = true
				case w.onItsWayIn(i) || h.judged[m].kind == Free:
					taken = append(taken, w.prs[i].Number)
					freed[i] = true
				}
			}
			continue
		}
		kind, fails := headKind(h), ""
		if kind != Free {
			fails = ", and its head's check fails on another pull request at it"
		}
		beforeMoving := len(taken)
		moving := -1
		for m, i := range h.members {
			if h.judged[m].kind == Queued || !w.onItsWayIn(i) {
				continue
			}
			taken = append(taken, w.prs[i].Number)
			if h.judged[m].kind == Free {
				freed[i] = true
				moving = i
				admissions = append(admissions, w.admission(i, h.head, kind, "it may already be in the merge queue: a move of it waits for a read of the queue, so it keeps its verdict"+fails))
			}
		}
		moves := len(taken) != beforeMoving
		addPossible := func() {
			if w.s.QueueCap == 0 || kind != NotJudged {
				return
			}
			c, ok := w.candidate(k, h, true, freed)
			if !ok {
				return
			}
			if moves {
				// A passing check at a moving head charges the rest of its members first,
				// regardless of their rank or whether there is room under the cap.
				c.firstSeat, c.below = true, nil
			}
			for m, i := range h.members {
				if h.judged[m].kind == Free && slices.Contains(c.subjects, i) {
					h.judged[m] = judgement{kind: NotJudged, unread: c.unread}
				}
			}
			possible = append(possible, c)
		}
		keeper, reason := -1, ""
		switch {
		case h.queued >= 0:
			keeper, reason = h.members[h.queued], "in the merge queue"
		case moving >= 0:
			keeper, reason = moving, "which may already be in the merge queue"
		default:
			if kind == Free {
				if c, ok := w.candidate(k, h, false, nil); ok {
					candidates = append(candidates, c)
				}
			}
			addPossible()
			continue
		}
		for m, i := range h.members {
			if h.judged[m].kind == Queued || w.onItsWayIn(i) || h.queued < 0 && h.judged[m].kind != Free {
				continue
			}
			taken = append(taken, w.prs[i].Number)
			freed[i] = true
			admissions = append(admissions, w.admission(i, h.head, kind,
				fmt.Sprintf("it shares its head with #%d, %s, whose check the queue cap cannot hold%s", w.prs[keeper].Number, reason, fails)))
		}
		addPossible()
	}
	length, limit := len(w.s.Queue), w.s.QueueCap
	initialFree := limit - length - len(taken)
	free := initialFree
	switch {
	case limit == 0:
		return w.admitAll(admissions, heads, candidates, judgement{kind: Free}, w.s.Repo+" has no queue cap")
	case w.s.QueueUnread != "":
		return w.admitAll(admissions, heads, candidates, judgement{kind: NotJudged, unread: factOf(w.s.QueueUnread, "")}, "not judged: "+w.s.QueueUnread+" not read")
	}
	blocked := w.blocked(candidates, freed)
	needed, total := 0, 0
	for k, c := range candidates {
		total += len(c.subjects)
		if blocked[k] < 0 {
			needed += len(c.subjects)
		}
	}
	possibleSeats := 0
	for _, c := range possible {
		possibleSeats += len(c.subjects)
	}
	if needed <= free && (len(possible) == 0 || needed == total && needed+possibleSeats <= free) {
		reason := fmt.Sprintf("the queue holds %s and its cap is %d: a place is free for each pull request every other rule frees", entriesText(length), limit)
		var waiting []Admission
		for k, c := range candidates {
			if blocked[k] < 0 {
				admissions = w.admitted(admissions, heads[c.head], c, Free, reason)
			} else {
				waiting = w.waitForLayer(waiting, heads[c.head], c, w.prs[blocked[k]].Number)
			}
		}
		return append(admissions, waiting...)
	}
	var known, unread []capCandidate
	for _, c := range candidates {
		if needed > free && slices.ContainsFunc(c.sources, func(s int) bool { return !w.prs[s].Rank.Known }) {
			w.addUnreadRanks(&c.unread, c.sources)
			unread = append(unread, c)
			// A rank the cap itself could not read can still claim a place in a completion.
			possible = append(possible, c)
		} else {
			known = append(known, c)
		}
	}
	var waiting []Admission
	record := func(c capCandidate, result capChoice) {
		f := result.unread
		switch result.kind {
		case NotJudged:
			w.judgeFree(heads[c.head], judgement{kind: NotJudged, unread: f})
			waiting = w.admitted(waiting, heads[c.head], c, NotJudged, "not ranked: "+strings.Join(f.names, "; ")+" not read")
		case WaitsForLayer:
			waiting = w.waitForLayer(waiting, heads[c.head], c, w.prs[result.lower].Number)
		case Free:
			admissions = w.admitted(admissions, heads[c.head], c, Free,
				fmt.Sprintf("the queue holds %s and its cap is %d, and a free place goes to it at its rank", entriesText(length), limit))
		case WaitsForCap:
			waiting = w.wait(waiting, heads[c.head], c, CapWait{
				Length: length, Cap: limit, Above: result.above, Taken: taken,
				Given: result.given, Needed: len(c.subjects),
			})
		}
	}
	if len(known) == 0 || len(possible) == 0 && !slices.ContainsFunc(known, func(c capCandidate) bool { return len(c.lenders) != 0 }) {
		w.chooseCap(known, freed, free, limit, record)
	} else {
		without, consensus := w.chooseCapWithPossible(known, possible, freed, free, limit)
		inOrder := make([]capCandidate, len(known))
		for _, c := range known {
			inOrder[without[c.head].position] = c
		}
		for _, c := range inOrder {
			record(c, consensus[c.head])
		}
	}
	admissions = append(admissions, waiting...)
	for _, c := range unread {
		f := c.unread
		w.judgeFree(heads[c.head], judgement{kind: NotJudged, unread: f})
		admissions = w.admitted(admissions, heads[c.head], c, NotJudged, "not ranked: "+strings.Join(f.names, "; ")+" not read")
	}
	return admissions
}

type capChoice struct {
	kind                VerdictKind
	lower, above, given int
	position            int
	unread              facts
}

// chooseCapWithPossible returns the allocation without unread facts and the agreed result
// after completing possible heads and rank loans together. A pass must stay a pass and a
// wait must stay a wait; an agreed wait keeps the first allocation's details.
func (w *window) chooseCapWithPossible(known, possible []capCandidate, freed map[int]bool, free, limit int) (without, consensus map[int]capChoice) {
	without = make(map[int]capChoice, len(known))
	w.chooseCap(known, maps.Clone(freed), free, limit, func(c capCandidate, result capChoice) {
		result.position = len(without)
		without[c.head] = result
	})
	consensus = maps.Clone(without)
	// A possible head cannot affect entry if its prerequisite places alone use up the room.
	viable := make([]capCandidate, 0, len(possible))
	blocked := w.blocked(slices.Concat(known, possible), freed)
	for k, c := range possible {
		if blocked[len(known)+k] >= 0 {
			continue
		}
		below := 0
		for _, x := range c.below {
			if !freed[x] {
				below++
			}
		}
		if below < free {
			viable = append(viable, c)
		}
	}
	lenders := w.capLoanLenders(known, viable, free)
	rankShift := len(viable) + len(lenders)
	if rankShift == 0 {
		return without, consensus
	}
	unknownRank := func(s int) bool { return !w.prs[s].Rank.Known }
	var ranks []int
	addRank := func(s int) {
		if unknownRank(s) && !slices.Contains(ranks, s) {
			ranks = append(ranks, s)
		}
	}
	for _, group := range [2][]capCandidate{known, viable} {
		for _, c := range group {
			if !c.firstSeat {
				for _, s := range c.sources {
					addRank(s)
				}
			}
		}
	}
	for _, s := range lenders {
		addRank(s)
	}
	unreadCount := rankShift + len(ranks)
	if unreadCount > maxUnreadLayers {
		var unread facts
		for _, c := range viable {
			unread.merge(c.unread)
		}
		for _, l := range lenders {
			unread.add(w.lenderFact(l))
		}
		w.addUnreadRanks(&unread, ranks)
		slices.SortFunc(unread.names, compareFacts)
		for head, before := range without {
			before.kind, before.unread = NotJudged, unread
			consensus[head] = before
		}
		return without, consensus
	}
	candidates := make([]capCandidate, 0, len(known)+len(viable))
	markUnread := func(head int, why ...facts) {
		decision := consensus[head]
		decision.kind = NotJudged
		for _, f := range why {
			decision.unread.merge(f)
		}
		consensus[head] = decision
	}
	allocate := func(cs []capCandidate) {
		var preceding facts
		w.chooseCap(cs, maps.Clone(freed), free, limit, func(c capCandidate, result capChoice) {
			if before, ok := without[c.head]; ok && (before.kind == Free) != (result.kind == Free) {
				markUnread(c.head, preceding, c.unread)
			}
			if result.kind != WaitsForLayer {
				preceding.merge(c.unread)
			}
		})
	}
	// A rank may reach several candidates through lending. All use the same choice for
	// that rank, independently of the choices for other ranks.
	allocateRanks := func(cs []capCandidate, highMask int) {
		if len(ranks) == 0 {
			allocate(cs)
			return
		}
		variant := slices.Clone(cs)
		for k, c := range cs {
			if c.firstSeat || !slices.ContainsFunc(c.sources, unknownRank) {
				continue
			}
			var f facts
			f.merge(c.unread)
			w.addUnreadRanks(&f, c.sources)
			variant[k].unread = f
			variant[k].unreadRank = slices.ContainsFunc(c.sources, func(s int) bool {
				i := slices.Index(ranks, s)
				return i >= 0 && highMask&(1<<i) != 0
			})
			if !variant[k].unreadRank {
				variant[k].sources = slices.DeleteFunc(slices.Clone(c.sources), unknownRank)
			}
		}
		allocate(variant)
	}
	var loanBuf [maxUnreadLayers]int
	for mask := range 1 << unreadCount {
		if mask == 0 && len(ranks) == 0 {
			continue // The allocation without any unread facts already ran.
		}
		loans := loanBuf[:0]
		for k, l := range lenders {
			if mask&(1<<(len(viable)+k)) != 0 {
				loans = append(loans, l)
			}
		}
		candidates = candidates[:0]
		add := func(c capCandidate) {
			ranks := w.borrowedRanks(c.sources, c.lenders, loans)
			if len(ranks) > len(c.sources) {
				var unread facts
				unread.merge(c.unread)
				for _, l := range ranks[len(c.sources):] {
					if !w.prs[l].Rank.Known || w.ranksAbove([]int{l}, c.sources, CompareRank) {
						unread.add(w.lenderFact(l))
					}
				}
				c.sources, c.unread = ranks, unread
			}
			candidates = append(candidates, c)
		}
		for _, c := range known {
			add(c)
		}
		for k, c := range viable {
			if mask&(1<<k) != 0 {
				add(c)
			}
		}
		var pendingTimes [maxUnreadLayers]int
		times := pendingTimes[:0]
		for k, c := range candidates {
			if c.unreadSince && !c.firstSeat {
				times = append(times, k)
			}
		}
		for when := range 1 << len(times) {
			for k, i := range times {
				candidates[i].firstSince = when&(1<<k) != 0
			}
			allocateRanks(candidates, mask>>rankShift)
		}
	}
	for _, decision := range consensus {
		slices.SortFunc(decision.unread.names, compareFacts)
	}
	return without, consensus
}

// chooseCap assigns the scarce places for one set of ranks. Each call owns freed.
func (w *window) chooseCap(candidates []capCandidate, freed map[int]bool, free, limit int, visit func(capCandidate, capChoice)) {
	if slices.ContainsFunc(candidates, func(c capCandidate) bool { return c.firstSeat }) {
		ranked := make([]capCandidate, 0, len(candidates))
		for _, c := range candidates {
			if !c.firstSeat {
				ranked = append(ranked, c)
				continue
			}
			free -= len(c.subjects)
			for _, i := range c.subjects {
				freed[i] = true
			}
			visit(c, capChoice{kind: Free})
		}
		candidates = ranked
	}
	initialFree := free
	stopped, above := false, 0
	counted := map[int]bool{}
	for _, c := range w.capOrder(candidates) {
		lower := slices.IndexFunc(c.below, func(x int) bool { return !freed[x] })
		switch {
		case lower >= 0:
			visit(c, capChoice{kind: WaitsForLayer, lower: c.below[lower]})
			// Count a waiting layer only where each lower layer has a place or is counted.
			if slices.ContainsFunc(c.below, func(x int) bool { return !freed[x] && !counted[x] }) {
				continue
			}
		case !stopped && (len(c.subjects) <= free || free == limit):
			free -= len(c.subjects)
			for _, i := range c.subjects {
				freed[i] = true
			}
			visit(c, capChoice{kind: Free})
			continue
		default:
			stopped = true
			visit(c, capChoice{kind: WaitsForCap, above: above, given: initialFree - free})
		}
		above += len(c.subjects)
		for _, i := range c.subjects {
			counted[i] = true
		}
	}
}

// capLoanLenders lists loans that can raise a candidate's rank. If there are no possible
// heads, an unchanged order also rules out a change to the allocation.
func (w *window) capLoanLenders(known, possible []capCandidate, free int) []int {
	if free <= 0 || len(known)+len(possible) < 2 {
		return nil
	}
	var lenders []int
	for _, candidates := range [2][]capCandidate{known, possible} {
		for _, c := range candidates {
			for _, l := range c.lenders {
				if !slices.Contains(lenders, l) && (!w.prs[l].Rank.Known || w.ranksAbove([]int{l}, c.sources, CompareRank)) {
					lenders = append(lenders, l)
				}
			}
		}
	}
	if len(possible) == 0 && len(lenders) != 0 && !w.capOrderCanChange(known, lenders) {
		return nil
	}
	return lenders
}

// If no later candidate can overtake an earlier one even at its highest possible rank,
// all rank completions give the same order. This avoids replaying unrelated loans.
func (w *window) capOrderCanChange(candidates []capCandidate, lenders []int) bool {
	order := w.capOrder(candidates)
	for k, c := range order {
		for _, l := range c.lenders {
			if !slices.Contains(lenders, l) {
				continue
			}
			rank := w.prs[l].Rank
			if !rank.Known {
				return true
			}
			for _, earlier := range order[:k] {
				if earlier.ready != c.ready {
					continue
				}
				if !slices.ContainsFunc(earlier.sources, func(s int) bool {
					order := CompareRank(w.prs[s].Rank, rank)
					return order == Above || order == Equal && !readyBefore(c, earlier)
				}) {
					return true
				}
			}
		}
	}
	return false
}

// blocked is, for each candidate, the place of a layer below it that can be neither queued nor
// freed in this pass, or -1: a layer freed already (freed), or one of a candidate not itself
// blocked, is no block. A block passes up a stack, so the answer is a fixed point.
func (w *window) blocked(candidates []capCandidate, freed map[int]bool) []int {
	blocked := make([]int, len(candidates))
	for k := range blocked {
		blocked[k] = -1
	}
	settled := func(x int) bool {
		for j, o := range candidates {
			if blocked[j] < 0 && slices.Contains(o.subjects, x) {
				return true
			}
		}
		return freed[x]
	}
	for changed := true; changed; {
		changed = false
		for k, c := range candidates {
			if blocked[k] < 0 {
				if x := slices.IndexFunc(c.below, func(x int) bool { return !settled(x) }); x >= 0 {
					blocked[k], changed = c.below[x], true
				}
			}
		}
	}
	return blocked
}

// wait judges candidate c's head as waiting for the queue cap on wait (WaitsForCap), and adds its
// pull requests to admissions with the reason their line gives.
func (w *window) wait(admissions []Admission, h headJudgement, c capCandidate, wait CapWait) []Admission {
	w.judgeFree(h, judgement{kind: WaitsForCap, wait: wait})
	return w.admitted(admissions, h, c, WaitsForCap, "waits for the queue cap: "+capWaitText(wait))
}

// waitForLayer judges candidate c's head as waiting for below, the number of a layer under it in
// its stack that is neither queued nor freed (WaitsForLayer), not for the queue cap, and adds its
// pull requests to admissions with the reason their line gives.
func (w *window) waitForLayer(admissions []Admission, h headJudgement, c capCandidate, below int) []Admission {
	w.judgeFree(h, judgement{kind: WaitsForLayer, lowerLayer: below})
	return w.admitted(admissions, h, c, WaitsForLayer, "waits for "+layerWaitText(below))
}

// admitAll judges every candidate's head as j, where j is not Free, and adds each candidate's
// pull requests to admissions, in number order, with reason.
func (w *window) admitAll(admissions []Admission, heads []headJudgement, candidates []capCandidate, j judgement, reason string) []Admission {
	for _, c := range candidates {
		if j.kind != Free {
			w.judgeFree(heads[c.head], j)
		}
		admissions = w.admitted(admissions, heads[c.head], c, j.kind, reason)
	}
	return admissions
}

// admitted is admissions with candidate c's pull requests, at head h, added as kind, for reason.
func (w *window) admitted(admissions []Admission, h headJudgement, c capCandidate, kind VerdictKind, reason string) []Admission {
	for _, i := range c.subjects {
		admissions = append(admissions, w.admission(i, h.head, kind, reason))
	}
	return admissions
}

// admission is pull request i's entry of the admission list, at head, as kind, for reason.
func (w *window) admission(i int, head string, kind VerdictKind, reason string) Admission {
	r := w.readiness[i]
	return Admission{Number: w.prs[i].Number, Head: head, Kind: kind, Reason: reason, Rank: w.admissionRank(i), Readiness: basisText(r), Since: r.Since}
}

// judgeFree gives every subject at head h that every other rule frees the judgement j: the head's
// one check is the verdict of each of them.
func (w *window) judgeFree(h headJudgement, j judgement) {
	for m := range h.judged {
		if h.judged[m].kind == Free {
			h.judged[m] = j
		}
	}
}

// capOrder is candidates in the order the cap gives them places. A candidate comes after every
// candidate that holds a layer below it (capCandidate.below), since a layer enters only after the
// layers below it; among the others, ready ones come first; among those, a candidate comes before
// every candidate whose rank its own is above by the total order (ranksAbove with CompareRank),
// and among those no candidate is above, the one that became ready first comes first
// (readyBefore). The rank is the one delivery order across every project, with no priority: board
// rank as bytes, then creation time, then key (CompareRank), with each unfinished start
// prerequisite at least as high as each issue it blocks, and a stack's lower layer at its ready
// upper layer's rank where that is higher. Two different issues always have an order, so
// readiness orders only candidates whose highest ranks are of one issue, or of no issue.
func (w *window) capOrder(candidates []capCandidate) []capCandidate {
	left := slices.Clone(candidates)
	order := make([]capCandidate, 0, len(left))
	for len(left) > 0 {
		var eligible []capCandidate
		for _, c := range left {
			if !slices.ContainsFunc(left, func(o capCandidate) bool {
				return slices.ContainsFunc(o.subjects, func(i int) bool { return slices.Contains(c.below, i) })
			}) {
				eligible = append(eligible, c)
			}
		}
		if len(eligible) == 0 {
			// Base branches cannot run in a circle, so this is never reached; never stall on it.
			eligible = left
		}
		ready := slices.ContainsFunc(eligible, func(c capCandidate) bool { return c.ready })
		next := -1
		for k, c := range eligible {
			if c.ready != ready || slices.ContainsFunc(eligible, func(o capCandidate) bool {
				if o.ready != ready {
					return false
				}
				if o.unreadRank != c.unreadRank {
					return o.unreadRank
				}
				return !o.unreadRank && w.ranksAbove(o.sources, c.sources, CompareRank)
			}) {
				continue
			}
			if next < 0 || readyBefore(c, eligible[next]) {
				next = k
			}
		}
		order = append(order, eligible[next])
		left = slices.DeleteFunc(left, func(c capCandidate) bool { return c.head == eligible[next].head })
	}
	return order
}

// readyBefore is whether candidate a became ready before b: a recorded time before one not
// recorded, an earlier time before a later one, and at one time the lower number.
func readyBefore(a, b capCandidate) bool {
	if a.firstSince != b.firstSince {
		return a.firstSince
	}
	if a.firstSince && b.firstSince {
		return a.number < b.number
	}
	return CompareAdmissionReadiness(Admission{Since: a.since, Number: a.number}, Admission{Since: b.since, Number: b.number}) < 0
}

// CompareAdmissionReadiness orders admissions by earliest recorded readiness, then number.
// A recorded time precedes one that is not recorded.
func CompareAdmissionReadiness(a, b Admission) int {
	switch {
	case a.Since.Equal(b.Since):
		return cmp.Compare(a.Number, b.Number)
	case a.Since.IsZero():
		return 1
	case b.Since.IsZero():
		return -1
	}
	return a.Since.Compare(b.Since)
}
