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

// capCandidate is a head the queue cap ranks: no subject at it is queued or may be (mayBeQueued),
// every other rule passes each one, and subjects lists the places in the window of those every
// other rule frees (Free). Each of them takes a place in the queue, since the head's one check
// frees them all. ready is whether one of them is ready; sources is the effective ranks of the
// ready ones, or of every one where none is ready, each place once; since is the earliest time a
// ready one became ready (zero where none, or no time recorded); number is the lowest number
// among them. below is the layers under them in their landing runs (chain), bottom first, at
// another head and not queued: GitHub queues a layer of a stack with every layer below it, and a
// layer enters only after those below it.
type capCandidate struct {
	head     int
	subjects []int
	ready    bool
	sources  []int
	lenders  []int
	since    time.Time
	number   int
	below    []int
}

// candidate is head h, at place k of the heads, as the cap ranks it, or false where the cap does
// not judge it: a subject at it is held or not judged, or none is free.
func (w *window) candidate(k int, h headJudgement) (capCandidate, bool) {
	c := capCandidate{head: k}
	for m, j := range h.judged {
		switch j.kind {
		case Held, NotJudged:
			return capCandidate{}, false
		case Free:
			c.subjects = append(c.subjects, h.members[m])
			c.ready = c.ready || w.rankReady(h.members[m])
		}
	}
	for _, i := range c.subjects {
		for _, x := range w.chain[i] {
			if x != i && w.prs[x].Head != h.head && !w.queued(x) && !slices.Contains(c.below, x) {
				c.below = append(c.below, x)
			}
		}
		ready := w.rankReady(i)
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
// of them and each pull request kept as recorded is settled, as a queued one is. With a place
// for each other pull request, every one is freed and no rank is compared. With fewer, a head
// whose effective rank holds a rank not read is Not judged, naming it, and takes no place, since a
// rank not read is above none and below none; the other heads take places in the order capOrder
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
		keeper, reason := -1, ""
		switch {
		case h.queued >= 0:
			keeper, reason = h.members[h.queued], "in the merge queue"
		case moving >= 0:
			keeper, reason = moving, "which may already be in the merge queue"
		default:
			if c, ok := w.candidate(k, h); ok {
				candidates = append(candidates, c)
			}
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
	needed := 0
	for k, c := range candidates {
		if blocked[k] < 0 {
			needed += len(c.subjects)
		}
	}
	if needed <= free {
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
		if slices.ContainsFunc(c.sources, func(s int) bool { return !w.prs[s].Rank.Known }) {
			unread = append(unread, c)
		} else {
			known = append(known, c)
		}
	}
	uncertain := w.capLenderFacts(known, freed, free, limit)
	var waiting []Admission
	w.chooseCap(known, freed, free, limit, func(c capCandidate, result capChoice) {
		if f := uncertain[c.head]; len(f.names) != 0 {
			w.judgeFree(heads[c.head], judgement{kind: NotJudged, unread: f})
			waiting = w.admitted(waiting, heads[c.head], c, NotJudged, "not ranked: "+strings.Join(f.names, "; ")+" not read")
			return
		}
		switch result.kind {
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
	})
	admissions = append(admissions, waiting...)
	for _, c := range unread {
		var f facts
		w.addUnreadRanks(&f, c.sources)
		w.judgeFree(heads[c.head], judgement{kind: NotJudged, unread: f})
		admissions = w.admitted(admissions, heads[c.head], c, NotJudged, "not ranked: "+strings.Join(f.names, "; ")+" not read")
	}
	return admissions
}

type capChoice struct {
	kind                VerdictKind
	lower, above, given int
}

// chooseCap assigns the scarce places for one set of ranks. Each call owns freed.
func (w *window) chooseCap(candidates []capCandidate, freed map[int]bool, free, limit int, visit func(capCandidate, capChoice)) {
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

// capLenderFacts replays the allocation only when a candidate can change rank and places are
// scarce. Several loans may be needed to displace a head even if none can do so alone.
func (w *window) capLenderFacts(known []capCandidate, freed map[int]bool, free, limit int) map[int]facts {
	if free <= 0 || len(known) < 2 {
		return nil
	}
	var lenders []int
	for _, c := range known {
		for _, l := range c.lenders {
			if !slices.Contains(lenders, l) && (!w.prs[l].Rank.Known || w.ranksAbove([]int{l}, c.sources, CompareRank)) {
				lenders = append(lenders, l)
			}
		}
	}
	if len(lenders) == 0 || !w.capOrderCanChange(known, lenders) {
		return nil
	}
	if len(lenders) > maxUnreadLayers {
		// Past the limit no set of loans is replayed, as past maxUnreadLayers below a pull request.
		uncertain := make(map[int]facts, len(known))
		for _, c := range known {
			var f facts
			for _, l := range lenders {
				f.add(w.lenderFact(l))
			}
			slices.SortFunc(f.names, compareFacts)
			uncertain[c.head] = f
		}
		return uncertain
	}
	base := make(map[int]capChoice, len(known))
	w.chooseCap(known, maps.Clone(freed), free, limit, func(c capCandidate, result capChoice) { base[c.head] = result })
	uncertain := make(map[int]facts)
	choices := make([]capCandidate, 0, len(known))
	eachLoanCompletion(lenders, func(loans []int) {
		record := func(c capCandidate, result capChoice) {
			before := base[c.head]
			if result.kind == before.kind && result.lower == before.lower {
				return
			}
			f := uncertain[c.head]
			for _, l := range loans {
				f.add(w.lenderFact(l))
			}
			uncertain[c.head] = f
		}
		choices = choices[:0]
		for _, c := range known {
			c.sources = w.borrowedRanks(c.sources, c.lenders, loans)
			if slices.ContainsFunc(c.sources, func(s int) bool { return !w.prs[s].Rank.Known }) {
				record(c, capChoice{kind: NotJudged})
			} else {
				choices = append(choices, c)
			}
		}
		w.chooseCap(choices, maps.Clone(freed), free, limit, record)
	})
	for _, f := range uncertain {
		slices.SortFunc(f.names, compareFacts)
	}
	return uncertain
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
			if c.ready != ready || slices.ContainsFunc(eligible, func(o capCandidate) bool { return o.ready == ready && w.ranksAbove(o.sources, c.sources, CompareRank) }) {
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
