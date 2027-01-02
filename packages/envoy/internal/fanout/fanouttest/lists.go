package fanouttest

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func covers(form, subject string) bool {
	return contracts.FilterCovers(form, subject) && strings.Count(form, ".") <= strings.Count(subject, ".") && (!contracts.IsGithubNamedOnlySubject(subject) || contracts.NamesGithubNamedOnlyKind(form))
}

func (l *ReplayList) owes(subject string) bool {
	if l == nil {
		return false
	}
	if to, isDirect := addresseeOf(subject); isDirect {
		return to == l.Session
	}
	return l.Kind == ListKind && slices.ContainsFunc(l.Topics, func(topic string) bool {
		return slices.ContainsFunc(contracts.TopicForms(topic), func(form string) bool { return covers(form, subject) })
	})
}

// Away is what a load leaves of the day whose sessions are away (Arrangement.Away): each copy is owed by the lists
// as they stood at At, the load's start. LeftOut are the day's list changes after it, and DayCopies the copies that
// the day made with them. Waiting are those that stand in the mailboxes for the sessions' return. All count every
// set.
type Away struct {
	At        time.Time `json:"at"`
	LeftOut   int64     `json:"lists_left_out"`
	Waiting   int64     `json:"waiting"`
	DayCopies int64     `json:"day_copies"`
}

type followers struct {
	listed map[string]int32
	by     map[string][]int32
	wide   []wideForm
	known  map[string][]int32
}

type wideForm struct{ literal, form string }

func followersOf(sessions []string, standing map[string]*ReplayList) *followers {
	f := &followers{listed: map[string]int32{}, by: map[string][]int32{}, known: map[string][]int32{}}
	for i, session := range sessions {
		list := standing[session]
		if list == nil || list.Kind != ListKind {
			continue
		}
		f.listed[session] = int32(i)
		for _, topic := range list.Topics {
			for _, form := range contracts.TopicForms(topic) {
				if wild := strings.IndexAny(form, "*>"); wild >= 0 && f.by[form] == nil {
					f.wide = append(f.wide, wideForm{form[:wild], form})
				}
				f.by[form] = append(f.by[form], int32(i))
			}
		}
	}
	return f
}

func (f *followers) of(subject string) []int32 {
	if to, isKnown := f.known[subject]; isKnown {
		return to
	}
	var to []int32
	if session, isDirect := addresseeOf(subject); isDirect {
		if i, isListed := f.listed[session]; isListed {
			to = []int32{i}
		}
	} else {
		to = slices.Clone(f.by[subject])
		for _, w := range f.wide {
			if strings.HasPrefix(subject, w.literal) && covers(w.form, subject) {
				to = append(to, f.by[w.form]...)
			}
		}
	}
	slices.Sort(to)
	f.known[subject] = slices.Compact(to)
	return f.known[subject]
}

// ListsStood compares the day's list changes, in every set, with the entries by which the read service wrote them.
// The log's order decides who gets a message, so each change counts from its entry on: Gained are the copies that
// are owed only for that, and Dropped those that are not. LatestSeconds is the longest time from a change on the
// day to its entry. Absent have no entry and count from their time on the day. Waited are the copies of mail on a
// session's own names that the log took before the session's first entry: fan-out gives it that mail then, so they
// are owed, but the wait was the session's, so no time from the log counts them.
type ListsStood struct {
	Changes       int64   `json:"changes"`
	Absent        int64   `json:"absent"`
	LatestSeconds float64 `json:"latest_seconds"`
	Gained        int64   `json:"gained"`
	Dropped       int64   `json:"dropped"`
	Waited        int64   `json:"waited,omitempty"`
}

// KnownFault are the copies, and the gaps for mail to subagents, that fan-out writes from before a new session's first
// entry and that nobody is owed. The README says why none of them is a miss, and how each becomes one.
type KnownFault struct {
	Copies   int64    `json:"copies"`
	Gaps     int64    `json:"gaps"`
	Examples []string `json:"examples,omitempty"`
}

// WaitedTimes is for the copies of ListsStood.Waited, from when the log stored their session's first entry. They are
// apart since no bar holds for them. Unknown are those of a record that lacks that time. Session and LogSeq name the
// copy that took longest.
type WaitedTimes struct {
	Copies  int64   `json:"copies"`
	Unknown int64   `json:"unknown"`
	Median  float64 `json:"median"`
	P99     float64 `json:"p99"`
	Most    float64 `json:"most"`
	Session string  `json:"session"`
	LogSeq  uint64  `json:"log_seq"`
}

type listChange struct {
	list          *ReplayList
	place, before int
}

func (c listChange) kind() string {
	if c.list == nil {
		return ""
	}
	return c.list.Kind
}

func (c listChange) told() []string {
	if c.kind() != ListKind {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(c.list.Topics), func(topic string) bool { return native.FollowRefusal(c.list.Session, topic) != native.Refusal{} })
}

func (w *Window) listChanges() map[string][]listChange {
	all := map[string][]listChange{}
	for i := range w.Standing {
		all[w.Standing[i].Session] = []listChange{{list: &w.Standing[i]}}
	}
	place, messages := 0, 0
	for _, r := range w.Records {
		if r.List == nil {
			messages++
			continue
		}
		c := listChange{list: r.List, place: place, before: messages}
		place++
		of := all[r.List.Session]
		if of == nil {
			of = []listChange{{}}
		}
		if last := of[len(of)-1]; last.kind() != c.kind() || !sameTopics(last.told(), c.told()) {
			of = append(of, c)
		}
		all[r.List.Session] = of
	}
	for session, of := range all {
		if len(of) == 1 {
			delete(all, session)
		}
	}
	return all
}

func sameTopics(a, b []string) bool {
	missingIn := func(all []string) func(string) bool {
		return func(topic string) bool { return !slices.Contains(all, topic) }
	}
	return !slices.ContainsFunc(a, missingIn(b)) && !slices.ContainsFunc(b, missingIn(a))
}

const listClocks = time.Second

func (w *Window) stood(began time.Time, entries map[string][]route.ListEntry) (seqs []uint64, absent int, err error) {
	sets, lists := w.Arrangement.Sets, 0
	for _, r := range w.Records {
		if r.List != nil {
			lists++
		}
	}
	seqs = make([]uint64, lists*sets)
	for session, changes := range w.listChanges() {
		for set := range sets {
			told := make([]ReplayList, len(changes))
			for i, c := range changes {
				if told[i], err = w.ListIn(set, ReplayList{Session: session, Topics: c.told()}); err != nil {
					return nil, 0, err
				}
			}
			rest := entries[SetName(session, set, sets)]
			for i, c := range changes[1:] {
				from, until := began.Add(c.list.Time.Sub(w.Start)-listClocks), time.Unix(0, math.MaxInt64)
				if again := madeAgain(changes[i+1:], told[i:]); again != nil {
					until = began.Add(again.Time.Sub(w.Start))
				}
				at := slices.IndexFunc(rest, func(e route.ListEntry) bool {
					stored := time.Unix(0, e.StoredAt)
					return !stored.Before(from) && stored.Before(until) && e.Kind == c.kind() && shows(e.Topics, told[i].Topics, told[i+1].Topics)
				})
				if at < 0 {
					absent++
					continue
				}
				rest = rest[at:]
				seqs[c.place*sets+set] = rest[0].Seq
			}
		}
	}
	return seqs, absent, nil
}

func madeAgain(changes []listChange, told []ReplayList) *ReplayList {
	undone := false
	for i, c := range changes {
		holds := c.kind() == changes[0].kind() && shows(told[i+1].Topics, told[0].Topics, told[1].Topics)
		if holds && undone {
			return c.list
		}
		undone = !holds
	}
	return nil
}

func shows(topics, was, is []string) bool {
	return !slices.ContainsFunc(is, func(topic string) bool { return !slices.Contains(was, topic) && !slices.Contains(topics, topic) }) &&
		!slices.ContainsFunc(was, func(topic string) bool { return !slices.Contains(is, topic) && slices.Contains(topics, topic) })
}

type listMark uint8

const (
	markDropped listMark = iota + 1
	markGained
	markWaited
)

type newcomer struct {
	first            route.ListEntry
	list             *ReplayList
	direct, subagent uint64
}

func (w *Window) newcomerOf(session string, set int, changes []listChange, first route.ListEntry) newcomer {
	n := newcomer{first: first, list: &ReplayList{Session: session, Kind: first.Kind}}
	for _, c := range changes[1:] {
		n.first.Seq = cmp.Or(n.first.Seq, w.listSeqs[c.place*w.Arrangement.Sets+set])
		told := c.told()
		inSet, _ := w.ListIn(set, ReplayList{Session: session, Topics: told})
		for i, topic := range inSet.Topics {
			if slices.Contains(first.Topics, topic) {
				n.list.Topics = append(n.list.Topics, told[i])
			}
		}
	}
	n.direct, n.subagent = n.first.Seq, n.first.Seq
	return n
}

func (w *Window) byLog(firsts map[string]route.ListEntry) {
	if w.listSeqs == nil {
		return
	}
	own, subagents := map[string][]int{}, map[string][]int{}
	for _, r := range w.Records {
		if r.Message == nil {
			continue
		}
		if session, isDirect := addresseeOf(r.Message.Subject); isDirect {
			of := own
			if _, isSubagents := contracts.TaskSubagentTopicOwner(r.Message.Subject); isSubagents {
				of = subagents
			}
			of[session] = append(of[session], len(w.subjects))
		}
		w.subjects = append(w.subjects, r.Message.Subject)
	}
	sets := w.Arrangement.Sets
	w.marks, w.newcomers = map[string]map[uint64]listMark{}, map[string]newcomer{}
	for session, changes := range w.listChanges() {
		for set := range sets {
			name, marks := SetName(session, set, sets), map[uint64]listMark{}
			at := func(message int) uint64 { return w.written[message*sets+set] }
			past := func(seq uint64) int {
				return sort.Search(len(w.subjects), func(message int) bool { return at(message) > seq })
			}
			day, logged, next := changes, slices.Clone(changes), 1
			n := w.newcomerOf(session, set, changes, firsts[name])
			isNew := changes[0].list == nil && n.first.Seq != 0
			if isNew {
				day = slices.Insert(slices.Clone(changes), 1, changes[1])
				logged, next = slices.Insert(logged, 1, listChange{list: n.list, before: past(n.first.Seq)}), 2
			}
			for i := next; i < len(logged); i++ {
				if seq := w.listSeqs[logged[i].place*sets+set]; seq != 0 {
					logged[i].before = past(seq)
				}
				logged[i].before = max(logged[i].before, logged[i-1].before)
			}
			for i := range day {
				for m := min(day[i].before, logged[i].before); m < max(day[i].before, logged[i].before); m++ {
					switch owes := newestAt(logged, m).owes(w.subjects[m]); {
					case owes == newestAt(day, m).owes(w.subjects[m]):
					case owes:
						marks[at(m)] = markGained
					default:
						marks[at(m)] = markDropped
					}
				}
			}
			if isNew {
				for _, m := range own[session] {
					if seq := at(m); seq < n.first.Seq {
						n.direct, marks[seq] = min(n.direct, seq), markWaited
					}
				}
				for _, m := range subagents[session] {
					n.subagent = min(n.subagent, at(m))
				}
				w.newcomers[name] = n
			}
			if len(marks) > 0 {
				w.marks[name] = marks
			}
		}
	}
}

func newestAt(changes []listChange, message int) *ReplayList {
	for _, c := range slices.Backward(changes) {
		if c.before <= message {
			return c.list
		}
	}
	return nil
}

type owedCopies struct {
	seqs            []uint64
	rested, omitted map[uint64]bool
}

func (o *owedCopies) isRested(seq uint64) bool { return o != nil && o.rested[seq] }

func owedTo(w *Window) (copies map[string]*owedCopies, flooded map[string]bool) {
	copies, flooded = map[string]*owedCopies{}, map[string]bool{}
	first, _ := w.Bounds()
	of := func(session string) *owedCopies {
		if copies[session] == nil {
			copies[session] = &owedCopies{rested: map[uint64]bool{}, omitted: map[uint64]bool{}}
		}
		return copies[session]
	}
	w.each(func(r WindowRecord, at []uint64) {
		fault := at[0] >= first && FaultEvent(r.Message.Subject)
		for i, to := range r.Message.To {
			for set, seq := range at {
				session := SetName(w.Sessions[to], set, w.Arrangement.Sets)
				owed := of(session)
				if w.marks[session][seq] != 0 || seq < w.newcomers[session].first.Seq {
					continue
				}
				owed.seqs = append(owed.seqs, seq)
				if r.Rested[i] {
					owed.rested[seq] = true
				}
				if r.Omitted[i] {
					owed.omitted[seq] = true
				}
				if fault {
					flooded[session] = true
				}
			}
		}
	})
	for session, marks := range w.marks {
		owed := of(session)
		for seq, mark := range marks {
			if mark != markDropped {
				owed.seqs = append(owed.seqs, seq)
			}
		}
		slices.Sort(owed.seqs)
	}
	return copies, flooded
}

const knownFaultStands = true

func (j *judge) byKnownFault(c StoredCopy) bool {
	n, isNew := j.w.newcomers[c.Session]
	if own, known := j.ownContext(c); !knownFaultStands || !isNew || known && !own {
		return false
	}
	if c.LogSeq == 0 {
		return c.Kind == native.SessionLiveGap && c.Reason == native.FanoutGapSubagentMailBeforeList && n.subagent < n.first.Seq
	}
	sets := j.w.Arrangement.Sets
	i, isOurs := slices.BinarySearch(j.w.written, c.LogSeq)
	return isOurs && n.direct <= c.LogSeq && c.LogSeq < n.first.Seq && SetName(n.list.Session, i%sets, sets) == c.Session && n.list.owes(j.w.subjects[i/sets])
}

func (j *judge) countKnownFault(c StoredCopy, slice int, of *Copies) {
	fault, what := &j.out.KnownFault, "a gap for its subagents' mail"
	if c.LogSeq == 0 {
		fault.Gaps++
	} else {
		fault.Copies++
		what = fmt.Sprintf("the copy of %d", c.LogSeq)
	}
	if _, known := j.ownContext(c); !known {
		of.NoContext++
	}
	if len(fault.Examples) < hostExamples {
		fault.Examples = append(fault.Examples, fmt.Sprintf("%s of slice %d holds %s at %d, from before its first list at %d", c.Session, slice, what, c.Seq, j.w.newcomers[c.Session].first.Seq))
	}
}

func (j *judge) waitedTimes() *WaitedTimes {
	var took []float64
	t := WaitedTimes{}
	for _, by := range j.by {
		for _, c := range by.stored {
			came := j.w.newcomers[c.Session].first.StoredAt
			if !c.Waited {
				continue
			}
			if came == 0 {
				t.Unknown++
				continue
			}
			took = append(took, time.Duration(c.StoredAt-came).Seconds())
			if last := took[len(took)-1]; len(took) == 1 || last > t.Most {
				t.Most, t.Session, t.LogSeq = last, c.Session, c.LogSeq
			}
		}
	}
	if len(took) == 0 && t.Unknown == 0 {
		return nil
	}
	slices.Sort(took)
	t.Copies, t.Median, t.P99 = int64(len(took)), percentile(took, 0.5), percentile(took, 1-LateShare)
	return &t
}

func (j *judge) judgeLists() {
	sets := j.w.Arrangement.Sets
	if j.w.listSeqs == nil {
		return
	}
	latest := math.Inf(-1)
	for _, changes := range j.w.listChanges() {
		for _, c := range changes[1:] {
			for _, seq := range j.w.listSeqs[c.place*sets : (c.place+1)*sets] {
				j.out.Lists.Changes++
				if seq == 0 {
					j.out.Lists.Absent++
				}
				if at, isLogged := j.loggedAt(seq); isLogged {
					latest = max(latest, time.Duration(at-j.l.Began.Add(c.list.Time.Sub(j.w.Start)).UnixNano()).Seconds())
				}
			}
		}
	}
	if !math.IsInf(latest, -1) {
		j.out.Lists.LatestSeconds = latest
	}
	for _, marks := range j.w.marks {
		for _, mark := range marks {
			switch mark {
			case markDropped:
				j.out.Lists.Dropped++
			case markGained:
				j.out.Lists.Gained++
			case markWaited:
				j.out.Lists.Waited++
			}
		}
	}
}
