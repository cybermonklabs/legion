package nativeclient_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func TestCell3aFirstWriteRecoversAnUnconfirmedNotFound(t *testing.T) {
	t.Parallel()
	ctx := contextID(t, "scope-o")
	floor := *activatedPosition(ctx, 20)
	r := startPreparedSessionRig(t, nil, nil, func(r *sessionRig) {
		r.bucket.put(t, floor)
		r.bucket.staleReads = []nativeclient.PositionRead{{}}
		r.host.begin(ctx)
	})
	r.answerTail(r.requestOf(listenerwire.CatchupVerbTail, 1), 21)
	reg := r.requestOf(listenerwire.CatchupVerbRegister, 1)
	req := r.registerRequest(reg)
	answerOn(r, reg, listenerwire.CatchupRegisterResult{Commit: commitOf(req, registrationSeq, 20, t0), MailboxStreamID: streamA, AccountedSeq: 20, AccountedAt: t0}, listenerwire.EncodeCatchup[listenerwire.CatchupRegisterResult])
	testwait.Until(t, "initial conflict recovered or retried", func() (nativeclient.ContextView, bool) {
		v, err := r.s.View(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		return v, v.MailboxSeq >= 20 || r.countsOf(nativeclient.CountPositionConflict) > 0
	})
	r.countOf(nativeclient.CountPositionConflict, 1)
	testwait.Until(t, "first-write reconciliation or retry armed", func() (bool, bool) {
		r.bucket.mu.Lock()
		stored := r.bucket.stores > 0
		r.bucket.mu.Unlock()
		retry := slices.ContainsFunc(r.clock.Armed(), t0.Add(sessionPeriods.Retry).Equal)
		return retry, stored || retry
	})
	r.clock.Advance(sessionPeriods.Retry)
	testwait.Until(t, "a confirmed first position", func() (int, bool) {
		r.bucket.mu.Lock()
		defer r.bucket.mu.Unlock()
		return r.bucket.stores, r.bucket.stores > 0
	})
	p, _, _ := r.bucket.held(t)
	if p.MailboxSeq < 20 || p.SourceStreamID != floor.SourceStreamID || p.SourceSeq < floor.SourceSeq || p.RegistrationSeq != floor.RegistrationSeq || p.RegistrationStream != floor.RegistrationStream {
		t.Fatalf("first confirmed write lowered the stored floor: %+v; want %+v", p, floor)
	}
	read := r.requestOf(listenerwire.CatchupVerbCatchup, 1)
	rq := r.catchupRequest(read)
	if cursorOf(rq) < 20 {
		t.Fatalf("first read starts at %d, want stored floor 20", cursorOf(rq))
	}
	r.frame(r.liveCopyFor(20, 19))
	r.read(read, 21, 21)
	if call := r.hostCall(1); call.copy == nil || call.copy.MailboxSeq != 21 {
		t.Fatalf("host received %+v, want only copy 21 above the stored floor", call)
	}
}

func TestCell3bScopeReturnRecoversItsSurvivingKey(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 15), nil)
	r.connect(15)
	r.readDone()
	old := r.link()
	n, err := r.s.ChangeScope(testwait.Context(t), native.TokenAnswer{Scope: "scope-n", Projects: []string{"INFRA"}}, []string{originTopic})
	if err != nil {
		t.Fatal(err)
	}
	reg := r.publishedOn(verbSubject(t, listenerwire.CatchupVerbRegister, n), 1)
	answerOn(r, reg, listenerwire.CatchupRegisterResult{Commit: commitOf(r.registerRequest(reg), registrationSeq, 3, t0), MailboxStreamID: streamA, AccountedSeq: 3, AccountedAt: t0}, listenerwire.EncodeCatchup[listenerwire.CatchupRegisterResult])
	retire := r.requestOf(listenerwire.CatchupVerbRetire, 1)
	answerOn(r, retire, *retiredBy(r.retireRequest(retire)), native.EncodeContextCommitAnswer)
	testwait.Until(t, "A's connection closed", func() (bool, bool) { return old.isClosed(), old.isClosed() })
	a, err := r.s.ChangeScope(testwait.Context(t), rigToken, []string{originTopic})
	if err != nil {
		t.Fatal(err)
	}
	if a != r.ctx {
		t.Fatalf("return context %s, want %s", a, r.ctx)
	}
	returned := r.link()
	tail := r.publishedOn(verbSubject(t, listenerwire.CatchupVerbTail, a), 2)
	r.answerTail(tail, 16)
	reg = r.publishedOn(verbSubject(t, listenerwire.CatchupVerbRegister, a), 1)
	answerOn(r, reg, listenerwire.CatchupRegisterResult{Commit: commitOf(r.registerRequest(reg), registrationSeq, 15, t0), MailboxStreamID: streamA, AccountedSeq: 15, AccountedAt: t0}, listenerwire.EncodeCatchup[listenerwire.CatchupRegisterResult])
	testwait.Until(t, "A's recovered position or conflicting fresh write", func() (int, bool) {
		r.bucket.mu.Lock()
		defer r.bucket.mu.Unlock()
		return len(r.bucket.writes), len(r.bucket.writes) > 1
	})
	r.bucket.mu.Lock()
	writes := append([]native.NativePosition(nil), r.bucket.writes...)
	r.bucket.mu.Unlock()
	for _, p := range writes {
		if p.MailboxSeq < 15 {
			t.Fatalf("return to A wrote below its surviving floor: %+v", p)
		}
	}
	read := r.publishedOn(verbSubject(t, listenerwire.CatchupVerbCatchup, a), 2)
	rq := r.catchupRequest(read)
	if cursorOf(rq) < 15 {
		t.Fatalf("return to A read from %d, want 15", cursorOf(rq))
	}
	if read.link != returned {
		t.Fatal("return read used an old connection")
	}
	r.frame(r.liveCopyFor(15, 14))
	copy16 := serviceFrame(t, copyHeader(t, r.mailbox, streamA, 16), r.mailbox, 16, streamA, rq.RequestID, 15, envelopeBody(t, 16))
	r.frame(copy16)
	answerOn(r, read, listenerwire.CatchupCatchupAnswer{RequestID: rq.RequestID, Result: &listenerwire.CatchupFramesResult{MailboxStreamID: streamA, TailSeq: 16, TailAt: t0, LastFrameSeq: 16}}, listenerwire.EncodeCatchup[listenerwire.CatchupCatchupAnswer])
	if call := r.hostCall(1); call.copy == nil || call.copy.MailboxSeq != 16 {
		t.Fatalf("host received %+v, want only returned copy 16", call)
	}
}

func TestCell4EndStopsEveryStagedContinuation(t *testing.T) {
	t.Parallel()
	for _, verb := range []listenerwire.CatchupVerb{listenerwire.CatchupVerbRegister, listenerwire.CatchupVerbFollow, listenerwire.CatchupVerbUnfollow} {
		for _, answer := range []string{"part", "manifest", native.ContextRefusalTextMissing, native.ContextRefusalAuthorityMissing} {
			t.Run(string(verb)+"/"+answer, func(t *testing.T) {
				t.Parallel()
				topics := make([]string, 180)
				for i := range topics {
					topics[i] = fmt.Sprintf("notifications.agent.INFRA.%03d%s", i, strings.Repeat("x", 3500))
				}
				var r *sessionRig
				if verb == listenerwire.CatchupVerbRegister {
					r = startSessionRig(t, nil, func(c *nativeclient.SessionConfig) { c.Topics = topics })
				} else {
					r = startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 3), func(c *nativeclient.SessionConfig) {
						if verb == listenerwire.CatchupVerbUnfollow {
							c.Topics = topics
						}
					})
					r.connect(3)
					r.readDone()
					topicCall(func() error {
						if verb == listenerwire.CatchupVerbUnfollow {
							return r.s.Unfollow(testwait.Context(t), r.ctx, topics)
						}
						return r.s.Follow(testwait.Context(t), r.ctx, topics)
					})
				}
				part := r.requestOf(verb, 1)
				req, err := native.DecodeContextPartRequest(part.msg.Data)
				if err != nil {
					t.Fatalf("expected a staged body: %v", err)
				}
				if answer == "manifest" {
					answerOn(r, part, native.ContextPartAnswer{Change: req.Change, Stored: uint64(len(req.Items))}, native.EncodeContextPartAnswer)
					part = r.requestOf(verb, 2)
					req, err = native.DecodeContextPartRequest(part.msg.Data)
					if err != nil {
						t.Fatalf("expected final topic part: %v", err)
					}
				}
				ended := endOf(t, r.s)
				retirement := r.requestOf(listenerwire.CatchupVerbRetire, 1)
				before := len(r.published.all())
				if answer == "part" || answer == "manifest" {
					answerOn(r, part, native.ContextPartAnswer{Change: req.Change, Stored: uint64(len(req.Items))}, native.EncodeContextPartAnswer)
				} else {
					answerOn(r, part, native.ContextRefusal{Change: req.Change, Refused: answer}, native.EncodeContextRefusal)
				}
				// A subsequent refused control is a barrier on the same fake link and session loop.
				r.inject(&nats.Msg{Subject: controlSubject(), Data: []byte(`{"v":1,"type":"replay"}`)})
				r.countOf(nativeclient.CountControlRefused, 1)
				if got := r.published.all(); len(got) != before {
					t.Fatalf("end continued staged %s after %s: published %s", verb, answer, got[before].msg.Subject)
				}
				answerOn(r, retirement, *retiredBy(r.retireRequest(retirement)), native.EncodeContextCommitAnswer)
				endedWell(t, testwait.Receive(t, "the end", ended))
			})
		}
	}
}

func TestCell7HandleUnfollowRecoveryCompletes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, reason, state string }{
		{"retired", native.ContextRefusalRetired, lostState},
		{"unknown lost head", native.ContextRefusalUnknown, lostState},
		{"unknown missing head", native.ContextRefusalUnknown, emptyState},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handled := make(chan error, 1)
			var r *sessionRig
			r = startPreparedSessionRig(t, activatedPosition(contextID(t, "scope-o"), 3), nil, func(r *sessionRig) {
				r.host.handle = func(ctx context.Context, _ nativeclient.Copy) (nativeclient.HostOutcome, error) {
					err := r.host.withUnfollowRecovery(r.mailbox, func() error { return r.s.UnfollowInEachContext(ctx, originTopic) })
					handled <- err
					return nativeclient.HostApplied, err
				}
			})
			r.connect(3)
			r.readDone()
			r.frame(r.liveCopyFor(4, 3))
			r.hostCall(1)
			unfollow := r.requestOf(listenerwire.CatchupVerbUnfollow, 1)
			r.answerTopic(unfollow, listenerwire.CatchupVerbUnfollow, &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalCode(tc.reason)})
			tail := r.requestOf(listenerwire.CatchupVerbTail, 2)
			b := bindingOf(t, r.ctx, tc.reason, tc.state, t0)
			answerOn(r, tail, listenerwire.CatchupTailAnswer{RequestID: r.tailRequest(tail), Challenge: &listenerwire.CatchupTailChallenge{ContextChallenge: native.ContextChallenge{Change: r.tailRequest(tail), Challenge: b}}}, listenerwire.EncodeCatchup[listenerwire.CatchupTailAnswer])
			testwait.WithinPolling(t, 3*time.Second, time.Millisecond, "the recovery's ReportGap during Handle", func() bool { return len(r.host.calls.all()) >= 2 })
			call := r.hostCall(2)
			if call.gap == nil || call.gap.RecordKey != recordKeyOf(t, b) {
				t.Fatalf("recovery call %+v, want challenge gap", call)
			}
			reg := r.requestOf(listenerwire.CatchupVerbRegister, 1)
			answerOn(r, reg, listenerwire.CatchupRegisterResult{Commit: commitOf(r.registerRequest(reg), registrationSeq, 3, t0), MailboxStreamID: streamA, AccountedSeq: 3, AccountedAt: t0}, listenerwire.EncodeCatchup[listenerwire.CatchupRegisterResult])
			retry := r.requestOf(listenerwire.CatchupVerbUnfollow, 2)
			r.answerTopic(retry, listenerwire.CatchupVerbUnfollow, nil)
			if err := testwait.Receive(t, "Handle's unfollow", handled); err != nil {
				t.Fatal(err)
			}
			r.positionAtLeast(4)
		})
	}
}

func TestCell16HostAnswerBoundRejectsLateSuccess(t *testing.T) {
	t.Parallel()
	cell16(t, true)
}

func TestCell16HostAnswerBoundAcceptsInTimeSuccess(t *testing.T) {
	t.Parallel()
	cell16(t, false)
}

func cell16(t *testing.T, late bool) {
	for _, kind := range []string{"report", "question"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			const bound = 7 * time.Second
			var mu sync.Mutex
			durable := map[string]bool{}
			calls := 0
			firstReturned := make(chan struct{})
			secondEntered := make(chan struct{})
			releaseSecond := make(chan struct{})
			t.Cleanup(func() {
				select {
				case <-releaseSecond:
				default:
					close(releaseSecond)
				}
			})
			r := startPreparedSessionRig(t, nil, func(cfg *nativeclient.SessionConfig) { cfg.HostAnswer = bound }, func(r *sessionRig) {
				if kind == "report" {
					r.host.report = func(ctx context.Context, g nativeclient.Gap) (nativeclient.HostOutcome, error) {
						mu.Lock()
						calls++
						n := calls
						was := durable[g.RecordKey]
						durable[g.RecordKey] = true
						mu.Unlock()
						if n == 1 {
							if late {
								<-ctx.Done()
							}
							close(firstReturned)
						} else {
							close(secondEntered)
							select {
							case <-releaseSecond:
							case <-ctx.Done():
							}
						}
						if was {
							return nativeclient.HostAlreadyApplied, nil
						}
						return nativeclient.HostApplied, nil
					}
				} else {
					r.host.question = func(ctx context.Context, _, _ string, _ *time.Time) (bool, error) {
						mu.Lock()
						calls++
						n := calls
						mu.Unlock()
						if n == 1 {
							if late {
								<-ctx.Done()
							}
							close(firstReturned)
						} else {
							close(secondEntered)
							select {
							case <-releaseSecond:
							case <-ctx.Done():
							}
						}
						return true, nil
					}
				}
			})
			reg := r.requestOf(listenerwire.CatchupVerbRegister, 1)
			state := lostState
			if kind == "question" {
				state = emptyState
			}
			b := bindingOf(t, r.ctx, native.ContextChallengeUnknown, state, t0)
			req := r.registerRequest(reg)
			answerOn(r, reg, native.ContextChallenge{Change: req.Change, Challenge: b}, native.EncodeContextChallenge)
			if late {
				r.clock.AwaitArmedAt(t, "host answer bound", t0.Add(bound))
				r.clock.Set(t0.Add(bound))
			}
			testwait.Receive(t, "first host call returned", firstReturned)
			if late {
				outcome := testwait.Until(t, "retry armed or acknowledged registration", func() (string, bool) {
					for _, p := range r.published.all() {
						if p.msg.Subject == reg.msg.Subject && p.msg.Reply != reg.msg.Reply {
							return "acknowledged", true
						}
					}
					if slices.ContainsFunc(r.clock.Armed(), t0.Add(bound+sessionPeriods.Retry).Equal) {
						return "retry", true
					}
					return "", false
				})
				if outcome != "retry" {
					t.Fatalf("late %s success sent an acknowledged registration", kind)
				}
				r.clock.Set(t0.Add(bound + sessionPeriods.Retry))
				testwait.Receive(t, "same challenge retried", secondEntered)
				if kind == "report" {
					mu.Lock()
					n := len(durable)
					mu.Unlock()
					if n != 1 {
						t.Fatalf("retry wrote %d durable records, want one", n)
					}
				}
				close(releaseSecond)
			}
			acknowledged := r.requestOf(listenerwire.CatchupVerbRegister, 2)
			if a := r.registerRequest(acknowledged).Acknowledges; a == nil || *a != b {
				t.Fatalf("acknowledgment %+v, want original binding %+v", a, b)
			}
		})
	}
}
