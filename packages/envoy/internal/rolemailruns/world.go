package rolemailruns

import (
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
	what string
	at   time.Time
}

type going struct {
	at     time.Time
	causes int
}

type sent struct {
	body   string
	at     time.Time
	rights string
}

const (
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

	wants    map[string]bool
	record   map[string]Answer
	saved    map[string]uint64
	asked    map[string]int
	told     map[string]Told
	toldAt   map[string]time.Time
	open     map[string]hostCall
	inWork   map[string]bool
	holdOpen map[string]sent
	mailOpen map[string]sent
	went     map[string]going
	causes   map[string]int
	beats    []time.Time
	beaten   bool // a heartbeat has gone out on this connection
	notUntil map[string]time.Time
	dead     map[string]bool
	savedIn  map[string]string
	heard    map[string]uint64 // the epoch of the last hold that the library heard of
	make     Start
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
	for _, a := range w.run.Faults {
		if a.Call == call {
			w.hits[call] = true
		}
		var first int
		if _, err := fmt.Sscanf(a.Call, key+" %d", &first); err != nil || n < first || n >= first+max(a.Fault.Times, 1) {
			continue
		}
		w.lastFault = time.Now().Add(a.Fault.After.d())
		w.say("     fault: %s", a.Fault.Name)
		return a.Fault
	}
	return Fault{}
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
			w.judgeAnswer(verb, l, under, epoch, copyOf, raw)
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
	if x == nil || x.released || x.session == otherSession || !w.live(x) {
		return
	}
	if !slices.ContainsFunc(w.mail[l], func(m *stored) bool { return !m.ended && w.sees(x.rights, l, m) }) {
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
		case !w.sees(rights, l, nil):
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

// Handle gives the host one message.
func (o *Outside) Handle(r Role, c native.RoleMailCopy, answer func(Answer)) {
	w := o.World
	w.mu.Lock()
	defer w.mu.Unlock()
	if o != w.out {
		return
	}
	l := w.letter(r)
	i := slices.IndexFunc(w.mail[l], func(m *stored) bool { return m.copy.Copy == c.Copy })
	if i < 0 {
		w.fail("order", "the host gets a message that role %s never had", l)
		return
	}
	m := w.mail[l][i]
	w.say("host gets %s", m.name)
	w.judgeHandle(l, m)
	w.host(o, l, m.name, answer, func() Answer {
		switch w.record[m.name] {
		case Handled:
			return HandledBefore
		case Never:
			return Never
		}
		w.asked[m.name]++
		switch {
		case m.kind == "put_off" && w.asked[m.name] <= 2:
			return NotNow
		case m.kind == "refused":
			w.record[m.name] = Never
			return Never
		}
		w.record[m.name] = Handled
		return Handled
	}, m.kind == "long" && w.record[m.name] == "")
}

// Gap tells the host that mail of the role expired or can have been lost, last at the time at.
func (o *Outside) Gap(r Role, at uint64, answer func(Answer)) {
	w := o.World
	w.mu.Lock()
	defer w.mu.Unlock()
	if o != w.out {
		return
	}
	l := w.letter(r)
	w.say("host gets a gap of %s", l)
	w.judgeGap(l, at)
	key := fmt.Sprintf("gap %s %d", l, at)
	w.host(o, l, key, answer, func() Answer {
		w.asked[key]++
		if w.asked[key] == 1 {
			return NotNow
		}
		w.saved[l], w.savedIn[l] = max(w.saved[l], at), o.env.Process
		return Handled
	}, false)
}

func (w *World) host(o *Outside, l, what string, answer func(Answer), decide func() Answer, long bool) {
	f := w.fault("host", l)
	if o, busy := w.open[l]; busy {
		w.fail("one at a time", "the host gets %s while it still has %s", what, o.what)
	}
	w.open[l] = hostCall{what, time.Now()}
	d := time.Second
	if long {
		d = 40 * time.Second
	}
	w.later(d, func() {
		w.mu.Lock()
		if o != w.out {
			w.mu.Unlock()
			return
		}
		if f.Name == "crash_before_record" {
			w.mu.Unlock()
			w.crash()
			return
		}
		a := decide()
		w.say("host answers %s: %s", what, a)
		if f.Name == "crash_after_record" {
			w.mu.Unlock()
			w.crash()
			return
		}
		delete(w.open, l)
		w.mu.Unlock()
		answer(a)
	})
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
	w.say("host is told: %s %s", l, t)
	if t == ToldNewer {
		return
	}
	w.judgeTold(l, t)
	w.told[l], w.toldAt[l] = t, time.Now()
}

func (w *World) crash() {
	w.mu.Lock()
	w.say("== the process ends")
	w.lastFault = time.Now()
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
	clear(w.open)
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
