//go:build natslive

package nativeclient_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func TestGoVAmendedMarkersCase6RestoredConversation(t *testing.T) {
	t.Parallel()
	for _, restarted := range []bool{false, true} {
		name := "same-view"
		if restarted {
			name = "restarted-view"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newLiveRig(t, true)
			r.position()
			durable := r.durableHost()
			host1 := newAmendedMarkerHost(durable.run(nil))

			const total = 100
			var lastSeq uint64
			for i := 1; i <= total; i++ {
				lastSeq = r.copyIn(r.ctx, mailOf("INFRA", i), "")
			}
			s1 := r.startWith(r.cluster.URLs(), "nativeclient-run1-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
				cfg.Host = host1
			})
			r.positionOf(r.ctx, "all 100 messages handled", func(p native.NativePosition) bool {
				return p.MailboxSeq == lastSeq && p.SourceSeq == total
			})
			if err := s1.Close(); err != nil {
				t.Fatal(err)
			}

			host1.forgetSourcesAbove(50)
			if restarted {
				pos, _, ok := r.storedPosition(r.ctx)
				if !ok {
					t.Fatal("missing stored position after 100 messages")
				}
				pos.ReadSeq = 0
				pos.Activated = false
				pos.Outcome = native.OutcomeRegistered
				rev := r.writer.Position(liveSession, r.ctx, pos)
				r.cluster.AwaitStreamStored(t, testnats.CatchupStoreAccount, positionsStream, 3, rev)
			}

			svc := newRoleService(r)
			svc.position = 10
			svc.items = []stored{roleCopy(11, 10)}

			newMsg := mailOf("INFRA", 101)
			newSeq := r.copyIn(r.ctx, newMsg, "")

			host2 := newAmendedMarkerHost(durable.run(nil))
			host2.handledSources = host1.handledSources
			savedEntered, savedRelease := host2.gateSavedSource()
			s2 := r.startWith(r.cluster.URLs(), "nativeclient-run2-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
				cfg.Host = host2
				cfg.Roles = []nativeclient.HeldRole{liveHeldRole(1, 7, 10)}
			})
			testwait.Receive(t, "SavedSourcePlace entered on restart", savedEntered)
			if read := svc.read(1); read.req.Position != 10 {
				t.Fatalf("role read %+v, want position 10", read.req)
			}
			r.flushed(s2)
			if got := host2.copies.all(); len(got) != 0 {
				t.Fatalf("Handle ran while SavedSourcePlace was blocked: %+v", got)
			}
			close(savedRelease)

			r.until("new message 101 and role copy 11 delivered after SavedSourcePlace returned", func() bool {
				copies := host2.copies.all()
				return slices.ContainsFunc(copies, func(c nativeclient.Copy) bool { return c.MailboxSeq == newSeq }) &&
					slices.ContainsFunc(copies, func(c nativeclient.Copy) bool { return c.MailboxSubject == svc.subject && c.MailboxSeq == 11 })
			})

			for _, cp := range host2.copies.all() {
				if cp.MailboxSubject == r.mailbox && cp.MailboxSeq <= lastSeq {
					t.Fatalf("finished own message %d went to Handle again", cp.MailboxSeq)
				}
			}
			sources := host2.sources.all()
			if len(sources) != 1 || sources[0].source == nil || *sources[0].source != (nativeclient.SourcePlace{StreamID: "source-stream", Seq: total}) {
				t.Fatalf("SavedSourcePlace calls %+v, want one source-stream/%d", sources, total)
			}
			ev := host2.events.all()
			retIdx := slices.Index(ev, "saved-return:"+r.ctx)
			firstHandle := slices.IndexFunc(ev, func(s string) bool { return strings.HasPrefix(s, "handle:") })
			if retIdx < 0 || firstHandle < 0 || retIdx > firstHandle {
				t.Fatalf("events %q, want saved-return before first handle", ev)
			}
			if losses := host2.lossDetected.all(); len(losses) != 1 || losses[0] != (nativeclient.SourcePlace{StreamID: "source-stream", Seq: total}) {
				t.Fatalf("detected losses %+v, want source-stream/%d", losses, total)
			}
		})
	}
}

func TestGoVAmendedMarkersCase7OrdinaryRestart(t *testing.T) {
	t.Parallel()
	checkWholeRestart := func(t *testing.T, r *liveRig, durable *durableHost, prior *amendedMarkerHost, wantSource *nativeclient.SourcePlace) {
		t.Helper()
		host2 := newAmendedMarkerHost(durable.run(nil))
		host2.handledSources = prior.handledSources
		savedEntered, savedRelease := host2.gateSavedSource()
		s2 := r.startWith(r.cluster.URLs(), "nativeclient-restart-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
			cfg.Host = host2
		})
		testwait.Receive(t, "SavedSourcePlace entered on ordinary restart", savedEntered)
		close(savedRelease)
		r.awaitView(s2, "restarted session settled", func(v nativeclient.ContextView) bool {
			return v.Held != "" && !v.Reading
		})
		sources := host2.sources.all()
		if len(sources) != 1 {
			t.Fatalf("SavedSourcePlace calls %+v, want 1", sources)
		}
		if wantSource == nil {
			if sources[0].source != nil {
				t.Fatalf("SavedSourcePlace got %+v, want nil", sources[0].source)
			}
		} else if sources[0].source == nil || *sources[0].source != *wantSource {
			t.Fatalf("SavedSourcePlace got %+v, want %+v", sources[0].source, *wantSource)
		}
		if losses := host2.lossDetected.all(); len(losses) != 0 {
			t.Fatalf("ordinary restart reported false loss %+v", losses)
		}
	}

	t.Run("after-registration-marker", func(t *testing.T) {
		t.Parallel()
		r := newLiveRig(t, true)
		r.position()
		durable := r.durableHost()
		host := newAmendedMarkerHost(durable.run(nil))
		c1 := mailOf("INFRA", 10)
		c1Seq := r.copyIn(r.ctx, c1, "")
		s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) { cfg.Host = host })
		r.positionOf(r.ctx, "c1 handled", func(p native.NativePosition) bool { return p.MailboxSeq == c1Seq })
		marker := storeRegistrationMarkerUnder(t, r, r.writer.NotificationsIdentity(), r.registration)
		r.positionOf(r.ctx, "registration marker passed", func(p native.NativePosition) bool { return p.MailboxSeq >= marker })
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		checkWholeRestart(t, r, durable, host, &nativeclient.SourcePlace{StreamID: c1.source, Seq: c1.sourceSeq})
	})

	t.Run("after-refused-copy", func(t *testing.T) {
		t.Parallel()
		r := newLiveRig(t, true)
		r.position()
		durable := r.durableHost()
		host := newAmendedMarkerHost(durable.run(nil))
		c1 := mailOf("INFRA", 10)
		_ = r.copyIn(r.ctx, c1, "")
		bad := mailOf("INFRA", 11)
		bad.body = []byte("not-json")
		badSeq := r.copyIn(r.ctx, bad, "")
		s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) { cfg.Host = host })
		r.positionOf(r.ctx, "refused copy passed", func(p native.NativePosition) bool {
			return p.MailboxSeq == badSeq && p.Outcome == native.OutcomeRefused
		})
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		checkWholeRestart(t, r, durable, host, &nativeclient.SourcePlace{StreamID: c1.source, Seq: c1.sourceSeq})
	})

	t.Run("after-withheld-copy", func(t *testing.T) {
		t.Parallel()
		r := newLiveRig(t, false)
		r.position()
		mc := newMailboxCatchup(t, r)
		mc.serve(t, r.ctx, native.ContextRetirementPair{Seq: r.registration, Stream: r.writer.RegistrationStream()})
		durable := r.durableHost()
		host := newAmendedMarkerHost(durable.run(nil))
		c1 := mailOf("INFRA", 10)
		_ = r.copyIn(r.ctx, c1, "")
		wSeq := r.copyIn(r.ctx, mailOf("INFRA", 11), "")
		mc.withhold(nil, wSeq)
		s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) { cfg.Host = host })
		r.positionOf(r.ctx, "withheld copy passed", func(p native.NativePosition) bool { return p.MailboxSeq == wSeq && p.Outcome == native.OutcomeGap })
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		checkWholeRestart(t, r, durable, host, &nativeclient.SourcePlace{StreamID: c1.source, Seq: c1.sourceSeq})
	})

	t.Run("after-unopened", func(t *testing.T) {
		t.Parallel()
		r := newLiveRig(t, true)
		r.position()
		durable := r.durableHost()
		host := newAmendedMarkerHost(durable.run(nil))
		c1 := mailOf("INFRA", 10)
		r.copyIn(r.ctx, c1, "")
		uSeq := r.copyIn(r.ctx, mailOf("INFRA", 11), "")
		host.handleHook = func(_ context.Context, c nativeclient.Copy) (nativeclient.HostOutcome, error, bool) {
			return nativeclient.HostUnopened, nil, c.MailboxSeq == uSeq
		}
		s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) { cfg.Host = host })
		r.positionOf(r.ctx, "unopened copy passed", func(p native.NativePosition) bool {
			return p.MailboxSeq == uSeq && p.Outcome == native.OutcomeGap
		})
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		checkWholeRestart(t, r, durable, host, &nativeclient.SourcePlace{StreamID: c1.source, Seq: c1.sourceSeq})
	})

	t.Run("after-message-sent-twice", func(t *testing.T) {
		t.Parallel()
		r := newLiveRig(t, true)
		r.position()
		durable := r.durableHost()
		host := newAmendedMarkerHost(durable.run(nil))
		first := mailOf("INFRA", 10)
		r.copyIn(r.ctx, first, "")
		second := first
		second.sourceSeq = 25
		secondSeq := r.copyIn(r.ctx, second, id.New())
		s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) { cfg.Host = host })
		r.positionOf(r.ctx, "repeat copy with new source passed", func(p native.NativePosition) bool {
			return p.MailboxSeq == secondSeq && p.Outcome == native.OutcomeRepeat && p.SourceSeq == 25
		})
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		checkWholeRestart(t, r, durable, host, &nativeclient.SourcePlace{StreamID: second.source, Seq: 25})
	})

	t.Run("after-role-message", func(t *testing.T) {
		t.Parallel()
		r := newLiveRig(t, true)
		r.registration = r.recordRegistration(r.ctx, liveToken)
		r.marker = storeRegistrationMarkerUnder(t, r, r.writer.NotificationsIdentity(), r.registration)
		rev := r.writer.Position(liveSession, r.ctx, native.NativePosition{
			MailboxSubject:     r.mailbox,
			MailboxStreamID:    r.writer.MailboxIdentity(),
			MailboxSeq:         r.marker,
			RegistrationSeq:    r.registration,
			RegistrationStream: r.writer.RegistrationStream(),
			ReadSeq:            r.marker,
			AccountedSeq:       r.marker,
			AccountedAt:        time.Now().UTC(),
			Outcome:            native.OutcomeAccounted,
			Activated:          true,
		})
		r.cluster.AwaitStreamStored(t, testnats.CatchupStoreAccount, positionsStream, 3, rev)
		r.host.begin(r.ctx)

		svc := newRoleService(r)
		svc.position = 10
		svc.items = []stored{roleCopy(11, 10)}
		durable := r.durableHost()
		host := newAmendedMarkerHost(durable.run(nil))
		s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
			cfg.Host = host
			cfg.Roles = []nativeclient.HeldRole{liveHeldRole(1, 7, 10)}
		})
		r.until("role copy 11 handled", func() bool {
			return slices.ContainsFunc(host.copies.all(), func(c nativeclient.Copy) bool {
				return c.MailboxSubject == svc.subject && c.MailboxSeq == 11
			})
		})
		for _, c := range host.copies.all() {
			if c.MailboxSubject == svc.subject && c.Source != nil {
				t.Fatalf("role copy carried source %+v, want nil", c.Source)
			}
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		checkWholeRestart(t, r, durable, host, nil)
	})
}

func TestGoVAmendedMarkersCase8EndedSessionMarkers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		withCopy  bool
		waitFirst bool
	}{
		{"copy-follows", true, false},
		{"no-copy-follows", false, false},
		{"host-waits-first", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newLiveRig(t, false)
			r.position()
			chains := catchuptest.NewChains()
			inheritedChain(chains, inheritedP)
			catchuptest.StartWith(t, r.cluster, func(cfg *catchup.Config) { cfg.Chain = chains })

			pctx := inheritedContext(t, inheritedP)
			pMailbox, err := native.SessionMailboxSubject(inheritedP, pctx)
			if err != nil {
				t.Fatal(err)
			}
			goneCtx := contextOf(t, "DOCS")
			lossHex := strings.Repeat("8e", 32)
			wantKey, err := native.GapLossRecordKey(lossHex)
			if err != nil {
				t.Fatal(err)
			}
			identity := r.writer.MailboxIdentity()
			kinds := []string{
				native.GapKindRetention,
				native.GapKindRepositoryWithheld,
				native.GapKindStreamReplaced,
				native.GapKindContextUnknown,
			}
			markerSeqs := make([]uint64, len(kinds))
			for i, kind := range kinds {
				m := native.FanoutMarker{
					Kind:            kind,
					MailboxSubject:  pMailbox,
					MailboxStreamID: identity,
					Nonce:           id.New(),
				}
				if kind == native.GapKindContextUnknown {
					m.GapContext = goneCtx
					m.GapLoss = lossHex
				} else {
					m.GapStreamID = identity
					m.GapFirstSeq = uint64(300 + i)
				}
				markerSeqs[i] = storeFanoutMarker(t, r, m, "")
			}
			lastPredSeq := markerSeqs[len(markerSeqs)-1]
			var copySeq uint64
			if tc.withCopy {
				copySeq = r.writer.SessionCopy(catchuptest.SessionCopy{
					SessionID: inheritedP,
					ContextID: pctx,
					SourceSeq: 41,
					Data:      r.envelope(41),
				})
				lastPredSeq = copySeq
			}

			durable := r.durableHost()
			host := newAmendedMarkerHost(durable.run(nil))
			if tc.waitFirst {
				for _, kind := range kinds {
					host.waitOnce[kind] = true
				}
			}
			tap := newWireTap()
			periods := sessionPeriods
			if tc.waitFirst {
				periods.Retry = periods.Heartbeat + 30*time.Minute
			}
			s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
				tap.on(cfg)
				cfg.Host = host
				cfg.Periods = periods
			})

			tails := serviceSubject(t, listenerwire.CatchupVerbTail, r.ctx)
			if tc.waitFirst {
				for i, kind := range kinds {
					r.until(fmt.Sprintf("predecessor marker %s waited", kind), func() bool {
						return slices.ContainsFunc(host.gaps.all(), func(g nativeclient.Gap) bool {
							if kind == native.GapKindContextUnknown {
								return g.Kind == nativeclient.GapContextUnknown && g.RecordKey == wantKey
							}
							return g.Kind == kind && g.MailboxSeq == markerSeqs[i]
						})
					})
					r.awaitView(s, "the host's wait for "+kind, func(v nativeclient.ContextView) bool { return v.HostWaiting })
					checked := len(sentOn(tap.carried.all(), tails))
					r.clock.Advance(periods.Heartbeat)
					r.until("a tail check while the host waits", func() bool { return len(sentOn(tap.carried.all(), tails)) > checked })
					inheritedReportedPast(t, tap, r.ctx, inheritedP, markerSeqs[i])
					if prog := inheritedProgress(t, r, inheritedP).Progress; prog >= markerSeqs[i] {
						t.Fatalf("predecessor progress %d passed waited marker %s at %d", prog, kind, markerSeqs[i])
					}
					r.settled()
					r.clock.Advance(periods.Retry - periods.Heartbeat)
				}
			}

			r.inheritedReadsEnded(s, "ended session markers read")
			inheritedTailReports(t, r, tap, inheritedP, lastPredSeq)

			gotGaps := host.gaps.all()
			for i, kind := range kinds {
				if kind == native.GapKindContextUnknown {
					if !slices.ContainsFunc(gotGaps, func(g nativeclient.Gap) bool {
						return g.Kind == nativeclient.GapContextUnknown && g.Context == goneCtx && g.RecordKey == wantKey && g.MailboxSubject == "" && g.MailboxSeq == 0
					}) {
						t.Fatalf("gaps %+v lack predecessor context_unknown %s/%s", gotGaps, goneCtx, wantKey)
					}
					continue
				}
				if !slices.ContainsFunc(gotGaps, func(g nativeclient.Gap) bool {
					return g.Kind == kind && g.MailboxSubject == pMailbox && g.MailboxStreamID == identity && g.MailboxSeq == markerSeqs[i]
				}) {
					t.Fatalf("gaps %+v lack predecessor %s marker at %s:%d", gotGaps, kind, pMailbox, markerSeqs[i])
				}
			}
			if tc.withCopy {
				var predCopy *nativeclient.Copy
				for _, c := range host.copies.all() {
					if c.MailboxSubject == pMailbox && c.MailboxSeq == copySeq {
						v := c
						predCopy = &v
					}
				}
				if predCopy == nil || predCopy.Source == nil || predCopy.Source.Seq != 41 {
					t.Fatalf("predecessor copy %+v, want source seq 41", predCopy)
				}
			}
			inheritedNoNativeReceipts(t, r, tap)

			ownSeq := r.copyIn(r.ctx, mailOf("INFRA", 99), "")
			r.until("successor own mail delivered without pause", func() bool {
				return slices.ContainsFunc(host.copies.all(), func(c nativeclient.Copy) bool {
					return c.MailboxSubject == r.mailbox && c.MailboxSeq == ownSeq
				})
			})
			if n := len(sentOn(tap.carried.all(), tails)); !tc.waitFirst && n > 2 {
				t.Fatalf("ended session context_unknown sent %d tail checks, want at most connect + heartbeat (2)", n)
			}
		})
	}
}
