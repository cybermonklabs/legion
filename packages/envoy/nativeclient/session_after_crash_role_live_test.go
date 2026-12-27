//go:build natslive

package nativeclient_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func TestGoVAfterCrashCase2APendingReceiptAcrossAPairChangeOnRealNATS(t *testing.T) {
	t.Parallel()
	oldMsg := stored{seq: 30, pred: 10, publication: "role-old-30"}
	otherEntered, otherGate := make(chan struct{}), make(chan struct{})
	var otherOnce sync.Once
	tap := newWireTap()
	r := startRoleLiveWith(t, liveHeldRole(1, 7, 10), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Host = &answeringHost{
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
				return "", false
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
	r.until("old pair receipt in flight", func() bool {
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
	holdRoleClaim(t, r, 2, 1, 10)
	inFlight.Release()
	late := r.svc.receipt(30, 1)
	if want := request(30, 1, 7); !late.req.Equal(want) {
		t.Fatalf("late receipt %+v, want %+v", late.req, want)
	}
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
	wantStoredTimes(t, r.host.calls.all(), r.svc.subject, map[uint64]time.Time{30: storedAt(30)})
}
