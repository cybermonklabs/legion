package nativeclient

import (
	"errors"
	"flag"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	worldLag   = 50 * time.Millisecond
	worldMe    = "01a2a80a-e8ad-7241-9081-1218b905fe01"
	worldNow   = "process-1"
	worldTwin  = "process-0"
	worldPage  = native.RoleCallVerbCatchup
	worldMail  = 10 * time.Second
	worldBeat  = 90 * time.Second
	worldSpare = 24 * time.Hour
)

var worldOthers = map[string]leaseHolder{
	"B": {session: "01a2a80a-e8ad-7241-9081-1218b905fdad", process: "other"}, "C": {session: "01a2a80a-e8ad-7241-9081-1218b905bbb0", process: "other"},
	"D": {session: "01a2a80a-e8ad-7241-9081-1218b905ccc0", process: "other"}, "twin": {session: worldMe, process: worldTwin},
}

type worldLease struct {
	leaseHolder
	epoch            uint64
	free, handedBack bool
	// The host's last word was "hand back" when the call went that has handed the lease back.
	isByWord bool
}

// worldCall is a call in the air. A time of its own that is zero is not set: the call waits for an event.
type worldCall struct {
	call     leaseCall
	number   uint64
	page     uint64
	goes     *outgoing
	link     int
	rights   uint64
	isUnseen bool
	serves   time.Time
	answers  time.Time
	isServed bool
	isStored bool
	isHidden bool
	isByWord bool
	said     leaseAnswer
	raw      []byte
}

// leaseWorld plays the service, the network and the host for one lease, and the judge follows what goes in and out.
type leaseWorld struct {
	lease lease
	watch *judge
	now   time.Time
	part  func() uint32
	fate  func(w *leaseWorld, c *worldCall) (isPlanned bool)
	due   time.Time
	beats time.Duration
	beat  time.Time
	back  time.Time
	mail  leaseMail

	held     *worldLease
	own      *worldLease
	saved    worldLease
	restored uint64
	// When a restore last brought a lease back, and whether the library's looks were over by then.
	restoredAt    time.Time
	isPastTheLook bool
	// Until when the service has told a call to wait.
	waitsTill time.Time
	// The number of the rights, which begins with 1, and the epoch under which the mail runs now and ran last. The world counts them
	// itself, so that a mistake of the part in one of them shows.
	changes              uint64
	mailEpoch, lastEpoch uint64
	// The present lease went to a claim that a look from 10 seconds after it had settled, so the end need not know of it.
	isOutlived bool
	leases     []*worldLease
	draws      func(n int) int
	epochs     uint64
	air        []*worldCall
	flows      bool
	isSlow     bool
	isOnline   bool
	link       int

	isUnseen, hides, refusesOwn, loses bool
	retakes                            bool
	old, kept                          *native.RoleLeaseRead
	deafTo                             string
	wrong                              string
}

func newLeaseWorld(isNamed bool, part func() uint32) *leaseWorld {
	w := &leaseWorld{
		lease: newLease(worldMe, worldNow, "", leaseDefaults()), watch: newJudge(holderName{worldMe, worldNow}, leaseStart, isNamed),
		now: leaseStart, part: part, beats: worldBeat, flows: true, changes: 1,
	}
	w.watch.outside.isTold = true
	// The lease only says since when it stands still, and its session tells the host.
	w.watch.heardStill, w.watch.leaves.heardStill = true, true
	if isNamed {
		w.lease.claim(false, w.now)
	}
	return w
}

func (w *leaseWorld) sees(what string) { w.watch.sees(what) }

func (w *leaseWorld) fails(format string, args ...any) {
	if w.wrong == "" {
		w.wrong = fmt.Sprintf(format, args...)
		w.watch.notes(w.now, "WRONG: %s", w.wrong)
	}
}

func (w *leaseWorld) finds() []string {
	if found := w.watch.found(w.now); w.wrong == "" {
		return slices.DeleteFunc(slices.Clone(found), func(what string) bool { return slices.Contains(strings.Split(os.Getenv("PASS_OVER"), "|"), what) })
	}
	return []string{w.wrong}
}

func (w *leaseWorld) grants(h leaseHolder) {
	w.marks()
	w.leases = append(w.leases, w.held.copies())
	w.epochs++
	w.held = &worldLease{leaseHolder: h, epoch: 1000 + w.epochs}
	if w.marks(); w.isMine() {
		own := *w.held
		w.own = &own
	}
}

// marks tells the judge that another holder has the role now.
func (w *leaseWorld) marks() {
	if w.held != nil && !w.held.free && !w.isMine() {
		w.watch.otherHas(w.now, holderName{w.held.session, w.held.process})
	} else {
		w.watch.nobodyElseHas()
	}
}

func (w *leaseWorld) isRestored() {
	last := w.watch.newest[native.RoleCallVerbClaim]
	w.restoredAt, w.isPastTheLook = w.now, last.IsZero() || !w.watch.settled[native.RoleCallVerbRead].Before(last.Add(lateLasts))
	w.marks()
}

func (w *leaseWorld) epochOf() uint64 {
	if w.held == nil {
		return 0
	}
	return w.held.epoch
}

func (w *leaseWorld) isMine() bool {
	return w.held != nil && !w.held.free && w.held.session == worldMe && w.held.process == worldNow
}

func (w *leaseWorld) isHeldBy(isTwin bool) bool {
	return w.held != nil && !w.held.free && !w.isMine() && (w.held.session == worldMe) == isTwin
}

func (w *leaseWorld) holder() *native.RoleLeaseHolder {
	if w.held == nil || w.held.free {
		return nil
	}
	return &native.RoleLeaseHolder{Session: w.held.session, ClientInstanceID: w.held.process, HolderState: native.HolderLive, HandedBack: w.held.handedBack}
}

func worldRaw(raw []byte, err error) []byte {
	if err != nil {
		panic(err)
	}
	return raw
}

func (c *worldCall) claims(a native.RoleClaimAnswer) {
	c.raw = worldRaw(native.EncodeRoleClaimAnswer(a))
	c.said = claimAnswerOf(a)
}

func (c *worldCall) reads(a native.RoleLeaseRead) {
	c.raw = worldRaw(native.EncodeRoleLeaseRead(a))
	c.said = readAnswerOf(a)
}

func (c *worldCall) ends(result string, wait time.Duration) {
	ms := uint64(wait.Milliseconds())
	c.raw = fmt.Appendf(nil, `{"result":%q,"retry_after_ms":%d}`, result, ms)
	c.said = endAnswerOf(native.RoleEndAnswer{Result: result, RetryAfterMs: ms})
}

func (c *worldCall) waits(wait time.Duration) {
	ms := uint64(wait.Milliseconds())
	switch c.isServed = true; c.call.verb {
	case native.RoleCallVerbClaim:
		c.claims(native.RoleClaimAnswer{Result: native.RoleClaimResultUnavailable, RetryAfterMs: ms})
	case native.RoleCallVerbRead:
		c.reads(native.RoleLeaseRead{Result: native.LeaseResultUnavailable, RetryAfterMs: ms})
	default:
		c.ends(native.RoleEndResultUnavailable, wait)
	}
}

func (w *leaseWorld) endOf(epoch uint64) string {
	switch {
	case w.held == nil:
		return native.RoleEndResultClaimAgain
	case !w.isMine() || w.held.epoch != epoch:
		return native.RoleEndResultSuperseded
	}
	return native.RoleEndResultDone
}

func (w *leaseWorld) serve(c *worldCall) {
	if c.isStored {
		told := *c
		c.isServed, c.isStored = false, false
		w.serve(c)
		c.said, c.raw = told.said, told.raw
	}
	if c.isServed {
		return
	}
	c.isServed = true
	if c.goes != nil {
		defer func() { w.watch.gives(w.now, c.goes) }()
	}
	if w.retakes && w.held != nil && c.call.verb == native.RoleCallVerbClaim {
		w.held.free = true
	}
	l := w.held
	switch c.call.verb {
	case native.RoleCallVerbClaim:
		refused := native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther, Holder: w.holder()}
		switch isSoft := c.call.mode == native.RoleClaimModeSoft; {
		case c.isUnseen:
			c.claims(native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalNotAllowed})
			return
		case w.refusesOwn:
			refused.Holder = &native.RoleLeaseHolder{Session: worldMe, ClientInstanceID: worldNow, HolderState: native.HolderLive}
			c.claims(refused)
			return
		case w.isMine() && !l.handedBack:
		case l != nil && !l.free && !l.handedBack && isSoft, l != nil && !l.free && c.call.seen != 0 && c.call.seen != l.epoch && !(w.isMine() && l.handedBack):
			if c.isHidden || w.hides && l.session != worldMe {
				refused.Holder = nil
			}
			c.claims(refused)
			return
		default:
			w.isOutlived = !w.watch.settled[native.RoleCallVerbRead].Before(c.goes.at.Add(10 * time.Second))
			w.grants(leaseHolder{session: worldMe, process: worldNow})
		}
		c.claims(native.RoleClaimAnswer{Result: native.RoleClaimResultHeld, HolderEpoch: w.held.epoch})
		if w.loses {
			w.held = nil
		}
		if w.retakes {
			w.grants(worldOthers["twin"])
		}
	case native.RoleCallVerbRead:
		switch {
		case w.old != nil:
			c.reads(*w.old)
		case c.isUnseen && !w.isMine():
			c.reads(native.RoleLeaseRead{Result: native.LeaseResultNotAllowed})
		case l == nil:
			c.reads(native.RoleLeaseRead{Result: native.LeaseResultNoLease})
		default:
			c.reads(native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: l.epoch, Holder: w.holder()})
		}
	case worldPage:
		if result := w.endOf(c.page); c.isUnseen {
			c.ends(native.RoleCatchupResultNotAllowed, 0)
		} else if result == native.RoleEndResultDone {
			c.ends("page", 0)
		} else {
			c.ends(result, 0)
		}
	default:
		result := w.endOf(c.call.epoch)
		if c.ends(result, 0); result == native.RoleEndResultDone {
			w.marks()
			l.free, l.handedBack = c.call.mode == native.RoleReleaseModeRelease, c.call.mode == native.RoleReleaseModeHandBack
			l.isByWord = l.handedBack && c.isByWord
		}
	}
}

func (w *leaseWorld) drops(c *worldCall) {
	w.air = slices.DeleteFunc(w.air, func(x *worldCall) bool { return x == c })
}

func (w *leaseWorld) comes(c *worldCall) {
	w.serve(c)
	w.drops(c)
	if w.deafTo == c.call.verb {
		return
	}
	w.marks()
	if till := w.now.Add(min(c.said.wait+c.said.wait/4, 24*time.Hour)); c.said.wait > 0 && till.After(w.waitsTill) {
		w.waitsTill = till
	}
	if w.old != nil && w.old.Holder != nil && c.call.verb == native.RoleCallVerbRead && w.old.Holder.ClientInstanceID != worldNow {
		w.watch.otherHas(w.now, holderName{w.old.Holder.Session, w.old.Holder.ClientInstanceID})
	}
	if c.call.verb == native.RoleCallVerbRead && c.said.holder == (leaseHolder{session: worldMe, process: worldNow}) {
		// The library has seen the lease, so it has to give it up.
		w.isPastTheLook = false
	}
	w.watch.answered(w.now, c.goes, c.raw)
	if c.call.verb != worldPage {
		w.takes(w.lease.answered(c.number, c.said, w.now))
		return
	}
	switch c.said.result {
	case native.RoleCatchupResultNotAllowed:
		w.takes(w.lease.isNotAllowed(c.rights, w.now))
	case native.RoleEndResultClaimAgain, native.RoleEndResultSuperseded:
		w.takes(w.lease.mailEnds(leaseMailEnd{epoch: c.page, rights: c.rights, result: c.said.result, isPage: true}, w.now))
	}
}

func (w *leaseWorld) takes(out leaseOut) {
	for _, word := range out.words {
		kind := map[leaseHeard]string{heardHeld: hearsHeld, heardPending: hearsPending, heardLost: hearsLost, heardNotAllowed: hearsNotAllowed}[word.kind]
		w.watch.hears(w.now, kind, holderName{word.holder.session, word.holder.process})
	}
	switch {
	case out.mail == leaseHold && w.isOnline:
		w.mailEpoch, w.lastEpoch = out.epoch, out.epoch
		w.watch.reads(w.now, out.epoch)
		w.reads(out.epoch)
	case out.mail != leaseNoStep:
		w.mailEpoch = 0
		w.watch.reads(w.now, 0)
	}
	w.pumps()
}

func (w *leaseWorld) reads(epoch uint64) {
	if slices.ContainsFunc(w.air, func(c *worldCall) bool { return c.page == epoch && c.link == w.link }) {
		return
	}
	c := &worldCall{call: leaseCall{verb: worldPage, epoch: epoch}, page: epoch, link: w.link, rights: w.changes, isUnseen: w.isUnseen}
	c.goes = w.watch.goes(w.now, roleCall{verb: worldPage, epoch: epoch})
	c.serves, c.answers = w.now.Add(worldLag), w.now.Add(2*worldLag)
	w.air = append(w.air, c)
}

func (w *leaseWorld) pumps() {
	w.watch.hostHas(w.mail.owed || w.mail.open, w.mail.by)
	for range 20 {
		due := w.lease.next(w.now, w.mail)
		if due.call.verb == "" {
			w.due = due.at
			w.air = slices.DeleteFunc(w.air, func(c *worldCall) bool { return c.page == 0 && !slices.Contains(due.await, c.number) })
			return
		}
		w.sends(due.call)
	}
	w.fails("twenty calls go at one moment, and the next one is due already")
}

var errUnsent = errors.New("it can't be sent")

func (w *leaseWorld) sends(call leaseCall) {
	if !w.isOnline {
		w.fails("a %s goes while there is no connection", call.verb)
		return
	}
	c := &worldCall{call: call, link: w.link, rights: w.changes, isUnseen: w.isUnseen, isByWord: w.watch.outside.word == saysBack}
	isPlanned := w.fate != nil && w.fate(w, c)
	if isPlanned && c.call.verb == "" {
		w.watch.notes(w.now, "a %s: %v", call.verb, errUnsent)
		w.watch.isUnsent(w.now, roleCall{verb: call.verb, epoch: call.epoch, isHard: call.mode == native.RoleClaimModeHard})
		w.lease.unsent(call, w.part(), w.now)
		return
	}
	c.number = w.lease.sent(call, w.part(), w.now)
	goes := roleCall{verb: call.verb, epoch: call.epoch, isHard: call.mode == native.RoleClaimModeHard}
	if call.verb == native.RoleCallVerbRelease {
		goes.mode = call.mode
	}
	if call.seen != 0 {
		goes.ifEpoch = &call.seen
	}
	c.goes = w.watch.goes(w.now, goes)
	if w.flows && !isPlanned {
		c.serves, c.answers = w.now.Add(worldLag), w.now.Add(2*worldLag)
	}
	w.air = append(w.air, c)
}

func (w *leaseWorld) says(word string) {
	w.marks()
	w.watch.says(w.now, word)
	// The holder names a time only for a release that the host has asked for.
	switch w.mail.by = w.now.Add(worldMail); word {
	case saysClaim, saysForce:
		w.mail.by = time.Time{}
		w.takes(w.lease.claim(word == saysForce, w.now))
	default:
		w.takes(w.lease.letsGo(word == saysBack, w.now))
	}
}

func (w *leaseWorld) connects() {
	w.isOnline, w.back, w.beat = true, time.Time{}, w.now.Add(w.beats)
	w.link++
	w.watch.hasMail()
	w.watch.connects(w.now)
	w.takes(w.lease.connects(w.now))
}

func (w *leaseWorld) breaks(until time.Duration) {
	w.isOnline, w.back, w.beat, w.air = false, w.now.Add(until), time.Time{}, nil
	w.watch.breaks(w.now)
	w.takes(w.lease.disconnects(w.now))
}

func (w *leaseWorld) changesRights(isUnseen bool) {
	w.isOnline, w.back, w.beat, w.isUnseen = false, w.now.Add(time.Millisecond), time.Time{}, isUnseen
	w.changes++
	w.watch.changesRights(w.now)
	w.takes(w.lease.changesRights(w.now))
}

func (w *leaseWorld) ends(within time.Duration) {
	w.watch.finishes(w.now, within)
	w.mail.by = w.now.Add(within - within/5)
	w.takes(w.lease.finishes(within, w.now))
}

func (w *leaseWorld) push() {
	if w.mailEpoch != 0 && w.isOnline {
		w.reads(w.mailEpoch)
	}
}

// runs lets the time pass until then. What is due at one moment comes in this order: the service, the answers, the
// connection, the heartbeat and what the lease has asked to be woken for.
func (w *leaseWorld) runs(until time.Time) {
	still := 0
	for steps := 0; ; steps++ {
		at, do := until, (func())(nil)
		sooner := func(t time.Time, what func()) {
			if !t.IsZero() && !t.After(until) && (do == nil || t.Before(at)) {
				at, do = t, what
			}
		}
		for _, c := range w.air {
			if !c.isServed || c.isStored {
				sooner(c.serves, func() { c.serves = time.Time{}; w.serve(c) })
			}
		}
		for _, c := range w.air {
			sooner(c.answers, func() { w.comes(c) })
		}
		sooner(w.back, w.connects)
		sooner(w.beat, func() {
			w.beat = w.now.Add(w.beats)
			w.watch.beats(w.now)
			w.takes(w.lease.beats(w.now))
		})
		sooner(w.due, func() { w.due = time.Time{}; w.takes(w.lease.waited(w.now)) })
		if w.marks(); at.After(w.now) {
			still = 0
		}
		if still++; at.After(w.now) {
			w.now, still = at, 0
		}
		if do == nil {
			return
		}
		if still > 100 {
			w.fails("the time does not get on: 100 things happen in one moment")
			return
		}
		if do(); steps > 50_000 || w.wrong != "" {
			w.fails("the time does not get on: 50000 things happen before it has passed")
			return
		}
	}
}

func (w *leaseWorld) passes(d time.Duration) { w.runs(w.now.Add(d)) }

type worldEvent struct {
	often int
	name  string
	may   func(w *leaseWorld) bool
	do    func(w *leaseWorld)
}

func worldAlways(*leaseWorld) bool { return true }

func (w *leaseWorld) isAsking() bool { return w.isOnline && len(w.slow()) > 0 }

func (w *leaseWorld) slow() []*worldCall {
	return slices.DeleteFunc(slices.Clone(w.air), func(c *worldCall) bool { return !c.answers.IsZero() || w.isGone(c) })
}

// isGone says that no replica of the service can answer the call any more, since its connection has ended.
func (w *leaseWorld) isGone(c *worldCall) bool {
	return c.goes != nil && w.now.Sub(c.goes.at) > 10*time.Minute+10*time.Second
}

func worldWord(often int, word string) worldEvent {
	return worldEvent{often, "the host: " + word, worldAlways, func(w *leaseWorld) { w.says(word) }}
}

func worldTakes(often int, who, name string) worldEvent {
	return worldEvent{often, name + " takes the role", worldAlways, func(w *leaseWorld) { w.grants(worldOthers[who]) }}
}

func worldFrees(often int, name string, isTwin bool) worldEvent {
	return worldEvent{often, name + " lets the role go", func(w *leaseWorld) bool { return w.isHeldBy(isTwin) }, func(w *leaseWorld) { w.held.free = true }}
}

func worldPasses(often int, d time.Duration) worldEvent {
	return worldEvent{often, d.String() + " pass", worldAlways, func(w *leaseWorld) { w.passes(d) }}
}

func hasOwn(w *leaseWorld) bool { return w.own != nil }

func (w *leaseWorld) isFaulty() bool { return w.old != nil || w.refusesOwn || w.hides || w.loses }

func (w *leaseWorld) heals() {
	w.old, w.refusesOwn, w.hides, w.loses, w.deafTo = nil, false, false, false, ""
}

func (w *leaseWorld) looksOld() {
	own := *w.own
	w.old = &native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: own.epoch, Holder: &native.RoleLeaseHolder{Session: worldMe, ClientInstanceID: worldNow, HolderState: native.HolderLive}}
}

func (l *worldLease) copies() *worldLease {
	if l == nil {
		return nil
	}
	c := *l
	return &c
}

// goesBack is a restore to any lease of before. The service takes a new epoch from the clock, so each new one is above
// all that came before, also after a restore.
func (w *leaseWorld) goesBack() {
	n := 0
	if w.draws != nil {
		n = w.draws(len(w.leases))
	}
	n = max(n, len(w.leases)-5)
	w.marks()
	if w.held = w.leases[n].copies(); w.held != nil {
		w.restored = w.held.epoch
	}
	w.isRestored()
}

func hasLeases(w *leaseWorld) bool { return len(w.leases) > 0 }

func (w *leaseWorld) restores() {
	own := *w.own
	w.marks()
	w.restored = own.epoch
	w.held = &own
	w.isRestored()
}

// worldPick is the call that an event is about: the oldest or the newest of the slow ones.
func worldPick(name string, isNewest bool, may func(c *worldCall) bool, do func(w *leaseWorld, c *worldCall)) worldEvent {
	pick := func(w *leaseWorld) *worldCall {
		all := w.slow()
		if isNewest {
			slices.Reverse(all)
		}
		if i := slices.IndexFunc(all, may); i >= 0 {
			return all[i]
		}
		return nil
	}
	return worldEvent{0, name, func(w *leaseWorld) bool { return w.isOnline && pick(w) != nil }, func(w *leaseWorld) { do(w, pick(w)) }}
}

var worldEvents = []worldEvent{
	worldWord(4, saysClaim), worldWord(3, saysForce), worldWord(2, saysRelease), worldWord(1, saysBack),
	worldTakes(2, "B", "another session"), worldTakes(1, "C", "a third session"), worldTakes(1, "D", "a fourth session"),
	worldTakes(4, "twin", "another process of the session"),
	worldFrees(3, "the other session", false), worldFrees(3, "the other process of the session", true),
	{2, "the leases are lost", worldAlways, func(w *leaseWorld) { w.held = nil }},
	{1, "a restore brings the session's last lease back", hasOwn, (*leaseWorld).restores},
	{1, "a restore brings back what the service knew once", hasLeases, (*leaseWorld).goesBack},
	{3, "a push comes", hasOwn, (*leaseWorld).push},
	{8, "a slow call moves on", (*leaseWorld).isAsking, nil},
	{1, "a slow call is lost", (*leaseWorld).isAsking, nil},
	{1, "from now on each look is answered as when the session had the role", hasOwn, (*leaseWorld).looksOld},
	{1, "from now on each claim is refused in the name of this session and process", worldAlways, func(w *leaseWorld) { w.refusesOwn = true }},
	{1, "from now on no refusal says who has the role", worldAlways, func(w *leaseWorld) { w.hides = true }},
	{1, "from now on each lease that a claim wins is lost at once", worldAlways, func(w *leaseWorld) { w.loses = true }},
	{3, "the service answers as it should again", (*leaseWorld).isFaulty, (*leaseWorld).heals},
	{1, "the rights change", worldAlways, func(w *leaseWorld) { w.changesRights(false) }},
	{1, "the connection breaks", func(w *leaseWorld) bool { return w.isOnline }, func(w *leaseWorld) { w.breaks(time.Millisecond) }},
	{1, "the connection breaks for 20 seconds", func(w *leaseWorld) bool { return w.isOnline }, func(w *leaseWorld) { w.breaks(20 * time.Second) }},
	worldPasses(2, time.Second), worldPasses(5, 6500*time.Millisecond), worldPasses(1, 12*time.Second), worldPasses(2, 100*time.Second),
}

// The faults of which one stays at the end of an order. Where one is eased, the host's wish can come true only once
// it has gone as well.
var worldStays = []struct {
	name    string
	starts  func(w *leaseWorld)
	isEased bool
}{
	{"nothing", func(*leaseWorld) {}, false},
	{"no look is answered", func(w *leaseWorld) { w.deafTo = native.RoleCallVerbRead }, true},
	{"no refusal says who has the role", func(w *leaseWorld) { w.hides = true }, false},
	{"each look is answered as when the session had the role", func(w *leaseWorld) {
		if w.own != nil {
			w.looksOld()
		}
	}, true},
	{"each claim is refused in the name of this session and process", func(w *leaseWorld) { w.refusesOwn = true }, true},
	{"each lease that a claim wins is lost at once", func(w *leaseWorld) { w.loses = true }, true},
}

// settles heals everything but one fault, and then the host's last word has to come true.
// waitsOut goes on until every wait that the service named is over, and then for as long as the longest pauses of the library
// and a heartbeat need.
func (w *leaseWorld) waitsOut() {
	if till := w.waitsTill; till.After(w.now) {
		w.rests(till.Sub(w.now))
	}
	w.rests(10 * time.Minute)
}

// stands asks the judge how the role stands. False looks that ended only after the library's looks were over have hidden a
// late lease from it for good.
func (w *leaseWorld) stands(eased time.Time) {
	last := w.watch.newest[native.RoleCallVerbClaim]
	l := endLease{who: nobodyHas, epoch: w.epochOf(), isFree: w.held == nil || w.held.free || w.held.handedBack, isAllowed: !w.isUnseen}
	if w.held != nil && !w.held.free {
		l.who = holderName{w.held.session, w.held.process}
		l.isExcepted = w.held.handedBack && w.held.isByWord || eased.After(last.Add(lateLasts)) || w.isPastTheLook && !last.After(w.restoredAt)
	}
	w.watch.standsAt(w.now, l)
}

func (w *leaseWorld) settles(stays int) {
	fault := worldStays[stays]
	w.watch.notes(w.now, "= the slow calls come, and one fault stays: %s", fault.name)
	w.sees("= at the end this fault stays: " + fault.name)
	w.heals()
	fault.starts(w)
	w.flows = true
	for _, c := range slices.Clone(w.air) {
		if c.answers.IsZero() && !w.isGone(c) {
			w.comes(c)
		}
	}
	var eased time.Time
	w.rests(10 * time.Minute)
	if fault.isEased && len(w.finds()) == 0 {
		eased = w.now
		w.watch.notes(w.now, "= that fault goes too")
		w.heals()
		w.rests(10 * time.Minute)
	}
	if len(w.finds()) == 0 {
		w.watch.sees("the play goes to its end")
		if w.waitsOut(); len(w.finds()) == 0 {
			w.stands(eased)
		}
	}
}

func (w *leaseWorld) rests(d time.Duration) {
	for till := w.now.Add(d); w.now.Before(till) && len(w.finds()) == 0; {
		w.passes(10 * time.Second)
	}
}

// eases gives the role its rights back. What the host has open or owes stays so, and nothing may hang on it for good.
func (w *leaseWorld) eases() {
	if w.isUnseen {
		w.watch.notes(w.now, "= the rights reach the role again")
		w.changesRights(false)
		w.passes(2 * worldLag)
	}
}

func (w *leaseWorld) stops(within time.Duration) {
	w.watch.notes(w.now, "= the program ends")
	w.sees("= at the end the program ends")
	w.heals()
	w.flows = true
	for _, c := range slices.Clone(w.air) {
		if !c.answers.IsZero() || w.isGone(c) {
			continue
		}
		c.answers = w.now.Add(8 * time.Second)
		if c.isServed {
			c.answers = w.now.Add(worldSpare)
		}
	}
	w.ends(within)
	for till := w.now.Add(within * 4 / 5); w.now.Before(till) && len(w.finds()) == 0; {
		w.passes(min(time.Second, max(within, time.Millisecond)))
	}
	w.passes(2 * worldLag)
	w.watch.sees("the play goes to its end")
	// The end gives up no epoch that is over, so the one that a restore has brought back may stay with the session.
	w.watch.atTheEnd(w.now, w.isMine() && !w.held.handedBack && w.held.epoch != w.restored && !w.isOutlived, w.held == nil || w.held.free)
}

// A world says what can happen at random: the narrow one is that of the known seeds, and the wide one has rights that refuse,
// messages that the host has open, long waits, long pauses and short ends besides.
type worldRange struct {
	events []worldEvent
	waits  []time.Duration
	ends   []time.Duration
	note   string
}

var worldNarrow = worldRange{worldEvents, []time.Duration{time.Second, 20 * time.Second, 2 * time.Minute}, nil, ""}

var worldWide = worldRange{slices.Concat(worldEvents, []worldEvent{
	{2, "the rights change, and the new ones do not reach the role", worldAlways, func(w *leaseWorld) { w.changesRights(true) }},
	{2, "a slow call comes to the service, which does not allow it", func(w *leaseWorld) bool {
		return w.isAsking() && slices.ContainsFunc(w.slow(), func(c *worldCall) bool { return !c.isServed })
	}, func(w *leaseWorld) {
		slow := w.slow()
		w.denies(slow[slices.IndexFunc(slow, func(c *worldCall) bool { return !c.isServed })])
	}},
	{1, "from now on the service refuses the present rights", func(w *leaseWorld) bool { return !w.isUnseen }, (*leaseWorld).refusesRights},
	{3, "the rights change, and the new ones reach the role again", func(w *leaseWorld) bool { return w.isUnseen }, func(w *leaseWorld) { w.changesRights(false) }},
	{2, "the host has a message open", func(w *leaseWorld) bool { return !w.mail.open }, func(w *leaseWorld) { w.mail.open = true; w.pumps() }},
	{3, "the host has answered its message", func(w *leaseWorld) bool { return w.mail.open }, func(w *leaseWorld) { w.mail.open = false; w.pumps() }},
	{3, "a receipt is owed", func(w *leaseWorld) bool { return !w.mail.owed }, func(w *leaseWorld) { w.mail.owed = true; w.pumps() }},
	{1, "the receipt is answered", func(w *leaseWorld) bool { return w.mail.owed }, func(w *leaseWorld) { w.mail.owed = false; w.pumps() }},
	worldPasses(1, 13*time.Minute), worldPasses(1, time.Hour),
}), []time.Duration{time.Second, 20 * time.Second, 2 * time.Minute, 30 * time.Minute, 24 * time.Hour},
	[]time.Duration{0, time.Millisecond, time.Second, 5 * time.Second, time.Minute}, ", in the wide world"}

func worldDraws(draw *rand.Rand, waits []time.Duration) func(w *leaseWorld, c *worldCall) bool {
	return func(w *leaseWorld, c *worldCall) bool {
		if w.flows {
			return false
		}
		if w.isSlow {
			return true
		}
		wait := waits[draw.IntN(len(waits))]
		switch n := draw.IntN(40); {
		case n < 20:
			c.serves = w.now.Add(worldLag)
		case n < 28:
		case n < 32:
			c.serves, c.answers = w.now.Add(worldLag), w.now.Add(2*worldLag)
		case n < 34:
			c.serves, c.answers = w.now.Add(worldSpare), w.now.Add(worldSpare)
		case n < 36:
			c.waits(wait)
			c.answers = w.now.Add(2 * worldLag)
		case n < 37:
			c.waits(wait)
			c.isStored, c.serves, c.answers = true, w.now.Add(worldLag), w.now.Add(2*worldLag)
		case n < 38:
			c.waits(wait)
		case n < 39:
			c.call.verb = ""
		}
		return true
	}
}

// playRandomLease begins as the start says, with every call slow, and then goes on at random.
func playRandomLease(seed uint64, start []string, of worldRange) (w *leaseWorld) {
	draw := rand.New(rand.NewPCG(seed, 9024))
	isNamed := draw.IntN(6) > 0
	if start != nil {
		isNamed = len(start) == 0 || start[0] != "unnamed"
	}
	w = newLeaseWorld(isNamed, func() uint32 { return draw.Uint32N(leaseWhole + 1) })
	w.fate, w.draws = worldDraws(draw, of.waits), draw.IntN
	w.watch.notes(w.now, "= seed %d%s", seed, of.note)
	if len(start) > 0 && start[0] == "twin" {
		w.grants(worldOthers["twin"])
	}
	w.connects()
	w.passes(time.Second)
	w.flows, w.isSlow = false, true
	for _, name := range start {
		if i := slices.IndexFunc(worldFew, func(e worldEvent) bool { return e.name == name }); i >= 0 && worldFew[i].may(w) {
			w.watch.notes(w.now, "= %s", name)
			worldFew[i].do(w)
		}
	}
	w.isSlow = false
	w.flows = draw.IntN(4) == 0
	for range 3 + draw.IntN([]int{8, 16, 40}[draw.IntN(3)]) {
		var may []worldEvent
		for _, e := range of.events {
			if e.may(w) {
				for range e.often {
					may = append(may, e)
				}
			}
		}
		e := may[draw.IntN(len(may))]
		w.watch.notes(w.now, "= %s", e.name)
		w.sees("= " + e.name)
		if e.do != nil {
			e.do(w)
		} else {
			slow := w.slow()
			c := slow[draw.IntN(len(slow))]
			switch {
			case e.name == "a slow call is lost":
				w.drops(c)
			case !c.isServed && draw.IntN(2) == 0:
				w.serve(c)
			default:
				w.comes(c)
			}
		}
		if w.passes(time.Duration(draw.IntN(3)) * 2 * worldLag); len(w.finds()) > 0 {
			return w
		}
	}
	within := time.Minute
	if len(of.ends) > 0 {
		if within = of.ends[draw.IntN(len(of.ends))]; draw.IntN(4) > 0 {
			w.eases()
		}
	}
	if draw.IntN(5) == 0 {
		w.stops(within)
	} else {
		w.settles(draw.IntN(len(worldStays)))
	}
	return w
}

type worldFinds struct {
	plays, whole int
	counts       map[string]int
	shortest     map[string][]string
	saw          map[string]int
}

func newWorldFinds() *worldFinds {
	return &worldFinds{counts: map[string]int{}, shortest: map[string][]string{}, saw: map[string]int{}}
}

func (f *worldFinds) adds(w *leaseWorld) {
	f.plays++
	for what, n := range w.watch.saw {
		f.saw[what] += n
	}
	for _, wrong := range w.finds() {
		if os.Getenv("EACH") != "" {
			fmt.Printf("EACH %s\n%s\nEND\n", wrong, strings.Join(w.watch.trace, "\n"))
		}
		if f.counts[wrong]++; f.shortest[wrong] == nil || len(w.watch.trace) < len(f.shortest[wrong]) {
			f.shortest[wrong] = slices.Clone(w.watch.trace)
		}
	}
}

func (f *worldFinds) tells(t *testing.T) {
	t.Helper()
	for _, wrong := range slices.Sorted(maps.Keys(f.counts)) {
		t.Errorf("%s, in %d of %d orders, such as:\n%s\nEND", wrong, f.counts[wrong], f.plays, strings.Join(f.shortest[wrong], "\n"))
	}
	for _, what := range slices.Sorted(maps.Keys(f.saw)) {
		t.Logf("came up %d times: %s", f.saw[what], what)
	}
	t.Logf("%d orders", f.plays)
}

var searchBegan = time.Now()

// cutsAfter says when the time of a search is up: MINUTES after the program began, and never without them.
func cutsAfter() (isOver func() bool) {
	minutes := 0
	fmt.Sscan(os.Getenv("MINUTES"), &minutes)
	return func() bool { return minutes > 0 && time.Since(searchBegan) > time.Duration(minutes)*time.Minute }
}

// playOrders plays PLAYS random orders from the seed 4*FIRST on, in SHARES side by side, or only those of SEEDS.
func playOrders(t *testing.T, of worldRange, start func(seed uint64) []string) {
	t.Parallel()
	isOver := cutsAfter()
	plays, first, shares := uint64(2000), uint64(0), uint64(4)
	for name, n := range map[string]*uint64{"PLAYS": &plays, "FIRST": &first, "SHARES": &shares} {
		if text := os.Getenv(name); text != "" {
			fmt.Sscan(text, n)
		}
	}
	if every := flag.Lookup("every"); every != nil && every.Value.String() == "true" {
		plays = 200_000
	}
	if only := strings.Fields(os.Getenv("SEEDS")); len(only) > 0 {
		f := newWorldFinds()
		for _, text := range only {
			seed, err := strconv.ParseUint(text, 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			w := playRandomLease(seed, start(seed), of)
			if f.adds(w); os.Getenv("SHOW") != "" {
				fmt.Printf("SHOW %d\n%s\nEND\n", seed, strings.Join(w.watch.trace, "\n"))
			}
		}
		f.tells(t)
		return
	}
	for share := range shares {
		t.Run(fmt.Sprintf("share %d of %d", share+1, shares), func(t *testing.T) {
			t.Parallel()
			f := newWorldFinds()
			for i := range plays / shares {
				if isOver() {
					t.Logf("CUT after %d of %d orders", i, plays/shares)
					break
				}
				seed := first*4 + i*shares + share
				f.adds(playRandomLease(seed, start(seed), of))
			}
			f.tells(t)
		})
	}
}

func TestLeaseRandomOrdersBreakNoRule(t *testing.T) {
	playOrders(t, worldNarrow, func(uint64) []string { return nil })
}

func TestLeaseRandomOrdersFromAStartBreakNoRule(t *testing.T) {
	starts := slices.Sorted(maps.Keys(worldStarts))
	playOrders(t, worldNarrow, func(seed uint64) []string { return worldStarts[starts[seed/4%uint64(len(starts))]] })
}

func TestLeaseRandomOrdersInAWideWorldBreakNoRule(t *testing.T) {
	all := maps.Clone(worldStarts)
	maps.Copy(all, worldDenied)
	starts := slices.Sorted(maps.Keys(all))
	playOrders(t, worldWide, func(seed uint64) []string {
		if seed/4%2 == 0 {
			return nil
		}
		return all[starts[seed/8%uint64(len(starts))]]
	})
}

// Each lease that a claim wins is lost at once, the answer to a claim's first try comes after 61 seconds, and those to
// its repeats are lost.
func TestLeaseThePausesGrowWhereOnlyTheFirstTryIsAnswered(t *testing.T) {
	t.Parallel()
	draw := rand.New(rand.NewPCG(1, 9024))
	for name, part := range map[string]func() uint32{
		"the shortest pauses": func() uint32 { return 0 },
		"the longest pauses":  func() uint32 { return leaseWhole },
		"drawn pauses":        func() uint32 { return draw.Uint32N(leaseWhole + 1) },
	} {
		t.Run(name, func(t *testing.T) {
			w := newLeaseWorld(true, part)
			var until time.Time
			w.loses, w.fate = true, func(w *leaseWorld, c *worldCall) bool {
				if c.call.verb != native.RoleCallVerbClaim {
					return false
				}
				if w.now.Before(until) {
					c.serves, c.answers = w.now.Add(worldSpare), w.now.Add(worldSpare)
					return true
				}
				c.serves, c.answers = w.now.Add(worldLag), w.now.Add(61*time.Second)
				until = c.answers
				return true
			}
			w.connects()
			w.runs(leaseStart.Add(20 * time.Minute))
			f := newWorldFinds()
			f.adds(w)
			f.tells(t)
		})
	}
}

// worldKey is all that a world, its lease and its judge hold, with each time as its distance from now and each number as
// its place among the others of its kind. Two worlds with one key go on alike.
func worldKey(w *leaseWorld) string {
	k := keyMaker{now: w.now, kinds: map[string]map[uint64]bool{}, at: map[uintptr]int{}}
	k.walks(reflect.ValueOf(w).Elem(), "", nil)
	k.ranks = map[string]map[uint64]int{}
	for kind, all := range k.kinds {
		k.ranks[kind] = map[uint64]int{0: 0}
		for i, n := range slices.Sorted(maps.Keys(all)) {
			if n != 0 {
				k.ranks[kind][n] = i + 1
			}
		}
	}
	var text strings.Builder
	clear(k.at)
	k.walks(reflect.ValueOf(w).Elem(), "", &text)
	return text.String()
}

type keyMaker struct {
	now   time.Time
	kinds map[string]map[uint64]bool
	ranks map[string]map[uint64]int
	at    map[uintptr]int
}

var (
	keyLeavesOut = map[string]bool{"trace": true, "events": true, "long": true, "outsideAt": true, "saw": true, "begun": true, "till": true, "part": true, "fate": true, "draws": true, "now": true, "limits": true}
	keyKinds     = map[string]string{
		"order": "order", "orders": "order", "lookedAsked": "order", "number": "number", "numbers": "number", "could": "number", "call": "number",
		"refusal": "both", "against": "both", "epoch": "epoch", "knew": "epoch", "held": "epoch", "seen": "epoch", "top": "epoch", "restored": "epoch",
		"epochs": "epoch", "sameIn": "epoch", "hardEpoch": "epoch", "whoEpoch": "epoch", "heldEpoch": "epoch", "words": "wish", "barredIn": "rights", "whoIn": "epoch", "mailEpoch": "epoch", "lastEpoch": "epoch", "named": "epoch", "ifEpoch": "epoch", "page": "epoch", "steps": "step", "newsAt": "step", "lookedAt": "step", "claims": "claim",
		"wish": "wish", "claimedFor": "wish", "link": "link", "links": "link", "replaced": "link", "linkRights": "rights", "changes": "rights", "rights": "rights", "word": "word",
	}
)

func (k *keyMaker) numbers(n uint64, name string, text *strings.Builder) {
	kinds := []string{keyKinds[name]}
	switch {
	case kinds[0] == "":
		if text != nil {
			fmt.Fprintf(text, "%d,", n)
		}
		return
	case kinds[0] == "both":
		kinds = []string{"order", "number"}
	}
	for _, kind := range kinds {
		if text != nil {
			fmt.Fprintf(text, "#%d,", k.ranks[kind][n])
			continue
		}
		if k.kinds[kind] == nil {
			k.kinds[kind] = map[uint64]bool{}
		}
		k.kinds[kind][n] = true
	}
}

func (k *keyMaker) walks(v reflect.Value, name string, text *strings.Builder) {
	says := func(what string) {
		if text != nil {
			text.WriteString(what)
		}
	}
	if v.Type() == reflect.TypeFor[time.Time]() {
		at := *(*time.Time)(v.Addr().UnsafePointer())
		switch d := at.Sub(k.now); {
		case at.IsZero():
			says("-,")
		case d < -15*time.Minute:
			says("old,")
		default:
			says(d.Round(time.Millisecond).String() + ",")
		}
		return
	}
	switch v.Kind() {
	case reflect.Struct:
		says("{")
		for i := range v.NumField() {
			if f := v.Type().Field(i).Name; !keyLeavesOut[f] {
				k.walks(v.Field(i), f, text)
			}
		}
		says("}")
	case reflect.Pointer:
		if v.IsNil() {
			says("nil,")
			return
		}
		if n, isKnown := k.at[v.Pointer()]; isKnown {
			says(fmt.Sprintf("&%d,", n))
			return
		}
		k.at[v.Pointer()] = len(k.at)
		k.walks(v.Elem(), name, text)
	case reflect.Slice, reflect.Array:
		if v.Kind() == reflect.Slice && v.Type().Elem().Kind() == reflect.Uint8 {
			says(fmt.Sprintf("%q,", v.Bytes()))
			return
		}
		says("[")
		for i := range v.Len() {
			k.walks(v.Index(i), name, text)
		}
		says("]")
	case reflect.Map:
		m := reflect.NewAt(v.Type(), v.Addr().UnsafePointer()).Elem()
		keys := m.MapKeys()
		slices.SortFunc(keys, func(a, b reflect.Value) int { return strings.Compare(a.String(), b.String()) })
		for _, key := range keys {
			e := reflect.New(v.Type().Elem()).Elem()
			e.Set(m.MapIndex(key))
			says(key.String() + ":")
			k.walks(e, name, text)
		}
	case reflect.Uint64, reflect.Uint32:
		k.numbers(v.Uint(), name, text)
	case reflect.Int, reflect.Int64:
		if keyKinds[name] != "" && v.Int() >= 0 {
			k.numbers(uint64(v.Int()), name, text)
		} else {
			says(fmt.Sprintf("%d,", v.Int()))
		}
	case reflect.Bool:
		says(map[bool]string{true: "1", false: "0"}[v.Bool()])
	case reflect.String:
		says(v.String() + ",")
	case reflect.Func:
	default:
		panic("no key for a " + v.Kind().String() + " of " + name)
	}
}

const (
	oldestComes  = "the oldest slow call comes to the service and is answered"
	newestComes  = "the newest slow call comes to the service and is answered"
	oldestServed = "the oldest slow call comes to the service"
	oldestWaits  = "the oldest slow call is told to wait for 20 seconds"
	oldestDenied = "the oldest slow call comes to the service, which does not allow it"
	rightsShrink = "the rights change, and the new ones do not reach the role"
	oldestLost   = "the oldest slow call is lost"
	sixPass      = "six seconds pass"
	beatPasses   = "100 seconds pass"
)

func anyCall(*worldCall) bool { return true }

// denies answers a call, and from then on every call under these rights, as not allowed.
func (w *leaseWorld) denies(c *worldCall) {
	w.refusesRights()
	w.comes(c)
}

func (w *leaseWorld) refusesRights() {
	w.isUnseen = true
	for _, c := range w.air {
		c.isUnseen = c.isUnseen || c.rights == w.changes
	}
}

var worldFew = []worldEvent{
	worldWord(0, saysClaim), worldWord(0, saysForce), worldWord(0, saysRelease),
	worldTakes(0, "B", "another session"), worldTakes(0, "twin", "another process of the session"),
	{0, "the holder lets the role go", func(w *leaseWorld) bool { return w.isHeldBy(false) || w.isHeldBy(true) }, func(w *leaseWorld) { w.held.free = true }},
	{0, "the leases are lost", func(w *leaseWorld) bool { return w.held != nil }, func(w *leaseWorld) { w.held = nil }},
	{0, "a restore brings the session's last lease back", func(w *leaseWorld) bool { return hasOwn(w) && !w.isMine() }, (*leaseWorld).restores},
	{0, "a restore brings back what the service knew first", hasLeases, (*leaseWorld).goesBack},
	{0, "a push comes", hasOwn, func(w *leaseWorld) { w.push(); w.passes(2 * worldLag) }},
	worldPick(oldestComes, false, anyCall, (*leaseWorld).comes), worldPick(newestComes, true, anyCall, (*leaseWorld).comes),
	worldPick(oldestServed, false, func(c *worldCall) bool { return !c.isServed }, (*leaseWorld).serve),
	worldPick(oldestWaits, false, func(c *worldCall) bool { return !c.isServed }, func(w *leaseWorld, c *worldCall) { c.waits(20 * time.Second); w.comes(c) }),
	worldPick(oldestLost, false, anyCall, (*leaseWorld).drops),
	{0, "the rights change", worldAlways, func(w *leaseWorld) { w.changesRights(false); w.passes(time.Millisecond) }},
	{0, rightsShrink, func(w *leaseWorld) bool { return !w.isUnseen }, func(w *leaseWorld) { w.changesRights(true); w.passes(time.Millisecond) }},
	worldPick(oldestDenied, false, func(c *worldCall) bool { return !c.isServed }, (*leaseWorld).denies),
	{0, "the connection breaks", func(w *leaseWorld) bool { return w.isOnline }, func(w *leaseWorld) { w.breaks(time.Millisecond); w.passes(time.Millisecond) }},
	{0, sixPass, worldAlways, func(w *leaseWorld) { w.passes(6 * time.Second) }},
	{0, beatPasses, worldAlways, func(w *leaseWorld) { w.passes(100 * time.Second) }},
}

// Each start is a list of events from a session that holds the role, but for those that begin otherwise.
var worldStarts = map[string][]string{
	"the session holds the role":                                                 {},
	"nobody has the role":                                                        {"unnamed"},
	"another session has the role":                                               {"unnamed", "another session takes the role"},
	"another process of the session has the role":                                {"twin", "the host: claim"},
	"a claim for the role that it holds is slow, and so is its repeat":           {"the host: claim", sixPass},
	"a claim is slow, and the host claims by force since":                        {"the host: claim", "the host: claim by force", sixPass},
	"another session took the role, and the look after the loss is slow":         {"another session takes the role", "a push comes"},
	"the leases are lost, and the claim after that is slow":                      {"the leases are lost", "a push comes"},
	"a claim by force without an epoch is slow":                                  {"unnamed", "the host: claim by force", oldestComes},
	"a claim by force that names another process is slow":                        {"another process of the session takes the role", "the host: claim by force", oldestComes},
	"a claim was told to wait, and the host claims by force since":               {"unnamed", "the host: claim", oldestWaits, "the host: claim by force"},
	"the role is lost, and the library has looked":                               {"another session takes the role", "a push comes", oldestComes},
	"two tries of the first claim are slow":                                      {"unnamed", "the host: claim", sixPass},
	"nobody has the role, and two looks before a claim by force are slow":        {"unnamed", "another session takes the role", "the holder lets the role go", "the host: claim by force", "the host: claim by force", sixPass},
	"the host has let a role go, and the release is slow":                        {"the host: release"},
	"the session's epoch was over, and the service has it again after a restore": {"another session takes the role", "a push comes", oldestComes, "a restore brings the session's last lease back"},
}

// Situations in which the library claims for itself, since the rights have come back after a not_allowed.
var worldDenied = map[string][]string{
	"the rights are back after a not_allowed, and the call for that is slow":                       {rightsShrink, oldestComes, "the rights change"},
	"the role was lost, the rights are back after a not_allowed, and the call for that is slow":    {"another session takes the role", rightsShrink, oldestComes, "the rights change"},
	"nobody has the role, the rights are back after a not_allowed, and the claim for that is slow": {"unnamed", "the host: claim", oldestDenied, "the rights change", sixPass},
	"another session has the role, the rights are back after a not_allowed, and the claim is slow": {"unnamed", "another session takes the role", "the host: claim", oldestDenied, "the rights change", sixPass},
}

func replayLease(events []string) *leaseWorld {
	isNamed := len(events) == 0 || events[0] != "unnamed"
	w := newLeaseWorld(isNamed, func() uint32 { return leaseWhole / 2 })
	if !isNamed || events != nil && len(events) > 0 && events[0] == "twin" {
		if events[0] == "twin" {
			w.grants(worldOthers["twin"])
		}
		events = events[1:]
	}
	w.connects()
	w.passes(time.Second)
	w.flows = false
	for _, name := range events {
		i := slices.IndexFunc(worldFew, func(e worldEvent) bool { return e.name == name })
		if e := worldFew[i]; !e.may(w) {
			return nil
		}
		w.watch.notes(w.now, "= %s", name)
		w.sees("= " + name)
		worldFew[i].do(w)
	}
	return w
}

func TestLeaseEveryOrderOfAFewEventsBreaksNoRule(t *testing.T) {
	t.Parallel()
	most := 3
	if n := os.Getenv("DEPTH"); n != "" {
		fmt.Sscan(n, &most)
	}
	for _, start := range slices.Sorted(maps.Keys(worldStarts)) {
		t.Run(start, func(t *testing.T) {
			t.Parallel()
			isOver := cutsAfter()
			f, seen, played, fresh := newWorldFinds(), map[string]bool{}, 0, make([]int, most+1)
			orders := [][]string{worldStarts[start]}
			for depth := 0; depth <= most && len(orders) > 0; depth++ {
				var longer [][]string
				for i, order := range orders {
					if isOver() {
						t.Logf("CUT at %d events, after %d of %d orders", depth, i, len(orders))
						depth = most
						break
					}
					w := replayLease(order)
					if w == nil {
						continue
					}
					if played++; len(w.finds()) > 0 {
						f.adds(w)
						continue
					}
					key := worldKey(w)
					if seen[key] {
						continue
					}
					seen[key] = true
					if fresh[depth]++; depth < most {
						for _, e := range worldFew {
							if e.may(w) {
								longer = append(longer, append(slices.Clone(order), e.name))
							}
						}
					}
					if len(seen)%4 > 0 {
						w.eases()
					}
					if n := len(seen); n%(len(worldStays)+1) == len(worldStays) {
						w.stops(time.Minute)
					} else {
						w.settles(n % len(worldStays))
					}
					f.adds(w)
				}
				orders = longer
			}
			if f.tells(t); f.plays == 0 {
				t.Error("no order is played")
			}
			t.Logf("%d orders played, %d states; new ones after each number of events: %v", played, len(seen), fresh)
		})
	}
}

type worldRule struct {
	verb     string
	from, to float64
	what     []string
}

func worldTime(seconds float64) time.Time {
	return leaseStart.Add(time.Duration(seconds * float64(time.Second)))
}

func playUnderWatch(s leaseScript, part uint32) *leaseWorld {
	w := newLeaseWorld(s.starts != "none", func() uint32 { return part })
	if s.beats > 0 {
		w.beats = time.Duration(s.beats * float64(time.Second))
	}
	if s.starts == "twin" {
		w.grants(worldOthers["twin"])
	}
	clock := func() float64 { return w.now.Sub(leaseStart).Seconds() }
	var rules []worldRule
	for line := range strings.SplitSeq(s.calls, ",") {
		words := strings.Fields(line)
		if len(words) == 0 {
			continue
		}
		verb, when, _ := strings.Cut(words[0], "@")
		from, to, isWindow := strings.Cut(when, "-")
		rule := worldRule{verb: verb, from: scriptSeconds(from), what: words[1:]}
		if isWindow {
			rule.to = scriptSeconds(to)
		}
		rules = append(rules, rule)
	}
	w.fate = func(w *leaseWorld, c *worldCall) bool {
		i := slices.IndexFunc(rules, func(r worldRule) bool {
			return r.verb == c.call.verb && clock() >= r.from-0.001 && (r.to == 0 || clock() <= r.to)
		})
		if i < 0 {
			return false
		}
		what := rules[i].what
		if rules[i].to == 0 {
			rules = slices.Delete(slices.Clone(rules), i, i+1)
		}
		at := func(text string) time.Time {
			if later, isLater := strings.CutPrefix(text, "+"); isLater {
				return w.now.Add(time.Duration(scriptSeconds(later) * float64(time.Second)))
			}
			return worldTime(scriptSeconds(text))
		}
		c.serves, c.answers = w.now.Add(worldLag), w.now.Add(2*worldLag)
		for i := 0; i < len(what); i++ {
			switch what[i] {
			case "quick":
			case "unsent":
				c.call.verb = ""
			case "stored":
				c.isStored = true
			case "nameless":
				c.isHidden = true
			case "lost":
				c.serves, c.answers = w.now.Add(worldSpare), w.now.Add(worldSpare)
			case "unheard":
				c.answers = w.now.Add(worldSpare)
			case "arrives":
				i++
				c.serves = at(what[i])
				c.answers = c.serves.Add(worldLag)
			case "answers":
				i++
				c.answers = at(what[i])
			case "waits":
				i++
				c.waits(time.Duration(scriptSeconds(what[i]) * float64(time.Second)))
			default:
				panic("no such word: " + what[i])
			}
		}
		if c.answers.Before(c.serves) {
			c.answers = c.serves
		}
		return true
	}
	w.connects()
	for step := range strings.SplitSeq(s.steps, ",") {
		at, what, _ := strings.Cut(strings.TrimSpace(step), " ")
		w.runs(worldTime(scriptSeconds(at)))
		w.watch.notes(w.now, "= %s", what)
		w.does(what)
	}
	w.runs(worldTime(s.until))
	w.fate = nil
	if w.runs(worldTime(s.until + 90)); w.isFaulty() || w.retakes {
		return w
	}
	if w.watch.ending {
		w.watch.atTheEnd(w.now, w.isMine() && !w.held.handedBack, w.held == nil || w.held.free)
		return w
	}
	if w.beats = worldBeat; !w.isOnline {
		w.connects()
	} else if w.beat.IsZero() || w.beat.After(w.now.Add(w.beats)) {
		w.beat = w.now.Add(w.beats)
	}
	if w.waitsOut(); len(w.finds()) == 0 {
		w.stands(time.Time{})
	}
	return w
}

func (w *leaseWorld) does(what string) {
	name, does, _ := strings.Cut(what, " ")
	switch {
	case what == "host claim":
		w.says(saysClaim)
	case what == "host force":
		w.says(saysForce)
	case what == "host release":
		w.says(saysRelease)
	case what == "host back":
		w.says(saysBack)
	case name == "receipt", name == "page":
		words := strings.Fields(does)
		c := &worldCall{call: leaseCall{verb: native.RoleCallVerbReceipt}, isServed: true, rights: w.changes}
		if name == "page" {
			c.call.verb = worldPage
		}
		if words[0] == native.RoleCatchupResultNotAllowed {
			c.page = w.lastEpoch
		} else {
			c.page = 1000 + uint64(scriptSeconds(words[0]))
		}
		result := words[len(words)-1]
		c.ends(result, 0)
		c.goes = w.watch.goes(w.now, roleCall{verb: c.call.verb, epoch: c.page})
		if w.watch.answered(w.now, c.goes, c.raw); result == native.RoleCatchupResultNotAllowed {
			w.takes(w.lease.isNotAllowed(w.changes, w.now))
			return
		}
		w.takes(w.lease.mailEnds(leaseMailEnd{epoch: c.page, rights: w.changes, result: result, isPage: name == "page"}, w.now))
	case what == "rights", what == "rights unseen", what == "rights seen":
		w.changesRights(what == "rights unseen")
	case what == "narrow", what == "full again":
		w.changesRights(what == "narrow")
	case what == "B back", what == "handed back":
		w.held.handedBack, w.held.isByWord = true, true
	case what == "cut":
		w.breaks(worldSpare)
	case what == "back":
		w.connects()
	case what == "break":
		w.breaks(time.Millisecond)
	case what == "owes", what == "paid":
		w.mail.owed = what == "owes"
		w.pumps()
	case what == "opens", what == "closes":
		w.mail.open = what == "opens"
		w.pumps()
	case what == "hides":
		w.hides = true
	case what == "retakes":
		w.retakes = true
	case what == "loses":
		w.loses = true
	case does == "takes":
		w.grants(worldOthers[name])
	case what == "free":
		w.held.free = true
	case what == "gone":
		w.held = nil
	case what == "save":
		w.saved = *w.held
	case what == "restored":
		w.marks()
		l := w.saved
		w.held = &l
		w.isRestored()
	case what == "push":
		w.push()
	case what == "remember":
		w.kept = nil
		if w.held != nil {
			w.kept = &native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: w.held.epoch, Holder: w.holder()}
		}
	case what == "old looks":
		w.old = w.kept
	case what == "own name":
		w.refusesOwn = true
	case what == "right again":
		w.old, w.refusesOwn = nil, false
	case what == "end now":
		w.ends(0)
	case what == "end":
		w.ends(time.Minute)
	default:
		panic("no such step: " + what)
	}
}

// The orders that have gone wrong on a version of the library, from the readings and the searches so far.
var worldScripts = []leaseScript{
	{name: "A1 the named wait of the last try is lost", starts: "none", beats: 0, calls: "claim@0 answers 8, claim@4 waits 60 answers 9", steps: "0 host claim, 15 host claim", until: 200},
	{name: "A2 a late look names the next holder", starts: "held", beats: 90, calls: "read@78 arrives 92", steps: "78 B takes, 78 push, 84 free, 84 host claim, 91 C takes", until: 200},
	{name: "B1 a late look after a refusal", starts: "held", beats: 90, calls: "read@10 arrives 24", steps: "10 B takes, 10 push, 16 host claim, 18 free, 18 host claim, 20 C takes", until: 120},
	{name: "B2 the last claim's refusal", starts: "held", beats: 90, calls: "claim@10 answers 18, claim@14 arrives 19", steps: "10 host claim, 13 C takes", until: 200},
	{name: "B3 a named wait after a late held", starts: "none", beats: 0, calls: "claim@0 answers 8, claim@4 waits 1800 answers 9", steps: "0 host claim, 15 host release, 18 host claim", until: 400},
	{name: "B4 an old claim won the epoch that a look names", starts: "none", beats: 90, calls: "claim@0 unheard, read@1-1799 lost, claim@1799 arrives +8", steps: "0 host claim, 3 host release, 1799.5 host claim, 1801 host release, 1801.6 end", until: 1870},
	{name: "B5 the refusal comes before the late held", starts: "none", beats: 90, calls: "claim@0 answers 12", steps: "0 host claim, 3 B takes", until: 120},
	{name: "C1 a look for an epoch that is over", starts: "held", beats: 90, calls: "claim@10 arrives 16, read@14 answers 18", steps: "10 host claim, 14 host force, 15.5 B takes", until: 200},
	{name: "C2 a look after a claim without an epoch is overtaken", starts: "held", beats: 90, calls: "read@10 arrives 22, read@10 quick, read@10 answers +5, claim@11 lost", steps: "10 B takes, 10 push, 11 gone, 11 host force, 21.5 C takes, 200 free, 201 break", until: 400},
	{name: "C3 an old look leaves out the epoch", starts: "held", beats: 90, calls: "claim@10 arrives +6, read@11 answers +3", steps: "10 host claim, 11 host force, 15.5 gone, 17 C takes", until: 200},
	{name: "C4 a claim by itself on a new connection", starts: "held", beats: 90, calls: "claim@82 lost, claim@86 arrives 93", steps: "82 host claim, 91 B takes, 200 free, 300 break", until: 330},
	{name: "D1 by force after an overtaken held", starts: "held", beats: 90, calls: "read@10 arrives 17.5, claim@15 answers +4", steps: "10 B takes, 10 push, 11 gone, 15.5 host force, 17 C takes", until: 200},
	{name: "D2 by force after a named wait", starts: "none", beats: 90, calls: "claim@0 waits 120", steps: "0 host claim, 1 host force, 5 B takes, 100 C takes", until: 330},
	{name: "D3 a look without an answer after a refusal", starts: "held", beats: 90, calls: "claim@82 lost, claim@86 arrives +4, read@91-99 lost", steps: "82 host claim, 90.5 B takes, 94 free", until: 330},
	{name: "D4 old answers to each look", starts: "held", beats: 90, calls: "", steps: "5 remember, 10 B takes, 10 push, 20 old looks, 130 right again", until: 330},
	{name: "D5 refused in the own name", starts: "held", beats: 90, calls: "", steps: "10 gone, 10 own name, 10 push, 11 host claim, 21 right again", until: 330},
	{name: "D6 a pending role that nobody claims", starts: "twin", beats: 14, calls: "claim@4 lost, claim@9 arrives 16", steps: "18 free", until: 500},
	{name: "D7 a hold after an overtaken refusal", starts: "held", beats: 90, calls: "claim@82 lost, claim@86 arrives 91", steps: "82 gone, 82 push, 90.5 B takes", until: 200},
	{name: "D8 softly after an overtaken held", starts: "held", beats: 90, calls: "claim@10 arrives 17, claim@14 answers +6", steps: "10 host claim, 16.4 B takes, 18.5 free", until: 200},
	{name: "D9 by force after an overtaken renewal", starts: "held", beats: 90, calls: "claim@10 arrives 17, claim@14 answers +6", steps: "10 host force, 16.4 B takes", until: 200},
	{name: "E1 one old look before a claim by force", starts: "held", beats: 90, calls: "claim@10 answers 10.3", steps: "5 gone, 5.5 remember, 10 push, 10.12 host force, 10.15 old looks, 11 right again", until: 200},
	{name: "E2 one old look at a heartbeat", starts: "none", beats: 90, calls: "", steps: "0 remember, 1 host claim, 85 old looks, 95 right again", until: 400},
	{name: "E3 a claim that waits goes after a loss", starts: "held", beats: 0, calls: "claim@0 arrives 1 answers 14.6, claim@4 answers 14.9, claim@9 waits 120 answers 15.1", steps: "1.2 host claim, 7.9 B takes", until: 330},
	{name: "V1 a claim by force waits, and a read names a holder", starts: "none", beats: 90, calls: "claim@0 waits 120", steps: "0 host force, 5 B takes, 100 C takes", until: 330},
	{name: "V2 refused in the own name, the host silent", starts: "held", beats: 90, calls: "", steps: "10 gone, 10 own name, 10 push, 200 right again", until: 400},
	{name: "V3 a held behind a new holder", starts: "none", beats: 90, calls: "claim@88 answers 92", steps: "88 host claim, 89 B takes", until: 330},
	{name: "V4 a held behind a holder that has gone", starts: "none", beats: 90, calls: "claim@88 answers 92", steps: "88 host claim, 89 B takes, 89.5 free", until: 330},
	{name: "V5 the library's own claim after a claim by force", starts: "held", beats: 90, calls: "claim@10 lost", steps: "10 host force, 12 B takes, 12 push", until: 200},
	{name: "X1 a refusal that names a newer holder", starts: "held", beats: 90, calls: "claim@82 lost, claim@86 arrives 92", steps: "10 B takes, 10 push, 82 host claim, 91 C takes", until: 170},
	{name: "V6 the library's claim is refused after no lease", starts: "held", beats: 90, calls: "claim@88 arrives 92", steps: "88 gone, 88 push, 91 B takes", until: 170},
	{name: "V7 the leases come back from a restore", starts: "held", beats: 90, calls: "claim@90 arrives 91", steps: "5 save, 89 gone, 90.5 restored", until: 400},
	{name: "V8 a read from before the word names the holder", starts: "held", beats: 90, calls: "read@90 arrives 97, read@90 quick, claim@90 waits 120", steps: "80 host release, 90.5 host force, 95 B takes", until: 400},
	{name: "V9 the epoch that a claim by force names", starts: "none", beats: 90, calls: "claim@10 waits 120", steps: "5 B takes, 10 host force, 20 C takes", until: 330},
	{name: "V10 a claim by force waits, and no read has named the holder", starts: "none", beats: 90, calls: "claim@0 waits 120", steps: "0 host claim, 1 host force, 100 B takes", until: 330},
	{name: "V11 a read names the older holder once more", starts: "held", beats: 90, calls: "claim@88 arrives 92", steps: "10 B takes, 10 push, 88 host claim, 91 C takes", until: 170},
	{name: "V12 a held behind another process", starts: "none", beats: 90, calls: "claim@88 answers 92", steps: "88 host claim, 89 twin takes, 200 free", until: 400},
	{name: "V13 a held after superseded, and no read is answered", starts: "held", beats: 90, calls: "claim@10 answers 14, read@11-60 lost", steps: "10 host claim, 11 B takes, 11 push", until: 80},
	{name: "V14 a restore brings an old lease back", starts: "held", beats: 90, calls: "", steps: "5 save, 10 B takes, 10 push, 84 restored", until: 200},
	{name: "V15 a restore, and then a claim by force", starts: "held", beats: 90, calls: "", steps: "5 save, 10 B takes, 10 push, 84 restored, 85 host force", until: 200},
	{name: "V16 old answers after a claim by force", starts: "held", beats: 90, calls: "", steps: "5 remember, 10 B takes, 10 push, 20 old looks, 30 host force, 130 right again", until: 330},
	{name: "V17 a refusal behind a holder that has gone", starts: "none", beats: 90, calls: "claim@88 answers 92", steps: "5 B takes, 88 host claim, 89 free", until: 330},
	{name: "V18 a refusal without a name", starts: "held", beats: 90, calls: "claim@10 arrives 17 nameless, claim@14 answers 17.5, read@17 lost, read@17 lost", steps: "10 host claim, 16.4 B takes", until: 85},
	{name: "K1 a release is carried out before a newer holder comes", starts: "held", beats: 90, calls: "release@10 answers 13, read@10 quick", steps: "10 host release, 11 B takes", until: 200},
	{name: "K2 a slow read shows the epoch as released", starts: "held", beats: 90, calls: "read@90 answers 93", steps: "85 save, 90.02 free, 90.06 restored", until: 300},
	{name: "P1 lost in place of pending", starts: "held", beats: 90, calls: "claim@10-60 lost", steps: "10 twin takes, 10.5 host force", until: 80},
	{name: "P2 a refusal overtaken by another process", starts: "held", beats: 90, calls: "claim@10 answers 14", steps: "10 B takes, 10 host claim, 12 twin takes, 12 push", until: 200},
	{name: "K3 no lease, asked before a renewal", starts: "held", beats: 90, calls: "read@90 arrives 91 answers 93, claim@90 answers 92", steps: "90.02 host claim, 90.1 gone", until: 300},
	{name: "V19 the service goes by an older lease, which is free", starts: "held", beats: 90, calls: "", steps: "5 save, 10 B takes, 10 push, 20 restored, 20.5 free, 21 host force", until: 200},
	{name: "V20 a hold, and the service goes by another's older lease", starts: "none", beats: 90, calls: "", steps: "0 B takes, 1 save, 2 free, 3 host claim, 80 restored", until: 330},
	{name: "V21 a hold, and the service goes by an older lease, which is free", starts: "none", beats: 90, calls: "", steps: "0 B takes, 1 save, 2 free, 3 host claim, 80 restored, 80.1 free", until: 330},
	{name: "R1 a held of an older lease, softly", starts: "held", beats: 90, calls: "", steps: "5 save, 10 B takes, 10 push, 84 restored, 85 host claim", until: 330},
	{name: "R3 superseded, and nobody has the role any more", starts: "held", beats: 90, calls: "", steps: "10 B takes, 10 free, 10 push", until: 330},
	{name: "R4 a claim beside a release", starts: "held", beats: 90, calls: "release@10 arrives 30, release@10 quick", steps: "10 host release, 11 host claim", until: 200},
	{name: "R7 a claim waits half an hour, and an earlier try has won", starts: "none", beats: 90, calls: "claim@0 arrives 6 answers 500, claim@5 waits 1800", steps: "0 host claim", until: 400},
	{name: "R15 a release waits, and the host claims", starts: "held", beats: 90, calls: "release@10 waits 60", steps: "10 host release, 11 host claim", until: 200},
	{name: "K4 another session takes a role that was handed back", starts: "held", beats: 90, calls: "claim@10 arrives 14", steps: "5 host back, 10 host force, 12 C takes", until: 200},
	{name: "W1 a look waits two minutes, and the host claims softly", starts: "held", beats: 0, calls: "read@10 waits 120, claim@20 quick", steps: "10 B takes, 10 push, 15 free, 20 host claim", until: 125},
	{name: "W2 a look says released, and a refusal from before comes later", starts: "none", beats: 90, calls: "claim@89 answers 92, read@90 answers 91", steps: "0 B takes, 0.5 host claim, 89.9 host claim, 89.97 free", until: 200},
	{name: "W3 a claim again soon after a refusal in the own name", starts: "none", beats: 90, calls: "", steps: "0 own name, 0.1 host claim, 3 right again, 8 gone, 8 push", until: 120},
	{name: "N1 a release waits, and the host claims again", starts: "held", beats: 90, calls: "release@10 waits 60", steps: "10 host release, 10.05 host claim", until: 200},
	{name: "N2 the rights are gone, and a new connection comes", starts: "held", beats: 90, calls: "release@20-25 waits 60", steps: "20 narrow, 30 break", until: 120},
	{name: "N3 the rights come back after a loss", starts: "held", beats: 90, calls: "", steps: "10 B takes, 10 push, 20 narrow, 25 free, 30 full again", until: 200},
	{name: "N4 the rights come back after a claim by force", starts: "none", beats: 90, calls: "", steps: "0 B takes, 0.5 host claim, 10 narrow, 12 host force, 14 full again", until: 200},
	{name: "N5 another session hands the role back", starts: "none", beats: 90, calls: "", steps: "0 B takes, 0.5 host claim, 60 B back", until: 200},
	{name: "N6 an outdated no lease comes after a released epoch", starts: "none", beats: 90, calls: "read@0.5 answers 5.9, read@5 answers 6", steps: "0 B takes, 0 free, 0.5 host force, 1.5 host force, 5.52 gone, 6 C takes", until: 120},
	{name: "N7 the release of a restored epoch waits half an hour", starts: "held", beats: 90, calls: "release@10-20 waits 1800", steps: "5 save, 10 gone, 10 push, 10.12 restored, 80 B takes, 100 host claim, 170 free", until: 500},
	{name: "N8 a claim that cannot be sent, and the refusal of an earlier try", starts: "held", beats: 90, calls: "claim@10 arrives 15.3, claim@15 quick, claim@15.2 unsent", steps: "10 host claim, 15.2 host claim, 15.25 B takes", until: 120},
	{name: "N9 a claim again, and the rights are gone for a time", starts: "held", beats: 90, calls: "", steps: "9.9 gone, 10 push, 10.08 narrow, 30 full again", until: 200},
	{name: "W4 lost without a name, and then the claim is refused", starts: "held", beats: 0, calls: "read@10-30 lost, claim@12 lost, claim@15 answers 22", steps: "10 B takes, 10 push, 12 host claim", until: 60},
	{name: "F1 a release waits, and the program ends", starts: "held", beats: 0, calls: "release@1 waits 12", steps: "1 host release, 1.2 end", until: 120},
	{name: "T1 five seconds of margin before the end", starts: "none", beats: 0, calls: "claim@0 arrives 12, claim@5 arrives +9.4, read@5 quick", steps: "0 host claim, 6 host release, 12.5 end", until: 80},
	{name: "T2 the refusal of an earlier try", starts: "none", beats: 90, calls: "claim@10 answers 16, claim@14 answers 18", steps: "5 B takes, 10 host claim, 13 free", until: 200},
	{name: "T3 an older holder last", starts: "held", beats: 90, calls: "read@10 answers 17, claim@15 answers 16", steps: "10 B takes, 10 push, 14 C takes, 15 host claim", until: 85},
	{name: "T4 the held first, and then the refusal", starts: "held", beats: 90, calls: "claim@10 arrives 17, claim@14 answers 17.5", steps: "10 host claim, 16.4 B takes", until: 85},
	{name: "J-K2.3 each hold is taken by the other process at once", starts: "twin", beats: 90, calls: "", steps: "0 retakes, 0.5 host claim", until: 600},
	{name: "J-K3.9 a hold, and the service names this process's older lease", starts: "held", beats: 90, calls: "", steps: "1 save, 5 host release, 7 host claim, 80 restored", until: 330},
	{name: "J-K3.11 a heartbeat finds nobody with a higher epoch", starts: "held", beats: 90, calls: "", steps: "20 B takes, 21 free", until: 330},
	{name: "J-K4.9 a claim by force is held up, and C takes the free role", starts: "none", beats: 90, calls: "claim@2 arrives 6", steps: "0 B takes, 1 free, 2 host force, 4 C takes", until: 200},
	{name: "J-K5.5a no try of a release has an answer for a minute, and B has the role", starts: "held", beats: 30, calls: "release@10-70 lost", steps: "10 host release, 12 B takes, 40 host claim", until: 300},
	{name: "J-K5.5b the same, and B lets the role go", starts: "held", beats: 30, calls: "release@10-70 lost", steps: "10 host release, 12 B takes, 36 free, 40 host claim", until: 300},
	{name: "J-K5.5c the same, and the claim gets the old epoch", starts: "held", beats: 30, calls: "release@10-70 lost", steps: "5 save, 10 host release, 12 B takes, 36 restored, 40 host claim", until: 300},
	{name: "J-K10.5a each claim is held, and each look names the epoch from before the loss", starts: "held", beats: 1, calls: "", steps: "5 remember, 10 gone, 10 push, 10.05 old looks", until: 400},
	{name: "J-K10.5b each claim is held, and each look says that nobody has the epoch from before the loss", starts: "held", beats: 1, calls: "", steps: "5 free, 5.01 remember, 5.02 gone, 5.02 push, 5.05 old looks", until: 400},
	{name: "J-K13.5 a held of the role that is gone, and then the refusal of its repeat", starts: "held", beats: 90, calls: "claim@10 answers 17, claim@14-16.9 answers 18", steps: "10 host claim, 13 B takes", until: 200},
	{name: "Y1 lost and then not allowed, and the rights are back after an hour", starts: "held", beats: 90, calls: "read@1-6.5 lost", steps: "1 B takes, 1 push, 2 cut, 3 host force, 7 narrow, 100 free, 3607 full again", until: 3800},
	{name: "Y2 superseded, and each look is not allowed", starts: "held", beats: 90, calls: "", steps: "1.9 B takes, 2 narrow", until: 1500},
	{name: "Y3 the release of a restored epoch has to wait half an hour and is carried out", starts: "held", beats: 90, calls: "release@800 lost, release@804-806.5 stored waits 1800", steps: "0.5 save, 1 host release, 799 restored, 800 host force", until: 2700},
	{name: "Y4 an older look names this process after the host's newer word by force", starts: "none", beats: 90, calls: "claim@0 unheard, read@5 answers 7, claim@7 arrives +0.01 answers +0.02", steps: "0 host claim, 1 host release, 5.5 B takes, 6 host force", until: 60},
	{name: "Y5 a second release while the host has a message open", starts: "held", beats: 0, calls: "release@1 waits 2", steps: "1 host release, 1.2 host claim, 4.9 opens, 5 host release, 12 closes", until: 40},
	{name: "Y6 a claim is told to wait a day", starts: "none", beats: 90, calls: "claim@0 waits 86400", steps: "0 host claim", until: 88000},
	{name: "Y7 the program ends with no time left", starts: "none", beats: 0, calls: "claim@0 lost", steps: "0 host claim, 1 host release, 1 end now", until: 20},
	{name: "Y8 the rights are back while a release has no answer", starts: "held", beats: 20, calls: "release@10-75 lost", steps: "10 narrow, 12 full again", until: 200},
	{name: "Y9 a look is told to wait after half an hour without an answer", starts: "held", beats: 90, calls: "read@90-1700 lost, read@1700 waits 1, read@1700-1800 lost", steps: "1 push", until: 1900},
	{name: "Y10 the program ends, nobody has the role, and the host still wants it", starts: "held", beats: 0, calls: "claim@20 arrives 20.5 answers 20.55, read@20 answers 20.2", steps: "10 B takes, 15 free, 20 break, 20.11 end", until: 90},
	{name: "Y11 the host claims under rights that the service has refused", starts: "held", beats: 0, calls: "release@1-1.9 waits 60", steps: "1 narrow, 2 host claim", until: 30},
	{name: "Y12 nobody has a pending role between two refusals", starts: "twin", beats: 90, calls: "", steps: "79 host claim, 90.03 free, 90.07 twin takes", until: 300},
	{name: "Y13 a look with a lower epoch beside a refusal in the known name", starts: "held", beats: 90, calls: "claim@82 lost, claim@86 arrives 92", steps: "1 C takes, 2 save, 3 B takes, 10 push, 82 host claim, 89 restored, 91 B takes", until: 200},
	{name: "Y14 two released epochs, and an older look names the first one", starts: "none", beats: 90, calls: "read@180 arrives 195.2, read@185 arrives 195.4, read@195 answers 196", steps: "0 C takes, 1 free, 2 remember, 3 B takes, 4 save, 5 D takes, 8 host claim, 178 restored, 195.1 free, 195.3 old looks, 195.5 right again", until: 300},
	{name: "Z1 lost and then not allowed, and the library stays silent", starts: "none", beats: 90, calls: "", steps: "0 B takes, 1 host claim, 10 narrow, 20 free, 3607 full again", until: 3800},
	{name: "Z2 a role that was handed back stays marked as such", starts: "held", beats: 90, calls: "", steps: "5 host back", until: 900},
	{name: "Z3 the host lets a pending role go", starts: "twin", beats: 90, calls: "", steps: "1 host claim, 10 host release", until: 900},
	{name: "Z4 a restore after the last look", starts: "held", beats: 90, calls: "", steps: "0.5 save, 1 host release, 900 restored", until: 2000},
	{name: "Z5 the program ends with a role that the host wants", starts: "held", beats: 90, calls: "", steps: "5 end", until: 60},
	{name: "Y15 a role that nobody has asked for is held, and a receipt is owed", starts: "held", beats: 90, calls: "claim@20 arrives 85", steps: "10 B takes, 10 push, 20 host claim, 21 owes, 80 free", until: 400},
	{name: "W84c a done from before the epoch came back", starts: "held", beats: 90, calls: "release@900 answers 906, read@900-904 quick, release@905 lost", steps: "0.5 save, 900 host release, 900.2 restored", until: 2000},
	{name: "W84d a look ends a soft claim", starts: "held", beats: 90, calls: "claim@10 lost, claim@15-60 lost", steps: "10 host claim, 20 B takes, 20 push", until: 300},
	{name: "W84e a claim waits, and another session takes the role", starts: "none", beats: 90, calls: "claim@0 waits 3600", steps: "0 host claim, 1000 B takes", until: 2000},
	{name: "R25-A1 a forgotten release leaves the mail off", starts: "held", beats: 90, calls: "release@1 lost, release@5 waits 1800", steps: "1 host release, 7 host claim", until: 1100},
	{name: "R25-A2 an overtaken held after the rights are back", starts: "none", beats: 90, calls: "claim@10-92 lost, claim@93 answers 102", steps: "0 rights unseen, 1 host claim, 10 rights seen, 96 B takes, 97 free", until: 900},
	{name: "R25-A3 a late done and a second restore", starts: "held", beats: 90, calls: "release@630 answers 738, release@631-750 lost", steps: "0.5 save, 1 host release, 629 restored, 719 restored", until: 1500},
	{name: "R25-A4 by force after a denial, and a read names this process", starts: "held", beats: 90, calls: "release@1 waits 10", steps: "1 page not_allowed, 2 host force", until: 700},
	{name: "R25-A5 the same epoch is released a second time", starts: "none", beats: 90, calls: "read@270 arrives 276, claim@275 answers 277", steps: "0 B takes, 0.1 save, 1 host claim, 2 free, 100 restored, 271 host claim, 275.5 free", until: 900},
	{name: "R25-A6 a claim brings an older hand-back to life", starts: "held", beats: 90, calls: "release@1 lost", steps: "1 host back, 2 host release, 3 host claim, 6.01 host release", until: 60},
	{name: "R25-A7 the pauses of a pending role after a new word", starts: "none", beats: 90, calls: "", steps: "80 twin takes, 81 host claim, 84 host claim, 89 free, 90.2 twin takes", until: 130},
	{name: "R25-A8 a loss of the old hold before the ending", starts: "held", beats: 90, calls: "claim@1 arrives 8.5, claim@6 answers 8", steps: "0.5 opens, 1 host claim, 1.5 B takes, 2 page 1 superseded, 5 C takes, 7 end, 8.3 free, 9 closes", until: 60},
	{name: "R25-P1 a read from before the word ends a claim by force", starts: "none", beats: 90, calls: "read@0 arrives 12 answers 14.5, claim@5 waits 36", steps: "0 host force, 3 host force, 6.6 B takes, 27 gone", until: 400},
	{name: "R25-P2 a refusal from before the word ends a claim by force", starts: "none", beats: 90, calls: "claim@1 answers 14.5, claim@6 waits 36", steps: "0 B takes, 1 host claim, 3 host force, 5 gone", until: 400},
	{name: "R25-P3 the leases are gone, and an older read names B", starts: "none", beats: 90, calls: "read@1 answers 14.5, claim@6 waits 36", steps: "0 B takes, 1 host force, 3 host force, 5 gone", until: 400},
	{name: "R25-Stale a late epoch is released at once, and its receipt is owed", starts: "held", beats: 90, calls: "claim@1 arrives 11 unheard, read@6 arrives 12 answers 20", steps: "1 host claim, 2 B takes, 4 owes, 5 host release, 6 receipt 1 superseded, 10 free", until: 120},
	{name: "R26-Y1 the claim has to wait, and the host does not hear who has the role", starts: "none", beats: 90, calls: "claim@110 waits 1800", steps: "0 B takes, 1 host claim, 95 rights unseen, 100 host claim, 110 rights seen", until: 800},
	{name: "R26-hold the host claims beside a hold and hears nothing new", starts: "held", beats: 90, calls: "", steps: "10 host claim", until: 300},
	{name: "R26-wait a look has to wait half an hour", starts: "held", beats: 90, calls: "read@90 waits 1800", steps: "1 push", until: 1500},
	{name: "R18-Q1 the rights are back, and a refusal crosses the release", starts: "held", beats: 90, calls: "claim@99-182.9 lost, claim@183 answers 190.3", steps: "80 B takes, 92 rights unseen, 93 host claim, 100 rights seen, 189 free", until: 900},
	{name: "R18-Q2 a heartbeat ends a soft wish whose claim has not gone", starts: "none", beats: 90, calls: "claim@0 stored waits 120", steps: "0 host claim, 10 host claim, 91 B takes, 91.05 push, 92 free", until: 900},
	{name: "R18-Q3 a second loss during the ending", starts: "held", beats: 90, calls: "claim@1 arrives 1.6 answers 1.65", steps: "1 break, 1.02 B takes, 1.25 C takes, 1.3 end, 1.5 free", until: 60},
	{name: "R18-Q4 a refusal under a restored epoch", starts: "held", beats: 90, calls: "claim@264.5 answers 270.3", steps: "5 C takes, 6 save, 7 B takes, 100 restored, 264.5 host claim, 265 free", until: 1200},
	{name: "R18-Q5 a loss without a name after one with a name", starts: "held", beats: 90, calls: "", steps: "9 B takes, 10 host force, 10.12 C takes, 10.12 hides", until: 60},
	{name: "R18-Q6 each connection is shorter than a heartbeat", starts: "held", beats: 90, calls: "release@800 lost, release@805 stored waits 1800", steps: "0.5 save, 1 host release, 799 restored, 800 host force, 808 break, 888 break, 968 break, 1048 break, 1128 break, 1208 break, 1288 break, 1368 break, 1448 break, 1528 break, 1608 break", until: 1650},
	{name: "R18-Q7 an open look moves the release", starts: "held", beats: 90, calls: "claim@1 arrives 1.3 answers 83, read@91 lost", steps: "0.5 owes, 1 break, 1.02 B takes, 1.13 free", until: 130},
	{name: "R18-six a renewal has to wait, and no look goes", starts: "held", beats: 90, calls: "claim@20 waits 1800", steps: "20 rights, 100 B takes", until: 900},
	{name: "W11a the claim of the host has to wait, and a look says that its hold is over", starts: "held", beats: 90, calls: "claim@20 waits 1800", steps: "10 B takes, 11 free, 20 host claim", until: 700},
	{name: "W11b the host has held nothing, and its claim has to wait", starts: "none", beats: 90, calls: "claim@20 waits 1800", steps: "10 B takes, 11 free, 20 host claim", until: 700},
}

func TestLeaseTheKnownOrdersUnderTheWatch(t *testing.T) {
	t.Parallel()
	for _, s := range slices.Concat(worldScripts, leaseCases, leaseTwinCases, leaseLowerCases, leaseReleasedCases, leaseFoundCases, leaseGapCases, leaseFreeCases) {
		t.Run(s.name, func(t *testing.T) {
			t.Parallel()
			f := newWorldFinds()
			for _, part := range []uint32{0, leaseWhole / 3, leaseWhole / 2, leaseWhole} {
				w := playUnderWatch(s, part)
				if f.adds(w); part == 0 && os.Getenv("SHOW") != "" {
					fmt.Printf("SHOW %s\n%s\nEND\n", s.name, strings.Join(w.watch.trace, "\n"))
				}
			}
			for _, wrong := range slices.Sorted(maps.Keys(f.counts)) {
				t.Errorf("%s, in %d of %d plays:\n%s\nEND", wrong, f.counts[wrong], f.plays, strings.Join(f.shortest[wrong], "\n"))
			}
		})
	}
}
