package rolescenarios

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

// The stopped agent had one wake for its mail before the loss. The mail still waits an hour after it.
func TestZZTheStoppedAgentIsWokenAfterEachLoss(t *testing.T) {
	for _, bucket := range []string{bus.RoleOutcomesBucket, bus.RoleSuccessionBucket, bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket, bus.PrivateProjectsBucket} {
		t.Run(bucket, func(t *testing.T) {
			l := newRig(t).twoRoles()
			woken, epoch := l.wakes(l.stopped.role), l.running.epoch
			if woken != 1 {
				t.Fatalf("before the loss there are %d wakes, want 1", woken)
			}
			l.lose("KV_" + bucket)
			at := l.clock.Now()
			l.running.beat()
			if got := l.running.claim(native.RoleClaimModeSoft); got.Result != native.RoleClaimResultHeld || l.running.epoch != epoch || l.clock.Now().Sub(at) > 100*time.Second {
				t.Errorf("the running agent hears %+v with epoch %d, and held %d", got, l.running.epoch, epoch)
			}
			l.clock.Pass(time.Hour)
			l.running.beat()
			l.awaitWholePass()
			n := l.wakes(l.stopped.role)
			t.Logf("FACT %s is lost: the stopped agent had %d wakes before it, and has %d an hour later", bucket, woken, n)
			if n <= woken {
				t.Error("the stopped agent is not woken for its mail after the loss")
			}
			if bucket == bus.PrivateProjectsBucket {
				l.privateProjects()
			}
			l.handlesAll(true)
		})
	}
	// The read service keeps its own record beside the presences. It is lost with them, and the service writes it
	// again every 15 seconds. Until that has gone on for a live window, a missing presence is unknown.
	t.Run("the presences, and the read service goes on", func(t *testing.T) {
		l := newRig(t).twoRoles()
		woken, epoch := l.wakes(l.stopped.role), l.running.epoch
		l.lose("KV_" + native.PresenceBucket)
		l.clock.Pass(time.Hour)
		wakesNow := func() int {
			l.running.beat()
			l.awaitWholePass()
			return l.wakes(l.stopped.role)
		}
		away := wakesNow()
		back := time.Now()
		writesFor := func(d time.Duration) {
			for {
				last, err := presence.LastServiceRecord(testwait.Context(t), l.admin, native.ReadServiceKey)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := presence.WriteServiceRecord(testwait.Context(t), l.admin, native.ReadServiceKey, last); err != nil {
					t.Fatal(err)
				}
				if time.Since(back) >= d {
					return
				}
				time.Sleep(15 * time.Second)
			}
		}
		writesFor(120 * time.Second)
		early := wakesNow()
		writesFor(310 * time.Second)
		late := wakesNow()
		t.Logf("FACT the presences are lost: the stopped agent had %d wakes before it, %d an hour later while the read service is away, %d two minutes after it is back, %d after %s", woken, away, early, late, time.Since(back).Round(time.Second))
		if woken != 1 || away != woken || early != woken {
			t.Error("the stopped agent is woken while nobody knows whether it runs")
		}
		if late <= early {
			t.Error("the stopped agent is not woken for its mail after the loss")
		}
		if got := l.running.claim(native.RoleClaimModeSoft); got.Result != native.RoleClaimResultHeld || l.running.epoch != epoch {
			t.Errorf("the running agent hears %+v with epoch %d, and held %d", got, l.running.epoch, epoch)
		}
		l.handlesAll(true)
	})
	t.Run("the mailboxes, and a new message", func(t *testing.T) {
		l := newRig(t).twoRoles()
		woken := l.wakes(l.stopped.role)
		for n := range topology.RoleMailStreams {
			l.lose(n.Name())
		}
		restored := roles.Group{Side: service, RestoredAt: l.clock.Now().UTC().Truncate(time.Millisecond)}
		l.serve(restored, restored)
		l.clock.Pass(time.Hour)
		l.running.beat()
		if got := l.send(l.sender, l.stopped.role, "since the loss", "since the loss"); got.Outcome != rolelease.SendStored {
			t.Errorf("a send to the stopped agent hears %+v", got)
		}
		l.awaitWholePass()
		n := l.wakes(l.stopped.role)
		t.Logf("FACT the mailboxes are lost: the stopped agent had %d wakes before it, and has %d after a new message", woken, n)
		if woken != 1 || n <= woken {
			t.Error("the stopped agent is not woken for its mail after the loss")
		}
	})
}
