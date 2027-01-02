package rolescenarios

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func (l loss) zzGoesOn(epoch uint64, at time.Time) {
	l.t.Helper()
	l.running.beat()
	got := l.running.claim(native.RoleClaimModeSoft)
	if took := l.clock.Now().Sub(at); got.Result != native.RoleClaimResultHeld || l.running.epoch != epoch || took > 100*time.Second {
		l.t.Errorf("%s after the loss the running agent hears %+v with epoch %d, and held %d", took, got, l.running.epoch, epoch)
	}
}

// The log holds the notices and the wakes.
func TestZZTheLogIsLost(t *testing.T) {
	l := newRig(t).twoRoles()
	epoch, woken := l.running.epoch, l.wakes(l.stopped.role)
	l.lose(bus.Stream)
	at := l.clock.Now()
	if n := l.wakes(l.stopped.role); woken == 0 || n != 0 {
		t.Fatalf("the log held %d wakes, and holds %d after the loss", woken, n)
	}
	l.zzGoesOn(epoch, at)
	if got := l.send(l.sender, l.running.role, "since the loss", "since the loss"); got.Outcome != rolelease.SendDelivered {
		t.Errorf("a send after the loss hears %+v", got)
	}
	l.clock.Pass(time.Hour)
	l.running.beat()
	l.awaitWholePass()
	n := l.wakes(l.stopped.role)
	t.Logf("FACT the log is lost: the stopped agent had %d wakes before it, and has %d in the new log", woken, n)
	if n == 0 {
		t.Error("the stopped agent is not woken for its mail again")
	}
	if got := texts(t, l.running.reads()); !slices.Equal(got, []string{"waits for running", "since the loss"}) {
		t.Errorf("the running agent reads %q", got)
	}
	l.handlesAll(true)
}

// The list says which projects are private. An event of PRIV waits for a holder that may not see it.
func TestZZTheListOfPrivateProjectsIsLost(t *testing.T) {
	l := newRig(t).twoRoles()
	l.privateProjects("PRIV")
	dispatched := func(id, project, title string) {
		if got := l.send(l.dispatch, l.running.role, id, issueEvent(t, project, title)); got.Outcome != rolelease.SendDelivered && got.Outcome != rolelease.SendStored {
			t.Fatalf("Dispatch sends %s and hears %+v", id, got)
		}
	}
	dispatched("hidden", "PRIV", "a hidden word")
	epoch := l.running.epoch
	l.lose("KV_" + bus.PrivateProjectsBucket)
	at := l.clock.Now()
	l.forgetProjects()
	l.zzGoesOn(epoch, at)
	during := l.running.triesToRead(0)
	t.Logf("FACT without the list: a read hears %s with %d copies", during.Result, len(during.Copies))
	if slices.Contains(holdsWord(during.Copies, "a hidden word"), true) {
		t.Error("without the list the holder reads the event of PRIV")
	}
	l.privateProjects("PRIV")
	if got := l.running.reads(); slices.Contains(holdsWord(got, "a hidden word"), true) || len(got) != 1 {
		t.Errorf("once Dispatch wrote the list again the holder reads %d copies, want its own message alone", len(got))
	}
	l.zzGoesOn(epoch, at)
	l.handlesAll(true)
}
