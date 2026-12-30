package rolescenarios

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// loss is what stands before a store is lost: a role whose agent runs, one whose agent is suspended, and
// one whose agent is stopped with mail. Each has a message waiting.
type loss struct {
	*rig
	running, suspended, stopped, other *agent
	sender                             rolelease.Caller
}

func (r *rig) threeRoles() loss {
	r.t.Helper()
	l := loss{rig: r, sender: r.agent("ses_sender").by, other: r.agent("ses_other")}
	hold := func(session, name string) *agent {
		a := r.agent(session)
		a.role = rolelease.Role{Project: "ACME", Name: name}
		if got := r.send(l.sender, a.holds().role, "waits for "+name, "waits for "+name); got.Result != rolelease.SendDelivered {
			r.t.Fatalf("the send to %s hears %+v", name, got)
		}
		return a
	}
	l.stopped = hold("ses_stopped", "stopped")
	r.clock.Pass(301 * time.Second)
	l.suspended, l.running = hold("ses_suspended", "suspended"), hold("ses_running", "running")
	rolestoretest.Mark(r.t, r.admin, "ses_suspended", "actor-1", 1, 1, []string{"ACME"})
	r.pass()
	r.clock.Pass(301 * time.Second)
	l.running.beat()
	l.other.beat()
	r.pass()
	return l
}

func (l loss) takes(a *agent, mode string) native.RoleClaimAnswer {
	l.t.Helper()
	l.other.role = a.role
	return l.other.claim(mode)
}

// holdsAgain is the running agent's heartbeat after a loss: it learns that its lease is gone, claims, and
// handles its message.
func (l loss) holdsAgain(before uint64) {
	l.t.Helper()
	if got := l.running.asks(); got.Result != native.LeaseResultNoLease {
		l.t.Errorf("the running agent asks who holds its role and hears %+v, want no lease", got)
	}
	if l.running.holds(); l.running.epoch <= before {
		l.t.Errorf("the running agent's epoch is %d, want one above %d", l.running.epoch, before)
	}
}

func (l loss) handlesAll(want bool) {
	l.t.Helper()
	for _, a := range []*agent{l.running, l.suspended, l.stopped} {
		a.beat()
		if a.claim(native.RoleClaimModeSoft); a.epoch == 0 {
			l.t.Errorf("%s does not hold its role", a.by.Session)
			continue
		}
		texts := a.handles()
		if waits := slices.Contains(texts, "waits for "+a.role.Name); waits != want {
			l.t.Errorf("%s handles %q", a.by.Session, texts)
		}
	}
}

// Both replicas ran before the store was lost, and go on with what they have in memory.
func TestEachRoleStoreIsLostAlone(t *testing.T) {
	t.Run("the leases", func(t *testing.T) {
		l := newRig(t).threeRoles()
		epoch := l.running.epoch
		l.lose("KV_" + bus.RoleLeasesBucket)
		lost := roles.Group{Side: service, LeasesLostAt: l.clock.Now().UTC().Truncate(time.Millisecond)}
		l.serve(lost, lost)
		if got := l.takes(l.suspended, native.RoleClaimModeSoft); got.Result != native.RoleClaimResultRefused {
			t.Errorf("a soft claim of the suspended agent's role hears %+v", got)
		}
		l.holdsAgain(epoch)
		l.awaitWholePass()
		if got := len(l.stored(bus.LegionWakeTopic)); got == 0 {
			t.Error("nobody wakes the stopped agent")
		}
		rolestoretest.Resume(t, l.admin, "ses_suspended", l.clock.Now())
		if got := l.suspended.asks(); got.Result != native.LeaseResultNoLease {
			t.Errorf("the resumed agent asks who holds its role and hears %+v", got)
		}
		l.handlesAll(true)
	})
	t.Run("the leases, and a message ends before anybody claims", func(t *testing.T) {
		l := newRig(t).threeRoles()
		epoch := l.running.epoch
		l.lose("KV_" + bus.RoleLeasesBucket)
		l.clock.Pass(73 * time.Hour)
		l.running.beat()
		l.other.beat()
		l.awaitWholePass()
		if n := l.inMailbox(); n != 0 {
			t.Fatalf("%d copies are left after 73 hours", n)
		}
		if got := l.takes(l.suspended, native.RoleClaimModeSoft); got.Result != native.RoleClaimResultRefused {
			t.Errorf("a soft claim of the suspended agent's role hears %+v", got)
		}
		l.holdsAgain(epoch)
		if l.running.reads(); l.running.gapAt == 0 {
			t.Error("the running agent does not hear of the gap")
		}
	})
	t.Run("the leases, and the suspended agent never claims", func(t *testing.T) {
		l := newRig(t).threeRoles()
		l.lose("KV_" + bus.RoleLeasesBucket)
		l.awaitWholePass()
		rolestoretest.Resume(t, l.admin, "ses_suspended", l.clock.Now())
		l.clock.Pass(299 * time.Second)
		l.other.beat()
		if got := l.takes(l.suspended, native.RoleClaimModeSoft); got.Result != native.RoleClaimResultRefused {
			t.Errorf("299 seconds after the mark ended a soft claim hears %+v", got)
		}
		l.clock.Pass(2 * time.Second)
		l.other.beat()
		if got := l.takes(l.suspended, native.RoleClaimModeSoft); got.Result != native.RoleClaimResultHeld {
			t.Errorf("301 seconds after it a soft claim hears %+v", got)
		}
	})
	t.Run("the outcomes", func(t *testing.T) {
		l := newRig(t).threeRoles()
		l.lose("KV_" + rolestore.OutcomesBucket)
		if got := l.send(l.sender, l.running.role, "waits for running", "waits for running"); got.Result != rolelease.SendDelivered {
			t.Errorf("the same send again hears %+v", got)
		}
		if n := l.inMailbox(); n != 3 {
			t.Errorf("%d copies wait, want 3", n)
		}
		l.handlesAll(true)
	})
	t.Run("the mailboxes", func(t *testing.T) {
		l := newRig(t).threeRoles()
		l.lose(rolestore.MailStream)
		restored := roles.Group{Side: service, RestoredAt: l.clock.Now().UTC().Truncate(time.Millisecond)}
		l.serve(restored, restored)
		l.clock.Pass(11 * time.Second)
		l.running.beat()
		if got := l.send(l.sender, l.running.role, "waits for running", "waits for running"); got.Result != rolelease.SendDelivered {
			t.Errorf("the same send again hears %+v", got)
		}
		if got := l.running.reads(); len(got) != 1 || l.running.gapAt == 0 {
			t.Errorf("the running agent reads %d copies with a gap at %d", len(got), l.running.gapAt)
		}
		l.running.handles()
		l.handlesAll(false)
	})
	t.Run("the mailboxes, set back to an hour ago", func(t *testing.T) {
		l := newRig(t).threeRoles()
		old := l.copyOf(rolestore.MailStream)
		l.clock.Pass(time.Hour)
		l.running.beat()
		l.running.handles()
		l.send(l.sender, l.running.role, "stored since", "stored since")
		l.setBack(rolestore.MailStream, old)
		if got := l.send(l.sender, l.running.role, "stored since", "stored since"); got.Result != rolelease.SendDelivered {
			t.Errorf("the send whose copy went with the store hears %+v on its next try", got)
		}
		l.running.beat()
		if got := texts(t, l.running.reads()); !slices.Equal(got, []string{"waits for running", "stored since"}) || l.running.gapAt == 0 {
			t.Errorf("the running agent reads %q with a gap at %d", got, l.running.gapAt)
		}
		l.handlesAll(true)
		if l.suspended.gapAt == 0 || l.stopped.gapAt == 0 {
			t.Errorf("the others hear of a gap at %d and at %d", l.suspended.gapAt, l.stopped.gapAt)
		}
	})
	t.Run("the links with the suspended roles, set back to before another session took one", func(t *testing.T) {
		l := newRig(t).threeRoles()
		old := l.copyOf("KV_" + bus.RoleSuccessionBucket)
		if got := l.takes(l.suspended, native.RoleClaimModeHard); got.Result != native.RoleClaimResultHeld {
			t.Fatalf("a hard claim of the suspended agent's role hears %+v", got)
		}
		l.setBack("KV_"+bus.RoleSuccessionBucket, old)
		l.pass()
		l.lose("KV_" + bus.RoleLeasesBucket)
		if got := l.takes(l.suspended, native.RoleClaimModeSoft); got.Result != native.RoleClaimResultHeld {
			t.Errorf("a pass later a loss of the leases gives the role back to its former holder: %+v", got)
		}
	})
	t.Run("the links with the suspended roles", func(t *testing.T) {
		l := newRig(t).threeRoles()
		l.lose("KV_" + bus.RoleSuccessionBucket)
		l.pass()
		l.lose("KV_" + bus.RoleLeasesBucket)
		if got := l.takes(l.suspended, native.RoleClaimModeSoft); got.Result != native.RoleClaimResultRefused {
			t.Errorf("a pass later a loss of the leases gives the suspended agent's role away: %+v", got)
		}
		l.handlesAll(true)
	})
	t.Run("the presences", func(t *testing.T) {
		l := newRig(t).threeRoles()
		l.lose("KV_" + native.PresenceBucket)
		claim := native.RoleClaimRequest{Role: "running", Project: "ACME", ClientInstanceID: "p1", Mode: native.RoleClaimModeSoft}
		if got := l.engine().Claim(testwait.Context(t), l.other.by, claim); got.Result != native.RoleClaimResultUnavailable {
			t.Errorf("a soft claim of a running agent's role hears %+v", got)
		}
		l.running.beat()
		if got := l.takes(l.running, native.RoleClaimModeSoft); got.Result != native.RoleClaimResultRefused {
			t.Errorf("after the agent's heartbeat it hears %+v", got)
		}
		l.handlesAll(true)
	})
	t.Run("the marks", func(t *testing.T) {
		l := newRig(t).threeRoles()
		l.lose("KV_" + native.MarksBucket)
		claim := native.RoleClaimRequest{Role: "suspended", Project: "ACME", ClientInstanceID: "p1", Mode: native.RoleClaimModeSoft}
		if got := l.engine().Claim(testwait.Context(t), l.other.by, claim); got.Result != native.RoleClaimResultUnavailable {
			t.Errorf("a soft claim of the suspended agent's role hears %+v", got)
		}
		rolestoretest.Mark(t, l.admin, "ses_suspended", "actor-1", 1, 1, []string{"ACME"})
		rolestoretest.Reconcile(t, l.admin, rolestoretest.MarksID(t, l.admin), 0)
		if got := l.takes(l.suspended, native.RoleClaimModeSoft); got.Result != native.RoleClaimResultRefused {
			t.Errorf("once the marks are whole again it hears %+v", got)
		}
	})
}

func (r *rig) copyOf(stream string) testnats.StreamSnapshot {
	r.t.Helper()
	old, err := testnats.SnapshotStream(testwait.Context(r.t), r.admin, stream)
	if err != nil {
		r.t.Fatal(err)
	}
	return old
}

// setBack puts an old copy in the place of a stream, as a restore does: the stream gets a new identity, and
// the groups' records say when it was.
func (r *rig) setBack(stream string, old testnats.StreamSnapshot) {
	r.t.Helper()
	rolestoretest.SetBack(r.t, r.cluster, r.admin, stream, old)
	restored := roles.Group{Side: service, RestoredAt: r.clock.Now().UTC().Truncate(time.Millisecond)}
	r.serve(restored, restored)
	r.clock.Pass(11 * time.Second)
}

func texts(t *testing.T, copies []native.RoleMailCopy) []string {
	t.Helper()
	var all []string
	for _, c := range copies {
		all = append(all, textOf(t, c.Body))
	}
	return all
}

func (r *rig) chainOf(session string) []string {
	r.t.Helper()
	got := answered(r.t, func() native.RoleChainAnswer {
		return r.engine().Chain(testwait.Context(r.t), native.RoleChainRequest{Kind: native.RoleChainKindChain, Session: session})
	}, func(got native.RoleChainAnswer) bool { return got.Outcome == native.RoleChainOutcomeUnavailable })
	if got.Continuation != "" {
		r.t.Fatalf("a chain of %d rows goes on", len(got.Rows))
	}
	var named []string
	for _, row := range got.Rows {
		named = append(named, row.Predecessor)
	}
	return named
}

func replaces(session string) func(*native.RoleClaimRequest) {
	return func(ask *native.RoleClaimRequest) { ask.PreviousSessionID = session }
}

func TestASuccessorKnowsTheWholeChain(t *testing.T) {
	r := newRig(t)
	a, b, c, stranger := r.agent("ses_a"), r.agent("ses_b"), r.agent("ses_c"), r.agent("ses_stranger")
	stranger.by.Principal = "person-2"
	a.holds()
	for _, next := range []struct {
		by      *agent
		instead string
	}{{b, "ses_a"}, {c, "ses_b"}} {
		next.by.beat()
		if got := next.by.claim(native.RoleClaimModeSoft, replaces(next.instead)); got.Result != native.RoleClaimResultHeld {
			t.Fatalf("%s takes the place of %s and hears %+v", next.by.by.Session, next.instead, got)
		}
	}
	if got := r.chainOf("ses_c"); !slices.Equal(got, []string{"ses_b", "ses_a"}) {
		t.Errorf("the chain of the third session names %q", got)
	}

	stranger.beat()
	stranger.claim(native.RoleClaimModeSoft, replaces("ses_c"))
	stranger.claim(native.RoleClaimModeHard, replaces("ses_never"))
	if got := r.chainOf("ses_stranger"); len(got) != 0 {
		t.Errorf("a session of another principal has the chain %q", got)
	}

	planner := r.agent("ses_a")
	planner.role = rolelease.Role{Project: "ACME", Name: "planner"}
	planner.holds()
	tester := r.agent("ses_a")
	tester.role = rolelease.Role{Project: "ACME", Name: "tester"}
	tester.holds()
	d := r.agent("ses_d")
	d.role = planner.role
	d.beat()
	d.claim(native.RoleClaimModeSoft, replaces("ses_a"))
	d.role = tester.role
	other := r.agent("ses_other")
	other.role = tester.role
	other.beat()
	other.claim(native.RoleClaimModeHard)
	if got := d.claim(native.RoleClaimModeSoft, replaces("ses_a")); got.Result != native.RoleClaimResultRefused {
		t.Errorf("a claim that comes too late hears %+v", got)
	}
	if got := r.chainOf("ses_d"); !slices.Equal(got, []string{"ses_a"}) {
		t.Errorf("after it won one role and lost another, its chain names %q", got)
	}
	r.clock.Pass(30*24*time.Hour - time.Minute)
	r.pass()
	if got := r.chainOf("ses_c"); len(got) != 2 {
		t.Errorf("a minute before 30 days the chain names %q", got)
	}
	r.clock.Pass(2 * time.Minute)
	if got := r.chainOf("ses_c"); len(got) != 0 {
		t.Errorf("after 30 days the chain names %q", got)
	}
}

// diesAfterTheLink lets a replica die between the link and the lease.
type diesAfterTheLink struct{ roleservice.Bucket }

func (diesAfterTheLink) Write(context.Context, string, []byte, uint64) (bool, error) {
	return false, errDied
}

func TestALinkStandsWhenItsClaimDies(t *testing.T) {
	r := newRig(t)
	a, b := r.agent("ses_a").holds(), r.agent("ses_b")
	b.beat()
	dying := r.replica(func(stores roleservice.Stores) roleservice.Stores {
		stores.Leases = diesAfterTheLink{stores.Leases}
		return stores
	})
	claim := native.RoleClaimRequest{Role: reviewer.Name, Project: reviewer.Project, ClientInstanceID: "p1", Mode: native.RoleClaimModeSoft, PreviousSessionID: "ses_a"}
	if got := dying.engine.Claim(testwait.Context(t), b.by, claim); got.Result != native.RoleClaimResultUnavailable {
		t.Fatalf("a claim whose lease was not written hears %+v", got)
	}
	if got := r.chainOf("ses_b"); !slices.Equal(got, []string{"ses_a"}) {
		t.Errorf("the chain names %q", got)
	}
	if got := a.asks(); got.Holder == nil || got.Holder.Session != "ses_a" {
		t.Errorf("the role is held by %+v", got)
	}
	if got := b.claim(native.RoleClaimModeSoft, replaces("ses_a")); got.Result != native.RoleClaimResultHeld {
		t.Errorf("the same claim again hears %+v", got)
	}
}
