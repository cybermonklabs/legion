package mergewindow

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
)

func (w *window) addUnreadRanks(f *facts, places []int, peer bool) []string {
	var added []string
	for _, r := range places {
		rank := w.prs[r].Rank
		if !rank.Known {
			f.addRead(rank.Unread, "", w.prs[r].Number, peer && rank.LinkUnread)
			added = append(added, rank.Unread)
		}
	}
	return added
}

type unreadFactKinds uint8

const (
	unreadOther unreadFactKinds = 1 << iota
	unreadPeer
	unreadConflict
)

type facts struct {
	names []string
	notes map[string]factNote
	kinds unreadFactKinds
}

type factNote struct {
	cause string
	pull  int
}

func factOf(fact, cause string, pull int) facts {
	var f facts
	f.add(fact, cause, pull)
	return f
}

func (f *facts) add(fact, cause string, pull int) { f.addRead(fact, cause, pull, false) }

func (f *facts) addRead(fact, cause string, pull int, peer bool) {
	kind := unreadOther
	if peer {
		kind = unreadPeer
	}
	f.addKind(fact, cause, pull, kind)
}

func (f *facts) addKind(fact, cause string, pull int, kind unreadFactKinds) {
	if fact == "" {
		return
	}
	f.kinds |= kind
	if !slices.Contains(f.names, fact) {
		f.names = append(f.names, fact)
	}
	note := f.notes[fact]
	if note.cause == "" {
		note.cause = cause
	}
	if note.pull == 0 {
		note.pull = pull
	}
	if note != (factNote{}) {
		if f.notes == nil {
			f.notes = map[string]factNote{}
		}
		f.notes[fact] = note
	}
}

func (f facts) causes() map[string]string {
	var causes map[string]string
	for fact, note := range f.notes {
		if note.cause != "" {
			if causes == nil {
				causes = map[string]string{}
			}
			causes[fact] = note.cause
		}
	}
	return causes
}

func (f facts) pulls() map[string]int {
	var pulls map[string]int
	for fact, note := range f.notes {
		if note.pull != 0 {
			if pulls == nil {
				pulls = map[string]int{}
			}
			pulls[fact] = note.pull
		}
	}
	return pulls
}

func (f *facts) merge(g facts) {
	f.kinds |= g.kinds
	for _, fact := range g.names {
		f.addKind(fact, g.notes[fact].cause, g.notes[fact].pull, 0)
	}
}

func (f facts) clone() facts {
	return facts{names: slices.Clone(f.names), notes: maps.Clone(f.notes), kinds: f.kinds}
}

func (w *window) unreadFact(q int) (string, string) {
	p := w.prs[q]
	queue, cause := fmt.Sprintf("the queue of #%d", p.Number), p.UnreadCauses[UnreadQueue]
	if !w.mayLandOnDefault(q) || QueuePlaceUnread(p) && !w.flying[q] && w.refusedOutsideQueue(q) {
		return queue, cause
	}
	unread := w.unread(q)
	switch {
	case unread && (!w.trunkKnown[q] || w.chain[q] == nil || w.stackUnread(q)):
		return fmt.Sprintf("the stack of #%d", p.Number), p.UnreadCauses[UnreadStack]
	case unread && w.strictQueueUnread[q]:
		return queue, cause
	case unread && w.draftUnread(q), w.memberDraftUnread(q):
		return w.unreadLayer[q].Unread, w.unreadLayer[q].Cause
	case unread && w.readiness[q].Unread != "":
		return w.readiness[q].Unread, w.readiness[q].Cause
	case w.botUnread(q) != "":
		return w.botUnread(q), w.takes[q].cause
	case unread || !QueuePlaceUnread(p):
		return fmt.Sprintf("the stack of #%d", p.Number), p.UnreadCauses[UnreadStack]
	}
	return queue, cause
}

// UnreadRankFact names the read that p's delivery rank waits on while it is not known: Rank.Unread,
// or the delivery rank of p where Rank.Unread is empty. The window and the merge bot's answer of
// whether it takes p (BotTake.Unread) both give this name, so a check run names the read once.
func UnreadRankFact(p PullRequest) string {
	if p.Rank.Unread != "" {
		return p.Rank.Unread
	}
	return fmt.Sprintf("the delivery rank of #%d", p.Number)
}

// addPeerUnread adds to f the fact that decides whether pull request q.q holds, and whether that
// fact is another pull request's GitHub read (peer): a ready pull request that waits only for such
// reads keeps its held label until their bound (boundPeerReads). A draft whose state is not read
// now waits on its state read (unreadLayer), as the same pull request's unread state does where it
// is no draft.
func (w *window) addPeerUnread(f *facts, q question) (string, []string) {
	fact, cause := w.unreadFact(q.q)
	p := w.prs[q.q]
	peer := false
	if !w.queueUnread(q.q) {
		r := w.readiness[q.q]
		if w.draftUnread(q.q) || w.memberDraftUnread(q.q) {
			r = w.unreadLayer[q.q]
		}
		switch r.Fact {
		case UnreadState, UnreadChecks, UnreadMergeability:
			peer = fact == r.Unread
		default:
			peer = p.Rank.LinkUnread && fact != "" && fact == w.botUnread(q.q)
		}
	}
	f.addRead(fact, cause, p.Number, peer)
	beside := w.alsoUnread(q.q, fact)
	for _, also := range beside {
		f.add(also.fact, also.cause, p.Number)
	}
	return w.splitLower(q.q, fact, beside)
}

func (w *window) addUnreadFact(f *facts, q, pull int) (string, []string) {
	fact, cause := w.unreadFact(q)
	f.add(fact, cause, pull)
	beside := w.alsoUnread(q, fact)
	for _, also := range beside {
		f.add(also.fact, also.cause, pull)
	}
	return w.splitLower(q, fact, beside)
}

func (w *window) splitLower(q int, fact string, beside []lowerRead) (string, []string) {
	var names []string
	for _, also := range beside {
		names = append(names, also.fact)
	}
	if w.takes != nil && slices.ContainsFunc(w.takes[q].lower, func(lower lowerRead) bool { return lower.fact == fact }) {
		return "", append([]string{fact}, names...)
	}
	return fact, names
}

func recordAsked(asked map[string]int, number int, facts ...string) map[string]int {
	for _, fact := range facts {
		if fact == "" {
			continue
		}
		if asked == nil {
			asked = map[string]int{}
		}
		if _, held := asked[fact]; !held {
			asked[fact] = number
		}
	}
	return asked
}

func mergeAsked(into, from map[string]int) map[string]int {
	for fact, number := range from {
		if into == nil {
			into = map[string]int{}
		}
		if _, held := into[fact]; !held {
			into[fact] = number
		}
	}
	return into
}

func (w *window) mergeOwnAsked(into, from map[string]int) map[string]int {
	for fact, number := range from {
		if into == nil {
			into = map[string]int{}
		}
		if held, ok := into[fact]; !ok || held != number && w.ownsFact(number, fact) && !w.ownsFact(held, fact) {
			into[fact] = number
		}
	}
	return into
}

func (w *window) ownsFact(number int, fact string) bool {
	q := w.byNumber(number)
	if q < 0 {
		return false
	}
	at, placed := w.placed[q]
	return fact == queueFactName(number) || fact == w.unreadLayer[q].Unread || fact == w.readiness[q].Unread ||
		placed && fact == at.Unread || w.s.Bot != nil && fact == w.s.Bot.Takes[number].Unread
}

func (w *window) canDeferPeerRead(i int) bool {
	p := w.prs[i]
	if !w.readiness[i].Ready || QueuePlaceUnread(p) {
		return false
	}
	if w.s.Bot == nil {
		return true
	}
	take, answered := w.botTake(i)
	o := p.gitHubReadinessAt(w.bases[p.BaseRef])
	return o != nil && o.Conflict == MergeableYes && (!answered || take.Take)
}

func compareFacts(a, b string) int {
	for a != b {
		ap, an, aHas := strings.Cut(a, "#")
		bp, bn, bHas := strings.Cut(b, "#")
		if !aHas || !bHas || ap != bp {
			break
		}
		ai, bi := factNumberEnd(an), factNumberEnd(bn)
		if ai == 0 || bi == 0 {
			break
		}
		if n := cmp.Compare(ai, bi); n != 0 {
			return n
		}
		if n := cmp.Compare(an[:ai], bn[:bi]); n != 0 {
			return n
		}
		a, b = an[ai:], bn[bi:]
	}
	return cmp.Compare(a, b)
}

func factNumberEnd(s string) int {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	return i
}
