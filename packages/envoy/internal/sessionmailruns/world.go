package sessionmailruns

import (
	"bytes"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Client is the library under test, in one process of the session. Each method returns at once.
//
// Up says that connection conn stands under the rights that were named last, and Down that it broke. Rights says
// that the session has other rights: what the connection before still brings counts for nothing from then on, and
// Up follows once one stands under them. Live is what comes on the session's live subject of connection conn.
//
// Change hands on wishes of the host's agent, which the host has saved. Stop is the program's orderly end, and End
// ends the session for good; the whole end has within, where that is above 0. Crash ends the process, and the
// client does nothing after it.
type Client interface {
	Rights(rights string)
	Up(conn int)
	Down(conn int)
	Live(conn int, headers map[string][]string, body []byte)
	Change(changes ...Change)
	Status() Status
	Stop(within time.Duration)
	End(within time.Duration)
	Crash()
}

// Status is what a library says of its mail when it is asked. Both times are those of a heartbeat that went out.
type Status struct {
	ListConfirmedAt  time.Time
	NothingMissingAt time.Time
	Mail             MailStatus
	DroppedLive      uint64
}

// MailStatus says how the mail stands and how it arrives: the library's own number, the place that the service has
// answered and when it last moved, the highest number that the library has heard of, since when the oldest call is open, how many handled copies lie above the place, how many copies came live
// and how many by a page, and how many reads went out for each reason: first page, higher number, more, gap, put off
// and again.
type MailStatus struct {
	Number, Answered     uint64
	Reach                uint64
	AnsweredMovedAt      time.Time
	OldestOpenSince      time.Time
	HandledAbove         uint64
	CameLive, CameByPage uint64
	Reads                map[string]uint64
}

// Env is what one client is started with: its session, its process, the rights of the first connection, and what
// the host has saved.
type Env struct {
	Session, Process, Rights string
	Presence                 native.Presence
	Saved                    Saved
}

// Start starts a client, which reaches everything outside it by out. The first Up follows.
type Start func(out *Outside, env Env) Client

// Outside is the world as one client meets it. What a client does after its end is lost.
type Outside struct {
	*world
	env Env
}

const (
	sessionID = "01a2a80a-e8ad-7241-9081-1218b905fe01"
	// anotherSession is a session whose mailbox a page can name beside the own one.
	anotherSession = "01a2a80a-e8ad-7241-9081-1218b905fe02"
	otherSession   = "01a2a80a-e8ad-7241-9081-1218b905fdad"
	mostCalls      = 2500
	mostIdle       = 64
	idlePerMinute  = 24
	idleSpan       = 10 * time.Minute
	idleHolds      = 10 * time.Second
	mostLines      = 40_000
)

type world struct {
	mu     sync.Mutex
	events atomic.Int64
	data   *Runs
	begin  time.Time
	run    Run
	bound  time.Duration
	make   Start
	client Client
	log    []string
	broken []string

	stores   *stores
	host     hostRecord
	messages []*message

	calls     int
	count     map[string]int
	went      []*at
	missed    bool
	lastFault time.Time
	busyUntil time.Time
	requests  map[string]string

	out       *Outside
	processes int
	stopping  bool
	ending    bool
	up        bool
	// tellsRights is set while the library is being told of new rights: a call that crosses that word states the old ones.
	tellsRights                                                                                           bool
	conn                                                                                                  int
	rights                                                                                                string
	connRights                                                                                            string
	liveWorks                                                                                             bool
	slowUntil                                                                                             time.Time
	savesSlowUntil                                                                                        time.Time
	savesTake                                                                                             time.Duration
	slowFor, lateFor                                                                                      time.Duration
	lateUntil, liveWaitsUntil                                                                             time.Time
	liveWaits                                                                                             time.Duration
	unknownWait                                                                                           time.Duration
	awayUntil, unknownUntil, changesFindNone, noListUntil, mailWaitsUntil, listWaitsUntil, listEndedUntil time.Time
	longWait, beatWait                                                                                    time.Duration

	running
	judge
}

func (w *world) say(format string, args ...any) {
	if len(w.log) >= mostLines {
		return
	}
	w.log = append(w.log, fmt.Sprintf("%8.2f  ", time.Since(w.begin).Seconds())+fmt.Sprintf(format, args...))
}

func (w *world) fail(statement, format string, args ...any) {
	text := statement + ": " + fmt.Sprintf(format, args...)
	w.say("!!!! %s", text)
	w.broken = append(w.broken, text)
}

func (w *world) later(d time.Duration, f func()) {
	time.AfterFunc(d+time.Duration(2*w.events.Add(1)), f)
}

func (w *world) locked(d time.Duration, f func()) {
	w.later(d, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		f()
	})
}

type at struct {
	call          string
	due           string
	at            time.Duration
	deaf, waitsNo bool
	written       bool
	// unlike says that the item is a gap or cannot be read, so "never" counts as "not now".
	unlike bool
	// named says that the call names a mailbox, and reaches that it names a number with reach.
	named, reaches bool
	// idle are the faults that change nothing here: the answer is the same with them.
	idle []string
}

func (a *at) can(fault string) bool {
	switch {
	case a.deaf, slices.Contains(a.idle, fault):
		return false
	case fault == "page_below_reach":
		return a.reaches
	case fault == "page_of_other_mailbox", fault == "other_mailbox_of_its_own":
		return a.named
	case fault == "other_mailbox_unasked":
		return !a.named
	case kindOf(a.call) != callGive:
		return true
	case fault == "host_waits":
		return !a.waitsNo
	case fault == "host_never":
		return a.written && a.unlike
	case fault == "host_not_now", fault == "crash_before_save", fault == "crash_after_save":
		return a.written
	}
	return true
}

func (w *world) fault(kind string) *at {
	w.count[kind]++
	a := &at{call: fmt.Sprintf("%s %d", kind, w.count[kind]), at: time.Since(w.begin)}
	w.went = append(w.went, a)
	for _, f := range w.run.Faults {
		if f.Call == a.call {
			a.due = f.Fault.Name
		}
	}
	return a
}

// changesAnAnswer are the faults that turn an answer into another one. Such a fault is reached once the two differ.
var changesAnAnswer = []string{"mail_part_unreadable", "page_says_more", "page_says_more_of_another", "page_without_own", "page_below_reach", "page_of_other_mailbox", "two_answers", "two_answers_other_first"}

// changed is what the fault makes of an answer. It is reached if that is another one.
func (w *world) changed(c call, fault string, raw []byte) []byte {
	out := w.with(c, fault, raw)
	w.missed = w.missed && bytes.Equal(out, raw)
	return out
}

// with is the answer raw to c with the fault.
func (w *world) with(c call, fault string, raw []byte) []byte {
	switch fault {
	case "mail_part_unreadable":
		return badMailPart(raw)
	case "page_below_reach":
		return w.pageBelowReach(c, raw)
	case "page_of_other_mailbox":
		return w.pageOfOther(raw)
	case "two_answers", "two_answers_other_first":
		return w.other(c, raw)
	}
	if w.isGone(c) {
		return raw
	}
	return w.badPage(c, fault)
}

// isGone says that a read names a mailbox which is gone: it has no page.
func (w *world) isGone(c call) bool {
	return c.mail.MailboxID != "" && c.mail.MailboxID != w.stores.box.id
}

// learns notes which faults would leave the answer raw to c as it is.
func (w *world) learns(a *at, c call, raw []byte) {
	for _, fault := range changesAnAnswer {
		if slices.Contains(faultCalls[fault], c.verb) && bytes.Equal(w.with(c, fault, raw), raw) {
			a.idle = append(a.idle, fault)
		}
	}
}

func (w *world) takes(a *at) {
	if a.due != "" {
		w.missed = w.missed && slices.Contains(changesAnAnswer, a.due)
		w.say("     fault: %s", a.due)
		w.faultAt(time.Now())
	}
}

func (w *world) faultAt(t time.Time) {
	if t.After(w.lastFault) {
		w.lastFault = t
	}
}

func authority(world *Runs, rights string) native.ContextAuthority {
	if slices.Contains(world.World.NamesNoProject, rights) {
		return native.NewContextAuthority("person", false, nil, "agent-7", 7, "service:builder", "")
	}
	return native.NewContextAuthority("named", false, world.World.Rights[rights], "agent-7", 7, "service:builder", "")
}

func contextID(world *Runs, session, rights string) string {
	id, err := native.ContextID(session, authority(world, rights))
	return must(id, err)
}

// Authority is what the session may see under the rights that a run calls by a name.
func (o *Outside) Authority(rights string) native.ContextAuthority { return authority(o.data, rights) }

// ContextID is the id under which a call states these rights.
func (o *Outside) ContextID(rights string) string { return contextID(o.data, o.env.Session, rights) }

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func (w *world) rightsOf(context string) string {
	for rights := range w.data.World.Rights {
		if contextID(w.data, sessionID, rights) == context {
			return rights
		}
	}
	return ""
}

// Call sends one request of the library on connection conn: its verb, the context in its subject, and its body.
// Each answer to it goes to answer.
func (o *Outside) Call(conn int, verb, context string, body []byte, answer func([]byte)) {
	w := o.world
	w.mu.Lock()
	defer w.mu.Unlock()
	if o != w.out {
		return
	}
	c, err := readCall(verb, body)
	if err != nil {
		w.fail("the limits", "%s %s cannot be read: %v", verb, body, err)
		return
	}
	if w.calls++; w.calls >= mostCalls {
		if w.calls == mostCalls {
			w.fail("the limits", "%d calls go out in one run", mostCalls)
		}
		return
	}
	c.at, c.conn, c.nth, c.rights = time.Now(), conn, w.calls, w.rightsOf(context)
	w.say("%s", c)
	if before := w.requests[c.requestID]; before != "" {
		w.fail("first answer", "%s has the request id of %s", c, before)
	}
	w.requests[c.requestID] = c.String()
	f := w.fault(verb)
	c.name, f.named, f.reaches = f.call, c.mailbox().box != "", c.mail != nil && c.mail.Reach > 0
	w.judgeCall(c)
	served := w.data.World.ServeAfter.d()
	rest := w.data.World.AnswerAfter.d() - served
	if time.Now().Before(w.slowUntil) {
		served, rest = w.slowFor/2, w.slowFor/2
	}
	if time.Now().Before(w.lateUntil) && verb != callHeartbeat {
		rest = w.lateFor
	}
	stands := func() bool { return o == w.out && conn == w.conn && w.up }
	if !stands() || time.Now().Before(w.awayUntil) {
		f.deaf = true
		return
	}
	if !f.can(f.due) {
		// A client whose pauses are random can make another call here than in the play that the fault was planned by.
		f.due = ""
	}
	w.takes(f)
	first := true
	reply := func(raw []byte, after time.Duration) {
		raw = w.withBadFields(c, raw)
		w.later(after, func() {
			w.mu.Lock()
			if !stands() {
				comes := o == w.out && (verb == native.SessionCallVerbMail || verb == callHeartbeat || verb == native.SessionCallVerbList && w.rights != c.rights)
				if comes {
					w.say("     %s, on the connection before: %s", c.name, w.answerText(c, raw))
				}
				w.mu.Unlock()
				if comes {
					answer(raw)
				}
				return
			}
			w.say("     %s: %s", c.name, w.answerText(c, raw))
			w.judgeAnswer(c, readAnswer(c, raw), first)
			first = false
			w.mu.Unlock()
			answer(raw)
			if verb == callHeartbeat {
				w.later(time.Millisecond, func() {
					status := w.status(o)
					w.mu.Lock()
					defer w.mu.Unlock()
					if stands() {
						w.judgeStatus(status)
					}
				})
			}
		})
	}
	serve := func(after time.Duration, then func(raw []byte)) {
		w.locked(after, func() {
			raw := w.serve(c)
			w.learns(f, c, raw)
			then(raw)
		})
	}
	nothing, answered := func([]byte) {}, func(raw []byte) { reply(raw, rest) }
	late, twice := w.data.World.Late.d(), w.data.World.TwiceAfter.d()
	switch f.due {
	case "request_lost":
	case "request_late":
		serve(late, answered)
	case "request_twice":
		serve(served, answered)
		serve(served+time.Second, nothing)
	case "answer_lost":
		serve(served, nothing)
	case "answer_late":
		serve(served, func(raw []byte) { reply(raw, late) })
	case "answer_unreadable":
		serve(served, func([]byte) { reply(unreadable(c), rest) })
	case "answer_unavailable":
		reply(w.unavailable(c, w.data.World.Unavailable.d()), served+rest)
	case "answer_slow":
		serve(served, func(raw []byte) { reply(raw, 3*time.Second) })
	case "answer_unavailable_short":
		reply(w.unavailable(c, 10*time.Millisecond), served+rest)
	case "page_says_more", "page_says_more_of_another", "page_without_own":
		w.locked(served, func() {
			if w.isGone(c) {
				answered(w.serve(c))
				return
			}
			w.missed = false
			answered(w.badPage(c, f.due))
		})
	case "mail_part_unreadable", "page_below_reach", "page_of_other_mailbox":
		serve(served, func(raw []byte) { reply(w.changed(c, f.due, raw), rest) })
	case "other_mailbox_unasked":
		reply(w.namesMailbox(c, w.stores.box.id), served+rest)
	case "other_mailbox_of_its_own":
		reply(w.namesMailbox(c, c.mailbox().box), served+rest)
	case "answer_malformed":
		reply(malformed(c), served+rest)
	case "two_answers":
		serve(served, func(raw []byte) { reply(raw, rest); reply(w.changed(c, f.due, raw), rest+twice) })
	case "two_answers_other_first":
		serve(served, func(raw []byte) { reply(w.changed(c, f.due, raw), rest); reply(raw, rest+twice) })
	case "connection_breaks":
		serve(served, nothing)
		w.later(rest, func() { w.breakConnection() })
	case "crash_before_answer":
		serve(served, nothing)
		w.later(rest+rest/2, func() { w.crash(o) })
	case "crash_after_answer":
		serve(served, answered)
		w.later(served+rest+time.Millisecond, func() { w.crash(o) })
	default:
		serve(served, answered)
	}
}

func (w *world) sendLive(c *stored, old bool) {
	if w.stores.list == nil && c.message.topic != "" || c.listSeq == 0 || c.message.kind == kindWrongField {
		return
	}
	m, o, conn := c.message, w.out, w.conn
	rights := w.connRights
	if !w.liveWorks || !w.up || o == nil || !w.stores.sees(rights, m.project) {
		return
	}
	if c.rights != rights {
		w.say("%s waits in the mailbox: it was stored under the rights %q, and the live subject ends in %q", m.name, c.rights, rights)
		return
	}
	copied := *c
	if old {
		copied.listSeq = w.data.World.FirstLog
	}
	f := w.fault(callLive)
	w.takes(f)
	headers, body := w.stores.liveForm(&copied, w.sessionOf(m))
	box, client := w.stores.box.id, w.client
	send := func(after time.Duration) {
		w.later(after, func() {
			w.mu.Lock()
			if o != w.out {
				w.mu.Unlock()
				return
			}
			if conn == w.conn && w.up {
				w.say("live %s as %d behind %d", m.name, copied.seq, copied.before)
				w.judgeLive(&copied, box)
			} else {
				w.say("live %s as %d behind %d, on the connection before", m.name, copied.seq, copied.before)
				if box == w.box {
					w.mayReach = max(w.mayReach, copied.seq)
				}
			}
			w.mu.Unlock()
			client.Live(conn, headers, body)
		})
	}
	at := w.data.World.LiveAfter.d()
	if time.Now().Before(w.liveWaitsUntil) {
		at += w.liveWaits
	}
	switch f.due {
	case "live_lost":
	case "live_late":
		send(at + w.data.World.LiveLate.d())
	case "live_twice":
		send(at)
		send(at + w.data.World.TwiceAfter.d())
	default:
		send(at)
	}
}

func (w *world) sessionOf(m *message) string {
	if m.kind == kindOtherOwner {
		return otherSession
	}
	return sessionID
}

func (w *world) breakConnection() {
	w.mu.Lock()
	if !w.up {
		w.mu.Unlock()
		return
	}
	w.say("== connection %d breaks", w.conn)
	w.up = false
	conn, client, out := w.conn, w.client, w.out
	clear(w.mayTake)
	w.judgeDown()
	w.mu.Unlock()
	client.Down(conn)
	w.later(w.data.World.ReconnectAfter.d(), func() { w.connect(out) })
}

func (w *world) connect(o *Outside) {
	w.mu.Lock()
	if o != w.out || w.up && w.connRights == w.rights {
		w.mu.Unlock()
		return
	}
	w.conn++
	w.up, w.connRights = true, w.rights
	w.say("== connection %d stands under %s rights", w.conn, w.rights)
	conn, client := w.conn, w.client
	w.judgeUp()
	w.mu.Unlock()
	client.Up(conn)
}

func (w *world) setRights(rights string) {
	w.mu.Lock()
	w.rights, w.up, w.tellsRights = rights, false, w.out != nil
	client, o := w.client, w.out
	w.judgeRights()
	w.mu.Unlock()
	if o == nil {
		return
	}
	client.Rights(rights)
	w.mu.Lock()
	w.tellsRights = false
	w.mu.Unlock()
	w.later(w.data.World.ReconnectAfter.d(), func() { w.connect(o) })
}

func (w *world) crash(o *Outside) {
	w.mu.Lock()
	if o == nil || o != w.out {
		w.mu.Unlock()
		return
	}
	w.say("== the process ends")
	w.faultAt(time.Now())
	w.halt()
	again := !w.stopping && !w.ending
	w.mu.Unlock()
	if again {
		w.later(w.data.World.RestartAfter.d(), func() {
			w.mu.Lock()
			restart := w.out == nil
			w.mu.Unlock()
			if restart {
				w.start()
			}
		})
	}
}

func (w *world) halt() {
	if w.out == nil {
		return
	}
	client := w.client
	w.out, w.up = nil, false
	w.conn++
	w.running = newRunning()
	w.judgeHalt()
	w.later(0, client.Crash)
}

func (w *world) start() {
	w.mu.Lock()
	w.halt()
	w.processes++
	env := Env{Session: sessionID, Process: fmt.Sprintf("process-%d", w.processes), Rights: w.rights, Saved: w.host.saved()}
	env.Presence = native.Presence{
		SessionID: sessionID, ClientInstanceID: env.Process, Plugin: "runs", PluginVersion: "1.0.0", MachineID: "machine", Host: "omp",
		MachineLabel: "machine", Dir: "/work", Title: "a session", Capabilities: []string{"steer"},
	}
	w.stopping, w.ending, w.up, w.running = false, false, false, newRunning()
	w.say("== %s starts", env.Process)
	o := &Outside{world: w, env: env}
	w.out = o
	w.judgeStart(env)
	w.mu.Unlock()
	client := w.make(o, env)
	w.mu.Lock()
	w.client = client
	w.mu.Unlock()
	w.later(0, func() { w.connect(o) })
}

func (w *world) message(name string) *message {
	i := slices.IndexFunc(w.messages, func(m *message) bool { return m.name == name })
	if i < 0 {
		panic("no message is called " + name)
	}
	return w.messages[i]
}
