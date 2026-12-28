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
	// Stop is the program's orderly end: the client waits for what is open, for a bound of its own at
	// most, and says the end of its process with the last heartbeat. Where within is above 0, the whole
	// end has only so long.
	Stop(within time.Duration)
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
	number     int
	copy       native.RoleMailCopy
	ended      bool
	missed     bool
}

type hostCall struct {
	what    string
	place   uint64
	number  int
	mood    mood
	decide  func() Answer
	answer  func(Answer) int
	fault   string
	off     bool
	failed  bool
	arrived bool
	message int
	begun   int
}

type answered struct {
	message int
	answer  Answer
}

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
	client Client
	log    []string
	broken []string

	of         map[string]*role
	lastEpoch  uint64
	leasesLost time.Time
	seq        uint64

	calls     int
	count     map[string]int
	hits      map[string]bool
	lastFault time.Time

	out       *Outside
	processes int
	sessions  int
	stopping  bool
	ended     bool
	beat      map[string]time.Time
	up        bool
	conn      int
	rights    string
	rightsAt  time.Time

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
	lease *lease
	mail  []*stored
	gapAt uint64

	wanted  bool
	forced  time.Time
	gaveUp  time.Time
	saved   uint64
	savedIn string
	answers []answered

	furthest     uint64
	begun        int
	causes, asks int

	present
}

type present struct {
	told   Told
	toldAt time.Time

	open     []*hostCall
	underWay []*hostCall
	working  bool

	back, taken, carried, onWay int
	putOffAt                    *uint64
	lastOff                     time.Time

	heard, goes  uint64
	readFor      int
	mayHear      uint64
	handsBack    bool
	gone         bool
	noLease      bool
	unsure       bool
	barred       bool
	mayClaim     bool
	lost         bool
	asked        string
	mayLose      bool
	supersededOf string
	supersededAt time.Time
	claimedAgain time.Time

	holdOpen, mailOpen *sent
	unanswered, owed   map[string]time.Time
	steppedAt          time.Time
	newerTold          int
	pushedAt           time.Time
}

type known struct {
	goneAt                         time.Time
	beatNot                        time.Time
	waits, untaken, brought, ready map[string]bool
	// ends holds, for each message whose receipt or refusal the library owes and that is not settled, the
	// epoch that the last one named, or 0 while none went out.
	ends map[string]uint64
	// mayWait is how long the library may wait with a call for which the service named a wait.
	mayWait map[string]time.Time

	went     map[string]going
	lastSent map[string]time.Time
	notUntil map[string]time.Time
	dead     map[string]bool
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

func (w *world) fault(kind, l string) Fault {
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

func (w *world) faultAt(t time.Time) {
	if t.After(w.lastFault) {
		w.lastFault = t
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
	role, epoch, copyOf, err := readCall(verb, body)
	l := w.letter(role)
	if err != nil || l == "" {
		w.fail("the limits", "%s %s cannot be read, or names no role of the file: %v", verb, body, err)
		return
	}
	if w.calls++; w.calls >= mostCalls {
		if w.calls == mostCalls {
			w.fail("the limits", "%d calls go out in one run", mostCalls)
		}
		return
	}
	w.say("%s %s %s", verb, l, brief(verb, epoch, copyOf, body))
	f := w.fault(verb, l)
	w.judgeCall(verb, l, epoch, copyOf, string(body))
	if _, open := w.of[l].unanswered[verb+copyOf]; !open {
		w.of[l].unanswered[verb+copyOf] = time.Now()
	}
	if _, open := w.of[l].owed[verb+copyOf]; !open {
		w.of[l].owed[verb+copyOf] = time.Now()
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
			newest := w.lastSent[call].Equal(sentAt)
			if newest && f.Name != "answer_unreadable" {
				delete(w.of[l].unanswered, verb+copyOf)
			}
			w.judgeAnswer(verb, l, under, epoch, copyOf, readsAfter(verb, body), raw, newest)
			w.mu.Unlock()
			answer(raw)
		})
	}
	serve := func(after time.Duration, then func(raw []byte)) {
		w.later(after, func() {
			w.mu.Lock()
			raw := w.serve(verb, l, o.env, rights, body, w.of[l].forced, f.Name == "page_misses_one")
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
		serve(half, func(raw []byte) { reply(raw, f.After.d()+slow) })
	case "answer_unreadable":
		serve(half, func([]byte) { reply(unreadable(verb, body), half+slow) })
	case "answer_unavailable":
		reply(unavailable(verb, f.After.d()), 2*half+slow)
	case "connection_breaks":
		serve(half, nothing)
		w.later(half, w.breakConnection)
	case "host_lets_go", "host_hands_back":
		serve(half, answered)
		w.later(half, func() { o.letGo(l, f.Name == "host_hands_back") })
	default:
		serve(half, answered)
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
}

func (w *world) givesUp(l string, handBack bool) {
	w.moves(l)
	w.of[l].wanted, w.of[l].gaveUp = false, time.Now()
	w.of[l].handsBack, w.of[l].gone = handBack, false
	w.of[l].told = ""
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
		w.up, w.beaten = true, false
		w.movesAll()
		w.mu.Unlock()
		client.Up()
	})
}

func (w *world) push(l string) {
	x := w.of[l].lease
	if x == nil || x.released || x.session == otherSession {
		return
	}
	gap := time.Since(time.UnixMilli(int64(w.of[l].gapAt))) < gapPushes
	if !gap && !slices.ContainsFunc(w.of[l].mail, func(m *stored) bool { return !m.ended && w.sees(x.rights, l, m) }) {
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
			w.of[l].pushedAt = time.Now()
			w.moves(l)
		}
		w.mu.Unlock()
		if ok {
			client.Push(body)
		}
	})
}

func (w *world) live(x *lease) bool {
	at, stands := w.beat[x.session+x.process]
	return x.session == otherSession || stands && time.Since(at) <= w.data.World.LiveFor.d()
}

func (w *world) nextEpoch() uint64 {
	w.lastEpoch = max(w.lastEpoch+1, uint64(time.Now().UnixMicro()))
	return w.lastEpoch
}

func (w *world) serve(verb, l string, env Env, rights string, body []byte, sentAt time.Time, missOne bool) []byte {
	now := time.Now()
	x := w.of[l].lease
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
			w.of[l].lease = x
			a = native.RoleClaimAnswer{Result: native.RoleClaimResultHeld, HolderEpoch: x.epoch}
			if now.Before(w.leasesLost) {
				w.of[l].lease = nil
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
		a := native.RoleCatchupAnswer{Result: native.RoleCatchupResultPage, Next: req.After, GapAt: w.of[l].gapAt}
		switch {
		case !w.sees(rights, l, nil):
			a = native.RoleCatchupAnswer{Result: native.RoleCatchupResultNotAllowed}
		case x == nil:
			a = native.RoleCatchupAnswer{Result: native.RoleCatchupResultClaimAgain}
		case !mine:
			a = native.RoleCatchupAnswer{Result: native.RoleCatchupResultSuperseded}
		default:
			looked := 0
			for _, m := range w.of[l].mail {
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
	for _, m := range w.of[l].mail {
		if m.copy.Copy == copyOf && !m.ended && w.sees(rights, l, m) {
			m.ended = true
			w.say("     %s ends by a %s", m.name, verb)
			w.judgeEnd(verb, m)
		}
	}
	return ends(native.RoleEndResultDone)
}

func (w *world) store(l, kind string) {
	w.seq++
	n := len(w.of[l].mail) + 1
	name := fmt.Sprintf("%s%d", l, n)
	body := fmt.Sprintf(`{"event_id":%q,"source":"agent","source_event_id":%q,"topic":"notifications.role.reviewer","dedupe_key":%q,"issued_at":1,"payload_summary":%q,"trace_id":"trace","sender":{"session_id":"ses_a"}}`, name, name, name, name)
	switch kind {
	case "broken":
		body = body[:len(body)-1]
	case "newer":
		body = `{"format":2,` + body[1:]
	}
	m := &stored{name: name, number: n, kind: kind, copy: native.RoleMailCopy{
		Copy: fmt.Sprintf("%064x", w.seq), Seq: w.seq, FirstAt: uint64(time.Now().UnixMilli()),
		PublicationDigest: fmt.Sprintf("%064x", w.seq), OriginSubject: "envoy.roles.v1.send.session.ses_a.c", OriginProject: w.Named(l).Project, Body: body}}
	w.of[l].mail = append(w.of[l].mail, m)
	w.say("%s is stored (%s)", name, kind)
}

// Handle gives the host one message. The call carries number, how many "not now"s of the role the library
// had taken in when it started, and answer gives that count back. It returns false where the giving itself
// fails: the host has nothing, answer is not called, and the library counts a "not now".
func (o *Outside) Handle(r Role, c native.RoleMailCopy, number int, answer func(Answer) int) bool {
	w := o.world
	w.mu.Lock()
	defer w.mu.Unlock()
	if o != w.out {
		return true
	}
	l := w.letter(r)
	i := -1
	if l != "" {
		i = slices.IndexFunc(w.of[l].mail, func(m *stored) bool { return m.copy.Copy == c.Copy })
	}
	if i < 0 {
		w.fail("the limits", "the host gets a message that role %s never had", r)
		return true
	}
	m := w.of[l].mail[i]
	w.say("host gets %s with %d", m.name, number)
	w.judgeHandle(l, m)
	return w.host(o, l, &hostCall{what: m.name, message: m.number, place: 2 * m.copy.Seq, number: number, answer: answer, mood: moods[m.kind], decide: func() Answer {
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
	w := o.world
	w.mu.Lock()
	defer w.mu.Unlock()
	if o != w.out {
		return true
	}
	l := w.letter(r)
	if l == "" {
		w.fail("the limits", "the host gets a gap of %s, which is no role of the file", r)
		return true
	}
	w.say("host gets a gap of %s with %d", l, number)
	key := fmt.Sprintf("gap %s %d", l, at)
	w.judgeGap(l, key, at)
	return w.host(o, l, &hostCall{what: key, place: 2*w.of[l].furthest + 1, number: number, answer: answer, mood: mood{takes: 1, off: 1}, decide: func() Answer {
		w.of[l].saved, w.of[l].savedIn = max(w.of[l].saved, at), o.env.Process
		return Handled
	}})
}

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

func (w *world) host(o *Outside, l string, c *hostCall) bool {
	c.fault = w.fault("host", l).Name
	c.begun = w.of[l].begun
	if len(w.of[l].open) >= mostOpen {
		w.fail("the limits", "%d calls of role %s are with the host", len(w.of[l].open)+1, l)
	}
	w.judgeStart(l, c)
	w.of[l].furthest = max(w.of[l].furthest, c.place/2)
	switch c.fault {
	case "host_not_given":
		w.say("the host does not get %s", c.what)
		c.begun, w.untaken[c.what] = w.of[l].begun, true
		w.judgeTaken(l, c, NotNow)
		return false
	case "host_fails":
		c.mood = mood{takes: 1, off: w.asked[c.what] + 1, fails: true}
	}
	w.of[l].open = append(w.of[l].open, c)
	w.later(w.data.World.ArrivesAfter[l].d(), func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if o == w.out && slices.Contains(w.of[l].open, c) {
			w.arrives(o, l, c)
		}
	})
	return true
}

func (w *world) arrives(o *Outside, l string, c *hostCall) {
	c.arrived = true
	switch {
	case c.number < w.of[l].back:
		w.later(0, func() {
			w.mu.Lock()
			w.putOff(o, l, []*hostCall{c})
		})
	case w.fails(c):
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

func (w *world) behind(l string, c *hostCall) []*hostCall {
	var out []*hostCall
	for _, x := range w.of[l].open {
		if x.arrived && x.place > c.place {
			out = append(out, x)
		}
	}
	return out
}

func (w *world) row(l string) []*hostCall {
	row := slices.SortedFunc(slices.Values(w.of[l].open), func(x, y *hostCall) int { return cmp.Compare(x.place, y.place) })
	row = slices.DeleteFunc(row, func(c *hostCall) bool { return !c.arrived })
	row = slices.DeleteFunc(row, func(c *hostCall) bool {
		return slices.ContainsFunc(w.of[l].underWay, func(x *hostCall) bool { return x.place < c.place })
	})
	if i := slices.IndexFunc(row, w.fails); i >= 0 {
		row = row[:i]
	}
	return row
}

// fails says that the host's call c fails 1 second after it arrived, whatever is open before it.
func (w *world) fails(c *hostCall) bool {
	return c.mood.fails && w.asked[c.what] < c.mood.off && w.record[c.what] == ""
}

func (w *world) work(o *Outside, l string) {
	open := w.row(l)
	if w.of[l].working || len(open) == 0 {
		return
	}
	w.of[l].working = true
	first := open[0]
	if w.run.Stuck == "host "+l {
		return
	}
	w.later(first.mood.takes.d(), func() {
		w.mu.Lock()
		if o != w.out {
			w.mu.Unlock()
			return
		}
		w.of[l].working = false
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

func (w *world) putOff(o *Outside, l string, calls []*hostCall) {
	if o != w.out {
		w.mu.Unlock()
		return
	}
	calls = slices.DeleteFunc(calls, func(c *hostCall) bool { return !slices.Contains(w.of[l].open, c) })
	for _, c := range calls {
		c.off = true
	}
	w.answers(o, l, calls)
}

func (w *world) answers(o *Outside, l string, calls []*hostCall) {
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
		w.of[l].answers = append(w.of[l].answers, answered{c.message, a})
		if c.fault == "crash_after_record" {
			w.mu.Unlock()
			w.crash()
			return
		}
		w.of[l].open = slices.DeleteFunc(slices.Clone(w.of[l].open), func(x *hostCall) bool { return x == c })
		if a == NotNow {
			w.of[l].underWay = append(w.of[l].underWay, c)
		}
		w.of[l].onWay++
		w.later(w.data.World.TakenInAfter[l].d(), func() {
			w.mu.Lock()
			if o != w.out {
				w.mu.Unlock()
				return
			}
			w.of[l].onWay--
			w.judgeTaken(l, c, a)
			w.mu.Unlock()
			number := c.answer(a)
			w.mu.Lock()
			w.of[l].underWay = slices.DeleteFunc(slices.Clone(w.of[l].underWay), func(x *hostCall) bool { return x == c })
			if o != w.out || a != NotNow {
				w.mu.Unlock()
				return
			}
			if number != w.of[l].taken {
				w.fail("the number", "the library gives %d back for %s, and it has taken in %d", number, c.what, w.of[l].taken)
			}
			w.of[l].back = number
			w.putOff(o, l, slices.DeleteFunc(w.behind(l, c), func(x *hostCall) bool { return x.number >= number }))
		})
	}
	w.work(o, l)
	w.mu.Unlock()
}

// Tell is a word of the library to its host about a role.
func (o *Outside) Tell(r Role, t Told) {
	w := o.world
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
		w.of[l].newerTold++
		newer := 0
		for _, m := range w.of[l].mail {
			if m.kind == "newer" {
				newer++
			}
		}
		if w.of[l].newerTold > newer {
			w.fail("only what it has to hear", "the host is told %d times that a message of role %s waits for a newer release, and there are %d", w.of[l].newerTold, l, newer)
		}
		return
	}
	if t == ToldSilent {
		longest := time.Since(w.of[l].steppedAt)
		if len(w.of[l].owed) == 0 {
			longest = 0
		}
		for _, since := range w.of[l].owed {
			longest = max(longest, time.Since(since))
		}
		if longest < silentAfter {
			w.fail("only what it has to hear", "the host is told that role %s has no answer, and it has waited for %v", l, longest)
		}
		return
	}
	w.judgeTold(l, t)
	if t != ToldHeld {
		row := slices.DeleteFunc(slices.Clone(w.of[l].open), func(c *hostCall) bool { return !c.arrived })
		w.later(0, func() {
			w.mu.Lock()
			w.putOff(o, l, row)
		})
	}
	w.of[l].told, w.of[l].toldAt = t, time.Now()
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
			if b == Stands || b == Ended || b == Refused {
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

func (w *world) forget() {
	for _, r := range w.of {
		r.present = present{unanswered: map[string]time.Time{}, owed: map[string]time.Time{}, steppedAt: time.Now()}
	}
	w.known = known{
		waits: map[string]bool{}, untaken: map[string]bool{}, brought: map[string]bool{}, ready: map[string]bool{}, ends: map[string]uint64{}, mayWait: map[string]time.Time{},
		went: map[string]going{}, lastSent: map[string]time.Time{}, notUntil: map[string]time.Time{}, dead: map[string]bool{},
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
	env := Env{Session: w.session(), Process: fmt.Sprintf("process-%d", w.processes), Previous: previous, Rights: w.rights}
	for _, l := range slices.Sorted(maps.Keys(w.data.World.Roles)) {
		if w.of[l].wanted {
			env.Roles = append(env.Roles, w.Named(l))
		}
	}
	w.up, w.stopping, w.ended, w.beaten = true, false, false, false
	w.say("== %s starts in session %d", env.Process, w.sessions+1)
	o := &Outside{world: w, env: env}
	w.out = o
	w.mu.Unlock()
	client := w.make(o, env)
	w.mu.Lock()
	w.client = client
	w.mu.Unlock()
}

func (w *world) session() string { return fmt.Sprintf("%s%02x", sessionBase, w.sessions) }

func (w *world) hostAnswers() map[string]string {
	out := map[string]string{}
	for l, r := range w.of {
		if len(r.answers) > 0 {
			out[l] = inWords(l, r.answers)
		}
	}
	return out
}

func inWords(l string, all []answered) string {
	var parts []string
	for len(all) > 0 {
		first, n := all[0], 1
		for first.message > 0 && n < len(all) && all[n].message == first.message+n && all[n].answer == first.answer {
			n++
		}
		switch {
		case first.message == 0:
			parts = append(parts, fmt.Sprintf("gap %s", first.answer))
		case n == 1:
			parts = append(parts, fmt.Sprintf("%s%d %s", l, first.message, first.answer))
		default:
			parts = append(parts, fmt.Sprintf("%s%d-%s%d %s", l, first.message, l, first.message+n-1, first.answer))
		}
		all = all[n:]
	}
	return strings.Join(parts, ", ")
}
