//go:build odatrace

package lastseqfault

import (
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/testnats"
)

// ForceApplyHoldEnv, set to 1, forces the head's check (b), scratch-only, in the one trial it names:
// row A4's before-landing case (the role claim) under the transient fault, with Envoy's code.
//
// Two holds, armed just before the release. On the stream leader, member 0, the released write's
// apply (stream.apply, just before processJetStreamMsg, which sends the acknowledgement only on
// the leader) is held, so no acknowledgement reaches the writer and its send gives up; its check
// ran before the proposal. On the second writer's own connection, its next STREAM.MSG.GET of the
// case's stream is held at its server (client.publish, matched on the connection's name): that
// request is the claim's cleanup read of its record (store.Registry.SetRoleWithPrevious), which
// the claim sends only once its send gave up, so its arrival is that event. Once it is held, the
// apply is let go, and once member 0's own store holds the write, the read is let go. It reads the
// claim the write stored, and the claim, which names its client instance, answers success after
// its send gave up.
const ForceApplyHoldEnv = "LASTSEQFAULT_FORCE_APPLY_HOLD"

type applyForcing struct {
	t         *testing.T
	rig       *Rig
	c         Case
	answered  chan struct{}
	answer    sync.Once
	readSeen  chan struct{}
	readOnce  sync.Once
	letGo     chan struct{}
	apply     *testnats.Hold
	read      *testnats.Hold
	stamp     *testnats.Hold
	storedWas uint64

	mu           sync.Mutex
	name         string
	start        time.Time
	sendDeadline time.Time
	deadline     time.Time
	released     time.Time
	checkAt      time.Time
	appliedAt    time.Time
	readAt       time.Time
	storedAt     time.Time
	answeredAt   time.Time
	letGoAt      time.Time
	letGoReason  string
	mark         int
}

func forceApplyHold(t *testing.T, rig *Rig, c Case, run Trial) *applyForcing {
	t.Helper()
	switch value := os.Getenv(ForceApplyHoldEnv); value {
	case "":
		return nil
	case "1":
	default:
		t.Fatalf("forcing: %s=%q: set it to 1 or leave it unset", ForceApplyHoldEnv, value)
	}
	if c.Row != "A4" || c.Shape != BeforeLanding || run != (Trial{Fault: Transient, Variant: Envoy}) {
		return nil
	}
	f := &applyForcing{t: t, rig: rig, c: c, answered: make(chan struct{}), readSeen: make(chan struct{}), letGo: make(chan struct{})}
	t.Cleanup(f.report)
	return f
}

func (f *applyForcing) secondStarted(name string, start, deadline, sendDeadline time.Time) {
	if f == nil {
		return
	}
	f.mu.Lock()
	f.name, f.start, f.deadline, f.sendDeadline = name, start, deadline, sendDeadline
	f.mu.Unlock()
}

func (f *applyForcing) secondAnswered() {
	if f == nil {
		return
	}
	f.answer.Do(func() {
		f.mu.Lock()
		f.answeredAt = time.Now()
		f.mu.Unlock()
		close(f.answered)
	})
}

func (f *applyForcing) readSubject() string {
	return strings.TrimSuffix(natsserver.JSApiMsgGetT, "%s") + f.c.Stream
}

func (f *applyForcing) leaderStored() (uint64, bool) {
	srv := f.rig.Cluster.Servers[leaderMember].NATSServer()
	if srv == nil {
		return 0, false
	}
	info, err := srv.Jsz(&natsserver.JSzOptions{Account: f.c.Account, Streams: true})
	if err != nil {
		return 0, false
	}
	for _, detail := range info.AccountDetails {
		for _, held := range detail.Streams {
			if held.Name == f.c.Stream {
				return held.State.LastSeq, true
			}
		}
	}
	return 0, false
}

func (f *applyForcing) beforeRelease(t *testing.T) {
	if f == nil {
		return
	}
	t.Helper()
	f.mu.Lock()
	name, deadline := f.name, f.deadline
	f.mu.Unlock()
	if deadline.IsZero() {
		t.Fatalf("forcing: the trial came to its release with no second writer started")
	}
	stored, ok := f.leaderStored()
	if !ok {
		t.Fatalf("forcing: member 0's own state of %s could not be read", f.c.Stream)
	}
	f.storedWas = stored
	f.mark = f.rig.Hooks.Mark()
	leader := testnats.OnServer(f.rig.Cluster.Servers[leaderMember])
	f.stamp = f.rig.Hooks.Hold(testnats.LastSeqCheck, testnats.After(f.mark), testnats.Subject(f.c.Subject), testnats.Stream(f.c.Stream), leader)
	testnats.SetOnReached(f.stamp, func() {
		f.mu.Lock()
		f.checkAt = time.Now()
		f.mu.Unlock()
	})
	f.stamp.Release()
	f.apply = f.rig.Hooks.Hold(testnats.StreamApply, testnats.After(f.mark), testnats.Subject(f.c.Subject), testnats.Stream(f.c.Stream), leader)
	testnats.SetOnReached(f.apply, func() {
		f.mu.Lock()
		f.appliedAt = time.Now()
		f.mu.Unlock()
	})
	f.read = f.rig.Hooks.Hold(testnats.ClientPublish, testnats.After(f.mark), testnats.Subject(f.readSubject()), testnats.ClientNamed(name))
	testnats.SetOnReached(f.read, func() {
		f.mu.Lock()
		f.readAt = time.Now()
		f.mu.Unlock()
		f.readOnce.Do(func() { close(f.readSeen) })
	})
	f.mu.Lock()
	f.released = time.Now()
	f.mu.Unlock()
	go f.letThrough(deadline)
}

func (f *applyForcing) letThrough(deadline time.Time) {
	defer close(f.letGo)
	reason := "the second writer's cleanup read reached its server"
	select {
	case <-f.readSeen:
	case <-f.answered:
		reason = "the second writer answered before its cleanup read"
	case <-time.After(time.Until(deadline.Add(5 * time.Second))):
		reason = "neither the cleanup read nor the answer came 5 s after the writer's deadline"
	}
	f.apply.Release()
	wait := time.Now().Add(5 * time.Second)
	for time.Now().Before(wait) {
		if stored, ok := f.leaderStored(); ok && stored > f.storedWas {
			f.mu.Lock()
			f.storedAt = time.Now()
			f.mu.Unlock()
			break
		}
		time.Sleep(time.Millisecond)
	}
	f.read.Release()
	f.mu.Lock()
	f.letGoAt, f.letGoReason = time.Now(), reason
	f.mu.Unlock()
}

func (f *applyForcing) report() {
	t := f.t
	f.mu.Lock()
	released, deadline := f.released, f.deadline
	f.mu.Unlock()
	if released.IsZero() {
		t.Logf("forcing: the trial ended before the release")
		return
	}
	select {
	case <-f.letGo:
	case <-time.After(time.Until(deadline.Add(10 * time.Second))):
	}
	f.mu.Lock()
	name, start, sendDeadline, checkAt, appliedAt, readAt, storedAt, answeredAt, letGoAt, reason := f.name, f.start, f.sendDeadline, f.checkAt, f.appliedAt, f.readAt, f.storedAt, f.answeredAt, f.letGoAt, f.letGoReason
	f.mu.Unlock()
	for _, hold := range []struct {
		hold *testnats.Hold
		seen time.Time
	}{{f.stamp, checkAt}, {f.apply, appliedAt}, {f.read, readAt}} {
		if hold.seen.IsZero() {
			hold.hold.Disarm()
		}
	}
	at := func(when time.Time) string {
		if when.IsZero() {
			return "never"
		}
		return "+" + when.Sub(start).Round(time.Millisecond).String()
	}
	t.Logf("forcing: apply hold: the second writer's send deadline %s and deadline %s after its start; released at %s, %s before the send deadline",
		at(sendDeadline), at(deadline), at(released), sendDeadline.Sub(released).Round(time.Millisecond))
	t.Logf("forcing: apply hold: member 0 checked the released write at %s and held its apply at %s; the second writer's cleanup read reached its server at %s; member 0 stored the write at %s; the read was let go at %s because %s; the writer answered at %s",
		at(checkAt), at(appliedAt), at(readAt), at(storedAt), at(letGoAt), reason, at(answeredAt))
	for _, held := range []struct {
		what  string
		point testnats.Point
		match []testnats.Match
	}{
		{"member 0's applies of the subject", testnats.StreamApply, []testnats.Match{testnats.Subject(f.c.Subject), testnats.Stream(f.c.Stream), testnats.OnServer(f.rig.Cluster.Servers[leaderMember])}},
		{"the second writer's reads of the stream", testnats.ClientPublish, []testnats.Match{testnats.Subject(f.readSubject()), testnats.ClientNamed(name)}},
	} {
		events := f.rig.Hooks.Events(held.point, append([]testnats.Match{testnats.After(f.mark)}, held.match...)...)
		first := "none"
		if len(events) > 0 {
			first = events[0].String()
		}
		t.Logf("forcing: apply hold: %s after the release: %d, the held one %s", held.what, len(events), first)
	}
}
