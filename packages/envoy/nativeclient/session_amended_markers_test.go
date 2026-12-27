package nativeclient_test

import (
	"context"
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
	role := heldRole(1, 7, map[string]listenerwire.RoleClaimProject{
		roleProject: {HandledPosition: 10, ExpiryFloor: 10},
	})
	role.Claim.Holder.ClientInstanceID = "instance-1"
	r := startPreparedSessionRig(t, pos, func(cfg *nativeclient.SessionConfig) {
		cfg.Roles = []nativeclient.HeldRole{role}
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

	roleSubject, err := native.RoleMailboxSubject(roleProject, roleName)
	if err != nil {
		t.Fatal(err)
	}
	roleRead := r.roleReadOf(1)
	roleReq := roleRead.req
	roleHeader, err := native.BuildRoleCopyHeader(native.RoleCopy{
		OriginSubject:   roleOrigin,
		Sender:          "s9",
		PublicationID:   native.MsgIDPublicationID("role-pub-11"),
		OriginProject:   roleProject,
		MailboxSubject:  roleSubject,
		MailboxStreamID: streamA,
		Predecessor:     10,
	})
	if err != nil {
		t.Fatal(err)
	}
	roleFrame, err := native.BuildServiceFrame(native.ServiceFrame{
		Kind:         native.FrameKindCatchup,
		Stored:       native.StoredCopy{Subject: roleSubject, Sequence: 11, StoredAt: storedAt(11), Headers: roleHeader.Map()},
		ReadStreamID: streamA,
		RequestID:    roleReq.Request,
		LastSequence: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	r.frame(message{header: roleFrame.Map(), data: envelopeBody(t, 11)})
	roleAns, err := native.EncodeRoleCatchupAnswer(native.RoleCatchupAnswer{
		Request:         roleReq.Request,
		MailboxStreamID: streamA,
		Frames:          1,
		LastSeq:         11,
	}, roleReq)
	if err != nil {
		t.Fatal(err)
	}
	r.inject(&nats.Msg{Subject: roleRead.p.msg.Reply, Data: roleAns})

	testwait.Until(t, "both session and role Deliver effects emitted while blocked", func() (int, bool) {
		r.checkMu.Lock()
		n := len(r.inv.calls)
		r.checkMu.Unlock()
		mu.Lock()
		early := len(copies)
		mu.Unlock()
		return n, n == 2 || early != 0
	})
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

	t.Run("Close releases blocked Deliver without calling Handle", func(t *testing.T) {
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
		testwait.Until(t, "copy 4 Deliver emitted while SavedSourcePlace blocked", func() (int, bool) {
			r.checkMu.Lock()
			n := len(r.inv.calls)
			r.checkMu.Unlock()
			return n, n == 1 || len(r.host.calls.all()) != 0
		})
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
