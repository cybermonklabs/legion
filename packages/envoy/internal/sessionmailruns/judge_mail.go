package sessionmailruns

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type mailKnown struct {
	box     string
	boxSure bool
	// heardSince is the highest number that the library has heard of since its reading began anew: what it had reached before may be
	// forgotten until then.
	heardSince uint64
	// refusedAs are the refusals that have gone out, for the repeats of one whose mailbox is gone.
	refusedAs map[refusedAs]bool
	// glimpsed are mailboxes that only a live copy has named before another took their place. A further copy of one may
	// bring it back or not, so what the library owes to the present mailbox waits for the next page: boxInDoubt.
	glimpsed   map[string]bool
	boxInDoubt bool
	// boxNamed says that a page, a heartbeat or an answer has named a mailbox in this program.
	boxNamed bool
	boxAt    time.Time
	heard    uint64
	mayCount uint64
	// mayCountBy is the message of that number: once the library has it, no read goes for it.
	mayCountBy *message
	mayReach   uint64
	number     uint64
	reset      bool
	resetAt    time.Time
	resetWaits time.Time
	// anewForAWord says that the reading begins anew for the number of a dropped copy alone.
	anewForAWord bool
	more         bool
	pageFrom     time.Time
	pageUntil    time.Time
	gapsAsked    bool
	owesAnother  bool
	// anotherBy is the message whose live copy owes that read.
	anotherBy *message
	// anotherIn is the mailbox that this copy named.
	anotherIn     string
	reading       []seen
	through       native.SessionPlace
	floor         native.SessionPlace
	confirmed     uint64
	knowsPlace    bool
	answeredPlace native.SessionPlace
	oldFloor      uint64
	sentHighest   uint64
	gapsAt        time.Time
	anotherAt     time.Time
	anotherBox    string
	// heardAfter is the highest number of the present mailbox that the library has heard of since a word named that one.
	heardAfter    uint64
	olderAnswered string
	answeredAt    time.Time
	justBefore    []stood
	regular       time.Time
	// regularBefore is when the next regular heartbeat of the connection before was due: after a "bad request" the 90 seconds may count
	// over both (rule 11).
	regularBefore time.Time
	// regularUp counts the regular heartbeats from the first one of the present connection.
	regularUp time.Time
	// regularStill is when the regular heartbeat was due that the last one came just before: that one may have been another.
	regularStill time.Time
	items        []*held
	gaps         map[string]gapStands
	gapAs        map[string]native.SessionMailPageGap
	// reached is the highest number that the library has had in the present mailbox: reach need not name one up to it again (rule 1).
	reached uint64
	// begunAt is the number that the library had when its reading began anew: a page can have brought it in that very moment.
	begunAt uint64
	// leftOffAt is the number that the reading had reached when it was last to begin anew.
	leftOffAt uint64
	// pagedBox is the mailbox of the last page that counted, unless another one has been the present one since.
	pagedBox string
	// mayReadAnew says that a late copy of a message came which the library may have forgotten, at or below its own number.
	mayReadAnew bool
	// receiptUnread is when the last answer to a receipt came that could not be read.
	receiptUnread time.Time
	// namedByPage is the message that the last page named as the host's last: a receipt has named it already.
	namedByPage *native.SessionHandled
	overAt      map[string]time.Time
	readsGone   int
	// pagedRead is the number of the last read that had its page. A read that was owed when a receipt was answered, and that had
	// none, may be the present one or have ended. mayTell are gaps that the page of such a read names: the host may hear of them again.
	pagedRead int
	mayTell   map[string]bool
	// numberedTo is the refused message that has a number of the present mailbox now.
	numberedTo map[uint64]string
	// showsAt is the message that a page or a live copy in line has shown last under a number of the present mailbox, and passedAt
	// is a refused one that a later page has gone over without showing it there (rule 8).
	showsAt, passedAt map[uint64]string
	// lostUpTo is the last lost number that a page has named for a mailbox: a receipt may pass what the service finds again.
	lostUpTo map[string]uint64
	heardAs  map[string]uint64
	forgets  map[string]bool
	mayGive  map[string]native.SessionPlace
	// floorAt is the place as it stood before a copy of such a message came: the copy holds it there once the host gets it.
	floorAt    map[string]native.SessionPlace
	left       map[string]bool
	readNumber map[string]int
	keptUntil  map[string]int
	// mayKeep are the gaps whose last read is one that the library may leave out: it may have forgotten them.
	mayKeep    map[string]bool
	namedAgain map[string]bool
	confirms   map[string]bool
	// takenAt is when a live copy in line came under a number that something else is known by: the reading may begin anew with it, and a page whose
	// read was out then may be dropped (rule 3).
	takenAt time.Time
	// otherResetAt is when the reading last began anew for another reason than a number: then a page from before is dropped whole.
	otherResetAt time.Time
	// liveAs is the place that a live copy in line has shown under a number, until a page shows whose number it is.
	liveAs map[uint64]native.SessionPlace
	// furthestIn is the highest number that a page has reached in each mailbox.
	furthestIn map[string]uint64
	// offered are gaps that the host may hear of on this connection, and need not: those of a page that cannot be read because its number has not
	// risen, and those that only a dropped page has named, once a later page has gone past them (rule 3). mayNameAgain are those of the first
	// kind that a receipt has named already, and those of a receipt that counts as not sent since its mailbox was left (rule 5).
	offered      map[string]*held
	mayNameAgain map[string]bool
	// everConfirmed are the gaps that a receipt of this program has ever named: one that the service names again is not new.
	everConfirmed map[string]bool
	receiptAt     time.Time
	finished      map[string]string
	refusals      map[string]*refusalOwed
	putOffAt      map[string]time.Time
	highest       uint64
	// mayBeHighest is a number that only a dropped page has shown: it may count in at_host or not (HB13).
	mayBeHighest uint64
	// behindHoles counts the live copies behind one that the library has not got: it counts them as dropped or not.
	behindHoles uint64
	// readsForOthers says that a read has gone out after a copy whose stored subject is another session's: a library that keeps its number
	// reads for it, and what follows that copy may come by the page (rule 4).
	readsForOthers bool
	newest         *native.SessionHandled
	sentNewest     *native.SessionHandled
	lastBeat       time.Time
	heardFirst     bool
	beatConn       int
	placeSure      bool
	// beganBefore is the first copy of the page that began the present reading, if that page came from the start: what
	// stands before it the service has itself, so a receipt need not name it (rule 4).
	beganBefore uint64
	cameBack    map[string]uint64
	givenBox    map[string]string
	droppedOne  bool
	// firstInDoubt says that the first page of this connection came while a sign-in may have been owed: a library may have dropped it.
	firstInDoubt bool
	said         map[string]map[string]uint64
	waitOf       map[string][2]time.Time
	// sentEver is the highest place that a receipt has named in each mailbox: one that goes again waits as a repeated call does.
	sentEver map[string]uint64
	pagedAt  time.Time
	// afterStart says that a sign-in was stored while a copy waited: the library may read again, and need not give it from memory.
	afterStart  bool
	triesOfRead map[string]bool
	fromStart   bool
	readTaken   bool
	// backsTo are the places to which pages from the start have taken the service back, in their order (rule 5).
	backsTo []uint64
	backsAt map[string]int
	// moves counts the changes of the mailbox. A receipt from before one may count as not sent, so its place goes again at once
	// or after its pause (rule 5). The same holds where a page has taken the place back before the answer came: receiptWaits is
	// how long the library may let it wait.
	moves         int
	movesAt       map[string]int
	receiptWaits  time.Time
	afterRecovery bool
	// anewForLog says that the sign-in for another log is stored and no later page has come: a library may read its mailbox anew for it and
	// drop what comes live until then.
	anewForLog bool
	// newerTry is a try of a read that was out when the page of an older one came, and newerUntil is how long the next read may wait for it.
	newerTry   string
	newerUntil time.Time
	// startsAnew says that the last read named no number of its own mailbox, and that no page has answered it.
	startsAnew bool
	// placeHere says that a page of the present connection has named the place.
	placeHere bool
	// waitsAlone says that the last page has named a wait at most, and not that more is to come.
	waitsAlone bool
	// endsShort says that the last page has ended below the number that its read named, without a reason: it holds back no live copy (rule 11).
	endsShort bool
	// lowerRow counts the answers in a row on this connection that showed the place below the highest one ever sent.
	lowerRow int
	// mayLeaveAt is when the last sign-in was stored while a recovery was open: a read that was out then may be left for a new one (rule 3).
	// givenUpRead is the one that the library has left.
	mayLeaveAt  time.Time
	givenUpRead string
	unread      map[inNumber]unread
	mayCountAt  time.Time
	// mayCountHeard is when that number came, also where the library has its message.
	mayCountHeard time.Time
	// gapSeq is the number of a gap's entry that came live while the mailbox was in doubt, and gapAt when: a read may go for it.
	gapSeq uint64
	gapAt  time.Time
	// namelessAt is when a live copy came without an id that can be read: a page cannot say that it has shown that one.
	namelessAt time.Time
	// shownAs is the highest number under which a page that counts, or a live copy that was taken, has shown a message.
	shownAs map[string]uint64
	// goneOver are the open messages from another mailbox whose number here a page has passed without showing them.
	goneOver map[string]bool
	// heardIn are the numbers that the library learned of a mailbox while that was the present one: they count there again,
	// for reach too (rule 2).
	heardIn map[string]uint64
	// mayBox is a mailbox that an older answer names, while only a live copy has named the present one.
	mayBox  string
	mayTake map[string]native.SessionPlace
	// others are the calls that named a mailbox and heard other_mailbox (rule 2).
	others map[boxCall]*otherRow
	// awaits is when a receipt or a refusal heard other_mailbox: both may wait for the page of the read that goes for that answer.
	awaits time.Time
	// shownIn are all numbers under which each mailbox has shown a message, also by what was dropped.
	shownIn map[inBox][]uint64
	// broughtIn are the numbers under which a page that was taken or a live copy in line has brought a message.
	broughtIn map[inBox][]uint64
	// beatOver is when the last heartbeat had its answer.
	beatOver time.Time
	// answeredLate is the late answer to the last heartbeat, which the library may count.
	answeredLate *lateAnswer
	// mayGoOver is what an older heartbeat has said that names another mailbox: the library may go by it at once (rule 2).
	mayGoOver *lateAnswer
	// heardOf is when a page or a live copy first showed the library a number of each message, also one that it dropped.
	heardOf map[inNumber]time.Time
}

type boxCall struct{ verb, box string }

// otherRow is a row of calls of one kind for one mailbox, one of which has heard other_mailbox: the next one that names it waits for rule
// 11's pauses, until such a call has an answer that says how it went. least counts the answers other_mailbox, but for those to calls that
// were out together, and calls has each call without an answer that says how it went.
type otherRow struct {
	least              int
	calls              map[string]bool
	from, until, heard time.Time
	// once says that a call for this mailbox may go on the present connection, one time, before its pause is over (rule 11).
	once bool
}

func (r *otherRow) counts(c call) {
	r.calls[c.requestID] = true
	r.until = latest(r.until, time.Now().Add(aQuarterMore(ownPauses[min(len(r.calls), len(ownPauses))-1])))
}

func (c call) mailbox() boxCall {
	switch {
	case c.mail != nil:
		return boxCall{c.verb, c.mail.MailboxID}
	case c.receipt != nil:
		return boxCall{c.verb, c.receipt.MailboxID}
	case c.refuse != nil:
		return boxCall{c.verb, c.refuse.MailboxID}
	}
	return boxCall{}
}

// awaitsAPage says that the read for an other_mailbox is out or called malformed, or that a wait, a missing list or its own pause after
// other_mailbox holds it.
func (w *world) awaitsAPage() bool {
	mail := w.paceOf(native.SessionCallVerbMail)
	return !w.awaits.IsZero() && (mail.open != nil || mail.unfit || mail.tries > 0 || time.Now().Before(mail.mayWaitUntil()) || w.otherHolds(native.SessionCallVerbMail) || w.mailNoList || w.noList || w.owesStart)
}

func (w *world) otherRowOf(c call) *otherRow {
	r := w.others[c.mailbox()]
	if r == nil {
		r = &otherRow{calls: map[string]bool{}}
		w.others[c.mailbox()] = r
	}
	return r
}

// mayHearOther is for an other_mailbox to a call that the library had left behind: the next one may wait for the pause, or go.
func (w *world) mayHearOther(c call) {
	w.otherRowOf(c).counts(c)
	w.awaits = time.Now()
}

func (w *world) hearsOther(c call) {
	r, now := w.otherRowOf(c), time.Now()
	if !c.at.Before(r.heard) {
		r.least++
	}
	r.heard, w.awaits = now, now
	r.from, r.until = c.at.Add(ownPauses[min(r.least, len(ownPauses))-1]), time.Time{}
	r.counts(c)
}

// hearsNothingOfIt lengthens the pause after other_mailbox for a call without an answer, or with one that does not say how the call went,
// such as one that cannot be read or no_list.
func (w *world) hearsNothingOfIt(c call) {
	if r := w.others[c.mailbox()]; r != nil && c.mailbox().box != "" {
		r.counts(c)
	}
}

// hearsHowItWent ends the pauses after other_mailbox. After an answer that the library may leave out, it may stay with them.
func (w *world) hearsHowItWent(c call, a answer) {
	r := w.others[c.mailbox()]
	if r == nil {
		return
	}
	if a.page == nil && a.places == nil && a.refused == nil {
		if a.refusal == nil || a.refusal.Code != native.SessionCallRefusalOtherMailbox {
			w.hearsNothingOfIt(c)
		}
		return
	}
	r.from, r.least = time.Time{}, 0
	if p := w.paceOf(w.keyOf(c)); p.open != nil && p.open.requestID == c.requestID {
		delete(w.others, c.mailbox())
	}
}

func (w *world) judgesOther(c call) {
	named := c.mailbox()
	r := w.others[named]
	if r != nil && r.once && (named.verb != native.SessionCallVerbMail || w.firstPage) {
		r.once = false
		return
	}
	// A receipt that had no answer since then, or one that asks for patience, goes again after its own pause (rule 11).
	p := w.paceOf(w.keyOf(c))
	isRepeat := c.receipt != nil && (p.tries > 0 || p.named) && p.askedBy != nil && p.askedBy.mailbox() == named
	if r != nil && !isRepeat && !w.stopping && !w.ending && time.Now().Before(r.from.Add(-clockGrain)) {
		w.fail("waits", "%s names the mailbox %s once more %s before its pause is over", c, named.box, time.Until(r.from))
	}
}

// afterOther is until when a call of this kind for the present mailbox may wait for its pause after other_mailbox.
func (w *world) afterOther(verb string) time.Time {
	if r := w.others[boxCall{verb, w.box}]; r != nil && w.box != "" {
		return r.until
	}
	return time.Time{}
}

func (w *world) otherHolds(verb string) bool { return time.Now().Before(w.afterOther(verb)) }

type inBox struct{ box, name string }

// inNumber is one of the numbers under which a mailbox has shown a message.
type inNumber struct {
	inBox
	seq uint64
}

// unread is a number under which the library has heard of a message that the host has not got. It holds the place until a page has
// gone over it whose read went out after that word, whatever a live copy shows there since. A read is owed as long, or, for a word that came
// while another mailbox was the present one, until one page has come whose read went out after it (rule 4).
type unread struct {
	message *message
	at      time.Time
	foreign bool
	owed    bool
	// isEntry is for fan-out's own entry and for a gap that a dropped page has named, which are no message: any page that goes over the
	// number ends the hold.
	isEntry bool
	// isKnown is for a message that the host has not finished. Its number may hold the place, and has to once isTaken says that a live copy in
	// line has shown another one there, or once the library has dropped the message.
	isKnown, isTaken bool
	// isOthers is for a copy whose stored subject is not the session's own: a library may keep its number, or let it count for nothing.
	isOthers bool
}

type gapStands int

const (
	gapHeld gapStands = iota
	gapSaved
)

type seen struct {
	seq     uint64
	place   native.SessionPlace
	message *message
	// isLive says that a live copy in line has shown it there, and no page since.
	isLive bool
}

type held struct {
	name    string
	message *message
	gap     *native.SessionMailPageGap
	seq     uint64
	conn    int
	open    bool
	givenAt time.Time
	sleeps  bool
	// moves counts the changes of the mailbox when the host got it.
	moves int
	// droppedAt is when a library may have dropped it, since the reading begins anew: the next page from the start shows (rule 3). For a gap that
	// is offered it is when its page was dropped, until a later page has gone past the gap.
	droppedAt time.Time
}

type refusalOwed struct {
	message         *message
	seq             uint64
	seqs, confirmed []uint64
	over            bool
	// covered are the numbers of the message that were known when a refusal was answered: one is enough for all of them.
	// again are those that a page has shown once more since: the service has lost the refusal, so it may go again.
	covered, again []uint64
	// lost are those that go again and have no answer yet: a place may wait for it.
	lost []uint64
	// waits is the pause of its last call where the mailbox has changed since. A wait that the service named goes on in any mailbox, and the
	// pause of a call without an answer in waitsIn alone: a library can have stayed there until a page named another one (rule 2).
	waits   *pacing
	waitsIn string
	// since is when the refusal last went or was first owed, and before what it was until its last call. heldUntil is the wait
	// that the service named for the refusal of another message: it may hold this one as well, but only one that has waited
	// longer can do so again.
	since, before, heldUntil time.Time
}

// holdsOtherRefusals notes that the refusals of other messages may wait for the time that the service has named for this one.
func (w *world) holdsOtherRefusals(c call) {
	by := w.refusalAt(c)
	if by == nil {
		return
	}
	for _, r := range w.refusals {
		if r != by && !r.over && (r.heldUntil.IsZero() || by.before.Before(r.since)) {
			r.heldUntil = w.paceOf(by.key()).until
		}
	}
}

func (r *refusalOwed) key() string {
	return native.SessionCallVerbRefuse + " " + native.FormatSequence(r.seq)
}

type refusedAs struct {
	box, session string
	seq          uint64
	reason       native.SessionRefuseReason
}

func newMailKnown() mailKnown {
	return mailKnown{refusedAs: map[refusedAs]bool{}, others: map[boxCall]*otherRow{}, glimpsed: map[string]bool{}, lostUpTo: map[string]uint64{}, numberedTo: map[uint64]string{}, showsAt: map[uint64]string{}, passedAt: map[uint64]string{}, mayTell: map[string]bool{}, shownIn: map[inBox][]uint64{}, broughtIn: map[inBox][]uint64{}, heardOf: map[inNumber]time.Time{}, unread: map[inNumber]unread{}, shownAs: map[string]uint64{}, goneOver: map[string]bool{}, heardIn: map[string]uint64{}, movesAt: map[string]int{}, mayTake: map[string]native.SessionPlace{}, left: map[string]bool{}, givenBox: map[string]string{}, heardAs: map[string]uint64{}, forgets: map[string]bool{}, mayGive: map[string]native.SessionPlace{}, floorAt: map[string]native.SessionPlace{}, sentEver: map[string]uint64{}, waitOf: map[string][2]time.Time{}, backsAt: map[string]int{}, said: map[string]map[string]uint64{}, cameBack: map[string]uint64{},
		gaps: map[string]gapStands{}, gapAs: map[string]native.SessionMailPageGap{}, overAt: map[string]time.Time{}, readNumber: map[string]int{}, keptUntil: map[string]int{}, mayKeep: map[string]bool{}, namedAgain: map[string]bool{}, confirms: map[string]bool{}, everConfirmed: map[string]bool{}, finished: map[string]string{},
		refusals: map[string]*refusalOwed{}, putOffAt: map[string]time.Time{}, offered: map[string]*held{}, furthestIn: map[string]uint64{}, liveAs: map[uint64]native.SessionPlace{}, mayNameAgain: map[string]bool{}, reset: true,
	}
}

func (w *world) newReading() {
	w.placeSure, w.beganBefore = false, 0
	w.oldFloor = max(w.oldFloor, w.floor.Seq)
	if w.knowsPlace || w.floor.Seq > w.confirmed {
		w.floor = w.answeredPlace
	}
	w.through = w.floor
	w.forgetsWhatIsRead()
	clear(w.offered)
	w.dropWaiting()
	w.resets()
	w.resetWaits, w.pageFrom, w.pageUntil = time.Time{}, time.Time{}, time.Time{}
	w.waitsForPage()
	w.newerTry, w.newerUntil, w.startsAnew, w.placeHere, w.lowerRow = "", time.Time{}, false, false, 0
}

func (w *world) resets() {
	w.anewForAWord = false
	if !w.reset {
		w.leftOffAt = w.number
	}
	w.reset, w.resetAt, w.otherResetAt, w.more = true, time.Now(), time.Now(), false
	w.heard, w.begunAt = max(w.heard, w.number), max(w.begunAt, w.number)
	w.number, w.heardSince = 0, 0
}

// readTo is how far the reading has come. One that begins anew may count as far as it was before.
func (w *world) readTo() uint64 {
	if w.reset {
		return w.leftOffAt
	}
	return w.number
}

func (w *world) hearsOf(seq uint64) {
	w.heard, w.heardSince, w.heardAfter = max(w.heard, seq), max(w.heardSince, seq), max(w.heardAfter, seq)
}

// owesReach is the highest number that a read has to name: one that was reached before the reading began anew counts again only
// once the library has heard of it since.
func (w *world) owesReach() uint64 {
	if w.heard > w.reached {
		return w.heard
	}
	return w.heardSince
}

// isStale says that a page is dropped since its read went out before the last sign-in, or before the reading began anew.
func (w *world) isStale(at time.Time) bool { return !w.takesPages(at) || at.Before(w.resetAt) }

// offersGaps takes from a page whose number has not risen what a library may take: its gaps, and those that it knows as from any other page
// (rule 11).
func (w *world) offersGaps(c call, p *native.SessionMailPage) {
	if w.isStale(c.at) || p.MailboxID != w.box {
		return
	}
	for _, g := range p.Gaps {
		name := gapName(g.GapID)
		_, isKnown := w.gaps[name]
		switch {
		case isKnown:
		case !w.overAt[name].IsZero():
			w.mayNameAgain[name] = true
		default:
			w.offered[name] = w.heldGap(g)
		}
	}
}

func (w *world) heldGap(g native.SessionMailPageGap) *held {
	return &held{name: gapName(g.GapID), gap: &g, conn: w.conn, sleeps: w.mark || w.noList}
}

func (w *world) dropWaiting() {
	w.items = slices.DeleteFunc(slices.Clone(w.items), func(i *held) bool {
		if !i.open && i.gap != nil {
			delete(w.gaps, i.name)
			w.pastGaps = false
		}
		return !i.open
	})
}

// firstMailbox takes in a mailbox while no page, heartbeat or answer has named one: a live copy alone makes nothing anew.
func (w *world) firstMailbox(id string) {
	if id == w.box {
		return
	}
	if w.box != "" {
		w.heardIn[w.box] = max(w.heardIn[w.box], w.heard)
	}
	w.box, w.heard, w.reached, w.mayReach, w.mayCount = id, 0, 0, w.heardIn[id], 0
}

// hearsNamed takes in the mailbox that a heartbeat or an answer without a page names.
func (w *world) hearsNamed(id string, sentAt time.Time) {
	if w.data.Form.ReturnsByAPage && w.box != "" && id != w.box && w.left[id] && !sentAt.Before(w.boxAt) {
		w.asks(&w.owesAnother)
		if w.anotherBox, w.heardAfter = id, 0; !w.firstPage {
			w.mayBox, w.mayReach = id, max(w.mayReach, w.heardIn[id])
		}
		if !sentAt.Before(w.pagedAt) {
			w.pageFrom, w.pageUntil = time.Time{}, time.Time{}
		}
		return
	}
	w.hearsMailbox(id, sentAt)
}

func (w *world) hearsMailbox(id string, sentAt time.Time) {
	w.mayGoOver = nil
	if !w.boxNamed {
		w.boxNamed = true
		w.firstMailbox(id)
		return
	}
	if sentAt.Before(w.boxAt) && w.box != "" {
		if !w.boxSure && !w.firstPage {
			w.mayBox = id
		}
		// The present mailbox stays until a page names the other one, and one read may go for that page (rule 2).
		w.mayRead = w.mayRead || id != w.box
		return
	}
	if w.mayBox = ""; id == w.box {
		return
	}
	w.boxAt = time.Now()
	if w.box != "" {
		w.left[w.box], w.glimpsed[w.box] = true, !w.boxSure && (!w.left[w.box] || w.glimpsed[w.box])
		w.heardIn[w.box] = max(w.heardIn[w.box], w.heard, w.number)
	}
	known := w.box != "" || w.highest > 0
	delete(w.waitOf, w.box)
	leaves := w.box
	w.box, w.pagedBox = id, ""
	if !known {
		return
	}
	w.moves++
	if p := w.paceOf(native.SessionCallVerbReceipt); !p.since.IsZero() {
		w.leftSince, p.since = p.since, time.Time{}
	}
	maps.Copy(w.mayOffSince, w.offSince)
	clear(w.offSince)
	w.sentHighest, w.lowerRow = 0, 0
	if p := w.paceOf(native.SessionCallVerbReceipt); p.repairs {
		p.from, p.repairs, p.tries, p.goes, p.least = time.Time{}, false, 0, 0, 0
	}
	w.paceOf(native.SessionCallVerbMail).mayGoAnew, w.paceOf(native.SessionCallVerbReceipt).mayGoAnew = true, true
	w.answeredPlace, w.oldFloor = native.SessionPlace{}, 0
	w.heard, w.through, w.floor, w.confirmed, w.knowsPlace, w.reading, w.highest = 0, native.SessionPlace{}, native.SessionPlace{}, 0, false, nil, 0
	w.mayBeHighest = 0
	clear(w.offered)
	w.dropWaiting()
	before, begun := w.resetAt, w.reset && !w.boxSure
	if w.resets(); begun {
		w.resetAt, w.mayRead = before, true
	}
	w.heardAfter, w.leftOffAt = 0, 0
	w.heard, w.reached, w.begunAt, w.mayCount, w.mayReach, w.resetWaits, w.pageFrom, w.pageUntil = 0, 0, 0, 0, w.heardIn[id], time.Time{}, time.Time{}, time.Time{}
	w.waitsForPage()
	w.cameBack, w.heardAs, w.shownAs, w.goneOver = map[string]uint64{}, map[string]uint64{}, map[string]uint64{}, map[string]bool{}
	for at, numbers := range w.shownIn {
		if at.box == id {
			w.heardAs[at.name] = slices.Max(numbers)
		}
	}
	clear(w.mayTake)
	for at, x := range w.unread {
		if at.box == id {
			x.foreign, x.owed, x.isTaken = true, !x.isEntry && !x.isKnown && !x.isOthers, false
			w.unread[at] = x
		}
	}
	for _, x := range w.open {
		if x.message == nil {
			continue
		}
		if seq := w.said[id][x.message.name]; x.box == id || seq > 0 {
			w.cameBack[x.message.name] = seq
			if x.box == id {
				w.cameBack[x.message.name] = max(seq, x.order.seq)
			}
		}
	}
	for _, r := range w.refusals {
		switch p := w.paceOf(r.key()); {
		case p.named && time.Now().Before(p.until) || p.unfit:
			p.open, p.mayGoAnew = nil, true
			r.waits, r.waitsIn = p, ""
		case p.open != nil || time.Now().Before(p.until):
			p.settles()
			p.from = time.Time{}
			r.waits, r.waitsIn = p, leaves
		}
		delete(w.pace, r.key())
		r.seq, r.seqs, r.confirmed = 0, nil, nil
	}
	clear(w.numberedTo)
	clear(w.showsAt)
	clear(w.liveAs)
	clear(w.passedAt)
}

func (w *world) handledUpTo() uint64 {
	if w.firstWaiting() != nil || w.reset {
		return 0
	}
	return w.number
}

func (w *world) openCalls() int {
	n := 0
	for _, i := range w.items {
		if i.open {
			n++
		}
	}
	return n
}

// laterOpen is a later copy or gap of the present mailbox that the host still has: one that was put off waits for it (rule 3). A gap stands
// in the row before the copies of its page, whatever its number says (rule 9).
func (w *world) laterOpen(x *held) *held {
	at := slices.Index(w.items, x)
	for k, i := range w.items {
		isLater := k > at
		if x.gap == nil && i.gap == nil {
			isLater = i.seq > x.seq
		}
		if isLater && i.open && w.givenBox[i.name] == w.box {
			return i
		}
	}
	return nil
}

func (w *world) firstWaiting() *held {
	i := slices.IndexFunc(w.items, func(i *held) bool { return !i.open })
	if i < 0 {
		return nil
	}
	return w.items[i]
}

// isAhead says that the reading, since it began anew, has not come as far as a copy that waits from before: the library gives it from memory,
// or has dropped it and reads on (rule 3).
func (w *world) isAhead(x *held) bool { return !w.reset && x.seq > w.number }

func (x *held) mayBeDropped() bool { return !x.droppedAt.IsZero() }

// waitBefore says that all that waits before a gap was put off: the gap may go before it (rule 9).
func (w *world) waitBefore(gap *held) bool {
	for _, x := range w.items {
		if x == gap {
			return true
		}
		if _, off := w.putOffAt[x.name]; !x.open && !off {
			return false
		}
	}
	return true
}

func (w *world) forgetsWhatIsRead() {
	w.reading = slices.DeleteFunc(slices.Clone(w.reading), func(s seen) bool { return !w.isOpen(s.message) && (!w.refusing(s.message) || w.refusedAt(s)) })
}

func (w *world) passesWhatIsGone(c call, p *native.SessionMailPage, own native.SessionPlace) {
	for _, m := range w.messages {
		at := w.copyOfMessage(m)
		brought := slices.ContainsFunc(p.Copies, func(x native.SessionMailCopy) bool { return x.MessageID == m.id })
		if !brought && (at == nil || at.seq > c.mail.After[sessionID] && at.seq <= own.Seq) {
			delete(w.offSince, m.name)
		}
	}
}

// saysNumbers takes from a page that is dropped which numbers the open messages have in its mailbox.
// namesAgain says whether the library knows a gap that a page names. One that the host has saved goes out once more, if
// its receipt was out, or if the read of this page was out or owed when that receipt was answered (rule 9).
func (w *world) namesAgain(c call, name string) bool {
	state, held := w.gaps[name]
	switch {
	case held && state == gapSaved && w.confirms[name]:
		w.namedAgain[name], w.mayTell[name] = true, true
	case !held && w.keptUntil[name] > 0 && w.readNumber[c.requestID] <= w.keptUntil[name]:
		w.gaps[name], w.mayTell[name] = gapSaved, w.mayKeep[name]
	case !held && w.pagedRead < w.keptUntil[name]:
		w.gaps[name], w.mayTell[name] = gapSaved, true
	case !held && !w.overAt[name].IsZero():
		w.gaps[name], w.mayTell[name] = gapSaved, true
	default:
		return held
	}
	return true
}

func (w *world) dropsPage(c call, p *native.SessionMailPage) {
	if p.MailboxID == w.box {
		for _, copied := range p.Copies {
			if m := w.byID(copied.MessageID); m != nil && w.hostHas(m) {
				w.mayBeHighest = max(w.mayBeHighest, copied.Seq)
			}
		}
	}
	w.saysNumbers(p)
	for _, g := range p.Gaps {
		name := gapName(g.GapID)
		if w.namesAgain(c, name) {
			continue
		}
		if w.offered[name] == nil {
			w.offered[name] = w.heldGap(g)
			w.offered[name].droppedAt = time.Now()
		}
		if g.LastLost > 0 {
			w.missesGap(&message{name: name}, g.MailboxID, g.LastLost)
		}
	}
	if p.RetryAfterMs > 0 {
		wait := min(max(time.Duration(p.RetryAfterMs)*time.Millisecond, time.Second), longestWait)
		w.waitOf[p.MailboxID] = [2]time.Time{time.Now().Add(wait), time.Now().Add(aQuarterMore(wait))}
		w.waitsForPage()
	}
	if _, asked := c.mail.After[sessionID]; !asked && p.MailboxID == w.box {
		w.takesThePlaceBack(p)
	}
	for _, copied := range p.Copies {
		w.misses(w.byID(copied.MessageID), p.MailboxID, copied.Seq, p.MailboxID != w.box)
	}
}

func holdsCopy(p *native.SessionMailPage, id string) bool {
	return slices.ContainsFunc(p.Copies, func(m native.SessionMailCopy) bool { return m.MessageID == id })
}

// knowsOfMissing says whether a dropped copy of this mailbox waits for its page, and whether one may.
func (w *world) knowsOfMissing() (owed, may bool) {
	for at, x := range w.unread {
		if at.box == w.box && !w.hasGot(x.message) {
			owed, may = owed || x.owed, true
		}
	}
	return owed, may
}

func (w *world) misses(m *message, box string, seq uint64, foreign bool) {
	if m == nil || w.hasGot(m) {
		if m != nil && w.forgets[m.name] {
			w.mayRead, w.mayReadAnew = true, w.mayReadAnew || box == w.box && seq <= w.number
		}
		if m != nil && w.refusals[m.name] != nil && !w.refusals[m.name].over {
			w.mayRead = true
		}
		if m != nil && w.isUnfinished(m) && !w.isRead(m, seq) {
			at := inNumber{inBox{box, m.name}, seq}
			w.unread[at] = unread{message: m, at: time.Now(), foreign: foreign, isKnown: true, isTaken: w.isTakenLive(at) && !(w.isOpen(m) && w.cameBack[m.name] >= seq)}
			w.readsAtAWord()
		}
		return
	}
	w.unread[inNumber{inBox{box, m.name}, seq}] = unread{message: m, at: time.Now(), foreign: foreign, owed: true}
	if box != w.box {
		return
	}
	if !foreign {
		w.mayReach = max(w.mayReach, seq)
	}
	if seq <= w.number && !w.reset {
		w.readsAnewForAWord()
	}
}

// missesGap is for fan-out's own entry in a live copy, and for a gap that a dropped page has named under a number: no receipt passes that
// number until a page has gone over it, since the service takes the loss as told then.
func (w *world) missesGap(gap *message, box string, seq uint64) {
	if box != w.box || seq > w.number {
		w.unread[inNumber{inBox{box, gap.name}, seq}] = unread{message: gap, at: time.Now(), isEntry: true}
	}
}

// mayMiss is for a copy whose stored subject is not the session's own (rule 4).
func (w *world) mayMiss(c *stored, box string) {
	if box == w.box {
		w.mayRead, w.mayReach = true, max(w.mayReach, c.seq)
		w.mayReadAnew = w.mayReadAnew || c.seq <= w.number
		w.unread[inNumber{inBox{box, c.message.name}, c.seq}] = unread{message: c.message, at: time.Now(), isOthers: true}
	}
}

// isTakenLive says that a live copy in line has shown another message under this number of the present mailbox, and no page since.
func (w *world) isTakenLive(at inNumber) bool {
	return at.box == w.box && slices.ContainsFunc(w.reading, func(s seen) bool { return s.isLive && s.seq == at.seq && s.message.name != at.name })
}

// holds says whether a word on a dropped copy holds the place of the present mailbox, or whether it may.
func (w *world) holds(at inNumber, x unread, may bool) bool {
	switch {
	case at.box != w.box:
		return false
	case x.isOthers:
		return may
	case x.isKnown && x.isTaken && w.finished[x.message.name] != "":
		return may
	}
	return x.isKnown && (x.isTaken || w.refusing(x.message) && w.isTakenLive(at)) || !w.hasGot(x.message)
}

// isAtAWord says that the library's own number has reached one that a dropped copy may hold: a read may go for it that names no number.
func (w *world) isAtAWord() bool {
	for at, x := range w.unread {
		if at.seq <= w.number && w.holds(at, x, true) {
			return true
		}
	}
	return false
}

// readsAtAWord begins the reading anew where a live copy has brought the library's own number to one that is owed a read: no page from after
// it goes over that number (rule 4). A read that is out and went after the word still does.
func (w *world) readsAtAWord() {
	out := w.paceOf(native.SessionCallVerbMail).open
	for at, x := range w.unread {
		if at.seq > w.number || !w.holds(at, x, false) {
			continue
		}
		if x.isKnown && !x.foreign && !x.owed && !w.refusing(x.message) {
			// The host has this message, so its number is free once both are finished: a library may read for it, and need not.
			w.mayRead, w.mayReadAnew = true, true
			w.mayDropGaps()
			continue
		}
		if x.isEntry || !x.foreign {
			x.owed = true
			w.unread[at] = x
		}
		if x.owed && !w.reset && (out == nil || out.at.Before(x.at) || out.mail.After[sessionID] >= at.seq) {
			w.readsAnewForAWord()
		}
	}
}

// readsAnewForAWord begins the reading anew, since the library's own number has reached that of a message which the host has not got.
func (w *world) readsAnewForAWord() {
	other := w.otherResetAt
	w.resets()
	w.otherResetAt = other
	w.resetWaits, w.anewForAWord = time.Now(), true
	w.mayDropGaps()
}

// mayDropWaiting lets a library drop with its reading what a page has brought and the host never had, as when the host puts off a copy from
// before the connection (rule 3). A gap that was put off may go with it too, and come again with the next page (rule 9).
func (w *world) mayDropWaiting() {
	for _, i := range w.items {
		if _, off := w.putOffAt[i.name]; !i.open && (!off || i.gap != nil) {
			i.droppedAt = time.Now()
		}
	}
}

// mayDropGaps lets a library drop with its reading the gaps that wait. The copies of a page go to the host all the same (rule 3).
func (w *world) mayDropGaps() {
	for _, i := range w.items {
		if i.gap != nil && !i.open {
			i.droppedAt = time.Now()
		}
	}
}

// takesWhatCame takes the copies of a page whose read was out when the reading began anew for a number: they go to the host, and the page raises
// no place, ends no hold and settles no number (rules 3 and 4).
func (w *world) takesWhatCame(p *native.SessionMailPage) {
	came := false
	for _, copied := range p.Copies {
		if m := w.byID(copied.MessageID); m != nil && !w.hasGot(m) && !m.silentlyRefused() {
			w.items, came = append(w.items, &held{name: m.name, message: m, seq: copied.Seq, conn: w.conn}), true
		}
	}
	if came {
		w.pageHelps(true, false, false)
	}
}

// mayCounts takes the number of a live copy that names a mailbox which nothing else has named yet: a read is owed from after
// it. A message that the library has already needs none, and the entry of a gap may do without.
func (w *world) mayCounts(c *stored) {
	if c.gap {
		w.gapSeq, w.gapAt = c.seq, time.Now()
		return
	}
	if c.seq >= w.mayCount {
		w.mayCount, w.mayCountBy, w.mayCountHeard = c.seq, c.message, time.Now()
	}
	if !w.hasGot(c.message) {
		w.mayCountAt = time.Now()
	}
}

func (w *world) hasGot(m *message) bool {
	return w.finished[m.name] != "" || w.refusals[m.name] != nil || slices.ContainsFunc(w.items, func(i *held) bool { return i.message == m }) || w.isOpen(m)
}

// settles ends what a page has gone over, if its read went out after the word.
func (w *world) settles(c call, own native.SessionPlace) {
	for at, x := range w.unread {
		if at.box != w.box {
			continue
		}
		after := c.at.Before(x.at)
		isOver := (!after || x.isEntry) && own.Seq >= at.seq && c.mail.After[sessionID] < at.seq
		if isOver || !x.isTaken && w.hasGot(x.message) && !(x.isKnown && w.isUnfinished(x.message)) {
			delete(w.unread, at)
			continue
		}
		if !after && x.foreign {
			x.owed = false
			w.unread[at] = x
		}
		if x.owed && at.seq <= w.number && !w.reset {
			w.readsAnewForAWord()
		}
	}
}

// holdsThePlace is the message with the lowest number that no receipt may pass, whatever the pages have shown.
//
// An open message that the host got in this mailbox holds the highest number that it has here, whatever a page shows there, and one that the
// host got in another mailbox holds its number here until a page has gone over it without showing the message. From then on a receipt may pass
// it or wait: may says whether to count it still, and with it each number of an unfinished message that no page of the present reading has shown.
func (w *world) holdsThePlace(may bool) (by *message, from uint64) {
	hold := func(holds bool, m *message, seq uint64) {
		if holds && (from == 0 || seq < from || seq == from && m.name < by.name) {
			by, from = m, seq
		}
	}
	for at, x := range w.unread {
		hold(w.holds(at, x, may), x.message, at.seq)
	}
	for _, i := range w.items {
		seq := max(i.seq, w.heardAs[i.name])
		hold(i.open && i.message != nil && w.givenBox[i.name] == w.box && !w.isRead(i.message, seq), i.message, seq)
	}
	for name, seq := range w.cameBack {
		m := w.message(name)
		hold(w.isOpen(m) && w.givenBox[name] != w.box && (may || !w.goneOver[name]) && seq > w.confirmed, m, seq)
	}
	if !may {
		return by, from
	}
	for at, numbers := range w.shownIn {
		if m := w.message(at.name); at.box == w.box && w.isUnfinished(m) {
			for _, seq := range numbers {
				hold(!w.isRead(m, seq) && seq > w.confirmed && w.passedAt[seq] != at.name, m, seq)
			}
		}
	}
	return by, from
}

// isRead says that the present reading has this message under this number.
func (w *world) isRead(m *message, seq uint64) bool {
	return slices.ContainsFunc(w.reading, func(s seen) bool { return s.seq == seq && s.message == m })
}

// isUnfinished says that the host has the message or has put it off, or that its refusal has no answer.
func (w *world) isUnfinished(m *message) bool {
	return w.refusing(m) || slices.ContainsFunc(w.items, func(i *held) bool { return i.message == m && w.givenBox[m.name] != "" })
}

// contested says that the library has heard of another message under the number of this one: a read may settle which it is.
func (w *world) contested(x *held) bool {
	for at, other := range w.unread {
		if at.box == w.box && at.seq == x.seq && other.message != x.message {
			return true
		}
	}
	return false
}

func (w *world) owesAWord() *message {
	var by *message
	for at, x := range w.unread {
		if x.owed && w.holds(at, x, false) && (by == nil || at.name < by.name) {
			by = x.message
		}
	}
	return by
}

// waitsForPage lets the wait hold that a dropped page of the present mailbox has named.
func (w *world) waitsForPage() {
	if at := w.waitOf[w.box]; time.Now().Before(at[1]) {
		w.pageFrom, w.pageUntil = latest(w.pageFrom, at[0]), latest(w.pageUntil, at[1])
	}
}

func (w *world) saysNumbers(p *native.SessionMailPage) {
	w.hearsNumbers(p)
	for _, copied := range p.Copies {
		if m := w.byID(copied.MessageID); m != nil && w.isOpen(m) {
			if w.said[p.MailboxID] == nil {
				w.said[p.MailboxID] = map[string]uint64{}
			}
			w.said[p.MailboxID][m.name] = max(w.said[p.MailboxID][m.name], copied.Seq)
			if p.MailboxID == w.box {
				w.cameBack[m.name] = max(w.cameBack[m.name], copied.Seq)
			}
		}
	}
}

func (w *world) hearsNumbers(p *native.SessionMailPage) {
	for _, copied := range p.Copies {
		if m := w.byID(copied.MessageID); m != nil {
			at := inBox{p.MailboxID, m.name}
			w.shownIn[at] = append(w.shownIn[at], copied.Seq)
			w.hearsOfNumber(inNumber{at, copied.Seq})
		}
	}
	if p.MailboxID != w.box {
		return
	}
	for _, copied := range p.Copies {
		if m := w.byID(copied.MessageID); m != nil {
			w.heardAs[m.name] = max(w.heardAs[m.name], copied.Seq)
		}
	}
}

func (w *world) hearsOfNumber(at inNumber) {
	if _, ok := w.heardOf[at]; !ok {
		w.heardOf[at] = time.Now()
	}
}

// mayForget notes which finished messages the library may have forgotten: both its own place and the answered one have
// passed the highest number that it has heard for them, and no read from the start is owed or out (rule 1).
func (w *world) mayForget() {
	place, known := w.place()
	if p := w.pace[native.SessionCallVerbMail]; !known || !w.knowsPlace || w.reset || p != nil && p.open != nil {
		return
	}
	for name, as := range w.finished {
		if seq := w.heardAs[name]; as == string(Handled) && seq > 0 && seq <= min(place.Seq, w.confirmed) {
			w.forgets[name] = true
		}
	}
}

func (w *world) takesThePlaceBack(p *native.SessionMailPage) {
	own, named := p.Through[sessionID]
	if len(p.Copies) == 0 && !named {
		return
	}
	first := own.Seq + 1
	if len(p.Copies) > 0 {
		first = p.Copies[0].Seq
	}
	if w.knowsPlace && first <= w.confirmed {
		w.confirmed, w.answeredPlace = first-1, native.SessionPlace{}
	} else if first > w.sentHighest {
		return
	}
	w.backsTo = append(w.backsTo, first-1)
}

// bringsNew says that a page has a message or a gap that the library has not got.
func (w *world) bringsNew(p *native.SessionMailPage) bool {
	return slices.ContainsFunc(p.Copies, func(x native.SessionMailCopy) bool {
		m := w.byID(x.MessageID)
		return m != nil && !w.hasGot(m)
	}) || slices.ContainsFunc(p.Gaps, func(g native.SessionMailPageGap) bool {
		_, held := w.gaps[gapName(g.GapID)]
		return !held && w.overAt[gapName(g.GapID)].IsZero()
	})
}

func (w *world) hearsPage(c call, p *native.SessionMailPage) {
	if w.data.Form.DropsForASignIn && (w.otherLogSure || w.owesStart && !w.owesNames) && w.signInHoldsThePage() {
		w.droppedOne = true
		w.dropsPage(c, p)
		return
	}
	if w.isStale(c.at) {
		if w.takesPages(c.at) && w.anewForAWord && !c.at.Before(w.otherResetAt) && p.MailboxID == w.box {
			w.takesWhatCame(p)
		}
		w.dropsPage(c, p)
		return
	}
	if p.MailboxID != w.box && c.at.Before(w.boxAt) && w.box != "" {
		w.resets()
		w.box = ""
		w.dropsPage(c, p)
		return
	}
	isFirst, isNew := !w.heardFirst, w.bringsNew(p)
	inDoubt := w.data.Form.DropsForASignIn && w.waitsForAnotherLog()
	w.droppedOne = w.droppedOne || inDoubt
	w.afterRecovery, w.anewForLog, w.pagedBox = false, false, p.MailboxID
	isAsked := w.asksLeft != "" && !c.at.Before(w.leftAt)
	w.hearsLog(p.LogID, isAsked)
	if isAsked {
		w.asksLeft, w.mayRead = "", w.mayRead || c.at.Equal(w.leftAt)
	}
	w.hearsMailbox(p.MailboxID, c.at)
	own, named := p.Through[sessionID]
	over := func(seq uint64) bool { return c.mail.After[sessionID] < seq && seq <= own.Seq }
	isFurther := own.Seq > max(w.reached, w.begunAt)
	isReturn := isFurther && own.Seq <= w.furthestIn[p.MailboxID]
	w.furthestIn[p.MailboxID] = max(w.furthestIn[p.MailboxID], own.Seq)
	var brought []string
	stood := false
	defer func() {
		if inDoubt || stood && w.reset {
			w.mayLose(brought)
		}
		w.pageHelps(isNew, isFurther, isFirst || isReturn)
	}()
	_, asked := c.mail.After[sessionID]
	first := !w.firstPage
	w.firstPage, w.heardFirst = true, true
	w.firstInDoubt = first && inDoubt
	w.placeHere, w.startsAnew = w.placeHere || named, w.startsAnew && (asked || !named)
	before := w.number
	again := w.data.Form.Tries == EachPageCounts && w.readTaken
	w.readTaken = true
	if !asked {
		w.takesThePlaceBack(p)
		w.beganBefore = 0
		switch {
		case len(p.Copies) > 0:
			w.beganBefore = p.Copies[0].Seq
		case w.knowsPlace:
			w.beganBefore = w.confirmed + 1
		}
	} else {
		w.beganBefore = min(w.beganBefore, c.mail.After[sessionID])
	}
	if !asked && !again {
		before = 0
		if named {
			w.oldFloor = max(w.oldFloor, w.floor.Seq, w.through.Seq)
			if w.knowsPlace || w.floor.Seq > w.confirmed {
				w.floor = w.answeredPlace
			}
			w.forgetsWhatIsRead()
			w.reset = false
		}
	}
	stood = !w.reset
	// A page's gaps go before the first of its copies that the host doesn't have open. A copy that still waits from before, such as one
	// that was put off, stands on a page from the start once more, so those gaps go before it too.
	behind := len(w.items)
	if i := slices.IndexFunc(w.items, func(i *held) bool { return !i.open && i.message != nil && holdsCopy(p, i.message.id) }); i >= 0 && !asked {
		behind = i
	}
	for _, g := range p.Gaps {
		w.lostUpTo[g.MailboxID] = max(w.lostUpTo[g.MailboxID], g.LastLost)
		name := gapName(g.GapID)
		delete(w.offered, name)
		if w.namesAgain(c, name) {
			continue
		}
		w.gaps[name], w.gapAs[name] = gapHeld, g
		w.items = slices.Insert(w.items, behind, w.heldGap(g))
		behind++
		brought = append(brought, name)
	}
	if c.isPastTheGaps(p) {
		for _, x := range w.offered {
			x.droppedAt = time.Time{}
		}
	}
	w.pagedRead = max(w.pagedRead, w.readNumber[c.requestID])
	for _, copied := range p.Copies {
		if m := w.byID(copied.MessageID); m != nil && copied.Seq > before {
			w.brings(m, native.SessionPlace{Seq: copied.Seq, LogID: copied.LogID, LogSeq: copied.LogSeq}, false)
		}
	}
	if c.at.Before(w.takenAt) {
		w.mayDropGaps()
	}
	w.findsDropped(c, p, own)
	w.saysNumbers(p)
	for _, copied := range p.Copies {
		if m := w.byID(copied.MessageID); m != nil {
			at := inBox{p.MailboxID, m.name}
			w.broughtIn[at] = append(w.broughtIn[at], copied.Seq)
		}
	}
	for _, r := range inOrder(w.refusals) {
		for _, seq := range r.seqs {
			if shown := slices.ContainsFunc(p.Copies, func(x native.SessionMailCopy) bool { return x.Seq == seq && x.MessageID == r.message.id }); !shown && named && over(seq) {
				w.passes(r.message, seq)
			}
		}
	}
	for _, s := range w.reading {
		if w.isOpen(s.message) && over(s.seq) && !slices.ContainsFunc(p.Copies, func(x native.SessionMailCopy) bool { return x.Seq == s.seq }) {
			w.passes(s.message, s.seq)
		}
	}
	for _, copied := range p.Copies {
		if m := w.byID(copied.MessageID); m != nil {
			if r := w.refusals[m.name]; r != nil && slices.Contains(r.confirmed, copied.Seq) && !slices.Contains(r.again, copied.Seq) {
				r.again = append(r.again, copied.Seq)
			}
		}
	}
	for _, copied := range p.Copies {
		if m := w.byID(copied.MessageID); m != nil {
			w.shows(m, copied.Seq)
		}
	}
	more, further := w.more, named && !asked && !again || own.Seq > w.number
	if further {
		w.number, w.through = own.Seq, own
	}
	if w.anotherBox != "" && w.anotherBox != p.MailboxID && !c.at.Before(w.anotherAt) {
		// A word named a mailbox that was left before, and the page names this one or a third: the numbers from before the word may count (rule 2).
		w.mayReach = max(w.mayReach, w.heard)
		w.heard, w.heardSince, w.mayRead = w.heardAfter, w.heardAfter, w.mayRead || w.mayReach > w.number
	}
	w.hearsOf(own.Seq)
	w.boxSure, w.boxInDoubt = true, false
	if len(p.Gaps) > 0 || !c.at.Before(w.gapsAt) {
		w.mayRead = w.mayRead || w.gapsAsked && c.at.Before(w.gapsAt)
		w.gapsAsked = false
	}
	if !c.at.Before(w.anotherAt) || w.anotherBox != "" && w.anotherBox == p.MailboxID || w.anotherBy != nil && w.anotherIn == p.MailboxID && holdsCopy(p, w.anotherBy.id) {
		w.anotherBox = ""
		w.mayRead = w.mayRead || w.owesAnother && c.at.Equal(w.anotherAt)
		w.owesAnother = false
	}
	if !c.at.Before(w.awaits) {
		w.awaits = time.Time{}
	}
	if w.mayCount > w.number && c.at.Before(w.mayCountAt) && !(w.mayCountBy != nil && w.hasGot(w.mayCountBy)) {
		w.asks(&w.owesAnother)
	}
	w.mayRead = w.mayRead || w.gapSeq > w.number && c.at.Before(w.gapAt) || c.at.Before(w.namelessAt) || w.mayCount > w.number && c.at.Before(w.mayCountHeard)
	w.gapSeq = 0
	w.settles(c, own)
	for name, seq := range w.cameBack {
		shown := slices.ContainsFunc(p.Copies, func(x native.SessionMailCopy) bool { return x.MessageID == w.message(name).id })
		if shown || over(seq) {
			w.goneOver[name] = !shown
		}
	}
	if asked || again {
		for _, copied := range p.Copies {
			if copied.Seq <= before {
				w.misses(w.byID(copied.MessageID), w.box, copied.Seq, false)
			}
		}
	}
	w.passesWhatIsGone(c, p, own)
	if again && !further {
		w.more = more
		return
	}
	w.more, w.waitsAlone = p.More || p.RetryAfterMs > 0, !p.More
	w.pageFrom, w.pageUntil = time.Time{}, time.Time{}
	delete(w.waitOf, w.box)
	if p.RetryAfterMs > 0 {
		wait := min(max(time.Duration(p.RetryAfterMs)*time.Millisecond, time.Second), longestWait)
		w.pageFrom, w.pageUntil = time.Now().Add(wait), time.Now().Add(aQuarterMore(wait))
		w.waitOf[w.box] = [2]time.Time{w.pageFrom, w.pageUntil}
	}
	w.pagedAt, w.afterStart = time.Now(), false
	if !w.more && !c.at.Before(w.boxAt) {
		maps.DeleteFunc(w.mayOffSince, func(name string, _ time.Time) bool {
			return !slices.ContainsFunc(w.items, func(i *held) bool { return i.name == name })
		})
	}
	w.pageEndsMark(c, p, own, asked, before)
	if p.HostHandled != nil {
		w.namedByPage = p.HostHandled
	}
	if first && p.HostHandled != nil && isFirst {
		w.mayHearHandled = p.HostHandled.MessageID
	}
}

// passes notes that a page has gone over the number of a message without showing it there. Its refusal is over with that, also one that the
// host asks for only then (rule 8), and nothing stands still for it: a library that still sends it may count on.
func (w *world) passes(m *message, seq uint64) {
	w.passedAt[seq] = m.name
	if r := w.refusals[m.name]; r != nil && r.seq == seq {
		if p := w.paceOf(r.key()); !p.since.IsZero() {
			p.mayWaitSince, p.since = p.since, time.Time{}
		}
	}
}

// mayLose is for a page that the library may have dropped for a sign-in, or for the reading that begins anew with it: a gap that no other page
// has named goes with it or not (rule 3), and such a page need not count for the end of the mark.
func (w *world) mayLose(gaps []string) {
	if len(gaps) == 0 {
		return
	}
	w.items = slices.DeleteFunc(slices.Clone(w.items), func(x *held) bool {
		if !slices.Contains(gaps, x.name) {
			return false
		}
		w.offered[x.name], x.droppedAt = x, time.Time{}
		delete(w.gaps, x.name)
		return true
	})
	w.readiesMark()
	w.pastGaps = false
}

// findsDropped ends the doubt about what the library may have dropped, once a page of a later read has come: a gap that it names has to be there
// then, and one that it has gone past without naming may come or not (rules 3 and 9). A copy that it has gone over has to be there too, but for one
// that was put off and that an earlier stay of the mailbox had brought: that one comes again only if this page has it (rule 13).
func (w *world) findsDropped(c call, p *native.SessionMailPage, own native.SessionPlace) {
	w.items = slices.DeleteFunc(slices.Clone(w.items), func(i *held) bool {
		if i.gap != nil && i.mayBeDropped() && !c.at.Before(i.droppedAt) && !slices.ContainsFunc(p.Gaps, func(g native.SessionMailPageGap) bool { return g.GapID == i.gap.GapID }) {
			if !c.isPastTheGaps(p) {
				return false
			}
			w.offered[i.name], i.droppedAt = i, time.Time{}
			delete(w.gaps, i.name)
			delete(w.offSince, i.name)
			delete(w.mayOffSince, i.name)
			return true
		}
		isShown := i.gap != nil || holdsCopy(p, i.message.id)
		if !i.mayBeDropped() || c.at.Before(i.droppedAt) || !isShown && !(c.mail.After[sessionID] < i.seq && i.seq <= own.Seq) {
			return false
		}
		i.droppedAt = time.Time{}
		if _, off := w.putOffAt[i.name]; isShown || !off {
			return false
		}
		delete(w.offSince, i.name)
		delete(w.mayOffSince, i.name)
		return true
	})
}

// isPastTheGaps says that the page of this read has come behind the gaps of the session's own record (rule 9).
func (c call) isPastTheGaps(p *native.SessionMailPage) bool {
	after, asked := c.mail.After[sessionID]
	own, named := p.Through[sessionID]
	return named && (len(p.Copies) > 0 || !p.More && p.RetryAfterMs == 0 || asked && own.Seq > after)
}

func (w *world) asks(why *bool) {
	*why = true
	if why == &w.gapsAsked {
		w.gapsAt = time.Now()
	} else {
		w.anotherAt, w.anotherBy = time.Now(), nil
	}
}

func (w *world) byID(id string) *message {
	if i := slices.IndexFunc(w.messages, func(m *message) bool { return m.id == id }); i >= 0 {
		return w.messages[i]
	}
	return nil
}

func (w *world) isOpen(m *message) bool {
	return slices.ContainsFunc(w.items, func(i *held) bool { return i.open && i.message == m })
}

func (w *world) refusing(m *message) bool {
	r := w.refusals[m.name]
	return r != nil && !r.over
}

// brings takes in a copy that counts. A message in a mode that the host does not take is the library's to refuse only where it came live:
// the record of the host may have finished one that a page brings (version 48).
func (w *world) brings(m *message, place native.SessionPlace, live bool) {
	if r := w.refusals[m.name]; r != nil && !live && w.moves > 0 {
		w.paceOf(r.key()).mayGoAnew = true
	}
	if at := (inBox{w.box, m.name}); live {
		for name, r := range inOrder(w.refusals) {
			if name != m.name && !r.over && slices.Contains(r.seqs, place.Seq) && !slices.Contains(r.confirmed, place.Seq) && w.passedAt[place.Seq] != name {
				w.unread[inNumber{inBox{w.box, name}, place.Seq}] = unread{message: r.message, at: time.Now(), isKnown: true, isTaken: true}
			}
		}
		w.broughtIn[at] = append(w.broughtIn[at], place.Seq)
		w.readsAtAWord()
	}
	w.showsAt[place.Seq] = m.name
	delete(w.passedAt, place.Seq)
	if delete(w.liveAs, place.Seq); live {
		w.liveAs[place.Seq] = place
	}
	for at, x := range w.unread {
		if live && at.box == w.box && at.seq == place.Seq && at.name != m.name {
			x.isTaken, w.takenAt = true, time.Now()
			w.unread[at] = x
		}
	}
	w.reading = slices.DeleteFunc(slices.Clone(w.reading), func(s seen) bool { return s.seq == place.Seq })
	w.reading = append(w.reading, seen{seq: place.Seq, place: place, message: m, isLive: live})
	slices.SortFunc(w.reading, func(a, b seen) int { return cmp.Compare(a.seq, b.seq) })
	if w.forgets[m.name] && w.finished[m.name] != "" {
		w.mayGive[m.name], w.floorAt[m.name] = place, w.floor
	}
	if r := w.refusals[m.name]; r != nil {
		w.numbers(r, place.Seq)
		return
	}
	if w.finished[m.name] != "" || slices.ContainsFunc(w.items, func(i *held) bool { return i.message == m }) {
		return
	}
	if m.silentlyRefused() && (live || !m.isInAnotherMode()) {
		w.owesRefusal(m, place.Seq)
		return
	}
	w.items = append(w.items, &held{name: m.name, message: m, seq: place.Seq, conn: w.conn})
}

func (m *message) isInAnotherMode() bool { return m.kind == kindModeOther || m.kind == kindModeNumber }

func (m *message) silentlyRefused() bool {
	return slices.Contains([]string{kindForeign, kindElsewhere, kindMisshapen, kindLaterOrder, kindModeOther, kindModeNumber}, m.kind)
}

func (w *world) owesRefusal(m *message, seq uint64) {
	r := &refusalOwed{message: m, since: time.Now(), before: time.Now()}
	w.refusals[m.name] = r
	for _, s := range w.reading {
		if s.message == m {
			w.numbers(r, s.seq)
		}
	}
	if seq > 0 {
		w.numbers(r, seq)
	}
}

func (w *world) numbers(r *refusalOwed, seq uint64) {
	w.numberedTo[seq] = r.message.name
	if slices.Contains(r.seqs, seq) {
		return
	}
	p := w.pace[r.key()]
	delete(w.pace, r.key())
	r.seqs, r.seq = append(r.seqs, seq), max(r.seq, seq)
	if r.waits != nil && (r.waitsIn == "" || r.waitsIn == w.box) {
		p, r.waits = r.waits, nil
	}
	if p != nil {
		w.pace[r.key()] = p
	}
}

func (w *world) refusedAt(s seen) bool {
	r := w.refusals[s.message.name]
	return r != nil && slices.Contains(r.confirmed, s.seq)
}

func (w *world) keyOf(c call) string {
	if r := w.refusalAt(c); r != nil {
		return r.key()
	}
	return c.key()
}

func (w *world) refusalAt(c call) *refusalOwed {
	if c.refuse != nil && c.refuse.MailboxID == w.box {
		var found *refusalOwed
		for name, r := range inOrder(w.refusals) {
			why, _ := w.refusalOf(r.message)
			if slices.Contains(r.seqs, c.refuse.Seq) && (found == nil || w.numberedTo[c.refuse.Seq] == name || why == c.refuse.Reason) {
				if found = r; why == c.refuse.Reason && w.numberedTo[c.refuse.Seq] == name {
					break
				}
			}
		}
		return found
	}
	return nil
}

// isOver says that a page has gone over this number without showing the refused message there: the refusal holds the place no longer (rule 8).
func (w *world) isOver(m *message, seq uint64) bool {
	return w.refusing(m) && w.passedAt[seq] == m.name
}

// sendsOverOne says that a refusal goes out all the same which a page has ended at or below this place: the place may wait for its answer.
func (w *world) sendsOverOne(place uint64) bool {
	return slices.ContainsFunc(slices.Collect(maps.Values(w.refusals)), func(r *refusalOwed) bool {
		p := w.paceOf(r.key())
		until := latest(latest(p.mayWaitUntil(), r.heldUntil), w.afterOther(native.SessionCallVerbRefuse))
		return r.seq <= place && w.isOver(r.message, r.seq) && (p.open != nil || p.unfit || p.tries > 0 || time.Now().Before(until))
	})
}

// lostItsNumber says that another message has the number now: the mailbox went back in between, so nothing is left to refuse.
func (w *world) lostItsNumber(r *refusalOwed, seq uint64) bool {
	name := r.message.name
	return w.numberedTo[seq] != name || w.showsAt[seq] != "" && w.showsAt[seq] != name || w.passedAt[seq] == name
}

func (w *world) place() (native.SessionPlace, bool) {
	last, from, settled := w.floor, w.floor.Seq, true
	_, holds := w.holdsThePlace(true)
	if holds > 0 && last.Seq >= holds {
		return native.SessionPlace{}, false
	}
	for _, s := range w.reading {
		if w.finished[s.message.name] == "" && !w.refusedAt(s) && !w.isOver(s.message, s.seq) || holds > 0 && s.seq >= holds || !w.reset && s.seq > w.number {
			w.placeSure = w.placeSure || last.Seq > from || w.knowsPlace && last.Seq == w.confirmed
			return last, last.Seq > 0
		}
		settled = settled && (w.refusals[s.message.name] == nil || w.refusedAt(s))
		if s.seq > last.Seq {
			last = s.place
		}
		if settled {
			w.floor = last
		}
	}
	if holds > 0 && w.through.Seq >= holds {
		w.placeSure = w.placeSure || last.Seq > from || w.knowsPlace && last.Seq == w.confirmed
		return last, last.Seq > 0
	}
	if w.through.Seq > last.Seq {
		last = w.through
	}
	if settled {
		w.floor = last
	}
	w.placeSure = true
	return last, last.Seq > 0
}

// hostHas says whether the host has the message, handled or not. One that it never got counts under no number.
func (w *world) hostHas(m *message) bool {
	return w.givenBox[m.name] != "" && (w.isOpen(m) || w.finished[m.name] != "")
}

// shows notes the highest number under which the present mailbox has shown a message: at_host names that one, whether that
// copy was given or not (HB13). A message that the library may have forgotten counts or not.
func (w *world) shows(m *message, seq uint64) {
	w.shownAs[m.name] = max(w.shownAs[m.name], seq)
	switch {
	case !w.hostHas(m):
	case w.forgets[m.name], w.refusals[m.name] != nil:
		w.mayBeHighest = max(w.mayBeHighest, seq)
	default:
		w.highest = max(w.highest, seq)
	}
}

func (w *world) judgeLive(c *stored, box string) {
	defer w.check()
	m := c.message
	if w.rights != w.connRights || slices.Contains([]string{native.HeaderNatsStream, native.HeaderMailboxID, native.HeaderNatsSequence}, m.bad) {
		return
	}
	if m.kind == kindOtherOwner || m.bad == native.HeaderNatsSubject {
		w.mayMiss(c, box)
		return
	}
	missed := m
	if c.gap {
		missed = nil
		w.missesGap(m, box, c.seq)
	}
	if m.bad == native.HeaderMessageID {
		w.namelessAt = time.Now()
	}
	w.shownIn[inBox{box, m.name}] = append(w.shownIn[inBox{box, m.name}], c.seq)
	w.hearsOfNumber(inNumber{inBox{box, m.name}, c.seq})
	if !w.boxNamed {
		if w.firstMailbox(box); c.seq >= w.mayCount {
			w.boxSure = false
			w.mayCounts(c)
		}
		w.heardIn[box], w.mayReach = max(w.heardIn[box], c.seq), max(w.mayReach, c.seq)
		w.misses(missed, box, c.seq, true)
		return
	}
	if box != w.box {
		if w.box == "" || !w.data.Form.WaitsForThePage && !w.left[box] {
			w.hearsMailbox(box, time.Now())
		} else {
			w.asks(&w.owesAnother)
			w.anotherBy, w.anotherIn, w.boxInDoubt = m, box, w.boxInDoubt || w.glimpsed[box]
			w.misses(missed, box, c.seq, true)
			return
		}
		w.boxSure, w.mayCount, w.mayCountBy = false, 0, nil
		w.mayCounts(c)
		w.misses(missed, box, c.seq, true)
		return
	}
	if !w.boxSure {
		w.mayCounts(c)
		w.mayReach = max(w.mayReach, c.seq)
		w.misses(missed, box, c.seq, true)
		return
	}
	switch {
	case c.gap:
	case w.leftLogs[c.logID]:
		w.hearsLeftLog(c.logID)
	default:
		w.hearsLog(c.logID, w.firstPage)
		w.otherLogLive = w.otherLogLive || w.otherLog != "" && w.otherLog == c.logID
	}
	fits := w.firstPage && !w.reset && (!w.more || w.endsShort) && !c.gap && m.bad == "" && c.before == w.number && w.firstWaiting() == nil && w.openCalls() < mostOpen &&
		w.first != nil && w.first.LogID == c.logID && c.listSeq >= w.first.ListSeq && !w.owesRights
	if c.before > w.number {
		w.behindHoles++
	}
	w.hearsOf(c.seq)
	w.heardAs[m.name] = max(w.heardAs[m.name], c.seq)
	// After a no_list a copy may also come by the page of the recovery's read, which is owed until that page has come (rules 3 and 9), and
	// so may one behind a number that a dropped copy holds: a library may have begun its reading anew for that number.
	if fits && (w.noList || w.mailNoList || w.afterRecovery || w.anewForLog || w.stopping || w.ending || w.otherLogSure || w.isAtAWord()) {
		w.mayTake[m.name] = native.SessionPlace{Seq: c.seq, LogID: c.logID, LogSeq: c.logSeq}
		w.misses(missed, box, c.seq, false)
		return
	}
	if !fits {
		if w.first == nil && w.mayBeFirst != nil && w.mayBeFirst.LogID == c.logID && c.listSeq >= w.mayBeFirst.ListSeq && w.firstPage && !w.reset && !w.more && !c.gap && m.bad == "" && c.before == w.number && w.firstWaiting() == nil && w.openCalls() < mostOpen {
			w.mayTake[m.name] = native.SessionPlace{Seq: c.seq, LogID: c.logID, LogSeq: c.logSeq}
		}
		w.misses(missed, box, c.seq, false)
		return
	}
	w.place()
	w.number, w.through = c.seq, native.SessionPlace{Seq: c.seq, LogID: c.logID, LogSeq: c.logSeq}
	w.shows(m, c.seq)
	w.goneOver[m.name] = false
	w.mayRead = w.mayRead || w.contested(&held{message: m, seq: c.seq})
	if w.isOpen(m) {
		w.cameBack[m.name] = max(w.cameBack[m.name], c.seq)
	}
	w.brings(m, w.through, true)
}

func (w *world) judgeRead(c call) {
	if w.goesByAnOlderBeat(c.mail.MailboxID) {
		w.goesOver()
	}
	w.goesForAPage()
	if w.first == nil && w.mayBeFirst != nil && !w.owesRights && !w.listWent {
		w.first, w.mayBeFirst = w.mayBeFirst, nil
	}
	w.readsAtAWord()
	for at, x := range w.unread {
		w.readsForOthers = w.readsForOthers || x.isOthers && at.box == w.box
	}
	after, asked := c.mail.After[sessionID]
	w.letsOpenListEnd()
	if p := w.paceOf(c.verb); p.tries == 0 && p.open == nil && !p.named || w.triesOfRead == nil || asked == w.fromStart {
		w.triesOfRead, w.readTaken = map[string]bool{}, false
		w.readsGone++
	}
	w.readNumber[c.requestID] = w.readsGone
	w.triesOfRead[c.requestID], w.fromStart = true, !asked
	w.startsAnew, w.newerTry, w.newerUntil = !asked, "", time.Time{}
	switch {
	case (!w.ending || w.firstPage && !(asked && w.more && w.readBesideTheSignIn) || w.signInHoldsThePage()) && (w.owesStart || w.owesRights || w.noList || w.otherLogSure && (w.otherLogLive || w.paceOf(native.SessionCallVerbList).open == nil)):
		w.fail("sign-in", "%s goes out, and the sign-in is not stored", c)
	case w.stopping && w.firstPage && !w.needsThePage() && !w.isRefusalAhead():
		w.fail("stop", "%s goes out after the host's word to stop", c)
	case w.firstPage && w.firstWaiting() != nil && !w.stopping && !w.ending && !w.afterRecovery && !w.owesAnother && !w.afterStart && w.owesAWord() == nil && !(!asked && (w.reset || w.mayReadAnew) || (!asked || w.more) && w.firstWaiting().mayBeDropped()) && !w.isAhead(w.firstWaiting()) && !w.contested(w.firstWaiting()):
		x := w.firstWaiting()
		w.judgePageWait(c)
		w.locked(clockGrain, func() {
			if w.firstWaiting() == x {
				w.fail("read", "%s goes out while the host has not got %s of the page before", c, x.name)
			}
		})
	case w.firstPage && w.openCalls() >= mostOpen && !w.reset && !w.afterRecovery && !w.owesAnother && !w.afterStart:
		w.fail("read", "%s goes out while the host has %d open", c, w.openCalls())
	case w.firstPage && !w.reset && !w.more && w.heard <= w.number && !w.gapsAsked && !w.owesAnother && w.asksLeft == "" && w.owesAWord() == nil && !w.mayRead && w.paceOf(c.verb).tries == 0 && !w.paceOf(c.verb).named && !w.paceOf(c.verb).unfit:
		w.fail("read", "%s goes out without a reason", c)
	default:
		w.judgePageWait(c)
	}
	switch {
	case asked && w.reset:
		w.fail("after", "%s names a number, and the reading begins anew", c)
	case asked && after > w.number && w.mayHaveTaken(after):
	case asked && after > w.number:
		w.fail("after", "%s is above %d, the last number that the library has", c, w.number)
	}
	if beat := w.paceOf(callHeartbeat); w.beatConn != w.known.conn && !(beat.named && !beat.ofMail && time.Now().Before(beat.until)) && !time.Now().Before(beat.mayHold) {
		w.fail("heartbeat", "%s goes out before the presence of its connection", c)
	}
	w.mayRead, w.mayReadAnew = false, false
	if w.ending && w.owesStart {
		w.readBesideTheSignIn, w.droppedOne = true, false
	}
	if at := w.waitOf[w.box]; !time.Now().Before(at[0]) {
		delete(w.waitOf, w.box)
	}
	mayName := uint64(0)
	for _, seq := range w.cameBack {
		mayName = max(mayName, seq)
	}
	switch reach := c.mail.Reach; {
	case reach > 0 && w.mayBox != "" && c.mail.MailboxID == w.mayBox && !w.boxSure:
	case reach > 0 && c.mail.MailboxID != w.box:
		w.fail("reach", "%s counts under the mailbox %q, and it is %q", c, c.mail.MailboxID, w.box)
	case reach > max(w.heard, w.mayReach, mayName):
		w.fail("reach", "%s is above %d, the highest number that the library has heard of", c, w.heard)
	case c.mail.MailboxID == "" && (w.anotherBox != "" || w.owesAnother && w.anotherBy != nil || time.Now().Before(w.afterOther(c.verb))):
	case reach < w.owesReach() && w.owesReach() > w.number && w.box != "" && !w.stopping && !w.ending && !w.hadReached(reach):
		w.fail("reach", "%s is below %d, the highest number that the library has heard of", c, w.owesReach())
	}
}

// needsThePage says that the present mailbox has shown no page since it is the present one, and that a receipt or a refusal waits for it: that
// page may be read after the word to stop (EN4).
func (w *world) needsThePage() bool {
	return w.box != w.pagedBox && (w.newestOwed() || slices.Contains(slices.Collect(maps.Values(w.gaps)), gapSaved) ||
		slices.ContainsFunc(slices.Collect(maps.Values(w.refusals)), func(r *refusalOwed) bool { return !r.over }))
}

// hadReached says that reach names enough for a message below the library's own number: that message at least, and none above it that the
// host has not got. What the library had reached before its reading began anew need not be named again (rule 4).
func (w *world) hadReached(reach uint64) bool {
	if !w.reset || w.owesReach() > max(w.reached, w.begunAt) {
		return false
	}
	for at, numbers := range w.shownIn {
		if at.box == w.box && !w.hasGot(w.message(at.name)) && slices.Max(numbers) > reach {
			return false
		}
	}
	for at, x := range w.unread {
		if at.box == w.box && x.owed && at.seq <= reach {
			return true
		}
	}
	return false
}

// waitsForNewer lets the next read wait for a newer try of the read that has its page, until that try is answered or its pause is over.
func (w *world) waitsForNewer(p pacing) {
	pause := ownPauses[min(max(p.tries, p.goes-1), len(ownPauses)-1)]
	w.newerTry, w.newerUntil = p.open.requestID, p.open.at.Add(givenUpAfter+aQuarterMore(pause))
}

// awaitsThePlace says that a read from the start has had no page: until then a library may know no more of the place than the answered one
// (rule 5). Between two tries of that read, until is when the next one has to go.
func (w *world) awaitsThePlace() (isOut bool, until time.Time) {
	if !w.startsAnew || w.stopping || w.ending {
		return false, time.Time{}
	}
	p := w.paceOf(native.SessionCallVerbMail)
	return p.open != nil || p.unfit || w.mailNoList || w.noList || w.owesStart, latest(p.mayWaitUntil(), w.pageUntil)
}

// refusesOnceMore says that a refused message has a further number between both places. One answered refusal is enough for
// all of them, and a library that refuses each of them is right too: its place waits for that answer (rule 5).
func (w *world) refusesOnceMore(place, should uint64) bool {
	for _, r := range w.refusals {
		if slices.ContainsFunc(r.seqs, func(seq uint64) bool {
			return place < seq && seq <= should && (!slices.Contains(r.confirmed, seq) || slices.Contains(r.again, seq) || slices.Contains(r.lost, seq))
		}) {
			return true
		}
	}
	return false
}

// mayHaveTaken says whether a live copy moved the library's number that only a list of before the last rights let count, and takes
// that number then: such a list may stay in force where the same rights come back before a connection stands (rule 6).
func (w *world) mayHaveTaken(seq uint64) bool {
	for name, at := range w.mayTake {
		if at.Seq == seq && seq > w.number {
			m := w.message(name)
			w.number, w.through = at.Seq, at
			w.shows(m, at.Seq)
			w.forgetsTheWord(m)
			delete(w.mayTake, name)
			w.brings(m, at, true)
			return true
		}
	}
	return false
}

// forgetsTheWord is for a dropped live copy that the library has taken after all.
func (w *world) forgetsTheWord(m *message) {
	maps.DeleteFunc(w.unread, func(at inNumber, x unread) bool { return at.box == w.box && x.message == m })
}

// wasShownAndFinished says whether a number of the present mailbox belongs to a message that the library has shown there before and
// the host has finished since, with none unfinished below it.
func (w *world) wasShownAndFinished(seq uint64) bool {
	shown := false
	for at, numbers := range w.shownIn {
		if at.box != w.box {
			continue
		}
		for _, n := range numbers {
			if n <= seq && w.finished[at.name] == "" {
				return false
			}
			shown = shown || n == seq
		}
	}
	return shown
}

// finishedTo is the number of the last copy before the first one that is not finished: a receipt may name it also where the service has
// answered a higher place.
func (w *world) finishedTo() (last uint64) {
	for _, s := range w.reading {
		if w.finished[s.message.name] == "" && !w.refusedAt(s) {
			break
		}
		last = s.seq
	}
	return last
}

// pageEndsAt says that a page of this connection has ended at this number, and that nothing up to it is unfinished: the place may be there
// although an open message has the next number (rule 4).
func (w *world) pageEndsAt(seq uint64) bool {
	_, holds := w.holdsThePlace(true)
	return w.placeHere && seq == w.through.Seq && (holds == 0 || seq < holds) && !slices.ContainsFunc(w.reading, func(s seen) bool {
		return s.seq <= seq && w.finished[s.message.name] == "" && !w.refusedAt(s)
	})
}

func (w *world) judgeReceipt(c call) {
	for _, g := range c.receipt.Gaps {
		w.confirms[gapName(g.GapID)], w.everConfirmed[gapName(g.GapID)] = true, true
		delete(w.namedAgain, gapName(g.GapID))
	}
	w.backsAt[c.requestID], w.movesAt[c.requestID] = len(w.backsTo), w.moves
	r := c.receipt
	if !w.firstPage {
		w.fail("first page", "%s goes out before the first page of the connection", c)
	}
	for _, g := range r.Gaps {
		name := gapName(g.GapID)
		if w.gaps[name] != gapSaved && !w.mayNameAgain[name] {
			w.fail("gap", "%s confirms %s, which the host has not saved", c, name)
		}
	}
	if place, ok := r.Places[sessionID]; ok {
		w.sentEver[r.MailboxID] = max(w.sentEver[r.MailboxID], place.Seq)
		should, known := w.place()
		_, may := w.holdsThePlace(true)
		_, must := w.holdsThePlace(false)
		switch {
		case r.MailboxID != w.box:
		case !known && may == must && place.Seq > max(w.oldFloor, w.confirmed) && !w.wasShownAndFinished(place.Seq) && !w.pageEndsAt(place.Seq):
			w.fail("place", "%s names a place, and the library knows none", c)
		case place.Seq < should.Seq && !(w.knowsPlace && should.Seq <= w.confirmed && place.Seq == w.finishedTo()) && !w.mayHoldAt(place.Seq) && !w.refusesOnceMore(place.Seq, should.Seq) && !w.stoodJustNow(func(s stood) bool { return s.place == place.Seq }):
			w.fail("place", "%s names an older place than %d", c, should.Seq)
		case w.knowsPlace && w.confirmed > place.Seq && len(r.Gaps) == 0 && !w.newestUnsaid():
			w.fail("place", "%s says nothing new, and the service has answered the place %d", c, w.confirmed)
		}
	} else if place, known := w.place(); known && !(len(r.Gaps) > 0 && w.startsAnew) && w.placeSure && w.box == r.MailboxID && place.Seq > 0 && place.Seq >= w.beganBefore && !w.pagedAt.Equal(time.Now()) {
		w.fail("place", "%s names no place, and the library knows it", c)
	}
	if place, ok := r.Places[sessionID]; ok && r.MailboxID == w.box {
		for _, x := range inOrder(w.refusals) {
			for _, seq := range x.seqs {
				if !x.over && !w.lostItsNumber(x, seq) && seq <= place.Seq && !slices.Contains(x.confirmed, seq) && !slices.Contains(x.covered, seq) {
					w.fail("place", "%s passes %s, whose refusal has no answer", c, x.message.name)
				}
			}
		}
	}
	if place, ok := r.Places[sessionID]; ok && r.MailboxID == w.box {
		if m, seq := w.holdsThePlace(false); m != nil && seq <= place.Seq && w.isOpen(m) {
			w.fail("place", "%s passes %s, which the host has under the number %d", c, m.name, seq)
		} else if m != nil && seq <= place.Seq {
			w.fail("place", "%s passes %s, of which the library has heard as %d, and the host has not got it", c, m.name, seq)
		}
		for _, s := range w.reading {
			if s.seq <= place.Seq && place.Seq > w.confirmed && w.isOpen(s.message) {
				w.fail("place", "%s passes %s, which the host still has", c, s.message.name)
			}
		}
	}
	if r.MailboxID == w.box {
		w.sentHighest = max(w.sentHighest, r.Places[sessionID].Seq)
	}
	h := r.Handled
	if h == nil {
		if w.newestOwed() && !w.stoodJustNow(func(s stood) bool { return s.newest == nil || w.sentNewest != nil && *s.newest == *w.sentNewest }) {
			w.fail("handled", "%s names nothing as handled, and no receipt has named %s", c, w.nameOf(w.newest.MessageID))
		}
		return
	}
	m := w.byID(h.MessageID)
	switch {
	case m == nil || !w.host.handled[m.id] || w.finished[m.name] != string(Handled):
		w.fail("handled", "%s names %s, which the host has not handled", c, w.nameOf(h.MessageID))
	case w.newest != nil && *h != *w.newest && !w.stoodJustNow(func(s stood) bool { return s.newest != nil && *s.newest == *h }):
		w.fail("handled", "%s names %s with %d, and the newest one is %s with %d", c, m.name, h.LogSeq, w.nameOf(w.newest.MessageID), w.newest.LogSeq)
	}
}

type stood struct {
	place  uint64
	newest *native.SessionHandled
}

func (w *world) stoodJustNow(is func(stood) bool) bool {
	return time.Since(w.answeredAt) < time.Microsecond && slices.ContainsFunc(w.justBefore, is)
}

// newestOwed says that a receipt is owed for the newest handled message: none has named it, and no page has named one as new in its log.
func (w *world) newestOwed() bool {
	at := w.namedByPage
	return w.newestUnsaid() && (at == nil || at.LogID != w.newest.LogID || at.LogSeq < w.newest.LogSeq)
}

// namesANewerOne says that a receipt brings a newer handled message than any named one: it may go while a repeated place has to wait.
func (w *world) namesANewerOne(c call) bool {
	return c.receipt != nil && w.paceOf(c.verb).repairs && c.receipt.Handled != nil && w.newestOwed() && *c.receipt.Handled == *w.newest
}

func (w *world) newestUnsaid() bool {
	isNamed := func(at *native.SessionHandled) bool { return at != nil && *at == *w.newest }
	return w.newest != nil && !isNamed(w.sentNewest) && !isNamed(w.namedByPage)
}

// wasShown says whether a page or a live copy in line has brought the copy under this number: then a gap over it says nothing
// of it. A live copy that was dropped has not: the page that names the gap has gone over its number.
func (w *world) wasShown(m *message, mailbox string, seq uint64) bool {
	return slices.Contains(w.broughtIn[inBox{mailbox, m.name}], seq)
}

// isUnheard says that no word of this copy's number had reached the library when the call went out, and that its reading had shown another
// message under it: it could not know better.
func (w *world) isUnheard(copied *stored, c call) bool {
	if at, ok := w.heardOf[inNumber{inBox{c.receipt.MailboxID, copied.message.name}, copied.seq}]; ok && !at.After(c.at) {
		return false
	}
	for at, numbers := range w.broughtIn {
		if at.box == c.receipt.MailboxID && at.name != copied.message.name && slices.Contains(numbers, copied.seq) {
			return true
		}
	}
	return false
}

func (w *world) judgeReceiptArrives(c call) {
	place, ok := c.receipt.Places[sessionID]
	s := w.stores
	if !ok || c.receipt.MailboxID != s.box.id || s.list == nil || s.list.rights != c.rights || place.Seq > s.box.last {
		return
	}
	for i := range s.box.copies {
		copied := &s.box.copies[i]
		m := copied.message
		if copied.seq > place.Seq || copied.seq <= s.record.place.Seq {
			continue
		}
		copied.unheard = w.isUnheard(copied, c)
		if copied.gap || copied.passed || copied.unheard || !s.stands(copied) || !s.sees(c.rights, m.project) {
			continue
		}
		lost := (w.host.savedGapOf(s.box.id, copied.seq) || copied.seq <= w.lostUpTo[s.box.id]) && !w.wasShown(m, s.box.id, copied.seq)
		if !w.host.handled[m.id] && !m.elsewhere && !slices.Contains(s.record.refused, copied.seq) && !s.refusedOnce[m.id] && !lost {
			w.fail("place", "%s passes %s, which is neither handled nor refused", c, m.name)
		}
	}
	last := s.copyOf(place.Seq)
	if at := s.place(place.Seq); place.Seq > s.record.place.Seq && place != at && !(last != nil && last.unheard) && w.liveAs[place.Seq] != place {
		w.fail("place", "%s has %d of the log %s beside it, and that copy has %d of %s", c, place.LogSeq, place.LogID, at.LogSeq, at.LogID)
	}
}

func (w *world) hearsPlace(c call, p *native.SessionPlaces) bool {
	w.receiptAt = time.Now()
	for _, g := range c.receipt.Gaps {
		name := gapName(g.GapID)
		delete(w.confirms, name)
		w.overAt[name], w.keptUntil[name] = time.Now(), w.readsGone
		owes := w.reset || w.more || w.afterRecovery || w.gapsAsked || w.owesAnother || w.asksLeft != "" || w.heard > w.number || w.owesAWord() != nil
		w.mayKeep[name] = w.mayRead && !owes
		if mail := w.paceOf(native.SessionCallVerbMail); (mail.open == nil && mail.tries == 0 && !mail.named || w.reset && !w.fromStart) && (owes || w.mayRead) {
			w.keptUntil[name]++
		}
		if !w.namedAgain[name] {
			delete(w.gaps, name)
		}
		if delete(w.mayNameAgain, name); w.movesAt[c.requestID] != w.moves {
			w.mayNameAgain[name] = true
		}
		delete(w.namedAgain, name)
	}
	if c.receipt.Handled != nil {
		w.sentNewest = c.receipt.Handled
	}
	w.hearsLog(p.LogID, false)
	if p.MailboxID != w.box || c.receipt.MailboxID != w.box {
		return true
	}
	sent, ok := c.receipt.Places[sessionID]
	moved := w.movesAt[c.requestID] != w.moves
	if ok && (moved || slices.ContainsFunc(w.backsTo[w.backsAt[c.requestID]:], func(to uint64) bool { return sent.Seq > to })) {
		w.receiptWaits = c.at.Add(aQuarterMore(ownPauses[len(ownPauses)-1]))
		if !moved {
			return true
		}
	}
	w.confirmed, w.answeredPlace, w.knowsPlace = p.Places[sessionID].Seq, p.Places[sessionID], true
	if w.lowerRow++; w.confirmed >= w.sentEver[w.box] {
		w.lowerRow = 0
	}
	return moved || !ok || w.confirmed >= sent.Seq
}

// repeatsUntil is when a place that was sent before has to go again at the latest. The pause grows with each answer that shows the place
// lower, also where the request did not name it (rule 5), and an answer that cannot be read does not begin it anew.
func (w *world) repeatsUntil() time.Time {
	return latest(w.receiptAt, w.receiptUnread).Add(aQuarterMore(ownPauses[min(max(w.lowerRow, 1), len(ownPauses))-1]))
}

func (w *world) refusalOf(m *message) (native.SessionRefuseReason, bool) {
	why := native.SessionRefuseReason{}
	switch m.kind {
	case kindNewer, kindNewerLast, kindNewerPast, kindNewerHuge:
		why.Kind, why.Format = native.RefuseKindNewerFormat, sendable(newerFormats[m.kind])
	case kindUnknown:
		why.Kind = native.RefuseKindNewerFormat
	case kindBroken, kindNewerPart, kindWrongField:
		why.Kind = native.RefuseKindUnreadable
	case kindForeign:
		why.Kind, why.Case = native.AgentInputRefused, native.AgentInputRefusalOtherSession
	case kindElsewhere:
		why.Kind, why.Case = native.AgentInputRefused, native.AgentInputRefusalProjectMismatch
	case kindMisshapen:
		why.Kind, why.Case = native.AgentInputRefused, native.AgentInputRefusalMalformed
	case kindLaterOrder:
		why.Kind, why.Case = native.AgentInputRefused, native.AgentInputRefusalUnsupportedVersionOrKind
	case kindModeOther, kindModeNumber, kindNever, kindNeverLate:
		why.Kind = native.RefuseKindHostRefused
	default:
		return why, false
	}
	return why, true
}

func (w *world) numberOf(m *message) uint64 {
	last := uint64(0)
	for _, s := range w.reading {
		if s.message == m {
			last = max(last, s.seq)
		}
	}
	return last
}

// takesEarlierNumber lets a refusal go under the highest number by which the present mailbox has ever shown the message, also
// one that only a dropped copy has shown (rules 1, 2 and 4).
func (w *world) takesEarlierNumber(c call) {
	if c.refuse == nil || c.refuse.MailboxID != w.box || w.refusalAt(c) != nil {
		return
	}
	for name, r := range w.refusals {
		if shown := w.shownIn[inBox{w.box, name}]; len(shown) > 0 && c.refuse.Seq == slices.Max(shown) && c.refuse.Seq > r.seq {
			w.numbers(r, c.refuse.Seq)
		}
	}
}

func (w *world) judgePageWait(c call) {
	if w.firstPage && time.Now().Before(w.pageFrom) {
		w.fail("waits", "%s goes out %s before the wait of the last page is over", c, w.pageFrom.Sub(time.Now()))
	}
}

func (w *world) judgeRefusal(c call) {
	r := c.refuse
	if !w.firstPage {
		w.fail("first page", "%s refuses before the first page of the connection", c)
	}
	owed := w.refusalAt(c)
	if owed == nil && r.MailboxID == w.box && w.mayHaveTaken(r.Seq) {
		owed = w.refusalAt(c)
	}
	as := refusedAs{r.MailboxID, r.Session, r.Seq, r.Reason}
	if owed == nil && r.MailboxID != w.box && w.others[c.mailbox()] != nil {
		if !w.refusedAs[as] {
			w.fail("refusal", "%s is for a mailbox that is gone, and no such refusal has gone out before", c)
		}
		return
	}
	w.refusedAs[as] = true
	if owed == nil {
		w.fail("refusal", "%s refuses a copy that nobody has to refuse, or not yet", c)
		return
	}
	if r.Session != sessionID {
		w.fail("refusal", "%s refuses a copy of the session %s, and it is one of %s", c, r.Session, sessionID)
	}
	owed.before, owed.since, owed.heldUntil = owed.since, time.Now(), time.Time{}
	m := owed.message
	if by := w.showsAt[r.Seq]; by != "" && by != m.name {
		w.fail("refusal", "%s refuses %s under a number that belongs to %s now", c, m.name, by)
	} else if reached := w.readTo(); r.MailboxID == w.box && r.Seq > reached && w.mayTake[m.name].Seq != r.Seq {
		w.fail("refusal", "%s refuses %s under a number that the reading has not reached, it is at %d", c, m.name, reached)
	}
	want, _ := w.refusalOf(m)
	if r.Reason != want {
		w.fail("refusal", "%s refuses %s as %+v, want %+v", c, m.name, r.Reason, want)
	}
	switch {
	case slices.Contains(owed.again, r.Seq):
		owed.again, owed.lost = slices.DeleteFunc(slices.Clone(owed.again), func(seq uint64) bool { return seq == r.Seq }), append(owed.lost, r.Seq)
		return
	case slices.Contains(owed.confirmed, r.Seq):
		w.fail("refusal", "%s goes out again for %s after its answer", c, m.name)
	}
	owed.covered = slices.DeleteFunc(slices.Clone(owed.covered), func(seq uint64) bool { return seq == r.Seq })
	owed.over = false
	delete(w.finished, m.name)
}

func (w *world) hearsRefused(c call) {
	if x := w.refusalAt(c); x != nil {
		x.lost = slices.DeleteFunc(slices.Clone(x.lost), func(seq uint64) bool { return seq == c.refuse.Seq })
		x.over, x.confirmed, x.covered = true, append(x.confirmed, c.refuse.Seq), slices.Clone(x.seqs)
		w.finished[x.message.name] = "refused"
		w.stores.refusedOnce[x.message.id] = true
	}
}

func (w *world) judgeGiven(c *hostCall, item Item) {
	defer w.check()
	if w.mayHearHandled != "" {
		w.fail("handled", "the host gets %s before it hears which message was handled last", c.name)
		w.mayHearHandled = ""
	}
	if w.stopping || w.ending {
		w.fail("stop", "the host gets %s after its word to stop", c.name)
	}
	if n := w.openCalls(); n >= mostOpen {
		w.fail("order", "the host gets %s, and has %d open", c.name, n)
	}
	if at, off := w.putOffAt[c.name]; off && time.Since(at) < offFor {
		w.fail("put off", "the host gets %s again %s after it said not now", c.name, time.Since(at))
	}
	i := slices.IndexFunc(w.items, func(i *held) bool { return i.name == c.name })
	if at, ok := w.mayTake[c.name]; i < 0 && ok && w.finished[c.name] != "" {
		w.mayHaveTaken(at.Seq)
	}
	if at, may := w.mayGive[c.name]; i < 0 && may {
		w.givesTheForgotten(c.message, at)
		i = slices.IndexFunc(w.items, func(x *held) bool { return x.message == c.message })
	}
	if at, ok := w.mayTake[c.name]; i < 0 && ok && at.Seq > w.number {
		w.number, w.through = at.Seq, at
		w.shows(c.message, at.Seq)
		w.forgetsTheWord(c.message)
		w.brings(c.message, at, true)
		i = slices.IndexFunc(w.items, func(x *held) bool { return x.message == c.message })
	}
	delete(w.mayTake, c.name)
	if i < 0 && item.Gap != nil && w.mayTell[c.name] && w.gaps[c.name] == gapSaved {
		w.gaps[c.name] = gapHeld
		w.items = slices.Insert(w.items, 0, &held{name: c.name, gap: &item.Gap.SessionMailPageGap, conn: w.conn, sleeps: w.mark || w.noList})
		i = 0
	}
	if x := w.offered[c.name]; i < 0 && x != nil && !x.mayBeDropped() {
		w.gaps[c.name], w.gapAs[c.name] = gapHeld, *x.gap
		w.items = slices.Insert(w.items, 0, x)
		i = 0
	}
	delete(w.offered, c.name)
	delete(w.mayTell, c.name)
	if i < 0 {
		w.givenWrongly(c)
		return
	}
	x := w.items[i]
	w.givenAs[c.name], w.givenBox[c.name] = item.Mail, w.box
	if x.open {
		w.fail("once", "the host gets %s again while it has it open", c.name)
		return
	}
	if _, off := w.putOffAt[c.name]; off && x.gap == nil {
		if later := w.laterOpen(x); later != nil {
			w.fail("put off", "the host gets %s again while it still has %s, which comes later", c.name, later.name)
		}
	}
	if first := w.firstWaiting(); first != x && !(x.gap != nil && (first.gap == nil || w.waitBefore(x))) && !w.isLower(x, first) {
		statement := "order"
		if _, off := w.putOffAt[first.name]; off {
			statement = "put off"
		}
		if first.gap != nil {
			statement = "gap"
		}
		w.fail(statement, "the host gets %s before %s", c.name, first.name)
	}
	x.open, x.givenAt, x.moves, x.droppedAt = true, time.Now(), w.moves, time.Time{}
	delete(w.putOffAt, c.name)
	if x.gap != nil {
		w.judgeGapGiven(c, item.Gap, x.sleeps)
		return
	}
	w.highest = max(w.highest, x.seq, w.shownAs[c.name])
	w.judgeForm(c, item, x)
}

// isLower says that x has a lower number than the one that waits first and was put off: a late page can bring it behind that one, and it
// may go first.
func (w *world) isLower(x, first *held) bool {
	_, off := w.putOffAt[first.name]
	return off && x.gap == nil && first.gap == nil && x.seq < first.seq && w.givenBox[first.name] == w.box
}

// givesTheForgotten takes a finished message that the library has forgotten for a new one.
func (w *world) givesTheForgotten(m *message, at native.SessionPlace) {
	delete(w.finished, m.name)
	delete(w.refusals, m.name)
	delete(w.forgets, m.name)
	delete(w.mayGive, m.name)
	if w.floor.Seq >= at.Seq {
		w.floor = w.floorAt[m.name]
	}
	w.reading = slices.DeleteFunc(slices.Clone(w.reading), func(s seen) bool { return s.message == m && s.seq < at.Seq })
	w.items = slices.DeleteFunc(slices.Clone(w.items), func(i *held) bool { return i.message == m })
	behind := slices.IndexFunc(w.items, func(i *held) bool { return !i.open && i.message != nil && i.seq > at.Seq })
	if behind < 0 {
		behind = len(w.items)
	}
	w.items = slices.Insert(w.items, behind, &held{name: m.name, message: m, seq: at.Seq, conn: w.conn})
}

// mayHoldAt says whether a message that the library may have forgotten keeps the place at this number: a stop or an end lets the host
// not have it any more.
func (w *world) mayHoldAt(seq uint64) bool {
	for name, at := range w.mayGive {
		if w.floorAt[name].Seq <= seq && seq < at.Seq {
			return true
		}
	}
	return false
}

func (w *world) givenWrongly(c *hostCall) {
	switch {
	case c.message == nil:
		w.fail("gap", "the host gets %s, which no page has brought or which it has saved", c.name)
	case w.finished[c.name] != "":
		w.fail("once", "the host gets %s again, which it has finished", c.name)
	case !w.stores.sees(w.rights, c.message.project):
		w.fail("rights", "the host gets %s of %s, and the session has %s rights", c.name, c.message.project, w.rights)
	case c.message.silentlyRefused():
		w.fail("as it is", "the host gets %s, a message of the kind %s", c.name, c.message.kind)
	default:
		w.fail("live", "the host gets %s, which neither a page nor a live copy has brought that counts", c.name)
	}
}

func (w *world) judgeForm(c *hostCall, item Item, x *held) {
	m := x.message
	why, refused := w.refusalOf(m)
	unread := refused && m.kind != kindNever && m.kind != kindNeverLate && !m.isInAnotherMode()
	switch {
	case unread != (item.Unreadable != nil):
		w.fail("as it is", "the host gets %s, of the kind %s, as readable %v", c.name, m.kind, item.Unreadable == nil)
	case unread:
		if newer := why.Kind == native.RefuseKindNewerFormat; item.Unreadable.Newer != newer || newer && item.Unreadable.Format != newerFormats[c.message.kind] || !newer && item.Unreadable.Format != 0 {
			w.fail("as it is", "the host hears of %s that it is newer %v, format %v", c.name, item.Unreadable.Newer, item.Unreadable.Format)
		}
	case item.Mail.Body != m.body() || item.Mail.OriginSubject != m.subject() || item.Mail.OriginProject != m.project:
		w.fail("as it is", "the host gets %s with another text, subject or project than it was stored with", c.name)
	case (item.Mail.Kind == native.SessionMailCopyKindTooLarge) != (m.kind == kindTooLarge):
		w.fail("as it is", "the host gets %s as %s", c.name, item.Mail.Kind)
	}
}

func (w *world) judgeAnswered(c *hostCall, a Answer) {
	defer w.check()
	i := slices.IndexFunc(w.items, func(i *held) bool { return i.name == c.name })
	if i < 0 {
		return
	}
	x := w.items[i]
	if time.Since(w.answeredAt) >= time.Microsecond {
		w.justBefore = nil
	}
	place, _ := w.place()
	w.justBefore = append(w.justBefore, stood{place.Seq, w.newest})
	x.open, w.answeredAt = false, time.Now()
	wasLeft := c.message != nil && x.moves != w.moves
	if a == NotNow || a == Never && c.message == nil || a == Never && c.unread != nil {
		w.putOffAt[c.name] = time.Now()
		moved := c.message != nil && w.givenBox[c.name] != "" && w.givenBox[c.name] != w.box
		if moved && w.cameBack[c.name] == 0 {
			w.items = slices.Delete(slices.Clone(w.items), i, i+1)
			delete(w.offSince, c.name)
			delete(w.mayOffSince, c.name)
			return
		}
		if _, ok := w.offSince[c.name]; !ok {
			w.offSince[c.name] = time.Now()
			if _, ok := w.mayOffSince[c.name]; !ok {
				w.mayOffSince[c.name] = x.givenAt
			}
		}
		if x.conn != w.conn || w.reset || moved {
			// A gap that was put off comes again after its five seconds, whatever the host says of a message (rule 9).
			gaps := slices.DeleteFunc(slices.Clone(w.items), func(i *held) bool {
				_, off := w.offSince[i.name]
				return moved || i.gap == nil || i.open || !off
			})
			w.dropWaiting()
			for _, i := range gaps {
				w.gaps[i.name], i.droppedAt = gapHeld, time.Now()
			}
			w.items = append(gaps, w.items...)
			w.resets()
			w.resetWaits = time.Now().Add(offFor)
		} else if wasLeft {
			w.mayDropWaiting()
			x.droppedAt, w.mayRead = time.Now(), true
		}
		return
	}
	w.items = slices.Delete(slices.Clone(w.items), i, i+1)
	delete(w.putOffAt, c.name)
	delete(w.offSince, c.name)
	delete(w.mayOffSince, c.name)
	switch {
	case x.gap != nil:
		w.gaps[x.name] = gapSaved
	case c.unread != nil || a == Never:
		seq := uint64(0)
		if w.givenBox[c.name] == w.box {
			seq = x.seq
		}
		if now := w.numberOf(x.message); now != 0 {
			seq = now
		}
		w.owesRefusal(x.message, seq)
		w.readsAtAWord()
	default:
		w.finished[c.name] = string(Handled)
		j := slices.IndexFunc(w.reading, func(s seen) bool { return s.message == x.message })
		at := &native.SessionHandled{MessageID: x.message.id}
		if j >= 0 {
			at.LogID, at.LogSeq = w.reading[j].place.LogID, w.reading[j].place.LogSeq
		} else if copied := w.givenAs[c.name]; copied != nil {
			at.LogID, at.LogSeq = copied.LogID, copied.LogSeq
		}
		if w.newest == nil || at.LogID == w.newest.LogID && at.LogSeq > w.newest.LogSeq || at.LogID != w.newest.LogID && at.LogID == w.stores.log.id {
			w.newest = at
		}
	}
}

// keepsNumber says whether this is the number of a message that the host has, from when the present mailbox was the present one
// before: it may count there again (rule 2).
func (w *world) keepsNumber(at uint64) bool {
	for name := range w.givenBox {
		if w.left[w.box] && slices.Contains(w.shownIn[inBox{w.box, name}], at) {
			return true
		}
	}
	return false
}

func (w *world) judgeHeartbeat(c call) {
	now := time.Now()
	w.lastBeat, w.beatConn = now, w.known.conn
	isNew, isStill := w.regular.IsZero(), w.isStillRegular(now)
	if !now.Before(w.regularStill) {
		w.regularStill = time.Time{}
	}
	for _, at := range []time.Time{w.regular, w.regularUp, w.regularBefore} {
		if now.Before(at) && !now.Before(at.Add(-regularSlack)) {
			w.regularStill = at
		}
	}
	isUp := !now.Before(w.regularUp.Add(-regularSlack))
	isEarly := now.Before(w.regular) && now.Before(w.regularUp)
	if isUp {
		w.regularUp = now.Add(beatEvery)
	}
	goesOn := !w.regularBefore.IsZero() && !now.Before(w.regularBefore.Add(-regularSlack))
	if isDue := !now.Before(w.regular) || goesOn || isStill; isDue || isUp {
		waitsOn := isNew && !goesOn && !w.regularBefore.IsZero() || isEarly
		if isDue {
			w.regular = now.Add(beatEvery)
		}
		if goesOn {
			w.regularBefore = time.Time{}
		}
		for key, p := range w.pace {
			w.mayRead = w.mayRead || p.unfit && key == native.SessionCallVerbMail
			if p.unfit && waitsOn {
				if p.mayGoAnew, p.anewUntil = true, (time.Time{}); isEarly {
					p.anewUntil = now.Add(atOnce)
				}
				continue
			}
			if p.unfit && isNew {
				p.free, p.from, p.until = false, time.Time{}, w.regular.Add(regularSlack)
			}
			p.unfit = false
		}
	}
	if c.heartbeat.End != "" {
		if own := w.out.env.Process; c.heartbeat.End != own {
			w.fail("stop", "%s names the process %q, and this one is %q", c, c.heartbeat.End, own)
		}
		w.judgeGoodbye()
		return
	}
	w.beatsOut[c.requestID] = true
	if w.ending && w.endSent {
		w.fail("end for good", "a heartbeat goes out after the end of the session")
	}
	at := uint64(0)
	if m := c.heartbeat.Mail; m != nil {
		if at = m.AtHost[sessionID]; at == 0 && w.highest > 0 || w.goesByAnOlderBeat(m.MailboxID) {
			w.goesOver()
		}
		if at > 0 && m.MailboxID != w.box {
			w.fail("heartbeat", "%s counts under the mailbox %q, and it is %q", c, m.MailboxID, w.box)
		}
	} else {
		w.fail("heartbeat", "the heartbeat has no mail part")
	}
	if at != w.highest && at != max(w.highest, w.mayBeHighest) && w.box != "" && !w.keepsNumber(at) {
		w.fail("heartbeat", "%s, and the highest copy that the host was given is %d", c, w.highest)
	}
}

// lateAnswer is the answer to a heartbeat whose 10 seconds are over, or that has a newer one behind it.
type lateAnswer struct {
	call   call
	answer answer
	at     time.Time
	// reads is how many reads had gone out by then.
	reads int
}

func (l *lateAnswer) isKnown() bool {
	return l.answer.heartbeat.Mail != nil && l.answer.heartbeat.Mail.State == native.HeartbeatMailStateKnown
}

// hearsLateBeat is for the answer to a heartbeat that is over, or has a newer one behind it. What it says of the list and of the mail may go by
// its own rules or be left out. The answer itself counts only for the last heartbeat, and each library may choose each time.
func (w *world) hearsLateBeat(c call, a answer) {
	late := &lateAnswer{call: c, answer: a, at: time.Now(), reads: w.readsGone}
	if late.isKnown() {
		w.mayGoBy(late)
	}
	p := w.paceOf(callHeartbeat)
	if p.open != nil || p.last != c.requestID {
		return
	}
	switch {
	case a.isBadRequest():
		w.unfitEarlier[callHeartbeat] = true
	case a.heartbeat.Refusal != nil:
		p.mayKeep(late.at, time.Duration(a.heartbeat.Refusal.RetryAfterMs)*time.Millisecond)
		return
	case !late.isKnown() && w.unknownSince.IsZero() && w.mayUnknownSince.IsZero():
		w.mayUnknownSince = late.at
	}
	w.answeredLate = late
	w.locked(time.Until(p.from.Add(beatAgain+givenUpAfter)), func() {
		if w.answeredLate == late && !w.stopping && !w.ending {
			w.countsLateBeat(late)
			w.check()
		}
	})
}

// countsLateBeat is for a library that has sent no other heartbeat in its time: it has counted the late answer, so what that says goes by its own
// rules (rule 11).
func (w *world) countsLateBeat(late *lateAnswer) {
	w.paceOf(callHeartbeat).answered()
	switch {
	case late.answer.isBadRequest():
		w.unfit[callHeartbeat] = true
	case !late.isKnown():
		if w.unknownSince.IsZero() {
			w.unknownSince = late.at
		}
	default:
		w.hearsFit(late.call)
		asked := w.gapsAsked
		w.hearsHeartbeat(late.call, late.answer.heartbeat)
		w.gapsAsked = asked || w.gapsAsked && w.readsGone == late.reads
	}
}

// mayGoBy lets a library go by what an older heartbeat says of the list and of the mail.
func (w *world) mayGoBy(late *lateAnswer) {
	c, m := late.call, late.answer.heartbeat.Mail
	newest := m.Newest[sessionID]
	switch {
	case w.box == "":
		// The first read may name that mailbox.
		w.mayBox, w.mayReach = m.MailboxID, max(w.mayReach, newest)
	case m.MailboxID != w.box:
		w.mayRead, w.mayGoOver = true, late
	case newest > w.number:
		w.mayRead, w.mayReach = true, max(w.mayReach, newest)
	}
	w.mayRead = w.mayRead || m.Gaps && len(w.gaps) == 0 && !c.at.Before(w.receiptAt)
	if w.mayConfirm(c, m); w.ending || w.noList || w.base == nil || c.at.Before(w.listAt) {
		return
	}
	w.hearsLog(m.LogID, false)
	w.mayOweNames = w.mayOweNames || m.ReplacesWanted
	for reason, topics := range m.TakenOff {
		for _, topic := range topics {
			if m.ListSeq != nil && w.wordsHeard[topic] == "" && !w.isAsked(topic) {
				w.mayHearOff[topic] = offWord{reason, m.LogID, *m.ListSeq}
			}
		}
	}
	if m.LogID == w.base.LogID {
		// A higher list may be asked for, or where none is in force the own one may be stated (rule 13).
		w.mayAsk = w.mayAsk || m.ListSeq == nil || *m.ListSeq > w.base.ListSeq
		w.mayRestate = w.mayRestate || m.ListSeq == nil
	}
}

// goesOver takes in the mailbox of an older heartbeat once a call of the library shows that it has gone by it.
func (w *world) goesOver() {
	late := w.mayGoOver
	if w.mayGoOver = nil; late == nil || late.call.at.Before(w.boxAt) {
		return
	}
	m := late.answer.heartbeat.Mail
	if w.hearsNamed(m.MailboxID, late.call.at); w.box == m.MailboxID {
		w.boxSure = true
		w.hearsOf(m.Newest[sessionID])
	}
}

// goesByAnOlderBeat says that a call which names this mailbox goes by an older heartbeat.
func (w *world) goesByAnOlderBeat(box string) bool {
	return w.mayGoOver != nil && w.mayGoOver.answer.heartbeat.Mail.MailboxID == box
}

func (w *world) hearsHeartbeat(c call, a *native.HeartbeatAnswer) {
	m := a.Mail
	if m == nil {
		if c.heartbeat.Mail != nil && w.unknownSince.IsZero() {
			w.unknownSince = time.Now()
		}
		p := w.paceOf(callHeartbeat)
		p.from, p.until = c.at.Add(beatEarliest), c.at.Add(beatEvery)
		return
	}
	if m.State != native.HeartbeatMailStateKnown {
		if w.unknownSince.IsZero() {
			w.unknownSince = time.Now()
		}
		p := w.paceOf(callHeartbeat)
		p.mustWait(time.Now(), time.Duration(m.RetryAfterMs)*time.Millisecond)
		p.ofMail = true
		return
	}
	w.unknownSince, w.mayUnknownSince = time.Time{}, time.Time{}
	w.hearsNamed(m.MailboxID, c.at)
	if m.MailboxID == w.box {
		w.boxSure = true
		w.hearsOf(m.Newest[sessionID])
	}
	w.mayRead = w.mayRead || m.Gaps && w.paceOf(native.SessionCallVerbMail).open != nil
	if m.Gaps && len(w.gaps) == 0 && !c.at.Before(w.receiptAt) {
		w.asks(&w.gapsAsked)
	}
	w.hearsListNumber(c, m)
	if w.ending {
		w.mayConfirm(c, m)
	}
}

// staysOff says that one that was put off need not come again now: the host still has a later one, or the page of a recovery's read is owed
// and can bring it (rule 3), or it is of a mailbox that is gone and the present one has not brought it.
func (w *world) staysOff(x *held) bool {
	_, off := w.putOffAt[x.name]
	return off && (w.laterOpen(x) != nil || w.afterRecovery || w.givenBox[x.name] != w.box && w.shownAs[x.name] == 0)
}

// putOffBehind says until when a message or a gap may wait because a later one was put off.
func (w *world) putOffBehind(x *held) (until time.Time) {
	if x.gap != nil {
		return until
	}
	for _, i := range w.items[slices.Index(w.items, x):] {
		if at, off := w.putOffAt[i.name]; off {
			until = latest(until, at.Add(aQuarterMore(offFor)))
		}
	}
	return until
}

// waitsForAnotherLog says whether a sign-in is owed that another log asks for: what waits may be given or read after it. It may be owed already
// where the connection has cut the open list off.
func (w *world) waitsForAnotherLog() bool {
	return (w.owesStart || w.mayStart && w.isCut()) && !w.owesNames && !w.noList && !w.recovers
}

// mayLackAFirstPage says that the library may have dropped the only page of this connection for a sign-in that is still owed, or whose read is:
// no receipt and no refusal goes before a first page (rules 5 and 13).
func (w *world) mayLackAFirstPage() bool {
	return w.firstInDoubt && (w.waitsForAnotherLog() || w.noList || w.recovers || w.owesAnother)
}

// isRefusalAhead says that a refusal can still go before the bound of the end, once a page that is to come has shown its message. What waits for
// the host holds no such page: after the word to stop the host gets nothing more.
func (w *world) isRefusalAhead() bool {
	if !w.ending && !w.stopping || !w.firstPage || !w.more && !w.reset || w.otherHolds(native.SessionCallVerbRefuse) {
		return false
	}
	return slices.ContainsFunc(slices.Collect(maps.Values(w.refusals)), func(r *refusalOwed) bool { return !r.over && r.seq > w.number && !w.comesTooLate(r) })
}

// firstReadBy is when the first read of a connection has to go at the latest, if it is due from then on: it may wait for what the host has
// put off.
func (w *world) firstReadBy(from time.Time) time.Time {
	from = latest(from, w.resetWaits.Add(offFor/4))
	for _, at := range w.putOffAt {
		from = latest(from, at.Add(aQuarterMore(offFor)))
	}
	return from
}

func (w *world) owesMail() []debt {
	var out []debt
	if !w.up || w.known.conn != w.conn || w.rights != w.connRights {
		return nil
	}
	if w.goodbye || (w.stopping || w.ending) && !time.Now().Before(w.endAt.Add(w.endWithin)) {
		return nil
	}
	within := atOnce + w.idleHold()
	add := func(key, statement, text string, from time.Time) {
		out = append(out, debt{key: key, statement: statement, text: text, from: from, within: within})
	}
	if x := w.firstWaiting(); x != nil && w.openCalls() < mostOpen && !w.stopping && !w.ending && !w.waitsForAnotherLog() && !w.afterStart && !w.isAhead(x) && !w.noList && !w.staysOff(x) && !(x.mayBeDropped() && (w.reset || w.startsAnew)) {
		statement, from := "given", time.Time{}
		if at, off := w.putOffAt[x.name]; off {
			statement, from = "put off", at.Add(aQuarterMore(offFor))
		} else {
			from = w.putOffBehind(x)
		}
		if x.gap != nil {
			statement = "gap"
		}
		add("give "+x.name, statement, fmt.Sprintf("the host does not get %s, which the library has", x.name), from)
	}
	if x, mail := w.firstWaiting(), w.paceOf(native.SessionCallVerbMail); x != nil && (w.afterStart || w.isAhead(x)) && w.openCalls() < mostOpen && !w.stopping && !w.ending && mail.open == nil && !mail.unfit {
		from := w.putOffBehind(x)
		if at, off := w.putOffAt[x.name]; off {
			from = latest(from, at.Add(aQuarterMore(offFor)))
		}
		add("after start", "given", "the reading has begun anew, and neither does the host get "+x.name+" nor does a read go out", latest(latest(from, w.pageUntil), mail.mayWaitUntil()))
	}
	if w.ending && (w.endSent || w.goodbye) {
		return out
	}
	free := func(key string) (time.Time, bool) {
		p := w.paceOf(key)
		if p.unfit {
			return p.until, false
		}
		// The pause after a page that cannot be read may hold the read after a recovery too.
		if p.free && !(p.unread && w.afterRecovery) {
			return p.mayHold, p.open == nil
		}
		return p.mayWaitUntil(), p.open == nil
	}
	signed := !w.owesStart && !w.owesRights && !w.noList && !w.otherLogSure
	if list := w.paceOf(native.SessionCallVerbList); (w.mayState || w.mayNames) && (list.open != nil || list.unfit || time.Now().Before(list.until)) || w.mayStart && w.isCut() {
		signed = false
	}
	if from, ok := free(native.SessionCallVerbMail); ok && signed && !w.mailNoList && (!w.ending || w.isRefusalAhead()) && (!w.stopping || !w.firstPage && w.newestOwed()) {
		reason := ""
		switch {
		case !w.firstPage:
			reason, from = "a new connection stands", w.firstReadBy(from)
		case w.afterRecovery:
			reason = "the sign-in of a recovery is stored"
		case w.owesAnother && w.anotherBy != nil && !w.reset:
			reason = "a live copy names another mailbox"
			for _, i := range w.items {
				if at, off := w.putOffAt[i.name]; off {
					from = latest(from, at.Add(aQuarterMore(offFor)))
				}
			}
		case !w.reset && (w.firstWaiting() != nil && !w.ending || w.openCalls() >= mostOpen):
		case w.reset && w.anewForAWord && (w.firstWaiting() != nil && !w.ending || w.openCalls() >= mostOpen):
		case w.reset:
			reason, from = "the reading begins anew", latest(from, w.resetWaits.Add(offFor/4))
			for _, i := range w.items {
				if at, off := w.putOffAt[i.name]; off {
					from = latest(from, at.Add(aQuarterMore(offFor)))
				}
			}
			if w.resetWaits.IsZero() {
				from = w.paceOf(native.SessionCallVerbMail).mayWaitUntil()
			}
		case w.more:
			reason, from = "the last page was not the end", latest(from, w.pageUntil)
		case w.owesReach() > w.number:
			reason = fmt.Sprintf("the library is at %d and has heard of %d", w.number, w.owesReach())
		case w.gapsAsked:
			reason = "the service has a gap"
		case w.owesAnother:
			reason = "no page has come since another mailbox was named, or since a live copy came before the first page"
		case w.owesAWord() != nil:
			reason = "no page since has gone over " + w.owesAWord().name + ", of which the library has heard"
		case w.asksLeft != "":
			reason = "a live copy names a log that was left before"
			if list := w.paceOf(native.SessionCallVerbList); !w.signedFor[w.asksLeft] {
				// The one sign-in that may take the place of this read goes by the time of its own kind.
				if from = latest(from, list.until); list.open != nil {
					reason = ""
				}
			}
		}
		if reason != "" {
			if from = latest(latest(from, w.pageUntil), w.newerUntil); w.firstPage {
				from = latest(from, w.afterOther(native.SessionCallVerbMail))
			}
			add("read", "read", "no read goes out, though "+reason, from)
		}
	}
	if from, ok := free(native.SessionCallVerbReceipt); ok && w.firstPage && !w.mayLackAFirstPage() && (w.placeHere || w.stopping || w.ending) && !w.owesRights && !w.awaitsAPage() {
		from = latest(from, w.afterOther(native.SessionCallVerbReceipt))
		again := latest(from, w.receiptWaits)
		if place, known := w.place(); known && !w.boxInDoubt && (!w.knowsPlace || place.Seq > w.confirmed) {
			from := from
			if place.Seq <= w.sentEver[w.box] {
				from = latest(again, w.repeatsUntil())
			}
			if w.paceOf(native.SessionCallVerbReceipt).repairs && place.Seq > w.sentHighest {
				from = w.afterOther(native.SessionCallVerbReceipt)
			}
			if isOut, until := w.awaitsThePlace(); !isOut && !w.sendsOverOne(place.Seq) {
				add("receipt", "place", fmt.Sprintf("no receipt names the place %d", place.Seq), latest(from, until))
			}
		}
		if w.newestOwed() && w.boxSure && !w.boxInDoubt && w.box != "" {
			add("handled "+w.newest.MessageID, "handled", "no receipt names "+w.nameOf(w.newest.MessageID)+", which is handled", from)
		}
		for name, state := range w.gaps {
			if state == gapSaved && w.boxSure && !w.boxInDoubt {
				from := again
				// A gap waits with a place that goes again: its receipt names that place too (rule 5).
				if place, known := w.place(); known && place.Seq > w.confirmed && place.Seq <= w.sentEver[w.box] {
					from = latest(again, w.repeatsUntil())
				}
				add("confirm "+name, "gap", "no receipt confirms "+name+", which the host has saved", from)
			}
		}
	}
	for _, r := range w.refusals {
		if from, ok := free(r.key()); ok && !r.over && r.seq > 0 && !w.lostItsNumber(r, r.seq) && !w.reset && r.seq <= w.number && w.firstPage && !w.mayLackAFirstPage() && w.box != "" && w.boxSure && !w.boxInDoubt && !w.owesRights && !w.awaitsAPage() {
			add(r.key(), "refusal", fmt.Sprintf("no refusal goes out for %s", r.message.name), latest(latest(from, r.heldUntil), w.afterOther(native.SessionCallVerbRefuse)))
		}
	}
	if w.stopping {
		return out
	}
	return append(out, w.owesBeat())
}

func latest(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func (w *world) owesBeat() debt {
	d := debt{key: "beat", statement: "heartbeat", text: "no heartbeat goes out in its time", within: beatEvery + atOnce}
	p := w.paceOf(callHeartbeat)
	switch {
	case p.named && (time.Now().Before(p.until) || !p.ofMail && p.open == nil):
		d.from, d.within = p.until, atOnce
		// The mail part's wait holds back no regular heartbeat. One that went for the mail part may count as a regular one.
		if due := latest(w.regular, w.lastBeat.Add(beatEvery)).Add(regularSlack); p.ofMail && due.Before(p.until) {
			d.from = due
		}
	case time.Now().Before(p.mayHold.Add(atOnce)):
		d.from, d.within = p.mayHold, atOnce
	case w.answeredLate != nil:
		d.from, d.within = w.lastBeat.Add(beatEvery), atOnce
	case p.tries > 0:
		d.within = beatAgain + givenUpAfter
	}
	d.key = fmt.Sprintf("beat after %d %d", w.lastBeat.UnixNano(), p.tries)
	return d
}
