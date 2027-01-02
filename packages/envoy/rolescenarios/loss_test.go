package rolescenarios

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

const lossWait = 30 * time.Second

type loss struct {
	*rig
	running, stopped, other *agent
	sender                  *caller
}

func (r *rig) twoRoles() loss {
	r.t.Helper()
	l := loss{rig: r, sender: r.agent("ses_sender").by, other: r.agent("ses_other")}
	hold := func(session, name string) *agent {
		a := r.agent(session)
		a.role = rolelease.Role{Project: "ACME", Name: name}
		if got := r.send(l.sender, a.holds().role, "waits for "+name, "waits for "+name); got.Outcome != rolelease.SendDelivered {
			r.t.Fatalf("the send to %s hears %+v", name, got)
		}
		return a
	}
	l.stopped = hold("ses_stopped", "stopped")
	r.clock.Pass(301 * time.Second)
	l.running = hold("ses_running", "running")
	r.pass()
	return l
}

func (l loss) holdsAgain(before uint64) {
	l.t.Helper()
	if got := l.running.asks(); got.Result != native.LeaseResultNoLease {
		l.t.Errorf("the running agent asks who holds its role and hears %+v, want no lease", got)
	}
	if got := l.running.release(native.RoleReleaseModeRelease); got != native.RoleEndResultClaimAgain {
		l.t.Errorf("a release under the lost epoch hears %s, want that it has to claim again", got)
	}
	l.clock.Pass(lossWait)
	if l.running.holds(); l.running.epoch <= before {
		l.t.Errorf("the running agent's epoch is %d, want one above %d", l.running.epoch, before)
	}
}

func (l loss) handlesAll(want bool) {
	l.t.Helper()
	for _, a := range []*agent{l.running, l.stopped} {
		a.beat()
		if a.claim(native.RoleClaimModeSoft); a.epoch == 0 {
			l.t.Errorf("%s does not hold its role", a.by.identity)
			continue
		}
		texts := a.handles()
		if waits := slices.Contains(texts, "waits for "+a.role.Name); waits != want {
			l.t.Errorf("%s handles %q", a.by.identity, texts)
		}
	}
}

func (l loss) takesOver(session string, chain ...string) {
	l.t.Helper()
	next := l.agent(session)
	next.beat()
	if got := next.claim(native.RoleClaimModeSoft, replaces(chain[0])); got.Result != native.RoleClaimResultHeld {
		l.t.Fatalf("%s takes the place of %s and hears %+v", session, chain[0], got)
	}
	l.hasChain(session, chain...)
}

func (l loss) hasChain(session string, want ...string) {
	l.t.Helper()
	if got := l.chainOf(session); !slices.Equal(got, want) {
		l.t.Errorf("the chain of %s names %q, want %q", session, got, want)
	}
}

// Both replicas ran before the store was lost, and go on with what they have in memory.
func TestEachRoleStoreIsLostAlone(t *testing.T) {
	t.Parallel()
	t.Run("the leases", func(t *testing.T) {
		t.Parallel()
		l := newRig(t).twoRoles()
		epoch, woken := l.running.epoch, l.wakes(l.stopped.role)
		l.lose("KV_" + bus.RoleLeasesBucket)
		lost := roles.Group{Side: service, LeasesLostAt: l.clock.Now().UTC().Truncate(time.Millisecond)}
		l.serve(lost, lost)
		l.holdsAgain(epoch)
		l.clock.Pass(11 * time.Second)
		l.awaitWholePass()
		if got := l.wakes(l.stopped.role); got <= woken {
			t.Errorf("the stopped agent has %d wakes after the loss, and had %d before it", got, woken)
		}
		l.handlesAll(true)
	})
	t.Run("the leases, and a message ends before anybody claims", func(t *testing.T) {
		t.Parallel()
		l := newRig(t).twoRoles()
		epoch := l.running.epoch
		l.lose("KV_" + bus.RoleLeasesBucket)
		l.clock.Pass(73 * time.Hour)
		l.running.beat()
		l.awaitWholePass()
		if n := l.inMailbox(); n != 0 {
			t.Fatalf("%d copies are left after 73 hours", n)
		}
		l.holdsAgain(epoch)
		if l.running.reads(); l.running.gapAt == 0 {
			t.Error("the running agent does not hear of the gap")
		}
	})
	for what, ends := range map[string]bool{
		"the leases, right after a heartbeat":                                     false,
		"the leases, right after a heartbeat, and a message ends before the next": true,
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			l := newRig(t).twoRoles()
			if ends {
				l.clock.Pass(72*time.Hour - lossWait)
				l.running.holds()
			}
			l.running.beat()
			epoch := l.running.epoch
			l.lose("KV_" + bus.RoleLeasesBucket)
			at := l.clock.Now()
			lost := roles.Group{Side: service, LeasesLostAt: at.UTC().Truncate(time.Millisecond)}
			l.serve(lost, lost)
			if ends {
				l.clock.Pass(lossWait + 15*time.Second)
				l.awaitWholePass()
				if n := l.inMailbox(); n != 0 {
					t.Errorf("%d copies are left after 72 hours", n)
				}
			}
			l.clock.Pass(contracts.SessionHeartbeat - l.clock.Now().Sub(at))
			l.running.beat()
			if got := l.running.asks(); got.Result != native.LeaseResultNoLease {
				t.Errorf("the running agent asks who holds its role and hears %+v, want no lease", got)
			}
			got := l.running.claim(native.RoleClaimModeSoft)
			if took := l.clock.Now().Sub(at); got.Result != native.RoleClaimResultHeld || l.running.epoch <= epoch || took > 100*time.Second {
				t.Errorf("the running agent claims %v after the loss, with epoch %d before it, and hears %+v", took, epoch, got)
			}
		})
	}
	t.Run("the outcomes", func(t *testing.T) {
		t.Parallel()
		l := newRig(t).twoRoles()
		l.lose("KV_" + bus.RoleOutcomesBucket)
		if got := l.send(l.sender, l.running.role, "waits for running", "waits for running"); got.Outcome != rolelease.SendDelivered {
			t.Errorf("the same send again hears %+v", got)
		}
		if n := l.inMailbox(); n != 2 {
			t.Errorf("%d copies wait, want 2", n)
		}
		l.handlesAll(true)
	})
	t.Run("the mailboxes", func(t *testing.T) {
		t.Parallel()
		l := newRig(t).twoRoles()
		for n := range topology.RoleMailStreams {
			l.lose(n.Name())
		}
		restored := roles.Group{Side: service, RestoredAt: l.clock.Now().UTC().Truncate(time.Millisecond)}
		l.serve(restored, restored)
		l.clock.Pass(11 * time.Second)
		l.running.beat()
		if got := l.send(l.sender, l.running.role, "waits for running", "waits for running"); got.Outcome != rolelease.SendDelivered {
			t.Errorf("the same send again hears %+v", got)
		}
		if got := l.running.reads(); len(got) != 1 || l.running.gapAt == 0 {
			t.Errorf("the running agent reads %d copies with a gap at %d", len(got), l.running.gapAt)
		}
		l.running.handles()
		l.handlesAll(false)
	})
	t.Run("one stream of the mailboxes, set back to an hour ago", func(t *testing.T) {
		t.Parallel()
		l := newRig(t).twoRoles()
		mail := topology.RoleMailStreamOf(l.running.role.Project, l.running.role.Name)
		if mail == topology.RoleMailStreamOf(l.stopped.role.Project, l.stopped.role.Name) {
			t.Fatal("the mail of the stopped agent lies in the same stream")
		}
		old := l.copyOf(mail.Name())
		l.clock.Pass(time.Hour)
		l.running.beat()
		l.running.handles()
		l.send(l.sender, l.running.role, "stored since", "stored since")
		l.setBack(mail.Name(), old)
		if got := l.send(l.sender, l.running.role, "stored since", "stored since"); got.Outcome != rolelease.SendDelivered {
			t.Errorf("the send whose copy went with the store hears %+v on its next try", got)
		}
		l.running.beat()
		if got := texts(t, l.running.reads()); !slices.Equal(got, []string{"waits for running", "stored since"}) || l.running.gapAt == 0 {
			t.Errorf("the running agent reads %q with a gap at %d", got, l.running.gapAt)
		}
		l.handlesAll(true)
		if l.stopped.gapAt == 0 {
			t.Error("the stopped agent does not hear of the gap")
		}
	})
	t.Run("the links", func(t *testing.T) {
		t.Parallel()
		l := newRig(t).twoRoles()
		l.other.holds()
		l.takesOver("ses_next", "ses_other")
		l.lose("KV_" + bus.RoleSuccessionBucket)
		l.pass()
		l.hasChain("ses_next")
		l.takesOver("ses_last", "ses_next")
		l.handlesAll(true)
	})
	t.Run("the links, set back to an hour ago", func(t *testing.T) {
		t.Parallel()
		l := newRig(t).twoRoles()
		l.other.holds()
		l.takesOver("ses_next", "ses_other")
		stream := "KV_" + bus.RoleSuccessionBucket
		old := l.copyOf(stream)
		l.clock.Pass(time.Hour)
		l.takesOver("ses_last", "ses_next", "ses_other")
		l.setBack(stream, old)
		l.pass()
		l.hasChain("ses_last")
		l.hasChain("ses_next", "ses_other")
		l.handlesAll(true)
		if l.running.gapAt == 0 || l.stopped.gapAt == 0 {
			t.Errorf("the running agent hears of a gap at %d, and the stopped one at %d", l.running.gapAt, l.stopped.gapAt)
		}
	})
	t.Run("the presences", func(t *testing.T) {
		t.Parallel()
		l := newRig(t).twoRoles()
		l.lose("KV_" + native.PresenceBucket)
		l.other.beat()
		l.other.role = l.running.role
		if got := l.other.triesToClaim(native.RoleClaimModeSoft); got.Result != native.RoleClaimResultUnavailable {
			t.Errorf("a soft claim of a running agent's role hears %+v", got)
		}
		l.running.beat()
		if got := l.other.triesToClaim(native.RoleClaimModeSoft); got.Result != native.RoleClaimResultRefused {
			t.Errorf("after the agent's heartbeat it hears %+v", got)
		}
		l.handlesAll(true)
	})
}

// The service has taken the roles over from the listener, and nobody writes the records of the groups again.
func TestARoleGoesOnWithOneStoreOfTheGroups(t *testing.T) {
	t.Parallel()
	stores := []string{"KV_" + bus.RoleGroupsBucket, "KV_" + bus.RoleGroupsCopyBucket}
	for i, stream := range stores {
		t.Run(stream, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.serve(groupOf(listener), groupOf(listener))
			old := r.copyOf(stream)
			r.serve(groupOf(service), groupOf(service))
			r.clock.Pass(11 * time.Second)
			holder, other, sender := r.agent("ses_holder").holds(), r.agent("ses_other"), r.agent("ses_sender").by
			goesOn := func(when string) {
				t.Helper()
				r.clock.Pass(11 * time.Second)
				holder.beat()
				if got := r.triesToSend(sender, r.request(sender, reviewer, when, when)); got.Outcome != rolelease.SendDelivered {
					t.Errorf("%s: a send to the role hears %+v", when, got)
				}
				if got := texts(t, holder.reads()); !slices.Equal(got, []string{when}) {
					t.Errorf("%s: the holder reads %q", when, got)
				}
				holder.handles()
				other.beat()
				if got := other.triesToClaim(native.RoleClaimModeSoft); got.Result != native.RoleClaimResultRefused {
					t.Errorf("%s: a soft claim of another agent hears %+v", when, got)
				}
			}
			differ := func(when, want string) {
				t.Helper()
				const series = "envoy_role_service_group_stores_differ"
				for n, p := range r.replicas {
					if got := string(p.series.Text(series)); !strings.Contains(got, series+" "+want+"\n") {
						t.Errorf("%s: replica %d says %q, want %s", when, n, got, want)
					}
				}
			}
			r.pass()
			differ("both stores are there", "0")

			rolestoretest.SetBack(t, r.cluster, r.admin, stream, old)
			goesOn("one store is set back to the listener")
			r.pass()
			differ("after a pass", "0")

			rolestoretest.Delete(t, r.admin, stream)
			goesOn("one store is away")
			r.changesConnections()
			goesOn("one store is away at the start of a connection")
			r.pass()
			differ("one store is away", "1")

			rolestoretest.Make(t, r.cluster, r.admin, rolestoretest.Configs()[stream])
			r.pass()
			differ("the store was made again and a pass came", "0")
			rolestoretest.Delete(t, r.admin, stores[1-i])
			goesOn("the other store is away")
		})
	}
}

func (r *rig) copyOf(stream string) testnats.StreamSnapshot {
	r.t.Helper()
	old, err := testnats.SnapshotStream(testwait.Context(r.t), r.admin, stream)
	if err != nil {
		r.t.Fatal(err)
	}
	return old
}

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

func (r *rig) triesToAskForChain(kind, session string) native.RoleChainAnswer {
	r.t.Helper()
	ask := native.RoleChainRequest{Kind: kind, Session: session}
	request, err := native.EncodeRoleChainRequest(ask)
	if err != nil {
		r.t.Fatal(err)
	}
	subject, err := native.RoleChainSubject(native.RoleChainCallerCatchup, "catchup-a")
	if err != nil {
		r.t.Fatal(err)
	}
	answer, err := native.DecodeRoleChainAnswer(r.ask(r.catchup, subject, nil, request).Data, ask)
	if err != nil {
		r.t.Fatal(err)
	}
	return answer
}

func (r *rig) chainOf(session string) []string {
	r.t.Helper()
	return r.linked(native.RoleChainKindChain, session)
}

func (r *rig) linked(kind, session string) []string {
	r.t.Helper()
	got := answered(r.t, func() native.RoleChainAnswer { return r.triesToAskForChain(kind, session) },
		func(got native.RoleChainAnswer) bool { return got.Outcome == native.RoleChainOutcomeUnavailable })
	if got.Continuation != "" {
		r.t.Fatalf("a chain of %d rows goes on", len(got.Rows))
	}
	var named []string
	for _, row := range got.Rows {
		_, other := row.Ends(kind)
		named = append(named, other)
	}
	return named
}

func (r *rig) records(bucket string) []string {
	r.t.Helper()
	js, err := r.admin.JetStream()
	if err != nil {
		r.t.Fatal(err)
	}
	kv, err := js.KeyValue(bucket)
	if err != nil {
		r.t.Fatal(err)
	}
	keys, err := kv.Keys()
	if err != nil {
		r.t.Fatal(err)
	}
	var records []string
	for _, key := range keys {
		entry, err := kv.Get(key)
		if err != nil {
			r.t.Fatal(err)
		}
		records = append(records, string(entry.Value()))
	}
	return records
}

func replaces(session string) func(*native.RoleClaimRequest) {
	return func(ask *native.RoleClaimRequest) { ask.PreviousSessionID = session }
}

func TestASuccessorKnowsTheWholeChain(t *testing.T) {
	t.Parallel()
	t.Run("a claim that replaces no session of its own", opensNoChain)
	t.Run("a session that signs in for another principal", startsAChainAnew)
	r := newRig(t)
	a, b, c, stranger := r.agent("ses_a"), r.agent("ses_b"), r.agent("ses_c"), r.agentOf(somebodyElse, "ses_stranger")
	a.holds()
	for _, next := range []struct {
		by      *agent
		instead string
	}{{b, "ses_a"}, {c, "ses_b"}} {
		next.by.beat()
		if got := next.by.claim(native.RoleClaimModeSoft, replaces(next.instead)); got.Result != native.RoleClaimResultHeld {
			t.Fatalf("%s takes the place of %s and hears %+v", next.by.by.identity, next.instead, got)
		}
	}
	if got := r.chainOf("ses_c"); !slices.Equal(got, []string{"ses_b", "ses_a"}) {
		t.Errorf("the chain of the third session names %q", got)
	}

	last := "ses_c"
	for _, next := range []*agent{r.agent("ses_wider", "ACME", "CORE"), stranger} {
		next.beat()
		next.claim(native.RoleClaimModeSoft, replaces(last))
		if got := next.claim(native.RoleClaimModeHard, replaces(last)); got.Result != native.RoleClaimResultHeld {
			t.Fatalf("a hard claim of %s hears %+v", next.by.identity, got)
		}
		last = next.by.identity
		if got := r.chainOf(last); len(got) != 0 {
			t.Errorf("%s, a session of another person or of other projects, has the chain %q", last, got)
		}
	}
	for _, bucket := range []string{bus.RoleLeasesBucket, bus.RoleSuccessionBucket} {
		for _, record := range r.records(bucket) {
			if strings.Contains(record, "@") {
				t.Errorf("a record in %s names a person: %s", bucket, record)
			}
		}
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
	if got := r.linked(native.RoleChainKindReplacedBy, "ses_a"); !slices.Equal(got, []string{"ses_b", "ses_c", "ses_d"}) {
		t.Errorf("after two sessions took a role of the first one each, %q came after it", got)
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
	if got := r.linked(native.RoleChainKindReplacedBy, "ses_a"); len(got) != 0 {
		t.Errorf("after 30 days %q came after the first session", got)
	}
}

func opensNoChain(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	stopped, first, second := r.agentOf(somebodyElse, "ses_stopped").holds(), r.agent("ses_first"), r.agent("ses_second")
	r.clock.Pass(301 * time.Second)
	for _, claim := range []struct {
		by      *agent
		instead string
	}{{first, stopped.by.identity}, {second, "ses_without_a_lease"}} {
		claim.by.beat()
		if got := claim.by.claim(native.RoleClaimModeSoft, replaces(claim.instead)); got.Result != native.RoleClaimResultHeld {
			t.Fatalf("a claim that names %s hears %+v", claim.instead, got)
		}
		if got := r.chainOf(claim.by.by.identity); len(got) != 0 {
			t.Errorf("a claim that names %s opens the chain %q", claim.instead, got)
		}
		if got := claim.by.release(native.RoleReleaseModeRelease); got != native.RoleEndResultDone {
			t.Fatalf("the release hears %s", got)
		}
	}
}

func startsAChainAnew(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	for _, turn := range []struct {
		person, replaced, role string
	}{{lovelace, "ses_a", "reviewer"}, {somebodyElse, "ses_c", "planner"}} {
		former, session := r.agentOf(turn.person, turn.replaced), r.agentOf(turn.person, "ses_b")
		former.role = rolelease.Role{Project: "ACME", Name: turn.role}
		session.role = former.role
		former.holds()
		session.beat()
		if got := session.claim(native.RoleClaimModeSoft, replaces(turn.replaced)); got.Result != native.RoleClaimResultHeld {
			t.Fatalf("ses_b takes the place of %s and hears %+v", turn.replaced, got)
		}
		if got := r.chainOf("ses_b"); !slices.Equal(got, []string{turn.replaced}) {
			t.Errorf("after it replaced %s, the chain of ses_b names %q, want that one alone", turn.replaced, got)
		}
	}
}

type diesAfterTheLink struct{ roleservice.Bucket }

func (diesAfterTheLink) Write(context.Context, string, []byte, uint64) (bool, error) {
	return false, errDied
}

func TestALinkStandsWhenItsClaimDies(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	a, b := r.agent("ses_a").holds(), r.agent("ses_b")
	b.beat()
	dying := r.replica(func(stores roleservice.Stores) roleservice.Stores {
		stores.Leases = diesAfterTheLink{stores.Leases}
		return stores
	})
	r.onlyThrough(dying, func() {
		if got := b.triesToClaim(native.RoleClaimModeSoft, replaces("ses_a")); got.Result != native.RoleClaimResultUnavailable {
			t.Fatalf("a claim whose lease was not written hears %+v", got)
		}
	})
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
