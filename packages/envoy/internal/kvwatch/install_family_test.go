package kvwatch_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The family is every interleaving of a whole re-read (A) and the Rewatch (B) that overlaps it: the
// reconnect hook's after a disconnect, or the listener's self-health rebuild with none. Each case
// fixes one ordering of the core events -- A held at its create, the disconnect, B held at its setup
// read or its post-create bracket read or run to its end, and a same-identity rollback taken by one
// observer -- and at most one further event crossed with it. Its table entry (familyCase.end) names,
// before any run, how the case must end: following again, or the one owner that repairs the copy.

// familyHold holds one step of a watch until the case lets it go; entered closes as the step
// reaches it.
type familyHold struct {
	entered, release chan struct{}
	enter, let       sync.Once
}

func newFamilyHold(t *testing.T) *familyHold {
	h := &familyHold{entered: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(h.free)
	return h
}

func (h *familyHold) free() { h.let.Do(func() { close(h.release) }) }

func (h *familyHold) wait() {
	h.enter.Do(func() { close(h.entered) })
	<-h.release
}

// familyHandle is one setup's bucket handle, whose first create, numbered stream reads and first
// stream read after that create go as the case arms them: held, failed, or answered one sequence
// lower than the stream holds (a rollback under the same identity). Every other call is the
// bucket's.
type familyHandle struct {
	jetstream.KeyValue
	legacy  natsgo.KeyValue
	streams jetstream.JetStream

	mu         sync.Mutex
	onLower    func()
	createHold *familyHold
	holdBefore bool
	failCreate bool
	created    bool
	// holdSend holds the stream read of each number, from 1, before it is sent, holdAnswer once
	// its answer arrived, and failReads fails the stream reads of the numbers it holds.
	holdSend   map[int]*familyHold
	holdAnswer map[int]*familyHold
	failReads  map[int]bool
	// closed answers every stream read and create as a connection closed for good would.
	closed     bool
	failRead   bool
	lowerSetup bool
	bracket    *familyHold
	lowerAfter bool
	reads      int
	bracketed  bool
	lowered    int
	failed     int
}

var errFamilyFault = errors.New("the case's planted failure")

func newFamilyHandle(kv bus.KeyValue) *familyHandle {
	return &familyHandle{KeyValue: kv.WatchHandle(), legacy: kv.Legacy(), streams: kv.Streams()}
}

// handle is the bucket handle a setup is given: its creates go through k, and so do its reads of
// the stream (familyStreams).
func (k *familyHandle) handle() bus.KeyValue {
	return bus.NewKeyValue(k.legacy, k, familyStreams{JetStream: k.streams, family: k})
}

// familyStreams is the JetStream a familyHandle's handle reads its stream through.
type familyStreams struct {
	jetstream.JetStream
	family *familyHandle
}

func (s familyStreams) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	return s.family.Stream(ctx, name)
}

func (k *familyHandle) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	k.mu.Lock()
	hold, before, fail, closed := k.createHold, k.holdBefore, k.failCreate, k.closed
	k.createHold, k.failCreate = nil, false
	if fail {
		k.failed++
	}
	k.mu.Unlock()
	if closed {
		return nil, natsgo.ErrConnectionClosed
	}
	if fail {
		return nil, errFamilyFault
	}
	if hold != nil && before {
		hold.wait()
	}
	watcher, err := k.KeyValue.Watch(ctx, keys, opts...)
	if hold != nil && !before {
		hold.wait()
	}
	k.mu.Lock()
	k.created = true
	k.mu.Unlock()
	return watcher, err
}

func (k *familyHandle) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	k.mu.Lock()
	k.reads++
	var bracket *familyHold
	sendHold, answerHold := k.holdSend[k.reads], k.holdAnswer[k.reads]
	fail, lower, closed := k.failReads[k.reads], false, k.closed
	if k.reads == 1 {
		fail, lower = fail || k.failRead, k.lowerSetup
	}
	if fail {
		k.failed++
	}
	if k.created && !k.bracketed {
		k.bracketed = true
		bracket, lower = k.bracket, lower || k.lowerAfter
	}
	k.mu.Unlock()
	if closed {
		return nil, natsgo.ErrConnectionClosed
	}
	if fail {
		return nil, errFamilyFault
	}
	if sendHold != nil {
		sendHold.wait()
	}
	if bracket != nil {
		bracket.wait()
	}
	stream, err := k.streams.Stream(ctx, name)
	if answerHold != nil {
		answerHold.wait()
	}
	if err != nil || !lower {
		return stream, err
	}
	k.mu.Lock()
	k.lowered++
	onLower := k.onLower
	k.mu.Unlock()
	if onLower != nil {
		onLower()
	}
	return loweredStream{stream}, nil
}

func (k *familyHandle) firedFaults() (lowered, failed int) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.lowered, k.failed
}

// familyCase is one interleaving of the family.
type familyCase struct {
	// timer starts A from the watcher's own re-read wait (ReadAgain), as production does; otherwise
	// the case calls the re-read itself (RereadOn).
	timer bool
	// rewatch is B: "reconnect" after Disconnected, "self-health" with no disconnect, "none" with
	// no B and no disconnect, and "disconnect-only" with a disconnect and no B.
	rewatch string
	// resumed has B's continuity check pass; otherwise the outage passed the resume age, and B reads
	// whole and invalidates the proof its check found set.
	resumed bool
	// stage is where B is held: "setup" at its setup read's answer, "bracket" at its post-create
	// bracket read, or "installed", run to its end before A is let go.
	stage string
	// bFirst, with B held, lets B go and return before A.
	bFirst bool
	// observer is the read that takes the rollback: "a-setup", "a-pre-create" and "a-bracket" are
	// A's setup read, its pre-create read and its post-create bracket read; "b-setup" and
	// "b-bracket" are B's; "observe" is a probe through ObserveRollback while A is held; "" is none.
	observer string
	// extra is the one further event: "deadline" moves the clocks past B's resume deadline while B
	// is held; "cancel" ends B's run while it is held; "second-disconnect" reports another
	// disconnect while B is held; "a-read-error", "a-create-error", "b-read-error" and
	// "b-create-error" fail that setup's stream read or create; "stop" stops the watcher while both
	// are held; "recreate" deletes and creates the bucket again while both are held, which a probe
	// (Confirm) finds and whose re-read installs before either is let go.
	extra string
}

const (
	// endFollowing: the copy follows its bucket once the setups return, with no owner's action.
	endFollowing = "following"
	// endReread: a re-read is armed and has not fired; firing it repairs the copy.
	endReread = "an armed re-read"
	// endRecovery: B returned an error, and its caller's next Rewatch repairs the copy: the bus's
	// recovery after a reconnect hook, the self-health rebuild's next pass after its own.
	endRecovery = "the next Rewatch of B's caller"
	// endHook: a reported disconnect no Rewatch has covered, which the reconnect hook's Rewatch
	// repairs; NeedsRead reports the copy meanwhile.
	endHook = "the reconnect hook's Rewatch"
	// endStopped: the watcher stopped, and nothing was armed after the stop.
	endStopped = "stopped"
)

func (c familyCase) name() string {
	starter, kind := "reread-on", "full"
	if c.timer {
		starter = "timer"
	}
	if c.resumed {
		kind = "resumed"
	}
	stage := c.stage
	if c.stage == "setup" || c.stage == "bracket" {
		stage += "/a-first"
		if c.bFirst {
			stage = c.stage + "/b-first"
		}
	}
	return fmt.Sprintf("%s/%s/%s/%s/rollback-%s/extra-%s", starter, c.rewatch, kind, stage, orNone(c.observer), orNone(c.extra))
}

func orNone(value string) string {
	if value == "" {
		return "none"
	}
	return value
}

func (c familyCase) hasB() bool { return c.rewatch == "reconnect" || c.rewatch == "self-health" }

func (c familyCase) disconnected() bool {
	return c.rewatch == "reconnect" || c.rewatch == "disconnect-only"
}

func (c familyCase) bHeld() bool { return c.stage == "setup" || c.stage == "bracket" }

func (c familyCase) aObserves() bool {
	return c.observer == "a-setup" || c.observer == "a-pre-create" || c.observer == "a-bracket"
}

// rollbacks is how many rollback transitions the case takes: one where its observer's read is
// made while the point it compares still holds, and none otherwise.
func (c familyCase) rollbacks() int {
	switch {
	case c.observer == "":
		return 0
	case c.extra == "stop" && (c.observer == "a-pre-create" || c.observer == "a-bracket" || c.observer == "b-bracket"):
		// Read after Stop, when no point holds.
		return 0
	case c.observer == "b-bracket" && c.extra == "second-disconnect":
		// B's bracket point was taken before the second disconnect.
		return 0
	case c.observer == "b-bracket" && c.rewatch == "self-health" && c.stage == "bracket" && !c.bFirst:
		// A installed while B was held after taking its bracket point.
		return 0
	case c.observer == "b-setup" && c.rewatch == "self-health" && c.stage == "setup" && !c.bFirst:
		// A installed while B's lowered setup answer was held, so the point it compares no
		// longer holds when B decides.
		return 0
	}
	return 1
}

// end is the case's table entry: the end of the case at the head, named before any run.
func (c familyCase) end() string {
	reread := c.observer == "observe" && !c.timer
	aLate := c.observer == "a-pre-create" || c.observer == "a-bracket"
	switch c.extra {
	case "stop":
		return endStopped
	case "recreate":
		return endFollowing
	case "second-disconnect":
		if reread {
			return endReread
		}
		return endHook
	case "a-read-error", "a-create-error":
		if c.observer == "observe" {
			return endReread
		}
		return endFollowing
	case "b-read-error", "b-create-error":
		if c.rewatch == "reconnect" {
			if reread {
				return endReread
			}
			return endRecovery
		}
		if c.extra == "b-create-error" && !c.resumed && c.observer == "" {
			return endReread
		}
		return endFollowing
	case "cancel":
		if c.rewatch == "reconnect" {
			if reread {
				return endReread
			}
			return endRecovery
		}
		if c.observer == "" && !c.resumed {
			if c.bFirst {
				return endReread
			}
			if c.stage == "setup" {
				// A installs and completes before B's failed check invalidates the proof.
				return endFollowing
			}
			return endRecovery
		}
		return endFollowing
	case "deadline":
		if c.stage == "setup" {
			// B decides after the clocks moved, so its check fails as the full kind's does, and
			// the case ends as the core ordering does.
			break
		}
		if c.rewatch == "reconnect" {
			if aLate || c.observer == "b-bracket" || c.observer == "observe" {
				return endReread
			}
			return endFollowing
		}
		if c.bFirst && aLate {
			return endReread
		}
		return endFollowing
	}
	switch {
	case c.rewatch == "none":
		return endFollowing
	case c.rewatch == "disconnect-only":
		if reread {
			return endReread
		}
		return endHook
	case c.stage == "installed":
		if aLate || c.observer == "observe" {
			return endReread
		}
		return endFollowing
	case c.bFirst:
		if aLate {
			return endReread
		}
		return endFollowing
	case c.rewatch == "self-health" && c.stage == "bracket" && (c.observer == "" || c.observer == "b-bracket") && !c.resumed:
		// A installs over the proof B's failed continuity check invalidated, and B leaves as
		// superseded: the read under way can never complete. B's bracket point was taken before A
		// installed, so its lowered answer takes no rollback.
		return endReread
	}
	return endFollowing
}

// familyCases is the matrix. Every ordering of the core events runs, with both starters and both
// kinds of B. Each further event is crossed with the core orderings it can reach; the exclusions
// and their reasons are beside each.
func familyCases() []familyCase {
	var cases []familyCase
	observers := []string{"", "a-setup", "a-pre-create", "a-bracket", "b-setup", "b-bracket", "observe"}
	aOnly := []string{"", "a-setup", "a-pre-create", "a-bracket", "observe"}
	add := func(c familyCase) { cases = append(cases, c) }
	held := func(c familyCase, stage string) {
		for _, bFirst := range []bool{false, true} {
			c.stage, c.bFirst = stage, bFirst
			add(c)
		}
	}
	for _, timer := range []bool{false, true} {
		for _, rewatch := range []string{"none", "disconnect-only"} {
			for _, observer := range aOnly {
				add(familyCase{timer: timer, rewatch: rewatch, observer: observer})
			}
		}
		for _, rewatch := range []string{"reconnect", "self-health"} {
			for _, resumed := range []bool{true, false} {
				for _, observer := range observers {
					c := familyCase{timer: timer, rewatch: rewatch, resumed: resumed, observer: observer}
					c.stage = "installed"
					add(c)
					held(c, "setup")
					held(c, "bracket")

					// A deadline needs a resumed B. It passes while B is held at its setup read, so
					// that B decides after the clocks moved, or in its certification at the
					// post-create bracket read, after B decided to resume.
					if resumed {
						c.extra = "deadline"
						held(c, "setup")
						held(c, "bracket")
					}
					// A cancel ends B's run while B is held at its setup read or in its
					// certification. One at the bracket after a lowered answer would cancel the read
					// that answers it, so b-bracket takes no cancel. A reconnect's kind changes
					// nothing once the run ended.
					if observer != "b-bracket" && (resumed || rewatch == "self-health") {
						c.extra = "cancel"
						held(c, "setup")
						held(c, "bracket")
					}
					// A second disconnect refuses B whatever its kind.
					if rewatch == "reconnect" && resumed {
						c.extra = "second-disconnect"
						held(c, "bracket")
					}
					// Stop precedes every install decision, so B's kind changes nothing.
					if resumed {
						c.extra = "stop"
						held(c, "bracket")
					}
					// A's failures end A before B starts; B's kind is the core matrix's. A's own
					// observers cannot read what its failure never sends.
					if resumed && !c.aObserves() {
						for _, extra := range []string{"a-read-error", "a-create-error"} {
							add(familyCase{timer: timer, rewatch: rewatch, resumed: resumed, stage: "installed", observer: observer, extra: extra})
						}
					}
					// B's failures end B before it is held; B's observers cannot read what its
					// failure never sends. A failed stream read fails a resumed B, while the full
					// kind's lapsed setup deadline reads the stream again; a failed create fails a
					// full B, while a resumed one creates a whole read instead.
					if observer != "b-setup" && observer != "b-bracket" {
						extra := "b-read-error"
						if !resumed {
							extra = "b-create-error"
						}
						add(familyCase{timer: timer, rewatch: rewatch, resumed: resumed, stage: "installed", observer: observer, extra: extra})
					}
				}
				// A recreate replaces the rollback observer. A timer's fired re-read joins the
				// recreate's re-read the way it joins a rollback's, which the observe cases cover.
				if resumed && !timer {
					held(familyCase{rewatch: rewatch, resumed: true, extra: "recreate"}, "bracket")
				}
			}
		}
	}
	return cases
}

// Every interleaving of a re-read with the Rewatch that overlaps it ends as its table entry names:
// following again, or repaired by the one owner the entry names after that owner acts, never by
// the listener's self-health rebuild. A rollback moves the revision space once, every read begun
// after it is of the new space, a re-read that began before a disconnect installs nothing, and no
// owner's late wait begins a second read.
func TestEveryInterleavingOfARereadAndARewatchEndsAsItsTableNames(t *testing.T) {
	t.Parallel()
	for _, c := range familyCases() {
		t.Run(c.name(), func(t *testing.T) {
			t.Parallel()
			runFamilyCase(t, c)
		})
	}
}

func runFamilyCase(t *testing.T, c familyCase) {
	r := newResumeRig(t, []string{"a"}, nil)
	t.Cleanup(func() {
		r.w.Stop()
		r.w.End(testwait.Context(t))
	})
	if !c.resumed {
		r.now.advance(resumeAge)
		r.mono.advance(resumeAge)
	}
	mark := r.timers.count()
	fired := map[*pendingWait]bool{}
	epoch, baseReads := r.w.Epoch(), len(r.cache.reads())
	rolled, rolledReads := -1, uint64(0)
	markRollback := func() {
		if rolled < 0 {
			rolled, rolledReads = len(r.cache.reads()), r.w.StreamReads()
		}
	}
	settle := func(what string) {
		eventually(t, what, func() bool { return r.w.Following() || !kvwatch.Reading(r.w) })
	}
	// Each read the cache begins is the actor's whose step ran when it began: the case lets its
	// setups go one at a time, and an owner acts only after both returned.
	type segment struct {
		from int
		who  string
	}
	var segments []segment
	actor := func(who string) { segments = append(segments, segment{len(r.cache.reads()), who}) }
	replacedBy := func() string {
		reads := r.cache.reads()
		who := "no read of the case"
		for _, s := range segments {
			if s.from < len(reads) {
				who = s.who
			}
		}
		return who
	}

	a := newFamilyHandle(r.handle)
	a.onLower = markRollback
	// A timer's re-read reads through the watcher's own handle.
	kvwatch.SetProbeHandle(r.w, a.handle())
	var aHold *familyHold
	switch c.extra {
	case "a-read-error":
		a.failRead = true
	case "a-create-error":
		a.failCreate = true
	default:
		aHold = newFamilyHold(t)
		a.createHold, a.holdBefore = aHold, c.observer == "a-pre-create"
	}
	a.lowerSetup = c.observer == "a-setup"
	a.lowerAfter = c.observer == "a-bracket"
	aFrom := r.w.StreamReads()
	aDone := make(chan error, 1)
	actor("A")
	if c.timer {
		if !r.w.ReadAgain(r.w.ReadPoint(), "the case's re-read") {
			t.Fatal("ReadAgain armed no re-read")
		}
		armed := r.timers.since(mark)
		reread := armed[len(armed)-1]
		if reread.delay != rereadNow {
			t.Fatalf("ReadAgain armed a wait of %v, want %v", reread.delay, rereadNow)
		}
		fired[reread] = true
		go func() {
			reread.fire()
			aDone <- nil
		}()
	} else {
		generation := kvwatch.Generation(r.w)
		go func() { aDone <- kvwatch.RereadOn(r.w, a.handle(), generation) }()
	}
	aReturned := false
	var aErr error
	if aHold != nil {
		wait(t, aHold.entered, "the re-read to be held at its create")
	} else {
		aErr, aReturned = testwait.Receive(t, "the failing re-read to return", aDone), true
		if _, failed := a.firedFaults(); failed != 1 {
			t.Fatalf("the re-read's planted failure fired %d times, want once", failed)
		}
		if !c.timer && aErr == nil {
			t.Fatalf("the re-read returned %v, want its planted failure", aErr)
		}
	}
	aTo := r.w.StreamReads()

	if c.disconnected() {
		r.w.Disconnected()
	}
	run, endRun := context.WithCancel(context.Background())
	t.Cleanup(endRun)
	b := newFamilyHandle(r.handle)
	b.onLower = markRollback
	bDone := make(chan error, 1)
	var bHold *familyHold
	var bErr error
	bReturned := false
	if c.hasB() {
		switch c.stage {
		case "setup":
			bHold = newFamilyHold(t)
			b.holdAnswer = map[int]*familyHold{1: bHold}
		case "bracket":
			bHold = newFamilyHold(t)
			b.bracket = bHold
		}
		b.lowerSetup = c.observer == "b-setup"
		b.lowerAfter = c.observer == "b-bracket"
		b.failRead = c.extra == "b-read-error"
		b.failCreate = c.extra == "b-create-error"
		actor("B")
		go func() { bDone <- kvwatch.WatchUnder(r.w, run, b.handle()) }()
		if bHold != nil {
			wait(t, bHold.entered, "the Rewatch to be held at its "+c.stage+" read")
		} else {
			bErr, bReturned = testwait.Receive(t, "the Rewatch to return", bDone), true
			if c.extra == "b-read-error" || c.extra == "b-create-error" {
				if _, failed := b.firedFaults(); failed != 1 || bErr == nil {
					t.Fatalf("the Rewatch's planted failure fired %d times and it returned %v", failed, bErr)
				}
			} else {
				if bErr != nil {
					t.Fatalf("the Rewatch failed: %v", bErr)
				}
				settle("the Rewatch's read to settle")
			}
		}
	}

	if c.observer == "observe" {
		state, err := r.handle.ReadStreamState(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		state.LastSeq--
		markRollback()
		if !r.w.ObserveRollback(r.w.ReadPoint(), state) {
			t.Fatal("ObserveRollback took no rollback")
		}
	}
	stopMark := -1
	switch c.extra {
	case "deadline":
		r.now.advance(resumeAge + time.Second)
		r.mono.advance(resumeAge + time.Second)
	case "cancel":
		endRun()
	case "second-disconnect":
		r.w.Disconnected()
	case "stop":
		r.w.Stop()
		stopMark = r.timers.count()
	case "recreate":
		recreateFamilyBucket(t, r)
		recreateMark := r.timers.count()
		actor("the recreate's re-read")
		kvwatch.Confirm(r.w)
		armed := r.timers.since(recreateMark)
		if len(armed) == 0 {
			t.Fatal("the probe that found the recreate armed no re-read")
		}
		for _, wait := range armed {
			if !wait.stopped.Load() && wait.delay == rereadNow {
				fired[wait] = true
				wait.fire()
			}
		}
		eventually(t, "the recreated bucket's read to complete", r.w.Following)
	}
	letA := func() {
		if aReturned {
			return
		}
		if c.observer == "a-pre-create" {
			markRollback()
			kvwatch.SetThrough(r.w, r.lastSeq(t)+1)
		}
		actor("A")
		aHold.free()
		aErr, aReturned = testwait.Receive(t, "the re-read to return", aDone), true
		if aErr != nil && c.extra != "recreate" {
			t.Fatalf("the re-read failed: %v", aErr)
		}
		settle("the re-read's read to settle")
	}
	letB := func() {
		if bReturned || bHold == nil {
			return
		}
		actor("B")
		bHold.free()
		bErr, bReturned = testwait.Receive(t, "the Rewatch to return", bDone), true
		if bErr != nil && c.extra != "cancel" && c.extra != "recreate" {
			t.Fatalf("the Rewatch failed: %v", bErr)
		}
		if c.extra == "cancel" && bErr == nil {
			t.Fatal("the Rewatch whose run ended returned nil")
		}
		settle("the Rewatch's read to settle")
	}
	if c.bFirst {
		letB()
		letA()
	} else {
		letA()
		letB()
	}

	wantEnd := c.end()
	t.Logf("table entry: %s", wantEnd)
	if c.observer == "a-setup" || c.observer == "a-bracket" || c.observer == "b-setup" || c.observer == "b-bracket" {
		owner := a
		if c.observer == "b-setup" || c.observer == "b-bracket" {
			owner = b
		}
		if lowered, _ := owner.firedFaults(); lowered != 1 {
			t.Fatalf("the %s read was answered lower %d times, want once", c.observer, lowered)
		}
	}
	unfired := func() []*pendingWait {
		var due []*pendingWait
		for _, armed := range r.timers.since(mark) {
			if !fired[armed] && !armed.stopped.Load() && (armed.delay == rereadNow || armed.delay == kvwatch.RereadDelay) {
				due = append(due, armed)
			}
		}
		return due
	}
	state := func() string {
		return fmt.Sprintf("following %v, needs read %v, reading %v, epoch %d, armed re-reads %d, B's error %v, point %+v, reads %+v",
			r.w.Following(), r.w.NeedsRead(), kvwatch.Reading(r.w), r.w.Epoch(), len(unfired()), bErr, r.w.ReadPoint(), r.cache.reads()[baseReads:])
	}
	// firedLeft fails the case when the watcher's re-read wait is one the case fired: a re-read that
	// installed nothing left it, and no transition that needs a read would arm one.
	firedLeft := func(when string) {
		t.Helper()
		if armed, _ := kvwatch.RereadTimer(r.w).(*pendingWait); armed != nil && fired[armed] {
			t.Fatalf("%s: the watcher keeps a re-read wait that already fired; %s", when, state())
		}
	}
	firedLeft("once the setups returned")
	rewatch := func(what string) {
		actor("the owner")
		if err := kvwatch.WatchOn(r.w, r.handle); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	switch wantEnd {
	case endFollowing:
		if !r.w.Following() {
			t.Fatalf("want the copy following with no owner's action; %s", state())
		}
		if who := replacedBy(); who != "A" && who != "B" && who != "the recreate's re-read" {
			t.Fatalf("the copy follows a read %s began, want one of the case's own setups; %s", who, state())
		}
		t.Logf("replacement read begun by %s", replacedBy())
	case endReread:
		if armed, _ := kvwatch.RereadTimer(r.w).(*pendingWait); r.w.Following() || r.w.NeedsRead() || len(unfired()) == 0 || armed == nil {
			t.Fatalf("want an armed re-read to own the repair; %s", state())
		}
	case endRecovery:
		if r.w.Following() || bErr == nil || len(unfired()) != 0 {
			t.Fatalf("want B's failure to leave the repair to its caller alone; %s", state())
		}
		rewatch("the caller's next Rewatch")
	case endHook:
		if r.w.Following() || !r.w.NeedsRead() || len(unfired()) != 0 {
			t.Fatalf("want the repair left to the reconnect hook's Rewatch, which NeedsRead reports; %s", state())
		}
		rewatch("the reconnect hook's Rewatch")
	case endStopped:
		if armed := r.timers.since(stopMark); len(armed) != 0 {
			for _, wait := range armed {
				if !wait.stopped.Load() {
					t.Fatalf("a wait of %v was armed after Stop; %s", wait.delay, state())
				}
			}
		}
		if reads := r.cache.reads(); len(reads) != baseReads || r.w.Epoch() != epoch {
			t.Fatalf("a read began after the stop; %s", state())
		}
		if got := familyTransitions(r); got != c.rollbacks() {
			t.Fatalf("%d rollback transitions, want %d", got, c.rollbacks())
		}
		return
	}
	actor("the owner")
	testwait.Until(t, "the copy to follow again through the owner its table names", func() (string, bool) {
		if r.w.Following() {
			return "following", true
		}
		for _, armed := range r.timers.since(mark) {
			if fired[armed] || armed.stopped.Load() || armed.delay == probeEvery || armed.delay == bus.RepairGrace {
				continue
			}
			fired[armed] = true
			armed.fire()
		}
		return state(), false
	})
	if wantEnd != endFollowing {
		if who := replacedBy(); who != "the owner" {
			t.Fatalf("the copy follows a read %s began, want the read of the owner its table names; %s", who, state())
		}
		t.Logf("replacement read begun by %s", replacedBy())
	}

	// Past every bound: no wait left armed begins a second read.
	r.now.advance(resumeAge + time.Second)
	r.mono.advance(resumeAge + time.Second)
	reads := len(r.cache.reads())
	for _, armed := range r.timers.since(mark) {
		if fired[armed] || armed.stopped.Load() || armed.delay == probeEvery || armed.delay == bus.RepairGrace {
			continue
		}
		fired[armed] = true
		armed.fire()
	}
	if got := len(r.cache.reads()); got != reads || !r.w.Following() || r.w.NeedsRead() {
		t.Fatalf("a late wait began %d more reads; %s", got-reads, state())
	}
	firedLeft("past every bound")

	wantEpoch := epoch + uint64(c.rollbacks())
	if c.extra == "recreate" {
		wantEpoch++
	}
	if got := r.w.Epoch(); got != wantEpoch {
		t.Fatalf("epoch %d, want %d; %s", got, wantEpoch, state())
	}
	if got := familyTransitions(r); got != c.rollbacks() {
		t.Fatalf("%d rollback transitions, want %d", got, c.rollbacks())
	}
	all := r.cache.reads()
	if c.disconnected() {
		for _, read := range all[baseReads:] {
			if read.StreamRead > aFrom && read.StreamRead <= aTo {
				t.Fatalf("the re-read that began before the disconnect installed %+v", read)
			}
		}
	}
	if c.rollbacks() > 0 {
		after := all[rolled:]
		if len(after) == 0 || !after[0].Recreated || after[0].StreamRead <= rolledReads {
			t.Fatalf("reads begun since the rollback %+v: want the first a new revision space's, set up after the rollback", after)
		}
		for _, read := range after {
			if read.Epoch != wantEpoch {
				t.Fatalf("read %+v begun since the rollback is not of epoch %d", read, wantEpoch)
			}
		}
	}
	r.put(t, "later", "live")
	r.holds(t, "later", "live")
}

// familyTransitions counts the rollback transitions the watcher logged.
func familyTransitions(r *resumeRig) int {
	n := 0
	for _, line := range r.logs() {
		if _, observed := line["reference"]; observed && line["cause"] == kvwatch.WentBackCause {
			n++
		}
	}
	return n
}

// recreateFamilyBucket deletes the bucket's stream and creates the bucket again with its one key,
// a stream of a new identity.
func recreateFamilyBucket(t *testing.T, r *resumeRig) {
	t.Helper()
	js := jetStream(t, r.admin)
	if err := js.DeleteStream(testStream); err != nil {
		t.Fatalf("delete the bucket's stream: %v", err)
	}
	kv, err := bus.EnsureKeyValue(testwait.Context(t), r.admin, js, &natsgo.KeyValueConfig{Bucket: testBucketName})
	if err != nil {
		t.Fatalf("create the bucket again: %v", err)
	}
	r.kv = kv
	r.put(t, "a", "a")
}
