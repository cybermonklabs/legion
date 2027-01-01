package rolemailruns

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Answer is the host's answer to a message or a gap.
type Answer string

// The answers of a host.
const (
	Handled       Answer = "handled"
	HandledBefore Answer = "handled before"
	NotNow        Answer = "not now"
	Never         Answer = "never"
)

// Told is what the library tells its host of a role.
type Told string

// What a host is told.
const (
	ToldHeld       Told = "held"
	ToldPending    Told = "pending"
	ToldLost       Told = "lost"
	ToldNotAllowed Told = "not allowed"
	ToldNewer      Told = "a message waits for a newer release"
	ToldSilent     Told = "no answer"
)

// Role names a role as every call does.
type Role struct{ Project, Name string }

// Client is the library under test, in one process of the session. Each method returns at once.
//
// Claim, Release and HandBack are calls of the host. Down and Up say that the connection broke and that a new
// one stands, and Rights that a new one stands under other rights. Push is a message on the live subject.
// Stop is the program's orderly end: the client waits for what is open, for a bound of its own at most, and
// says the end of its process with the last heartbeat. Where within is above 0, the whole end has only so
// long. Crash ends the process, and the client does nothing after it.
type Client interface {
	Claim(r Role, byForce bool)
	Release(Role)
	HandBack(Role)
	Rights(rights string)
	Down()
	Up()
	Push(body []byte)
	Stop(within time.Duration)
	Crash()
}

// Env is what one client is started with. Previous is the session that the process had before, or
// empty, Roles are the roles that its host wants, and Refusal is the reason that its host gives where it
// answers Never.
type Env struct {
	Session, Process, Previous, Rights, Refusal string
	Roles                                       []Role
}

// Start starts a client, which reaches everything outside it by out.
type Start func(out *Outside, env Env) Client

// Outside is the world as one client meets it. What a client does after its end is lost.
type Outside struct {
	*world
	env Env
}

// Beat is the answer to a heartbeat.
type Beat string

// The answers to a heartbeat. Refused is an answer that says the request itself is wrong.
const (
	Stands      Beat = "stands"
	Ended       Beat = "ended"
	Unavailable Beat = "unavailable"
	Refused     Beat = "refused"
	Unreadable  Beat = "unreadable"
)

type going struct {
	at   time.Time
	used int
}

type sent struct {
	body   string
	at     time.Time
	rights string
}

const (
	goneAfter    = time.Hour
	silentAfter  = 2 * time.Minute
	gapPushes    = 5 * time.Minute
	otherSession = "01a2a80a-e8ad-7241-9081-1218b905fdad"
	sessionBase  = "01a2a80a-e8ad-7241-9081-1218b905fe"
)

type world struct {
	mu     sync.Mutex
	events atomic.Int64
	data   Runs
	begin  time.Time
	run    Run
	bound  time.Duration
	make   Start
	real   Service
	client Client
	log    []string
	broken []string

	of         map[string]*role
	lastEpoch  uint64
	leasesLost time.Time
	ownUntil   time.Time
	claimsWait time.Time
	otherGone  bool
	otherCame  bool
	seq        uint64

	calls   int
	count   map[string]int
	went    []*at
	inOrder int
	missed  bool
	acted   map[string]int
	// held are the faults that wait for an answer on the connection that stands, and free them for a later call when it breaks.
	held      []func()
	lastFault time.Time

	out       *Outside
	processes int
	sessions  int
	stopping  bool
	ended     bool
	beat      map[string]time.Time
	stoodAt   time.Time
	up        bool
	conn      int
	rights    string
	rightsAt  time.Time
	upAt      time.Time

	reconnects int
	beats      []time.Time
	beatCause  int
	beaten     bool
	beatAt     time.Time
	beatOwed   bool

	record map[string]Answer
	asked  map[string]int

	known
}

type role struct {
	shown   Shown
	lease   *lease
	written []lease
	mail    []*stored
	gapAt   uint64

	losses, next uint64
	lossesAt     map[uint64]uint64

	wanted bool
	forced time.Time
	gaveUp time.Time
	// askedAgain is when the host last asked for the role after it had let it go.
	askedAgain time.Time

	gapsSaved []uint64

	answers []answered

	turns        int
	begun        int
	period       int
	causes, asks int

	present
}

type reading struct {
	reached uint64
	over    bool
	losses  uint64
}

type namedGap struct {
	after, bound uint64
	came         bool
	isPassed     bool
}

type openClaim struct{ at, told time.Time }

type present struct {
	told Told

	open     []*hostCall
	underWay []*hostCall
	working  bool

	worksUntil time.Time

	gapsGiven []uint64
	gapsShown []uint64
	gapsKnown map[uint64]namedGap
	gapsDue   []uint64
	reading   reading
	unhanded  map[string]bool
	savedHere []uint64

	back, taken, carried, onWay int
	putOff                      *hostCall
	gapsOff                     []*hostCall
	olderGapOff                 bool
	lastOff, takenAt            time.Time

	heard, goes   uint64
	readFor       int
	mayHear       uint64
	goesBy        string
	goesAt        time.Time
	modeAt        time.Time
	handsBack     bool
	gone          uint64
	noLease       bool
	unsure        bool
	barred        bool
	shut          bool
	toldToClaim   bool
	claimDueAt    time.Time
	claimedAsTold time.Time
	claimedOn     int
	lost          bool
	askMode       string
	askAt         time.Time
	wordAt        time.Time
	twiceAt       time.Time
	isUp          bool
	claimMode     string
	claimsOut     []time.Time
	unsettled     []openClaim
	keptOpen      bool
	noneSince     bool
	askSent       bool
	heldSinceAsk  bool
	isGranted     bool
	askUnclear    bool
	mayLose       bool
	mayPend       bool
	mayBar        bool
	mayHearAgain  bool
	lostAgain     bool
	named, lostTo string
	toldNewer     bool
	silentAt      time.Time
	supersededOf  string
	supersededAt  time.Time
	mayReadAt     time.Time
	notAllowedAt  time.Time
	otherAt       time.Time
	isOthers      bool
	unreadAt      time.Time
	unreadEndAt   time.Time
	readAt        time.Time
	ownAt, whoAt  time.Time
	claimedAgain  time.Time
	// returnedAt is when a soft claim was last refused in the name of a session that has handed the role back.
	returnedAt time.Time

	holdOpen, mailOpen *sent
	unanswered, owed   map[string]time.Time
	began              map[string]time.Time
	besideFrom         time.Time
	steppedAt          time.Time
	ownSince           time.Time
	// pendsBy is when an answer last named another process of this session, or a live session that has handed the role back: a host that has
	// heard pending knows why the role stands until then.
	pendsBy    time.Time
	yields     bool
	givenUp    bool
	keeper     bool
	keeperRead bool
	ifEpoch    *uint64
	// found is the epoch that the first read after the host's last word has named, none where it says no_lease: a claim by force names it.
	found   *uint64
	isFound bool
	// foundNone says that the last read since that word said no_lease, mayForce that the claim for a word by force went softly for it, and
	// namelessAt is when that one was refused without a name: one claim by force without an epoch may follow.
	foundNone    bool
	mayForce     bool
	namelessAt   time.Time
	toldAt       time.Time
	newerTold    int
	pushedAt     time.Time
	beatCauses   int
	readCauses   int
	droppedAt    time.Time
	rowMayBeOver bool
	dropOpen     bool
	startFrom    time.Time
	idleAt       time.Time
	movedAt      time.Time
}

type known struct {
	goneAt                time.Time
	stoppedOn             standing
	stoppedAt             time.Time
	within                time.Duration
	beatNot               time.Time
	waits, untaken, ready map[string]bool
	decidedAt             map[string]time.Time
	pages                 int
	firstPages            map[string]int
	heldAtStop            map[string]bool
	brought               map[string][]native.RoleMailCopy
	ends                  map[string]uint64
	mayWait               map[string]time.Time

	sentAt   map[string]going
	lastSent map[string]time.Time
	// firstHere is when each call first went out on the connection that stands.
	firstHere map[string]time.Time
	notUntil  map[string]time.Time
	dead      map[string]bool
}

func (w *world) say(format string, args ...any) {
	w.log = append(w.log, fmt.Sprintf("%8.2f  ", time.Since(w.begin).Seconds())+fmt.Sprintf(format, args...))
}

func (w *world) fail(statement, format string, args ...any) {
	text := statement + ": " + fmt.Sprintf(format, args...)
	w.say("!!!! %s", text)
	w.broken = append(w.broken, text)
}

func (w *world) letter(r Role) string {
	for l, x := range w.data.World.Roles {
		if x.Project == r.Project && x.Role == r.Name {
			return l
		}
	}
	return ""
}

// Named is the role that the script calls by letter l.
func (w *world) Named(l string) Role {
	return Role{w.data.World.Roles[l].Project, w.data.World.Roles[l].Role}
}

type at struct {
	call string
	when time.Duration
	due  At
	can  map[string]bool
}

func (w *world) meets(a *at, name string) bool {
	a.can[name] = true
	f := a.due.Fault
	if f.Name != name || !w.isDue(a.due) {
		return false
	}
	w.acted[a.due.Call]++
	if w.run.Stuck == "" {
		w.say("     fault: %s", name)
		w.faultAt(time.Now().Add(f.After.d()))
	}
	return true
}

func (w *world) isDue(f At) bool {
	return w.run.Stuck != "" || w.acted[f.Call] < max(f.Fault.Times, 1)
}

func (w *world) fault(kind, l string) *at {
	key := strings.TrimSpace(kind + " " + l)
	w.count[key]++
	n := w.count[key]
	a := &at{call: fmt.Sprintf("%s %d", key, n), when: time.Since(w.begin), can: map[string]bool{}}
	w.went = append(w.went, a)
	if key == w.run.Stuck {
		a.due = At{Call: key, Fault: Fault{Name: "request_lost"}}
		w.acted[key]++
		return a
	}
	for _, f := range w.run.Faults {
		var first int
		if _, err := fmt.Sscanf(f.Call, key+" %d", &first); err == nil && n >= first && w.isDue(f) {
			a.due = f
			break
		}
	}
	return a
}

func (w *world) meetsAfter(a *at, name string, d time.Duration, holds func() bool, then func()) {
	due := a.due.Fault.Name == name && w.isDue(a.due)
	free := func() {
		if due {
			w.acted[a.due.Call]--
			due = false
		}
	}
	if due {
		w.acted[a.due.Call]++
		w.held = append(w.held, free)
	}
	w.later(d, func() {
		w.mu.Lock()
		free()
		acts := holds() && w.meets(a, name)
		w.mu.Unlock()
		if acts && then != nil {
			then()
		}
	})
}

func (w *world) faces(o *Outside, a *at, kind string, slow time.Duration) {
	conn, half := w.conn, w.data.World.AnswerAfter.d()/2
	stands := func() bool { return o == w.out && conn == w.conn && w.up }
	for _, f := range w.data.Faults {
		switch {
		case !slices.Contains(f.On, kind):
		case strings.HasPrefix(f.Name, "request_"):
			w.meets(a, f.Name)
		case strings.HasPrefix(f.Name, "answer_"):
			w.meetsAfter(a, f.Name, 2*half+slow, stands, nil)
		case f.Name == "connection_breaks":
			w.meetsAfter(a, f.Name, half, stands, w.breakConnection)
		}
	}
}

func (w *world) sees(rights, l string, m *stored) bool {
	return rights != "narrow" || (l != "b" && (m == nil || m.kind != "hidden"))
}

func (w *world) later(d time.Duration, f func()) {
	time.AfterFunc(d+time.Duration(2*w.events.Add(1)), f)
}

// Call sends one request of the library: its verb, its body and the rights that its header states.
// The answer comes at most once.
func (o *Outside) Call(verb, rights string, body []byte, answer func([]byte)) {
	w := o.world
	w.mu.Lock()
	defer w.mu.Unlock()
	if o != w.out {
		return
	}
	c, err := w.readCall(verb, body)
	if err != nil {
		w.fail("the limits", "%s %s cannot be read, or names no role of the file: %v", verb, body, err)
		return
	}
	if w.calls++; w.calls >= mostCalls {
		if w.calls == mostCalls {
			w.fail("the limits", "%d calls go out in one run", mostCalls)
		}
		return
	}
	c.at = time.Now()
	w.say("%s", c)
	f := w.fault(verb, c.l)
	w.judgeCall(c, rights)
	r, k, sentAt := w.of[c.l], c.key(), time.Now()
	c.period = r.period
	if _, open := r.unanswered[k]; !open && verb == native.RoleCallVerbClaim {
		w.judgeStill(c.l)
	}
	for _, open := range []map[string]time.Time{r.unanswered, r.owed} {
		if _, ok := open[k]; !ok {
			open[k] = sentAt
		}
	}
	if _, ok := r.began[k]; !ok {
		r.began[k] = sentAt
	}
	if w.lastSent[k].Before(w.upAt) {
		w.firstHere[k] = sentAt
	}
	w.lastSent[k] = sentAt
	if !w.up {
		return
	}
	conn, half, under := w.conn, w.data.World.AnswerAfter.d()/2, w.conn0()
	slow := w.data.World.Slow[verb+" "+c.l].d() + w.run.Script.Slow[verb+" "+c.l].d()
	reply := func(raw []byte, after time.Duration) {
		w.later(after, func() {
			w.mu.Lock()
			if o != w.out || conn != w.conn || !w.up {
				w.mu.Unlock()
				return
			}
			w.judgeAnswer(c, under, readAnswer(c, raw), w.lastSent[k].Equal(sentAt))
			w.mu.Unlock()
			answer(raw)
		})
	}
	misses := func(m *stored) bool {
		if r.putOff != nil {
			return false
		}
		due := f.due.Fault.Name == "page_misses_one" && w.isDue(f.due)
		stands := func() bool { return o == w.out && conn == w.conn && w.up }
		w.meetsAfter(f, "page_misses_one", half+slow, stands, func() {
			w.mu.Lock()
			m.missed = true
			w.mu.Unlock()
		})
		return due
	}
	serve := func(after time.Duration, then func(raw []byte)) {
		w.later(after, func() {
			w.mu.Lock()
			raw := w.serve(c, o.env, rights, r.forced, misses)
			w.mu.Unlock()
			then(raw)
		})
	}
	nothing := func([]byte) {}
	answered := func(raw []byte) { reply(raw, half+slow) }
	switch f.due.Fault.Name {
	case "request_lost":
	case "request_late":
		serve(f.due.Fault.After.d(), answered)
	case "request_twice":
		serve(half, answered)
		serve(half+time.Second, nothing)
	case "answer_lost":
		serve(half, nothing)
	case "answer_late":
		serve(half, func(raw []byte) { reply(raw, f.due.Fault.After.d()+slow) })
	case "answer_unreadable":
		serve(half, func([]byte) { reply(unreadable(c), half+slow) })
	case "answer_unavailable":
		w.later(half, func() {
			w.mu.Lock()
			w.say("     the service does nothing about this %s of %s", verb, c.l)
			w.mu.Unlock()
		})
		reply(unavailable(verb, f.due.Fault.After.d()), 2*half+slow)
	default:
		serve(half, answered)
	}
	w.faces(o, f, verb, slow)
	for _, name := range []string{"host_lets_go", "host_hands_back"} {
		w.meetsAfter(f, name, half, func() bool { return o == w.out && r.wanted }, func() { o.letGo(c.l, name == "host_hands_back") })
	}
}

func (o *Outside) letGo(l string, handBack bool) {
	w := o.world
	w.mu.Lock()
	if o != w.out || !w.of[l].wanted {
		w.mu.Unlock()
		return
	}
	w.say("== the host lets role %s go, handed back: %v", l, handBack)
	w.givesUp(l, handBack)
	client := w.client
	w.mu.Unlock()
	if handBack {
		client.HandBack(w.Named(l))
	} else {
		client.Release(w.Named(l))
	}
	w.gaveUp(l)
}

func (w *world) givesUp(l string, handBack bool) {
	w.moves(l)
	w.hostSpeaks(l)
	if handBack {
		w.of[l].asks++
		w.of[l].barred, w.of[l].shut = false, false
	}
	if w.of[l].wanted {
		w.of[l].wanted, w.of[l].gaveUp = false, time.Now()
		w.of[l].period++
	}
	w.of[l].handsBack, w.of[l].modeAt = handBack, time.Now()
	w.of[l].told, w.of[l].askMode, w.of[l].lost, w.of[l].askUnclear, w.of[l].ownSince = "", "", false, false, time.Time{}
	w.judgeGoes(l)
}

func (w *world) gaveUp(l string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.of[l].isUp = !w.of[l].wanted
}

func (w *world) hostSpeaks(l string) {
	r, now := w.of[l], time.Now()
	if r.wordAt.Equal(now) {
		r.twiceAt = now
	}
	r.wordAt, r.isUp = now, false
}

func (w *world) breakConnection() {
	w.mu.Lock()
	if !w.up {
		w.mu.Unlock()
		return
	}
	w.say("== the connection breaks")
	w.up = false
	w.conn++
	for _, free := range w.held {
		free()
	}
	w.held = nil
	w.giveUpOpen()
	client, out := w.client, w.out
	w.mu.Unlock()
	client.Down()
	w.later(w.data.World.ReconnectAfter.d(), func() {
		w.mu.Lock()
		if out != w.out || w.up {
			w.mu.Unlock()
			return
		}
		w.say("== it is up again")
		w.up, w.beaten, w.upAt = true, false, time.Now()
		w.wantsBeat()
		w.movesAll()
		w.mu.Unlock()
		client.Up()
	})
}

func (w *world) crash() {
	w.mu.Lock()
	w.say("== the process ends")
	w.faultAt(time.Now())
	w.halt()
	w.mu.Unlock()
	w.later(w.data.World.RestartAfter.d(), func() {
		w.mu.Lock()
		restart := w.out == nil && !w.stopping
		w.mu.Unlock()
		if restart {
			w.start("")
		}
	})
}

func (w *world) halt() {
	if w.out == nil {
		return
	}
	client := w.client
	w.out = nil
	w.up = false
	w.conn++
	w.forget()
	w.later(0, client.Crash)
}

// Heartbeat sends the session's heartbeat, or with end the last one of its process.
func (o *Outside) Heartbeat(end bool, answer func(Beat, time.Duration)) {
	w := o.world
	w.mu.Lock()
	defer w.mu.Unlock()
	if o != w.out {
		return
	}
	kind := "heartbeat"
	if end {
		kind = "end"
	}
	w.say("%s", kind)
	f := w.fault(kind, "")
	first := !w.ended
	w.judgeBeat(end)
	w.judgeAgain(o, end, first)
	if !w.up {
		return
	}
	conn, half, key := w.conn, w.data.World.AnswerAfter.d()/2, o.env.Session+o.env.Process
	under := w.reconnects
	serve := func(after time.Duration) {
		w.later(after, func() {
			w.mu.Lock()
			defer w.mu.Unlock()
			if end {
				delete(w.beat, key)
			} else {
				w.beat[key] = time.Now()
			}
			if w.real != nil {
				w.real.Beat(o.env.Session, o.env.Process, end)
			}
		})
	}
	reply := func(b Beat, retry, after time.Duration) {
		w.later(after, func() {
			w.mu.Lock()
			if o != w.out || conn != w.conn || !w.up {
				w.mu.Unlock()
				return
			}
			w.say("     %s: %s", kind, b)
			if b == Stands {
				w.stoodAt = time.Now()
			}
			if (b == Stands || b == Ended || b == Refused) && under == w.reconnects {
				w.beatOwed = false
			}
			if b == Unavailable && !end && under == w.reconnects {
				w.beatNot = time.Now().Add(min(retry, longestBeatWait))
			}
			w.mu.Unlock()
			answer(b, retry)
		})
	}
	good := Stands
	if end {
		good = Ended
	}
	switch f.due.Fault.Name {
	case "request_lost":
	case "request_late":
		serve(f.due.Fault.After.d())
	case "request_twice":
		serve(half)
		serve(half + time.Second)
		reply(good, 0, 2*half)
	case "answer_lost":
		serve(half)
	case "answer_late":
		serve(half)
		reply(good, 0, f.due.Fault.After.d())
	case "answer_unreadable":
		serve(half)
		reply(Unreadable, 0, 2*half)
	case "answer_unavailable":
		reply(Unavailable, f.due.Fault.After.d(), 2*half)
	case "answer_refused":
		reply(Refused, 0, 2*half)
	default:
		serve(half)
		reply(good, 0, 2*half)
	}
	w.faces(o, f, kind, 0)
}

type standing struct{ conn, reconnects int }

func (w *world) standing() standing { return standing{w.conn, w.reconnects} }

func (w *world) forget() {
	for _, r := range w.of {
		r.present = present{unanswered: map[string]time.Time{}, owed: map[string]time.Time{}, unhanded: map[string]bool{}, gapsKnown: map[uint64]namedGap{}, began: map[string]time.Time{}, steppedAt: time.Now()}
	}
	w.known = known{
		waits: map[string]bool{}, untaken: map[string]bool{}, decidedAt: map[string]time.Time{}, brought: map[string][]native.RoleMailCopy{}, firstPages: map[string]int{}, heldAtStop: map[string]bool{}, ready: map[string]bool{}, ends: map[string]uint64{}, mayWait: map[string]time.Time{},
		sentAt: map[string]going{}, lastSent: map[string]time.Time{}, firstHere: map[string]time.Time{}, notUntil: map[string]time.Time{}, dead: map[string]bool{},
	}
}

func (w *world) giveUpOpen() {
	for _, r := range w.of {
		r.holdOpen, r.mailOpen = nil, nil
	}
	clear(w.brought)
}

func (w *world) start(previous string) {
	w.mu.Lock()
	w.halt()
	if previous == "" {
		w.processes++
	} else {
		w.sessions++
	}
	env := Env{Session: w.session(), Process: fmt.Sprintf("process-%d", w.processes), Previous: previous, Rights: w.rights, Refusal: w.data.World.Refusal}
	for _, l := range slices.Sorted(maps.Keys(w.data.World.Roles)) {
		if w.of[l].wanted {
			w.of[l].askMode, w.of[l].heldSinceAsk = native.RoleClaimModeSoft, true
			env.Roles = append(env.Roles, w.Named(l))
		}
	}
	w.up, w.stopping, w.ended, w.beaten, w.upAt = true, false, false, false, time.Now()
	w.stoodAt = w.upAt
	w.say("== %s starts in session %d", env.Process, w.sessions+1)
	o := &Outside{world: w, env: env}
	w.out = o
	w.wantsBeat()
	w.mu.Unlock()
	client := w.make(o, env)
	w.mu.Lock()
	w.client = client
	w.mu.Unlock()
}

func (w *world) session() string { return fmt.Sprintf("%s%02x", sessionBase, w.sessions) }

func (w *world) comes(what string) {
	if want := w.run.Script.Seen; w.inOrder < len(want) && want[w.inOrder] == what {
		w.inOrder++
	}
}

func (w *world) faultAt(t time.Time) {
	if t.After(w.lastFault) {
		w.lastFault = t
	}
}
