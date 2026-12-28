package rolemailruns

import (
	"cmp"
	"encoding/json"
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
type Client interface {
	// Claim, Release and HandBack are the host's.
	Claim(r Role, byForce bool)
	Release(Role)
	HandBack(Role)
	// Rights is a new connection under other rights, which is up.
	Rights(rights string)
	// Down and Up are the connection's.
	Down()
	Up()
	// Push is a message on the live subject.
	Push(body []byte)
	// Stop is the program's orderly end: the client ends what is open, within a bound of its own,
	// and says the end of its process with the last heartbeat.
	Stop()
	// Crash ends the process: the client does nothing after it.
	Crash()
}

// Env is what one client is started with. Previous is the session that the process had before, or
// empty, and Roles are the roles that its host wants.
type Env struct {
	Session, Process, Previous, Rights string
	Roles                              []Role
}

// Start starts a client, which reaches everything outside it by out.
type Start func(out *Outside, env Env) Client

// Outside is the world as one client meets it. What a client does after its end is lost.
type Outside struct {
	*World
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

type lease struct {
	session, process string
	epoch            uint64
	rights           string
	released         bool
	handedBack       bool
	at               time.Time
}

type stored struct {
	name, kind string
	copy       native.RoleMailCopy
	ended      bool
	missed     bool
}

type hostCall struct {
	what    string
	place   uint64 // orders the role's messages and gaps
	number  int
	mood    mood
	decide  func() Answer
	answer  func(Answer) int
	fault   string
	off     bool
	failed  bool
	arrived bool
	begun   int // which beginning of the role's reading brought it
}

type going struct {
	at time.Time
	// used is how many causes earlier repeats have used up, and seen how many there were at the time.
	used, seen int
}

type sent struct {
	body   string
	at     time.Time
	rights string
}

const (
	silentAfter  = 2 * time.Minute // so long a role has no answer before the host is told
	gapPushes    = 5 * time.Minute // so long a gap counts as mail that waits
	otherSession = "01a2a80a-e8ad-7241-9081-1218b905fdad"
	sessionBase  = "01a2a80a-e8ad-7241-9081-1218b905fe"
)

// World is everything outside the library: the role service, the wire, the host and its record.
type World struct {
	mu     sync.Mutex
	events atomic.Int64
	data   Runs
	begin  time.Time
	run    Run
	bound  time.Duration
	client Client
	log    []string
	broken []string

	leases     map[string]*lease
	lastEpoch  uint64
	leasesLost time.Time
	mail       map[string][]*stored
	gapAt      map[string]uint64
	seq        uint64

	calls     int
	out       *Outside // the client that runs, nil for none
	processes int
	sessions  int
	stopping  bool
	ended     bool                 // the last heartbeat has gone out
	beat      map[string]time.Time // by session and process
	forced    map[string]time.Time // when the host last asked for the role by force
	brought   map[string]bool      // what a page brought in the present hold, connection and rights
	up        bool
	conn      int
	rights    string
	rightsAt  time.Time
	count     map[string]int
	hits      map[string]bool
	lastFault time.Time

	wants        map[string]bool
	record       map[string]Answer
	saved        map[string]uint64
	asked        map[string]int
	told         map[string]Told
	toldAt       map[string]time.Time
	open         map[string][]*hostCall // the host's row for each role
	working      map[string]bool        // a step of the host is under way
	back         map[string]int         // the last number that the host was given back
	underWay     map[string][]*hostCall // each "not now" that the library has not taken in yet
	waits        map[string]bool        // the messages that the host has put off and not handled since
	untaken      map[string]bool        // those of them whose answer the library has not taken in yet
	furthest     map[string]uint64
	taken        map[string]int       // how many "not now"s the library has taken in
	carried      map[string]int       // the highest number that a call has carried
	lastOff      map[string]time.Time // when the library took in the last answer since then
	offs         map[string]uint64    // the place of the first that was put off since then
	begun        map[string]int       // how often rule 9 began the role's reading anew
	gaveUp       map[string]time.Time // when the host gave the role up
	inWork       map[string]bool
	holdOpen     map[string]sent
	mailOpen     map[string]sent
	went         map[string]going
	causes       map[string]int
	asks         map[string]int       // the causes for a claim: a connection, rights, the host's word, a heartbeat
	claimedAgain map[string]time.Time // when an answer without a lease last let a claim go at once
	barred       map[string]bool      // the present rights got a not_allowed for the role
	mayClaim     map[string]bool      // since the last reconnect no claim of the role has gone
	noLease      map[string]bool      // the present epoch was answered claim_again: the reads of it are given up
	lastSent     map[string]time.Time
	supersededOf map[string]string
	steppedAt    map[string]time.Time            // when the role last came forward
	owed         map[string]map[string]time.Time // since when a call of the role waits for an answer that ends it
	pushedAt     map[string]time.Time
	supersededAt map[string]time.Time
	beats        []time.Time // since the last new connection
	beatCause    int
	beaten       bool // a heartbeat has gone out on this connection
	notUntil     map[string]time.Time
	dead         map[string]bool
	savedIn      map[string]string
	heard        map[string]uint64               // the epoch of the last hold that the library heard of
	unanswered   map[string]map[string]time.Time // since when a call of the role has no answer
	mayLose      map[string]bool                 // an answer has said that another session holds the role, or nobody
	make         Start
}

func (w *World) say(format string, args ...any) {
	w.log = append(w.log, fmt.Sprintf("%8.2f  ", time.Since(w.begin).Seconds())+fmt.Sprintf(format, args...))
}

func (w *World) fail(statement, format string, args ...any) {
	text := statement + ": " + fmt.Sprintf(format, args...)
	w.say("!!!! %s", text)
	w.broken = append(w.broken, text)
}

func (w *World) letter(r Role) string {
	for l, x := range w.data.World.Roles {
		if x.Project == r.Project && x.Role == r.Name {
			return l
		}
	}
	return ""
}

// Named is the role that the script calls by letter l.
func (w *World) Named(l string) Role {
	return Role{w.data.World.Roles[l].Project, w.data.World.Roles[l].Role}
}

// fault counts one call and returns the fault that this run puts there.
func (w *World) fault(kind, l string) Fault {
	key := strings.TrimSpace(kind + " " + l)
	w.count[key]++
	n := w.count[key]
	call := fmt.Sprintf("%s %d", key, n)
	if key == w.run.Stuck {
		w.hits[key] = true
		return Fault{Name: "request_lost"}
	}
	for _, a := range w.run.Faults {
		if a.Call == call {
			w.hits[call] = true
		}
		var first int
		if _, err := fmt.Sscanf(a.Call, key+" %d", &first); err != nil || n < first || n >= first+max(a.Fault.Times, 1) {
			continue
		}
		w.faultAt(time.Now().Add(a.Fault.After.d()))
		w.say("     fault: %s", a.Fault.Name)
		return a.Fault
	}
	return Fault{}
}

// faultAt moves the end of the run's faults to t, if that is later.
func (w *World) faultAt(t time.Time) {
	if t.After(w.lastFault) {
		w.lastFault = t
	}
}

func (w *World) sees(rights, l string, m *stored) bool {
	return rights != "narrow" || (l != "b" && (m == nil || m.kind != "hidden"))
}

// later runs f after d. No two events fall on one instant, since the order of timers that are due
// together is random: each comes two nanoseconds after the one that was asked for before it. A client
// that keeps to odd nanoseconds has no such pair with the world either.
func (w *World) later(d time.Duration, f func()) {
	time.AfterFunc(d+time.Duration(2*w.events.Add(1)), f)
}

// Call sends one request of the library: its verb, its body and the rights that its header states.
// The answer comes at most once.
func (o *Outside) Call(verb, rights string, body []byte, answer func([]byte)) {
	w := o.World
	w.mu.Lock()
	defer w.mu.Unlock()
	if o != w.out {
		return
	}
	role, epoch, copyOf, err := readCall(verb, body)
	l := w.letter(role)
	if err != nil || l == "" {
		w.fail("wire", "%s %s cannot be read: %v", verb, body, err)
		return
	}
	if w.calls++; w.calls >= mostCalls {
		if w.calls == mostCalls {
			w.fail("no spin", "%d calls go out in one run", mostCalls)
		}
		return
	}
	w.say("%s %s %s", verb, l, brief(verb, epoch, copyOf, body))
	f := w.fault(verb, l)
	w.judgeCall(verb, l, epoch, copyOf, string(body))
	if _, open := w.unanswered[l][verb+copyOf]; !open {
		w.unanswered[l][verb+copyOf] = time.Now()
	}
	if w.owed[l] == nil {
		w.owed[l] = map[string]time.Time{}
	}
	if _, open := w.owed[l][verb+copyOf]; !open {
		w.owed[l][verb+copyOf] = time.Now()
	}
	sentAt := time.Now()
	call := l + verb + copyOf
	w.lastSent[call] = sentAt
	if !w.up {
		return
	}
	conn, half, under := w.conn, w.data.World.AnswerAfter.d()/2, w.conn0()
	slow := w.data.World.Slow[verb+" "+l].d()
	reply := func(raw []byte, after time.Duration) {
		w.later(after, func() {
			w.mu.Lock()
			if o != w.out || conn != w.conn || !w.up {
				w.mu.Unlock()
				return
			}
			newest := w.lastSent[call].Equal(sentAt) // an earlier one was given up when its repeat went
			if newest && f.Name != "answer_unreadable" {
				delete(w.unanswered[l], verb+copyOf)
			}
			w.judgeAnswer(verb, l, under, epoch, copyOf, raw, newest)
			w.mu.Unlock()
			answer(raw)
		})
	}
	serve := func(after time.Duration, then func(raw []byte)) {
		w.later(after, func() {
			w.mu.Lock()
			raw := w.serve(verb, l, o.env, rights, body, w.forced[l], f.Name == "page_misses_one")
			w.mu.Unlock()
			then(raw)
		})
	}
	nothing := func([]byte) {}
	answered := func(raw []byte) { reply(raw, half+slow) }
	switch f.Name {
	case "request_lost":
	case "request_late":
		serve(f.After.d(), answered)
	case "request_twice":
		serve(half, answered)
		serve(half+time.Second, nothing)
	case "answer_lost":
		serve(half, nothing)
	case "answer_late":
		serve(half, func(raw []byte) { reply(raw, f.After.d()) })
	case "answer_unreadable":
		serve(half, func([]byte) { reply(unreadable(verb, body), half) })
	case "answer_unavailable":
		reply(unavailable(verb, f.After.d()), 2*half)
	case "connection_breaks":
		serve(half, nothing)
		w.later(half, w.breakConnection)
	default:
		serve(half, answered)
	}
}

func (w *World) breakConnection() {
	w.mu.Lock()
	if !w.up {
		w.mu.Unlock()
		return
	}
	w.say("== the connection breaks")
	w.up = false
	w.conn++
	clear(w.holdOpen)
	clear(w.mailOpen)
	clear(w.brought)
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
		w.up, w.beaten = true, false
		w.moves("")
		w.mu.Unlock()
		client.Up()
	})
}

func (w *World) push(l string) {
	x := w.leases[l]
	if x == nil || x.released || x.session == otherSession {
		return
	}
	gap := time.Since(time.UnixMilli(int64(w.gapAt[l]))) < gapPushes
	if !gap && !slices.ContainsFunc(w.mail[l], func(m *stored) bool { return !m.ended && w.sees(x.rights, l, m) }) {
		return
	}
	f := w.fault("push", l)
	body, _ := json.Marshal(map[string]any{"protocol": 1, "role": w.Named(l).Name, "holder_epoch": x.epoch})
	rights, conn, client := x.rights, w.conn, w.client
	w.later(w.data.World.AnswerAfter.d()/2, func() {
		w.mu.Lock()
		ok := f.Name != "push_lost" && w.up && conn == w.conn && rights == w.rights && client == w.client
		if ok {
			w.say("push %s", l)
			w.pushedAt[l] = time.Now()
			w.moves(l)
		}
		w.mu.Unlock()
		if ok {
			client.Push(body)
		}
	})
}

func (w *World) live(x *lease) bool {
	at, stands := w.beat[x.session+x.process]
	return x.session == otherSession || stands && time.Since(at) <= w.data.World.LiveFor.d()
}

func (w *World) nextEpoch() uint64 {
	w.lastEpoch = max(w.lastEpoch+1, uint64(time.Now().UnixMicro()))
	return w.lastEpoch
}

// serve is the role service, by INFRA-7055's rules.
func (w *World) serve(verb, l string, env Env, rights string, body []byte, sentAt time.Time, missOne bool) []byte {
	now := time.Now()
	x := w.leases[l]
	ends := func(result string) []byte {
		raw, err := native.EncodeRoleEndAnswer(native.RoleEndAnswer{Result: result})
		return must(raw, err)
	}
	holder := func() *native.RoleLeaseHolder {
		h := &native.RoleLeaseHolder{Session: x.session, ClientInstanceID: x.process, HolderState: native.HolderLive, HandedBack: x.handedBack}
		if !w.live(x) {
			h.HolderState = native.HolderGone
		}
		return h
	}
	_, epoch, copyOf, _ := readCall(verb, body)
	mine := x != nil && !x.released && x.session == env.Session && x.epoch == epoch
	switch verb {
	case native.RoleCallVerbClaim:
		req, _ := native.DecodeRoleClaimRequest(body)
		a := native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther}
		free := x == nil || x.released || x.handedBack && now.Sub(x.at) > w.data.World.LiveFor.d()
		same := !free && x.session == env.Session && x.process == env.Process
		last := !free && x.session == req.PreviousSessionID && x.process == env.Process
		switch {
		case !w.sees(rights, l, nil):
			a.Reason = native.RoleClaimRefusalNotAllowed
		case same && !x.handedBack:
			x.rights = rights
			a = native.RoleClaimAnswer{Result: native.RoleClaimResultHeld, HolderEpoch: x.epoch}
		case !free && !same && !last && w.live(x) && (req.Mode == native.RoleClaimModeSoft || req.IfEpoch != nil && *req.IfEpoch != x.epoch):
			a.Holder = holder()
		default:
			if x != nil && !x.released && x.session == otherSession && req.IfEpoch == nil && w.live(x) && x.at.After(sentAt) {
				w.fail("epoch", "a repeated claim by force takes role %s from a holder that came after the host's word", l)
			}
			x = &lease{session: env.Session, process: env.Process, epoch: w.nextEpoch(), rights: rights, at: now}
			w.leases[l] = x
			a = native.RoleClaimAnswer{Result: native.RoleClaimResultHeld, HolderEpoch: x.epoch}
			if now.Before(w.leasesLost) {
				delete(w.leases, l)
			}
		}
		w.say("     claim %s: %s %s", l, a.Result, a.Reason)
		return must(native.EncodeRoleClaimAnswer(a))
	case native.RoleCallVerbRead:
		a := native.RoleLeaseRead{Result: native.LeaseResultNoLease}
		switch {
		case !w.sees(rights, l, nil) && (x == nil || x.released || x.session != env.Session):
			a.Result = native.LeaseResultNotAllowed
		case x != nil && x.released:
			a = native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: x.epoch}
		case x != nil:
			a = native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: x.epoch, Holder: holder()}
		}
		return must(native.EncodeRoleLeaseRead(a))
	case native.RoleCallVerbCatchup:
		req, _ := native.DecodeRoleCatchupRequest(body)
		a := native.RoleCatchupAnswer{Result: native.RoleCatchupResultPage, Next: req.After, GapAt: w.gapAt[l]}
		switch {
		case !w.sees(rights, l, nil):
			a = native.RoleCatchupAnswer{Result: native.RoleCatchupResultNotAllowed}
		case x == nil:
			a = native.RoleCatchupAnswer{Result: native.RoleCatchupResultClaimAgain}
		case !mine:
			a = native.RoleCatchupAnswer{Result: native.RoleCatchupResultSuperseded}
		default:
			looked := 0
			for _, m := range w.mail[l] {
				if m.ended || m.copy.Seq <= req.After {
					continue
				}
				if looked == w.data.World.PageLooksAt {
					a.More = true
					break
				}
				looked++
				a.Next = m.copy.Seq
				if !w.sees(rights, l, m) {
					continue
				}
				if missOne {
					missOne, m.missed = false, true
					continue
				}
				c := m.copy
				c.Repeat = c.FirstAt < uint64(x.at.UnixMilli())
				a.Copies = append(a.Copies, c)
			}
		}
		return must(native.EncodeRoleCatchupAnswer(a))
	case native.RoleCallVerbRelease:
		req, _ := native.DecodeRoleReleaseRequest(body)
		switch {
		case x == nil:
			return ends(native.RoleEndResultClaimAgain)
		case !mine:
			return ends(native.RoleEndResultSuperseded)
		case req.Mode == native.RoleReleaseModeHandBack:
			x.handedBack, x.at = true, now
		default:
			x.released = true
		}
		return ends(native.RoleEndResultDone)
	}
	switch {
	case x == nil:
		return ends(native.RoleEndResultClaimAgain)
	case !mine:
		return ends(native.RoleEndResultSuperseded)
	}
	for _, m := range w.mail[l] {
		if m.copy.Copy == copyOf && !m.ended && w.sees(rights, l, m) {
			m.ended = true
			w.say("     %s ends by a %s", m.name, verb)
			w.judgeEnd(verb, m)
		}
	}
	return ends(native.RoleEndResultDone)
}

func (w *World) store(l, kind string) {
	w.seq++
	n := len(w.mail[l]) + 1
	name := fmt.Sprintf("%s%d", l, n)
	body := fmt.Sprintf(`{"event_id":%q,"source":"agent","source_event_id":%q,"topic":"notifications.role.reviewer","dedupe_key":%q,"issued_at":1,"payload_summary":%q,"trace_id":"trace","sender":{"session_id":"ses_a"}}`, name, name, name, name)
	switch kind {
	case "broken":
		body = body[:len(body)-1]
	case "newer":
		body = `{"format":2,` + body[1:]
	}
	m := &stored{name: name, kind: kind, copy: native.RoleMailCopy{
		Copy: fmt.Sprintf("%064x", w.seq), Seq: w.seq, FirstAt: uint64(time.Now().UnixMilli()),
		PublicationDigest: fmt.Sprintf("%064x", w.seq), OriginSubject: "envoy.roles.v1.send.session.ses_a.c", OriginProject: w.Named(l).Project, Body: body}}
	w.mail[l] = append(w.mail[l], m)
	w.say("%s is stored (%s)", name, kind)
}

// Handle gives the host one message. It returns false where the giving itself fails and the host has
// nothing: the library counts that as a "not now", and answer is not called. The call carries number, how many "not now"s of the role the
// library had taken in when it started, and answer gives that count back.
func (o *Outside) Handle(r Role, c native.RoleMailCopy, number int, answer func(Answer) int) bool {
	w := o.World
	w.mu.Lock()
	defer w.mu.Unlock()
	if o != w.out {
		return true
	}
	l := w.letter(r)
	i := slices.IndexFunc(w.mail[l], func(m *stored) bool { return m.copy.Copy == c.Copy })
	if i < 0 {
		w.fail("order", "the host gets a message that role %s never had", l)
		return true
	}
	m := w.mail[l][i]
	w.say("host gets %s with %d", m.name, number)
	w.judgeHandle(l, m)
	return w.host(o, l, &hostCall{what: m.name, place: 2 * m.copy.Seq, number: number, answer: answer, mood: moods[m.kind], decide: func() Answer {
		switch {
		case w.record[m.name] == Handled:
			return HandledBefore
		case m.kind == "refused":
			w.record[m.name] = Never
			return Never
		}
		w.judgeShown(l, m)
		w.record[m.name] = Handled
		return Handled
	}})
}

// Gap tells the host that mail of the role expired or can have been lost, last at the time at.
func (o *Outside) Gap(r Role, at uint64, number int, answer func(Answer) int) bool {
	w := o.World
	w.mu.Lock()
	defer w.mu.Unlock()
	if o != w.out {
		return true
	}
	l := w.letter(r)
	w.say("host gets a gap of %s with %d", l, number)
	w.judgeGap(l, at)
	key := fmt.Sprintf("gap %s %d", l, at)
	return w.host(o, l, &hostCall{what: key, place: 2*w.furthest[l] + 1, number: number, answer: answer, mood: mood{takes: 1, off: 1}, decide: func() Answer {
		w.saved[l], w.savedIn[l] = max(w.saved[l], at), o.env.Process
		return Handled
	}})
}

// mood is how the host takes a message: how many seconds it needs, and how often it does not take it.
// Where it fails, its call ends after its time whatever is open before it.
type mood struct {
	takes seconds
	off   int
	fails bool
}

var moods = map[string]mood{
	"plain": {takes: 1}, "hidden": {takes: 1}, "refused": {takes: 1}, "broken": {takes: 1}, "newer": {takes: 1},
	"long":     {takes: 40},
	"put_off":  {takes: 1, off: 2},
	"off_late": {takes: 6.2, off: 1},
	"fails":    {takes: 1, off: 2, fails: true},
}

// host puts one more call into the host's row for the role.
//
// The host works in steps. A step begins with the oldest open call, takes that one's time, and ends
// with an answer to each call that is open then, in order. From the first that the host puts off, it
// puts off each later one, and it shows none of them before it has the number back. A call that carries
// a lower number than that it puts off at once: the library started it before it knew.
func (w *World) host(o *Outside, l string, c *hostCall) bool {
	c.fault = w.fault("host", l).Name
	c.begun = w.begun[l]
	if len(w.open[l]) >= mostOpen {
		w.fail("the limits", "%d calls of role %s are with the host", len(w.open[l])+1, l)
	}
	w.judgeStart(l, c)
	w.furthest[l] = max(w.furthest[l], c.place/2)
	switch c.fault {
	case "host_not_given":
		w.say("the host does not get %s", c.what)
		c.begun, w.untaken[c.what] = w.begun[l], true
		w.judgeTaken(l, c, NotNow)
		return false
	case "host_fails":
		c.mood = mood{takes: 1, off: w.asked[c.what] + 1, fails: true}
	}
	w.open[l] = append(w.open[l], c)
	w.later(w.data.World.ArrivesAfter[l].d(), func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if o == w.out && slices.Contains(w.open[l], c) {
			w.arrives(o, l, c)
		}
	})
	return true
}

// arrives is the moment at which the host meets a call.
func (w *World) arrives(o *Outside, l string, c *hostCall) {
	c.arrived = true
	switch {
	case c.number < w.back[l]:
		w.later(0, func() {
			w.mu.Lock()
			w.putOff(o, l, []*hostCall{c})
		})
	case c.mood.fails && w.asked[c.what] < c.mood.off && w.record[c.what] == "":
		w.later(c.mood.takes.d(), func() {
			w.mu.Lock()
			if w.isOpen(l, c.what) {
				w.asked[c.what]++
				c.failed = true
			}
			w.putOff(o, l, append([]*hostCall{c}, w.behind(l, c)...))
		})
	default:
		w.work(o, l)
	}
}

// behind is every open call for a later message or gap than c's.
func (w *World) behind(l string, c *hostCall) []*hostCall {
	var out []*hostCall
	for _, x := range w.open[l] {
		if x.arrived && x.place > c.place {
			out = append(out, x)
		}
	}
	return out
}

// row is what the host works on: its open calls in order. With a "not now" on its way to the library,
// nothing behind that one is in it.
func (w *World) row(l string) []*hostCall {
	row := slices.SortedFunc(slices.Values(w.open[l]), func(x, y *hostCall) int { return cmp.Compare(x.place, y.place) })
	row = slices.DeleteFunc(row, func(c *hostCall) bool { return !c.arrived })
	return slices.DeleteFunc(row, func(c *hostCall) bool {
		return slices.ContainsFunc(w.underWay[l], func(x *hostCall) bool { return x.place < c.place })
	})
}

func (w *World) work(o *Outside, l string) {
	open := w.row(l)
	if w.working[l] || len(open) == 0 {
		return
	}
	w.working[l] = true
	first := open[0]
	if w.run.Stuck == "host "+l {
		return // the oldest call never ends, and nothing behind it is shown before it
	}
	w.later(first.mood.takes.d(), func() {
		w.mu.Lock()
		if o != w.out {
			w.mu.Unlock()
			return
		}
		w.working[l] = false
		row := w.row(l)
		off := false
		for _, c := range row {
			if !off && !c.mood.fails && w.asked[c.what] < c.mood.off && w.record[c.what] == "" {
				w.asked[c.what]++
				off = true
			}
			c.off = off
		}
		w.answers(o, l, row)
	})
}

func (w *World) putOff(o *Outside, l string, calls []*hostCall) {
	if o != w.out {
		w.mu.Unlock()
		return
	}
	calls = slices.DeleteFunc(calls, func(c *hostCall) bool { return !slices.Contains(w.open[l], c) })
	for _, c := range calls {
		c.off = true
	}
	w.answers(o, l, calls)
}

// answers gives the library the host's answer to each of calls, and unlocks w. The library takes each
// in after the time that is set for the role, and gives its number back for a "not now", and for a call
// that failed.
func (w *World) answers(o *Outside, l string, calls []*hostCall) {
	for _, c := range calls {
		if c.fault == "crash_before_record" {
			w.mu.Unlock()
			w.crash()
			return
		}
		a := NotNow
		if !c.off {
			a = c.decide()
		} else if w.record[c.what] == "" && !strings.HasPrefix(c.what, "gap") {
			w.waits[c.what] = true
			w.untaken[c.what] = true
		}
		w.say("host answers %s: %s", c.what, a)
		if c.fault == "crash_after_record" {
			w.mu.Unlock()
			w.crash()
			return
		}
		w.open[l] = slices.DeleteFunc(slices.Clone(w.open[l]), func(x *hostCall) bool { return x == c })
		if a == NotNow {
			w.underWay[l] = append(w.underWay[l], c)
		}
		w.later(w.data.World.TakenInAfter[l].d(), func() {
			w.mu.Lock()
			if o != w.out {
				w.mu.Unlock()
				return
			}
			w.judgeTaken(l, c, a)
			w.mu.Unlock()
			number := c.answer(a)
			w.mu.Lock()
			w.underWay[l] = slices.DeleteFunc(slices.Clone(w.underWay[l]), func(x *hostCall) bool { return x == c })
			if o != w.out || a != NotNow {
				w.mu.Unlock()
				return
			}
			if number != w.taken[l] {
				w.fail("the number", "the library gives %d back for %s, and it has taken in %d", number, c.what, w.taken[l])
			}
			w.back[l] = number
			// what came while the library did not know
			w.putOff(o, l, slices.DeleteFunc(w.behind(l, c), func(x *hostCall) bool { return x.number >= number }))
		})
	}
	w.work(o, l)
	w.mu.Unlock()
}

// Tell is a word of the library to its host about a role.
func (o *Outside) Tell(r Role, t Told) {
	w := o.World
	w.mu.Lock()
	defer w.mu.Unlock()
	if o != w.out {
		return
	}
	l := w.letter(r)
	if l == "" {
		return
	}
	w.say("host is told: %s %s", l, t)
	if t == ToldNewer {
		return
	}
	if t == ToldSilent {
		longest := time.Since(w.steppedAt[l]) // rule 13 counts from the role's last step
		if len(w.owed[l]) == 0 {
			longest = 0
		}
		for _, since := range w.owed[l] {
			longest = max(longest, time.Since(since))
		}
		if longest < silentAfter {
			w.fail("only what it has to hear", "the host is told that role %s has no answer, and it has waited for %v", l, longest)
		}
		return
	}
	w.judgeTold(l, t)
	if t != ToldHeld {
		row := slices.DeleteFunc(slices.Clone(w.open[l]), func(c *hostCall) bool { return !c.arrived })
		w.later(0, func() {
			w.mu.Lock()
			w.putOff(o, l, row)
		})
	}
	w.told[l], w.toldAt[l] = t, time.Now()
}

func (w *World) crash() {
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

// halt ends the client that runs, if one does. What it had open is gone.
func (w *World) halt() {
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
	w := o.World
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
	w.judgeBeat(end)
	if !w.up {
		return
	}
	conn, half, key := w.conn, w.data.World.AnswerAfter.d()/2, o.env.Session+o.env.Process
	serve := func(after time.Duration) {
		w.later(after, func() {
			w.mu.Lock()
			defer w.mu.Unlock()
			if end {
				delete(w.beat, key)
			} else {
				w.beat[key] = time.Now()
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
			w.mu.Unlock()
			answer(b, retry)
		})
	}
	good := Stands
	if end {
		good = Ended
	}
	switch f.Name {
	case "request_lost":
	case "request_late":
		serve(f.After.d())
	case "answer_lost":
		serve(half)
	case "answer_late":
		serve(half)
		reply(good, 0, f.After.d())
	case "answer_unreadable":
		serve(half)
		reply(Unreadable, 0, 2*half)
	case "answer_unavailable":
		reply(Unavailable, f.After.d(), 2*half)
	case "answer_refused":
		reply(Refused, 0, 2*half)
	case "connection_breaks":
		serve(half)
		w.later(half, w.breakConnection)
	default:
		serve(half)
		reply(good, 0, 2*half)
	}
}

// forget clears what the judge knows of a process that is gone.
func (w *World) forget() {
	for _, m := range []map[string]sent{w.holdOpen, w.mailOpen} {
		clear(m)
	}
	for _, m := range []map[string]int{w.back, w.taken, w.carried} {
		clear(m)
	}
	clear(w.open)
	clear(w.working)
	clear(w.waits)
	clear(w.barred)
	clear(w.mayClaim)
	clear(w.noLease)
	clear(w.lastSent)
	clear(w.supersededOf)
	clear(w.steppedAt)
	clear(w.owed)
	clear(w.pushedAt)
	clear(w.claimedAgain)
	clear(w.mayLose)
	for _, open := range w.unanswered {
		clear(open)
	}
	clear(w.underWay)
	clear(w.untaken)
	clear(w.lastOff)
	clear(w.offs)
	clear(w.brought)
	clear(w.heard)
	clear(w.inWork)
	clear(w.told)
	clear(w.went)
	clear(w.notUntil)
	clear(w.dead)
}

// start starts a client: in a new process, or with previous in the same process and a new session.
func (w *World) start(previous string) {
	w.mu.Lock()
	w.halt()
	if previous == "" {
		w.processes++
	} else {
		w.sessions++
	}
	env := Env{Session: w.session(), Process: fmt.Sprintf("process-%d", w.processes), Previous: previous, Rights: w.rights}
	for _, l := range slices.Sorted(maps.Keys(w.data.World.Roles)) {
		if w.wants[l] {
			env.Roles = append(env.Roles, w.Named(l))
		}
	}
	w.up, w.stopping, w.ended, w.beaten = true, false, false, false
	w.say("== %s starts in session %d", env.Process, w.sessions+1)
	o := &Outside{World: w, env: env}
	w.out = o
	w.mu.Unlock()
	client := w.make(o, env)
	w.mu.Lock()
	w.client = client
	w.mu.Unlock()
}

func (w *World) session() string { return fmt.Sprintf("%s%02x", sessionBase, w.sessions) }
