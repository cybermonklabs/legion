//go:build natslive

package nativeclient_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/natsdial"
)

func TestGoVUnopenedCase7OtherHolderGetsCopyAsNewOnRealNATS(t *testing.T) {
	t.Parallel()
	r := startRoleLiveWith(t, liveHeldRole(1, 7, 10), func(cfg *nativeclient.SessionConfig) {
		cfg.Host = &unopenedHost{
			standIn: cfg.Host.(*standIn),
			answer:  unopenedWaitThenEnd(func(c nativeclient.Copy) bool { return strings.HasPrefix(c.MailboxSubject, native.RoleMailboxPrefix) }),
		}
	})
	copy30 := roleCopy(30, 10)
	r.svc.set(func(svc *roleService) { svc.items = []stored{copy30} })
	r.svc.push(copy30)
	r.until("old holder unopened receipt", func() bool { return r.svc.receiptsOf(30) > 0 })
	first := r.svc.receipt(30, 1)
	unopenedReceipt(t, first.req, 30, 1, 7)

	r.svc.set(func(svc *roleService) { svc.epoch = 8 })
	r.svc.answer(first, refused(30, native.ReceiptRefusalOtherHolder))
	unopenedRoleEnds(t, r)
	if v := r.roleView(); !v.Ended || v.Pending != 0 || len(v.Queued) != 0 || v.Committed != 10 {
		t.Fatalf("old holder role view %+v, want ended hold with no pending receipt at 10", v)
	}
	r.svc.wantWrites()

	own := r.store(1)
	r.until("old holder own mail goes on after role moved", func() bool {
		return slices.ContainsFunc(r.host.calls.all(), func(c hostCall) bool {
			return c.copy != nil && c.copy.MailboxSubject == r.mailbox && c.copy.MailboxSeq == own
		})
	})
	r.positionOf(r.ctx, "old holder own mail position", func(p native.NativePosition) bool { return p.MailboxSeq == own })

	peerCtx, err := liveToken.ContextID(peerSession)
	if err != nil {
		t.Fatal(err)
	}
	peerKey, err := native.NativePositionKeySubject(peerSession, peerCtx)
	if err != nil {
		t.Fatal(err)
	}
	r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, "$JS.API.DIRECT.GET.KV_"+native.PositionsBucket+"."+peerKey)
	peerSvc := unopenedRoleServiceFor(r.liveRig, peerSession, peerCtx, 1, 8, 10, []stored{copy30})
	peerHost := newFakeHost()
	peerClock := clocktest.Held()
	peerHeld := nativeclient.HeldRole{Role: roleName, Claim: listenerwire.RoleClaimAnswer{
		Protocol:         1,
		Holder:           listenerwire.RoleClaimHolder{Session: peerSession},
		HolderGeneration: 1,
		HolderEpoch:      8,
		Projects:         map[string]listenerwire.RoleClaimProject{roleProject: {HandledPosition: 10, ExpiryFloor: 10}},
	}}
	peerSessionHandle, err := nativeclient.Start(testwait.Context(t), nativeclient.SessionConfig{
		Session:         peerSession,
		Token:           liveToken,
		Topics:          []string{contracts.AgentSubject("INFRA", peerSession)},
		Servers:         r.cluster.URLs(),
		Plan:            natsdial.Plan{DialBound: 10 * time.Second, PassBudget: 30 * time.Second, RedialWait: time.Second},
		NATS:            append(r.cluster.Session(t, peerSession, peerCtx).Options(t), nats.Name(t.Name()+"-peer")),
		Clock:           nativeclient.AdaptClock(peerClock),
		Host:            peerHost,
		Presence:        native.Presence{Plugin: "nativeclient-live", PluginVersion: "1"},
		Periods:         sessionPeriods,
		PresencePeriod:  time.Hour,
		ReconnectPeriod: liveReconnect,
		Roles:           []nativeclient.HeldRole{peerHeld},
	})
	if err != nil {
		t.Fatalf("start next holder session: %v", err)
	}
	t.Cleanup(func() { _ = peerSessionHandle.Close() })
	testwait.Until(t, "next holder receives copy 30 as new", func() (int, bool) {
		peerClock.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			if len(armed) == 0 || armed[0].After(now.Add(time.Second)) {
				return time.Time{}, false
			}
			if armed[0].Before(now) {
				return now, true
			}
			return armed[0], true
		})
		return len(unopenedCopies(peerHost.calls.all(), peerSvc.subject)), len(unopenedCopies(peerHost.calls.all(), peerSvc.subject)) >= 1
	})
	gotPeer := unopenedCopies(peerHost.calls.all(), peerSvc.subject)
	if len(gotPeer) != 1 || gotPeer[0].MailboxSeq != 30 || !gotPeer[0].StoredAt.Equal(storedAt(30)) {
		t.Fatalf("next holder got %+v, want copy 30 once as new with stored time %s", gotPeer, storedAt(30))
	}
	peerReceipt := peerSvc.receipt(30, 1)
	if want := request(30, 1, 8); !peerReceipt.req.Equal(want) {
		t.Fatalf("next holder receipt %+v refusal %+v, want handled receipt %+v", peerReceipt.req, peerReceipt.req.Refusal, want)
	}
	peerSvc.commit(peerReceipt)
	peerSvc.wantWrites(30)
	r.flushed(r.s)
	if n := r.svc.receiptsOf(30); n != 1 {
		t.Fatalf("old holder sent %d receipts after moving away, want 1", n)
	}
}

func TestGoVUnopenedCase7NewerPairRefusalRetriesUnderNewPairOnRealNATS(t *testing.T) {
	t.Parallel()
	enteredNewPair, releaseNewPair := make(chan struct{}), make(chan struct{})
	var enteredOnce sync.Once
	var roleAttempts atomic.Uint32
	tap := newWireTap()
	r := startRoleLiveWith(t, liveHeldRole(1, 7, 10), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Host = &unopenedHost{
			standIn: cfg.Host.(*standIn),
			answer: func(ctx context.Context, c nativeclient.Copy) (nativeclient.HostOutcome, bool) {
				if !strings.HasPrefix(c.MailboxSubject, native.RoleMailboxPrefix) {
					return "", false
				}
				switch roleAttempts.Add(1) {
				case 1:
					return nativeclient.HostWait, true
				case 2:
					return nativeclient.HostUnopened, true
				default:
					enteredOnce.Do(func() { close(enteredNewPair) })
					select {
					case <-releaseNewPair:
					case <-ctx.Done():
						return nativeclient.HostWait, true
					}
					return nativeclient.HostUnopened, true
				}
			},
		}
	})
	r.svc.set(func(svc *roleService) { svc.items = []stored{roleCopy(30, 10)} })
	r.svc.push(roleCopy(30, 10))
	r.until("old pair unopened receipt", func() bool { return r.svc.receiptsOf(30) > 0 })
	first := r.svc.receipt(30, 1)
	unopenedReceipt(t, first.req, 30, 1, 7)

	r.svc.set(func(svc *roleService) { svc.epoch = 9 })
	r.svc.commit(first)
	unopenedRoleEnds(t, r)
	if v := r.roleView(); !v.Ended || v.Pending != 0 || len(v.Queued) != 0 || v.Committed != 10 {
		t.Fatalf("role view %+v after other_pair, want ended hold with no pending receipt at 10", v)
	}
	r.svc.wantWrites()

	own := r.store(1)
	r.until("own mail proceeds while role is ended", func() bool {
		return slices.ContainsFunc(r.host.calls.all(), func(c hostCall) bool {
			return c.copy != nil && c.copy.MailboxSubject == r.mailbox && c.copy.MailboxSeq == own
		})
	})
	r.positionOf(r.ctx, "own mail position", func(p native.NativePosition) bool { return p.MailboxSeq == own })

	unopenedHoldRoleClaim(t, r, 1, 9, 10)
	testwait.Receive(t, "copy 30 delivered again under new pair", enteredNewPair)
	r.flushed(r.s)
	receiptSubj, err := native.RoleSessionSubject(native.RoleSessionVerbReceipt, liveSession, r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(sentOn(tap.carried.all(), receiptSubj)); n != 1 {
		t.Fatalf("session sent %d receipts on the wire before the host answered under the new pair, want 1", n)
	}
	if n := r.svc.receiptsOf(30); n != 1 {
		t.Fatalf("role service received %d receipts before the host answered under the new pair, want 1", n)
	}
	close(releaseNewPair)
	second := r.svc.receipt(30, 2)
	unopenedReceipt(t, second.req, 30, 1, 9)
	r.svc.commit(second)
	r.awaitRole("new pair refusal committed", func(v nativeclient.RoleView) bool { return v.HolderEpoch == 9 && v.Committed == 30 && v.Pending == 0 })
	r.svc.wantWrites(30)
	unopenedTimes(t, r.host.calls.all(), r.svc.subject, map[uint64]time.Time{30: storedAt(30)})
}

func TestGoVUnopenedCase9PendingReceiptAcrossPairChangeOnRealNATS(t *testing.T) {
	t.Parallel()
	oldMsg := stored{seq: 30, pred: 10, publication: "role-old-30"}
	otherEntered, otherGate := make(chan struct{}), make(chan struct{})
	var otherOnce sync.Once
	oldAnswer := unopenedWaitThenEnd(func(c nativeclient.Copy) bool {
		return strings.HasPrefix(c.MailboxSubject, native.RoleMailboxPrefix) && c.Envelope.EventID == "event-30"
	})
	tap := newWireTap()
	r := startRoleLiveWith(t, liveHeldRole(1, 7, 10), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Host = &unopenedHost{
			standIn: cfg.Host.(*standIn),
			answer: func(ctx context.Context, c nativeclient.Copy) (nativeclient.HostOutcome, bool) {
				if strings.HasPrefix(c.MailboxSubject, native.RoleMailboxPrefix) && c.Envelope.EventID == "live-event-99" {
					otherOnce.Do(func() { close(otherEntered) })
					select {
					case <-otherGate:
					case <-ctx.Done():
						return nativeclient.HostWait, true
					}
					return "", false
				}
				return oldAnswer(ctx, c)
			},
		}
	})
	snap := r.snapshot(native.MailboxStream)
	otherMsg := stored{seq: 30, pred: 10, publication: "role-other-30", body: r.envelope(99)}
	receiptSubj, err := native.RoleSessionSubject(native.RoleSessionVerbReceipt, liveSession, r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	inFlight := r.proxy.Withhold(receiptSubj, "")
	r.svc.set(func(svc *roleService) { svc.items = []stored{oldMsg} })
	r.svc.push(oldMsg)
	r.until("old pair unopened receipt in flight", func() bool {
		select {
		case <-inFlight.Held():
			return true
		default:
			return false
		}
	})
	if v := r.roleView(); v.Pending != 30 || v.HolderGeneration != 1 || v.HolderEpoch != 7 {
		t.Fatalf("role view %+v, want pending receipt 30 at (1, 7)", v)
	}

	r.restore(native.MailboxStream, snap)
	newStream := id.New()
	r.writer.SetMailboxIdentity(newStream)
	r.svc.set(func(svc *roleService) {
		svc.stream = newStream
		svc.generation, svc.epoch = 2, 1
		svc.items = []stored{otherMsg}
	})
	unopenedHoldRoleClaim(t, r, 2, 1, 10)
	inFlight.Release()
	late := r.svc.receipt(30, 1)
	unopenedReceipt(t, late.req, 30, 1, 7)
	decided := r.svc.decide(late)
	if decided.Outcome != native.ReceiptOutcomeRefused || decided.Reason != native.ReceiptRefusalOtherPair {
		t.Fatalf("late old-pair receipt answered %+v, want refused %s", decided, native.ReceiptRefusalOtherPair)
	}
	encoded, err := native.EncodeRoleReceiptAnswer(decided)
	if err != nil {
		t.Fatal(err)
	}
	r.svc.answer(late, string(encoded))
	r.svc.wantWrites()

	r.until("replacement message at seq 30 reached host", func() bool {
		select {
		case <-otherEntered:
			return true
		default:
			return false
		}
	})
	r.clock.Advance(sessionPeriods.RoleAnswer)
	r.flushed(r.s)
	if n := len(sentOn(tap.carried.all(), receiptSubj)); n != 1 {
		t.Fatalf("sent %d receipts on the wire before replacement was handled, want only the late old-pair request", n)
	}
	if n := r.svc.receiptsOf(30); n != 1 {
		t.Fatalf("role service received %d receipts for seq 30 before replacement was handled, want 1", n)
	}
	r.svc.wantWrites()

	close(otherGate)
	newReceipt := r.wantReceipt(30, 2, 2, 1)
	r.svc.commit(newReceipt)
	r.awaitRole("replacement message committed under new pair", func(v nativeclient.RoleView) bool {
		return v.HolderGeneration == 2 && v.HolderEpoch == 1 && v.Committed == 30 && v.Pending == 0
	})
	r.svc.wantWrites(30)
	if !slices.ContainsFunc(r.host.answers.all(), func(a hostAnswer) bool {
		return a.call.copy != nil && a.call.copy.MailboxSubject == r.svc.subject && a.call.copy.MailboxSeq == 30 && a.call.copy.Envelope.EventID == "live-event-99" && a.outcome == nativeclient.HostApplied
	}) {
		t.Fatalf("replacement message at seq 30 was not handled as new: %+v", r.host.answers.all())
	}
	unopenedTimes(t, r.host.calls.all(), r.svc.subject, map[uint64]time.Time{30: storedAt(30)})
}

func TestGoVUnopenedCase9HostAppliedAcrossPairChangeOnRealNATS(t *testing.T) {
	t.Parallel()
	unopenedCase9OpenHostAcrossPairChange(t, false)
}

func TestGoVUnopenedCase9HostUnopenedAcrossPairChangeOnRealNATS(t *testing.T) {
	t.Parallel()
	unopenedCase9OpenHostAcrossPairChange(t, true)
}
