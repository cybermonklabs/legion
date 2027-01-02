package rolescenarios

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const zzLeases = "KV_" + bus.RoleLeasesBucket

func (l loss) zzLeasesBack(back func()) time.Time {
	l.t.Helper()
	back()
	at := l.clock.Now()
	noted := at.UTC().Truncate(time.Millisecond)
	note := roles.Group{Side: service, LeasesLostAt: noted, RestoredAt: noted}
	l.serve(note, note)
	l.clock.Pass(11 * time.Second)
	return at
}

func TestZZTheLeasesAreSetBackToAnHourAgo(t *testing.T) {
	t.Run("the same agents hold the roles", func(t *testing.T) {
		l := newRig(t).twoRoles()
		old, epoch, woken := l.copyOf(zzLeases), l.running.epoch, l.wakes(l.stopped.role)
		l.clock.Pass(time.Hour)
		l.running.beat()
		at := l.zzLeasesBack(func() { rolestoretest.SetBack(t, l.cluster, l.admin, zzLeases, old) })
		l.running.beat()
		got := l.running.claim(native.RoleClaimModeSoft)
		t.Logf("the running agent claims %s after the restore and hears %+v, with epoch %d before it", l.clock.Now().Sub(at), got, epoch)
		if got.Result != native.RoleClaimResultHeld || l.running.epoch != epoch || l.clock.Now().Sub(at) > 100*time.Second {
			t.Error("the running agent does not hold its role as before")
		}
		l.awaitWholePass()
		if n := l.wakes(l.stopped.role); n <= woken {
			t.Errorf("the stopped agent has %d wakes, and had %d before", n, woken)
		}
		l.handlesAll(true)
	})
	for what, back := range map[string]func(l loss) func() func(){
		"the role has a new holder since the copy": func(l loss) func() func() {
			old := l.copyOf(zzLeases)
			return func() func() { return func() { rolestoretest.SetBack(l.t, l.cluster, l.admin, zzLeases, old) } }
		},
		"control: a new holder, and the leases are made new and empty": func(l loss) func() func() {
			return func() func() { return func() { l.lose(zzLeases) } }
		},
	} {
		t.Run(what, func(t *testing.T) {
			l := newRig(t).twoRoles()
			l.t = t
			restore := back(l)
			l.clock.Pass(time.Hour)
			next := l.agent("ses_next")
			next.role = l.running.role
			next.holds()
			epoch, copies := next.epoch, next.reads()
			at := l.zzLeasesBack(restore())
			next.beat()
			t.Logf("the new holder reads and hears %s, confirms and hears %s", next.page(0).Result, next.receipt(copies[0]))
			if n := l.inMailbox(); n != 2 {
				t.Errorf("%d copies wait, want 2", n)
			}
			l.clock.Pass(lossWait)
			next.beat()
			got := next.claim(native.RoleClaimModeSoft)
			t.Logf("it claims %s after the restore and hears %+v, with epoch %d before it", l.clock.Now().Sub(at), got, epoch)
			if got.Result != native.RoleClaimResultHeld || next.epoch <= epoch || l.clock.Now().Sub(at) > 100*time.Second {
				t.Error("the running agent does not hold its role again under a higher epoch within 100 seconds")
			}
			if texts := next.handles(); len(texts) != 1 || texts[0] != "waits for running" {
				t.Errorf("it handles %q", texts)
			}
		})
	}
}
