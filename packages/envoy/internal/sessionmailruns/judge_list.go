package sessionmailruns

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type listKnown struct {
	// cutList is the newest try of a call that lost its connection without an answer. The call goes again, so it may count as
	// open until then or not: for another log, and for a removal that a heartbeat names. Neither has to count before the first
	// list under the present rights is there either.
	cutList *carried
	cutAt   time.Time
	mayWait map[string]bool
	// owesNames says that the sign-in is owed for the names of replaced sessions alone.
	owesNames bool
	// quiet are the topics that a list has brought without a word, since an own follow of them waits.
	quiet     map[string]bool
	moved     map[string]bool
	mayRepeat map[string]string
	// mayStillSay are the topics whose saved removal no list has named before a newer list had them again, until they are taken off anew.
	mayStillSay   map[string]bool
	mayStaySilent map[string]bool
	// carriedOn is the base of each try with changes that has no answer: once a newer list is taken in, the try can no longer have
	// ended a topic of the list in force.
	carriedOn map[string]*native.SessionListBase
	// mayHearOff are words of a heartbeat on topics that an open or cut call adds: the library may tell them, or leave them to the
	// answer of that call.
	mayHearOff map[string]offWord
	// toldOn are topics that the host has heard as taken on since it last asked for them.
	toldOn map[string]bool
	// neverHad are topics that a heartbeat has taken off and the library never had: a list that brings one ends that word.
	neverHad  map[string]bool
	logLostAt time.Time
	// carrying are the changes of each try that has no answer yet.
	carrying map[string][]string
	// mayPass are the topics of a move that may be told or not: the host has heard of them before this start, or follows them
	// by a word of its own.
	mayPass map[string]bool
	// While the host saves the end of a mark, a heartbeat may confirm the list, and need not.
	confirmedBefore, nothingBefore time.Time
	base                           *native.SessionListBase
	topics                         []string
	remembered                     bool
	listID                         string
	owesStart                      bool
	owesRights                     bool
	noList                         bool
	recovers                       bool
	mayRead                        bool
	isNew                          bool
	mark                           bool
	named                          []string
	// savedOff are the topics that the host has named and whose removal it has saved since.
	savedOff   map[string]bool
	knowsNamed bool
	asksHost   bool
	mayStart   bool
	// mayNames says that a heartbeat from after the last sign-in, and from before the last list, wants the names of replaced sessions: a sign-in
	// may go for it, and need not (rule 20). lastStart is the place of that sign-in among the calls.
	mayNames  bool
	lastStart int
	pastGaps  bool
	// markReady says that the mark could end once: a gap that comes behind that save does not hold it back.
	markReady  bool
	first      *native.SessionListBase
	signedAt   time.Time
	listAt     time.Time
	reconciles bool
	// mayAsk says that a late answer to an older heartbeat has named a higher list, or none, and mayRestate that it has named none.
	mayAsk, mayRestate bool
	// mayOweNames says that such an answer wants the names of replaced sessions.
	mayOweNames bool
	mailNoList  bool
	// untilStored says that mail has heard no_list and no list was stored since: a list goes for that alone.
	untilStored  bool
	noListAt     time.Time
	tries        map[string]carried
	otherLog     string
	otherLogSure bool
	otherLogLive bool
	storedAs     string
	stoodUnder   *ownStand
	// listWent says that a list for the rights has gone out since they came back to what they were: else the library keeps the one in
	// force.
	listWent   bool
	mayState   bool
	mayBeFirst *native.SessionListBase
	// changedRow counts the answers changed since a due list was stored: from the second on it goes again with rule 11's
	// growing pauses (rule 7).
	changedRow int
	// changedCarried counts those of them whose list carried a change: a library may count these alone for the next such list.
	changedCarried int
	// changeInRow says that a call with a change is among them: a sign-in that is stored ends a row of sign-ins alone.
	changeInRow bool
	// noneRow counts the changes that heard no_list. From the second on a change goes again only a pause after the whole list that
	// follows is stored (rule 7): changesFrom and changesUntil are the ends of that pause.
	noneRow                   int
	changesFrom, changesUntil time.Time
	changedLeast              int
	changedUntil              time.Time
	// statedRow counts the answers changed in a row to a list that only states the rights: a library may count these alone for its pauses.
	statedRow int
	// endsBefore are the ends that the host had saved before the start: a try of the program before can have brought one, until a list is
	// taken in.
	endsBefore map[string]bool
	// followsBefore are the topics whose follow waited at the start, until a whole list of this program has its answer: no library can tell
	// whether the service had put such a follow off.
	followsBefore map[string]bool
	// lateBeats and lateNothing are the heartbeats whose answers came after a newer one had gone out, and those that named nothing missing.
	lateBeats, lateNothing []time.Time
	newestTry              string
	overtaken              *overtaken
	givenUp                *overtaken
	// replaced are the tries whose place a sign-in has taken and that has no answer yet: a wait that the service names for one of them holds it.
	replaced map[string]bool
	// taking are the lists that the save which is out has with it.
	taking     []*adoption
	call       int
	settled    map[string]bool
	made       map[string]Change
	madeAt     map[string]time.Time
	idleLists  idleRow
	laterFrom  map[string]time.Time
	laterUntil map[string]time.Time
	adoptions  []*adoption
	saveOut    bool
	saveFrom   time.Time
	saveUntil  time.Time
	saveAgain  *News
	// namesAnswered holds the topics that the host has named although their follow had its answer: the host had not
	// saved that answer yet. A library may follow them once more.
	namesAnswered map[string]bool
	// namedNow are the changes that the host has named last. A save that strikes one of them since leaves its topic to the
	// library, which may hold it as a follow of its own (rule 7).
	namedNow   map[string]bool
	saveNow    *News
	words      map[string]string
	wordsHeard map[string]string
	toldAt     map[string]time.Time
	offSeq     map[string]uint64
	// offAt is when the library heard of a removal: an answer to a call from after that is newer, whatever its number.
	offAt         map[string]time.Time
	offLog        map[string]string
	strikes       map[string][]string
	followedAgain map[string]bool
	addsBack      *adoption
	// saveEnded is when the last save had its answer.
	saveEnded time.Time
	// mayTakeList is an answer that came while the save was out that a recovery is over, and that save is through.
	mayTakeList *adoption
	gate        *adoption
	afterFollow bool

	context       string
	restateFrom   time.Time
	restateBy     time.Time
	otherRightsBy time.Time
	// listMayWait is until when the next list may pause: a read has said that there is no list while a list was open.
	listMayWait  time.Time
	restated     map[string]time.Time
	restatedSent map[string]time.Time
	lastOff      map[string][]string
	// savedRow counts the answers in a row that named a removal although their call confirmed one, and savedAtOnce those after
	// which a list may go at once. savedFrom and savedUntil bound the pause before a list that goes only for that, and savedOnce
	// are the removals that such a call has confirmed.
	savedRow, savedAtOnce int
	savedFrom, savedUntil time.Time
	savedOnce             map[string]bool
	lost                  map[string]time.Time
	confirmedAt           time.Time
	confirmedHere         time.Time
	nothingAt             time.Time
	// nothingOwes says that a read was owed or out at the last heartbeat: the library may keep the time of before until its page.
	nothingOwes bool
	nothingSure time.Time
	// nothingSeen leaves out what only the answered place, or the place of a receipt that is out, shows.
	nothingSeen time.Time
	// pastFrom is when the read of the page went out that has gone past the gaps, and logNamedAt when another log was named. A
	// page from before that may end the mark or not (rules 7 and 9).
	pastFrom, logNamedAt time.Time
	// ownLog is the log of the last list that was taken in, and leftLogs are those that this program had before it. A late live copy has named
	// asksLeft of them at leftAt: one read is owed for that, or one sign-in goes in its place, once for each log that signedFor has not yet.
	ownLog, asksLeft    string
	leftAt              time.Time
	leftLogs, signedFor map[string]bool

	mayHearHandled string
	givenAs        map[string]*native.SessionMailCopy
}

type carried struct {
	// either says that the call may state the rights that came back before a connection stood, or only compare the lists.
	either bool
	// knew are the removals that the library had heard of when the call went out.
	knew map[string]time.Time
	// void says that the service has done nothing for this try.
	void    bool
	at      time.Time
	nth     int
	call    int
	request native.SessionListRequest
	ids     map[string][]string
}

type offWord struct {
	reason, log string
	seq         uint64
}

type adoption struct {
	at        native.SessionListBase
	topics    []string
	leavesOut map[string][]string
	off, on   map[string]string
	had       []string
	refused   []TopicWord
	settles   []string
	// maySettle are follows of the library's own that a whole list has named: its answer settles them, and they may go out again.
	maySettle []string
	changes   []string
	missing   []Missing
	open      map[string]time.Time
	// mayOff are topics whose loss may be told or not: only an own try without an answer can have brought them, and nobody was
	// told that they came.
	mayOff []string
	// maySayOff are topics whose loss may be told or not: an own end can have brought it although a newer follow waits, or a list had the
	// topic again while the word on its removal still waits to be saved.
	maySayOff []string
	// takenBack are topics whose return the save before this one could tell and did not: their loss may be told once more or not.
	takenBack []string
	// mayOn are topics that a heartbeat of the start had named as taken off: a library that passed it over sees no difference.
	mayOn []string
	// onAgain are topics that the list has again while the word on their removal still waits to be saved, and that a waiting follow explains:
	// the host may hear that they are on again, or only that its own follow stands.
	onAgain []string
	// restored are the topics that the host alone had: each is told, also if a follow of it waits (rule 7).
	restored map[string]bool
	// removals are the topics whose removal counts from this list on: the host may hear of them together with it.
	removals []string
	// elsewhere are the topics that came with this list and that no try of the library's own can have brought.
	elsewhere map[string]bool
}

func newListKnown() listKnown {
	return listKnown{
		endsBefore: map[string]bool{}, followsBefore: map[string]bool{}, replaced: map[string]bool{}, moved: map[string]bool{}, mayRepeat: map[string]string{}, mayStillSay: map[string]bool{}, offAt: map[string]time.Time{}, mayStaySilent: map[string]bool{}, neverHad: map[string]bool{}, mayWait: map[string]bool{}, quiet: map[string]bool{}, carrying: map[string][]string{}, carriedOn: map[string]*native.SessionListBase{}, mayHearOff: map[string]offWord{}, toldOn: map[string]bool{}, mayPass: map[string]bool{}, owesStart: true, owesRights: true, tries: map[string]carried{}, settled: map[string]bool{}, made: map[string]Change{}, laterFrom: map[string]time.Time{},
		restated: map[string]time.Time{}, restatedSent: map[string]time.Time{}, lost: map[string]time.Time{}, leftLogs: map[string]bool{}, signedFor: map[string]bool{},
		laterUntil: map[string]time.Time{}, words: map[string]string{}, wordsHeard: map[string]string{}, toldAt: map[string]time.Time{}, offSeq: map[string]uint64{}, offLog: map[string]string{}, strikes: map[string][]string{}, followedAgain: map[string]bool{}, givenAs: map[string]*native.SessionMailCopy{},
	}
}

func (w *world) startsWith(s Saved) {
	w.isNew, w.mark = s.IsNew, s.ListWasAsked
	w.confirmedAt, w.context = s.ListConfirmedAt, w.rights
	for _, c := range w.host.Changes {
		if !strings.HasPrefix(c.ID, "change-") {
			w.made[c.Topic] = c
		}
		w.endsBefore[c.ID] = c.Ends
		w.followsBefore[c.Topic] = w.followsBefore[c.Topic] || !c.Ends
	}
	w.lost = maps.Clone(w.openLosses)
	if w.lost == nil {
		w.lost = map[string]time.Time{}
	}
	if s.List != nil {
		at := s.List.At
		w.base, w.topics, w.remembered, w.ownLog = &at, slices.Clone(s.List.Topics), true, at.LogID
		for topic, why := range w.host.toldOff {
			w.words[topic], w.wordsHeard[topic], w.toldAt[topic], w.offLog[topic], w.offSeq[topic] = why, why, time.Now(), at.LogID, at.ListSeq
			w.mayRepeat[topic] = why
		}
	}
}

// newRights owes a list under the new rights. Rights that come back before a connection stands owe none, if this program
// has stored the list in force under them: a list may go for them, and need not (rule 6).
func (w *world) newRights() {
	clear(w.mayTake)
	if w.storedAs != "" && w.storedAs == w.rights && w.owesRights && w.stoodUnder != nil {
		w.owesRights, w.mayBeFirst, w.mayState, w.listWent = false, w.stoodUnder.first, true, false
		return
	}
	if !w.owesRights {
		w.stoodUnder = &ownStand{first: w.first}
	}
	w.owesRights, w.first, w.mayBeFirst, w.mayStart, w.mayState = true, nil, nil, false, false
	w.paceOf(native.SessionCallVerbList).least = 0
}

type ownStand struct{ first *native.SessionListBase }

func (w *world) takesPages(sentAt time.Time) bool {
	return !w.recovers && !w.owesRights && !sentAt.Before(w.signedAt)
}

func (w *world) tryOfThisList(c call) bool {
	t, ok := w.tries[c.requestID]
	return ok && t.call == w.call
}

func (w *world) stepsForward(c call) bool {
	isNew := func(g native.SessionGapID) bool { return !w.everConfirmed[gapName(g.GapID)] }
	return c.list != nil && w.afterFollow || w.replacesOpenList(c) || c.receipt != nil && w.paceOf(c.verb).repairs &&
		(slices.ContainsFunc(c.receipt.Gaps, isNew) || c.receipt.Places[sessionID].Seq > w.sentHighest)
}

func (w *world) judgeWishes(changes []Change) {
	for _, c := range changes {
		delete(w.toldOn, c.Topic)
	}
	left := func(answered bool) bool {
		return slices.ContainsFunc(w.host.Changes, func(c Change) bool {
			return !w.settled[c.ID] && !(answered && w.hasAnswered(c)) && !slices.ContainsFunc(changes, func(x Change) bool { return x.ID == c.ID })
		})
	}
	switch {
	case w.owesStart || w.owesRights:
	case !left(false):
		w.changedRow, w.changedLeast, w.changedCarried = 0, 0, 0
	case !left(true):
		w.changedLeast, w.changedCarried = 0, 0
	}
	w.afterFollow, w.changesFrom = true, time.Time{}
	w.check()
}

func (w *world) judgeList(c call) {
	r := c.list
	w.afterFollow = false
	if r.End != "" {
		w.judgeListEnd(c)
		return
	}
	if w.ending {
		w.fail("end for good", "%s goes out after the host ended the session", c)
	}
	w.judgeIdle(c, w.idleLists)
	if r.Start {
		w.starts[c.requestID] = true
		w.beatConn = w.known.conn
	} else if w.owesRights {
		w.statesRights[c.requestID] = true
	}
	if w.mayHaveGivenUp && !w.replacesOpenList(c) && !w.unfitTold[c.verb] {
		w.fail("standstill", "%s goes on with a list that the service called malformed, and the host has not heard of that", c)
	}
	w.mayHaveGivenUp = false
	if w.replacesOpenList(c) {
		p := w.paceOf(c.verb)
		p.before, w.otherLogSure, w.givenUp = p.tries, true, w.overtaken
		for id := range w.tries {
			w.replaced[id] = true
		}
		w.givesUpOpenList()
		w.base, w.owesStart = nil, true
	}
	w.letsOpenListEnd()
	either := w.mayState && w.reconciles
	if w.mayState && !either && len(r.Add)+len(r.Remove)+len(r.Saved) == 0 && !w.noList && !w.owesStart {
		w.owesRights, w.mayBeFirst, w.mayState, w.listWent = true, nil, false, true
	}
	if w.owesRights {
		w.stoodUnder = nil
	}
	if r.Start && !r.Whole {
		w.abandonsOpenList()
	}
	w.cutList = nil
	w.tries[c.requestID] = carried{either: either, knew: maps.Clone(w.offAt), call: w.call, at: time.Now(), nth: c.nth, request: *r, ids: w.idsOf(r)}
	w.newestTry, w.carriedOn[c.requestID] = c.requestID, r.Base
	clear(w.mayHearOff)
	for _, ids := range w.tries[c.requestID].ids {
		w.carrying[c.requestID] = append(w.carrying[c.requestID], ids...)
	}
	if r.Start && r.Base != nil && !r.Whole && !w.owesStart && w.mayNames {
		w.owesStart, w.owesNames = true, true
	}
	if r.Start && r.Base != nil && !r.Whole && !w.owesStart && w.untilStored && w.mailNoList {
		w.owesStart = true
	}
	if r.Start && r.Base == nil && !w.owesStart && w.asksLeft != "" && !w.signedFor[w.asksLeft] {
		w.signedFor[w.asksLeft], w.asksLeft, w.mayStart = true, "", true
	}
	if r.Start && r.Base == nil && w.mayStart && (!w.owesStart || w.owesNames) {
		w.base, w.owesStart = nil, true
	}
	if r.Start && w.mayOweNames && !w.owesStart {
		w.owesNames, w.owesStart = true, true
	}
	w.judgeBase(c)
	if r.Start != (w.owesStart || r.Whole) {
		w.fail("sign-in", "%s has start %v, and a sign-in is owed: %v", c, r.Start, w.owesStart)
	}
	if r.NewSession != w.isNew {
		w.fail("sign-in", "%s says new session %v, want %v", c, r.NewSession, w.isNew)
	}
	signs := w.owesStart || w.owesRights
	restates := w.context != w.rights && !signs && !w.noList
	if restates && time.Now().Before(w.restateFrom.Add(-clockGrain)) && !w.untilStored && !w.mayRestate && !w.hasOwnWords() && len(w.words) == 0 {
		w.fail("waits", "%s states the rights again %s before its ten minutes are over", c, w.restateFrom.Sub(time.Now()))
	}
	if carries := len(r.Add)+len(r.Remove) > 0; carries && !r.Whole && time.Now().Before(w.changesFrom) {
		w.fail("waits", "%s goes out %s before the pause after no_list is over", c, w.changesFrom.Sub(time.Now()))
	}
	if restates && len(r.Add)+len(r.Remove)+len(r.Saved) > 0 {
		w.fail("sign-in", "%s carries a change over a list with other rights, and the own rights are not stated", c)
	}
	switch {
	case w.noList:
		w.judgeWholeList(c)
		return
	case r.Whole:
		w.fail("whole list", "%s is a whole list, and the service has not said that it has none", c)
		return
	case signs && len(r.Add)+len(r.Remove) > 0:
		w.fail("sign-in", "%s carries a change before the sign-in is stored", c)
		return
	case w.gate != nil:
		w.fail("add back", "%s goes out before the host has saved which topics are added back", c)
	case w.addsBack != nil:
		w.fail("add back", "%s goes out before the host has named its topics", c)
	}
	for _, topic := range r.Add {
		w.judgeWish(c, topic, false)
	}
	for _, topic := range r.Remove {
		w.judgeWish(c, topic, true)
	}
	w.judgeWhatIsSaved(c)
	if !signs && !restates && len(r.Add)+len(r.Remove) == 0 && len(r.Saved) > 0 && !w.reconciles && !w.untilStored && time.Now().Before(w.savedFrom.Add(-clockGrain)) {
		w.fail("waits", "%s goes only for what the host has saved, %s before its pause is over", c, time.Until(w.savedFrom))
	}
	if !signs && !restates && len(r.Add)+len(r.Remove)+len(r.Saved) == 0 && !w.reconciles && !w.mayAsk && !w.untilStored {
		w.fail("sign-in", "%s carries nothing, and nothing asks for it", c)
	}
}

func (w *world) hasOwnWords() bool {
	for topic := range w.words {
		if names(w.lastOff, topic) {
			return true
		}
	}
	return slices.ContainsFunc(w.host.Changes, func(c Change) bool { return !w.settled[c.ID] })
}

// abandonsOpenList leaves out a call without a sign-in as a sign-in takes its place, for another log or for the names of
// replaced sessions: of its answers only a wait that the service names still counts (rules 11 and 13).
func (w *world) abandonsOpenList() {
	for id, t := range w.tries {
		if !t.request.Start {
			delete(w.tries, id)
			w.replaced[id] = true
		}
	}
}

func (w *world) judgeBase(c call) {
	r := c.list
	switch {
	case (r.Base == nil) != (w.base == nil):
		w.fail("sign-in", "%s has a base %v, and the host has saved one %v", c, r.Base != nil, w.base != nil)
	case r.Base != nil && *r.Base != *w.base:
		w.fail("sign-in", "%s has the base %v, want %v", c, *r.Base, *w.base)
	}
}

func (w *world) waiting(topic string) []Change {
	var out []Change
	for _, c := range w.host.Changes {
		if c.Topic == topic && !w.settled[c.ID] {
			out = append(out, c)
		}
	}
	own, ok := w.made[topic]
	if ok && !w.settled[own.ID] && !slices.ContainsFunc(out, func(c Change) bool { return c.ID == own.ID }) {
		out = append([]Change{own}, out...)
	}
	return out
}

// mayHaveBeenTaken says that a try with this change has no answer. An older word of a topic explains a difference only as
// long: what an answered try has brought stands in its own list.
func (w *world) mayHaveBeenTaken(c Change) bool {
	for id, ids := range w.carrying {
		if !slices.Contains(ids, c.ID) {
			continue
		}
		base := w.carriedOn[id]
		if c.Ends && ((base == nil) != (w.base == nil) || base != nil && (base.LogID != w.base.LogID || base.ListSeq != w.base.ListSeq)) {
			continue
		}
		return true
	}
	return false
}

// explains says whether a waiting change explains what a list says of the topic: a follow that it is there, and an end
// that it is not.
func (w *world) explains(topic string, isGone bool) bool {
	off := w.wordsHeard[topic] != "" && w.toldAt[topic].IsZero()
	waits := w.waiting(topic)
	return slices.ContainsFunc(waits, func(c Change) bool {
		return c.Ends == isGone && (!off || c.Ends || !c.WasFollowed) && (c.ID == waits[len(waits)-1].ID || w.mayHaveBeenTaken(c))
	})
}

func (w *world) counts(topic string) bool {
	ends := w.wordsHeard[topic] != "" && w.toldAt[topic].IsZero()
	return slices.ContainsFunc(w.waiting(topic), func(c Change) bool { return !ends || c.Ends || !c.WasFollowed })
}

// idsOf says which waiting changes a list carries. A whole list carries the last follow of each topic that it names, with what waits before
// that follow, and no end behind it (rule 7).
func (w *world) idsOf(r *native.SessionListRequest) map[string][]string {
	out := map[string][]string{}
	for i, topic := range slices.Concat(r.Add, r.Remove) {
		out[topic] = nil
		var ids []string
		for _, c := range w.waiting(topic) {
			if ids = append(ids, c.ID); c.Ends == (i >= len(r.Add)) {
				out[topic] = slices.Clone(ids)
			}
		}
	}
	return out
}

func (w *world) judgeWish(c call, topic string, ends bool) {
	word := w.data.shortTopic(topic)
	waits := w.waiting(topic)
	if (w.wordsHeard[topic] != "" && w.toldAt[topic].IsZero() && !w.mayWait[topic] && !w.mayStaySilent[topic] || w.savesARemoval(topic)) && !ends {
		w.fail("told", "%s follows %s before the host has saved that it was taken off", c, word)
	}
	switch {
	case len(waits) == 0 && w.namesAnswered[topic] && !ends:
	case len(waits) == 0:
		w.fail("wish", "%s changes %s, and no word of the host waits for that", c, word)
	case waits[len(waits)-1].Ends != ends:
		w.fail("wish", "%s changes %s against the newest word of the host", c, word)
	case !ends && time.Now().Before(w.laterFrom[topic]):
		w.fail("waits", "%s names %s %s before the service can judge it", c, word, w.laterFrom[topic].Sub(time.Now()))
	}
	if ends {
		w.noLongerWaits(topic)
	}
}

// laterFor is when a topic that the service could not judge goes out again. An end of it goes at once.
func (w *world) laterFor(topic string) time.Time {
	if waits := w.waiting(topic); len(waits) > 0 && waits[len(waits)-1].Ends {
		return time.Time{}
	}
	return w.laterUntil[topic]
}

func (w *world) untold() []string {
	return slices.DeleteFunc(slices.Collect(maps.Keys(w.wordsHeard)), func(topic string) bool { return !w.toldAt[topic].IsZero() })
}

// noLongerWaits ends the time that the service has named for a topic in `later`.
func (w *world) noLongerWaits(topic string) {
	delete(w.laterFrom, topic)
	delete(w.laterUntil, topic)
	delete(w.putOff, topic)
}

// waitInLater are the followed topics that the list lacks and that the service could not judge yet, also where a program before this one has
// heard so. A whole list has to name those that the session may have followed before (must). It may name each (may), and also each follow that
// waited at the start.
func (w *world) waitInLater() (must, may []string) {
	topics := map[string]bool{}
	for _, c := range w.host.Changes {
		topics[c.Topic] = true
	}
	for topic := range w.made {
		topics[topic] = true
	}
	for topic := range inOrder(topics) {
		waits := w.waiting(topic)
		if len(waits) == 0 || waits[len(waits)-1].Ends || slices.Contains(w.topics, topic) {
			continue
		}
		isOwn := slices.ContainsFunc(waits, func(c Change) bool { return c.ID == w.made[topic].ID })
		before := isOwn || w.host.List != nil && slices.Contains(w.host.List.Topics, topic) || slices.ContainsFunc(waits, func(c Change) bool { return c.WasFollowed })
		_, waitsHere := w.laterFrom[topic]
		if _, waited := w.putOff[topic]; before && (waitsHere || waited) {
			must = append(must, topic)
		}
		if _, isPutOff := w.laterUntil[topic]; isPutOff || isOwn || w.followsBefore[topic] || slices.Contains(must, topic) {
			may = append(may, topic)
		}
	}
	return must, may
}

func (w *world) judgeWhatIsSaved(c call) {
	for _, topic := range c.list.Saved {
		if _, heard := w.words[topic]; !heard && !w.mayStillSay[topic] && (w.wordsHeard[topic] != "" || !w.host.toldMoves[topic] && !w.moved[topic]) {
			w.fail("told", "%s says that the host has saved the word on %s, and none stands that it has saved", c, w.data.shortTopic(topic))
		}
	}
}

func (w *world) judgeWholeList(c call) {
	w.judgeWhatIsSaved(c)
	r := c.list
	must, may := w.waitInLater()
	named, mayName, off := w.namedStill()
	may = append(may, mayName...)
	names := func(topics []string) bool {
		return sameTopics(topics, slices.DeleteFunc(slices.Clone(r.Add), func(topic string) bool { return slices.Contains(may, topic) && !slices.Contains(topics, topic) }))
	}
	switch {
	case !r.Whole:
		w.fail("whole list", "%s is no whole list, and the service has none", c)
	case !w.isNew && !w.host.ListWasAsked:
		w.fail("whole list", "%s goes out before the host has saved that the list was asked for", c)
	case w.base != nil && w.remembered && !names(w.topics) && !names(slices.Concat(w.topics, w.untold())):
		w.fail("whole list", "%s has %v, and the list of its base has %v", c, w.short(r.Add), w.short(w.topics))
	case w.base != nil && w.remembered && slices.ContainsFunc(must, func(topic string) bool { return !slices.Contains(r.Add, topic) }):
		w.fail("whole list", "%s has %v, and %v wait for the service to judge them, which this session has followed before", c, w.short(r.Add), w.short(must))
	case w.base == nil && !w.knowsNamed:
		w.fail("whole list", "%s goes out, and the host has not named its topics", c)
	case w.base == nil && slices.ContainsFunc(r.Add, func(topic string) bool { return slices.Contains(off, topic) }):
		w.fail("whole list", "%s has %v, and the removal of %v is saved or being saved", c, w.short(r.Add), w.short(off))
	case w.base == nil && !names(named):
		w.fail("whole list", "%s has %v, and the host has named %v", c, w.short(r.Add), w.short(named))
	case w.base == nil && w.host.notKnown:
		w.fail("whole list", "%s goes out before the host has saved that its follows are gone", c)
	}
}

// namedStill are the topics that the host has named, without those whose removal was being saved then or is now (off): the host names the old
// state until that save is through (rule 7). A whole list may name one whose removal the library need not know of, that another program has
// followed again, or that the agent follows anew once the save is through.
func (w *world) namedStill() (named, may, off []string) {
	for _, topic := range w.named {
		isHeard := w.wordsHeard[topic] != "" && w.toldAt[topic].IsZero()
		switch {
		case isHeard && w.followedAgain[topic], isHeard && !w.savesARemoval(topic) && (w.mayWait[topic] || w.mayStaySilent[topic]):
			may = append(may, topic)
		case isHeard, w.savesARemoval(topic):
			off = append(off, topic)
		case w.savedOff[topic] && w.host.endsWithAFollow(topic):
			may = append(may, topic)
		case w.savedOff[topic]:
			off = append(off, topic)
		default:
			named = append(named, topic)
		}
	}
	return named, may, off
}

func sameTopics(a, b []string) bool {
	return slices.Equal(slices.Compact(slices.Sorted(slices.Values(a))), slices.Compact(slices.Sorted(slices.Values(b))))
}

func (w *world) hearsList(c call, a answer) {
	try, ok := w.tries[c.requestID]
	if !ok {
		return
	}
	delete(w.carrying, c.requestID)
	defer delete(w.carriedOn, c.requestID)
	w.call++
	clear(w.tries)
	clear(w.replaced)
	if w.givenUp, w.mayAsk, w.mayRestate, w.mayOweNames = nil, false, false, false; a.list != nil {
		w.listAt = time.Now()
	}
	if a.refusal == nil && try.request.Start {
		w.lastStart, w.mayNames = try.nth, false
	}
	switch {
	case a.refusal != nil && a.refusal.Code == native.SessionCallRefusalListTooLarge:
		if len(try.request.Add) == 1 && len(try.request.Remove) == 0 {
			topic := try.request.Add[0]
			w.settle(try.ids[topic])
			w.adoptions = append(w.adoptions, &adoption{refused: []TopicWord{{Topic: topic, Reason: a.refusal.Code}}, settles: try.ids[topic]})
		}
	case a.refusal != nil:
	case a.list.Status == native.SessionListStatusNoList:
		w.noList, w.recovers, w.owesStart, w.reconciles, w.pastGaps = true, true, true, false, false
		w.knowsNamed = false
		if len(try.request.Add)+len(try.request.Remove) > 0 && !try.request.Whole {
			w.noneRow++
			if w.noneRow > 2 {
				// This change had waited for its pause already: the whole list goes at once, or with the next pause of the row.
				w.listMayWait = latest(w.listMayWait, time.Now().Add(aQuarterMore(ownPauses[min(w.noneRow-2, len(ownPauses)-1)])))
			}
		}
		w.opensLosses(a.list.Lacks)
		if !w.isNew {
			w.mark, w.markReady = true, false
		}
	case a.list.Status == native.SessionListStatusStored:
		w.hearsStored(try, a.list)
	case a.list.Status == native.SessionListStatusChanged:
		w.hearsChanged(try, a.list)
	}
	w.hearsSaved(try, a.list)
	if a.refusal != nil && !w.owesStart && !slices.ContainsFunc(w.host.Changes, func(c Change) bool { return !w.settled[c.ID] }) {
		w.changedRow, w.changedLeast, w.changedCarried = 0, 0, 0
	}
	if n := len(w.adoptions); n > 0 && w.adoptions[n-1].open == nil {
		w.adoptions[n-1].open = maps.Clone(w.lost)
	}
}

func (w *world) hearsSaved(t carried, l *native.SessionListResult) {
	if l == nil || l.List == nil {
		return
	}
	removals := len(l.List.TakenOff) > 0
	switch {
	case removals && len(t.request.Saved) > 0:
		least, most := ownPauses[min(w.savedRow-w.savedAtOnce, len(ownPauses)-1)], ownPauses[min(w.savedRow, len(ownPauses)-1)]
		if l.Status == native.SessionListStatusChanged && w.changedRow < 2 {
			w.savedAtOnce++
			least = 0
		}
		w.savedRow++
		w.savedFrom, w.savedUntil = time.Now().Add(least), time.Now().Add(aQuarterMore(most))
	case !removals && l.Status == native.SessionListStatusStored:
		w.savedRow, w.savedAtOnce, w.savedFrom, w.savedUntil = 0, 0, time.Time{}, time.Time{}
	}
	w.savedOnce = map[string]bool{}
	for _, topic := range t.request.Saved {
		w.savedOnce[topic] = names(l.List.TakenOff, topic)
	}
}

func (w *world) settle(ids []string) {
	for _, id := range ids {
		w.settled[id] = true
	}
}

func (w *world) takesIn(l *native.SessionList, t carried, stored bool) *adoption {
	a := &adoption{at: l.SessionListBase, topics: slices.Clone(l.Topics), leavesOut: map[string][]string{}, off: map[string]string{}, on: map[string]string{}, elsewhere: map[string]bool{}}
	for _, g := range l.LeavesOut {
		a.leavesOut[g.Topic] = g.What
	}
	for _, topic := range l.Topics {
		if !t.at.Before(w.logLostAt) {
			delete(w.mayStaySilent, topic)
		}
	}
	for topic, why := range w.wordsHeard {
		newer := slices.Contains(l.Topics, topic) && (l.LogID == w.offLog[topic] && l.ListSeq > w.offSeq[topic] || stored && slices.Contains(t.request.Add, topic) || !names(l.TakenOff, topic) && !w.offAt[topic].IsZero() && t.knew[topic].Equal(w.offAt[topic]))
		told := !w.toldAt[topic].IsZero()
		switch {
		case newer && !told && (w.mayWait[topic] || w.neverHad[topic]):
			if w.mayWait[topic] {
				a.mayOn = append(a.mayOn, topic)
			}
			w.forgetsWord(topic)
			w.mayRepeat[topic] = why
		case newer && !told:
			w.offLog[topic], w.offSeq[topic], w.followedAgain[topic] = l.LogID, l.ListSeq, true
		case newer, told && !t.at.Before(w.toldAt[topic]) && !names(l.TakenOff, topic):
			w.forgetsWord(topic)
			w.mayStaySilent[topic] = t.at.Before(w.logLostAt)
		}
	}
	gone := func(topic string) bool { return w.wordsHeard[topic] != "" && !w.followedAgain[topic] }
	a.topics = slices.DeleteFunc(a.topics, gone)
	maps.DeleteFunc(a.leavesOut, func(topic string, _ []string) bool { return gone(topic) })
	for _, topics := range l.TakenOff {
		a.removals = append(a.removals, slices.DeleteFunc(slices.Clone(topics), func(topic string) bool { return w.wordsHeard[topic] != "" && !w.mayWait[topic] })...)
	}
	w.hearsWords(l.TakenOff, l.LogID, l.ListSeq)
	clear(w.mayWait)
	w.lastOff = l.TakenOff
	if w.remembered {
		for _, topic := range w.topics {
			if !slices.Contains(l.Topics, topic) && (w.mayBeOwn(topic) || w.followedAgain[topic]) {
				a.maySayOff = append(a.maySayOff, topic)
			}
			if !slices.Contains(l.Topics, topic) && !w.explains(topic, true) && w.wordsHeard[topic] == "" {
				a.off[topic] = changedElsewhere
				waits := w.waiting(topic)
				if w.quiet[topic] && len(waits) > 0 && !waits[len(waits)-1].Ends && !slices.ContainsFunc(waits, func(c Change) bool { return !c.Ends && c.WasFollowed }) {
					a.mayOff = append(a.mayOff, topic)
				}
				delete(w.quiet, topic)
			}
		}
		for _, topic := range a.topics {
			if !slices.Contains(w.topics, topic) {
				if w.quiet[topic] = w.explains(topic, false); !w.quiet[topic] {
					a.on[topic] = changedElsewhere
				} else if w.followedAgain[topic] && !(stored && slices.Contains(t.request.Add, topic)) {
					a.onAgain = append(a.onAgain, topic)
				}
				a.elsewhere[topic] = !slices.ContainsFunc(w.waiting(topic), func(c Change) bool { return !c.Ends && w.mayHaveBeenTaken(c) })
			}
		}
	}
	clear(w.endsBefore)
	at := l.SessionListBase
	w.base, w.topics, w.remembered, w.listID, w.reconciles = &at, a.topics, true, l.ListID, false
	if w.ownLog != l.LogID {
		w.leavesItsLog(l.LogID)
	}
	w.adoptions = append(w.adoptions, a)
	return a
}

// mayBeOwn says that an own end without an answer can have taken the topic off, although a newer follow of it waits.
func (w *world) mayBeOwn(topic string) bool {
	waits := w.waiting(topic)
	if len(waits) == 0 || waits[len(waits)-1].Ends || w.wordsHeard[topic] != "" {
		return false
	}
	return slices.ContainsFunc(waits, func(c Change) bool { return c.Ends && (w.endsBefore[c.ID] || w.mayHaveBeenTaken(c)) })
}

const (
	changedElsewhere = "changed_elsewhere"
	restateEvery     = 10 * time.Minute
)

func names(off map[string][]string, topic string) bool {
	for _, topics := range off {
		if slices.Contains(topics, topic) {
			return true
		}
	}
	return false
}

func (w *world) forgetsWord(topic string) {
	if w.host.toldOff[topic] != "" {
		w.mayStillSay[topic] = true
	}
	delete(w.words, topic)
	delete(w.wordsHeard, topic)
	delete(w.toldAt, topic)
	delete(w.offSeq, topic)
	delete(w.offAt, topic)
	delete(w.offLog, topic)
	delete(w.followedAgain, topic)
	delete(w.host.toldOff, topic)
	delete(w.mayRepeat, topic)
	delete(w.mayWait, topic)
	delete(w.neverHad, topic)
}

func (w *world) hearsWords(off map[string][]string, log string, seq uint64) {
	for reason, topics := range off {
		for _, topic := range topics {
			if w.wordsHeard[topic] == "" {
				delete(w.mayStillSay, topic)
				w.wordsHeard[topic], w.offLog[topic], w.offSeq[topic], w.strikes[topic] = reason, log, seq, w.followsAgain(topic)
				w.offAt[topic] = time.Now()
				w.topics = slices.DeleteFunc(slices.Clone(w.topics), func(x string) bool { return x == topic })
			}
		}
	}
}

func (w *world) isAsked(topic string) bool {
	for id, t := range w.tries {
		if t.call == w.call && (!t.void || id == w.newestTry) && slices.Contains(t.request.Add, topic) {
			return true
		}
	}
	return false
}

func (w *world) followsAgain(topic string) []string {
	var out []string
	for _, c := range w.host.Changes {
		if c.Topic == topic && !c.Ends && c.WasFollowed && !w.settled[c.ID] {
			out = append(out, c.ID)
		}
	}
	return out
}

// isIdle says that an answer settled nothing: the service could judge no topic that the list was for.
func (w *world) isIdle(t carried, result *native.SessionListResult) bool {
	return result.Later != nil && !t.request.Start && !t.request.Whole && len(t.request.Remove) == 0 && len(result.Later.Topics) == len(t.request.Add)
}

func (w *world) hearsStored(t carried, result *native.SessionListResult) {
	w.idleLists.hears(w.isIdle(t, result), t.at)
	var later []string
	if result.Later != nil {
		wait := min(max(time.Duration(result.Later.RetryAfterMs)*time.Millisecond, time.Second), longestWait)
		later = result.Later.Topics
		for _, topic := range later {
			w.laterFrom[topic], w.laterUntil[topic] = time.Now().Add(wait), latest(w.laterUntil[topic], time.Now().Add(aQuarterMore(wait)))
			delete(w.putOff, topic)
		}
	}
	had := slices.Clone(w.topics)
	a := w.takesIn(result.List, t, true)
	for _, topic := range t.request.Add {
		if own := w.made[topic]; t.request.Whole && t.request.Base != nil && own.ID != "" && !w.settled[own.ID] && !slices.Contains(later, topic) {
			a.maySettle, a.mayOn = append(a.maySettle, own.ID), append(a.mayOn, topic)
		}
	}
	for topic, ids := range inOrder(t.ids) {
		delete(a.on, topic)
		delete(a.off, topic)
		delete(a.elsewhere, topic)
		if slices.Contains(later, topic) {
			continue
		}
		w.settle(ids)
		a.settles = append(a.settles, ids...)
		delete(w.quiet, topic)
		w.noLongerWaits(topic)
	}
	for _, topic := range later {
		delete(a.off, topic)
		if !w.counts(topic) && slices.Contains(had, topic) {
			a.changes = append(a.changes, topic)
			w.made[topic] = Change{Topic: topic}
			if w.madeAt == nil {
				w.madeAt = map[string]time.Time{}
			}
			w.madeAt[topic] = time.Now()
		}
	}
	for _, topic := range result.Added {
		delete(a.on, topic)
		if !w.moved[topic] && !slices.Contains(had, topic) {
			a.on[topic] = "move"
			w.mayPass[topic] = w.host.toldMoves[topic] || w.counts(topic) || len(t.ids[topic]) > 0
		}
		w.moved[topic] = true
	}
	for _, no := range result.Refused {
		delete(a.off, no.Topic)
		a.refused = append(a.refused, TopicWord{Topic: no.Topic, Reason: no.Reason, Instead: no.Instead})
	}
	if w.first == nil || w.first.LogID != result.List.LogID {
		w.anewForLog = w.anewForLog || w.first != nil && t.request.Start
		at := result.List.SessionListBase
		w.first, w.mayBeFirst = &at, nil
	}
	recovered := t.request.Whole || t.request.Start && w.recovers
	if t.request.Start {
		if w.recovers || w.mark && !w.owesNames {
			w.mayLeaveAt = time.Now()
			if mail := w.paceOf(native.SessionCallVerbMail); !mail.named && !mail.unfit {
				mail.from, mail.least, mail.free = time.Time{}, 0, mail.free || w.recovers
			}
		}
		if w.recovers {
			w.signedAt, w.afterRecovery = time.Now(), true
			w.asks(&w.owesAnother)
		}
		if !w.recovers && !w.owesNames && w.firstPage && w.firstWaiting() != nil {
			w.afterStart = true
		}
		w.owesStart, w.owesNames, w.recovers, w.mayRead = false, false, false, !w.readBesideTheSignIn
		if w.droppedOne {
			w.droppedOne = false
			w.asks(&w.owesAnother)
		}
	}
	if w.context != w.rights && !t.request.Start && len(t.request.Add)+len(t.request.Remove) == 0 {
		w.restated[w.context+" "+w.rights], w.restatedSent[w.context+" "+w.rights] = time.Now(), t.at
	}
	w.context, w.storedAs, w.mayState = w.rights, w.rights, false
	isStep := len(t.request.Add)+len(t.request.Remove) > 0
	if t.request.Whole {
		clear(w.followsBefore)
		isStep = slices.ContainsFunc(t.request.Add, func(topic string) bool { return len(t.ids[topic]) > 0 })
	}
	if isStep || !slices.ContainsFunc(w.host.Changes, func(c Change) bool { return !w.settled[c.ID] }) {
		w.changedRow, w.changedLeast, w.changedCarried = 0, 0, 0
	} else if w.changedRow > 1 {
		w.listMayWait = latest(w.listMayWait, w.changedUntil)
	}
	if !w.changeInRow {
		w.changedLeast, w.changedCarried = 0, 0
	}
	w.closeLosses(a)
	switch {
	case recovered && w.noneRow > 1:
		pause := ownPauses[min(w.noneRow-2, len(ownPauses)-1)]
		w.changesFrom, w.changesUntil = time.Now().Add(pause), time.Now().Add(aQuarterMore(pause))
	case !recovered && len(t.request.Add)+len(t.request.Remove) > 0, !slices.ContainsFunc(w.host.Changes, func(c Change) bool { return !w.settled[c.ID] }):
		w.noneRow, w.changesFrom, w.changesUntil = 0, time.Time{}, time.Time{}
	}
	if w.untilStored {
		if mail := w.paceOf(native.SessionCallVerbMail); !mail.named && !mail.unfit {
			mail.from, mail.least = time.Time{}, 0
		}
	}
	w.untilStored = t.at.Before(w.noListAt)
	w.noList, w.mailNoList, w.owesRights, w.isNew, w.mayStart, w.statedRow = false, false, false, false, false, 0
}

func (w *world) closeLosses(a *adoption) {
	for project, since := range w.lost {
		if w.stores.sees(w.rights, project) {
			a.missing = append(a.missing, Missing{Project: project, Since: since, Until: time.Now()})
			delete(w.lost, project)
		}
	}
}

func (w *world) opensLosses(lacks *native.SessionListLacks) {
	if lacks == nil {
		return
	}
	projects := slices.Clone(lacks.Projects)
	if lacks.Others {
		projects = append(projects, "")
	}
	for _, project := range projects {
		if _, open := w.lost[project]; !open {
			w.lost[project] = w.confirmedAt
			w.mayLoseSince[w.confirmedAt] = append(w.mayLoseSince[w.confirmedAt], w.lateBeats...)
		}
	}
}

func (w *world) hearsChanged(t carried, result *native.SessionListResult) {
	l, base := result.List, t.request.Base
	lower := base != nil && base.LogID == l.LogID && base.ListSeq > l.ListSeq
	other := base == nil || base.LogID != l.LogID
	adds := lower || other && (t.request.Whole || t.request.Start && w.mark)
	var had []string
	if w.remembered {
		had = w.topics
	}
	stated := w.statedRow
	w.noList, w.mailNoList, w.storedAs, w.mayState, w.statedRow = false, false, "", false, 0
	if t.request.Whole {
		clear(w.followsBefore)
	}
	w.owesStart = w.owesStart || base != nil && base.LogID != l.LogID
	w.opensLosses(result.Lacks)
	a := w.takesIn(l, t, false)
	before := w.context
	if w.context = w.rightsOf(result.ContextID); w.context != w.rights {
		last, now := w.restated[w.context+" "+w.rights], time.Now()
		w.restateFrom, w.restateBy = w.restatedSent[w.context+" "+w.rights].Add(restateEvery), now.Add(restateEvery)
		w.otherRightsBy = now.Add(aQuarterMore(ownPauses[0]))
		if !last.IsZero() {
			w.restateBy = last.Add(restateEvery)
		}
		waits := slices.ContainsFunc(w.host.Changes, func(c Change) bool { return !w.settled[c.ID] })
		if before == w.context && !w.owesRights && !w.owesStart && !t.request.Start && len(t.request.Add)+len(t.request.Remove) == 0 && !waits && !w.untilStored {
			p := w.paceOf(native.SessionCallVerbList)
			if w.triesBefore == 0 {
				stated = 0
			}
			p.tries, p.least, p.late = w.triesBefore+w.refusedBefore, min(max(w.triesBefore-max(w.changedRow-1, 0), 0), stated), w.lateBefore
			p.fails(now)
			w.statedRow = stated + 1
		}
	} else {
		w.closeLosses(a)
	}
	if w.context == w.rights {
		w.storedAs = w.rights
	}
	w.mayState = t.either && w.context == w.rights && !w.owesRights && !w.owesStart
	beside := len(t.request.Saved) > 0 || before != w.rights && slices.ContainsFunc(w.host.Changes, func(c Change) bool { return !w.settled[c.ID] })
	if carried := len(t.request.Add)+len(t.request.Remove) > 0; carried || beside || t.request.Start || w.owesRights {
		w.changeInRow = carried || w.changeInRow && w.changedRow > 0
		if carried {
			w.changedCarried++
		}
		if w.changedRow, w.changedLeast = w.changedRow+1, w.changedLeast+1; w.changedRow > 1 {
			p := w.paceOf(native.SessionCallVerbList)
			p.tries, p.least = w.changedRow-2, max(w.changedLeast-2, 0)
			if carried {
				p.least = max(w.changedCarried-2, 0)
			}
			p.fails(time.Now())
			if p.least = 0; w.changedLeast < 2 || carried && w.changedCarried < 2 || !carried && w.context == w.rights {
				p.from = time.Now()
			}
			w.changedUntil = p.until
			w.otherRightsBy = latest(w.otherRightsBy, time.Now().Add(aQuarterMore(ownPauses[min(w.changedRow-1, len(ownPauses)-1)])))
		}
	}
	if !adds {
		return
	}
	w.addsBack, w.mayTakeList, a.had = a, nil, had
	if t.request.Whole && base == nil {
		w.addBack(a)
	}
}

func (w *world) addBack(a *adoption) {
	w.addsBack = nil
	for _, c := range w.host.Changes {
		if c.Ends || w.settled[c.ID] || slices.Contains(a.topics, c.Topic) || w.wordsHeard[c.Topic] != "" {
			continue
		}
		delete(a.off, c.Topic)
		if c.WasFollowed || slices.Contains(a.had, c.Topic) {
			a.on[c.Topic] = changedElsewhere
			if a.restored == nil {
				a.restored = map[string]bool{}
			}
			a.restored[c.Topic] = true
			w.gate = a
		}
	}
}

type overtaken struct {
	call    call
	answer  answer
	carried carried
}

// isCut says whether a call that lost its connection may still count as open: its next try goes after the longest pause at
// the latest, or after the wait that the service has named.
func (w *world) isCut() bool {
	return w.cutList != nil && time.Now().Before(latest(w.cutAt.Add(aQuarterMore(ownPauses[len(ownPauses)-1])), w.paceOf(native.SessionCallVerbList).until))
}

func (w *world) hearsLog(id string, sure bool) bool {
	if w.base == nil || w.base.LogID == id || w.owesStart || w.noList {
		return false
	}
	w.logNamedAt = time.Now()
	switch {
	case len(w.tries) > 0:
		w.otherLog, w.otherLogSure = id, sure || w.otherLogSure
	case sure && (w.isCut() || w.owesRights):
		w.mayStart = true
	case sure:
		w.base, w.owesStart = nil, true
	default:
		w.mayStart = true
	}
	return true
}

// leavesItsLog notes that the list in force is one of another log now.
func (w *world) leavesItsLog(id string) {
	if w.ownLog != "" {
		w.leftLogs[w.ownLog] = true
	}
	delete(w.leftLogs, id)
	clear(w.signedFor)
	w.ownLog, w.asksLeft = id, ""
}

// hearsLeftLog takes a live copy that names a log which the program has left. It can be a late one, so the page of the next read decides which
// log there is (rule 10).
func (w *world) hearsLeftLog(id string) {
	if w.base != nil && !w.owesStart && !w.noList {
		w.asksLeft, w.leftAt = id, time.Now()
	}
}

func (w *world) tookItBeforeTheSignIn() {
	o, tries, call := w.givenUp, w.tries, w.call
	w.givenUp, w.tries = nil, map[string]carried{o.call.requestID: o.carried}
	w.hearsList(o.call, o.answer)
	w.tries, w.call, w.base, w.owesStart = tries, call, nil, true
}

func (a answer) isSavedBy(n News) bool {
	switch {
	case a.list == nil:
		return len(n.Refused) > 0
	case a.list.List == nil:
		return n.ListWasAsked
	}
	return n.List != nil && n.List.At == a.list.List.SessionListBase || slices.ContainsFunc(n.TakenOff, func(x TopicWord) bool { return names(a.list.List.TakenOff, x.Topic) })
}

func (w *world) replacesOpenList(c call) bool {
	return w.otherLog != "" && c.list != nil && c.list.Start && !c.list.Whole && c.list.Base == nil
}

func (w *world) givesUpOpenList() {
	clear(w.tries)
	log := w.otherLog
	w.otherLog, w.overtaken, w.mayHaveGivenUp = "", nil, false
	if log != "" {
		w.hearsLog(log, w.otherLogSure)
	}
	w.otherLogSure, w.otherLogLive = false, false
}

func (w *world) letsOpenListEnd() {
	o := w.overtaken
	if o == nil {
		return
	}
	log, sure := w.otherLog, w.otherLogSure
	w.otherLog, w.otherLogSure, w.otherLogLive, w.overtaken = "", false, false, nil
	w.paceOf(o.call.verb).answered()
	w.hearsList(o.call, o.answer)
	w.hearsLog(log, sure)
}

func (w *world) hearsOtherList() { w.reconciles = true }

func (w *world) hearsListNumber(c call, m *native.HeartbeatMail) {
	if w.ending {
		return
	}
	if c.at.Before(w.listAt) || w.noList {
		if w.noList && m.ListSeq != nil {
			clear(w.mayHearOff)
			for reason, topics := range m.TakenOff {
				for _, topic := range topics {
					if w.wordsHeard[topic] == "" {
						w.mayHearOff[topic] = offWord{reason, m.LogID, *m.ListSeq}
					}
				}
			}
		}
		w.mayNames = w.mayNames || m.ReplacesWanted && !w.noList && !w.owesStart && c.nth > w.lastStart
		return
	}
	if w.owesStart && len(w.tries) > 0 && w.base != nil && w.base.LogID != m.LogID {
		// The library may give the open sign-in up for one without a base, or let its answer decide (rule 13).
		w.otherLog = m.LogID
	}
	other := w.hearsLog(m.LogID, true)
	if m.ReplacesWanted {
		w.owesNames = w.owesNames || !w.owesStart
		w.owesStart = true
	}
	if !other && w.base != nil && w.base.LogID == m.LogID {
		switch {
		case m.ListSeq == nil || *m.ListSeq != w.base.ListSeq || m.ListWrite != w.base.Write:
			w.reconciles = w.reconciles || w.context == w.rights
			if m.ListSeq == nil {
				w.restateFrom, w.restateBy = time.Time{}, time.Now()
			}
		case m.ListRead && !m.Gaps && w.listIsSaved():
			confirmed, nothing := w.confirmedHere, w.nothingAt
			w.lateBeats = nil
			w.confirmedAt, w.confirmedHere = c.at, c.at
			missing, mayMiss := w.knowsOfMissing()
			if missing {
				w.nothingOwes = true
			}
			isWhole := !missing && m.MailboxID == w.box
			if isWhole && (m.Newest[sessionID] <= max(w.highest, w.mayBeHighest, w.confirmed, w.sentHighest) || m.Newest[sessionID] <= w.handledUpTo()) {
				w.nothingAt = c.at
				if m.Newest[sessionID] <= w.highest || m.Newest[sessionID] <= w.handledUpTo() {
					w.nothingSeen = c.at
				}
			}
			if isWhole && w.firstPage && !w.reset && w.firstWaiting() == nil && m.Newest[sessionID] <= w.number && w.heard <= w.number {
				w.nothingSure = c.at
			}
			p, before := w.paceOf(native.SessionCallVerbMail), w.nothingBefore
			owes := mayMiss || w.more || w.reset || w.owesAnother || w.asksLeft != "" || w.boxInDoubt || p.open != nil || p.tries > 0
			if w.confirmedBefore, w.nothingBefore = w.confirmedHere, w.nothingAt; w.saveOut || w.saveAgain != nil {
				w.confirmedBefore, w.nothingBefore = confirmed, nothing
			}
			if owes && w.nothingOwes {
				w.nothingBefore = before
			} else if owes {
				w.nothingBefore = nothing
			}
			if w.nothingOwes = owes; !owes && w.nothingSeen.Equal(c.at) {
				w.lateNothing = nil
			}
		}
	}
	off := map[string][]string{}
	clear(w.mayHearOff)
	for reason, topics := range m.TakenOff {
		off[reason] = slices.DeleteFunc(slices.Clone(topics), w.isAsked)
		for _, topic := range topics {
			if w.isAsked(topic) && w.wordsHeard[topic] == "" && m.ListSeq != nil && w.paceOf(native.SessionCallVerbList).open == nil {
				w.mayHearOff[topic] = offWord{reason, m.LogID, *m.ListSeq}
			}
		}
	}
	for topic, at := range w.toldAt {
		if !c.at.Before(at) && !names(m.TakenOff, topic) {
			w.forgetsWord(topic)
		}
	}
	seq := uint64(0)
	if m.ListSeq != nil {
		seq = *m.ListSeq
	}
	for _, topics := range off {
		for _, topic := range topics {
			waits := other || w.owesRights || w.owesStart || w.isCut() && slices.Contains(w.cutList.request.Add, topic)
			w.mayWait[topic] = w.mayWait[topic] || waits && w.wordsHeard[topic] == ""
			if w.wordsHeard[topic] == "" && !slices.Contains(w.topics, topic) && !slices.ContainsFunc(w.host.Changes, func(x Change) bool { return x.Topic == topic && !w.settled[x.ID] }) {
				w.mayStaySilent[topic], w.neverHad[topic] = true, true
			}
		}
	}
	w.hearsWords(off, m.LogID, seq)
	w.lastOff = m.TakenOff
	clear(w.savedOnce)
}

// listIsSaved says that the host has saved the list that the library compares with: no answer confirms one that a crash would lose.
func (w *world) listIsSaved() bool {
	return !(w.saveOut && w.saveNow.hasList()) && (w.saveAgain == nil || !w.saveAgain.hasList()) &&
		!slices.ContainsFunc(w.adoptions, func(a *adoption) bool { return a.at.LogID != "" })
}

// mayConfirm notes a heartbeat whose answer came after a newer one had gone out. A library may count it, by the time when it went out.
func (w *world) mayConfirm(c call, m *native.HeartbeatMail) {
	if !w.listIsSaved() || !m.ListRead || m.Gaps || w.base == nil || m.LogID != w.base.LogID ||
		m.ListSeq == nil || *m.ListSeq != w.base.ListSeq || m.ListWrite != w.base.Write {
		return
	}
	w.lateBeats = append(w.lateBeats, c.at)
	if newest := m.Newest[sessionID]; m.MailboxID == w.box && newest <= max(w.highest, w.confirmed, w.handledUpTo()) {
		w.lateNothing = append(w.lateNothing, c.at)
	}
}

func (w *world) judgeStatus(s Status) {
	if (w.ending || w.stopping) && (w.endSent || w.goodbye) {
		return
	}
	if !s.ListConfirmedAt.Equal(w.confirmedHere) && !s.ListConfirmedAt.Equal(w.confirmedBefore) && !slices.ContainsFunc(w.lateBeats, s.ListConfirmedAt.Equal) {
		w.fail("told", "the library says that its list was confirmed at %s, want %s", w.clock(s.ListConfirmedAt), w.clock(w.confirmedHere))
	}
	if !w.stopping && !w.ending && !slices.ContainsFunc(w.lateNothing, s.NothingMissingAt.Equal) && !s.NothingMissingAt.Equal(w.nothingAt) && !s.NothingMissingAt.Equal(w.nothingSure) && !s.NothingMissingAt.Equal(w.nothingSeen) && !s.NothingMissingAt.Equal(w.nothingBefore) {
		w.fail("told", "the library says that nothing was missing at %s, want %s", w.clock(s.NothingMissingAt), w.clock(w.nothingAt))
	}
}

func (w *world) clock(t time.Time) string {
	if t.IsZero() {
		return "no time"
	}
	return fmt.Sprintf("%.2f", t.Sub(w.begin).Seconds())
}

// savesACompletion says that the save is out that a recovery is over.
func (w *world) savesACompletion() bool {
	return w.saveOut && w.saveNow != nil && w.saveNow.ListAskIsOver
}

// takesItsListAsItIs is for a library that asks no question after changed, since the recovery before is over by then (rule 7).
func (w *world) takesItsListAsItIs() {
	if w.addsBack != nil && w.addsBack == w.mayTakeList && !w.asksHost {
		w.addsBack = nil
	}
}

func (w *world) judgeHostAsked() {
	w.letsOpenListEnd()
	if !w.noList && w.addsBack == nil {
		w.fail("whole list", "the host is asked for its topics, and nothing needs them")
	}
	if w.noList && w.base != nil && w.addsBack == nil {
		w.fail("whole list", "the host is asked for its topics, and the list of the base is remembered")
	}
	if w.noList && w.knowsNamed && w.addsBack == nil {
		w.fail("whole list", "the host is asked for its topics again, and it has answered")
	}
	if w.noList && !w.isNew && !w.host.ListWasAsked {
		w.fail("whole list", "the host is asked for its topics before it has saved that the list was asked for")
	}
	if w.noList && w.savesACompletion() {
		w.fail("whole list", "the host is asked for its topics while the save is out that an older recovery is over")
	}
	w.asksHost = true
	w.check()
}

// strikesFirst is an earlier answer whose save strikes a change of the host. The host may be asked only after it (rule 7).
// saveStrikes says that a save has not ended which strikes a change.
func (w *world) saveStrikes() bool {
	return w.saveOut && len(w.saveNow.Answered) > 0 || w.saveAgain != nil && len(w.saveAgain.Answered) > 0
}

// hasAnswered says that the library has an answer to this change which the host has not saved yet.
func (w *world) hasAnswered(c Change) bool {
	return w.saveOut && slices.Contains(w.saveNow.Answered, c.ID) || w.saveAgain != nil && slices.Contains(w.saveAgain.Answered, c.ID) ||
		slices.ContainsFunc(w.adoptions, func(a *adoption) bool { return slices.Contains(a.settles, c.ID) })
}

// takesOrBrings says that a save which takes a topic off or brings one has not ended, the one that is out or one behind it.
func (w *world) takesOrBrings() bool {
	return w.saveNow != nil && len(w.saveNow.TakenOff)+len(w.saveNow.TakenOn) > 0 || len(w.untold()) > 0 ||
		slices.ContainsFunc(w.adoptions, func(a *adoption) bool { return a != w.addsBack && len(a.off)+len(a.on) > 0 })
}

func (w *world) strikesFirst() *adoption {
	for _, a := range w.adoptions {
		if a != w.addsBack && slices.ContainsFunc(w.host.Changes, func(c Change) bool { return slices.Contains(a.settles, c.ID) }) {
			return a
		}
	}
	return nil
}

// saves says whether the host is saving the word that the topic was taken off, or has to save it once more.
func (w *world) saves(topic string) bool {
	word := func(x TopicWord) bool { return x.Topic == topic }
	return w.saveOut && slices.ContainsFunc(w.saveNow.TakenOff, word) || w.saveAgain != nil && slices.ContainsFunc(w.saveAgain.TakenOff, word)
}

// losesTheLog lets each removal that the host has heard of be told once more: the log may have lost its end since. One that
// an answer from before the loss has ended may be told again too, and need not (rule 10).
func (w *world) losesTheLog() {
	w.logLostAt = time.Now()
	for topic, why := range w.words {
		w.mayRepeat[topic] = why
	}
}

// savesARemoval says that a save of the service's word on this topic has not ended: no list follows it until then.
func (w *world) savesARemoval(topic string) bool {
	word := func(x TopicWord) bool { return x.Topic == topic && x.Reason != changedElsewhere }
	return w.saveOut && slices.ContainsFunc(w.saveNow.TakenOff, word) || w.saveAgain != nil && slices.ContainsFunc(w.saveAgain.TakenOff, word)
}

func (w *world) judgeNamed(changes []Change, known bool) {
	defer w.check()
	w.asksHost, w.namesAnswered, w.namedNow = false, map[string]bool{}, map[string]bool{}
	for _, c := range changes {
		w.namedNow[c.ID] = true
		w.namesAnswered[c.Topic] = known && !c.Ends && w.settled[c.ID]
	}
	if a := w.addsBack; a != nil {
		if w.addsBack = nil; known {
			w.addBack(a)
		}
		return
	}
	w.named, w.knowsNamed, w.savedOff = nil, true, map[string]bool{}
	if !known {
		w.topics, w.remembered = nil, true
	}
	if known {
		for _, c := range changes {
			w.named = append(w.named, c.Topic)
		}
	}
}

func (w *world) pageEndsMark(c call, p *native.SessionMailPage, own native.SessionPlace, asked bool, before uint64) {
	if _, named := p.Through[sessionID]; !named || !w.mark || w.noList || c.at.Before(w.signedAt) {
		return
	}
	if len(p.Copies) > 0 || !p.More && p.RetryAfterMs == 0 || asked && own.Seq > before {
		w.pastGaps, w.pastFrom = true, c.at
	}
}

func (w *world) readiesMark() {
	if w.mark && w.pastGaps && !w.noList && w.ownGapsSaved() {
		w.markReady = true
	}
}

func (w *world) ownGapsSaved() bool {
	for _, state := range w.gaps {
		if state == gapHeld {
			return false
		}
	}
	return true
}

func (w *world) judgeGapGiven(c *hostCall, g *Gap, sleeps bool) {
	if said := w.gapAs[c.name]; g.SessionMailPageGap != said {
		w.fail("gap", "the host gets %s as %+v, and the page said %+v", c.name, g.SessionMailPageGap, said)
	}
	want := g.Kind == native.SessionMailGapKindLost && g.Session == sessionID && (w.mark || w.noList)
	if g.FollowsSlept != want && want == sleeps {
		w.fail("the mark", "the host gets %s with follows slept %v, want %v", c.name, g.FollowsSlept, want)
	}
}

func (n *News) hasList() bool {
	return n.List != nil || n.ListWasAsked || len(n.TakenOff)+len(n.Missing) > 0
}

func (w *world) judgeSave(n News) {
	defer w.check()
	now := time.Now()
	w.saveOut, w.saveNow = true, &n
	if n.List != nil && w.addsBack != nil && n.List.At == w.addsBack.at {
		w.takesItsListAsItIs()
	}
	if o := w.overtaken; o != nil && o.answer.isSavedBy(n) {
		w.letsOpenListEnd()
	}
	if o := w.givenUp; o != nil && o.answer.isSavedBy(n) {
		base, none := w.base, n.ListWasAsked
		w.tookItBeforeTheSignIn()
		if none {
			w.base = base
		}
	}
	if w.saveAgain != nil && now.Before(w.saveFrom) && reflect.DeepEqual(n, *w.saveAgain) {
		w.fail("save", "a save goes to the host %s before the 5 seconds after a failed one are over", w.saveFrom.Sub(now))
	}
	if n.ListWasAsked {
		if !w.noList || w.isNew {
			w.fail("the mark", "the host saves that the list was asked for, and the service has not said that it has none")
		}
	}
	if n.ListAskIsOver && (w.noList || !w.markReady && (!w.mark || !w.pastGaps || !w.ownGapsSaved())) {
		w.fail("the mark", "the host saves that the list ask is over: mark %v, a page past the gaps %v, all of them saved %v", w.mark, w.pastGaps, w.ownGapsSaved())
	}
	if n.FollowsGone && !(w.noList && w.knowsNamed && w.host.notKnown) {
		w.fail("whole list", "the host saves that its follows are gone, and it has not said so")
	}
	w.judgeNews(n)
}

func (w *world) upTo(n News) []*adoption {
	if n.List == nil {
		if len(n.Refused)+len(n.Answered) == 0 {
			return nil
		}
		var out []*adoption
		left := slices.Clone(n.Answered)
		for _, a := range w.adoptions {
			if a.at.LogID != "" || len(out) > 0 && len(left) == 0 {
				break
			}
			out = append(out, a)
			left = slices.DeleteFunc(left, func(id string) bool { return slices.Contains(a.settles, id) })
		}
		return out
	}
	i := slices.IndexFunc(w.adoptions, func(a *adoption) bool { return a.at == n.List.At })
	named := func(a *adoption) bool {
		return slices.ContainsFunc(a.refused, func(x TopicWord) bool {
			return slices.ContainsFunc(n.Refused, func(y TopicWord) bool { return y.Topic == x.Topic })
		})
	}
	for i >= 0 && i+1 < len(w.adoptions) && w.adoptions[i+1].at.LogID == "" && named(w.adoptions[i+1]) {
		i++
	}
	return w.adoptions[:i+1]
}

// wereOff finds the topics that one of these lists lacks and the list that is saved has again. True says that the host has to hear that such a
// topic was off, also where a follow of it waits: the session had followed it, and another program has brought it back (rule 10).
func (w *world) wereOff(taken []*adoption, saved []string) map[string]bool {
	out := map[string]bool{}
	for i, a := range taken {
		for topic, why := range a.off {
			back := slices.IndexFunc(taken[i:], func(x *adoption) bool { return slices.Contains(x.topics, topic) })
			if why != changedElsewhere || back < 0 || !slices.Contains(saved, topic) {
				continue
			}
			isFollowed := w.knowsOf(topic) || slices.ContainsFunc(w.host.Changes, func(c Change) bool {
				return c.Topic == topic && !c.Ends && slices.ContainsFunc(taken[:i], func(x *adoption) bool { return slices.Contains(x.settles, c.ID) })
			})
			out[topic] = out[topic] || isFollowed && taken[i+back].elsewhere[topic] && !slices.Contains(a.maySayOff, topic)
		}
	}
	return out
}

// knowsOf says that the host has heard of the topic as followed: its saved list has it, or a word has said that it is on.
func (w *world) knowsOf(topic string) bool {
	return w.toldOn[topic] || w.host.List != nil && slices.Contains(w.host.List.Topics, topic)
}

func (w *world) judgeNews(n News) {
	if w.saveAgain == nil || !reflect.DeepEqual(n, *w.saveAgain) {
		w.taking = slices.Clone(w.upTo(n))
	}
	taken := w.taking
	if n.List != nil {
		if len(taken) == 0 {
			w.fail("save", "the host saves the list %d, which the library has not taken in or has saved already", n.List.At.ListSeq)
			return
		}
		last := taken[len(taken)-1]
		for _, a := range taken {
			if a.at == n.List.At {
				last = a
			}
		}
		if !sameTopics(last.topics, n.List.Topics) {
			w.fail("save", "the host saves the list %d with %v, and it has %v", n.List.At.ListSeq, w.short(n.List.Topics), w.short(last.topics))
		} else if !maps.EqualFunc(last.leavesOut, n.List.LeavesOut, slices.Equal) {
			w.fail("save", "the host saves the list %d with %v left out, and it leaves out %v", n.List.At.ListSeq, n.List.LeavesOut, last.leavesOut)
		}
	}
	off, on, struck := map[string]string{}, map[string]string{}, map[string]bool{}
	var refused []TopicWord
	var changes []string
	for _, a := range taken {
		for topic, why := range a.off {
			delete(on, topic)
			off[topic] = why
		}
		for topic, why := range a.on {
			delete(off, topic)
			on[topic] = why
		}
		for _, topic := range a.maySayOff {
			told := slices.ContainsFunc(n.TakenOff, func(x TopicWord) bool { return x.Topic == topic && x.Reason == changedElsewhere })
			switch {
			case told && off[topic] == "" && on[topic] == "" && !slices.Contains(taken[len(taken)-1].topics, topic):
				off[topic] = changedElsewhere
			case !told && off[topic] == changedElsewhere:
				delete(off, topic)
			}
		}
		for _, x := range a.refused {
			if slices.ContainsFunc(n.Refused, func(y TopicWord) bool { return y.Topic == x.Topic }) || !w.isAskedAnew(x.Topic, a.settles) {
				refused = append(refused, x)
			}
		}
		changes = append(changes, a.changes...)
	}
	mustHear := map[string]bool{}
	if n.List != nil {
		mustHear = w.wereOff(taken, n.List.Topics)
	}
	for topic := range mustHear {
		if off[topic] == changedElsewhere {
			delete(off, topic)
			on[topic] = changedElsewhere
		}
	}
	for _, a := range taken {
		for _, topic := range a.takenBack {
			if off[topic] == changedElsewhere && !slices.ContainsFunc(n.TakenOff, func(x TopicWord) bool { return x.Topic == topic }) {
				delete(off, topic)
			}
		}
		for _, topic := range a.mayOff {
			if off[topic] == changedElsewhere && !w.knowsOf(topic) && !slices.ContainsFunc(n.TakenOff, func(x TopicWord) bool { return x.Topic == topic }) {
				delete(off, topic)
			}
		}
	}
	for _, x := range n.TakenOff {
		if word, ok := w.mayHearOff[x.Topic]; ok && word.reason == x.Reason && off[x.Topic] == "" {
			w.hearsWords(map[string][]string{word.reason: {x.Topic}}, word.log, word.seq)
			delete(w.mayHearOff, x.Topic)
		}
	}
	for topic, why := range w.wordsHeard {
		if !w.toldAt[topic].IsZero() || !slices.ContainsFunc(n.TakenOff, func(x TopicWord) bool { return x.Topic == topic }) {
			continue
		}
		if was := off[topic]; was != "" && slices.ContainsFunc(n.TakenOff, func(x TopicWord) bool { return x.Topic == topic && x.Reason == was }) {
			continue
		}
		off[topic] = why
		for _, id := range w.followsAgain(topic) {
			struck[id] = true
			if !slices.Contains(n.Answered, id) && slices.Contains(w.strikes[topic], id) {
				w.fail("told", "the host hears that %s is taken off, and %s, which follows it again, is not struck", w.data.shortTopic(topic), id)
			}
		}
	}
	var missing []Missing
	for _, a := range taken {
		missing = append(missing, a.missing...)
	}
	if saved := w.host.List; len(taken) > 1 && saved != nil {
		maps.DeleteFunc(off, func(topic, _ string) bool {
			said := slices.ContainsFunc(n.TakenOff, func(x TopicWord) bool { return x.Topic == topic })
			return !said && w.wordsHeard[topic] == "" && !slices.Contains(saved.Topics, topic)
		})
	}
	for _, x := range n.TakenOff {
		if off[x.Topic] == "" && w.mayRepeat[x.Topic] == x.Reason {
			off[x.Topic] = x.Reason
		}
	}
	for _, a := range taken {
		for _, id := range a.maySettle {
			if struck[id] = true; slices.Contains(n.Answered, id) {
				w.settle([]string{id})
			}
		}
	}
	w.compareMissing(missing, n.Missing)
	for _, a := range taken {
		for _, topic := range a.onAgain {
			if off[topic] == "" && on[topic] == "" && slices.ContainsFunc(n.TakenOn, func(x TopicWord) bool { return x.Topic == topic && x.Reason == changedElsewhere }) {
				on[topic] = changedElsewhere
			}
		}
	}
	for topic, why := range on {
		told := slices.ContainsFunc(n.TakenOn, func(x TopicWord) bool { return x.Topic == topic })
		restored := slices.ContainsFunc(taken, func(a *adoption) bool { return a.restored[topic] })
		passed := slices.ContainsFunc(taken, func(a *adoption) bool { return slices.Contains(a.mayOn, topic) }) || len(taken) > 1 && !slices.Contains(taken[len(taken)-1].topics, topic)
		if later := w.adoptions[len(taken):]; why == changedElsewhere && !told {
			if at := slices.IndexFunc(later, func(a *adoption) bool { return a.off[topic] == changedElsewhere }); at >= 0 {
				later[at].takenBack = append(later[at].takenBack, topic)
				passed = true
			}
		}
		if why == changedElsewhere && !told && (passed || !restored && !mustHear[topic] && w.host.endsWithAFollow(topic)) {
			delete(on, topic)
			continue
		}
		if why == "move" && w.mayPass[topic] && !slices.ContainsFunc(n.TakenOn, func(x TopicWord) bool { return x.Topic == topic }) {
			delete(on, topic)
		}
	}
	w.compareWords("taken off", off, n.TakenOff)
	w.compareWords("taken on", on, n.TakenOn)
	byTopic := func(words []TopicWord) map[string]string {
		out := map[string]string{}
		for _, x := range words {
			out[x.Topic] = x.Reason + " " + x.Instead
		}
		return out
	}
	if got, want := byTopic(n.Refused), byTopic(refused); !maps.Equal(got, want) || len(n.Refused) != len(got) {
		w.fail("told", "the host saves the refusals %v, want %v", n.Refused, refused)
	}
	var made []string
	for _, c := range n.Changes {
		if w.namesAnswered[c.Topic] && !slices.Contains(changes, c.Topic) {
			changes = append(changes, c.Topic)
		}
		if made = append(made, c.Topic); c.Ends {
			w.fail("save", "the host saves an end of %s as a change of the library, and a topic that waits has to be followed", w.data.shortTopic(c.Topic))
		}
		if w.made[c.Topic].ID == "" {
			w.made[c.Topic] = c
		}
	}
	if !sameTopics(made, changes) {
		w.fail("save", "the host saves changes of the library for %v, want %v", w.short(made), w.short(changes))
	}
	for _, c := range w.host.Changes {
		if w.namedNow[c.ID] && !c.Ends && slices.Contains(n.Answered, c.ID) {
			if w.namesAnswered == nil {
				w.namesAnswered = map[string]bool{}
			}
			w.namesAnswered[c.Topic] = true
		}
	}
	for _, id := range n.Answered {
		if !w.settled[id] && !struck[id] {
			w.fail("save", "the host strikes %s, which has no answer", id)
		}
		settles := func(a *adoption) bool { return slices.Contains(a.settles, id) }
		if !struck[id] && !slices.ContainsFunc(taken, settles) && slices.ContainsFunc(w.adoptions[len(taken):], settles) {
			w.fail("save", "the host strikes %s before it saves the answer to it", id)
		}
	}
	for i, c := range w.host.Changes {
		if slices.Contains(n.Answered, c.ID) {
			continue
		}
		if at := slices.IndexFunc(w.host.Changes[i+1:], func(x Change) bool { return x.Topic == c.Topic && slices.Contains(n.Answered, x.ID) }); at >= 0 {
			w.fail("save", "the host strikes %s and keeps %s, an older word on the same topic", w.host.Changes[i+1+at].ID, c.ID)
		}
	}
	for _, a := range taken {
		for _, id := range a.settles {
			at := slices.IndexFunc(w.host.Changes, func(c Change) bool { return c.ID == id })
			if slices.Contains(n.Answered, id) || at < 0 {
				continue
			}
			if !slices.ContainsFunc(w.host.Changes[at+1:], func(c Change) bool { return c.Topic == w.host.Changes[at].Topic }) {
				w.fail("save", "the host saves an answer and does not strike %s, which has it", id)
			}
		}
	}
}

func (w *world) compareMissing(want, got []Missing) {
	same := func(a, b Missing) bool {
		isSince := a.Since.UnixMilli() == b.Since.UnixMilli() ||
			slices.ContainsFunc(w.mayLoseSince[a.Since], func(at time.Time) bool { return at.UnixMilli() == b.Since.UnixMilli() })
		return a.Project == b.Project && isSince && a.Until.Sub(b.Until).Abs() <= atOnce
	}
	if !slices.EqualFunc(sortedMissing(want), sortedMissing(got), same) {
		w.fail("told", "the host saves %v as times in which mail may be missing, want %v", w.missingText(got), w.missingText(want))
	}
}

func sortedMissing(all []Missing) []Missing {
	return slices.SortedFunc(slices.Values(all), func(a, b Missing) int { return strings.Compare(a.Project, b.Project) })
}

func (w *world) missingText(all []Missing) []string {
	var out []string
	for _, m := range all {
		out = append(out, fmt.Sprintf("%s %.1f to %.1f", m.Project, m.Since.Sub(w.begin).Seconds(), m.Until.Sub(w.begin).Seconds()))
	}
	return out
}

func (w *world) compareWords(what string, want map[string]string, words []TopicWord) {
	got := map[string]string{}
	for _, x := range words {
		if _, twice := got[x.Topic]; twice {
			w.fail("told", "%s is %s twice in one save", w.data.shortTopic(x.Topic), what)
		}
		got[x.Topic] = x.Reason
	}
	if !maps.Equal(got, want) {
		w.fail("told", "the host hears of %v as %s, want %v", got, what, want)
	}
}

func (w *world) judgeSaved(n News, err error) {
	defer w.check()
	w.saveOut, w.saveEnded = false, time.Now()
	if err != nil {
		w.saveAgain = &n
		w.saveFrom, w.saveUntil = time.Now().Add(offFor), time.Now().Add(aQuarterMore(offFor))
		return
	}
	w.saveAgain, w.saveNow, w.saveFrom, w.saveUntil = nil, nil, time.Time{}, time.Time{}
	if len(n.Answered) > 0 {
		w.namesAnswered = nil
	}
	if last := len(w.taking); n.List != nil && last > 0 {
		w.openLosses = w.taking[last-1].open
	}
	taken := w.taking
	if w.gate != nil && slices.Contains(taken, w.gate) {
		w.gate = nil
	}
	w.adoptions = slices.Clone(w.adoptions[len(taken):])
	for _, x := range n.TakenOn {
		w.toldOn[x.Topic] = true
	}
	for _, x := range n.TakenOff {
		delete(w.toldOn, x.Topic)
		delete(w.mayRepeat, x.Topic)
		if why := w.wordsHeard[x.Topic]; why == x.Reason && why != "" {
			w.words[x.Topic], w.toldAt[x.Topic] = why, time.Now()
			delete(w.laterFrom, x.Topic)
			if slices.Contains(w.named, x.Topic) {
				w.savedOff[x.Topic] = true
			}
			w.settle(w.followsAgain(x.Topic))
			if w.followedAgain[x.Topic] {
				w.forgetsWord(x.Topic)
			}
		}
	}
	if n.ListWasAsked {
		w.mark, w.markReady = true, false
	}
	if n.ListAskIsOver && !w.noList {
		w.mark, w.markReady, w.pastGaps, w.mayTakeList = false, false, false, w.addsBack
	}
}

func (w *world) owesList() []debt {
	var out []debt
	add := func(key, statement, text string, from time.Time) {
		out = append(out, debt{key: key, statement: statement, text: text, from: from, within: atOnce + w.idleHold()})
	}
	if w.ending || w.goodbye {
		return nil
	}
	if !w.saveOut {
		switch {
		case w.noList && !w.isNew && !w.host.ListWasAsked:
			add("save mark", "the mark", "the host does not save that the service has no list", w.saveUntil)
		case w.noList && w.knowsNamed && w.base == nil && w.host.notKnown:
			add("save gone", "whole list", "the host does not save that its follows are gone", w.saveUntil)
		case w.oldest() != nil && (w.addsBack == nil || w.strikesFirst() != nil):
			at := w.oldest().at
			add(fmt.Sprintf("save %v", at), "save", fmt.Sprintf("the host does not save the list %d and what came with it", at.ListSeq), w.saveUntil)
		case w.mark && w.pastGaps && !w.pastFrom.Before(w.logNamedAt) && w.ownGapsSaved() && !w.noList && !w.stopping && w.firstPage:
			add("save over", "the mark", "the host does not save that the list ask is over", w.saveUntil)
		}
	}
	for topic, why := range w.wordsHeard {
		waits := w.addsBack != nil && slices.Contains(w.addsBack.removals, topic)
		if w.toldAt[topic].IsZero() && !w.saveOut && !w.mayStaySilent[topic] && !w.mayWait[topic] && !waits {
			add("word "+topic, "told", fmt.Sprintf("the host does not hear that %s is taken off: %s", w.data.shortTopic(topic), why), w.saveUntil)
		}
	}
	if !w.up || w.rights != w.connRights || w.stopping {
		return out
	}
	needsHost := w.noList && w.base == nil && !w.knowsNamed && (w.isNew || w.host.ListWasAsked) || w.addsBack != nil
	if waits := w.takesOrBrings(); needsHost && !w.asksHost && w.strikesFirst() == nil && !w.saveStrikes() && !(waits && w.saveOut) && !w.savesACompletion() {
		// The question may wait for such a save, also for the next try of one that has failed (rule 7). It waits for one try of a completion.
		from := time.Time{}
		if w.saveNow != nil && w.saveNow.ListAskIsOver {
			from = w.saveEnded
		}
		if waits {
			from = w.saveUntil
		}
		add("ask host", "add back", "the host is not asked for its topics", from)
	}
	p := w.paceOf(native.SessionCallVerbList)
	if p.open != nil || p.unfit || w.gate != nil || w.addsBack != nil || (w.overtaken != nil || w.givenUp != nil) && w.saveOut {
		return out
	}
	from := latest(p.until, w.listMayWait)
	if p.free {
		from = w.listMayWait
	}
	switch {
	case w.noList:
		ready := (w.isNew || w.host.ListWasAsked) && (w.base != nil || w.knowsNamed && !w.host.notKnown)
		marks := w.saveNow != nil && (w.saveNow.ListWasAsked || w.saveNow.ListAskIsOver)
		if marks {
			from = latest(from, w.saveUntil)
		}
		if ready && !(marks && w.saveOut) {
			add("whole", "whole list", "no whole list goes out", from)
		}
	case w.owesStart || w.owesRights:
		add("sign-in", "sign-in", "no sign-in goes out", latest(from, w.otherRightsBy))
	default:
		for _, c := range w.host.Changes {
			waits := w.waiting(c.Topic)
			if len(waits) > 0 && !waits[len(waits)-1].Ends && (w.wordsHeard[c.Topic] != "" && w.toldAt[c.Topic].IsZero() && !w.mayStaySilent[c.Topic] || w.savesARemoval(c.Topic)) {
				continue
			}
			if !w.settled[c.ID] {
				add("wish "+c.Topic, "wish", fmt.Sprintf("no call carries %s of %s", c.ID, w.data.shortTopic(c.Topic)), latest(latest(from, w.changesUntil), latest(w.laterFor(c.Topic), w.idleLists.until())))
			}
		}
		for topic := range w.words {
			if names(w.lastOff, topic) && !w.saves(topic) && !w.savedOnce[topic] {
				add("saved "+topic, "told", fmt.Sprintf("no call says that the host has saved the word on %s", w.data.shortTopic(topic)), latest(from, w.savedUntil))
			}
		}
		if w.untilStored && w.mailNoList {
			add("no list", "sign-in", "no list goes out, and mail has said that there is none", from)
		}
		if w.context != w.rights {
			by := w.restateBy
			if w.hasOwnWords() {
				by = w.otherRightsBy
			}
			out = slices.DeleteFunc(out, func(d debt) bool { return strings.HasPrefix(d.key, "wish ") || strings.HasPrefix(d.key, "saved ") })
			add("restate", "sign-in", "the own rights are not stated over a list with other rights", latest(from, by))
		}
		if w.reconciles {
			by := from
			if w.context != w.rights {
				by = latest(from, w.restateBy)
			}
			add("reconcile", "sign-in", "no call asks for the list whose number the heartbeat named", by)
		}
	}
	return out
}

// isAskedAnew says whether the host has asked for something else with a topic since the change that this answer refuses: the refusal
// may come once, with the newer answer, or not at all.
func (w *world) isAskedAnew(topic string, settles []string) bool {
	return slices.ContainsFunc(w.host.Changes, func(c Change) bool { return c.Topic == topic && !slices.Contains(settles, c.ID) })
}

// oldest is the first list or refusal that the host still has to save. One that only refuses what the host has asked anew can wait.
func (w *world) oldest() *adoption {
	for _, a := range w.adoptions {
		if a.at.LogID != "" || !slices.ContainsFunc(a.refused, func(x TopicWord) bool { return w.isAskedAnew(x.Topic, a.settles) }) {
			return a
		}
	}
	return nil
}
