package mergewindow

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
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
	return parseQueueCaps(raw, repos, true)
}

// CheckQueueCaps refuses the caps' setting, raw, where ParseQueueCaps refuses it whatever the
// window's repository list: an entry that is not owner/name=<cap>, a cap that is not a whole
// number of at least 1, an entry whose repository is not a GitHub owner/name (conflicts.CheckRepo,
// which every repository of the list passes), or a repository named twice. It holds no entry to a
// repository list, for a caller whose list was itself refused.
func CheckQueueCaps(raw string) error {
	_, err := parseQueueCaps(raw, nil, false)
	return err
}

// parseQueueCaps is ParseQueueCaps, holding each entry's repository to be one of repos only where
// listed is true, and to be a GitHub owner/name, as each of repos is, where it is false.
func parseQueueCaps(raw string, repos []string, listed bool) (QueueCaps, error) {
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
		case !listed && conflicts.CheckRepo(repo) != nil:
			return nil, fmt.Errorf("entry %q: %s is not a GitHub owner/name", entry, repo)
		case listed && !slices.Contains(repos, repo):
			return nil, fmt.Errorf("entry %q: %s is not one of the merge window's repositories", entry, repo)
		}
		if _, named := caps[repo]; named {
			return nil, fmt.Errorf("entry %q: %s is named twice", entry, repo)
		}
		caps[repo] = limit
	}
	return caps, nil
}

// Apply is s with its repository's cap only while its required checks name merge-window. It is
// the one place a cap enters a snapshot, so the evaluator and tail removal read the setting alike.
func (caps QueueCaps) Apply(s Snapshot) Snapshot {
	s.QueueCap = 0
	if slices.Contains(s.RequiredChecks, checknames.MergeWindowCheck) {
		s.QueueCap = caps[s.Repo]
	}
	return s
}

// capCandidate is a head the queue cap ranks. Each subject every other rule frees takes one
// place. ready is whether any of those subjects is ready; sources lists the effective rank
// sources of the ready subjects, or of all subjects if none is ready. since is the earliest
// recorded readiness time, and number is the lowest subject number. below lists the unqueued
// lower layers at other heads, bottom first.
type capCandidate struct {
	head     int
	subjects []int
	ready    bool
	sources  []int
	since    time.Time
	number   int
	below    []int
}

// candidate excludes heads with a Held or NotJudged subject, and heads with no Free subject.
func (w *window) candidate(k int, h headJudgement) (capCandidate, bool) {
	c := capCandidate{head: k}
	for m, j := range h.judged {
		switch j.kind {
		case Held, NotJudged:
			return capCandidate{}, false
		case Free:
			i := h.members[m]
			c.subjects = append(c.subjects, i)
			c.ready = c.ready || w.rankReady(i)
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

// admit applies the queue cap to the supplied judgements and ranks. It does not fill in
// unread facts. It charges queue entries, moves that may already have entered the queue,
// and seats at heads whose checks the cap cannot hold. It logs those admissions first.
//
// When all unblocked heads fit, the cap does not compare ranks. Otherwise, heads with unread
// ranks are not judged and take no seats. The cap gives seats in capOrder until the first
// unblocked head cannot fit. The first head can exceed the cap if the queue is empty and no
// seat is already taken. A head with an unsettled lower layer waits for that layer, not the
// cap. It counts toward CapWait.Above only if every lower layer has a seat or is also counted.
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
	var unread []capCandidate
	known := slices.DeleteFunc(candidates, func(c capCandidate) bool {
		if !slices.ContainsFunc(c.sources, func(s int) bool { return !w.prs[s].Rank.Known }) {
			return false
		}
		unread = append(unread, c)
		return true
	})
	var waiting []Admission
	stopped, above := false, 0
	// counted is the places of the pull requests counted above a later wait for the cap.
	counted := map[int]bool{}
	for _, c := range w.capOrder(known) {
		lower := slices.IndexFunc(c.below, func(x int) bool { return !freed[x] })
		switch {
		case lower >= 0:
			waiting = w.waitForLayer(waiting, heads[c.head], c, w.prs[c.below[lower]].Number)
			// Count this layer only if every lower layer has a seat or is already counted.
			if slices.ContainsFunc(c.below, func(x int) bool { return !freed[x] && !counted[x] }) {
				continue
			}
		case !stopped && (len(c.subjects) <= free || free == limit):
			free -= len(c.subjects)
			for _, i := range c.subjects {
				freed[i] = true
			}
			admissions = w.admitted(admissions, heads[c.head], c, Free,
				fmt.Sprintf("the queue holds %s and its cap is %d, and a free place goes to it at its rank", entriesText(length), limit))
			continue
		default:
			stopped = true
			waiting = w.wait(waiting, heads[c.head], c, CapWait{
				Length: length, Cap: limit, Above: above, Taken: taken,
				Given: initialFree - free, Needed: len(c.subjects),
			})
		}
		above += len(c.subjects)
		for _, i := range c.subjects {
			counted[i] = true
		}
	}
	admissions = append(admissions, waiting...)
	for _, c := range unread {
		var f facts
		w.addUnreadRanks(&f, c.sources)
		w.judgeFree(heads[c.head], judgement{kind: NotJudged, unread: f})
		admissions = w.admitted(admissions, heads[c.head], c, NotJudged, "not ranked: "+strings.Join(f.names, "; ")+" not read")
	}
	return admissions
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
	var scratch []capCandidate
	for len(left) > 0 {
		eligible := scratch[:0]
		for _, c := range left {
			if !slices.ContainsFunc(left, func(o capCandidate) bool {
				return slices.ContainsFunc(o.subjects, func(i int) bool { return slices.Contains(c.below, i) })
			}) {
				eligible = append(eligible, c)
			}
		}
		scratch = eligible
		if len(eligible) == 0 {
			// Base branches cannot run in a circle, so this is never reached; never stall on it.
			eligible = left
		}
		ready := slices.ContainsFunc(eligible, func(c capCandidate) bool { return c.ready })
		next := -1
		for k, c := range eligible {
			if c.ready != ready || slices.ContainsFunc(eligible, func(o capCandidate) bool {
				return o.ready == ready && w.ranksAbove(o.sources, c.sources, CompareRank)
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
