package rolemove

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/rolelease"
)

// Step is how far a mover is. The numbers in the text are those of the steps of a move.
type Step uint8

const (
	// StepStart has written nothing of its own yet: it ends an older move first, or writes step 1.
	StepStart Step = iota
	// StepRepair cuts off both sides, since the two stores hold different records under one number.
	StepRepair
	// StepCutReceiving is 2 and 3: the cutoffs on the receiving side, the look at the record, and the copies of earlier
	// tries.
	StepCutReceiving
	// StepAhead is 4 and 5: copy while the leaving side serves, and stop it.
	StepAhead
	// StepCutLeaving is 6.
	StepCutLeaving
	// StepRest is 7 and 8: bring the receiving side up to date, compare both, and open it.
	StepRest
	// StepClean is 9.
	StepClean
	// StepLook is 10.
	StepLook
)

// ActionKind says which field of an Action is set.
type ActionKind uint8

const (
	ActionNone ActionKind = iota
	ActionNote
	ActionCutoff
	ActionCopy
	ActionNotice
	ActionHolder
	ActionDelete
	ActionLane
	ActionEnd
)

// Action is one write. Side is the one that it goes to, and nothing for the groups' records. MayStay names the copy that a
// deletion is for where the move can go on without it.
type Action struct {
	Kind   ActionKind
	Side   rolelease.Side
	Note   NoteWrite
	Cutoff CutoffWrite
	Copy   CopyWrite
	Notice NoticeWrite
	Holder HolderWrite
	Delete MailDelete
	Lane   LaneWrite
	End    Unreadable

	MayStay string
}

// EndReason is why a mover ends.
type EndReason string

const (
	// EndDone says that no move of the group is left unfinished, and that the goal serves it. A start with FirstGone ends
	// so too where the other side serves. A cause then names messages that wait on the other side, or a list of roles that
	// was not kept.
	EndDone EndReason = "done"
	// EndSuperseded says that the group's record or a cutoff shows another mover, or another writer.
	EndSuperseded EndReason = "superseded"
	// EndLaterRelease says that a later release wrote a record. The mover has written nothing over it.
	EndLaterRelease EndReason = "later_release"
	// EndOperator says that no record counts, and that none shows a move: an operator names the side that served last.
	EndOperator EndReason = "operator"
	// EndBlocked says that something stands in the way of a move. The group is not stopped then, unless the stores refuse
	// its record too: a replica of the role service ends that stop.
	EndBlocked EndReason = "blocked"
	// EndUnanswered says that a store gave no answer before a move began. A later start can find it.
	EndUnanswered EndReason = "unanswered"
	// EndHolderLost says that the write of a holder had no answer after the new side was open. A new start finishes.
	EndHolderLost EndReason = "holder_write_without_answer"
	// EndStops says that the mover had to give up three stops.
	EndStops EndReason = "three_stops"
)

// Ends are all reasons for which a mover ends.
func Ends() []EndReason {
	return []EndReason{
		EndDone, EndSuperseded, EndLaterRelease, EndOperator, EndBlocked, EndUnanswered, EndHolderLost, EndStops,
	}
}

// Copied is a copy that this try has sent and whose write once had no answer. That write can still land, also after a
// later one was confirmed. Refused says that a store refused a later one, as a mailbox does where the first one stands.
type Copied struct {
	Message string
	Role    rolelease.Role
	Refused bool
}

// Found is a message that the clean-up has found on the side that the group has left, while the other side neither has it nor
// knows its end. Refused is why a store there did not take the copy.
type Found struct {
	Message Message
	Refused string
}

// State is what a mover knows between two decisions. A start sets Group, Goal, FirstGone, Key and Leave, and leaves the
// rest empty. It can also take over CleanAt and CleanOf from the last start in the same process.
//
// FirstGone is the word of a person that the first store of the groups' records is gone for good. The other one counts
// alone then, and the start only ends the move that is under way. Key is the secret that goes into the ids of copies.
// Leave has the StoredID of each copy that no server can read and that a person leaves behind on a way back.
//
// Unkept names two different lists of the small group's roles, of which the mover goes by one. Disputed are the roles of
// which a person has to ask the holder whether it still has the role. It stays until the mover ends.
//
// Number is the number of this try's first record, and Leaving the side that the group leaves. Own is the record that
// stands by the mover's last knowledge, and Wants the one that it is writing. Plan are the writes that the last reading
// asks for, Sent says how many of the first ones wait for their answers, and Busy how often in a row a store had another
// write on the same cutoff. Cuts are the mover's own cutoffs, and Empty the empty ones that it wrote.
//
// Trouble is why the last write is not done, and Refusals how often in a row a store refused one that the next reading
// asks for again. Refused is a refusal that ends the try.
//
// Asked are the messages about which the next reading asks a side: the one that the group leaves until the other one is
// open, and both in the clean-up. Former is the listeners' place before this mover opened the role service, and nil after
// a restart. Held are the roles for which this mover has seen a holder at the role service, which keeps the record of
// each. Stay names the copies that no longer count and that the role service cannot delete.
//
// Open are the messages that the clean-up has found and not settled, also where a later reading lacks them. One goes from
// the list once its copy is written, or a side knows that it was read or has ended. What is left is named at the end.
//
// CleanAt is when nothing was left to do on the side that the group has left, in the move with the number CleanOf. The
// second look comes ten minutes later, and a login can end before that. So a start that finds the same move, and the side
// still clean, waits only for the rest of that time.
type State struct {
	Group     string
	Goal      rolelease.Side
	FirstGone bool
	Key       []byte
	Leave     []string

	Step      Step
	Number    uint64
	Leaving   rolelease.Side
	Own       roles.Group
	Wants     *roles.Group
	Unsettled bool
	Revisions [2]uint64
	Small     []string
	Unkept    string
	Disputed  []Disputed
	Plan      []Action
	Sent      int
	Busy      int
	Trouble   string
	Refusals  int
	Cuts      map[Store]OwnCutoff
	Empty     map[Store]uint64
	Unsure    []Copied
	Told      []string
	Late      []string
	Asked     []Sent
	Held      []rolelease.Role
	Stay      []string
	Open      []Found
	Former    *rolelease.Place
	LateAt    Position
	Refused   string
	Partial   bool
	BeganAt   time.Time
	CutAt     time.Time
	StopAt    time.Time
	GaveUpAt  time.Time
	CleanAt   time.Time
	CleanOf   uint64
	CheckedAt time.Time
	Stops     int
	End       EndReason
	Cause     string
}

// Input is what happened since the last decision: the answers to its writes, or what it asked to read. What it did not
// ask for is nil. Checked has what stands in the way of a move and no side shows, and Now is the time after all of it.
// NotesAt is the time here once the records had come, since a reading of the sides can take long after that.
type Input struct {
	Now     time.Time
	Results []WriteResult
	Notes   *NotesRead
	NotesAt time.Time
	Sides   [2]*SideRead
	Checked *[]string
}

// Decision is what a mover does next: writes that go out together, a reading, or its end. Until is when it does so at the
// earliest. Notes, Sides and Check say what it reads, of the sides first the listeners' and then the role service's.
// CallsEnd is when the calls end while the group stands still, and zero where nothing ends them. Cause says in words why a
// try was given up or begun anew, what the mover waits for, or why it ends. Alarm says that somebody has to look at the
// cause.
type Decision struct {
	State    State
	Actions  []Action
	Until    time.Time
	Notes    bool
	Sides    [2]*ReadRequest
	Check    bool
	CallsEnd time.Time
	End      EndReason
	Cause    string
	Alarm    bool
}

const (
	clockLimit     = 10 * time.Second
	shortPace      = 10 * time.Second
	clearOfMinute  = 2 * time.Minute
	renewalAge     = 30 * time.Second
	stopLasts      = time.Second
	betweenStops   = time.Minute
	lookAgain      = 10 * time.Minute
	stopsAtMost    = 3
	fewLeft        = 20
	checkLasts     = time.Minute
	busyPause      = 5 * time.Millisecond
	busyAtMost     = 20
	refusalsAtMost = 5
)

// Next decides what a mover does, and says it with what the mover knows from then on.
func Next(state State, in Input) Decision {
	m := &mover{State: state, in: in}
	d := m.next()
	if paused := in.Now.Add(m.pause); m.pause > 0 && d.Until.Before(paused) {
		d.Until = paused
	}
	if !d.State.standsStill() {
		return d
	}
	ends := d.State.StopAt.Add(stopLasts)
	if d.Until.After(ends) {
		d.Until = ends
	}
	// No stop waits for a side, and the mover gives its own one up whatever a store says. Where it waits for the end of
	// another mover's stop, or for the word whether its record stands, it needs the records also after that time.
	if d.State.ownsStop() || d.Sides != [2]*ReadRequest{} || ends.After(rolelease.Latest(in.Now, d.Until)) {
		d.CallsEnd = ends
	}
	return d
}

// standsStill says whether the group is stopped, or is once the next write lands. The write that gives a stop up has the
// time that it needs.
func (s State) standsStill() bool {
	if s.Wants != nil && (s.Wants.StartedAt.IsZero() || s.Wants.Side == roles.GroupMoving) {
		return !s.Wants.StartedAt.IsZero()
	}
	return s.Own.Side == roles.GroupMoving
}

// ownsStop says whether this mover has stopped the group and has no record under way. It gives that stop up by itself.
func (s State) ownsStop() bool {
	return s.Own.Side == roles.GroupMoving && s.Wants == nil && s.Step != StepStart
}

type mover struct {
	State
	in    Input
	pause time.Duration
}

func (m *mover) next() Decision {
	in := m.in
	if in.Checked != nil && len(*in.Checked) == 0 {
		m.CheckedAt = in.Now
	}
	if m.Sent > 0 {
		if d, ends := m.answered(in.Results); ends {
			return d
		}
	}
	if m.ownsStop() && m.isOverdue() {
		return m.giveUp("the stop has lasted too long")
	}
	if m.Unsettled {
		if d, waits := m.settle(); waits {
			return d
		}
	}
	if len(m.Plan) > 0 {
		return m.send()
	}
	if m.End != "" {
		return m.ends(m.End, m.Cause)
	}
	switch m.Step {
	case StepRepair:
		return m.repair()
	case StepCutReceiving:
		return m.cutReceiving()
	case StepAhead:
		return m.copyAhead()
	case StepCutLeaving:
		return m.cutLeaving()
	case StepRest:
		return m.copyRest()
	case StepClean:
		return m.clean()
	case StepLook:
		return m.lookOnceMore()
	}
	return m.start()
}

// send gives the next write, or the next copies for different cutoffs: the servers take one write on a cutoff at a time.
func (m *mover) send() Decision {
	m.Sent = 1
	if m.Plan[0].Kind == ActionCopy {
		under := map[Store]bool{}
		for m.Sent = 0; m.Sent < len(m.Plan) && m.Plan[m.Sent].Kind == ActionCopy && !under[m.Plan[m.Sent].Copy.Cutoff.Store]; m.Sent++ {
			under[m.Plan[m.Sent].Copy.Cutoff.Store] = true
		}
	}
	d := Decision{State: m.State, Actions: m.Plan[:m.Sent], Cause: m.Trouble}
	if m.Busy > 0 {
		d.Until = m.in.Now.Add(busyPause)
	}
	return d
}

func (m *mover) plans(plan []Action) Decision {
	m.Plan = plan
	return m.send()
}

func (m *mover) ends(end EndReason, cause string) Decision {
	causes := []string{cause, m.Unkept}
	if len(m.Stay) > 0 {
		causes = append(causes, "the role service lists copies that it cannot delete, and their messages have moved or ended: "+strings.Join(m.Stay, ", "))
	}
	causes = append(causes, m.notCarried())
	cause = sentences(slices.DeleteFunc(causes, func(s string) bool { return s == "" }))
	return Decision{State: m.State, End: end, Cause: cause, Alarm: end != EndDone || cause != ""}
}

func (m *mover) receiving() rolelease.Side { return other(m.Leaving) }

func other(side rolelease.Side) rolelease.Side {
	if side == rolelease.SideListener {
		return rolelease.SideService
	}
	return rolelease.SideListener
}

func at(side rolelease.Side) int {
	if side == rolelease.SideListener {
		return 0
	}
	return 1
}

func (m *mover) side(side rolelease.Side) *SideRead { return m.in.Sides[at(side)] }

// reads asks for the sides, and for the groups' records where a step rests on them.
func (m *mover) reads(until time.Time, notes bool, sides ...rolelease.Side) Decision {
	d := Decision{State: m.State, Until: until, Notes: notes, Cause: cmp.Or(m.Refused, m.waitsFor(), m.Trouble)}
	for _, side := range sides {
		request := &ReadRequest{Small: m.Small, Place: m.Own.Place}
		if side == m.Leaving {
			request.Place = m.leftAt()
		}
		if m.cleansUp() || side == m.Leaving {
			request.Sent = m.Asked
		}
		for _, store := range storesOf(side) {
			if own, ok := m.Cuts[store]; ok {
				request.After = append(request.After, own)
			}
		}
		d.Sides[at(side)] = request
	}
	return d
}

// waitsFor names a store that has given no answer.
func (m *mover) waitsFor() string {
	if notes := m.in.Notes; notes != nil {
		for store := m.decides(); store < len(notes.Rest); store++ {
			if !answers(m.group()[store]) {
				return fmt.Sprintf("the store %d of the groups' records gives no answer: %s", store+1, m.group()[store].Cause)
			}
		}
	}
	for i, read := range m.in.Sides {
		if read != nil && read.State != ReadFound {
			return noAnswer([]rolelease.Side{rolelease.SideListener, rolelease.SideService}[i], *read)
		}
	}
	return ""
}

// has says whether what a step needs was read, and read whole.
func (m *mover) has(notes bool, sides ...rolelease.Side) bool {
	if notes && m.in.Notes == nil {
		return false
	}
	for _, side := range sides {
		if read := m.side(side); read == nil || read.State != ReadFound {
			return false
		}
	}
	return true
}

func (m *mover) isOverdue() bool {
	_, over := rolelease.GiveUpStop(m.Own.Note(true), true, m.in.Now.Sub(m.StopAt))
	return over
}

// verdict is what becomes of the plan after the answer to one of its writes.
type verdict uint8

const (
	planGoesOn verdict = iota
	writeAgain
	// readAnew drops the plan. The next reading says what is missing.
	readAnew
	tryEnds
)

// answered takes the answers to the writes that went out together. What has to go out once more stays ahead of the rest.
func (m *mover) answered(results []WriteResult) (Decision, bool) {
	sent, rest := m.Plan[:m.Sent], m.Plan[m.Sent:]
	m.Sent, m.Plan, m.Trouble = 0, rest, ""
	var again []Action
	busy, drops := false, false
	for i, a := range sent {
		r := results[i]
		if r.Failure == FailureCutoffBusy && m.Busy < busyAtMost {
			again, busy = append(again, a), true
			continue
		}
		v, d := m.taken(a, r)
		switch v {
		case tryEnds:
			return d, true
		case writeAgain:
			again = append(again, a)
		case readAnew:
			drops = true
		}
	}
	m.Busy++
	if !busy {
		m.Busy = 0
	}
	m.Plan = slices.Concat(again, m.Plan)
	if drops {
		m.Plan = nil
	}
	if m.Refusals >= refusalsAtMost {
		return m.leaves(m.Trouble), true
	}
	return Decision{}, false
}

func (m *mover) taken(a Action, r WriteResult) (verdict, Decision) {
	if r.Failure == FailureCopyStays && a.MayStay != "" {
		m.Stay = append(m.Stay[:len(m.Stay):len(m.Stay)], a.MayStay)
		return planGoesOn, Decision{}
	}
	switch r.State {
	case WriteDone:
		m.Refusals = 0
	case WriteRefused:
		m.Trouble = "a store refused a write: " + r.Cause
	default:
		m.Trouble, m.pause = "a write had no answer: "+r.Cause, pause
	}
	switch {
	case a.Kind == ActionNote:
		v, d := m.noteAnswered(a.Note, r)
		if r.State == WriteRefused {
			m.refusedAgain()
		}
		return v, d
	case r.State == WriteRefused:
		switch {
		case r.Failure == FailureCopyStays && m.Step == StepRest:
			m.Refused = m.Trouble
		case a.Kind == ActionCutoff || a.Kind == ActionDelete || a.Kind == ActionLane:
			m.refusedAgain()
		case a.Kind == ActionCopy && m.mayStand(a.Copy.Message):
		case a.Kind == ActionCopy && m.cleansUp():
			m.refuse(a.Copy.Message, r.Cause)
		default:
			m.Refused = m.Trouble
		}
		return readAnew, Decision{}
	case r.State != WriteDone:
		switch a.Kind {
		case ActionCopy:
			m.doubt(a.Copy.Message)
			return writeAgain, Decision{}
		case ActionNotice, ActionEnd:
			return writeAgain, Decision{}
		case ActionHolder:
			return tryEnds, m.holderLost(a.Holder.Holder)
		}
		return readAnew, Decision{}
	}
	switch a.Kind {
	case ActionCutoff:
		m.cutoffStands(a, r.Revision)
	case ActionCopy:
		if m.cleansUp() {
			name := nameOf(a.Copy.Message)
			m.Late = append(m.Late[:len(m.Late):len(m.Late)], name)
			m.Open = slices.DeleteFunc(slices.Clone(m.Open), func(f Found) bool { return nameOf(f.Message) == name })
		}
	case ActionNotice:
		m.Told = append(m.Told[:len(m.Told):len(m.Told)], nameOf(a.Notice.Message))
	}
	return planGoesOn, Decision{}
}

// refusedAgain counts a refusal after which the next reading says what is missing. One can come of a store that has
// changed meanwhile, and after that the mover waits longer each time.
func (m *mover) refusedAgain() {
	m.pause = time.Duration(m.Refusals) * pause
	m.Refusals++
}

// leaves ends a try whose writes a store refuses each time, as it does where the mover lacks a right.
func (m *mover) leaves(cause string) Decision {
	m.Plan, m.Refusals = nil, 0
	switch {
	case m.Wants != nil && m.Wants.StartedAt.IsZero():
	case m.Own.Side == roles.GroupMoving:
		return m.giveUp(cause)
	case m.Step == StepCutReceiving || m.Step == StepAhead:
		return m.abandon(EndBlocked, cause)
	}
	return m.ends(EndBlocked, cause)
}

func (m *mover) holderLost(h Holder) Decision {
	cause := "the write of the holder of " + h.Lease.Role.Key() + " had no answer"
	m.Plan = nil
	switch {
	case m.Own.Side == roles.GroupMoving:
		return m.giveUp(cause)
	case m.Step == StepClean:
		return m.ends(EndHolderLost, cause)
	}
	return m.beginAgain(cause)
}

// beginAgain leaves a try that has not stopped the group. The next number shuts out what this one has under way.
func (m *mover) beginAgain(cause string) Decision {
	m.Step, m.Plan = StepStart, nil
	d := m.reads(time.Time{}, true, rolelease.SideListener, rolelease.SideService)
	d.Cause = cause
	return d
}

// abandon takes the start time out of the record of a move that has not stopped the group, and ends.
func (m *mover) abandon(end EndReason, cause string) Decision {
	m.End, m.Cause = end, cause
	d := m.write(m.withoutMove())
	d.Cause = cause
	return d
}

// giveUp lets the leaving side go on, by the rule that every replica of the role service follows.
func (m *mover) giveUp(cause string) Decision {
	const anyTime = time.Hour
	note, _ := rolelease.GiveUpStop(m.Own.Note(true), true, anyTime)
	record := m.withoutMove()
	record.Side, record.Place = roles.GroupSide(note.Side), note.Place
	m.Cause = cause
	d := m.write(record)
	d.Cause = cause
	return d
}

func (m *mover) again(notes bool, sides ...rolelease.Side) Decision {
	return m.reads(time.Time{}, notes, sides...)
}

// repair holds back every late write of both sides before a record names one of them again.
func (m *mover) repair() Decision {
	both := []rolelease.Side{rolelease.SideListener, rolelease.SideService}
	if !m.has(true, both...) {
		return m.again(true, both...)
	}
	notes := m.group()
	if m.isNewer() {
		return m.ends(EndLaterRelease, laterRelease)
	}
	if !answers(notes[0]) || !answers(notes[1]) {
		return m.again(true, both...)
	}
	if !contradict(notes) {
		m.Step = StepStart
		return m.start()
	}
	if why := m.unfit(); len(why) > 0 {
		return m.ends(EndBlocked, sentences(why))
	}
	for _, side := range both {
		for _, c := range m.side(side).Cutoffs {
			if n := len(c.Values); n > 0 && c.Values[n-1].Number == m.Number && m.isForeign(c.Store, c.Values[n-1]) {
				return m.repairAnew()
			}
		}
	}
	var plan []Action
	for _, side := range both {
		cut, higher := m.cut(side, m.Number, storesOf(side)...)
		if higher != "" {
			return m.ends(EndSuperseded, higher)
		}
		plan = append(plan, cut...)
	}
	switch {
	case len(plan) > 0:
		return m.plans(plan)
	case m.Refused != "":
		return m.ends(EndBlocked, m.Refused)
	}
	there := m.receiving()
	m.dispute()
	if d, waits := m.partly(there, both...); waits {
		return d
	}
	if m.Partial {
		return m.ends(EndBlocked, m.missing(there))
	}
	mail, asks := m.mailToSettle()
	if asks {
		return m.again(true, both...)
	}
	plan = slices.Concat(m.holdersToSettle(), mail)
	switch {
	case len(plan) > 0:
		return m.plans(plan)
	case len(m.Unsure) > 0:
		return m.repairAnew()
	}
	d := m.begin(mended(notes))
	if d.Cause == "" {
		d.Cause, d.Alarm = m.Unkept, m.Unkept != ""
	}
	return d
}

// repairAnew begins the repair with a number above each cutoff, so that no earlier write of a copy or a holder lands.
func (m *mover) repairAnew() Decision {
	m.forget()
	m.Number = m.nextNumber(m.highestCutoff())
	return m.repair()
}

const oldCopiesStay = "the role service has copies of an earlier move that stay there, since the listeners neither have their messages unread nor know them as read"

// cutReceiving is step 3. A copy of an earlier move goes once the listeners have its message, or know that it was read or
// has ended. Another one can be all that is left of its message, and the group comes to it. One whose end the role service
// has noted stays until that has told the sender.
func (m *mover) cutReceiving() Decision {
	here, there := m.Leaving, m.receiving()
	if !m.has(true, there) {
		return m.again(true, there)
	}
	if d, waits := m.settle(); waits {
		return d
	}
	plan, higher := m.cut(there, m.Number, storesOf(there)...)
	switch {
	case higher != "":
		return m.ends(EndSuperseded, higher)
	case len(plan) > 0:
		return m.plans(plan)
	}
	var lost []Message
	if old := m.oldCopies(); len(old) > 0 {
		if !m.has(true, here) {
			return m.again(true, here, there)
		}
		inDoubt, asks := slices.DeleteFunc(slices.Clone(old), func(e Message) bool { return outcomeEnds(e) && untold(e) == "" }), false
		if lost, asks = m.lacking(inDoubt, here); asks {
			return m.again(true, here, there)
		}
		plan = m.deletesOf(slices.DeleteFunc(old, func(e Message) bool {
			return slices.ContainsFunc(lost, func(x Message) bool { return x.StoredID == e.StoredID })
		}))
		lost = slices.DeleteFunc(lost, outcomeEnds)
	}
	if len(plan) > 0 {
		return m.plans(plan)
	}
	m.Step, m.CutAt, m.Asked = StepAhead, m.in.Now, nil
	d := m.copyAhead()
	if len(lost) > 0 {
		d.Cause, d.Alarm = strings.TrimPrefix(d.Cause+"; "+oldCopiesStay, "; "), true
	}
	return d
}

// oldCopies has the copies that earlier movers wrote into the mailboxes.
func (m *mover) oldCopies() []Message {
	var old []Message
	for _, e := range m.side(m.receiving()).Messages {
		if e.Store.Kind == StoreMailbox && e.Record.Move > 0 && e.Sequence < m.Cuts[e.Store].Revision {
			old = append(old, e)
		}
	}
	return old
}

func (m *mover) copyAhead() Decision {
	here, there := m.Leaving, m.receiving()
	if clear := m.CutAt.Add(waitOf(clearOfMinute)); there == rolelease.SideListener && m.in.Now.Before(clear) {
		return m.reads(clear, true, here, there)
	}
	if !m.has(true, here, there) {
		return m.again(true, here, there)
	}
	if d, waits := m.settle(); waits {
		return d
	}
	switch cut, higher := m.cut(there, m.Number, storesOf(there)...); {
	case higher != "":
		return m.ends(EndSuperseded, higher)
	case len(cut) > 0:
		m.Step, m.Refused = StepCutReceiving, ""
		return m.plans(cut)
	case m.Refused != "":
		return m.abandon(EndBlocked, m.Refused)
	}
	if here == rolelease.SideService {
		for _, h := range m.side(here).Holders {
			if h.Lease.Holder != nil && !slices.Contains(m.Held, h.Lease.Role) {
				m.Held = append(m.Held[:len(m.Held):len(m.Held)], h.Lease.Role)
			}
		}
	}
	if m.asksForEnds() {
		return m.again(true, here, there)
	}
	diff := m.compare()
	if why := diff.cannotEnd(there); why != "" {
		return m.beginAgain(why)
	}
	plan, ripe := slices.Concat(diff.ends, diff.copies, diff.holders), m.BeganAt.Add(shortPace)
	if next := m.GaveUpAt.Add(betweenStops); m.Stops > 0 && next.After(ripe) {
		ripe = next
	}
	early := m.in.Now.Before(ripe)
	switch {
	case len(plan) > fewLeft || early && len(plan) > 0:
		return m.plans(plan)
	case early:
		return m.reads(ripe, true, here, there)
	}
	if why := m.unfit(); len(why) > 0 {
		return m.abandon(EndBlocked, sentences(why))
	}
	if d, waits := m.partly(here, here, there); waits {
		return d
	}
	if m.Partial {
		return m.abandon(EndBlocked, m.missing(here))
	}
	if old := m.oldRenewals(); len(old) > 0 {
		return m.plans(old)
	}
	if d, waits := m.checks(here, there); waits {
		return d
	}
	record := m.Own
	record.Side, record.From, record.Number = roles.GroupMoving, roles.GroupSide(here), m.Number+1
	m.StopAt = m.in.Now
	return m.write(record)
}

// checks asks for what no side shows, where a move to the role service begins and where it stops the group. The answer
// takes seconds, so the sides are read after it, and it counts for a while if that reading still asks for copies.
func (m *mover) checks(sides ...rolelease.Side) (Decision, bool) {
	isFresh := !m.CheckedAt.IsZero() && m.in.Now.Sub(m.CheckedAt) < checkLasts
	switch {
	case m.receiving() != rolelease.SideService || isFresh:
		return Decision{}, false
	case m.in.Checked != nil:
		return m.holdsBack(EndBlocked, sentences(*m.in.Checked)), true
	}
	d := m.again(true, sides...)
	d.Check = true
	return d, true
}

// partly asks once more where the leader of the side of counts more messages than the reading has.
func (m *mover) partly(of rolelease.Side, sides ...rolelease.Side) (Decision, bool) {
	short := m.missing(of) != ""
	if short && !m.Partial {
		m.Partial = true
		return m.again(true, sides...), true
	}
	m.Partial = short
	return Decision{}, false
}

func (m *mover) cutLeaving() Decision {
	if !m.has(true, m.Leaving) {
		return m.again(true, m.Leaving)
	}
	if d, waits := m.settle(); waits {
		return d
	}
	plan, higher := m.cut(m.Leaving, m.Number+1, storesOf(m.Leaving)...)
	if higher != "" {
		return m.ends(EndSuperseded, higher)
	}
	if !slices.ContainsFunc(plan, func(a Action) bool { return a.Kind == ActionCutoff && a.Cutoff.Number == 0 }) {
		m.Step = StepRest
	}
	if len(plan) > 0 {
		return m.plans(plan)
	}
	return m.again(false, m.Leaving, m.receiving())
}

func (m *mover) copyRest() Decision {
	here, there := m.Leaving, m.receiving()
	if !m.has(false, here, there) {
		return m.again(false, here, there)
	}
	lost, higherHere := m.cut(here, m.Number+1, storesOf(here)...)
	gone, higherThere := m.cut(there, m.Number, storesOf(there)...)
	switch {
	case higherHere+higherThere != "":
		return m.ends(EndSuperseded, higherHere+higherThere)
	case len(lost) > 0:
		m.Step = StepCutLeaving
		return m.plans(lost)
	case len(gone) > 0:
		return m.giveUp("a cutoff of the receiving side is gone")
	case m.Refused != "":
		return m.giveUp(m.Refused)
	}
	if why := m.unfit(); len(why) > 0 {
		return m.giveUp(sentences(why))
	}
	if d, waits := m.partly(here, here, there); waits {
		return d
	}
	if m.Partial {
		return m.giveUp(m.missing(here))
	}
	if m.asksForEnds() {
		return m.again(false, here, there)
	}
	diff := m.compare()
	if why := diff.cannotEnd(there); why != "" {
		return m.giveUp(why)
	}
	plan := slices.Concat(diff.ends, diff.notices, diff.copies, diff.deletes, diff.holders)
	switch {
	case len(plan) > 0:
		return m.plans(plan)
	case diff.order != "":
		return m.giveUp(diff.order)
	}
	return m.write(m.opened(diff))
}

func (m *mover) opened(diff difference) roles.Group {
	record := m.Own
	record.Side, record.From, record.Number, record.Read = roles.GroupSide(m.receiving()), "", m.Number+2, nil
	last := m.lastRead()
	for _, p := range last {
		record.Read = append(record.Read, p.Sequence)
	}
	if m.Leaving == rolelease.SideService {
		record.Place = m.firstCutoff()
		record.Place.Void = diff.void
		return record
	}
	if last[0].Sequence > 0 {
		record.Place = rolelease.Place{Number: last[0].Sequence, At: last[0].At}
	}
	return record
}

// lastRead is how far the leaving side was read: one position for each stream of role mail, and one for the log. What lies
// behind the shortest list of the log was not read whole.
func (m *mover) lastRead() []Position {
	positions := slices.SortedFunc(slices.Values(m.side(m.Leaving).Positions), func(a, b Position) int { return int(a.Store.Number) - int(b.Store.Number) })
	if m.Leaving == rolelease.SideService {
		return positions
	}
	return []Position{slices.MinFunc(positions, func(a, b Position) int { return cmp.Compare(a.Sequence, b.Sequence) })}
}

// clean is step 9. A server can lead in the stop that lacks messages which it once had, and nothing shows that. So nothing
// goes before the receiving side has or had it. What that side refuses stays, and keeps nothing else back.
func (m *mover) clean() Decision {
	here, there := m.Leaving, m.receiving()
	if !m.has(true, here, there) {
		return m.again(true, here, there)
	}
	if d, waits := m.settle(); waits {
		return d
	}
	switch cut, higher := m.cut(here, m.Number+1, holderStore(here)); {
	case higher != "":
		return m.ends(EndSuperseded, higher)
	case len(cut) > 0:
		m.CleanAt = time.Time{}
		return m.plans(cut)
	}
	if d, waits := m.partly(here, here, there); waits {
		return d
	}
	plan, asks := m.toClear(m.readAlready())
	switch {
	case asks:
		return m.again(true, here, there)
	case m.Refused != "" && len(m.toCarry()) == 0:
		return m.ends(EndBlocked, m.Refused)
	}
	read := m.side(here)
	for _, lane := range read.Lanes {
		if through := m.readUpTo(Store{Kind: StoreLog}); lane.Through < through || lane.Open && lane.Through == through {
			plan = append(plan, Action{Kind: ActionLane, Side: here, Lane: LaneWrite{
				Role: lane.Role, Subject: lane.Subject, Revision: lane.Revision, Through: through,
			}})
		}
	}
	for _, h := range read.Holders {
		if h.Lease.Holder != nil {
			plan = append(plan, m.writeHolder(here, m.released(h)))
		}
	}
	if len(m.Open)+len(plan) > 0 {
		m.CleanAt = time.Time{}
	}
	d, waits := m.carriesLate(plan)
	var left []string
	if m.Partial {
		left = append(left, m.missing(here))
	}
	if !waits {
		if m.CleanAt.IsZero() || m.CleanOf != m.Number {
			m.CleanAt, m.CleanOf = m.in.Now, m.Number
		}
		if len(m.Open) > 0 {
			left = append(left, m.notCarried())
		}
		m.Step, m.Partial = StepLook, false
		m.triesAgain()
		d = m.lookOnceMore()
	}
	if len(left) > 0 {
		d.Cause, d.Alarm = strings.TrimPrefix(d.Cause+"; "+sentences(left), "; "), true
	}
	return d
}

// carriesLate copies what is open behind cutoffs of its own on the receiving side, and carries out the rest after that.
func (m *mover) carriesLate(rest []Action) (Decision, bool) {
	there := m.receiving()
	if len(m.Open) > 0 {
		cut, higher := m.cut(there, m.Number, mailStores(there)...)
		switch {
		case higher != "":
			return m.ends(EndSuperseded, higher), true
		case len(cut) > 0:
			m.triesAgain()
			return m.plans(cut), true
		}
	}
	late := m.toCarry()
	plan := slices.Concat(m.copiesOf(late, there), rest)
	if len(plan) == 0 {
		return Decision{}, false
	}
	d := m.plans(plan)
	if len(late) > 0 {
		d.Cause, d.Alarm = "messages still came to the side that the group has left", true
	}
	return d, true
}

// leftAt is the place by which the leaving side is read. Until the mover that opened the role service has cleaned up, that
// is the listeners' place before, so that the reading still shows what the new place covers.
func (m *mover) leftAt() rolelease.Place {
	if m.Step == StepClean && m.Former != nil {
		return *m.Former
	}
	return m.Own.Place
}

func (m *mover) readUpTo(store Store) uint64 {
	for i, s := range mailStores(m.Leaving) {
		if (s.Kind == StoreLog || s == store) && i < len(m.Own.Read) {
			return m.Own.Read[i]
		}
	}
	return 0
}

// lookOnceMore is step 10. The place goes behind what it found only if nothing of that is left: a place that covers a
// message hides it from each later mover.
func (m *mover) lookOnceMore() Decision {
	here, there := m.Leaving, m.receiving()
	if due := m.CleanAt.Add(waitOf(lookAgain)); m.in.Now.Before(due) {
		return m.reads(due, true, here, there)
	}
	if !m.has(true, here, there) {
		return m.again(true, here, there)
	}
	if d, waits := m.settle(); waits {
		return d
	}
	if d, waits := m.partly(here, here, there); waits {
		return d
	}
	deletes, asks := m.toClear(m.stillThere())
	if asks {
		return m.again(true, here, there)
	}
	if d, waits := m.carriesLate(deletes); waits {
		return d
	}
	record := m.withoutMove()
	if m.LateAt.Sequence > 0 && here == rolelease.SideListener && len(m.Open) == 0 && !m.Partial {
		record.Place = rolelease.Place{Number: m.LateAt.Sequence, At: m.LateAt.At}
	}
	return m.write(record)
}
