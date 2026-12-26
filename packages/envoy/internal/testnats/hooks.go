//go:build odatrace && unix

package testnats

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
)

type Point string

const (
	WritePreIO         Point = "write.preIO"
	WritePreRename     Point = "write.preRename"
	FlushEncoded       Point = "flush.encoded"
	StoreCreate        Point = "store.create"
	APIWorker          Point = "api.worker"
	ClientPublish      Point = "client.publish"
	MetaApply          Point = "meta.apply"
	VoteRequest        Point = "vote.request"
	StreamApply        Point = "stream.apply"
	DedupeReset        Point = "dedupe.reset"
	DedupePurged       Point = "dedupe.purged"
	SystemAccountStore Point = "system.account"
	SendQRegistered    Point = "sendq.registered"

	ServerShutdown Point = "server.shutdown"
	ServerDown     Point = "server.down"

	// LastSeqCheck and LastSeqRead are a read of a subject's last sequence that has loaded one
	// block's per-subject state, with the store's read lock and the block's lock held:
	// LastSeqCheck the read of a publish's expected-last-subject-sequence check
	// (fileStore.LoadLastSeq, which drops the read's error and answers "no message"), LastSeqRead
	// the read of a message get by subject (LoadLastMsg, which returns it). Event.Subject is the
	// subject read, Event.Stream its stream, Event.Path the block's file, Event.Seq the block's
	// index and Event.Err the load's error. Hooks.Fail fails one such load.
	LastSeqCheck Point = "lastseq.check"
	LastSeqRead  Point = "lastseq.read"
)

var missing = map[string]map[Point]string{
	"2.10.29": {
		WritePreRename:               "it writes a consumer's o.dat in place, with no temporary file and no rename",
		Point("msgget.timeSelected"): "its message get takes no start_time, so no sequence is selected by time",
		DedupeReset:                  "its purge of remembered ids takes the stream's own lock, which its update holds across the re-arm and the store of the new window, so no purge runs between the two and the point is not hooked",
		DedupePurged:                 "its purge of remembered ids is not hooked: the order dedupe.reset forces is impossible on this version",
		VoteRequest:                  "its Raft vote is not hooked: the one row that holds it runs only where the info of a consumer no member has applied answers not found (forcedorder.InfoFindsAnUnappliedConsumer is false), and this version's answers it with the assignment's config",
		LastSeqCheck:                 lastSeqNotHooked,
		LastSeqRead:                  lastSeqNotHooked,
	},
	"2.15.4": {SystemAccountStore: sendQMadeWithAccount, SendQRegistered: sendQMadeWithAccount},
}

const lastSeqNotHooked = "its reads of a subject's last sequence are not hooked: the rows that fail them run on the linked server alone"

const sendQMadeWithAccount = "its Raft send queue is made with the system account, so no start leaves the queue's client without one and the point is not hooked"

func (p Point) Exists() (bool, string) {
	if why, ok := missing[natsserver.VERSION][p]; ok {
		return false, why
	}
	return true, ""
}

type Event struct {
	N                                                               int
	Point                                                           Point
	Gen                                                             uint64
	Consumer                                                        string
	Store                                                           string
	Path                                                            string
	State                                                           *natsserver.ConsumerState
	Seq                                                             uint64
	Err                                                             string
	Failed                                                          bool
	Server, ServerID, Account, Subject, Stream, Client, Kind, Group string
	Recovering                                                      bool
	Window, NewWindow                                               time.Duration
	Remembered                                                      int
	At                                                              time.Time
}

func (e Event) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "#%d %s", e.N, e.Point)
	for _, field := range []struct{ name, value string }{
		{"consumer", e.Consumer}, {"server", e.Server}, {"account", e.Account}, {"stream", e.Stream}, {"group", e.Group},
		{"subject", e.Subject}, {"client", e.Client}, {"kind", e.Kind}, {"path", e.Path}, {"err", e.Err},
	} {
		if field.value != "" {
			fmt.Fprintf(&b, " %s=%s", field.name, field.value)
		}
	}
	if e.Gen != 0 {
		fmt.Fprintf(&b, " gen=%d", e.Gen)
	}
	if e.Seq != 0 {
		fmt.Fprintf(&b, " seq=%d", e.Seq)
	}
	if e.State != nil {
		fmt.Fprintf(&b, " delivered=%d/%d ackfloor=%d/%d pending=%d", e.State.Delivered.Consumer, e.State.Delivered.Stream,
			e.State.AckFloor.Consumer, e.State.AckFloor.Stream, len(e.State.Pending))
	}
	if e.Window != 0 || e.NewWindow != 0 {
		fmt.Fprintf(&b, " window=%s", e.Window)
		if e.NewWindow != 0 {
			fmt.Fprintf(&b, "->%s", e.NewWindow)
		}
	}
	if e.Point == DedupePurged {
		fmt.Fprintf(&b, " remembered=%d", e.Remembered)
	}
	if e.Recovering {
		b.WriteString(" recovering")
	}
	if e.Failed {
		b.WriteString(" failed-by-test")
	}
	return b.String()
}

func eventOf(me *natsserver.MeasureEvent) Event {
	e := Event{
		Point: Point(me.Point), Gen: me.Gen, Consumer: me.Name, Store: me.Store, Path: me.Path, Seq: me.Seq,
		Server: me.Server, ServerID: me.ServerID, Account: me.Account, Subject: me.Subject, Stream: me.Stream, Client: me.Client,
		Kind: me.Kind, Group: me.Group, Recovering: me.Recovering, Window: me.Window, NewWindow: me.NewWindow, Remembered: me.Remembered,
	}
	if me.Err != nil {
		e.Err = me.Err.Error()
	}
	if len(me.State) > 0 {
		if state, err := natsserver.MeasureDecodeConsumerState(me.State); err == nil {
			e.State = state
		}
	}
	return e
}

type Match struct {
	what string
	ok   func(Event) bool
}

func (m Match) String() string { return m.what }

func (m Match) Accepts(e Event) bool { return m.ok(e) }

func Where(what string, ok func(Event) bool) Match { return Match{what, ok} }

func OnServer(s *Server) Match {
	return Match{"on the server whose store is " + s.store, func(e Event) bool { return underStore(s.store, e.Store) }}
}

func underStore(root, path string) bool {
	return root == "" || path == root || strings.HasPrefix(path, root+string(filepath.Separator))
}

func Consumer(name string) Match {
	return Match{"consumer " + name, func(e Event) bool { return e.Consumer == name }}
}

func RaftGroup(name string) Match {
	return Match{"Raft group " + name, func(e Event) bool { return e.Group == name }}
}

func Stream(name string) Match {
	return Match{"stream " + name, func(e Event) bool {
		if e.Stream != "" {
			return e.Stream == name
		}
		return e.Consumer != "" && filepath.Base(e.Store) == name && filepath.Base(filepath.Dir(e.Store)) == "streams"
	}}
}

func Subject(subject string) Match {
	return Match{"subject " + subject, func(e Event) bool { return e.Subject == subject }}
}

func InAccount(name string) Match {
	return Match{"account " + name, func(e Event) bool { return e.Account == name }}
}

func ClientNamed(name string) Match {
	return Match{"client " + name, func(e Event) bool { return e.Client == name }}
}

func After(mark int) Match {
	return Match{fmt.Sprintf("after event #%d", mark), func(e Event) bool { return e.N > mark }}
}

func describe(point Point, match []Match) string {
	parts := []string{string(point)}
	for _, m := range match {
		parts = append(parts, m.what)
	}
	return strings.Join(parts, ", ")
}

func accepts(e Event, point Point, match []Match) bool {
	if e.Point != point {
		return false
	}
	for _, m := range match {
		if !m.ok(e) {
			return false
		}
	}
	return true
}

var installed atomic.Bool

type Hooks struct {
	t        testing.TB
	mu       sync.Mutex
	events   []Event
	holds    []*Hold
	fails    []*Failure
	stopping map[string]string
	down     map[string]bool
	onRead   atomic.Pointer[func(point Point, match []Match, found int)]
}

func Hook(t testing.TB) *Hooks {
	t.Helper()
	if !installed.CompareAndSwap(false, true) {
		t.Fatal("another test's forced-order hook is installed: tests that hook the server cannot run in parallel")
	}
	h := &Hooks{t: t, stopping: map[string]string{}, down: map[string]bool{}}
	hook := h.report
	natsserver.MeasureHook.Store(&hook)
	t.Cleanup(func() {
		natsserver.MeasureHook.Store(nil)
		h.mu.Lock()
		holds := append([]*Hold(nil), h.holds...)
		fails := append([]*Failure(nil), h.fails...)
		h.mu.Unlock()
		for _, hold := range holds {
			hold.Release()
		}
		installed.Store(false)
		for _, hold := range holds {
			if !hold.wasReached() && !hold.disarmed.Load() {
				t.Errorf("the hold at %s was armed and never reached", hold)
			}
		}
		for _, fail := range fails {
			if !fail.wasReached() && !fail.wasDisarmed() {
				t.Errorf("the failure at %s was armed and never reached", fail)
			}
		}
	})
	return h
}

func (h *Hooks) report(me *natsserver.MeasureEvent) {
	e := eventOf(me)
	var released []*Hold
	h.mu.Lock()
	e.N = len(h.events) + 1
	e.At = time.Now()
	for _, fail := range h.fails {
		if fail.fired || !accepts(e, fail.point, fail.match) {
			continue
		}
		me.Err = fail.err
		e.Err, e.Failed = fail.err.Error(), true
		fail.fired, fail.event = true, e
		close(fail.reached)
		break
	}
	h.events = append(h.events, e)
	switch {
	case e.Point == ServerShutdown && !h.down[e.ServerID]:
		h.stopping[e.ServerID] = e.Store
		for _, hold := range h.holds {
			if hold.fired && underStore(e.Store, hold.event.Store) {
				released = append(released, hold)
			}
		}
	case e.Point == ServerDown:
		h.down[e.ServerID] = true
		delete(h.stopping, e.ServerID)
	}
	var parked *Hold
	if !h.stoppingLocked(e.Store) {
		for _, hold := range h.holds {
			if hold.fired || !accepts(e, hold.point, hold.match) {
				continue
			}
			hold.fired, hold.event = true, e
			wasReleased := hold.Released()
			close(hold.reached)
			if f := hold.onReached.Load(); f != nil {
				(*f)()
			}
			if wasReleased {
				continue
			}
			parked = hold
			break
		}
	}
	h.mu.Unlock()
	for _, hold := range released {
		hold.Release()
	}
	if parked != nil {
		<-parked.release
	}
}

func (h *Hooks) stoppingLocked(store string) bool {
	for _, root := range h.stopping {
		if underStore(root, store) {
			return true
		}
	}
	return false
}

func (h *Hooks) Mark() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.events)
}

func (h *Hooks) Events(point Point, match ...Match) []Event {
	read := h.onRead.Load()
	found := h.recorded(point, match)
	tell(read, point, match, len(found))
	return found
}

func (h *Hooks) recorded(point Point, match []Match) []Event {
	h.mu.Lock()
	defer h.mu.Unlock()
	var found []Event
	for _, e := range h.events {
		if accepts(e, point, match) {
			found = append(found, e)
		}
	}
	return found
}

func (h *Hooks) Await(t testing.TB, point Point, match ...Match) Event {
	t.Helper()
	var found Event
	until(t, boundOf(t), "the hooked server to report an event at "+describe(point, match), func() (string, bool) {
		read := h.onRead.Load()
		reading, accepted := func() (string, int) {
			h.mu.Lock()
			defer h.mu.Unlock()
			accepted := 0
			var last *Event
			for i := range h.events {
				if !accepts(h.events[i], point, match) {
					if accepted == 0 && h.events[i].Point == point {
						last = &h.events[i]
					}
					continue
				}
				if accepted == 0 {
					found = h.events[i]
				}
				accepted++
				if read == nil {
					break
				}
			}
			switch {
			case accepted > 0:
				return found.String(), accepted
			case last == nil:
				return fmt.Sprintf("%d events reported, none at %s", len(h.events), point), 0
			}
			return fmt.Sprintf("%d events reported, the last at %s refused by a match: %s", len(h.events), point, last), 0
		}()
		tell(read, point, match, accepted)
		return reading, accepted > 0
	})
	return found
}

func tell(read *func(point Point, match []Match, found int), point Point, match []Match, found int) {
	if read != nil {
		(*read)(point, slices.Clone(match), found)
	}
}

func SetOnRead(h *Hooks, f func(point Point, match []Match, found int)) { h.onRead.Store(&f) }

func (h *Hooks) Hold(point Point, match ...Match) *Hold {
	h.t.Helper()
	if ok, why := point.Exists(); !ok {
		h.t.Fatalf("nats-server %s has no hold point %s: %s", natsserver.VERSION, point, why)
	}
	hold := &Hold{hooks: h, point: point, match: match, reached: make(chan struct{}), release: make(chan struct{})}
	h.mu.Lock()
	h.holds = append(h.holds, hold)
	h.mu.Unlock()
	h.t.Cleanup(hold.Release)
	return hold
}

type Hold struct {
	hooks     *Hooks
	point     Point
	match     []Match
	reached   chan struct{}
	release   chan struct{}
	once      sync.Once
	fired     bool
	event     Event
	onReached atomic.Pointer[func()]
	disarmed  atomic.Bool
}

func SetOnReached(hold *Hold, f func()) { hold.onReached.Store(&f) }

func (hold *Hold) String() string { return describe(hold.point, hold.match) }

func (hold *Hold) Reached(t testing.TB) Event {
	t.Helper()
	receive(t, boundOf(t), "the hold at "+hold.String()+" to be reached", hold.reached)
	return hold.event
}

func (hold *Hold) wasReached() bool {
	select {
	case <-hold.reached:
		return true
	default:
		return false
	}
}

func (hold *Hold) Release() { hold.once.Do(func() { close(hold.release) }) }

// Disarm takes back a hold the server has not reported reached, as Release does, and the test's
// end does not fail for it: a writer that, by what it read, answers before it reaches the hold's
// point. It answers whether the hold was reached, and leaves a reached hold as it was. It decides
// under the hooks' lock, which a report holds while it marks a hold reached, so no report falls
// between the look and the disarm.
func (hold *Hold) Disarm() bool {
	hold.hooks.mu.Lock()
	defer hold.hooks.mu.Unlock()
	if hold.fired {
		return true
	}
	hold.disarmed.Store(true)
	hold.Release()
	return false
}

func (hold *Hold) Released() bool {
	select {
	case <-hold.release:
		return true
	default:
		return false
	}
}

// Fail arms a failure at point: the first event at it that every match accepts carries err back
// to the server in place of the error the server's own code had there (natsserver.MeasureEvent's
// Err), once; later events at the point carry their own. Only a point whose server code reads the
// event's error back takes it: LastSeqCheck and LastSeqRead, where it fails the block's load. It
// fails the test when the linked nats-server has no such point, and a failure never reached by the
// test's end fails the test too.
func (h *Hooks) Fail(point Point, err error, match ...Match) *Failure {
	h.t.Helper()
	if ok, why := point.Exists(); !ok {
		h.t.Fatalf("nats-server %s has no point %s: %s", natsserver.VERSION, point, why)
	}
	fail := &Failure{hooks: h, point: point, match: match, err: err, reached: make(chan struct{})}
	h.mu.Lock()
	h.fails = append(h.fails, fail)
	h.mu.Unlock()
	return fail
}

// Failure is one armed failure.
type Failure struct {
	hooks   *Hooks
	point   Point
	match   []Match
	err     error
	reached chan struct{}
	// fired, event and disarmed are written under the Hooks' lock; event is read after reached is
	// closed.
	fired    bool
	event    Event
	disarmed bool
}

func (fail *Failure) String() string { return describe(fail.point, fail.match) }

// Taken answers the event that took the failure, and whether one has.
func (fail *Failure) Taken() (Event, bool) {
	if !fail.wasReached() {
		return Event{}, false
	}
	return fail.event, true
}

// Disarm takes back a failure not yet reached, so no event takes it and the test's end does not
// fail for it: a control that arms a failure some run never reaches. A reached failure is left as
// it was.
func (fail *Failure) Disarm() {
	fail.hooks.mu.Lock()
	defer fail.hooks.mu.Unlock()
	if !fail.fired {
		fail.fired, fail.disarmed = true, true
	}
}

func (fail *Failure) wasDisarmed() bool {
	fail.hooks.mu.Lock()
	defer fail.hooks.mu.Unlock()
	return fail.disarmed
}

func (fail *Failure) wasReached() bool {
	select {
	case <-fail.reached:
		return true
	default:
		return false
	}
}

// NATSServer is the member's running nats-server, or nil while it is stopped: a row built only
// against one hooked version calls that version's own helpers on it (internal/lastseqfault).
func (s *Server) NATSServer() *natsserver.Server { return s.natsServer() }
