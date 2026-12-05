package mergewindow

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// QueueCaps is each repository's queue cap, by the repository's name as the window's repository
// list names it, read from the setting that sets the caps (ParseQueueCaps). A repository it does
// not name has no cap, and the window judges it as it judged every repository before the cap.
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

// Apply is s with its repository's cap. It is the one place a cap enters a snapshot, so the
// evaluator's pass and the tail removal's command read the setting alike.
func (caps QueueCaps) Apply(s Snapshot) Snapshot {
	s.QueueCap = caps[s.Repo]
	return s
}

// capCandidate is a head the queue cap ranks: no subject at it is queued, every other rule passes
// each one, and members lists the places in its members of those every other rule frees (Free).
// Each of them takes a place in the queue, since the head's one check frees them all. ready is
// whether one of them is ready; sources is the effective ranks of the ready ones, or of every one
// where none is ready, each place once; since is the earliest time a ready one became ready (zero
// where none, or no time recorded); number is the lowest number among members.
type capCandidate struct {
	head    int
	members []int
	ready   bool
	sources []int
	since   time.Time
	number  int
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
			c.members = append(c.members, m)
			c.ready = c.ready || w.readiness[h.members[m]].Ready
		}
	}
	for _, m := range c.members {
		i := h.members[m]
		if c.ready && !w.readiness[i].Ready {
			continue
		}
		for _, s := range w.sources[i] {
			if !slices.Contains(c.sources, s) {
				c.sources = append(c.sources, s)
			}
		}
		if since := w.readiness[i].Since; !since.IsZero() && (c.since.IsZero() || since.Before(c.since)) {
			c.since = since
		}
	}
	if len(c.members) > 0 {
		c.number = w.prs[h.members[c.members[0]]].Number
	}
	return c, len(c.members) > 0
}

// admit is the queue cap, the window's last rule, applied to heads as every other rule judged
// them, and the admission list it answers. A pull request every other rule frees takes a place in
// the queue, and the queue has as many places as its cap leaves beside its entries, every entry
// counted: one a client put in against a held verdict, and one GitHub names no pull request for,
// too. A pull request that shares its head with a queued one takes a place first: that head's
// check stays successful while the queued one stays, so the cap cannot hold it. With a place for
// each, every one is freed and no rank is compared. With fewer, a head whose effective rank holds
// a rank not read is Not judged, naming it, and takes no place, since a rank not read is above
// none and below none; the other heads take places in the order capOrder gives them, the heads
// with a ready pull request first and then the others, each a place for each pull request it
// frees, until one finds too few: it and every head after it wait for the cap. A pull request that
// is not ready so takes no place a ready one needs, and holds no success that would let it in the
// moment it turns ready while a ready one waits. With a cap and the queue not read, the queue's
// length is not known, and every head is Not judged, naming the queue.
func (w *window) admit(heads []headJudgement) []Admission {
	var admissions []Admission
	var candidates []capCandidate
	for k, h := range heads {
		if h.queued < 0 {
			if c, ok := w.candidate(k, h); ok {
				candidates = append(candidates, c)
			}
			continue
		}
		for m, i := range h.members {
			if h.judged[m].kind != Queued {
				admissions = append(admissions, Admission{Number: w.prs[i].Number, Head: h.head, Kind: Free,
					Reason: fmt.Sprintf("it shares its head with #%d, in the merge queue, whose check the queue cap cannot hold", w.prs[h.members[h.queued]].Number)})
			}
		}
	}
	// Here admissions holds only the pull requests a queued one's shared check frees.
	length, limit, shared := len(w.s.Queue), w.s.QueueCap, len(admissions)
	free := limit - length - shared
	needed := 0
	for _, c := range candidates {
		needed += len(c.members)
	}
	switch {
	case limit == 0:
		return w.admitAll(admissions, heads, candidates, judgement{kind: Free}, w.s.Repo+" has no queue cap")
	case w.s.QueueUnread != "":
		return w.admitAll(admissions, heads, candidates, judgement{kind: NotJudged, unread: []string{w.s.QueueUnread}}, "not judged: "+w.s.QueueUnread+" not read")
	case needed <= free:
		return w.admitAll(admissions, heads, candidates, judgement{kind: Free},
			fmt.Sprintf("the queue holds %s and its cap is %d: a place is free for each pull request every other rule frees", entriesText(length), limit))
	}
	var ready, notReady, unread []capCandidate
	for _, c := range candidates {
		switch {
		case slices.ContainsFunc(c.sources, func(s int) bool { return !w.prs[s].Rank.Known }):
			unread = append(unread, c)
		case c.ready:
			ready = append(ready, c)
		default:
			notReady = append(notReady, c)
		}
	}
	var waiting []Admission
	above := 0
	for _, c := range append(w.capOrder(ready), w.capOrder(notReady)...) {
		if len(waiting) == 0 && len(c.members) <= free {
			free -= len(c.members)
			admissions = w.admitted(admissions, heads[c.head], c, Free,
				fmt.Sprintf("the queue holds %s and its cap is %d, and a free place goes to it at its rank", entriesText(length), limit))
			continue
		}
		wait := CapWait{Length: length, Cap: limit, Above: above}
		w.judgeFree(heads[c.head], judgement{kind: WaitsForCap, wait: wait})
		waiting = w.admitted(waiting, heads[c.head], c, WaitsForCap, "waits for the queue cap: "+capWaitText(wait))
		above += len(c.members)
	}
	admissions = append(admissions, waiting...)
	for _, c := range unread {
		var f facts
		w.addUnreadRanks(&f, c.sources)
		w.judgeFree(heads[c.head], judgement{kind: NotJudged, unread: f})
		admissions = w.admitted(admissions, heads[c.head], c, NotJudged, "not ranked: "+strings.Join(f, "; ")+" not read")
	}
	return admissions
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
	for _, m := range c.members {
		admissions = append(admissions, Admission{Number: w.prs[h.members[m]].Number, Head: h.head, Kind: kind, Reason: reason})
	}
	return admissions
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

// capOrder is candidates in the order the cap gives them places: a candidate comes before every
// candidate whose effective rank its own is above (ranksAbove); among those no candidate left is
// above, the one that became ready first comes first (readyBefore). Two projects' issues at one
// priority have no order of rank, so readiness orders them.
func (w *window) capOrder(candidates []capCandidate) []capCandidate {
	left := slices.Clone(candidates)
	order := make([]capCandidate, 0, len(left))
	for len(left) > 0 {
		next := -1
		for k, c := range left {
			if slices.ContainsFunc(left, func(o capCandidate) bool { return w.ranksAbove(o.sources, c.sources) }) {
				continue
			}
			if next < 0 || readyBefore(c, left[next]) {
				next = k
			}
		}
		order = append(order, left[next])
		left = slices.Delete(left, next, next+1)
	}
	return order
}

// readyBefore is whether candidate a became ready before b: a recorded time before one not
// recorded, an earlier time before a later one, and at one time the lower number.
func readyBefore(a, b capCandidate) bool {
	switch {
	case a.since.Equal(b.since):
		return a.number < b.number
	case a.since.IsZero():
		return false
	case b.since.IsZero():
		return true
	}
	return a.since.Before(b.since)
}
