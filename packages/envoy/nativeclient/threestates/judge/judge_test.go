package nativeclient_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type holderName struct{ session, process string }

var (
	notNamed    = holderName{}
	nobodyHas   = holderName{session: "nobody"}
	somebodyHas = holderName{session: "somebody"}
	judgedOnWho = []string{native.RoleCallVerbClaim, native.RoleCallVerbRead, native.RoleCallVerbRelease}
)

const (
	saysClaim   = "claim"
	saysForce   = "claim by force"
	saysRelease = "release"
	saysBack    = "hand back"

	hearsHeld       = "held"
	hearsPending    = "pending"
	hearsLost       = "lost"
	hearsNotAllowed = "not_allowed"
	hearsStill      = "still"
	hearsMoves      = "moves"

	beatLook = "the heartbeat's read"

	judgedSlack   = 250 * time.Millisecond
	placeLasts    = 5 * time.Second
	wordIsDue     = 5*time.Second + judgedSlack
	releaseIsDue  = 40 * time.Second
	claimIsDue    = 82 * time.Second
	repeatIsDue   = 36 * time.Second
	stillIsDue    = 2*time.Minute + 35*time.Second
	endIsWhole    = 30 * time.Second
	lateLasts     = 12 * time.Minute
	sameMoment    = 30 * time.Second // the two halves of the judge mean one fault, though a pause may end at two times for them
	owedLasts     = 10 * time.Second
	looksLast     = 30*time.Second*5/4 + judgedSlack // the longest pause between two tries of a look
	settlesAfter  = 10 * time.Second
	mostInTenSecs = 12
	mostInAMinute = 15
	longLasts     = 10 * time.Minute
	pausesGrow    = 5 * time.Minute
)

// Rule 2 lets a library count the answer to a look that a newer look has overtaken, or leave it out. So a second
// judge follows each play and leaves those out, and a fault counts only if both find it. This library counts each
// such answer that names an epoch, but for a lower one after a superseded, and that is asked of it alone: BY_THE_LIST_ALONE takes it back, as for an older
// version.
var countsNamedEpochs = os.Getenv("BY_THE_LIST_ALONE") == ""

// mostInLong is how often a call goes at the most within ten minutes, once the pauses have had five minutes to grow since
// the host's last word, a connection, a change of the rights or a named wait. Where only the first try of each claim is
// answered, and that after a minute, right pauses with four repeats each make 27 claims. A look without an answer goes
// about twice a minute, and a heartbeat's comes on top. A release has no bound here: by rule 8 one goes for each look that
// names an ended epoch.
var mostInLong = map[string]int{native.RoleCallVerbClaim: 30, native.RoleCallVerbRead: 50}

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
	givenAt    time.Time
	rights     int
	link, wish int
	number     int
	knew       uint64
	own, over  bool
	who        holderName
	whoIn      uint64
	renews     bool
	isFree     bool
	isAgain    bool
	isUnsent   bool
	isDone     bool
	tries      int
	// It repeats a claim without an answer after the pause of rule 5, and the release of the ended epoch still waits.
	isRipe bool
	// Another try of this claim has won.
	isMet      bool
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

// The mail of a role runs exactly while the host has the role by what it has heard, under the epoch that the session
// holds, and never under rights that the service has refused.
type freedEpoch struct {
	epoch uint64
	at    time.Time
}

type mailState struct {
	isTold bool
	epoch  uint64
	wrong  time.Time
}

type hostWish struct {
	number     int
	open       bool
	byForce    bool
	heldByLook bool
	// An answer has ended the wish, and the host may hear of it although it has heard that name before.
	mayTell bool
	// The hold of an older word has come since, and it may be the answer to a word that asks softly.
	isMet        bool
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
	// Until when the wish may wait for the look after a refusal that cannot be placed.
	askedBy time.Time
	// The holder that this refusal names, and whether one of the two is another process of the session.
	mayName holderName
	mustAsk bool
	lostTo  []holderName
}

type series struct {
	last   *outgoing
	tries  int
	isOnce bool
}

func sameEpoch(a, b *uint64) bool { return a == b || a != nil && b != nil && *a == *b }

type judge struct {
	leaves    *judge
	leavesOut bool
	outside   *outsideView

	this    holderName
	begun   time.Time
	till    time.Time
	wrong   []string
	wrongAt map[string][]time.Time
	trace   []string
	saw     map[string]int

	knowledge
	asked   time.Time
	mail    mailState
	knownAt time.Time
	// When the epoch that is known became known as released.
	freedAt time.Time
	// Each epoch that is known as released, and since when.
	freedIn []freedEpoch
	// The last refusal that counts names the holder that was known under this epoch when its claim went out.
	sameIn uint64
	// The epoch under which a look has named the present holder, or 0 where only a refusal has.
	whoEpoch uint64
	// The epoch under which a look has named the holder, and zero where another answer has.
	namedIn             uint64
	renewedAt           time.Time
	passed              bool
	passedBy            time.Time
	passedAt, refusedAt time.Time
	endedAt             time.Time
	released            bool
	freed               bool
	dropped             bool
	returned            bool
	silent              int
	silentIn            uint64
	restored            uint64
	mayRestore          bool
	doubtBy             time.Time
	// When the first look since the newest claim put the hold in doubt.
	doubtFrom time.Time
	doubtAt   time.Time
	// When the newest question went out whose answer names the session's own present epoch.
	sureAt     time.Time
	release    *outgoing
	restoredBy time.Time
	restoredAt time.Time
	// When the library first heard that the epoch is back, since a release that went after that has not been answered yet.
	heardBackAt time.Time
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
	// What may bring a call at once: a word of the host, a connection, new rights, a named wait, a page of mail, a new hold.
	causes []time.Time
	// The calls of each kind in the last ten minutes, from five minutes after the newest event from outside on.
	long        map[string][]time.Time
	outsideAt   time.Time
	waits, late map[string]time.Time
	mayLook     bool
	asksWho     bool
	beatAt      time.Time
	beatBy      time.Time
	renewBy     time.Time
	// A heartbeat since the hold has asked for a renewal while an older one was still out.
	isRenewalOwed bool
	// Until when a heartbeat brings a look while the release of an ended epoch waits, and whether one has passed without.
	lookBy    time.Time
	isUnseen  bool
	leftOutBy time.Time
	// An old "done" may count for the release that is owed if the next heartbeat brings a look.
	owesLook bool
	// New rights have come after a not_allowed, and until when a claim goes under them.
	isBack   bool
	backBy   time.Time
	rightsAt time.Time
	barredAt time.Time
	// When the library learned of the session's present epoch.
	learnedAt time.Time
	// After a not_allowed only the answer to a call under other rights brings a hold back, and one release still goes for it.
	mustAsk, mayGiveUp bool
	told               time.Time
	settled            map[string]time.Time
	unsentLook         time.Time
	lossAt             time.Time
	hasHeardLoss       bool
	linkedAt           time.Time
	// How many calls of a kind have gone since the last answer to one, and when the last of them went.
	unheard map[string]int
	tried   map[string]time.Time
	// How many looks have asked the same, and how many claims have gone for a role that is pending.
	sameLooks int
	looksMost int
	pendTries int
	pendMost  int
	// When the host last heard something else than pending, or said a word. Within a minute after that the waits go on.
	pendedAt time.Time
	// A release has gone since the host last asked for the role. And what the host has open or owes, and until when that holds it back.
	isLetGo bool
	isBusy  bool
	busyBy  time.Time
	// How many looks have gone since one was answered in any way, and when the next one has to go.
	lookTries    int
	lookBack     time.Time
	pendsDue     time.Time
	lastAnswered int
	quiet        time.Time
	rests        bool
	heardStill   bool
	calls        map[string]series
	lookWaits    bool
	lookDue      time.Time
	newestLook   time.Time
	// A heartbeat's look beside those for a claim by force. It lends them no pause, but its own named wait counts.
	besideForce *outgoing
	newest      map[string]time.Time
	steps       int
	events      int
	newsAt      int
	lookedAt    int
	again, anew bool
	againAt     time.Time
	againFrom   time.Time
	// When the newest answer came after which a claim counts.
	callsAt time.Time
	// An answer has come since the newest claim after which the next one may count, also where the list leaves it open.
	mayCount bool
	// The newest claim has no definite answer yet, so the next one only repeats it.
	isAsked bool
	// The newest claim is one that counts, and so its age goes by its last try.
	isCounted bool
	lastClaim *outgoing
	lostAt    time.Time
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
	// How many claims in a row could not be sent.
	unsentClaims int
	pendsFrom    time.Time
	claimedFor   int
	follows      bool
	againBy      time.Time
	ending       bool
	endsClean    bool
}

func newJudge(this holderName, at time.Time, isNamed bool) *judge {
	j, leaves := oneJudge(this, at, isNamed), oneJudge(this, at, isNamed)
	j.leaves, leaves.leavesOut = leaves, true
	j.outside = &outsideView{this: this, since: at, rights: 1, heldAt: map[string]time.Time{}}
	if isNamed {
		j.outside.word = saysClaim
	}
	return j
}

func oneJudge(this holderName, at time.Time, isNamed bool) *judge {
	return &judge{
		this: this, begun: at, moved: at, quiet: at, claimedFor: -1, named: isNamed, wish: hostWish{open: isNamed}, needs: isNamed,
		saw: map[string]int{}, sent: map[string][]time.Time{}, long: map[string][]time.Time{}, waits: map[string]time.Time{}, late: map[string]time.Time{}, calls: map[string]series{}, newest: map[string]time.Time{}, settled: map[string]time.Time{},
		wrongAt: map[string][]time.Time{}, unheard: map[string]int{}, tried: map[string]time.Time{},
	}
}

func (j *judge) sees(what string) { j.saw[what]++ }

func (j *judge) notes(at time.Time, format string, args ...any) {
	j.trace = append(j.trace, fmt.Sprintf("%8.2f ", at.Sub(j.begun).Seconds())+fmt.Sprintf(format, args...))
}

func (j *judge) faults(at time.Time, what string) {
	times := j.wrongAt[what]
	if n := len(times); n > 0 && at.Sub(times[n-1]) < time.Second {
		return
	}
	if n := len(times); n == 0 || at.Sub(times[n-1]) > sameMoment {
		j.notes(at, "WRONG: %s", what)
	}
	if j.wrongAt[what] = append(times[max(0, len(times)-63):], at); !slices.Contains(j.wrong, what) {
		j.wrong = append(j.wrong, what)
	}
}

func (j *judge) found(at time.Time) []string {
	j.till = at
	if j.passes(at); j.leaves == nil {
		return j.wrong
	}
	if len(j.outside.wrong) > 0 {
		return j.outside.wrong
	}
	j.leaves.found(at)
	return slices.DeleteFunc(slices.Clone(j.wrong), func(what string) bool {
		return !slices.ContainsFunc(j.wrongAt[what], func(a time.Time) bool {
			return slices.ContainsFunc(j.leaves.wrongAt[what], func(b time.Time) bool { return a.Sub(b).Abs() <= sameMoment })
		})
	})
}

func (j *judge) lives() bool { return j.own && !j.over }

func (j *judge) wants() bool {
	return j.named && (j.wish.open || j.wish.pends || j.wish.hold || j.last != hearsLost && !(j.last == hearsNotAllowed && j.hasHeardLoss))
}

func (j *judge) isOther(who holderName) bool {
	return who != notNamed && who != nobodyHas && who != j.this
}

func (j *judge) isSibling(who holderName) bool {
	return j.isOther(who) && who.session == j.this.session
}

func (j *judge) hasHeardLostTo(who holderName) bool {
	return slices.Contains(j.wish.lostTo, who) || who == somebodyHas && len(j.wish.lostTo) > 0
}

func (j *judge) hasMail() {
	if j.mail.isTold = true; j.leaves != nil {
		j.leaves.hasMail()
	}
}

// reads tells that the mail runs from now on under an epoch, or no more where the epoch is zero.
func (j *judge) reads(at time.Time, epoch uint64) {
	if j.leaves != nil {
		j.leaves.reads(at, epoch)
	}
	at = j.moment(at)
	if j.outside != nil {
		if j.outside.mailEpoch = epoch; epoch != 0 && j.outside.mustAsk {
			j.fails(at, "the mail is read after a not_allowed, and no call under rights that allow the role has been answered")
		}
	}
	if j.passes(at); epoch != j.mail.epoch {
		j.notes(at, "    the mail runs under %d", epoch)
	}
	j.mail.epoch = epoch
	j.weighsMail(at)
}

func (j *judge) mailIsDue() uint64 {
	if j.linked && j.named && j.last == hearsHeld && j.lives() && !j.barred {
		return j.top
	}
	return 0
}

func (j *judge) weighsMail(at time.Time) {
	switch isRight := !j.mail.isTold || !j.linked || j.ending || j.mail.epoch == j.mailIsDue(); {
	case isRight:
		j.mail.wrong = time.Time{}
	case j.mail.wrong.IsZero():
		j.mail.wrong = at
	}
}

func (j *judge) judgesMail(at time.Time) {
	if j.mail.wrong.IsZero() || !at.After(j.mail.wrong.Add(judgedSlack)) {
		return
	}
	switch due := j.mailIsDue(); {
	case j.mail.epoch == 0:
		j.faults(at, "the host has the role by what it has heard, and its mail does not run")
	case due != 0:
		j.faults(at, "the mail runs under another epoch than the one that the session holds")
	case j.barred:
		j.faults(at, "the mail runs under rights that the service has refused")
	default:
		j.faults(at, "the mail runs, and the host does not have the role by what it has heard")
	}
}

func (j *judge) says(at time.Time, word string) {
	if j.leaves != nil {
		j.leaves.says(at, word)
	}
	at = j.moment(at)
	j.passes(at)
	j.causes, j.outsideAt = append(j.causes, at), at
	j.notes(at, "the host: %s", word)
	if j.outside != nil {
		j.outside.says(at, word)
	}
	claims := word == saysClaim || word == saysForce
	if j.last == hearsPending {
		j.pendedAt = at
	}
	j.hasHeardLoss = false
	j.wish = hostWish{number: j.wish.number + 1, at: at, open: claims, byForce: word == saysForce}
	j.lookWaits, j.lookDue, j.moved, j.quiet = false, time.Time{}, at, at
	j.beatBy, j.renewBy, j.word = time.Time{}, time.Time{}, word
	j.isBack, j.backBy = false, time.Time{}
	if !j.doubtBy.IsZero() {
		j.doubtBy = at.Add(j.doubtBy.Sub(j.doubtFrom))
	}
	j.isLetGo = j.isLetGo && !(claims && j.release != nil && j.release.answered)
	if j.named = claims; !claims {
		j.last, j.loser = "", notNamed
	}
	j.mayLook, j.again, j.againBy, j.pendsFrom = true, false, time.Time{}, time.Time{}
	j.pendTries, j.pendsDue, j.looksMost = 0, time.Time{}, 0
	j.weighs(at)
}

func (j *judge) breaks(at time.Time) {
	if j.leaves != nil {
		j.leaves.breaks(at)
	}
	at = j.moment(at)
	j.cuts(at)
}

func (j *judge) cuts(at time.Time) {
	j.passes(at)
	j.notes(at, "the connection is gone")
	j.link++
	j.cut = append(j.cut, slices.DeleteFunc(j.out, func(o *outgoing) bool { return o.ended })...)
	j.linked, j.out = false, nil
	j.beatBy, j.renewBy = time.Time{}, time.Time{}
	j.lookWaits, j.lookDue = false, time.Time{}
	clear(j.calls)
	j.weighsMail(at)
}

func (j *judge) connects(at time.Time) {
	if j.leaves != nil {
		j.leaves.connects(at)
	}
	at = j.moment(at)
	j.cuts(at)
	j.causes, j.outsideAt = append(j.causes, at), at
	j.notes(at, "a new connection")
	j.linked, j.linkedAt, j.moved, j.quiet, j.pendTries = true, at, at, at, 0
	for verb := range j.tried {
		j.tried[verb] = at
	}
	if till := latest(at, 4); !j.pendsDue.IsZero() && till.After(j.pendsDue) {
		j.pendsDue = till
	}
	if !j.releaseBy.IsZero() {
		j.releaseBy = at.Add(releaseIsDue)
	}
	if j.isBack {
		j.backBy = at.Add(2*placeLasts + judgedSlack)
	}
	if !j.restoredBy.IsZero() {
		j.restoredBy = at.Add(releaseIsDue)
	}
	if till := at.Add(placeLasts + judgedSlack); !j.againBy.IsZero() && till.After(j.againBy) {
		j.againBy = till
	}
	j.mayLook, j.anew = true, true
	j.weighsMail(at)
}

func (j *judge) changesRights(at time.Time) {
	if j.leaves != nil {
		j.leaves.changesRights(at)
	}
	at = j.moment(at)
	j.cuts(at)
	j.notes(at, "the rights change")
	j.replaced, j.barred, j.rightsAt = append(j.replaced, j.link-1), false, at
	if j.outside != nil {
		j.outside.rights++
	}
	j.weighs(at)
	j.mayLook, j.anew, j.isBack = true, true, j.isBack || j.last == hearsNotAllowed
}

// hostHas says that the host has a message open or owes a receipt, and until when a release waits for that.
func (j *judge) hostHas(isBusy bool, by time.Time) {
	if j.leaves != nil {
		j.leaves.hostHas(isBusy, by)
	}
	j.isBusy, j.busyBy = isBusy, by
}

func (j *judge) beats(at time.Time) {
	if j.leaves != nil {
		j.leaves.beats(at)
	}
	at = j.moment(at)
	j.passes(at)
	j.notes(at, "a heartbeat")
	j.beatAt = at
	// The twelve minutes of a claim or of new rights end only with the answer to a call that went out after them.
	lasts := func(from time.Time, verb string) bool {
		return !from.IsZero() && j.settled[verb].Before(from.Add(lateLasts))
	}
	isFresh := at.Sub(j.told) < placeLasts || j.isOpen(native.RoleCallVerbRead)
	if j.restoredWaits(at) && !isFresh && at.Sub(j.newest[native.RoleCallVerbRead]) > looksLast {
		j.lookBy = at.Add(placeLasts + judgedSlack)
	}
	isWaiting := j.wants() && !j.barred && at.Add(placeLasts).Before(j.waits[native.RoleCallVerbClaim])
	switch {
	case j.ending || !j.linked:
	case (isWaiting || j.owesLook) && !isFresh:
		j.beatBy = at.Add(placeLasts + judgedSlack)
	case j.lives() && j.wants() && !j.barred && lasts(j.rightsAt, native.RoleCallVerbClaim) && !j.isOpen(native.RoleCallVerbRelease):
		if !j.isOpen(native.RoleCallVerbClaim) {
			j.renewBy = at.Add(placeLasts + judgedSlack)
		}
		j.isRenewalOwed = true
	case lasts(j.newest[native.RoleCallVerbClaim], native.RoleCallVerbRead) && !isFresh && !(j.wish.open && j.wish.byForce):
		if j.beatBy = at.Add(placeLasts + judgedSlack); j.unsentLook.After(j.beatBy) {
			j.beatBy = j.unsentLook
		}
	}
}

func (j *judge) isBeat(at time.Time) bool {
	return !j.beatAt.IsZero() && at.Sub(j.beatAt) < 2*placeLasts
}

func (j *judge) finishes(at time.Time, within time.Duration) {
	if j.leaves != nil {
		j.leaves.finishes(at, within)
	}
	at = j.moment(at)
	j.passes(at)
	j.notes(at, "the program ends within %s", within)
	j.ending = true
	j.endsClean = within >= endIsWhole && j.linked && !j.barred && !j.late[native.RoleCallVerbRead].After(at) && !j.late[native.RoleCallVerbRelease].After(at.Add(within/2))
}

// moment gives each event a time of its own, so that two in one moment keep their order: the later question is the one
// that went out later, also where the clock says the same.
func (j *judge) moment(at time.Time) time.Time {
	j.events++
	return at.Add(time.Duration(j.events))
}

func (j *judge) passes(at time.Time) {
	j.steps++
	if j.outside != nil && j.linked && !j.ending {
		j.fails(at, j.outside.passes(at))
	}
	if at.Sub(j.newest[native.RoleCallVerbRelease]) >= lateLasts {
		j.silent = 0
	}
	j.judgesMail(at)
	if w := &j.wish; w.open && w.looksFirst && at.After(w.lookBy) {
		w.open, w.looksFirst, w.owesLost = false, false, true
		j.sees("nobody says within five seconds who has the role, and the wish ends with that")
		j.weighs(at)
	}
	if (j.isSpared && j.silentIn == j.restored || j.silentIn < j.top) && j.isReleaseLate(at) {
		j.silent = 0
	}
	if !j.lookBy.IsZero() && at.After(j.lookBy) {
		if j.isUnseen, j.lookBy = true, (time.Time{}); j.needs {
			longest := againPause(max(j.againTries, j.againMost))
			j.leftOutBy = at.Add(longest + longest/4 + placeLasts + judgedSlack)
		}
	}
	if j.leftOutBy.IsZero() || !j.needs || !j.linked || j.ending {
		j.leftOutBy = time.Time{}
	} else if at.After(j.leftOutBy) && !j.claimWaits(at) && at.After(j.late[native.RoleCallVerbRead].Add(2*placeLasts)) {
		j.faults(at, "a release waits, and at a heartbeat neither a look nor the claim that it holds back goes")
	}
	isReleasing := j.restoredWaits(at) || j.isOpen(native.RoleCallVerbRelease)
	if till := at.Add(placeLasts + judgedSlack); (isReleasing || !j.restoredBy.IsZero()) && !j.lookDue.IsZero() && till.After(j.lookDue) {
		j.lookDue = till
	}
	isHeldBack := isReleasing || j.release != nil && j.release.waited && j.release.epoch == j.restored && at.Before(j.late[native.RoleCallVerbRead]) && at.Before(j.late[native.RoleCallVerbRelease]) || j.isOpen(native.RoleCallVerbClaim) || j.claimWaits(at)
	if till := at.Add(placeLasts + judgedSlack); isHeldBack && !j.pendsDue.IsZero() && till.After(j.pendsDue) {
		j.pendsDue = till
	}
	if till := at.Add(judgedSlack); isHeldBack && !j.againBy.IsZero() && till.After(j.againBy) {
		j.againBy = till
	}
	if till := at.Add(placeLasts + 2*judgedSlack); isHeldBack && !j.backBy.IsZero() && till.After(j.backBy) {
		j.backBy = till
	}
	if till := at.Add(placeLasts + judgedSlack); j.barred && !j.againBy.IsZero() && till.After(j.againBy) {
		j.againBy = till
	}
	if till := at.Add(placeLasts + judgedSlack); j.wish.open && j.wish.byForce && !j.pendsDue.IsZero() && till.After(j.pendsDue) {
		j.pendsDue = till
	}
	switch till := at.Add(placeLasts + judgedSlack); {
	case !j.lives() || !j.wants() || j.barred || !j.linked:
		j.lookBack = time.Time{}
	case !j.lookBack.IsZero() && (isReleasing || j.isOpen(native.RoleCallVerbClaim)) && till.After(j.lookBack):
		j.lookBack = till
	}
	if till := at.Add(placeLasts + judgedSlack); j.barred && j.wish.open && j.isOpen(native.RoleCallVerbClaim) && !j.releaseBy.IsZero() && till.After(j.releaseBy) {
		j.releaseBy = till
	}
	releaseBy := j.late[native.RoleCallVerbRelease].Add(releaseIsDue)
	isBlind := j.wish.hard != nil && j.wish.hard.ifEpoch == nil && !j.wish.hard.answered
	switch {
	case j.ending:
	case !j.wordBy.IsZero() && at.After(j.wordBy) && !j.asksAfterForce(at):
		j.faults(at, "the host has not heard what the library knows of the holder, and five seconds are over")
	case !j.linked:
	case !j.lookDue.IsZero() && j.wish.open && j.wish.byForce && at.After(j.lookDue):
		j.faults(at, "a look waits out its pause, although the library has learned something new")
	case !j.beatBy.IsZero() && at.After(j.beatBy) && at.After(j.late[native.RoleCallVerbRead].Add(placeLasts)):
		j.faults(at, "a heartbeat passes without a look, although a claim of the last twelve minutes can still arrive")
	case !j.lookBack.IsZero() && at.After(j.lookBack) && at.After(j.late[native.RoleCallVerbRead].Add(2*placeLasts)):
		j.faults(at, "a look has no answer, and it does not go again for longer than its pause")
	case !j.renewBy.IsZero() && j.lives() && at.After(j.renewBy) && !isHeldBack && !j.again:
		j.faults(at, "a heartbeat passes after new rights, and no claim says where to push")
	case j.lives() && j.wants() && !j.doubtBy.IsZero() && at.After(j.doubtBy) && !isHeldBack && !(j.again && !at.After(j.againBy)):
		j.faults(at, "a later look names a lower epoch than the session's own, and no claim asks whether the hold still stands")
	case !j.releaseBy.IsZero() && at.After(j.releaseBy) && at.After(releaseBy):
		j.faults(at, "the library knows that the session holds a role that the host does not want, and does not release it")
	case !j.restoredBy.IsZero() && at.After(j.restoredBy) && at.After(releaseBy):
		j.faults(at, "the service still has an epoch for this session that is over, and the library does not release it")
	case j.wants() && !(j.wish.open && j.wish.byForce) && (j.wish.open && !j.wish.heldByLook || !j.lives()) && !j.isSibling(j.who) && j.last != hearsPending && !j.againBy.IsZero() && at.After(j.againBy) && !isHeldBack:
		j.faults(at, "the leases are lost, and the claim after that is late")
	case !j.backBy.IsZero() && !j.barred && j.last == hearsNotAllowed && j.wants() && !j.lives() && !isHeldBack && at.After(j.backBy):
		j.faults(at, "new rights have come after a not_allowed, and no claim goes under them")
	case j.isOpen(native.RoleCallVerbRelease) && j.isReleaseLate(at):
		j.faults(at, "a release has no answer, and it does not go again for longer than its pause")
	case j.needs && !j.pendsDue.IsZero() && at.After(j.pendsDue) && !isHeldBack:
		j.faults(at, "a role is pending, and no claim goes for longer than its pause")
	case j.wish.open && j.wish.byForce && (j.wish.hard == nil || isBlind) && !j.wish.heldByLook && !j.wish.passedOver && !j.barred && !isReleasing && j.restoredBy.IsZero() && at.After(latest(j.moved, max(j.unheard[native.RoleCallVerbRead], j.looksMost, j.unsentClaims))) && !j.claimWaits(at):
		j.faults(at, "a claim by force waits for a look, and none goes for longer than its pause")
	case j.needs && !isBlind && at.After(latest(j.moved, j.unheard[native.RoleCallVerbClaim])) && j.hasClaimOut() && !isReleasing && !j.claimWaits(at) && !(j.again && !at.After(j.againBy)) && at.After(j.pacedUntil()) && at.After(j.pendsDue) && at.After(j.endedAt.Add(placeLasts+judgedSlack)):
		j.faults(at, "a claim has no answer, and it does not go again for longer than its pause")
	case isReleasing:
		j.moved, j.quiet = at, at
	case j.needs && !j.heardStill && at.After(j.quiet.Add(stillIsDue)):
		j.faults(at, "the role stands still for two minutes, and the host does not hear of it")
	case j.needs && at.After(j.moved.Add(claimIsDue)) && !j.claimWaits(at):
		j.faults(at, "the host waits for the role, and nothing has gone for it for longer than any pause")
	}
}

// isUnsent tells of a call that could not be sent: it was due, and it comes again after its pause.
func (j *judge) isUnsent(at time.Time, call roleCall) {
	if j.leaves != nil {
		j.leaves.isUnsent(at, call)
	}
	at = j.moment(at)
	c := &outgoing{roleCall: call, at: at, link: j.link, wish: j.wish.number, isUnsent: true}
	c.first = j.since(at, c)
	j.moved, j.cut = at, append(j.cut, c)
	j.tries(call.verb, at)
	if till := latest(at, 4); !j.pendsDue.IsZero() && till.After(j.pendsDue) {
		j.pendsDue = till
	}
	switch call.verb {
	case native.RoleCallVerbClaim:
		j.unsentTill = at.Add(repeatIsDue)
		j.unsentClaims++
		// The look before a claim by force is too old for the claim's next try, so one more goes after the first pause.
		j.sameLooks = 1
	case native.RoleCallVerbRead:
		j.unsentLook = at.Add(repeatIsDue)
		j.looksMost++
		if j.lookTries++; !j.lookBack.IsZero() {
			j.lookBack = latest(at, j.lookTries)
		}
	}
	for _, by := range []*time.Time{&j.releaseBy, &j.restoredBy, &j.againBy, &j.lookDue, &j.beatBy, &j.renewBy, &j.backBy} {
		if till := at.Add(repeatIsDue + placeLasts); !by.IsZero() && till.After(*by) {
			*by = till
		}
	}
}

// latest is when the next call of a kind goes at the latest, after so many without an answer or with nothing new: the
// pause of rule 5 with its random part, and five seconds for a call that has the place.
func latest(from time.Time, tries int) time.Time {
	pause := 30 * time.Second
	if tries < 4 {
		pause = placeLasts << max(0, tries-1) * 5 / 4
	}
	return from.Add(pause + placeLasts + judgedSlack)
}

func (j *judge) tries(verb string, at time.Time) {
	j.unheard[verb]++
	j.tried[verb] = at
}

func (j *judge) isOpen(verb string) bool {
	if verb == native.RoleCallVerbRelease {
		return j.silent > 0 && !(j.isReplaced && j.silentIn == j.restored) && (j.silentIn == j.top && !j.over || j.silentIn == j.restored && (!j.lives() || j.top == j.restored))
	}
	return slices.ContainsFunc(j.out, func(o *outgoing) bool { return o.verb == verb && !o.ended })
}

// asksAfterForce says whether the library still finds out how a claim by force without an answer has ended: only a look
// from after it says who has the role, and those go on with their pauses or have to wait.
func (j *judge) asksAfterForce(at time.Time) bool {
	verb, hard := native.RoleCallVerbRead, j.wish.hard
	return hard != nil && !hard.answered && j.asked.Before(hard.at.Add(settlesAfter)) &&
		(!at.After(j.late[verb].Add(2*placeLasts)) || !at.After(latest(j.tried[verb], j.unheard[verb])))
}

func (j *judge) isReleaseLate(at time.Time) bool {
	verb := native.RoleCallVerbRelease
	if j.isBusy && !at.After(j.busyBy.Add(judgedSlack)) {
		return false
	}
	return at.After(latest(j.tried[verb], j.unheard[verb])) && at.After(j.late[verb].Add(2*placeLasts))
}

func (j *judge) hasClaimOut() bool {
	return slices.ContainsFunc(j.out, func(o *outgoing) bool {
		return o.verb == native.RoleCallVerbClaim && !o.ended && (o.wish == j.wish.number || o.renews) && !(o.renews && j.wish.open && j.wish.byForce)
	})
}

// restoredWaits says whether a library may leave the claim out, since the release of a lease that the service still names
// as this process's own has to wait.
func (j *judge) restoredWaits(at time.Time) bool {
	return j.release != nil && j.release.waited && j.release.epoch == j.restored && !j.isReplaced && !j.isUnseen && !at.After(j.late[native.RoleCallVerbRelease])
}

func (j *judge) claimWaits(at time.Time) bool {
	till := j.late[native.RoleCallVerbClaim]
	if look := j.late[native.RoleCallVerbRead]; j.wish.open && (j.wish.byForce || j.wish.looksFirst) && look.After(till) {
		till = look
	}
	return !at.After(till.Add(2*placeLasts + judgedSlack))
}

func (j *judge) weighs(at time.Time) {
	j.weighsMail(at)
	w, wants := &j.wish, j.wants()
	believes := j.last == hearsHeld && !j.lives()
	owed := j.named && !w.open && (w.pends || w.owesLost && len(w.lostTo) == 0 || w.owes != notNamed && w.owes == j.who && !j.hasHeardLostTo(w.owes))
	unheard := j.lives() && wants && !j.barred && !j.mustAsk && j.last != hearsHeld && !j.released
	isRenamed := j.named && !w.open && j.last == hearsLost && j.loser != notNamed && j.loser != j.who && j.isOther(j.who) && !j.isSibling(j.who) && j.who != somebodyHas
	switch isDue := believes && (j.who != nobodyHas || j.gone && !j.returned && (!w.open || j.dropped)) || owed || unheard || isRenamed; {
	case !isDue:
		j.wordBy = time.Time{}
	case j.wordBy.IsZero():
		if j.wordBy = at.Add(wordIsDue); owed && w.owesBy.After(j.wordBy) {
			j.wordBy = w.owesBy
		}
	}
	switch isDue := j.lives() && (!wants || j.barred); {
	case !isDue:
		j.releaseBy = time.Time{}
	case j.releaseBy.IsZero():
		j.releaseBy = at.Add(releaseIsDue)
	}
	needs := wants && !j.barred && (believes || w.open && !w.heldByLook && !(w.isMet && j.lives()) && !w.passedOver || j.last == hearsPending || j.last == hearsNotAllowed)
	if needs && !j.needs {
		j.moved, j.quiet = at, at
	}
	j.needs = needs
}

func (j *judge) goes(at time.Time, call roleCall) *outgoing {
	given := at
	at = j.moment(at)
	j.passes(at)
	c := &outgoing{roleCall: call, at: at, link: j.link, wish: j.wish.number, knew: j.top, own: j.own, over: j.over, who: j.who, whoIn: j.whoEpoch}
	if j.leaves != nil {
		c.leaves = j.leaves.goes(given, call)
	}
	if j.ending {
		j.notes(at, "a %s goes under %d", call.verb, call.epoch)
		if call.verb == native.RoleCallVerbRelease && j.wants() && !j.barred && j.last != hearsNotAllowed && (call.epoch > j.top || call.epoch == j.top && !j.over) {
			j.faults(at, "the program ends, and the library releases a role that the host still wants")
		}
		if call.verb == native.RoleCallVerbClaim {
			j.faults(at, "a claim goes after the program has begun to end")
		}
		return c
	}
	if slices.Contains(judgedOnWho, call.verb) {
		j.takesPlace(at, c)
		j.leavesTimeFor(c)
		j.newest[c.verb] = at
		j.tries(c.verb, at)
		if j.rests {
			j.quiet, j.rests = at, false
		}
		j.countsCalls(at, c)
	}
	if j.outside != nil {
		j.fails(at, j.outside.goes(c))
	}
	switch call.verb {
	case native.RoleCallVerbClaim:
		j.claims++
		j.isDoubted = !j.doubtBy.IsZero()
		c.isDue, j.isRenewalOwed, j.unsentClaims = !j.renewBy.IsZero() || j.isRenewalOwed, false, 0
		c.number, j.moved, j.doubtBy, j.beatBy, j.renewBy, j.leftOutBy = j.claims, at, time.Time{}, time.Time{}, time.Time{}, time.Time{}
		j.notes(at, "claim %d goes, %s", c.number, claimText(call))
		if j.isSibling(j.who) {
			j.sees("a claim goes, " + map[bool]string{false: "softly", true: "by force"}[c.isHard] + ", and another process of the session is known to have the role")
		}
		c.onBeat = j.isBeat(at)
		if isRenewal := c.onBeat && j.lives() && j.last == hearsHeld; isRenewal {
			j.beatAt = time.Time{}
		} else {
			if last, r := j.lastClaim, j.release; last != nil && !last.isMet && r != nil && r.epoch == j.restored && (!r.answered || r.waited) {
				c.isRipe = series{last: last, tries: max(1, last.tries)}.isOver(at)
			}
			// A claim that follows a lost lease is a call of its own, and no further try of the one before.
			if j.again || j.lastClaim != nil && j.callsAt.After(j.lastClaim.at) {
				delete(j.calls, c.verb)
			}
			j.repeats(at, c, c.verb)
		}
		j.claimGoes(at, c)
		j.lastClaim = c
		j.wish.claims++
	case native.RoleCallVerbRead:
		if j.lookTries++; j.lives() && j.wants() && !j.barred {
			j.lookBack = latest(at, j.lookTries)
		}
		j.beatBy, j.lookBy, j.leftOutBy, j.owesLook = time.Time{}, time.Time{}, time.Time{}, false
		j.notes(at, "a look goes")
		if at.Before(j.waits[native.RoleCallVerbClaim]) {
			j.sees("a look goes while a claim waits")
		}
		if j.looksAgain(at, c); j.wish.byForce && j.wish.open {
			j.moved = at
		}
	default:
		j.notes(at, "a %s goes under %d", call.verb, call.epoch)
		isRelease := call.verb == native.RoleCallVerbRelease
		isRestored := isRelease && call.epoch == j.restored && (j.mayRestore || c.isAgain || j.release != nil && j.release.epoch == call.epoch && !j.release.answered)
		isGivenUp := isRelease && j.mayGiveUp && call.epoch == j.top
		j.mayGiveUp = j.mayGiveUp && !isGivenUp
		if (call.epoch < j.top || call.epoch == j.top && j.over) && !isRestored && !isGivenUp && !(isRelease && c.isAgain) {
			j.faults(at, "a "+call.verb+" goes under an epoch that is over")
		}
		if isRestored {
			j.restoredBy = time.Time{}
		}
		if isRelease {
			busyBy := j.busyBy
			if till := j.learnedAt.Add(owedLasts); j.learnedAt.After(j.wish.at) && till.After(busyBy) && j.linkedAt.Before(j.learnedAt) {
				busyBy = till
			}
			if j.isBusy && !j.isLetGo && at.Before(busyBy.Add(-judgedSlack)) && call.epoch == j.top && !j.over && !j.wants() && !j.barred {
				j.faults(at, "a release goes although the host has a message open or owes its receipt")
			}
			j.isLetGo = true
			j.mayLook = j.mayLook || j.wish.saysNobody != nil && j.wish.hard == nil
			if j.release = c; j.silentIn != c.epoch {
				j.silent, j.silentIn = 0, c.epoch
			}
			j.silent++
		}
		if isRestored && j.mayRestore {
			j.mayRestore = false
			delete(j.calls, call.verb)
		}
		if isRelease || call.verb == native.RoleCallVerbCatchup {
			j.repeats(at, c, c.verb)
		}
		if call.verb == native.RoleCallVerbCatchup {
			j.countsCalls(at, c)
		}
		if isRelease {
			if !j.releaseBy.IsZero() {
				j.releaseBy = at.Add(releaseIsDue)
			}
			back := call.mode == native.RoleReleaseModeHandBack
			if call.mode != "" && !j.named && !j.barred && j.word != "" && back != (j.word == saysBack) {
				j.faults(at, "a release goes by another word than the host's last")
			}
			j.released = j.released || call.epoch == j.top
			if j.wants() && !j.barred && j.lives() && j.last == hearsHeld && call.epoch == j.top {
				j.faults(at, "the library releases a role that the host wants and believes to hold")
			}
		}
	}
	if slices.Contains(judgedOnWho, call.verb) {
		j.calledAt = j.steps
	}
	return c
}

func (j *judge) looksAgain(at time.Time, c *outgoing) {
	w, main, beat, of := &j.wish, j.calls[c.verb], j.calls[beatLook], c.verb
	j.lookDue = time.Time{}
	j.looksMost++
	// While a release has no answer the claim by force waits and asks nothing, so a heartbeat's look goes for itself.
	if j.isBeat(at) && !j.asksWho && !(w.open && w.byForce && !w.heldByLook && !j.isOpen(native.RoleCallVerbRelease) && !j.restoredWaits(at)) {
		j.beatAt, j.calls[beatLook] = time.Time{}, series{c, 1, false}
		return
	}
	isAnswered := func(s series) bool { return s.last == nil || s.last.answered && !s.last.waited }
	if j.barred && !j.asksWho && !j.mayLook && !(w.open && w.byForce) && main.last != nil && isAnswered(main) && isAnswered(beat) {
		j.faults(at, "the rights are refused, and a look goes although the one for that has been answered")
	}
	switch last := main.last; {
	case last == nil || j.mayLook || j.asksWho:
		delete(j.calls, beatLook)
		j.calls[c.verb] = series{c, 1, j.asksWho}
		j.mayLook, j.asksWho = false, false
		j.lookWaits, j.lookDue, j.newestLook, j.lookedAt, j.sameLooks = false, time.Time{}, at, j.steps, 1
		return
	case j.isBeat(at):
		j.beatAt, j.newestLook, j.besideForce = time.Time{}, at, c
		j.lookWaits, j.lookDue = false, time.Time{}
		return
	case beat.isOver(at) && !main.isOver(at), beat.last != nil && beat.last.waited && beat.last.at.After(last.at):
		of = beatLook
	case j.besideForce != nil && j.besideForce.waited && j.besideForce.at.After(last.at):
	case w.open && w.byForce && j.again && !at.Before(j.againFrom.Add(againPause(j.againTries)-judgedSlack)):
	case last.answered && !last.waited && j.newsAt < j.lookedAt && at.Sub(last.at) < min(placeLasts<<(max(1, j.sameLooks)-1), 24*time.Second)-judgedSlack:
		j.faults(at, "a look goes again without a pause, and the library has learned nothing since the last one went out")
	}
	if j.sameLooks = min(j.sameLooks+1, 4); main.last.waited {
		j.sameLooks = 1
	}
	if j.newsAt >= j.lookedAt {
		j.sameLooks = 1
	}
	j.lookWaits, j.lookDue, j.newestLook, j.lookedAt = false, time.Time{}, at, j.steps
	j.repeats(at, c, of)
}

func (s series) isOver(at time.Time) bool {
	return s.last != nil && !s.last.answered && !at.Before(s.last.at.Add(min(placeLasts<<min(s.tries-1, 3), 24*time.Second)-judgedSlack))
}

func (j *judge) repeats(at time.Time, c *outgoing, of string) {
	before, tries := j.calls[of], 1
	if last := before.last; last != nil && !last.answered && !last.ended && last.epoch == c.epoch && (last.wish == c.wish || last.renews && c.renews) && last.isHard == c.isHard && sameEpoch(last.ifEpoch, c.ifEpoch) {
		if tries = before.tries + 1; !before.isOver(at) {
			j.faults(at, "a "+c.verb+" goes again before its pause is over, and the one before has no answer")
		}
		if before.isOnce {
			tries = 1
		}
	}
	c.tries = tries
	j.calls[of] = series{c, tries, false}
}

func (j *judge) learns(at time.Time) {
	j.newsAt = j.steps
	if w := &j.wish; !j.lookWaits || !w.open || !w.byForce {
		return
	}
	j.lookDue = at
	for _, o := range j.out {
		till := o.place.Add(placeLasts)
		if o.verb == native.RoleCallVerbRead {
			till = o.at.Add(30 * time.Second)
		}
		if !o.ended && !o.answered && till.After(j.lookDue) {
			j.lookDue = till
		}
	}
	for _, verb := range []string{native.RoleCallVerbRead, native.RoleCallVerbClaim} {
		if till := j.late[verb]; till.After(j.lookDue) {
			j.lookDue = till
		}
	}
	j.lookDue = j.lookDue.Add(judgedSlack)
	j.sees("news comes while a look before a claim by force waits out its pause")
}

func claimText(c roleCall) string {
	switch {
	case !c.isHard:
		return "softly"
	case c.ifEpoch == nil:
		return "by force and without an epoch"
	}
	return fmt.Sprintf("by force if the epoch is %d", *c.ifEpoch)
}

func (j *judge) countsCalls(at time.Time, c *outgoing) {
	isOld := func(then time.Time) bool { return at.Sub(then) > time.Minute }
	j.causes, j.sent[c.verb] = slices.DeleteFunc(j.causes, isOld), append(slices.DeleteFunc(j.sent[c.verb], isOld), at)
	all, last := len(j.sent[c.verb]), 0
	for _, sent := range j.sent[c.verb] {
		if at.Sub(sent) <= 10*time.Second {
			last++
		}
	}
	for _, cause := range j.causes {
		if at.Sub(cause) <= 10*time.Second {
			last--
		}
	}
	if all > mostInAMinute+len(j.causes) || c.verb != native.RoleCallVerbCatchup && last > mostInTenSecs {
		j.faults(at, "a "+c.verb+" goes round without a pause")
	}
	if most := mostInLong[c.verb]; most > 0 && at.Sub(j.outsideAt) > pausesGrow {
		isPast := func(then time.Time) bool { return at.Sub(then) > longLasts || then.Before(j.outsideAt) }
		if j.long[c.verb] = append(slices.DeleteFunc(j.long[c.verb], isPast), at); len(j.long[c.verb]) > most {
			j.faults(at, "a "+c.verb+" goes too often for ten minutes")
		}
	}
	if at.Before(j.waits[c.verb].Add(-judgedSlack)) {
		j.faults(at, "a "+c.verb+" goes before the time that the service has named for it")
	}
}

func (j *judge) takesPlace(at time.Time, c *outgoing) {
	w, isClaim := &j.wish, c.verb == native.RoleCallVerbClaim
	c.isFree = c.verb == native.RoleCallVerbRead && (j.asksWho || slices.ContainsFunc(slices.Concat(j.cut, j.out), func(o *outgoing) bool { return o.isFree && c.goesOnFrom(o) }))
	c.renews = isClaim && !c.isHard && j.lives() && j.last == hearsHeld && !(w.open && !w.byForce && !w.heldByLook)
	c.first = j.since(at, c)
	if isClaim && j.isOpen(native.RoleCallVerbRelease) && j.silentIn >= j.top {
		j.faults(at, "a claim goes while a release has no answer")
	}
	for _, o := range j.out {
		switch age := at.Sub(o.first); {
		case o.ended:
		case o.verb == native.RoleCallVerbRelease && o.epoch < j.top && o.epoch != j.restored:
			j.sees("a call goes beside the release of an epoch before the present one")
		case c.goesOnFrom(o) || c.isAgain:
		case c.isFree || c.verb == native.RoleCallVerbRead && o.verb == c.verb:
		case age < placeLasts-judgedSlack:
			j.faults(at, "a "+c.verb+" goes beside another call on who has the role, before its five seconds are over")
		}
	}
	j.out = append(slices.DeleteFunc(j.out, func(o *outgoing) bool { return o.ended && !j.isOutStill(o) }), c)
}

// isOutStill holds for a try that has had no answer, although another one of the same call has had one: any try of a
// release, and a try of a claim that went after the one that was answered.
func (j *judge) isOutStill(c *outgoing) bool {
	return !c.answered && (c.verb == native.RoleCallVerbRelease || c.verb == native.RoleCallVerbClaim && c.number > j.lastAnswered)
}

func (c *outgoing) goesOnFrom(o *outgoing) bool {
	return o.verb == c.verb && o.epoch == c.epoch && (o.wish == c.wish || c.verb != native.RoleCallVerbClaim || o.renews && c.renews)
}

func (j *judge) since(at time.Time, c *outgoing) time.Time {
	c.place = at
	for _, o := range slices.Concat(j.cut, j.out) {
		c.isAgain = c.isAgain || c.goesOnFrom(o) && c.verb == native.RoleCallVerbRelease && c.epoch == j.restored
		if c.goesOnFrom(o) && (!o.ended || o.waited || j.isOutStill(o)) {
			if c.isAgain = true; !o.waited && !o.isUnsent && !c.isFree && o.link == c.link && o.wish == c.wish && o.place.Before(c.place) {
				c.place = o.place
			}
			if o.first.Before(at) {
				at = o.first
			}
		}
	}
	j.cut = slices.DeleteFunc(j.cut, c.goesOnFrom)
	j.cut = j.cut[max(0, len(j.cut)-16):]
	return at
}

func (j *judge) endsCall(c *outgoing, isWhole bool) {
	for _, o := range j.out {
		if o == c || isWhole && o.verb == c.verb && (!o.at.After(c.at) || c.verb == native.RoleCallVerbRelease || o.wish == c.wish && o.isHard == c.isHard) {
			o.ended = true
		}
	}
}

func (j *judge) claimGoes(at time.Time, c *outgoing) {
	w := &j.wish
	isOfWish := c.isHard || !(w.open && w.byForce && c.renews)
	isFirst := isOfWish && j.claimedFor != c.wish && w.open && !w.heldByLook
	if !c.isHard && w.open && w.byForce && !(c.renews && !w.heldByLook) {
		w.isBlind = w.hard != nil && w.named == nil && !w.heldByLook
		w.open, w.byForce = !(w.heldByLook && j.last == hearsHeld), false
	}
	isIdle := j.lives() && j.last == hearsHeld && !(w.open && !w.heldByLook) && !j.settled[c.verb].Before(j.linkedAt) && !j.isShown && j.doubtBy.IsZero() && !j.isDoubted && !c.onBeat && !c.isDue && !c.isAgain
	isEarly := (j.again || j.counts && !j.lives()) && !c.isRipe && !j.anew && !isFirst && !j.isShown && at.Before(j.againFrom.Add(againPause(j.againTries)-judgedSlack))
	isOfDoubt := j.isDoubted && !c.isHard && !isFirst && !j.anew && !j.isShown && !j.again && !c.isDue && !c.isAgain
	doubtFrom := j.doubtFrom
	if !j.againFrom.IsZero() && j.againFrom.Before(doubtFrom) {
		doubtFrom = j.againFrom
	}
	isRepeat := c.isHard && c.ifEpoch != nil && w.passedOver && (w.named != nil && *w.named == *c.ifEpoch || w.named == nil && slices.Contains(w.epochs, *c.ifEpoch))
	switch {
	case isRepeat:
	case j.named && j.hasHeardLoss && !w.open && !w.pends && !w.isEither:
		j.faults(at, "the host has heard that the role is lost, and the library claims it by itself")
	case !j.wants() && !w.isEither:
		j.faults(at, "a claim goes for a role that the host does not want")
	case c.isHard:
		if j.hardClaimGoes(at, c); isEarly {
			j.faults(at, "a claim follows a lost lease again without a pause")
		}
	case w.open && w.looksFirst:
		j.faults(at, "the library does not know who has the role, and claims it before it looks")
	case !w.open && j.last == hearsHeld && !j.lives() && j.gone && !j.returned && !j.isSibling(j.who):
		j.faults(at, "the library claims by itself after a loss that the host has not heard of")
	case !w.open && !w.isEither && j.isOther(j.who) && !j.isSibling(j.who) && j.last != hearsNotAllowed:
		j.faults(at, "the library claims by itself, and it knows that another session has the role")
	case !j.anew && j.claimedFor == c.wish && at.Before(j.pendsFrom.Add(againPause(j.pendTries+1)-judgedSlack)):
		j.faults(at, "a claim for a pending role goes again without a pause")
	case isIdle:
		j.faults(at, "a claim goes beside a hold, and no word of the host, no rule and no repeat asks for it")
	case isEarly:
		j.faults(at, "a claim follows a lost lease again without a pause")
	case isOfDoubt && at.Before(doubtFrom.Add(againPause(j.triesUntil(doubtFrom))-judgedSlack)):
		j.faults(at, "a claim for a hold in doubt goes again without a pause")
	}
	if (j.isSibling(j.who) || j.last == hearsPending) && !isFirst {
		isDue := j.lastClaim != nil && !at.Before(j.lastClaim.at.Add(againPause(j.pendTries+1)-judgedSlack))
		if j.pendMost++; !c.isAgain && (j.isSibling(j.who) || isDue) {
			j.pendTries, c.pends = j.pendTries+1, true
		}
	}
	j.pendsDue, j.isBack, j.backBy = time.Time{}, false, time.Time{}
	switch isRepeat := j.goesOn; {
	case isFirst:
		j.goesOn, j.isCounted = false, false
	case j.again || j.counts && !j.isAsked:
		j.againMost, j.followedAt = j.againMost+1, at
		if j.isCounted = !j.isShown; j.isCounted {
			j.againTries, j.againAt = j.againTries+1, at
		}
		j.goesOn = true
	case isOfDoubt:
		j.againTries, j.againAt, j.isCounted = j.triesUntil(j.doubtFrom)+1, at, true
		j.againMost, j.followedAt = j.againMost+1, at
	default:
		switch {
		case j.isAsked && j.isCounted && j.lastClaim != nil && j.lastClaim.wish == c.wish && j.lastClaim.link == c.link:
			j.againAt = at
		case j.isAsked && j.isCounted:
			j.isCounted = false
		case j.isAsked:
		case j.againFrom.IsZero():
			j.isCounted = false
		case at.Sub(j.againAt) >= time.Minute:
			j.againTries, j.againAt, j.isCounted = 1, at, true
		default:
			j.againTries, j.againAt, j.isCounted = j.againTries+1, at, true
		}
		if !j.againFrom.IsZero() || j.isAsked || j.lastClaim != nil && j.lastClaim.waited || j.mayCount || at.Sub(j.callsAt) < time.Minute {
			j.againMost, j.followedAt = j.againMost+1, at
		}
		j.goesOn = isRepeat || j.follows
	}
	j.again, j.anew, j.follows, j.counts, j.againBy, j.pendsFrom = false, false, false, false, time.Time{}, time.Time{}
	j.againFrom = time.Time{}
	j.isShown, j.isDoubted, j.isAsked, j.mayCount = false, false, true, false
	if isOfWish {
		j.claimedFor = c.wish
	}
}

func againPause(tries int) time.Duration {
	if tries == 0 {
		return 0
	}
	return min(placeLasts<<min(tries-1, 4), time.Minute)
}

// callsForClaim notes the first answer since the last claim after which another one counts: from it the pause runs, and by it
// the last claim is a minute old or not.
// triesUntil is how many claims count for the pause after an answer: none if the last try of the newest is a minute old.
func (j *judge) triesUntil(at time.Time) int {
	if at.Sub(j.againAt) >= time.Minute {
		return 0
	}
	return j.againTries
}

// pacedUntil is when the claim after the first such answer has to be out at the latest.
func (j *judge) pacedUntil() time.Time {
	if j.againFrom.IsZero() {
		return time.Time{}
	}
	longest := againPause(max(j.againTries, j.againMost))
	return j.againFrom.Add(longest + longest/4 + placeLasts + judgedSlack)
}

func (j *judge) callsForClaim(at time.Time) {
	j.callsAt, j.mayCount = at, true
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
	longest := againPause(max(j.againTries, j.againMost))
	if till := at.Add(longest + longest/4 + placeLasts + judgedSlack); !j.pendsDue.IsZero() && till.After(j.pendsDue) {
		j.pendsDue = till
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
	j.leavesTimeForRelease()
	for _, o := range j.out {
		j.leavesTimeFor(o)
	}
	for _, o := range j.cut {
		if o.isUnsent {
			j.leavesTimeFor(o)
		}
	}
}

// The answer to an earlier try of a release doesn't end the place of the last one.
func (j *judge) leavesTimeForRelease() {
	if last := j.release; last != nil && !last.answered && !j.againBy.IsZero() {
		if till := last.at.Add(placeLasts + judgedSlack); till.After(j.againBy) {
			j.againBy = till
		}
	}
}

func (j *judge) leavesTimeFor(o *outgoing) {
	if till := o.place.Add(placeLasts + judgedSlack); !o.ended && !j.beatBy.IsZero() && o.verb != native.RoleCallVerbRead && till.After(j.beatBy) {
		j.beatBy = till
	}
	from := o.place
	if o.verb == native.RoleCallVerbRelease {
		from = o.at
	}
	if till := from.Add(placeLasts + judgedSlack); !o.ended && o.verb != native.RoleCallVerbClaim && till.After(j.againBy) && !j.againBy.IsZero() {
		j.againBy = till
	}
}

func (j *judge) hardClaimGoes(at time.Time, c *outgoing) {
	w := &j.wish
	switch {
	case !w.open || !w.byForce:
		j.faults(at, "a claim goes by force, and no open word of the host asks for it")
	case c.ifEpoch != nil && w.named != nil && *w.named != *c.ifEpoch:
		j.faults(at, "a claim by force names another epoch than at its first try")
	case c.ifEpoch != nil && w.named == nil && !slices.Contains(w.epochs, *c.ifEpoch):
		j.faults(at, "a claim by force names an epoch that no look has given since the host asked")
	case c.ifEpoch == nil && w.saysNobody == nil && len(w.epochs) > 0:
		j.faults(at, "a claim by force names no epoch, although the look before it has given one")
	case c.ifEpoch == nil && w.saysNobody == nil:
		j.faults(at, "a claim by force names no epoch, and no look since the host's word has found nobody")
	case c.ifEpoch == nil && (at.Sub(w.saysNobodyAt) > judgedSlack || j.calledAt > w.saysNobodyIn):
		j.faults(at, "a claim by force without an epoch does not follow at once on the look that found nobody")
	}
	if c.ifEpoch != nil {
		j.lookWaits, j.lookDue = false, time.Time{}
	}
	w.named, w.hard, j.mayLook = cmp.Or(w.named, c.ifEpoch), c, true
}

// crosses says whether an answer about the holder counts beside what is known under the same epoch. The list allows two
// forms where two looks cross: this judge counts the one that is answered last, and the one beside it leaves it out
// where its question is the older one.
func (j *judge) crosses(at time.Time, c *outgoing, epoch uint64, who holderName, isLater bool) (counts bool) {
	counts = isLater
	isSame := epoch != 0 && epoch == j.namedIn
	freed := slices.IndexFunc(j.freedIn, func(f freedEpoch) bool { return f.epoch == epoch })
	if who != nobodyHas && epoch != 0 && freed >= 0 && c.verb == native.RoleCallVerbRead && c.at.Before(j.freedIn[freed].at) {
		return false
	}
	if c.verb == native.RoleCallVerbRead && isSame && who != j.who {
		switch {
		case who == nobodyHas:
			counts = !j.leavesOut || isLater
		case j.who != nobodyHas:
		case c.at.Before(j.freedAt):
			counts = false
		default:
			counts = !j.leavesOut || isLater && !c.at.Before(j.knownAt)
		}
	}
	isAgain := isSame && who == nobodyHas && j.who == nobodyHas
	if counts && (who != j.who || !isSame) || isAgain {
		if j.knownAt = at; !isAgain && who == nobodyHas {
			j.freedAt = at
			j.frees(at, epoch)
		}
	}
	return counts
}

func (j *judge) frees(at time.Time, epoch uint64) {
	if epoch != 0 && !slices.ContainsFunc(j.freedIn, func(f freedEpoch) bool { return f.epoch == epoch }) {
		j.freedIn = append(j.freedIn[max(0, len(j.freedIn)-7):], freedEpoch{epoch, at})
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
		if who == nobodyHas {
			j.frees(at, epoch)
		}
		if !c.at.Before(j.sureAt) {
			if j.doubtAt = c.at; j.doubtBy.IsZero() {
				longest := againPause(max(j.triesUntil(at), j.againMost))
				j.doubtFrom, j.doubtBy = at, at.Add(longest+longest/4+repeatIsDue+placeLasts)
			}
		}
		return
	case isBack && c.at.Before(j.refusedAt):
		return
	case isBack && who != j.this:
		if j.crosses(at, c, epoch, who, !c.at.Before(j.asked)) {
			j.who, j.asked, j.passed, j.gone, j.namedIn, j.whoEpoch = who, c.at, false, j.gone || j.isOther(who), epoch, epoch
		}
		return
	case epoch > j.top:
		j.gone, j.doubtBy = j.gone || who != j.this, time.Time{}
		j.top, j.own, j.over, j.passed, j.released, j.who, j.asked = epoch, false, false, false, false, notNamed, time.Time{}
	case epoch == 0 && c.knew != j.top, epoch != 0 && epoch < j.top, who == j.this && j.over:
		return
	case j.passed && c.verb == native.RoleCallVerbRead && c.at.Before(j.passedAt):
		return
	}
	if who == j.this && epoch != 0 && !c.at.Before(j.sureAt) {
		if j.sureAt = c.at; !c.at.Before(j.doubtAt) {
			j.doubtBy = time.Time{}
		}
	}
	isNews := c.verb == native.RoleCallVerbClaim && epoch == 0 && who != c.who && !(j.passed && c.at.Before(j.passedBy))
	if who == j.this {
		j.own, j.gone = true, false
	} else {
		j.ends(at, j.top, notNamed)
		j.gone = j.gone || who != nobodyHas
	}
	isBelow := c.verb == native.RoleCallVerbClaim && epoch == 0 && who != j.this && j.namedIn != 0 && j.namedIn < j.top
	isOutdated := c.verb == native.RoleCallVerbClaim && who == c.who && j.namedIn != 0 && c.whoIn == j.namedIn && j.who == nobodyHas && c.at.Before(j.freedAt)
	isReleased := c.verb == native.RoleCallVerbRead && who == nobodyHas && epoch != 0 && epoch == j.sameIn
	counts := !isOutdated && (isNews || isBelow || isReleased || !c.at.Before(j.asked))
	counts = j.crosses(at, c, epoch, who, counts)
	if c.verb == native.RoleCallVerbClaim && epoch == 0 && !isOutdated {
		j.refusedAt = at
	}
	if counts {
		if epoch != 0 || who != j.who {
			j.whoEpoch = epoch
		}
		j.who, j.asked, j.namedIn, j.sameIn = who, c.at, epoch, 0
		if c.verb != native.RoleCallVerbRead {
			if j.namedIn = 0; who == c.who {
				j.sameIn = c.whoIn
			}
		}
	}
	if isNews {
		j.passed, j.passedBy, j.passedAt = true, c.at, at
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

func (j *judge) answered(at time.Time, c *outgoing, raw []byte) {
	if j.leaves != nil {
		j.leaves.answered(at, c.leaves, raw)
	}
	at = j.moment(at)
	if j.outside != nil {
		j.outside.answered(at, c, raw)
	}
	if j.passes(at); c.link != j.link {
		if c.verb == native.RoleCallVerbCatchup && slices.Contains(j.replaced, c.link) {
			j.sees("a page under replaced rights is answered")
			j.mailAnswered(at, c, raw)
			j.weighs(at)
		}
		return
	}
	before, said := j.knowledge, native.RoleClaimAnswer{}
	switch c.verb {
	case native.RoleCallVerbClaim:
		if a, err := native.DecodeRoleClaimAnswer(raw); err == nil {
			c.answered, c.isOwnName = true, a.Reason == native.RoleClaimRefusalHeldByOther && j.nameOf(a.Holder, nobodyHas) == j.this
			c.isRestored = a.Result == native.RoleClaimResultHeld && (a.HolderEpoch < c.knew || a.HolderEpoch == c.knew && c.over)
			said, j.lastAnswered = a, max(j.lastAnswered, c.number)
			if a.Result == native.RoleClaimResultHeld && a.HolderEpoch == j.top {
				j.renewedAt = c.at
			}
			j.claimAnswered(at, c, a)
		}
	case native.RoleCallVerbRead:
		if a, err := native.DecodeRoleLeaseRead(raw); err == nil {
			c.answered = true
			j.lookAnswered(at, c, a)
		}
	default:
		j.mailAnswered(at, c, raw)
		c.answered = true
	}
	j.wish.looksFirst = j.wish.looksFirst && j.who == notNamed
	if c.answered && !c.waited {
		j.quiet, j.rests, j.mustAsk = at, true, j.mustAsk && j.barred
		if slices.Contains(judgedOnWho, c.verb) {
			if c.verb != native.RoleCallVerbRead || !j.leavesOut || !j.newest[c.verb].After(c.at) {
				j.lookBack = time.Time{}
				if c.verb == native.RoleCallVerbRead {
					j.lookTries = 0
				}
			}
			if j.told, j.beatBy = at, (time.Time{}); c.at.After(j.settled[c.verb]) {
				j.settled[c.verb] = c.at
			}
			if !c.at.Before(j.newest[c.verb]) {
				j.unheard[c.verb] = 0
			}
		}
	}
	if c.pends && c.answered && said.Result != native.RoleClaimResultRefused && j.isSibling(j.who) {
		j.pendTries, c.pends = max(0, j.pendTries-1), false
	}
	// Pending counts from the host's side: a look that says nobody does not end it.
	if j.isSibling(j.who) && !j.isSibling(before.who) {
		if j.last != hearsPending && (j.pendedAt.IsZero() || at.Sub(j.pendedAt) >= time.Minute) {
			j.pendTries, j.pendMost = 0, 0
		} else {
			// A wait that had begun counts for the next one as well, or not.
			j.pendMost++
			if last := j.lastClaim; last == nil || last.answered && !last.waited {
				j.pendsFrom = j.newest[native.RoleCallVerbClaim]
			}
		}
		longest := againPause(max(j.pendMost+1, j.againMost))
		j.pendsDue = at.Add(longest + longest/4 + placeLasts + judgedSlack)
	}
	switch isClaim := c.verb == native.RoleCallVerbClaim; {
	case !j.isSibling(j.who):
		j.pendsFrom, j.pendsDue = time.Time{}, time.Time{}
	case isClaim && (c.isOwnName || c.isRestored):
		j.pendsFrom, j.pendsDue = time.Time{}, time.Time{}
	case isClaim && c.answered && !c.waited && (c.number == j.claims || said.Result == native.RoleClaimResultHeld):
		if last := j.lastClaim; last == nil || last.answered && !last.waited {
			j.pendsFrom = j.newest[c.verb]
		}
		longest := againPause(max(j.pendMost+1, j.againMost))
		j.pendsDue = at.Add(longest + longest/4 + placeLasts + judgedSlack)
	}
	if c.verb == native.RoleCallVerbClaim {
		delete(j.calls, native.RoleCallVerbCatchup)
	}
	if j.lives() && j.top != j.restored {
		j.restoredBy = time.Time{}
	}
	if j.lives() && (j.top != before.top || !before.own) {
		j.learnedAt, j.isLetGo = at, false
		j.again, j.againBy, j.againFrom, j.dropped, j.returned = false, time.Time{}, time.Time{}, false, false
		j.counts, j.follows, j.isCounted = false, false, false
		j.causes = append(j.causes, at)
		j.renewBy, j.isRenewalOwed = time.Time{}, false
		delete(j.calls, native.RoleCallVerbClaim)
	}
	if j.top > before.top || j.over && !before.over || j.isOther(j.who) && j.who != before.who {
		j.learns(at)
	} else if j.who == nobodyHas && j.isOther(before.who) && !c.isDone {
		// A look that was out by then has not heard of it, so one more may go at once.
		j.newsAt = j.steps
	}
	if j.isSibling(j.who) && j.who != before.who {
		j.againTries = 0
		delete(j.calls, native.RoleCallVerbClaim)
	}
	if j.isOther(j.who) && (j.asked.Equal(c.at) || j.who != before.who) || j.over && !before.over {
		j.lossAt = at
	}
	j.givesWay(at, c)
	j.weighs(at)
}

func (j *judge) givesWay(at time.Time, by *outgoing) {
	w := &j.wish
	if !w.open || !j.isOther(j.who) {
		return
	}
	isOut := w.hard != nil && !w.hard.answered
	isLaterLook := by.verb == native.RoleCallVerbRead && w.hard != nil && !by.at.Before(w.hard.at)
	switch {
	case w.undecided:
	case !w.byForce && by.verb == native.RoleCallVerbRead && by.wish == w.number && at.Before(j.waits[native.RoleCallVerbClaim]):
		j.sees("a look names a holder while the host's soft claim waits for a named time")
	case w.isBlind && by.verb == native.RoleCallVerbRead:
		j.sees("a look names a holder while the soft claim after a claim by force without an epoch has no answer")
	case w.byForce && w.named == nil && w.saysNobody != nil && !w.isOldNobody && (!isOut || isLaterLook):
		j.sees("a claim by force without an epoch gives way to a holder that came later")
	case w.byForce && w.named != nil && *w.named < j.top && j.top > w.epochsAt, w.byForce && w.named == nil && len(w.epochs) > 0 && w.epochs[0] < j.top && j.top > w.epochsAt:
		w.passedOver = true
		return
	default:
		return
	}
	w.open, w.byForce, w.looksFirst, w.mayTell = false, false, false, true
	if w.owesBy = at.Add(wordIsDue); w.askedBy.After(at) {
		w.owesBy = w.askedBy.Add(wordIsDue)
	}
	if j.late[native.RoleCallVerbClaim].After(at) {
		w.owesBy = j.late[native.RoleCallVerbClaim].Add(releaseIsDue)
	}
	if w.pends = j.isSibling(j.who) && j.last != hearsPending; !j.isSibling(j.who) {
		w.owes = j.who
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
		if j.isBarred(at); c.knew == j.top && j.lives() {
			j.ends(at, j.top, notNamed)
			j.mayGiveUp = true
		}
		return
	}
	if !w.askedBy.IsZero() && !c.at.Before(w.askedBy.Add(-wordIsDue)) {
		w.askedBy, w.mustAsk = time.Time{}, false
	}
	who := j.nameOf(a.Holder, nobodyHas)
	j.notes(at, "  the look: epoch %d, %s, asked at %.2f", a.HolderEpoch, who.session+" "+who.process, c.at.Sub(j.begun).Seconds())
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
		if j.sees("a look is answered after a newer one went out"); j.leavesOut && (a.HolderEpoch == 0 || a.HolderEpoch < j.top && j.who == notNamed || !countsNamedEpochs) {
			return
		}
	}
	if who == j.this && (a.HolderEpoch < c.knew || a.HolderEpoch == c.knew && c.over) && !j.lives() {
		j.restores(at, a.HolderEpoch)
	}
	if a.Result == native.LeaseResultNoLease && j.lives() && c.knew == j.top {
		j.losesLease(at)
	} else if a.Result == native.LeaseResultNoLease && c.knew == j.top {
		// A look that a later question has overtaken may be left out, so the next claim may count or not.
		if j.follows, j.callsAt, j.mayCount = true, at, true; !j.newestLook.After(c.at) && !c.at.Before(j.asked) && !(j.passed && c.at.Before(j.passedAt)) {
			j.callsForClaim(at)
		}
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
	w.heldByLook, j.isShown = w.heldByLook || isNewHold && w.open && c.wish == w.number, j.isShown || isNewHold
	if w.open && !w.byForce && c.wish == w.number && who == j.this && j.lives() && a.HolderEpoch == j.top && !j.isOpen(native.RoleCallVerbRelease) {
		w.open, w.hold = false, true
		delete(j.calls, native.RoleCallVerbClaim)
	}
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
		w.heldByLook = w.heldByLook || !j.isOpen(native.RoleCallVerbRelease)
	case who == nobodyHas && a.HolderEpoch != 0:
		if j.sees("a look before a claim by force gives the epoch of a role that nobody has"); a.Holder != nil {
			j.sees("a look before a claim by force shows a lease that this session has handed back")
		}
		w.epochs = append(w.epochs, a.HolderEpoch)
	case who == nobodyHas && j.who == nobodyHas && c.knew == j.top:
		w.saysNobody, w.saysNobodyAt, w.saysNobodyIn, w.isOldNobody = c, at, j.steps, j.newestLook.After(c.at)
		j.mayLook = j.mayLook || at.Before(j.late[native.RoleCallVerbClaim]) || slices.ContainsFunc(j.out, func(o *outgoing) bool { return !o.ended && o.verb != native.RoleCallVerbRead })
	case a.HolderEpoch != 0 && j.isOther(who) && (a.HolderEpoch >= j.top || c.knew == j.top):
		w.epochs = append(w.epochs, a.HolderEpoch)
	}
}

func (j *judge) isBarred(at time.Time) {
	j.barredAt, j.mustAsk = at, true
	isAsked := j.wish.open
	j.hasHeardLoss = j.hasHeardLoss && !isAsked
	j.wish.open, j.barred, j.asksWho = false, true, j.asksWho || !j.barred || isAsked
}

func (j *judge) restores(at time.Time, epoch uint64) {
	j.sees("the service still has an epoch for this session that is over")
	j.callsForClaim(at)
	j.counts = true
	j.tried[native.RoleCallVerbRelease] = at
	if j.silentIn == epoch && !j.isOpen(native.RoleCallVerbRelease) {
		j.silent = 0
	}
	if r := j.release; j.heardBackAt.IsZero() || j.restored != epoch || r == nil || r.epoch != epoch || r.at.Before(j.heardBackAt) || r.answered && !r.waited {
		j.heardBackAt = at
	}
	j.restoredAt, j.isReplaced, j.isSpared, j.isUnseen, j.lookBy = at, false, false, false, time.Time{}
	if j.restored, j.mayRestore, j.returned = epoch, true, j.last == hearsHeld; j.restoredBy.IsZero() {
		j.restoredBy = at.Add(releaseIsDue)
	}
}

func (j *judge) isToldToWait(at time.Time, c *outgoing, ms uint64) {
	wait := time.Duration(max(ms, 1000)) * time.Millisecond
	j.causes, j.outsideAt = append(j.causes, at), at
	j.notes(at, "  the %s: wait %s", c.verb, wait)
	if c.verb == native.RoleCallVerbClaim {
		j.pendsFrom = time.Time{}
	}
	if c.answered, c.waited, j.cut = true, true, append(j.cut, c); c.verb == native.RoleCallVerbRead {
		j.lookTries = 0
		if of := j.calls[c.verb]; !j.leavesOut && of.last != nil {
			of.tries = 1
			j.calls[c.verb] = of
		}
	}
	j.mayLook = j.mayLook || c.isHard && c.ifEpoch == nil
	j.sees("a " + c.verb + " is told to wait")
	j.endsClean = j.endsClean && c.verb == native.RoleCallVerbClaim
	if until := at.Add(wait); until.After(j.waits[c.verb]) && !j.newest[c.verb].After(c.at) {
		j.waits[c.verb] = until
	}
	if until := at.Add(min(wait+wait/4, 24*time.Hour)); until.After(j.late[c.verb]) {
		j.late[c.verb] = until
	}
	if !j.lookDue.IsZero() && c.verb == native.RoleCallVerbRead && j.late[c.verb].After(j.lookDue) {
		j.lookDue = j.late[c.verb].Add(judgedSlack)
	}
}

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
		if !isLive {
			j.callsAt, j.mayCount = at, true
		}
		if isOld := c.epoch == j.restored && c.at.Before(j.heardBackAt) && a.Result == native.RoleEndResultDone; isOld {
			if j.sees("a release from before its epoch came back is done"); !j.isOpen(native.RoleCallVerbRelease) {
				j.owesLook = true
			}
		} else if c.epoch == j.restored {
			j.restoredBy, j.owesLook = time.Time{}, false
			delete(j.calls, native.RoleCallVerbClaim)
			j.leavesTimeForRelease()
			if !j.lives() {
				j.callsForClaim(at)
				j.counts = true
			}
		}
	}
	j.notes(at, "  the %s under %d: %s", c.verb, c.epoch, a.Result)
	switch a.Result {
	case native.RoleEndResultDone:
		c.isDone = isRelease
		switch {
		case !isRelease:
		case c.epoch == j.restored && c.at.Before(j.heardBackAt):
			j.sees("a release from before its epoch came back is done, and says nothing of who has the role")
		case j.lives() && c.epoch != j.top:
			j.sees("a release of an epoch before the present hold is done")
		case c.epoch == j.top && !j.over:
			j.ends(at, c.epoch, nobodyHas)
		case c.knew != j.top:
			j.sees("the release of an epoch that a restore has brought back is done, and a higher one is known since")
		case c.at.Before(j.asked):
			j.sees("the release of an epoch that a restore has brought back is done, and a later question has been answered")
		default:
			// The service releases only the lease that it has, whatever higher epoch was known before.
			j.over, j.who, j.asked, j.passed, j.freedAt = true, nobodyHas, c.at, false, at
			j.frees(at, j.top)
			j.frees(at, c.epoch)
		}
	case native.RoleEndResultSuperseded:
		j.ends(at, c.epoch, notNamed)
		j.gone, j.asksWho, j.dropped = j.gone || c.epoch == j.top, j.asksWho || isLive, j.dropped || isLive
	case native.RoleEndResultClaimAgain:
		if j.ends(at, c.epoch, nobodyHas); isLive {
			j.losesLease(at)
		}
	case native.RoleCatchupResultNotAllowed:
		if c.link == j.link {
			j.isBarred(at)
		}
	case native.RoleCatchupResultPage:
		j.causes = append(j.causes, at)
	}
}

func (j *judge) claimAnswered(at time.Time, c *outgoing, a native.RoleClaimAnswer) {
	w := &j.wish
	isWish, isLast := c.wish == w.number && w.open && !c.renews, c.number == j.claims
	j.moved, j.goesOn = at, j.goesOn && (!isLast || a.Result == native.RoleClaimResultUnavailable)
	j.endsCall(c, isLast || a.Result == native.RoleClaimResultHeld)
	if last := j.lastClaim; last != nil && a.Result == native.RoleClaimResultHeld && (a.HolderEpoch > j.top || a.HolderEpoch == j.top && !j.over) {
		last.isMet = true
	}
	if a.Result != native.RoleClaimResultUnavailable && (isLast || a.Result == native.RoleClaimResultHeld) {
		j.isAsked = false
	}
	switch {
	case a.Result == native.RoleClaimResultUnavailable:
		j.isToldToWait(at, c, a.RetryAfterMs)
	case a.Reason == native.RoleClaimRefusalNotAllowed:
		j.notes(at, "  claim %d: not_allowed", c.number)
		j.isBarred(at)
	case a.Result == native.RoleClaimResultHeld:
		j.notes(at, "  claim %d: held %d", c.number, a.HolderEpoch)
		j.held(at, c, a.HolderEpoch, isWish, isLast)
	default:
		j.refused(at, c, a, isWish, isLast)
	}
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
		if j.lives() {
			j.callsForClaim(at)
		} else {
			j.restores(at, epoch)
			j.losesLease(at)
		}
	case isOver:
		j.sees("a claim is held under an epoch that is lost since")
		// The claim went out before that epoch was over, so the next one may count or not.
		if j.callsAt, j.mayCount = at, true; isWish {
			j.leavesOpen(at)
		}
	default:
		if !isLast {
			j.sees("an earlier try of a claim is held")
		}
		w.open, w.hold, j.barred = w.open && !isWish, w.hold || isWish, j.barred && c.at.Before(j.barredAt)
		w.isMet = w.isMet || w.open && !w.byForce
	}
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

func (j *judge) refused(at time.Time, c *outgoing, a native.RoleClaimAnswer, isWish, isLast bool) {
	who := j.nameOf(a.Holder, somebodyHas)
	j.notes(at, "  claim %d: refused, %s", c.number, who.session+" "+who.process)
	switch {
	case who == j.this || who == nobodyHas:
		if !c.at.Before(j.doubtAt) {
			j.doubtBy = time.Time{}
		}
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
	isUnplaced := c.knew != j.top && j.isOther(j.who) && who != j.who
	j.mayLook = j.mayLook || isUnplaced
	if j.names(at, c, 0, who); !isWish {
		return
	}
	if j.leavesOpen(at); isUnplaced {
		w := &j.wish
		w.askedBy, w.mayName, w.isEither = at.Add(wordIsDue), who, true
		w.mustAsk = j.isSibling(who) || j.isSibling(j.who)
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

func (j *judge) hears(at time.Time, word string, holder holderName) {
	switch word {
	case hearsHeld, hearsPending, hearsLost, hearsNotAllowed:
	case hearsStill, hearsMoves:
		if j.heardStill, j.quiet = word == hearsStill, at; j.leaves != nil {
			j.leaves.hears(at, word, holder)
		}
		return
	default:
		return
	}
	if j.leaves != nil {
		j.leaves.hears(at, word, holder)
	}
	j.notes(at, "    the host hears %s %s", word, holder.session)
	if j.ending {
		if w := &j.wish; word == hearsLost {
			j.last, w.open, w.hold, w.pends = word, false, false, false
		}
		return
	}
	if j.outside != nil {
		j.fails(at, j.outside.hears(at, word, holder))
	}
	w, wants, last := &j.wish, j.wants(), j.last
	if !j.named || !wants && word != hearsLost && word != hearsNotAllowed {
		j.faults(at, "the host hears of a role that it does not want")
	}
	if (word == hearsHeld || word == hearsPending) && word == last && j.heard == w.number {
		j.faults(at, "the host hears the same word twice, and has asked for nothing in between")
	}
	j.heard = w.number
	if word == hearsHeld || word == hearsPending {
		j.hasHeardLoss = false
	}
	switch word {
	case hearsHeld:
		if j.barred {
			j.faults(at, "the host hears that the role is held, and the service has refused the present rights")
		}
		if !j.lives() {
			j.faults(at, "the host hears that the role is held, and no answer names an epoch of this session that is not over")
		}
	case hearsPending:
		if !j.isSibling(j.who) && !j.isSibling(w.mayName) {
			j.faults(at, "the host hears that the role is pending, and no answer names another process of the session")
		}
	case hearsLost:
		isKnown := j.isOther(j.who) && j.who != somebodyHas
		endsWish := w.open || w.mayTell || w.owes != notNamed && !j.hasHeardLostTo(w.owes)
		switch {
		case w.mustAsk && at.Before(w.askedBy):
			j.faults(at, "the host hears that the role is lost, and nobody can say yet whether another process of the session has it")
		case holder != notNamed && holder == w.mayName:
		case last == hearsHeld && j.lives():
			j.faults(at, "the host hears that the role is lost, and no answer has ended the epoch")
		case !j.gone && j.freed:
			j.faults(at, "the host hears that the role is lost, and a look has only shown its own epoch as released")
		case !j.gone:
			j.faults(at, "the host hears that the role is lost, and no answer says that somebody else took it")
		case wants && j.isSibling(j.who):
			j.faults(at, "the host hears that the role is lost, and another process of the session has it")
		case isKnown && holder != notNamed && holder != j.who:
			j.faults(at, "the host hears that the role is lost to another holder than the library knows")
		case isKnown && holder == notNamed:
			j.faults(at, "the host hears that the role is lost without a name, and the library knows the holder")
		case (j.who == notNamed || j.who == nobodyHas) && holder != notNamed && holder != w.owes:
			j.faults(at, "the host hears that the role is lost to a holder whom no answer names that counts")
		case last != hearsHeld && last != hearsPending && j.lossAt.Before(w.at):
			j.faults(at, "the host hears that the role is lost, and no answer since its word says so")
		case j.hasHeardLoss && !endsWish && (holder == notNamed || j.loser == notNamed || holder == j.loser):
			j.faults(at, "the host hears once more that the role is lost, and nothing is new in it")
		}
		w.isEither, w.mayTell = w.open && w.undecided && w.claims > 0, false
		w.open = w.open && !w.heldByLook && !w.passedOver && !(w.undecided && j.who != nobodyHas)
		j.loser, w.lostTo, j.hasHeardLoss = holder, append(w.lostTo, holder), true
		if holder != notNamed && holder == w.mayName {
			j.loser, w.lostTo = j.who, append(w.lostTo, j.who)
		}
	}
	if last == hearsPending && word != hearsPending {
		j.pendedAt = at
	}
	if word == hearsPending && last != hearsPending && (j.pendedAt.IsZero() || at.Sub(j.pendedAt) >= time.Minute) {
		longest := againPause(max(1, j.againMost))
		j.pendTries, j.pendMost, j.pendsDue = 0, 0, at.Add(longest+longest/4+placeLasts+judgedSlack)
	}
	j.last, w.pends, w.hold = word, false, false
	j.weighs(at)
}

func (j *judge) fails(at time.Time, what string) {
	if what != "" && !slices.Contains(j.outside.wrong, what) {
		j.outside.wrong = append(j.outside.wrong, what)
		j.notes(at, "WRONG: %s", what)
	}
}

// standsAt asks whether the role stands as the host wants it. Every named wait has to be over, and the library must have
// had the time for its longest pauses and for a heartbeat.
func (j *judge) standsAt(at time.Time, l endLease) []string {
	if len(j.found(at)) == 0 {
		j.fails(at, j.outside.ends(l))
	}
	return j.found(at)
}

func (j *judge) atTheEnd(at time.Time, holds, isFree bool) []string {
	if len(j.found(at)) > 0 {
		return j.found(at)
	}
	if j.endsWith(at, holds, isFree); j.leaves != nil {
		j.leaves.endsWith(at, holds, isFree)
	}
	return j.found(at)
}

func (j *judge) endsWith(at time.Time, holds, isFree bool) {
	isWaiting := at.Before(j.late[native.RoleCallVerbRead].Add(2*placeLasts)) || at.Before(j.late[native.RoleCallVerbRelease].Add(2*placeLasts))
	switch w := &j.wish; {
	case isWaiting && !j.ending:
	case j.ending:
		if j.endsClean && holds && !j.wants() && j.restored == 0 {
			j.faults(at, "the program has ended, and the session still holds a role that the host does not want")
		}
	case holds && !j.wants():
		j.faults(at, "the session holds a role that the host does not want")
	case holds && j.last != hearsHeld:
		j.faults(at, "the session holds the role, and the host has last heard \""+j.last+"\"")
	case !holds && j.last == hearsHeld:
		j.faults(at, "the host believes that the role is held, and the session does not hold it")
	case !holds && j.wants() && isFree && !j.barred && j.last != hearsNotAllowed && !j.claimWaits(at):
		j.faults(at, "the host waits for a role that is free")
	case w.open && !w.heldByLook && !(w.isMet && holds) && !w.passedOver && !j.claimWaits(at) && !j.isOpen(native.RoleCallVerbClaim):
		j.faults(at, "the host asked for the role, and its claim has had no answer")
	}
}

// endLease is how the service has the role at a moment.
type endLease struct {
	who   holderName
	epoch uint64
	// Nobody has it, or its holder has handed it back.
	isFree    bool
	isAllowed bool
	// The library need not give it up: the host's last word was "hand back" when it went, or it came back after the looks were over.
	isExcepted bool
}

// outsideView says how a role has to stand by what is seen from outside alone: the host's words, the calls, their answers and
// who has had the role. It takes nothing from the judge's own knowledge, whose mistakes would hide here.
type outsideView struct {
	this holderName
	word string
	// Which word of the host it is, and whether a call for it has had an answer that ends the wish.
	words      int
	isAnswered bool
	// A look for it has named this session and process, and the host has yet to hear that.
	isShown bool
	last    string
	// The later of two moments: when the host last asked for the role, and when the service gave the answer that the last hold rests on.
	since, wonAt     time.Time
	rights, barredIn int
	isForceOver      bool
	// A call was not allowed, and none that went out under other rights has been answered since.
	mustAsk  bool
	isDenied bool
	barredAt time.Time
	// Who has the role now, whom the host has heard of since its word, and whom it has yet to hear of.
	holder, owed holderName
	told         []holderName
	owedBy       time.Time
	// Until when the service has told the host's claim to wait, and the epoch that a claim by force names.
	claimWaits, claimAt time.Time
	hardEpoch           uint64
	isHardGone          bool
	// The epoch of the hold that the host has heard of, whether a look has said that nobody has the role with a higher one, and
	// until when the host has to hear that.
	heldEpoch uint64
	isGone    bool
	lossBy    time.Time
	top       uint64
	mailEpoch uint64
	// When another holder last had the role, as far as the service tells it, and when an epoch was last superseded.
	otherAt, supersededAt time.Time
	// When each other holder last had the role, and when the service last said that nobody has it, as far as the library has heard.
	heldAt   map[string]time.Time
	nobodyAt time.Time
	isTold   bool
	wrong    []string
}

// otherHas and gives take what only the service knows: that another holder has the role now, and that it has answered a call.
func (j *judge) otherHas(at time.Time, who holderName) {
	j.outside.holder = who
	j.outside.otherAt = j.moment(at)
	j.outside.heldAt[who.session+" "+who.process] = j.outside.otherAt
}

func (j *judge) nobodyElseHas() { j.outside.holder = notNamed }

func (j *judge) gives(at time.Time, c *outgoing) { c.givenAt = j.moment(at) }

// names notes that an answer under the present rights to a call from after the host's word has named another holder, and until
// when the host has to hear that. While the host's own claim is open its answer tells it.
func (s *outsideView) names(at time.Time, c *outgoing, h *native.RoleLeaseHolder, isOpen bool) {
	s.owed, s.owedBy = notNamed, time.Time{}
	if h == nil || c.wish != s.words || c.rights != s.rights || s.mustAsk || isOpen || !s.wants() {
		return
	}
	if who := (holderName{h.Session, h.ClientInstanceID}); who != s.this && !slices.Contains(s.told, who) && !(who.session == s.this.session && s.last == hearsPending) {
		s.owed, s.owedBy = who, at.Add(wordIsDue+judgedSlack)
	}
}

func (s *outsideView) passes(at time.Time) (wrong string) {
	if !s.lossBy.IsZero() && at.After(s.lossBy) {
		if s.lossBy = (time.Time{}); s.last == hearsHeld && at.Before(s.claimWaits) {
			return "the host's claim has to wait, a look has said that its hold is over, and the host has not heard it"
		}
	}
	if s.owedBy.IsZero() || !at.After(s.owedBy) {
		return ""
	}
	if s.owedBy = (time.Time{}); s.holder != s.owed || !s.wants() {
		return ""
	}
	return "an answer has named another holder, and the host that wants the role has not heard it"
}

func (s *outsideView) claims() bool { return s.word == saysClaim || s.word == saysForce }

func (s *outsideView) wants() bool { return s.claims() && (s.last != hearsLost || !s.isAnswered) }

func (s *outsideView) says(at time.Time, word string) {
	s.told, s.owedBy, s.isDenied, s.isHardGone, s.claimWaits = nil, time.Time{}, false, false, time.Time{}
	s.since, s.word, s.isAnswered, s.isShown, s.isForceOver = at, word, false, false, false
	// An old "lost" says nothing of the new word. A hold that the host still believes in goes on.
	if s.words++; !s.claims() || s.last == hearsLost {
		s.last = ""
	}
}

func (s *outsideView) hears(at time.Time, word string, holder holderName) (wrong string) {
	switch word {
	case hearsHeld:
		if s.mustAsk {
			wrong = "the host hears held after a not_allowed, and no call under rights that allow the role has been answered"
		}
		s.isGone, s.lossBy = false, time.Time{}
		if s.last, s.isAnswered = word, s.isAnswered || s.isShown; s.wonAt.After(s.since) {
			s.since = s.wonAt
		}
	case hearsPending:
		s.told, s.owedBy = append(s.told, holder), time.Time{}
		if s.last = word; s.mustAsk {
			wrong = "the host hears pending after a not_allowed, and no call under rights that allow the role has been answered"
		}
	case hearsNotAllowed:
		s.barredIn, s.barredAt, s.isForceOver, s.mustAsk = s.rights, at, true, true
		s.isDenied, s.owedBy, s.lossBy = true, time.Time{}, time.Time{}
	case hearsLost:
		s.last, s.told, s.owedBy = word, append(s.told, holder), time.Time{}
		switch {
		case holder != notNamed && s.mustAsk:
			return "the host hears that the role is lost after a not_allowed, and no call under rights that allow the role has been answered"
		case holder != notNamed && s.isTold && s.heldAt[holder.session+" "+holder.process].Before(s.nobodyAt):
			return "the host hears that the role is lost to a holder of whom an answer has said before that it is gone"
		}
		isOfOldHold := holder == notNamed && s.isGone && at.Before(s.claimWaits)
		if s.lossBy, s.isGone = (time.Time{}), false; isOfOldHold {
			return ""
		}
		if s.isTold && s.otherAt.Before(s.since) && (s.supersededAt.IsZero() || s.supersededAt.Before(s.wonAt)) {
			return "the host hears that the role is lost, and nobody else has had it since the host asked for it or had it"
		}
	}
	return wrong
}

func (s *outsideView) goes(c *outgoing) (wrong string) {
	if c.rights = s.rights; c.verb == native.RoleCallVerbClaim {
		s.claimAt = c.at
		if s.claimWaits, s.hardEpoch, s.isHardGone = (time.Time{}), 0, c.isHard; c.ifEpoch != nil {
			s.hardEpoch = *c.ifEpoch
		}
	}
	if c.verb == native.RoleCallVerbClaim && c.isHard && (s.word != saysForce || s.isForceOver) {
		return "a claim goes by force, and the host's word for it is over"
	}
	return ""
}

func (s *outsideView) answered(at time.Time, c *outgoing, raw []byte) {
	isOfWord, isOther := c.wish == s.words, func(h *native.RoleLeaseHolder) bool {
		return h != nil && (holderName{h.Session, h.ClientInstanceID}) != s.this
	}
	switch c.verb {
	case native.RoleCallVerbClaim:
		a, err := native.DecodeRoleClaimAnswer(raw)
		if err == nil && a.Result == native.RoleClaimResultUnavailable && isOfWord {
			s.claimWaits = at.Add(time.Duration(max(a.RetryAfterMs, 1000)) * time.Millisecond)
		}
		if err != nil || a.Result == native.RoleClaimResultUnavailable || a.Reason == native.RoleClaimRefusalNotAllowed {
			return
		}
		// The answer to a claim says that its rights allow the role. A look names a lease also where they do not.
		s.mustAsk = s.mustAsk && !c.at.After(s.barredAt)
		if a.Result == native.RoleClaimResultHeld {
			s.wonAt, s.heldEpoch = c.givenAt, max(s.heldEpoch, a.HolderEpoch)
		}
		ends := isOfWord && (a.Result == native.RoleClaimResultHeld || a.Holder == nil || isOther(a.Holder))
		s.top = max(s.top, a.HolderEpoch)
		s.isAnswered = s.isAnswered || ends
		// An earlier try that is refused brings no word by itself, since a later one can still win.
		if c.at.Equal(s.claimAt) {
			s.names(at, c, a.Holder, false)
		}
	case native.RoleCallVerbRead:
		a, err := native.DecodeRoleLeaseRead(raw)
		if err != nil {
			return
		}
		if s.mustAsk = s.mustAsk && (c.rights == s.barredIn || a.Result != native.LeaseResultLease && a.Result != native.LeaseResultNoLease); a.Holder == nil {
			if isSaid := a.Result == native.LeaseResultLease || a.Result == native.LeaseResultNoLease; isSaid && c.givenAt.After(s.nobodyAt) {
				s.nobodyAt = c.givenAt
			}
			// The host has to hear of it with this answer, or with the next one where its claim is told to wait only after this.
			if s.isGone = s.isGone || s.last == hearsHeld && a.HolderEpoch > s.heldEpoch; s.isGone && at.Before(s.claimWaits) && s.lossBy.IsZero() {
				s.lossBy = at.Add(wordIsDue + judgedSlack)
			}
			s.owedBy = time.Time{}
			return
		}
		if !isOther(a.Holder) {
			s.wonAt, s.heldEpoch = c.givenAt, max(s.heldEpoch, a.HolderEpoch)
		}
		isMine := isOfWord && !isOther(a.Holder)
		s.isShown = s.isShown || isMine
		s.top = max(s.top, a.HolderEpoch)
		// A claim by force goes against the holder that its look has named, until a higher epoch is known.
		isMeant := s.word == saysForce && (!s.isHardGone || s.hardEpoch != 0 && s.top <= s.hardEpoch)
		isOpen, isOver := !s.isAnswered && !s.isDenied && !at.Before(s.claimWaits), s.word == saysForce || at.Before(s.claimWaits)
		s.isAnswered = s.isAnswered || isMine && s.last == hearsHeld || isOfWord && isOver && a.Holder.Session != s.this.session
		if !isMeant {
			s.names(at, c, a.Holder, isOpen)
		}
	default:
		var a struct {
			Result string `json:"result"`
		}
		if json.Unmarshal(raw, &a) == nil && a.Result == native.RoleEndResultSuperseded {
			s.supersededAt = at
		}
	}
}

func (s *outsideView) ends(l endLease) (wrong string) {
	isMine, isOther := l.who == s.this, l.who != s.this && !l.isFree
	switch {
	case isMine && !l.isExcepted && !s.wants():
		return "the session holds a role that the host has let go or has heard to be lost"
	case !l.isAllowed || s.barredIn == s.rights || !s.wants():
	case l.isFree:
		return "the host waits for the role, nobody else has it, and the session does not hold it"
	case isMine && s.last != hearsHeld:
		return "the session holds the role, and the host has not heard it"
	case isMine && s.mailEpoch != l.epoch:
		return "the host has heard that it holds the role, and its mail is not read"
	case isOther && l.who.session == s.this.session && s.last != hearsPending:
		return "another process of the session has the role, and the host has not heard that it is pending"
	case isOther && l.who.session != s.this.session && s.last != hearsLost:
		return "another session has the role, and the host has not heard that it is lost"
	}
	return ""
}
