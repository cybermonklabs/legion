package nativeclient_test

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func TestSessionSavedSourcePlaceHoldsFirstHandleForSessionAndRole(t *testing.T) {
	t.Parallel()
	pos := activatedPosition(contextID(t, "scope-o"), 3)
	pos.SourceStreamID, pos.SourceSeq = sourceStream, 77
	entered := make(chan struct{})
	release := make(chan struct{})
	var (
		mu     sync.Mutex
		events []string
		copies []nativeclient.Copy
	)
	record := func(event string) {
		mu.Lock()
		events = append(events, event)
		mu.Unlock()
	}
	r := startPreparedSessionRig(t, pos, func(cfg *nativeclient.SessionConfig) {
		cfg.Roles = []nativeclient.HeldRole{sessionHeldRole()}
	}, func(r *sessionRig) {
		r.host.savedSource = func(ctx context.Context, sid, cid string, src *nativeclient.SourcePlace) {
			if sid != session || cid != r.ctx || src == nil || *src != (nativeclient.SourcePlace{StreamID: sourceStream, Seq: 77}) {
				t.Errorf("SavedSourcePlace(%q, %q, %+v), want (%q, %q, %s/77)", sid, cid, src, session, r.ctx, sourceStream)
			}
			record("saved-enter")
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return
			}
			record("saved-return")
		}
		r.host.handle = func(_ context.Context, c nativeclient.Copy) (nativeclient.HostOutcome, error) {
			mu.Lock()
			copies = append(copies, c)
			events = append(events, "handle:"+c.MailboxSubject)
			mu.Unlock()
			return nativeclient.HostApplied, nil
		}
	})
	testwait.Receive(t, "SavedSourcePlace entered", entered)

	if _, err := r.s.View(testwait.Context(t)); err != nil {
		t.Fatalf("owner loop blocked while SavedSourcePlace waited: %v", err)
	}
	r.answerTail(r.requestOf(listenerwire.CatchupVerbTail, 1), 4)
	r.read(r.requestOf(listenerwire.CatchupVerbCatchup, 1), 4, 4)

	roleSubject := serveSessionRoleCopy(r, 1)

	r.frame(message{})
	r.countOf(nativeclient.CountFrameRefused, 1)
	mu.Lock()
	early := slices.Clone(events)
	mu.Unlock()
	if !slices.Equal(early, []string{"saved-enter"}) {
		t.Fatalf("events while SavedSourcePlace blocked: %q, want only saved-enter", early)
	}

	close(release)
	testwait.Until(t, "both session and role Handle calls completed", func() (int, bool) {
		mu.Lock()
		defer mu.Unlock()
		return len(copies), len(copies) == 2
	})
	mu.Lock()
	gotEvents := slices.Clone(events)
	gotCopies := slices.Clone(copies)
	mu.Unlock()
	if gotEvents[0] != "saved-enter" || gotEvents[1] != "saved-return" {
		t.Fatalf("event order %q, want saved-enter then saved-return before any Handle", gotEvents)
	}
	var sawSession, sawRole bool
	for _, c := range gotCopies {
		switch c.MailboxSubject {
		case r.mailbox:
			sawSession = true
			if c.Source == nil || *c.Source != (nativeclient.SourcePlace{StreamID: sourceStream, Seq: 4}) {
				t.Fatalf("session copy source %+v, want %s/4", c.Source, sourceStream)
			}
		case roleSubject:
			sawRole = true
			if c.Source != nil {
				t.Fatalf("role copy source %+v, want nil", c.Source)
			}
		}
	}
	if !sawSession || !sawRole {
		t.Fatalf("handled copies %+v, want both session and role", gotCopies)
	}
	if calls := r.host.sources.all(); len(calls) != 1 {
		t.Fatalf("SavedSourcePlace calls %d, want 1", len(calls))
	}
}

func sessionHeldRole() nativeclient.HeldRole {
	role := heldRole(1, 7, map[string]listenerwire.RoleClaimProject{roleProject: {HandledPosition: 10, ExpiryFloor: 10}})
	role.Claim.Holder.ClientInstanceID = "instance-1"
	return role
}

// serveSessionRoleCopy answers the session's nth role read with role copy 11, on the connection
// that asked, and returns the role's mailbox.
func serveSessionRoleCopy(r *sessionRig, nth int) string {
	r.t.Helper()
	subject, err := native.RoleMailboxSubject(roleProject, roleName)
	if err != nil {
		r.t.Fatal(err)
	}
	read := r.roleReadOf(nth)
	header, err := native.BuildRoleCopyHeader(native.RoleCopy{
		OriginSubject:   roleOrigin,
		Sender:          "s9",
		PublicationID:   native.MsgIDPublicationID("role-pub-11"),
		OriginProject:   roleProject,
		MailboxSubject:  subject,
		MailboxStreamID: streamA,
		Predecessor:     10,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	frame, err := native.BuildServiceFrame(native.ServiceFrame{
		Kind:         native.FrameKindCatchup,
		Stored:       native.StoredCopy{Subject: subject, Sequence: 11, StoredAt: storedAt(11), Headers: header.Map()},
		ReadStreamID: streamA,
		RequestID:    read.req.Request,
		LastSequence: 10,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	read.p.link.in <- &nats.Msg{Subject: r.live, Header: nats.Header(frame.Map()), Data: envelopeBody(r.t, 11)}
	r.answerRoleRead(read.p, native.RoleCatchupAnswer{Request: read.req.Request, MailboxStreamID: streamA, Frames: 1, LastSeq: 11}, read.req)
	return subject
}

func registerSession(r *sessionRig, reg published, seq uint64) {
	r.t.Helper()
	answerOn(r, reg, listenerwire.CatchupRegisterResult{
		Commit: commitOf(r.registerRequest(reg), seq, 20, t0), MailboxStreamID: streamA, AccountedSeq: 20, AccountedAt: t0,
	}, listenerwire.EncodeCatchup[listenerwire.CatchupRegisterResult])
}

func handledOf(r *sessionRig, mailbox string) int {
	n := 0
	for _, c := range r.host.calls.all() {
		if c.copy != nil && c.copy.MailboxSubject == mailbox {
			n++
		}
	}
	return n
}

func TestAReplayBeforeTheFirstWriteDoesNotStopTheStart(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, nil, nil)
	reg := r.requestOf(listenerwire.CatchupVerbRegister, 1)
	r.answerTail(r.requestOf(listenerwire.CatchupVerbTail, 1), 20)
	r.frame(replayFrame(t, copyHeader(t, r.mailbox, streamA, 8), r.mailbox, 8, 7, "operator-1", envelopeBody(t, 8)))
	r.frame(message{})
	r.countOf(nativeclient.CountFrameRefused, 1)
	registerSession(r, reg, registrationSeq)
	if call := r.hostCall(1); call.copy == nil || call.copy.MailboxSeq != 8 || call.copy.Replay != "operator-1" {
		t.Fatalf("the host got %+v, want the replayed copy 8", call)
	}
	if told := r.host.sources.all(); len(told) != 1 || told[0].source != nil {
		t.Fatalf("the host was told the saved places %+v before the replay, want none saved, once", told)
	}
	if p, _, stores := r.bucket.held(t); stores == 0 || p.RegistrationSeq != registrationSeq {
		t.Fatalf("the start stored %+v in %d writes, want its registration %d", p, stores, registrationSeq)
	}
}

func TestAReturnDoesNotStrandARoleMessageThatWaitsForTheSavedPlace(t *testing.T) {
	t.Parallel()
	gate := make(chan struct{})
	open := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(open)
	r := startPreparedSessionRig(t, nil, func(cfg *nativeclient.SessionConfig) {
		cfg.Roles = []nativeclient.HeldRole{sessionHeldRole()}
	}, func(r *sessionRig) { r.bucket.gate = gate })
	registerSession(r, r.requestOf(listenerwire.CatchupVerbRegister, 1), registrationSeq)
	r.answerTail(r.requestOf(listenerwire.CatchupVerbTail, 1), 20)
	testwait.Until(t, "the first write on its way", func() (bool, bool) {
		r.bucket.mu.Lock()
		defer r.bucket.mu.Unlock()
		return r.bucket.gate == nil, r.bucket.gate == nil
	})
	mailbox := serveSessionRoleCopy(r, 1)
	r.frame(message{})
	r.countOf(nativeclient.CountFrameRefused, 1)
	accessSessionMove(r, "scope-n")
	accessSessionMove(r, "scope-o")
	r.clock.Advance(2 * sessionPeriods.Heartbeat)
	again := r.publishedOn(verbSubject(t, listenerwire.CatchupVerbRegister, r.ctx), 2)
	open()
	r.answerTail(r.publishedOn(verbSubject(t, listenerwire.CatchupVerbTail, r.ctx), 2), 20)
	registerSession(r, again, registrationSeq+1)
	role := sessionHeldRole()
	claim, err := json.Marshal(role.Claim)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.s.HoldRole(testwait.Context(t), r.ctx, role.Role, claim); err != nil {
		t.Fatal(err)
	}
	if n := handledOf(r, mailbox); n != 0 {
		t.Fatalf("the host got the role message %d times before its context's new run read it", n)
	}
	serveSessionRoleCopy(r, 2)
	testwait.Until(t, "the role message at the host", func() (int, bool) { n := handledOf(r, mailbox); return n, n == 1 })
}

func TestARoleMessageThatWaitsForTheSavedPlaceWaitsForTheOwnLossCheckToo(t *testing.T) {
	t.Parallel()
	entered, release := make(chan struct{}), make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	t.Cleanup(free)
	r := startPreparedSessionRig(t, activatedPosition(contextID(t, "scope-o"), 3), func(cfg *nativeclient.SessionConfig) {
		cfg.Roles = []nativeclient.HeldRole{sessionHeldRole()}
	}, func(r *sessionRig) {
		r.host.savedSource = func(ctx context.Context, _, _ string, _ *nativeclient.SourcePlace) {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
	})
	testwait.Receive(t, "SavedSourcePlace entered", entered)
	r.connect(3)
	r.readDone()
	mailbox := serveSessionRoleCopy(r, 1)
	r.frame(republished(t, amendedMarker(native.GapKindContextUnknown, r.ctx), r.mailbox, 12, 3, nil))
	tail := r.requestOf(listenerwire.CatchupVerbTail, 2)
	free()
	testwait.Until(t, "the machine to take the saved place", func() (bool, bool) {
		r.checkMu.Lock()
		defer r.checkMu.Unlock()
		waits := slices.ContainsFunc(nativeclient.HostLanes(r.inv.m), func(l nativeclient.HostLane) bool { return l.Untold })
		return !waits, !waits
	})
	if n := handledOf(r, mailbox); n != 0 {
		t.Fatalf("the host got the role message %d times while the check after the context's own loss had no answer", n)
	}
	r.answerTail(tail, 12)
	testwait.Until(t, "the role message at the host", func() (int, bool) { n := handledOf(r, mailbox); return n, n == 1 })
}

func TestSessionSavedSourcePlaceAbsentConflictLifecycleAndClose(t *testing.T) {
	t.Parallel()
	t.Run("absent start notifies nil once before Handle", func(t *testing.T) {
		t.Parallel()
		r := startSessionRig(t, nil, nil)
		reg := r.requestOf(listenerwire.CatchupVerbRegister, 1)
		answerOn(r, reg, listenerwire.CatchupRegisterResult{
			Commit:          commitOf(r.registerRequest(reg), registrationSeq, 0, t0),
			MailboxStreamID: streamA,
			AccountedSeq:    0,
			AccountedAt:     t0,
		}, listenerwire.EncodeCatchup[listenerwire.CatchupRegisterResult])
		r.answerTail(r.requestOf(listenerwire.CatchupVerbTail, 1), 1)
		read := r.requestOf(listenerwire.CatchupVerbCatchup, 1)
		req := r.catchupRequest(read)
		r.frame(serviceFrame(t, copyHeader(t, r.mailbox, streamA, 1), r.mailbox, 1, streamA, req.RequestID, 0, envelopeBody(t, 1)))
		answerOn(r, read, listenerwire.CatchupCatchupAnswer{
			RequestID: req.RequestID,
			Result:    &listenerwire.CatchupFramesResult{MailboxStreamID: streamA, TailSeq: 1, TailAt: t0, LastFrameSeq: 1},
		}, listenerwire.EncodeCatchup[listenerwire.CatchupCatchupAnswer])
		r.hostCall(1)
		sources := r.host.sources.all()
		if len(sources) != 1 || sources[0].source != nil {
			t.Fatalf("SavedSourcePlace calls %+v, want one nil call", sources)
		}
	})

	t.Run("stored record with zero source notifies nil", func(t *testing.T) {
		t.Parallel()
		pos := positionAt(contextID(t, "scope-o"), 0, 0)
		pos.SourceStreamID, pos.SourceSeq = "", 0
		r := startSessionRig(t, pos, nil)
		got := awaitRecorded(t, "SavedSourcePlace with nil", r.host.sources, func(all []savedSourceCall) (savedSourceCall, bool) {
			if len(all) > 0 {
				return all[0], true
			}
			return savedSourceCall{}, false
		})
		if got.source != nil {
			t.Fatalf("SavedSourcePlace got %+v, want nil", got.source)
		}
	})

	t.Run("first-write conflict PositionFound notifies found source", func(t *testing.T) {
		t.Parallel()
		found := *activatedPosition(contextID(t, "scope-o"), 20)
		found.SourceStreamID, found.SourceSeq = sourceStream, 42
		r := startPreparedSessionRig(t, nil, nil, func(r *sessionRig) {
			r.bucket.staleReads = []nativeclient.PositionRead{{Revision: 0}}
			r.bucket.put(t, found)
		})
		reg := r.requestOf(listenerwire.CatchupVerbRegister, 1)
		answerOn(r, reg, listenerwire.CatchupRegisterResult{
			Commit:          commitOf(r.registerRequest(reg), registrationSeq, 20, t0),
			MailboxStreamID: streamA,
			AccountedSeq:    20,
			AccountedAt:     t0,
		}, listenerwire.EncodeCatchup[listenerwire.CatchupRegisterResult])
		r.answerTail(r.requestOf(listenerwire.CatchupVerbTail, 1), 21)
		got := awaitRecorded(t, "SavedSourcePlace from PositionFound", r.host.sources, func(all []savedSourceCall) (savedSourceCall, bool) {
			if len(all) > 0 {
				return all[0], true
			}
			return savedSourceCall{}, false
		})
		if got.source == nil || *got.source != (nativeclient.SourcePlace{StreamID: sourceStream, Seq: 42}) {
			t.Fatalf("PositionFound SavedSourcePlace got %+v, want %s/42", got.source, sourceStream)
		}
	})

	t.Run("no repeat on reconnect or view restart", func(t *testing.T) {
		t.Parallel()
		r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 3), nil)
		r.connect(3)
		r.link().drop()
		r.clock.AwaitArmedAt(t, "reconnect", t0.Add(rigReconnect))
		r.clock.Advance(rigReconnect)
		tail := r.requestOf(listenerwire.CatchupVerbTail, 2)
		moved := native.ContextRetirementPair{Seq: 9, Stream: restoredStream}
		answerOn(r, tail, listenerwire.CatchupTailAnswer{
			RequestID: r.tailRequest(tail),
			Result: &listenerwire.CatchupTailResult{
				MailboxStreamID: streamB,
				TailSeq:         1,
				TailAt:          r.clock.Now(),
				Registration:    tailRegistrationOf(moved, streamB, r.clock.Now()),
			},
		}, listenerwire.EncodeCatchup[listenerwire.CatchupTailAnswer])
		r.hostCall(1)
		read2 := r.requestOf(listenerwire.CatchupVerbCatchup, 2)
		req2 := r.catchupRequest(read2)
		answerOn(r, read2, listenerwire.CatchupCatchupAnswer{
			RequestID: req2.RequestID,
			Result:    &listenerwire.CatchupFramesResult{MailboxStreamID: streamB, TailSeq: 1, TailAt: r.clock.Now(), LastFrameSeq: 0},
		}, listenerwire.EncodeCatchup[listenerwire.CatchupCatchupAnswer])
		if calls := r.host.sources.all(); len(calls) != 1 {
			t.Fatalf("SavedSourcePlace called %d times across reconnect and view restart, want 1", len(calls))
		}
	})

	t.Run("return to earlier context notifies once for the fresh start", func(t *testing.T) {
		t.Parallel()
		r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 3), nil)
		r.connect(3)
		if len(r.host.sources.all()) != 1 {
			t.Fatalf("initial SavedSourcePlace calls %d, want 1", len(r.host.sources.all()))
		}
		tokN := native.TokenAnswer{AdmissionProfile: "native", AdmissionProfileVersion: "1", Scope: "scope-n", Projects: []string{"INFRA"}}
		ctxN, err := r.s.ChangeScope(testwait.Context(t), tokN, []string{originTopic})
		if err != nil {
			t.Fatal(err)
		}
		regN := r.requestOn(ctxN, listenerwire.CatchupVerbRegister, 1)
		answerOn(r, regN, listenerwire.CatchupRegisterResult{
			Commit:          commitOf(r.registerRequest(regN), 10, 3, t0),
			MailboxStreamID: streamA,
			AccountedSeq:    3,
			AccountedAt:     t0,
		}, listenerwire.EncodeCatchup[listenerwire.CatchupRegisterResult])
		r.answerTail(r.requestOn(ctxN, listenerwire.CatchupVerbTail, 1), 3)
		retO := r.requestOn(r.ctx, listenerwire.CatchupVerbRetire, 1)
		answerOn(r, retO, *retiredBy(r.retireRequest(retO)), native.EncodeContextCommitAnswer)
		testwait.Until(t, "old context O closed", func() (struct{}, bool) {
			views, err := r.s.Views(testwait.Context(t))
			if err != nil {
				t.Fatal(err)
			}
			_, held := views[r.ctx]
			return struct{}{}, !held
		})
		if _, err := r.s.ChangeScope(testwait.Context(t), rigToken, []string{originTopic}); err != nil {
			t.Fatal(err)
		}
		got := awaitRecorded(t, "fresh SavedSourcePlace on return to O", r.host.sources, func(all []savedSourceCall) ([]savedSourceCall, bool) {
			var ofO []savedSourceCall
			for _, c := range all {
				if c.context == r.ctx {
					ofO = append(ofO, c)
				}
			}
			return ofO, len(ofO) == 2
		})
		if got[1].source == nil || *got[1].source != (nativeclient.SourcePlace{StreamID: sourceStream, Seq: 3}) {
			t.Fatalf("returned O SavedSourcePlace %+v, want %s/3", got[1].source, sourceStream)
		}
	})

	t.Run("Close ends a blocked call and no Handle follows", func(t *testing.T) {
		t.Parallel()
		entered := make(chan struct{})
		handled := make(chan struct{}, 1)
		r := startPreparedSessionRig(t, activatedPosition(contextID(t, "scope-o"), 3), nil, func(r *sessionRig) {
			r.host.savedSource = func(ctx context.Context, _, _ string, _ *nativeclient.SourcePlace) {
				close(entered)
				<-ctx.Done()
			}
			r.host.handle = func(_ context.Context, _ nativeclient.Copy) (nativeclient.HostOutcome, error) {
				handled <- struct{}{}
				return nativeclient.HostApplied, nil
			}
		})
		testwait.Receive(t, "SavedSourcePlace entered", entered)
		r.answerTail(r.requestOf(listenerwire.CatchupVerbTail, 1), 4)
		r.read(r.requestOf(listenerwire.CatchupVerbCatchup, 1), 4, 4)
		r.frame(message{})
		r.countOf(nativeclient.CountFrameRefused, 1)
		if err := r.s.Close(); err != nil {
			t.Fatal(err)
		}
		select {
		case <-handled:
			t.Fatal("Handle was called after Close while SavedSourcePlace was blocked")
		default:
		}
	})
}

func (r *sessionRig) requestOn(cid string, verb listenerwire.CatchupVerb, nth int) published {
	r.t.Helper()
	subject, err := native.SessionServiceSubject(string(verb), session, cid)
	if err != nil {
		r.t.Fatal(err)
	}
	return awaitRecorded(r.t, string(verb)+" request for "+cid, r.published, func(all []published) (published, bool) {
		seen := 0
		for _, p := range all {
			if p.msg.Subject == subject {
				seen++
				if seen == nth {
					return p, true
				}
			}
		}
		return published{}, false
	})
}
