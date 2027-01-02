package rolescenarios

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

// A holder read a message, its mailbox was lost before the receipt, and the sender uses the id again. The receipt
// from before the loss comes last.
func TestZZALateReceiptAfterALostMailbox(t *testing.T) {
	for _, row := range []struct {
		what     string
		dispatch bool
		same     bool
	}{
		{"a session sends other words", false, false},
		{"Dispatch sends the same words", true, true},
		{"Dispatch sends other words", true, false},
	} {
		t.Run(row.what, func(t *testing.T) {
			r := newRig(t)
			by, a := r.agent("ses_sender").by, r.agent("ses_a").holds()
			first, next := "the first text", "another text"
			if row.dispatch {
				by, first, next = r.dispatch, issueEvent(t, "ACME", "the first text"), issueEvent(t, "ACME", "another text")
			}
			if row.same {
				next = first
			}
			if got := r.send(by, reviewer, "one-id", first); got.Outcome != rolelease.SendDelivered {
				t.Fatalf("the first send hears %+v", got)
			}
			read := a.reads()
			if len(read) != 1 {
				t.Fatalf("the holder reads %d copies, want 1", len(read))
			}
			for n := range topology.RoleMailStreams {
				r.lose(n.Name())
			}
			restored := roles.Group{Side: service, RestoredAt: r.clock.Now().UTC().Truncate(time.Millisecond)}
			r.serve(restored, restored)
			r.clock.Pass(11 * time.Second)
			a.beat()
			again := r.send(by, reviewer, "one-id", next)
			stored := r.inMailbox()
			late := a.receipt(read[0])
			left := r.inMailbox()
			unread := stored > left && !row.same
			t.Logf("FACT %s: the second send hears %s %s and %d copies wait; the receipt from before the loss hears %s and %d wait; a text that nobody read was confirmed: %t", row.what, again.Outcome, again.Reason, stored, late, left, unread)
			if unread && !row.dispatch {
				t.Errorf("%s: the receipt from before the loss ended a text that nobody read, and its sender heard %s", row.what, again.Outcome)
			}
			if !row.dispatch && (again.Reason != rolelease.SendKeyTaken || stored != 0) {
				t.Errorf("the session's other words hear %+v and %d copies wait", again, stored)
			}
		})
	}
}

// The role has a new holder since the copy of the leases, and the former one still runs.
func TestZZTheLeasesAreSetBackAndTheFormerHolderRuns(t *testing.T) {
	l := newRig(t).twoRoles()
	old := l.copyOf(zzLeases)
	l.clock.Pass(time.Hour)
	l.running.beat()
	next := l.agent("ses_next")
	next.role = l.running.role
	next.beat()
	if got := next.claim(native.RoleClaimModeHard); got.Result != native.RoleClaimResultHeld {
		t.Fatalf("the new holder hears %+v", got)
	}
	l.zzLeasesBack(func() { rolestoretest.SetBack(t, l.cluster, l.admin, zzLeases, old) })
	l.running.beat()
	next.beat()
	t.Logf("FACT at once: the new holder's read hears %s, the former holder's read hears %s", next.page(0).Result, l.running.page(0).Result)
	l.clock.Pass(lossWait)
	l.running.beat()
	next.beat()
	got := next.claim(native.RoleClaimModeSoft)
	t.Logf("FACT 41 s later: the new holder's ordinary claim hears %+v; who holds it: %+v", got, l.running.asks().Holder)
	if n := l.inMailbox(); n != 2 {
		t.Errorf("%d copies wait, want 2", n)
	}
}

// Within the hour that is lost, one message is sent and waits, and one is read and confirmed. The service is asked
// before the next heartbeat.
func TestZZAnHourOfOutcomesAndPresencesIsLost(t *testing.T) {
	for _, stream := range []string{"KV_" + bus.RoleOutcomesBucket, "KV_" + native.PresenceBucket} {
		t.Run(stream, func(t *testing.T) {
			l := newRig(t).twoRoles()
			role := l.running.role
			old := l.copyOf(stream)
			l.clock.Pass(time.Hour)
			l.running.beat()
			for _, id := range []string{"waits since", "read since"} {
				if got := l.send(l.sender, role, id, id); got.Outcome != rolelease.SendDelivered {
					t.Fatalf("%s hears %+v", id, got)
				}
			}
			for _, c := range l.running.reads() {
				if textOf(t, c.Body) == "read since" {
					if got := l.running.receipt(c); got != native.RoleEndResultDone {
						t.Fatalf("the receipt hears %s", got)
					}
				}
			}
			before, epoch := l.inMailbox(), l.running.epoch
			l.setBack(stream, old)
			at := l.clock.Now()
			if got := l.running.asks(); got.Result != native.LeaseResultLease || got.Holder == nil || got.Holder.Session != "ses_running" {
				t.Errorf("before its heartbeat the running agent asks who holds its role and hears %+v", got)
			}
			if got := l.running.page(0); got.Result != native.RoleCatchupResultPage {
				t.Errorf("before its heartbeat its read hears %+v", got)
			}
			again := l.send(l.sender, role, "waits since", "waits since")
			if again.Outcome != rolelease.SendDelivered && again.Outcome != rolelease.SendStored || l.inMailbox() != before {
				t.Errorf("the message that waits, sent again, hears %+v, and %d copies wait, want %d", again, l.inMailbox(), before)
			}
			if got := l.send(l.sender, role, "waits since", "other words"); got.Reason != rolelease.SendKeyTaken {
				t.Errorf("other words under the id of the message that waits hear %+v", got)
			}
			repeat := l.send(l.sender, role, "read since", "read since")
			t.Logf("FACT %s: the message that was confirmed, sent again, hears %s %s, and %d copies wait, %d before", stream, repeat.Outcome, repeat.Reason, l.inMailbox(), before)
			l.running.beat()
			if got := l.running.claim(native.RoleClaimModeSoft); got.Result != native.RoleClaimResultHeld || l.running.epoch != epoch || l.clock.Now().Sub(at) > 100*time.Second {
				t.Errorf("the running agent claims and hears %+v with epoch %d, and held %d", got, l.running.epoch, epoch)
			}
			if texts := l.running.handles(); !slices.Contains(texts, "waits since") || !slices.Contains(texts, "waits for running") {
				t.Errorf("the running agent handles %q", texts)
			}
		})
	}
}
