package nativeclient_test

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func accessSessionMove(r *sessionRig, scope string) string {
	r.t.Helper()
	cid, err := r.s.ChangeScope(testwait.Context(r.t), native.TokenAnswer{Scope: scope, Projects: []string{"INFRA"}}, []string{originTopic})
	if err != nil {
		r.t.Fatalf("change the scope to %s: %v", scope, err)
	}
	return cid
}

func accessSessionRegister(r *sessionRig, cid string, seq, tail uint64) published {
	r.t.Helper()
	reg := r.publishedOn(verbSubject(r.t, listenerwire.CatchupVerbRegister, cid), 1)
	registerSession(r, reg, seq, tail)
	return reg
}

func registerSession(r *sessionRig, reg published, seq, tail uint64) {
	r.t.Helper()
	answerOn(r, reg, listenerwire.CatchupRegisterResult{
		Commit: commitOf(r.registerRequest(reg), seq, tail, t0), MailboxStreamID: streamA, AccountedSeq: tail, AccountedAt: t0,
	}, listenerwire.EncodeCatchup[listenerwire.CatchupRegisterResult])
}

func accessPublished(r *sessionRig, verb listenerwire.CatchupVerb, cid string) int {
	r.t.Helper()
	if _, err := r.s.Views(testwait.Context(r.t)); err != nil {
		r.t.Fatal(err)
	}
	n := 0
	for _, p := range r.published.all() {
		if p.msg.Subject == verbSubject(r.t, verb, cid) {
			n++
		}
	}
	return n
}

func accessPositionWrites(b *fakeBucket) []string {
	return slices.DeleteFunc(b.taken(), func(op string) bool { return !strings.HasPrefix(op, "write") })
}

func TestAccessReturnReusesTheHeldConnectionAndReadsItsKeyAgain(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 15), nil)
	r.connect(15)
	r.readDone()
	held := r.link()
	n := accessSessionMove(r, "scope-n")
	r.publishedOn(verbSubject(t, listenerwire.CatchupVerbRegister, n), 1)
	left := r.link()
	reads := len(r.bucket.taken()) - len(accessPositionWrites(r.bucket))
	if back := accessSessionMove(r, "scope-o"); back != r.ctx {
		t.Fatalf("the return named %s, want %s", back, r.ctx)
	}
	if got := len(r.links.all()); got != 2 {
		t.Fatalf("the session dialled %d connections, want the return on the first one", got)
	}
	reg := accessSessionRegister(r, r.ctx, registrationSeq+1, 15)
	if reg.link != held {
		t.Fatal("the returned context registered on another connection than the one it held")
	}
	if got := len(r.bucket.taken()) - len(accessPositionWrites(r.bucket)); got <= reads {
		t.Fatal("the returned context registered without reading its position again")
	}
	r.answerTail(r.publishedOn(verbSubject(t, listenerwire.CatchupVerbTail, r.ctx), 2), 15)
	retire := r.publishedOn(verbSubject(t, listenerwire.CatchupVerbRetire, n), 1)
	answerOn(r, retire, *retiredBy(r.retireRequest(retire)), native.EncodeContextCommitAnswer)
	testwait.Until(t, "the connection of the context the session left to close", func() (bool, bool) { return left.isClosed(), left.isClosed() })
	if got := accessPublished(r, listenerwire.CatchupVerbRetire, r.ctx); got != 0 || held.isClosed() {
		t.Fatalf("the returned context sent %d retirements and its connection is closed %t, want none and open", got, held.isClosed())
	}
	p := testwait.Until(t, "the returned context's new registration stored", func() (native.NativePosition, bool) {
		p, _, _ := r.bucket.held(t)
		return p, p.RegistrationSeq == registrationSeq+1
	})
	if p.MailboxSeq != 15 {
		t.Fatalf("the returned context stored %+v, want the mailbox position 15 its key held", p)
	}
	var told []nativeclient.SourcePlace
	for _, c := range r.host.sources.all() {
		if c.context == r.ctx && c.source != nil {
			told = append(told, *c.source)
		}
	}
	if want := (nativeclient.SourcePlace{StreamID: p.SourceStreamID, Seq: p.SourceSeq}); !slices.Equal(told, []nativeclient.SourcePlace{want, want}) {
		t.Fatalf("the host was told the saved places %+v, want %+v once for each run of the context", told, want)
	}
}

func TestAccessChangeMakesNoSecondAttemptOfAWriteItStoppedWaitingFor(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 15), nil)
	r.connect(15)
	r.readDone()
	gate := make(chan struct{})
	open := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(open)
	r.bucket.mu.Lock()
	r.bucket.gate, r.bucket.loseAnswer = gate, true
	r.bucket.mu.Unlock()
	before := len(accessPositionWrites(r.bucket))
	r.frame(r.liveCopyFor(16, 15))
	r.hostCall(1)
	testwait.Until(t, "the receipt of copy 16 on its way", func() (bool, bool) {
		r.bucket.mu.Lock()
		defer r.bucket.mu.Unlock()
		return r.bucket.gate == nil, r.bucket.gate == nil
	})
	n := accessSessionMove(r, "scope-n")
	accessSessionRegister(r, n, registrationSeq, 15)
	r.answerTail(r.publishedOn(verbSubject(t, listenerwire.CatchupVerbTail, n), 1), 16)
	r.mu.Lock()
	stored := r.buckets[n]
	r.mu.Unlock()
	testwait.Until(t, "the new context registered, with its registration stored", func() (nativeclient.ContextView, bool) {
		views, err := r.s.Views(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		return views[n], views[n].Registered && views[n].Held != "" && len(accessPositionWrites(stored)) > 0
	})
	if got := accessPublished(r, listenerwire.CatchupVerbCatchup, n); got != 0 {
		t.Fatalf("the new context sent %d reads while the old one's write is owed", got)
	}
	r.clock.Advance(2 * sessionPeriods.Heartbeat)
	answered := 1
	testwait.Until(t, "the new context's read, with each heartbeat's tail check answered", func() (int, bool) {
		if accessPublished(r, listenerwire.CatchupVerbTail, n) > answered {
			answered++
			r.answerTail(r.publishedOn(verbSubject(t, listenerwire.CatchupVerbTail, n), answered), 16)
		}
		reads := accessPublished(r, listenerwire.CatchupVerbCatchup, n)
		return reads, reads > 0
	})
	open()
	testwait.Until(t, "the late write stored", func() (int, bool) {
		p, _, stores := r.bucket.held(t)
		return stores, p.MailboxSeq == 16
	})
	if err := r.s.Close(); err != nil {
		t.Fatal(err)
	}
	if got := accessPositionWrites(r.bucket)[before:]; len(got) != 1 {
		t.Fatalf("the old context's writes after copy 16 are %q, want the one attempt that went before the change stopped waiting", got)
	}
	for _, c := range r.counts.all() {
		if c.Reason == nativeclient.CountStaleAnswer && c.Detail == "position" {
			t.Fatalf("the late write's answer reached the machine: %+v", c)
		}
	}
}

func TestAccessReturnIgnoresTheEarlierRunsLateWrite(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 15), nil)
		r.connect(15)
		r.readDone()
		hold := func() func() {
			gate := make(chan struct{})
			open := sync.OnceFunc(func() { close(gate) })
			t.Cleanup(open)
			r.bucket.mu.Lock()
			defer r.bucket.mu.Unlock()
			r.bucket.gate = gate
			return open
		}
		held := func(what string) {
			t.Helper()
			testwait.Until(t, what, func() (bool, bool) {
				r.bucket.mu.Lock()
				defer r.bucket.mu.Unlock()
				return r.bucket.gate == nil, r.bucket.gate == nil
			})
		}
		openLate := hold()
		r.frame(r.liveCopyFor(16, 15))
		r.hostCall(1)
		held("the receipt of copy 16 on its way")
		accessSessionMove(r, "scope-n")
		if back := accessSessionMove(r, "scope-o"); back != r.ctx {
			t.Fatalf("the return named %s, want %s", back, r.ctx)
		}
		openConfirm := hold()
		r.clock.Advance(2 * sessionPeriods.Heartbeat)
		held("the new run's confirmation of its position on its way")
		openLate()
		testwait.Until(t, "the earlier run's late write stored", func() (native.NativePosition, bool) {
			p, _, _ := r.bucket.held(t)
			return p, p.MailboxSeq == 16
		})
		synctest.Wait()
		openConfirm()
		told := awaitRecorded(t, "the saved place of the new run", r.host.sources, func(all []savedSourceCall) ([]savedSourceCall, bool) {
			own := slices.DeleteFunc(slices.Clone(all), func(c savedSourceCall) bool { return c.context != r.ctx })
			return own, len(own) == 2
		})
		if want := (nativeclient.SourcePlace{StreamID: sourceStream, Seq: 16}); told[1].source == nil || *told[1].source != want {
			t.Fatalf("the host was told the saved place %+v of the new run, want %+v", told[1].source, want)
		}
	})
}

func TestAccessReturnIgnoresALateAnswerToTheEarlierRunsWrite(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 15), nil)
		r.connect(15)
		r.readDone()
		gate := make(chan struct{})
		answer := sync.OnceFunc(func() { close(gate) })
		t.Cleanup(answer)
		r.bucket.mu.Lock()
		r.bucket.answerGate = gate
		r.bucket.mu.Unlock()
		r.frame(r.liveCopyFor(16, 15))
		r.hostCall(1)
		testwait.Until(t, "the earlier run's write of copy 16 stored with its answer held", func() (native.NativePosition, bool) {
			p, _, _ := r.bucket.held(t)
			return p, p.MailboxSeq == 16
		})
		told := len(accessSources(r))
		accessSessionMove(r, "scope-n")
		accessSessionMove(r, "scope-o")
		r.clock.Advance(2 * sessionPeriods.Heartbeat)
		testwait.Until(t, "the new run's position confirmed", func() (int, bool) { n := len(accessSources(r)); return n, n > told })
		_, confirmed, _ := r.bucket.held(t)
		ops := len(r.bucket.taken())
		answer()
		synctest.Wait()
		accessSessionRegister(r, r.ctx, registrationSeq+1, 16)
		testwait.Until(t, "the new run's first write", func() (int, bool) { n := len(r.bucket.taken()); return n, n > ops })
		if got, want := r.bucket.taken()[ops], fmt.Sprintf("write at %d", confirmed); got != want {
			t.Fatalf("the new run's first store operation was %q, want %q at the revision it confirmed", got, want)
		}
	})
}

func TestAccessReturnStopsAnEarlierRunsConfirmation(t *testing.T) {
	t.Parallel()
	for _, first := range []bool{true, false} {
		t.Run(map[bool]string{true: "of its first write", false: "of a return"}[first], func(t *testing.T) {
			t.Parallel()
			testwait.Bubble(t, func(t testing.TB) {
				var release func()
				hold := func(b *fakeBucket) {
					gate := make(chan struct{})
					release = sync.OnceFunc(func() { close(gate) })
					t.Cleanup(release)
					b.mu.Lock()
					defer b.mu.Unlock()
					b.readGate = gate
				}
				held := func(b *fakeBucket) {
					t.Helper()
					testwait.Until(t, "the earlier run's confirmation held at its read", func() (bool, bool) {
						b.mu.Lock()
						defer b.mu.Unlock()
						return b.readGate == nil, b.readGate == nil
					})
				}
				var r *sessionRig
				if first {
					r = startPreparedSessionRig(t, nil, nil, func(r *sessionRig) {
						r.bucket.staleReads = []nativeclient.PositionRead{{}}
						r.bucket.put(t, *activatedPosition(contextID(t, "scope-o"), 15))
					})
					hold(r.bucket)
					reg := r.requestOf(listenerwire.CatchupVerbRegister, 1)
					answerOn(r, reg, listenerwire.CatchupRegisterResult{
						Commit: commitOf(r.registerRequest(reg), registrationSeq, 15, t0), MailboxStreamID: streamA, AccountedSeq: 15, AccountedAt: t0,
					}, listenerwire.EncodeCatchup[listenerwire.CatchupRegisterResult])
				} else {
					r = startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 15), nil)
					r.connect(15)
					r.readDone()
					accessSessionMove(r, "scope-n")
					hold(r.bucket)
					accessSessionMove(r, "scope-o")
				}
				held(r.bucket)
				told := len(accessSources(r))
				accessSessionMove(r, "scope-n")
				accessSessionMove(r, "scope-o")
				r.clock.Advance(2 * sessionPeriods.Heartbeat)
				testwait.Until(t, "the new run's position confirmed", func() (int, bool) { n := len(accessSources(r)); return n, n > told })
				ops := len(r.bucket.taken())
				release()
				testwait.Until(t, "the earlier run's read answered", func() (int, bool) { n := len(r.bucket.taken()); return n, n > ops })
				synctest.Wait()
				if late := r.bucket.taken()[ops:]; !slices.Equal(late, []string{"read"}) {
					t.Fatalf("the earlier run went on with %q after the new run confirmed its position, want its held read alone", late)
				}
			})
		})
	}
}

func accessSources(r *sessionRig) []savedSourceCall {
	return slices.DeleteFunc(slices.Clone(r.host.sources.all()), func(c savedSourceCall) bool { return c.context != r.ctx })
}
