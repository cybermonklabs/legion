package rolescenarios

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

type loss struct {
	*rig
	running, stopped, asleep, other *agent
	sender                          *caller
}

func (r *rig) threeRoles() loss {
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
	l.asleep = r.holder("ses_asleep", "asleep")
	r.suspends(l.asleep)
	r.pass()
	l.asleep.ownerHears("before the loss", nothingWaits)
	if got := r.send(l.sender, l.asleep.role, "waits for asleep", "waits for asleep"); got.Outcome != rolelease.SendStored {
		r.t.Fatalf("the send to a suspended agent hears %+v", got)
	}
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

func (l loss) keepsAsleep() {
	l.t.Helper()
	l.other.role = l.asleep.role
	if got := l.other.claim(native.RoleClaimModeSoft); got.Reason != native.RoleClaimRefusalHeldByOther {
		l.t.Errorf("a soft claim of the suspended agent's role hears %+v", got)
	}
}

func (l loss) handlesAll(want bool) {
	l.t.Helper()
	l.keepsAsleep()
	l.asleep.beat()
	l.resumes(l.asleep)
	for _, a := range []*agent{l.running, l.stopped, l.asleep} {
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
		l := newRig(t).threeRoles()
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
		if got := l.send(l.daemon, l.asleep.role, "after the loss", "after the loss"); got.Outcome != rolelease.SendStored {
			t.Errorf("a daemon's send to the suspended agent hears %+v", got)
		}
		l.keepsAsleep()
		epoch = l.asleep.epoch
		if got := l.asleep.triesToRead(0); got.Result != native.RoleCatchupResultClaimAgain {
			t.Errorf("the suspended agent starts, reads under its old epoch and hears %+v", got)
		}
		if l.handlesAll(true); l.asleep.epoch <= epoch {
			t.Errorf("its new epoch is %d, want one above %d", l.asleep.epoch, epoch)
		}
	})
	t.Run("the leases, and a message ends before anybody claims", func(t *testing.T) {
		t.Parallel()
		l := newRig(t).threeRoles()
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
		l.keepsAsleep()
		l.resumes(l.asleep)
		l.clock.Pass(liveWindow - 20*time.Second)
		l.pass()
		l.keepsAsleep()
		l.clock.Pass(21 * time.Second)
		if got := l.other.claim(native.RoleClaimModeSoft); got.Result != native.RoleClaimResultHeld {
			t.Errorf("a soft claim one live window after the mark hears %+v, and its agent never came back", got)
		}
	})
	t.Run("the outcomes", func(t *testing.T) {
		t.Parallel()
		l := newRig(t).threeRoles()
		l.lose("KV_" + bus.RoleOutcomesBucket)
		if got := l.send(l.sender, l.running.role, "waits for running", "waits for running"); got.Outcome != rolelease.SendDelivered {
			t.Errorf("the same send again hears %+v", got)
		}
		if n := l.inMailbox(); n != 3 {
			t.Errorf("%d copies wait, want 3", n)
		}
		l.handlesAll(true)
	})
	t.Run("the mailboxes", func(t *testing.T) {
		t.Parallel()
		l := newRig(t).threeRoles()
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
		l := newRig(t).threeRoles()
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
	t.Run("the links and the keys of suspended roles", func(t *testing.T) {
		t.Parallel()
		l := newRig(t).threeRoles()
		l.other.holds()
		l.takesOver("ses_next", "ses_other")
		l.lose("KV_" + bus.RoleSuccessionBucket)
		l.pass()
		l.hasChain("ses_next")
		l.takesOver("ses_last", "ses_next")
		l.handlesAll(true)
	})
	t.Run("the links and the keys of suspended roles, set back to an hour ago", func(t *testing.T) {
		t.Parallel()
		l := newRig(t).threeRoles()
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
		l := newRig(t).threeRoles()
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
	t.Run("the suspend marks", func(t *testing.T) {
		t.Parallel()
		l := newRig(t).threeRoles()
		l.lose(marksStore)
		l.running.beat()
		for _, a := range []*agent{l.running, l.asleep} {
			l.other.role = a.role
			if got := l.other.triesToClaim(native.RoleClaimModeSoft); got.Result != native.RoleClaimResultUnavailable {
				t.Errorf("a soft claim of %s hears %+v", a.role.Name, got)
			}
		}
		l.suspends(l.asleep)
		l.marks.Complete(owner)
		l.handlesAll(true)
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
	ask := native.RoleChainRequest{Kind: native.RoleChainKindChain, Session: session}
	request, err := native.EncodeRoleChainRequest(ask)
	if err != nil {
		r.t.Fatal(err)
	}
	subject, err := native.RoleChainSubject(native.RoleChainCallerCatchup, "catchup-a")
	if err != nil {
		r.t.Fatal(err)
	}
	got := answered(r.t, func() native.RoleChainAnswer {
		answer, err := native.DecodeRoleChainAnswer(r.ask(r.catchup, subject, nil, request).Data, ask)
		if err != nil {
			r.t.Fatal(err)
		}
		return answer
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

// The hub comes back from its last backup: the leases, the outcomes and the marks start empty, the links and the
// role mail are those of the backup, and both times are noted. The replicas run on with what they have seen.
func TestTheWholeHubComesBack(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	sender, thief := r.agent("ses_sender").by, r.agent("ses_thief")
	early, worker := r.holder("ses_early", "reviewer"), r.holder("ses_worker", "planner")
	former, holder := r.holder("ses_former", "author"), r.agent("ses_holder")
	r.suspends(early)
	r.pass()
	early.ownerHears("before the backup", nothingWaits)
	r.resumes(early)
	r.send(sender, early.role, "before the backup", "before the backup")
	r.pass()
	r.answersAreGone("before the next mark", early)
	r.suspends(early)
	r.pass()
	early.ownerHears("mail before the backup", mailWaits)

	copies := map[string]testnats.StreamSnapshot{linksStore: r.copyOf(linksStore)}
	for n := range topology.RoleMailStreams {
		copies[n.Name()] = r.copyOf(n.Name())
	}

	r.clock.Pass(30 * time.Minute)
	worker.beat()
	former.beat()
	holder.role = former.role
	holder.beat()
	if got := holder.claim(hard); got.Result != native.RoleClaimResultHeld {
		t.Fatalf("the takeover hears %+v", got)
	}
	r.send(sender, holder.role, "after the backup", "after the backup")
	r.pass()
	workerBefore, holderBefore, earlyBefore := worker.epoch, holder.epoch, early.epoch

	for stream, old := range copies {
		rolestoretest.SetBack(t, r.cluster, r.admin, stream, old)
	}
	for _, stream := range []string{leasesStore, "KV_" + bus.RoleOutcomesBucket, marksStore} {
		r.lose(stream)
	}
	at := r.clock.Now().UTC().Truncate(time.Millisecond)
	back := roles.Group{Side: service, LeasesLostAt: at, RestoredAt: at}
	r.serve(back, back)
	r.changesConnections()

	steals := func(when string) {
		t.Helper()
		thief.role = early.role
		if got := thief.triesToClaim(soft); got.Result == native.RoleClaimResultHeld {
			t.Errorf("%s: a soft claim gets the suspended agent's role and hears %+v", when, got)
		}
	}
	thief.beat()
	steals("at once")
	r.clock.Pass(31 * time.Second)
	for range 3 {
		for _, p := range r.replicas {
			_ = p.engine.Pass(t.Context())
		}
	}
	steals("31 s later, before its owner wrote its marks again")
	for _, a := range []*agent{former, holder, worker} {
		if got := a.triesToRead(0); got.Result != native.RoleCatchupResultClaimAgain {
			t.Errorf("%s reads under its old epoch and hears %s", a.by.identity, got.Result)
		}
	}
	worker.beat()
	if got := worker.claim(soft); got.Result != native.RoleClaimResultHeld || got.HolderEpoch <= workerBefore {
		t.Errorf("the running agent claims again and hears %+v, its epoch was %d", got, workerBefore)
	}
	holder.beat()
	if got := holder.claim(soft); got.Result != native.RoleClaimResultHeld || got.HolderEpoch <= holderBefore {
		t.Errorf("the last holder claims again and hears %+v, its epoch was %d", got, holderBefore)
	}
	if got := former.triesToClaim(soft); got.Result != native.RoleClaimResultUnavailable {
		t.Errorf("the former holder claims and hears %+v", got)
	}

	lost := early.mark
	r.suspends(early)
	r.marks.Complete(owner)
	steals("its owner wrote its marks again")
	r.awaitWholePass()
	early.ownerHears("the answer to the lost mark stands", noAnswer)
	early.mark = lost
	early.ownerHears("the mail of the backup waits", mailWaits)
	r.clock.Pass(2 * time.Hour)
	thief.beat()
	r.pass()
	steals("two hours later")

	r.resumes(early)
	r.endsMark(early, lost, r.clock.Now())
	steals("just after its mark")
	if got := early.claim(soft); got.Result != native.RoleClaimResultHeld || got.HolderEpoch <= earlyBefore {
		t.Errorf("the suspended agent claims again and hears %+v, its epoch was %d", got, earlyBefore)
	}
	early.beat()
	if got := early.handles(); !slices.Equal(got, []string{"before the backup"}) {
		t.Errorf("the suspended agent handles %q", got)
	}
	worker.beat()
	holder.beat()
	r.pass()
	r.answersAreGone("after the end of the lost mark", early)
	for _, a := range []*agent{early, worker, holder} {
		a.reads()
		if a.gapAt == 0 {
			t.Errorf("%s does not hear that messages may be missing", a.by.identity)
		}
	}
	if got := r.send(sender, holder.role, "after the backup", "after the backup"); got.Outcome != rolelease.SendDelivered {
		t.Errorf("the send whose copy went with the hub hears %+v on its next try", got)
	}
}
