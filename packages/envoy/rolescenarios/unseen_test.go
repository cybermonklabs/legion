package rolescenarios

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	liveWindow = 300 * time.Second
	soft, hard = native.RoleClaimModeSoft, native.RoleClaimModeHard
)

func (a *agent) nobodyKnows(when string, other *agent) {
	a.r.t.Helper()
	other.role = a.role
	if got := other.triesToClaim(soft); got.Result != native.RoleClaimResultUnavailable {
		a.r.t.Errorf("%s: a soft claim of %s hears %+v", when, a.role.Name, got)
	}
	if got := other.triesToAsk(); got.Result != native.LeaseResultUnavailable {
		a.r.t.Errorf("%s: the question who holds %s hears %+v", when, a.role.Name, got)
	}
	text := a.role.Name + ", " + when
	if got := a.r.triesToSend(a.r.daemon, a.r.request(a.r.daemon, a.role, text, text)); got.Outcome != rolelease.SendUnavailable {
		a.r.t.Errorf("%s: a daemon's send to %s hears %+v", when, a.role.Name, got)
	}
}

func (a *agent) losesTo(when string, other *agent, mode string) {
	a.r.t.Helper()
	other.role = a.role
	if got := other.claim(mode); got.Result != native.RoleClaimResultHeld || got.HolderEpoch <= a.epoch {
		a.r.t.Errorf("%s: a %s claim of %s hears %+v with %+v", when, mode, a.role.Name, got, got.Holder)
	}
}

func TestAHolderIsNotSilentBeforeItsFirstHeartbeat(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	unseen, again, other := r.agent("ses_unseen"), r.agent("ses_again"), r.agent("ses_other")
	again.role.Name = "planner"
	again.beat()
	r.clock.Pass(10 * time.Minute)
	for _, a := range []*agent{unseen, again} {
		if got := a.claim(soft); got.Result != native.RoleClaimResultHeld {
			t.Fatalf("the claim of %s hears %+v", a.by.identity, got)
		}
		a.nobodyKnows("just after the claim", other)
	}
	r.clock.Pass(100 * time.Second)
	unseen.nobodyKnows("100 s after the claim", other)
	again.nobodyKnows("100 s after the claim", other)
	r.clock.Pass(21 * time.Second)
	for a, state := range map[*agent]native.HolderState{unseen: native.HolderGone, again: native.HolderUnresponsive} {
		other.role = a.role
		if got := other.asks(); got.Holder == nil || got.Holder.HolderState != state {
			t.Errorf("121 s after its claim %s is named %+v, want %s", a.by.identity, got.Holder, state)
		}
		if got := r.send(r.daemon, a.role, "late", "late"); got.Reason != rolelease.SendHolderLapsed {
			t.Errorf("121 s after the claim of %s a daemon's send hears %+v", a.by.identity, got)
		}
		a.losesTo("121 s after the claim", other, soft)
	}
}

func TestNobodyIsGoneWhileTheReadServiceIsAway(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	old, planner := r.agent("ses_a").holds(), r.agent("ses_a")
	planner.role.Name = "planner"
	planner.holds()
	asleep := r.agent("ses_asleep")
	asleep.role.Name = "scribe"
	asleep.holds()
	unseen, other := r.agent("ses_unseen"), r.agent("ses_other")
	unseen.role.Name = "author"
	if got := unseen.claim(soft); got.Result != native.RoleClaimResultHeld {
		t.Fatalf("a claim before the first heartbeat hears %+v", got)
	}
	r.clock.Pass(301 * time.Second)
	rolestoretest.WriterBack(t, r.admin, 10*time.Second)
	old.nobodyKnows("the writer is back for 10 s", other)
	unseen.nobodyKnows("the writer is back for 10 s", other)
	planner.losesTo("the writer is back for 10 s", other, hard)
	restarted := r.agent(asleep.by.identity)
	restarted.role, restarted.process = asleep.role, "p2"
	seen := restarted.triesToAsk()
	if seen.Result != native.LeaseResultUnavailable || seen.HolderEpoch != asleep.epoch {
		t.Errorf("a new process of the holder, whose epoch is %d, asks who holds the role and hears %+v", asleep.epoch, seen)
	}
	atThatEpoch := func(ask *native.RoleClaimRequest) { ask.IfEpoch = &seen.HolderEpoch }
	if got := restarted.triesToClaim(hard, atThatEpoch); got.Result != native.RoleClaimResultHeld || got.HolderEpoch <= asleep.epoch {
		t.Errorf("a new process of the holder claims the role at that epoch and hears %+v", got)
	}
	other.role.Name = "free"
	if got := other.claim(soft); got.Result != native.RoleClaimResultHeld {
		t.Errorf("a claim of a role that nobody holds hears %+v", got)
	}
	rolestoretest.WriterBack(t, r.admin, liveWindow+time.Second)
	old.losesTo("the writer is back for 301 s", other, soft)
	unseen.losesTo("the writer is back for 301 s", other, soft)
}
