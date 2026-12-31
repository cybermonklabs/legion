package mergewindow

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// QueueCaps is each repository's queue cap, by the repository's name as the window's repository
// list names it, read from the setting that sets the caps (ParseQueueCaps). A repository it does
// not name has no cap.
type QueueCaps map[string]int

// ParseQueueCaps reads the caps' setting, raw: comma-separated `owner/name=<cap>` entries, each
// owner/name trimmed and lowercased as repos, the window's repository list, names it, one of
// repos and named once, and each cap a whole number of at least 1 in decimal digits alone
// (text.Digits). A blank raw names no cap. Any other entry is refused, naming it.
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
		limit, read := text.Digits(strings.TrimSpace(value))
		switch {
		case !read || limit < 1:
			return nil, fmt.Errorf("entry %q: the cap must be a whole number of at least 1", entry)
		case !listed && conflicts.CheckRepo(repo) != nil:
			return nil, fmt.Errorf("entry %q: %s is not a GitHub owner/name", entry, repo)
		case listed && !slices.Contains(repos, repo):
			return nil, fmt.Errorf("entry %q: %s is not one of the merge window's repositories", entry, repo)
		}
		if _, named := caps[repo]; named {
			return nil, fmt.Errorf("entry %q: %s is named twice", entry, repo)
		}
		caps[repo] = int(limit)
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

type capCandidate struct {
	head     int
	subjects []int
	ready    bool
	sources  []int
	since    time.Time
	number   int
	below    []int
}

func (w *window) candidate(k int, h headJudgement) (capCandidate, bool) {
	c := capCandidate{head: k}
	for m := range h.judged {
		switch h.at(m).kind {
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

func (w *window) onItsWayIn(i int) bool {
	return !w.queued(i) && QueuePlaceUnread(w.prs[i]) && !w.recorded(w.prs[i].Number)
}

func (w *window) keptAsRecorded(i int) bool {
	p := w.prs[i]
	return w.s.QueueCap > 0 && w.s.QueueUnread == "" && w.s.Unread == "" && !w.queued(i) &&
		QueuePlaceUnread(p) && w.recorded(p.Number) && slices.Contains(w.s.Published, p.Head)
}

func (w *window) kept(h headJudgement) bool {
	return judgedKind(h) == Free && slices.ContainsFunc(h.members, w.keptAsRecorded)
}

func (w *window) recorded(n int) bool {
	return slices.ContainsFunc(w.s.Queue, func(e QueueEntry) bool { return e.Number == n })
}

func headKind(h headJudgement) VerdictKind {
	if h.queued >= 0 {
		return Free
	}
	kind := Free
	for m := range h.judged {
		switch h.at(m).kind {
		case Held:
			return Held
		case NotJudged:
			kind = NotJudged
		}
	}
	return kind
}

// admit is the admission list of heads, without the entries of a member that keeps its own
// verdict because a fact of its own run is not read (combineHead): the cap gives it a place as it
// gives one to every member of its head, so no other member's entry moves, and no list offers it
// to the merge bot, whose own run is not established.
func (w *window) admit(heads []headJudgement) []Admission {
	admissions := w.admitHeads(heads)
	var owned []headJudgement
	for _, h := range heads {
		if h.ownRun != nil {
			owned = append(owned, h)
		}
	}
	if len(owned) == 0 {
		return admissions
	}
	return slices.DeleteFunc(admissions, func(a Admission) bool {
		for _, h := range owned {
			if h.head != a.Head {
				continue
			}
			for m, i := range h.members {
				if w.prs[i].Number == a.Number {
					return h.ownRun[m]
				}
			}
		}
		return false
	})
}

// judgedKind is the verdict head h's own check gives (headKind), reading the own verdict of each
// member that keeps its unread run (combineHead), so such a keep hides no failure from the cap.
func judgedKind(h headJudgement) VerdictKind {
	if h.queued >= 0 {
		return Free
	}
	kind := Free
	for m := range h.judged {
		switch h.judged[m].kind {
		case Held:
			return Held
		case NotJudged:
			kind = NotJudged
		}
	}
	return kind
}

// takesPlaces is whether the queue cap may give head h places: a head whose own check fails for a
// member that keeps its own unread run (judgedKind) takes none, since the cap cannot free what
// that check holds, and the places go to the heads it can free. A head whose check succeeds takes
// its places as any other, a confirmed queued stay among them. With no cap there are no places,
// and the list still names what every other rule frees at it.
func (w *window) takesPlaces(h headJudgement) bool {
	return w.s.QueueCap == 0 || h.ownRun == nil || judgedKind(h) == Free
}

// capKind is the verdict the cap's own entries carry at head h: the verdict of its top subjects
// (headKind), except where the cap charges the head no place (takesPlaces), which is where its
// check fails for a member that keeps its own unread run; the entries then carry what that check
// says, so no list offers a pull request there as free to merge while it fails.
func (w *window) capKind(h headJudgement) VerdictKind {
	if w.takesPlaces(h) {
		return headKind(h)
	}
	return judgedKind(h)
}

// capHeld is admissions with no entry left free at a head the cap charges no place (takesPlaces),
// whose check fails for a member that keeps its own unread run: the cap frees nobody there, so no
// list offers a pull request of that head as free to merge while its check fails. A replay of the
// unread facts can free a member again after the cap judged it (evaluateCompletions), so the pass
// reads this once more over the list it publishes.
func (w *window) capHeld(heads []headJudgement, admissions []Admission) []Admission {
	for k, a := range admissions {
		if a.Kind != Free {
			continue
		}
		for _, h := range heads {
			if h.head == a.Head && !w.takesPlaces(h) {
				admissions[k].Kind = w.capKind(h)
			}
		}
	}
	return admissions
}

func (w *window) admitHeads(heads []headJudgement) []Admission {
	var admissions []Admission
	var candidates []capCandidate
	freed := map[int]bool{}
	var taken []int
	for k, h := range heads {
		if w.kept(h) {
			heads[k].kept = true
			for m, i := range h.members {
				switch {
				case w.keptAsRecorded(i):
					freed[i] = true
				case w.onItsWayIn(i) || h.at(m).kind == Free:
					taken = append(taken, w.prs[i].Number)
					freed[i] = true
				}
			}
			continue
		}
		kind, fails := w.capKind(h), ""
		if kind != Free {
			fails = ", and its head's check fails on another pull request at it"
		}
		moving := -1
		for m, i := range h.members {
			if h.at(m).kind == Queued || !w.onItsWayIn(i) || !w.takesPlaces(h) {
				continue
			}
			taken = append(taken, w.prs[i].Number)
			if h.at(m).kind == Free {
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
			if h.at(m).kind == Queued || w.onItsWayIn(i) || h.queued < 0 && h.at(m).kind != Free {
				continue
			}
			taken = append(taken, w.prs[i].Number)
			freed[i] = true
			admitKind := kind
			if h.queued >= 0 && w.s.Bot != nil {
				admitKind = h.at(m).kind
			}
			admissions = append(admissions, w.admission(i, h.head, admitKind,
				fmt.Sprintf("it shares its head with #%d, %s, whose check the queue cap cannot hold%s", w.prs[keeper].Number, reason, fails)))
		}
	}
	// A head whose check fails for a member that keeps its own unread run charges the cap no
	// place and is freed by it for nobody: the cap cannot free what that check holds, so its
	// places go to the heads it can free, and the list names its other members Not judged.
	var uncharged []capCandidate
	candidates = slices.DeleteFunc(candidates, func(c capCandidate) bool {
		if w.takesPlaces(heads[c.head]) {
			return false
		}
		uncharged = append(uncharged, c)
		return true
	})
	length, limit := len(w.s.Queue), w.s.QueueCap
	initialFree := limit - length - len(taken)
	free := initialFree
	switch {
	case limit == 0:
		return w.admitAll(admissions, heads, append(candidates, uncharged...), judgement{kind: Free}, w.s.Repo+" has no queue cap")
	case w.s.QueueUnread != "":
		return w.admitAll(admissions, heads, append(candidates, uncharged...), judgement{kind: NotJudged, unread: factOf(w.s.QueueUnread, "", 0)}, "not judged: "+w.s.QueueUnread+" not read")
	}
	for _, c := range uncharged {
		admissions = w.admitted(admissions, heads[c.head], c, NotJudged,
			"its head's check fails for a pull request at it whose own run was not read, so the queue cap frees nobody there and charges it no place")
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
	counted := map[int]bool{}
	numbers := make([]int, 0, length+len(w.prs))
	for _, entry := range w.s.Queue {
		numbers = append(numbers, entry.Number)
	}
	number := func(c capCandidate) {
		for _, i := range c.subjects {
			numbers = append(numbers, w.prs[i].Number)
		}
	}
	for _, c := range w.capOrder(known) {
		lower := slices.IndexFunc(c.below, func(x int) bool { return !freed[x] })
		switch {
		case lower >= 0:
			waiting = w.waitForLayer(waiting, heads[c.head], c, w.prs[c.below[lower]].Number)
			if slices.ContainsFunc(c.below, func(x int) bool { return !freed[x] && !counted[x] }) {
				continue
			}
			number(c)
		case !stopped && (len(c.subjects) <= free || free == limit):
			free -= len(c.subjects)
			number(c)
			for _, i := range c.subjects {
				freed[i] = true
			}
			admissions = w.admitted(admissions, heads[c.head], c, Free,
				fmt.Sprintf("the queue holds %s and its cap is %d, and a free place goes to it at its rank", entriesText(length), limit))
			continue
		default:
			stopped = true
			number(c)
			waiting = w.wait(waiting, heads[c.head], c, CapWait{
				Length: length, Cap: limit, Above: above, Taken: taken,
				Given: initialFree - free, Needed: len(c.subjects), counted: numbers[:len(numbers):len(numbers)],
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
		w.addUnreadRanks(&f, c.sources, false)
		w.judgeFree(heads[c.head], judgement{kind: NotJudged, unread: f})
		admissions = w.admitted(admissions, heads[c.head], c, NotJudged, "not ranked: "+strings.Join(f.names, "; ")+" not read")
	}
	return admissions
}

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

func (w *window) wait(admissions []Admission, h headJudgement, c capCandidate, wait CapWait) []Admission {
	w.judgeFree(h, judgement{kind: WaitsForCap, wait: wait})
	return w.admitted(admissions, h, c, WaitsForCap, "waits for the queue cap: "+capWaitText(wait))
}

func (w *window) waitForLayer(admissions []Admission, h headJudgement, c capCandidate, below int) []Admission {
	w.judgeFree(h, judgement{kind: WaitsForLayer, lowerLayer: below})
	return w.admitted(admissions, h, c, WaitsForLayer, "waits for "+layerWaitText(below))
}

func (w *window) admitAll(admissions []Admission, heads []headJudgement, candidates []capCandidate, j judgement, reason string) []Admission {
	for _, c := range candidates {
		if j.kind != Free {
			w.judgeFree(heads[c.head], j)
		}
		admissions = w.admitted(admissions, heads[c.head], c, j.kind, reason)
	}
	return admissions
}

func (w *window) admitted(admissions []Admission, h headJudgement, c capCandidate, kind VerdictKind, reason string) []Admission {
	for _, i := range c.subjects {
		admissions = append(admissions, w.admission(i, h.head, kind, reason))
	}
	return admissions
}

func (w *window) admission(i int, head string, kind VerdictKind, reason string) Admission {
	r := w.readiness[i]
	return Admission{Number: w.prs[i].Number, Head: head, Kind: kind, Reason: reason, Rank: w.admissionRank(i), Readiness: basisText(r), Since: r.Since}
}

func (w *window) judgeFree(h headJudgement, j judgement) {
	for m := range h.judged {
		if h.at(m).kind == Free {
			h.give(m, j)
		}
	}
}

// capOrder is the order in which candidates take places under the queue cap. Each step takes, from
// the candidates with no subject of a candidate still left below them (eligible; all those left
// where none is), the ready ones where any is, the one that no other such candidate outranks, the
// earliest ready first, and then drops every candidate at its head.
//
// The replay calls it for each outcome it tries, so it keeps, for each candidate, the number of
// candidates still left that hold a subject below it, updated as candidates leave, and compares
// ranks only once, to give each candidate its place in the order of ranks (capRanks): each step then
// costs about n integer steps for n candidates, where a scan of every pair of candidates at each
// step, each pair comparing every pair of their sources, took about n³ comparisons of ranks.
func (w *window) capOrder(candidates []capCandidate) []capCandidate {
	n := len(candidates)
	order := make([]capCandidate, 0, n)
	bySubject := map[int][]int{}
	byHead := map[int][]int{}
	for k, c := range candidates {
		for _, i := range c.subjects {
			bySubject[i] = append(bySubject[i], k)
		}
		byHead[c.head] = append(byHead[c.head], k)
	}
	// blocks[o] is each candidate that o holds a subject below; blockers[k] counts those of k left.
	blocks, blockers := make([][]int, n), make([]int, n)
	stamp := make([]int, n)
	for k, c := range candidates {
		for _, i := range c.below {
			for _, o := range bySubject[i] {
				if stamp[o] != k+1 {
					stamp[o] = k + 1
					blocks[o] = append(blocks[o], k)
					blockers[k]++
				}
			}
		}
	}
	pos, outrankable := w.capRanks(candidates)
	left := make([]bool, n)
	eligible := make([]bool, n)
	leftCount, eligibleCount := n, 0
	for k := range candidates {
		left[k] = true
		if blockers[k] == 0 {
			eligible[k] = true
			eligibleCount++
		}
	}
	for leftCount > 0 {
		from := eligible
		if eligibleCount == 0 {
			from = left
		}
		ready := false
		for k, c := range candidates {
			ready = ready || from[k] && c.ready
		}
		highest := -1
		for k, c := range candidates {
			if from[k] && c.ready == ready {
				highest = max(highest, pos[k])
			}
		}
		next := -1
		for k, c := range candidates {
			if !from[k] || c.ready != ready || outrankable[k] && pos[k] < highest {
				continue
			}
			if next < 0 || readyBefore(c, candidates[next]) {
				next = k
			}
		}
		order = append(order, candidates[next])
		for _, k := range byHead[candidates[next].head] {
			if !left[k] {
				continue
			}
			left[k] = false
			leftCount--
			if eligible[k] {
				eligible[k] = false
				eligibleCount--
			}
			for _, j := range blocks[k] {
				blockers[j]--
				if blockers[j] == 0 && left[j] {
					eligible[j] = true
					eligibleCount++
				}
			}
		}
	}
	return order
}

// capRanks gives each candidate its place in the order of the highest known rank among its sources
// (pos, higher above; -1 where none of its sources has a known rank), and whether another candidate
// can outrank it: one whose sources all have known ranks. CompareRank orders known ranks totally,
// so one candidate outranks another (ranksAbove) exactly where the other can be outranked and the
// first's place is above the other's.
func (w *window) capRanks(candidates []capCandidate) (pos []int, outrankable []bool) {
	n := len(candidates)
	top := make([]int, n)
	pos, outrankable = make([]int, n), make([]bool, n)
	var ranked []int
	for k, c := range candidates {
		top[k], pos[k], outrankable[k] = -1, -1, true
		for _, s := range c.sources {
			if !w.prs[s].Rank.Known {
				outrankable[k] = false
			} else if top[k] < 0 || CompareRank(w.prs[s].Rank, w.prs[top[k]].Rank) == Above {
				top[k] = s
			}
		}
		if top[k] >= 0 {
			ranked = append(ranked, k)
		}
	}
	rankOf := func(k int) DeliveryRank { return w.prs[top[k]].Rank }
	slices.SortFunc(ranked, func(a, b int) int { return -postOrder(rankOf(a), rankOf(b)) })
	place := -1
	for at, k := range ranked {
		if at == 0 || CompareRank(rankOf(k), rankOf(ranked[at-1])) != Equal {
			place++
		}
		pos[k] = place
	}
	return pos, outrankable
}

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
