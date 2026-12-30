// Written by refresh.py from captures/library.newest.txt. Each declaration below is that file's own text.
package main

import (
	"cmp"
	"encoding/json"
	"slices"
	"time"

	native "thirdcomparison/compare/wire"
)

var (
	notNamed    = holderName{}
	nobodyHas   = holderName{session: "nobody"}
	somebodyHas = holderName{session: "somebody"}

	countsNamedEpochs = true
)

const (
	hearsHeld    = "held"
	hearsLost    = "lost"
	hearsPending = "pending"
	judgedSlack  = 250 * time.Millisecond
	placeLasts   = 5 * time.Second
	wordIsDue    = 5*time.Second + judgedSlack
	releaseIsDue = 40 * time.Second
	repeatIsDue  = 36 * time.Second
)

// The judge's own record of a play says nothing of who holds the role, so it is not kept here.
func (j *judge) sees(string)                     {}
func (j *judge) notes(time.Time, string, ...any) {}

type holderName struct{ session, process string }

type roleCall struct {
	verb    string
	epoch   uint64
	mode    string
	isHard  bool
	ifEpoch *uint64
}

type outgoing struct {
	roleCall
	at, first  time.Time
	place      time.Time
	link, wish int
	number     int
	knew       uint64
	own, over  bool
	who        holderName
	renews     bool
	isFree     bool
	isAgain    bool
	isUnsent   bool
	isDone     bool
	isOwnName  bool
	isRestored bool
	onBeat     bool
	pends      bool
	isDue      bool
	answered   bool
	waited     bool
	ended      bool
	leaves     *outgoing
}

type knowledge struct {
	top       uint64
	own, over bool
	who       holderName
	gone      bool
}

type hostWish struct {
	number       int
	open         bool
	byForce      bool
	heldByLook   bool
	hold         bool
	passedOver   bool
	undecided    bool
	at           time.Time
	claims       int
	isEither     bool
	looksFirst   bool
	lookBy       time.Time
	pends        bool
	owesLost     bool
	hard         *outgoing
	saysNobody   *outgoing
	saysNobodyAt time.Time
	saysNobodyIn int
	isOldNobody  bool
	isBlind      bool
	epochs       []uint64
	epochsAt     uint64
	named        *uint64
	owes         holderName
	owesBy       time.Time
	lostTo       []holderName
}

type series struct {
	last   *outgoing
	tries  int
	isOnce bool
}

type judge struct {
	leaves    *judge
	leavesOut bool

	this  holderName
	begun time.Time
	till  time.Time
	wrong []string
	trace []string
	saw   map[string]int

	knowledge
	asked     time.Time
	mail      mailState
	knownAt   time.Time
	refusedAt time.Time
	// The epoch under which a look has named the holder, and zero where another answer has.
	namedIn     uint64
	renewedAt   time.Time
	passed      bool
	passedBy    time.Time
	passedAt    time.Time
	endedAt     time.Time
	released    bool
	freed       bool
	dropped     bool
	returned    bool
	silent      int
	silentIn    uint64
	restored    uint64
	doneFor     uint64
	releasedFor uint64
	mayRestore  bool
	doubtBy     time.Time
	// When the newest question went out whose answer names the session's own present epoch.
	sureAt     time.Time
	release    *outgoing
	restoredBy time.Time
	restoredAt time.Time
	// A look that went out since the service showed the restored lease has named another holder, nobody or a higher
	// epoch: the release of that lease is over with all its tries. Any other answer that names one only spares the repeat.
	isReplaced bool
	isSpared   bool

	named bool
	wish  hostWish
	last  string
	word  string
	heard int
	loser holderName

	wordBy, releaseBy time.Time
	needs             bool
	moved             time.Time

	link, claims int
	linked       bool
	barred       bool
	replaced     []int
	out, cut     []*outgoing
	calledAt     int
	sent         map[string][]time.Time
	waits, late  map[string]time.Time
	mayLook      bool
	asksWho      bool
	beatAt       time.Time
	beatBy       time.Time
	renewBy      time.Time
	// A heartbeat under new rights has passed, and neither a look nor a claim has gone since.
	isBeatOwed bool
	// Until when a heartbeat brings a look while the release of an ended epoch waits, and whether one has passed without.
	lookBy   time.Time
	isUnseen bool
	// New rights have come after a not_allowed, and until when a claim goes under them.
	isBack       bool
	backBy       time.Time
	rightsAt     time.Time
	told         time.Time
	settled      map[string]time.Time
	unsentLook   time.Time
	lossAt       time.Time
	hasHeardLoss bool
	linkedAt     time.Time
	// How many calls of a kind have gone since the last answer to one, and when the last of them went.
	unheard map[string]int
	tried   map[string]time.Time
	// How many looks have asked the same, and how many claims have gone for a role that is pending.
	sameLooks    int
	looksMost    int
	pendTries    int
	pendMost     int
	pendsDue     time.Time
	lastAnswered int
	quiet        time.Time
	rests        bool
	heardStill   bool
	calls        map[string]series
	lookWaits    bool
	lookDue      time.Time
	newestLook   time.Time
	newest       map[string]time.Time
	steps        int
	newsAt       int
	lookedAt     int
	again, anew  bool
	againAt      time.Time
	againFrom    time.Time
	lostAt       time.Time
	// Whether a claim after "no lease" counts for the pauses where the session had no lease to lose is open in the
	// list, and so is the repeat of a claim that has had no answer: againTries leaves both out, againMost counts them.
	againTries int
	againMost  int
	followedAt time.Time
	counts     bool
	isShown    bool
	isDoubted  bool
	goesOn     bool
	unsentTill time.Time
	pendsFrom  time.Time
	claimedFor int
	follows    bool
	againBy    time.Time
	ending     bool
	endsClean  bool
}

func (j *judge) lives() bool { return j.own && !j.over }

func (j *judge) mailAnswered(at time.Time, c *outgoing, raw []byte) {
	var a struct {
		Result       string `json:"result"`
		RetryAfterMs uint64 `json:"retry_after_ms"`
	}
	_ = json.Unmarshal(raw, &a)
	isRelease, isLive := c.verb == native.RoleCallVerbRelease, c.epoch == j.top && !j.over
	switch {
	case a.Result == native.RoleEndResultUnavailable && isRelease:
		j.isToldToWait(at, c, a.RetryAfterMs)
		j.endsCall(c, false)
		if c.epoch == j.silentIn {
			j.silent = max(0, j.silent-1)
		}
		return
	case isRelease:
		if j.endsCall(c, true); c.epoch == j.silentIn {
			j.silent = 0
		}
		if c.epoch == j.restored {
			j.restoredBy = time.Time{}
			delete(j.calls, native.RoleCallVerbClaim)
		}
	}
	j.notes(at, "  the %s under %d: %s", c.verb, c.epoch, a.Result)
	switch a.Result {
	case native.RoleEndResultDone:
		c.isDone = isRelease
		if isRelease && j.lives() && c.epoch != j.top {
			j.sees("a release of an epoch before the present hold is done")
		} else if isRelease && c.epoch == j.restored && c.knew != j.top {
			j.sees("the release of an epoch that a restore has brought back is done, and a higher one is known since")
		} else if isRelease && c.epoch == j.restored && c.at.Before(j.asked) {
			j.sees("the release of an epoch that a restore has brought back is done, and a later question has been answered")
		} else if isRelease && c.epoch == j.restored {
			j.over, j.who, j.asked, j.passed = true, nobodyHas, c.at, false
		} else if isRelease {
			j.ends(at, c.epoch, nobodyHas)
		}
	case native.RoleEndResultSuperseded:
		j.ends(at, c.epoch, notNamed)
		j.gone, j.asksWho, j.dropped = j.gone || c.epoch == j.top, j.asksWho || isLive, j.dropped || isLive
	case native.RoleEndResultClaimAgain:
		if j.ends(at, c.epoch, nobodyHas); isLive {
			j.losesLease(at)
		}
	case native.RoleCatchupResultNotAllowed:
		j.isBarred()
	}
}

func (j *judge) lookAnswered(at time.Time, c *outgoing, a native.RoleLeaseRead) {
	w := &j.wish
	for _, o := range j.out {
		o.ended = o.ended || o.verb == c.verb && !o.at.After(c.at)
	}
	switch a.Result {
	case native.LeaseResultUnavailable:
		j.isToldToWait(at, c, a.RetryAfterMs)
		return
	case native.LeaseResultNotAllowed:
		j.notes(at, "  the look: not_allowed")
		j.isBarred()
		return
	}
	who := j.nameOf(a.Holder, nobodyHas)
	j.notes(at, "  the look: epoch %d, %s", a.HolderEpoch, who.session+" "+who.process)
	if who == nobodyHas && a.Holder != nil {
		j.notes(at, "    since this session has handed it back")
	}
	switch epoch := cmp.Or(a.HolderEpoch, c.knew); {
	case who == j.this && (epoch < j.top || epoch == j.top && j.over):
		j.sees("a look names an epoch of this session that is over")
	case a.Result == native.LeaseResultNoLease && c.knew != j.top && w.open && w.byForce && c.wish == w.number:
		j.sees("an outdated \"no lease\" comes to a look before a claim by force")
	case epoch > j.top && c.at.Before(j.asked):
		j.sees("a look that was asked earlier names a higher epoch")
	case epoch < j.top:
		j.sees("a look says less than the library knows")
	case j.isSibling(who):
		j.sees("a look names another process of the session")
	}
	if j.newestLook.After(c.at) {
		if j.sees("a look is answered after a newer one went out"); j.leavesOut && (a.HolderEpoch == 0 || !countsNamedEpochs) {
			return
		}
	}
	if who == j.this && (a.HolderEpoch < c.knew || a.HolderEpoch == c.knew && c.over) && !j.lives() {
		j.restores(at, a.HolderEpoch)
	}
	if a.Result == native.LeaseResultNoLease && j.lives() && c.knew == j.top {
		j.losesLease(at)
	} else if a.Result == native.LeaseResultNoLease && c.knew == j.top {
		j.follows = true
		j.callsForClaim(at)
	}
	isNewHold := who == j.this && a.HolderEpoch > j.top
	isReleased := j.lives() && who == nobodyHas && a.HolderEpoch == j.top
	if isReleased {
		j.sees("a look shows the session's own epoch as released")
		j.losesLease(at)
	}
	j.freed = isReleased
	// The look went out before a renewal that was held, so it may count, or one more goes first.
	j.mayLook = j.mayLook || j.dropped && who == nobodyHas && (a.HolderEpoch == 0 || a.HolderEpoch == j.top) && c.at.Before(j.renewedAt)
	j.names(at, c, a.HolderEpoch, who)
	w.looksFirst = w.looksFirst && j.who == notNamed
	w.heldByLook, j.isShown = w.heldByLook || isNewHold && w.open, j.isShown || isNewHold
	if c.wish != w.number || !w.open || !w.byForce {
		return
	}
	if len(w.epochs) == 0 {
		w.epochsAt = j.top
	}
	epochs, nobody := len(w.epochs), w.saysNobody
	defer func() {
		j.lookWaits = c == j.calls[c.verb].last && w.named == nil && !w.heldByLook && w.saysNobody == nobody && len(w.epochs) == epochs
	}()
	switch {
	case who == j.this && j.lives() && a.HolderEpoch == j.top:
		w.heldByLook = true
	case who == nobodyHas && a.HolderEpoch != 0:
		if j.sees("a look before a claim by force gives the epoch of a role that nobody has"); a.Holder != nil {
			j.sees("a look before a claim by force shows a lease that this session has handed back")
		}
		w.epochs = append(w.epochs, a.HolderEpoch)
	case who == nobodyHas && j.who == nobodyHas && c.knew == j.top:
		w.saysNobody, w.saysNobodyAt, w.saysNobodyIn, w.isOldNobody = c, at, j.steps, j.newestLook.After(c.at)
		j.mayLook = j.mayLook || at.Before(j.late[native.RoleCallVerbClaim]) || slices.ContainsFunc(j.out, func(o *outgoing) bool { return !o.ended })
	case a.HolderEpoch != 0 && j.isOther(who):
		w.epochs = append(w.epochs, a.HolderEpoch)
	}
}

func (j *judge) claimAnswered(at time.Time, c *outgoing, a native.RoleClaimAnswer) {
	w := &j.wish
	isWish, isLast := c.wish == w.number && w.open && !c.renews, c.number == j.claims
	j.moved, j.goesOn = at, j.goesOn && (!isLast || a.Result == native.RoleClaimResultUnavailable)
	j.endsCall(c, isLast || a.Result == native.RoleClaimResultHeld)
	switch {
	case a.Result == native.RoleClaimResultUnavailable:
		j.isToldToWait(at, c, a.RetryAfterMs)
	case a.Reason == native.RoleClaimRefusalNotAllowed:
		j.notes(at, "  claim %d: not_allowed", c.number)
		j.isBarred()
	case a.Result == native.RoleClaimResultHeld:
		j.notes(at, "  claim %d: held %d", c.number, a.HolderEpoch)
		j.held(at, c, a.HolderEpoch, isWish, isLast)
	default:
		j.refused(at, c, a, isWish, isLast)
	}
}

func (j *judge) nameOf(h *native.RoleLeaseHolder, none holderName) holderName {
	switch {
	case h == nil:
		return none
	case h.HandedBack && h.Session == j.this.session && h.ClientInstanceID == j.this.process:
		return nobodyHas
	}
	return holderName{h.Session, h.ClientInstanceID}
}

type mailState struct {
	isTold bool
	epoch  uint64
	wrong  time.Time
}

func (j *judge) isToldToWait(at time.Time, c *outgoing, ms uint64) {
	wait := time.Duration(max(ms, 1000)) * time.Millisecond
	j.notes(at, "  the %s: wait %s", c.verb, wait)
	c.answered, c.waited, j.cut = true, true, append(j.cut, c)
	j.mayLook = j.mayLook || c.isHard && c.ifEpoch == nil
	j.sees("a " + c.verb + " is told to wait")
	j.endsClean = j.endsClean && c.verb == native.RoleCallVerbClaim
	if until := at.Add(wait); until.After(j.waits[c.verb]) && !j.newest[c.verb].After(c.at) {
		j.waits[c.verb] = until
	}
	if until := at.Add(min(wait+wait/4, 24*time.Hour)); until.After(j.late[c.verb]) {
		j.late[c.verb] = until
	}
}

func (j *judge) endsCall(c *outgoing, isWhole bool) {
	for _, o := range j.out {
		if o == c || isWhole && o.verb == c.verb && (!o.at.After(c.at) || c.verb == native.RoleCallVerbRelease || o.wish == c.wish && o.isHard == c.isHard) {
			o.ended = true
		}
	}
}

func (j *judge) ends(at time.Time, epoch uint64, who holderName) {
	if epoch == j.top && !j.over {
		j.over, j.who, j.asked, j.endedAt = true, who, time.Time{}, at
		switch till := at.Add(2*placeLasts + judgedSlack); {
		case j.lostAt.Equal(at) || who == nobodyHas:
		case !j.wish.open:
			j.again, j.againBy = false, time.Time{}
		case !j.againBy.IsZero() && till.After(j.againBy):
			j.againBy = till
		}
	}
}

func (j *judge) losesLease(at time.Time) {
	j.lostAt = at
	if j.again && !at.After(j.againBy) {
		return
	}
	j.callsForClaim(at)
	longest := againPause(max(j.againTries, j.againMost, j.pendMost))
	if j.again, j.againBy = true, at.Add(longest+longest/4+judgedSlack); j.unsentTill.After(j.againBy) {
		j.againBy = j.unsentTill
	}
	if till := j.endedAt.Add(2*placeLasts + judgedSlack); j.who == notNamed && till.After(j.againBy) {
		j.againBy = till
	}
	for _, o := range j.out {
		j.leavesTimeFor(o)
	}
	for _, o := range j.cut {
		if o.isUnsent {
			j.leavesTimeFor(o)
		}
	}
}

func (j *judge) isBarred() {
	j.hasHeardLoss = j.hasHeardLoss && !j.wish.open
	j.wish.open, j.barred, j.asksWho = false, true, true
}

func (j *judge) isSibling(who holderName) bool {
	return j.isOther(who) && who.session == j.this.session
}

func (j *judge) restores(at time.Time, epoch uint64) {
	j.sees("the service still has an epoch for this session that is over")
	j.callsForClaim(at)
	j.tried[native.RoleCallVerbRelease] = at
	if j.silentIn == epoch && !j.isOpen(native.RoleCallVerbRelease) {
		j.silent = 0
	}
	j.restoredAt, j.isReplaced, j.isSpared, j.isUnseen, j.lookBy = at, false, false, false, time.Time{}
	if j.restored, j.mayRestore, j.counts, j.returned = epoch, true, true, j.last == hearsHeld; j.restoredBy.IsZero() {
		j.restoredBy = at.Add(releaseIsDue)
	}
}

func (j *judge) callsForClaim(at time.Time) {
	if !j.againFrom.IsZero() {
		return
	}
	j.againFrom = at
	if at.Sub(j.againAt) >= time.Minute {
		j.againTries = 0
	}
	if at.Sub(j.followedAt) >= time.Minute {
		j.againMost = 0
	}
	if longest := againPause(max(j.againTries, j.againMost)); !j.pendsDue.IsZero() {
		if till := at.Add(longest + longest/4 + placeLasts + judgedSlack); till.After(j.pendsDue) {
			j.pendsDue = till
		}
	}
}

func (j *judge) names(at time.Time, c *outgoing, epoch uint64, who holderName) {
	isOther := (epoch > j.restored || who != j.this && who != notNamed) && !c.at.Before(j.restoredAt)
	if j.isReplaced = j.isReplaced || isOther && c.verb == native.RoleCallVerbRead; isOther || epoch > j.top {
		j.isSpared, j.restoredBy = true, time.Time{}
	}
	isBack := c.verb == native.RoleCallVerbRead && epoch != 0 && epoch < j.top && c.knew == j.top
	if isBack {
		j.sees("a look that was asked later names a lower epoch: the leases have come back from a restore")
	}
	switch {
	case isBack && j.lives():
		if !c.at.Before(j.sureAt) {
			j.doubtBy = at.Add(repeatIsDue + placeLasts)
		}
		return
	case isBack && c.at.Before(j.refusedAt):
		return
	case isBack && who != j.this && !c.at.Before(j.asked):
		j.who, j.asked, j.passed, j.gone, j.namedIn, j.knownAt = who, c.at, false, j.gone || j.isOther(who), epoch, at
		return
	case epoch > j.top:
		j.gone = j.gone || who != j.this
		j.top, j.own, j.over, j.passed, j.released, j.who, j.asked = epoch, false, false, false, false, notNamed, time.Time{}
	case epoch == 0 && c.knew != j.top, epoch != 0 && epoch < j.top, who == j.this && j.over:
		return
	case j.passed && c.verb == native.RoleCallVerbRead && c.at.Before(j.passedAt):
		return
	}
	if who == j.this && epoch != 0 && !c.at.Before(j.sureAt) {
		j.sureAt, j.doubtBy = c.at, time.Time{}
	}
	isNews := c.verb == native.RoleCallVerbClaim && epoch == 0 && who != c.who && !(j.passed && c.at.Before(j.passedBy))
	if who == j.this {
		j.own, j.gone = true, false
	} else {
		j.ends(at, j.top, notNamed)
		j.gone = j.gone || who != nobodyHas
	}
	counts := isNews || !c.at.Before(j.asked)
	if c.verb == native.RoleCallVerbRead && epoch != 0 && epoch == j.namedIn && who != j.who && (who == nobodyHas || j.who == nobodyHas) {
		// The list allows two forms where two looks cross that speak of one epoch: this judge counts the one that is
		// answered last, and the one beside it leaves it out where its question is the older one.
		counts = !j.leavesOut || counts && (who == nobodyHas || !c.at.Before(j.knownAt))
	}
	if isAgain := who == nobodyHas && j.who == nobodyHas && epoch != 0 && epoch == j.namedIn; counts && who != j.who || isAgain {
		j.knownAt = at
	}
	if counts {
		if j.who, j.asked, j.namedIn = who, c.at, epoch; c.verb != native.RoleCallVerbRead {
			j.namedIn, j.refusedAt = 0, at
		}
	}
	if isNews {
		j.passed, j.passedBy, j.passedAt = true, c.at, at
	}
}

func (j *judge) isOther(who holderName) bool {
	return who != notNamed && who != nobodyHas && who != j.this
}

func (j *judge) held(at time.Time, c *outgoing, epoch uint64, isWish, isLast bool) {
	w := &j.wish
	if j.lives() && epoch < j.top && c.knew == j.top {
		j.sees("the claim for a hold in doubt is held under an older epoch")
		j.ends(at, j.top, nobodyHas)
	}
	j.names(at, c, epoch, j.this)
	j.released = slices.ContainsFunc(slices.Concat(j.cut, j.out), func(o *outgoing) bool {
		return o.verb == native.RoleCallVerbRelease && !o.ended && o.epoch == j.top
	})
	switch isOver := epoch < j.top || epoch == j.top && j.over; {
	case (epoch < c.knew || epoch == c.knew && c.over) && isOver:
		if !j.lives() {
			j.restores(at, epoch)
			j.losesLease(at)
		}
	case isOver:
		j.sees("a claim is held under an epoch that is lost since")
		if j.callsForClaim(at); isWish {
			j.leavesOpen(at)
		}
	default:
		if !isLast {
			j.sees("an earlier try of a claim is held")
		}
		w.open, w.hold, j.barred = w.open && !isWish, w.hold || isWish, false
	}
}

func (j *judge) refused(at time.Time, c *outgoing, a native.RoleClaimAnswer, isWish, isLast bool) {
	who := j.nameOf(a.Holder, somebodyHas)
	j.notes(at, "  claim %d: refused, %s", c.number, who.session+" "+who.process)
	switch {
	case who == j.this || who == nobodyHas:
		if j.sees("a claim is refused in the name of this session and process"); isLast {
			j.losesLease(at)
		}
		return
	case !isLast:
		j.sees("an earlier try of a claim is refused")
		if c.own && !c.over && c.knew == j.top && !j.over {
			j.ends(at, c.knew, notNamed)
			j.gone, j.asksWho, j.dropped = true, true, true
		}
		return
	case j.isSibling(who):
		j.sees("a claim is refused in the name of another process of the session")
	case c.knew != j.top || c.at.Before(j.asked):
		j.sees("a refused claim went out before the library's last question about the holder")
	}
	if j.names(at, c, 0, who); !isWish {
		return
	}
	j.leavesOpen(at)
}

func againPause(tries int) time.Duration {
	if tries == 0 {
		return 0
	}
	return min(placeLasts<<min(tries-1, 4), time.Minute)
}

func (j *judge) leavesTimeFor(o *outgoing) {
	if till := o.place.Add(placeLasts + judgedSlack); !o.ended && o.verb != native.RoleCallVerbClaim && till.After(j.againBy) && !j.againBy.IsZero() {
		j.againBy = till
	}
}

func (j *judge) isOpen(verb string) bool {
	if verb == native.RoleCallVerbRelease {
		return j.silent > 0 && !(j.isReplaced && j.silentIn == j.restored) && (j.silentIn == j.top && !j.over || j.silentIn == j.restored && (!j.lives() || j.top == j.restored))
	}
	return slices.ContainsFunc(j.out, func(o *outgoing) bool { return o.verb == verb && !o.ended })
}

func (j *judge) leavesOpen(at time.Time) {
	w := &j.wish
	w.byForce, w.undecided, w.claims, w.open = false, true, 0, !j.lives()
	if j.who == notNamed && j.last == hearsLost && at.After(j.endedAt.Add(placeLasts-judgedSlack)) {
		w.open = false
		return
	}
	if w.looksFirst = j.who == notNamed; w.looksFirst {
		w.lookBy = j.endedAt.Add(wordIsDue)
		if at.After(j.endedAt.Add(placeLasts - judgedSlack)) {
			w.lookBy = at.Add(wordIsDue)
		}
	}
}
