package fanouttest

import (
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// covers follows the router, where a > stands for one token or more.
func covers(form, subject string) bool {
	return contracts.FilterCovers(form, subject) && strings.Count(form, ".") <= strings.Count(subject, ".") && (!contracts.IsGithubNamedOnlySubject(subject) || contracts.NamesGithubNamedOnlyKind(form))
}

// owes tells whether a message on subject is for the list's session while no later list of it stands in the log.
// Mail that names one session is for that one alone, whatever any list says and after its own end too.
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

// followers finds whom the lists that stand owe a message, for many messages.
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
// day to its entry. Absent have no entry and count from their time on the day.
type ListsStood struct {
	Changes       int64   `json:"changes"`
	Absent        int64   `json:"absent"`
	LatestSeconds float64 `json:"latest_seconds"`
	Gained        int64   `json:"gained"`
	Dropped       int64   `json:"dropped"`
}

// listChange is a list of a session that changes its own in the window: its place among the window's lists, and how
// many of the window's messages come before it on the day.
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

// told are the topics of the change that the read service writes into a list: it leaves out the session's own names
// and refuses some others.
func (c listChange) told() []string {
	if c.kind() != ListKind {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(c.list.Topics), func(topic string) bool { return native.FollowRefusal(c.list.Session, topic) != native.Refusal{} })
}

// listChanges are the lists of each session that changes its own in the window, first the one that stands at the
// start, which is nil where none does. A change that the read service need not write is none.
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

// listClocks is how far the clock of the log's leader can be behind that of the program that plays the day.
const listClocks = time.Second

// stood finds for each list of the window, in each set, the number of the entry by which it came into the log in a
// load that began at began, and how many changes have none. entries are those of each session, in the log's order. An
// entry is that of a change where it has what the change took on and lacks what it took off, since the service can have
// left out other topics, and where the log stored it after the change, but for listClocks: an older one can look the
// same. So can that of a later change which did the same again once it was undone. Two changes that were written at
// once can so have one entry.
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

// madeAgain is the first of a session's changes that does what their first one did after another undid that, or nil.
// told are the topics before the first one and then those of each.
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

// shows tells whether topics have what a change from was to is took on, and lack what it took off.
func shows(topics, was, is []string) bool {
	return !slices.ContainsFunc(is, func(topic string) bool { return !slices.Contains(was, topic) && !slices.Contains(topics, topic) }) &&
		!slices.ContainsFunc(was, func(topic string) bool { return !slices.Contains(is, topic) && slices.Contains(topics, topic) })
}

// byLog tells for each session, and each message on which the log's order and the day's differ, whether the log's
// owes it the message.
func (w *Window) byLog() map[string]map[uint64]bool {
	if w.listSeqs == nil {
		return nil
	}
	var subjects []string
	for _, r := range w.Records {
		if r.Message != nil {
			subjects = append(subjects, r.Message.Subject)
		}
	}
	sets, differs := w.Arrangement.Sets, map[string]map[uint64]bool{}
	for session, changes := range w.listChanges() {
		for set := range sets {
			logged := slices.Clone(changes)
			for i := 1; i < len(logged); i++ {
				if seq := w.listSeqs[logged[i].place*sets+set]; seq != 0 {
					logged[i].before = sort.Search(len(subjects), func(m int) bool { return w.written[m*sets+set] > seq })
				}
				logged[i].before = max(logged[i].before, logged[i-1].before)
			}
			of := map[uint64]bool{}
			for i := range changes {
				for m := min(changes[i].before, logged[i].before); m < max(changes[i].before, logged[i].before); m++ {
					if owes := newestAt(logged, m).owes(subjects[m]); owes != newestAt(changes, m).owes(subjects[m]) {
						of[w.written[m*sets+set]] = owes
					}
				}
			}
			if len(of) > 0 {
				differs[SetName(session, set, sets)] = of
			}
		}
	}
	return differs
}

func newestAt(changes []listChange, message int) *ReplayList {
	for _, c := range slices.Backward(changes) {
		if c.before <= message {
			return c.list
		}
	}
	return nil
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
	for _, of := range j.w.byLog() {
		for _, owes := range of {
			if owes {
				j.out.Lists.Gained++
			} else {
				j.out.Lists.Dropped++
			}
		}
	}
}
