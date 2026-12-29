package rolescenarios

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

const (
	liveWindow = 300 * time.Second
	lossWait   = 30 * time.Second
	soft, hard = native.RoleClaimModeSoft, native.RoleClaimModeHard
	marksStore = "KV_" + native.MarksBucket
	linksStore = "KV_" + bus.RoleSuccessionBucket
)

func (r *rig) holder(session, role string) *agent {
	r.t.Helper()
	a := r.agent(session)
	a.role.Name = role
	return a.holds()
}

func (a *agent) markName() rolelease.MarkName {
	return rolelease.MarkName{Owner: owner, Session: a.by.identity}
}

func (r *rig) suspends(agents ...*agent) {
	r.t.Helper()
	for _, a := range agents {
		a.mark = id.New()
		r.marks.Suspend(a.markName(), a.mark, r.clock.Now())
	}
}

func (r *rig) resumes(agents ...*agent) {
	r.t.Helper()
	for _, a := range agents {
		r.marks.End(a.markName(), r.clock.Now())
	}
}

// answersAreGone is what an owner waits for before it suspends an agent again: another mark gets no answer beside one
// that stands.
func (r *rig) answersAreGone(when string, agents ...*agent) {
	r.t.Helper()
	for _, a := range agents {
		if answer, stored := a.told(); answer != nil || stored != nil {
			r.t.Errorf("%s: an answer to the mark of %s stands: %s", when, a.by.identity, stored.Data)
		}
	}
}

// endsMark writes an end over whatever is at the mark's key, as an owner does that finds the answer to a mark that is not
// there any more, or whose write was long on its way.
func (r *rig) endsMark(a *agent, mark string, at time.Time) {
	r.t.Helper()
	key, err := native.MarkKey(owner, a.by.identity)
	if err != nil {
		r.t.Fatal(err)
	}
	value, err := native.EncodeMark(native.Mark{
		State: native.MarkStateEnded, ID: mark, At: at.UTC().Truncate(time.Second), Host: "host", Title: "agent", Reason: native.MarkEndResumed,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	rolestoretest.Put(r.t, r.admin, native.MarksBucket, key, value)
}

func (r *rig) spoilsMark(a *agent) {
	r.t.Helper()
	key, err := native.MarkKey(owner, a.by.identity)
	if err != nil {
		r.t.Fatal(err)
	}
	rolestoretest.Put(r.t, r.admin, native.MarksBucket, key, []byte("{}"))
}

func (r *rig) lastOn(stream, subject string) *nats.RawStreamMsg {
	r.t.Helper()
	js, err := r.admin.JetStream(nats.MaxWait(answerWait))
	if err != nil {
		r.t.Fatal(err)
	}
	return testwait.Until(r.t, "the last message on "+subject, func() (*nats.RawStreamMsg, bool) {
		last, err := js.GetLastMsg(stream, subject)
		if errors.Is(err, nats.ErrMsgNotFound) {
			return nil, true
		}
		return last, err == nil
	})
}

func (r *rig) alarmShows(when string, hours int) {
	r.t.Helper()
	const series = "envoy_role_service_suspended_oldest_unread_seconds"
	for i, p := range r.replicas {
		var seconds float64
		for line := range strings.Lines(string(p.series.Text(series))) {
			fmt.Sscanf(line, series+" %g", &seconds)
		}
		if int(seconds)/3600 != hours || hours == 0 && seconds != 0 {
			r.t.Errorf("%s: %s of replica %d is %v, want %d hours", when, series, i, seconds, hours)
		}
	}
}

func (a *agent) lastMail() *nats.RawStreamMsg {
	a.r.t.Helper()
	n := topology.RoleMailStreamOf(a.role.Project, a.role.Name)
	return a.r.lastOn(n.Name(), n.Prefix()+a.role.Project+"."+a.role.Name+".>")
}

func (a *agent) told() (answer *native.Answer, stored *nats.RawStreamMsg) {
	a.r.t.Helper()
	key, err := native.RolesKey(owner, a.by.identity)
	if err != nil {
		a.r.t.Fatal(err)
	}
	stored = a.r.lastOn(linksStore, "$KV."+bus.RoleSuccessionBucket+"."+key)
	if stored == nil || stored.Header.Get("KV-Operation") != "" {
		return nil, nil
	}
	decoded, err := native.DecodeAnswer(stored.Data)
	if err != nil {
		a.r.t.Fatalf("the owner reads %q: %v", stored.Data, err)
	}
	if decoded.ID != a.mark {
		return nil, stored
	}
	return &decoded, stored
}

func (a *agent) ownerHears(when, want string) {
	a.r.t.Helper()
	got := ""
	if answer, _ := a.told(); answer != nil {
		got = answer.State
	}
	if got != want {
		a.r.t.Errorf("%s: the owner of %s hears %q, want %q", when, a.by.identity, got, want)
	}
}

const (
	nothingWaits = native.AnswerStateNone
	mailWaits    = native.AnswerStateWaits
	noAnswer     = ""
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

func (a *agent) isHeldAs(when string, other *agent, state native.HolderState) {
	a.r.t.Helper()
	other.role = a.role
	if got := other.claim(soft); got.Reason != native.RoleClaimRefusalHeldByOther || got.Holder == nil || got.Holder.HolderState != state {
		a.r.t.Errorf("%s: a soft claim of %s hears %+v with %+v, want a refusal by a holder that is %s", when, a.role.Name, got, got.Holder, state)
	}
	if got := other.asks(); got.HolderEpoch != a.epoch || got.Holder == nil || got.Holder.Session != a.by.identity || got.Holder.HolderState != state {
		a.r.t.Errorf("%s: the question who holds %s hears %+v with %+v, want %s that is %s", when, a.role.Name, got, got.Holder, a.by.identity, state)
	}
	text := a.role.Name + ", now or never, " + when
	if got := a.r.send(other.by, a.role, text, text, mode(rolelease.ModeConnectedOnly)); got.Reason != rolelease.SendSessionStopped || got.Holder == nil || got.Holder.HolderState != string(state) {
		a.r.t.Errorf("%s: a send that needs a running agent hears %+v with %+v", when, got, got.Holder)
	}
}

func (a *agent) losesTo(when string, other *agent, mode string) {
	a.r.t.Helper()
	other.role = a.role
	if got := other.claim(mode); got.Result != native.RoleClaimResultHeld || got.HolderEpoch <= a.epoch {
		a.r.t.Errorf("%s: a %s claim of %s hears %+v with %+v", when, mode, a.role.Name, got, got.Holder)
	}
}

func TestASuspendedHolderKeepsItsRoles(t *testing.T) {
	t.Parallel()
	t.Run("while its mark stands, and for one live window after it", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		sleeper, planner, tester := r.holder("ses_a", "reviewer"), r.holder("ses_a", "planner"), r.holder("ses_a", "tester")
		returns, other := r.holder("ses_returns", "author"), r.agent("ses_other")
		r.suspends(sleeper, returns)
		for _, later := range []struct {
			when  string
			by    time.Duration
			state native.HolderState
		}{
			{"at once", 0, native.HolderLive},
			{"after 301 s", 301 * time.Second, native.HolderUnresponsive},
			{"after 2 h", 2 * time.Hour, native.HolderUnresponsive},
			{"after 31 days", 31 * 24 * time.Hour, native.HolderUnresponsive},
		} {
			r.clock.Pass(later.by)
			r.pass()
			sleeper.isHeldAs(later.when, other, later.state)
		}
		planner.losesTo("under the mark", other, hard)

		r.resumes(sleeper, returns)
		sleeper.nobodyKnows("just after the mark", other)
		returns.nobodyKnows("before it is seen again", other)
		returns.beat()
		other.role = returns.role
		if got := other.asks(); got.Holder == nil || got.Holder.HolderState != native.HolderLive {
			t.Errorf("an agent that is back is named %+v", got.Holder)
		}
		if got := other.claim(soft); got.Reason != native.RoleClaimRefusalHeldByOther {
			t.Errorf("a soft claim of its role hears %+v", got)
		}
		tester.losesTo("just after the mark", other, hard)
		r.clock.Pass(liveWindow - 20*time.Second)
		r.pass()
		sleeper.nobodyKnows("280 s after the mark", other)
		r.clock.Pass(21 * time.Second)
		sleeper.losesTo("301 s after the mark", other, soft)
	})
	t.Run("while nobody can read its mark, or it can be missing", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		sleeper, planner, other := r.holder("ses_a", "reviewer"), r.holder("ses_a", "planner"), r.agent("ses_other")
		r.suspends(sleeper)
		r.pass()
		r.spoilsMark(sleeper)
		other.role = sleeper.role
		if got := other.asks(); got.Holder == nil || got.Holder.HolderState != native.HolderLive {
			t.Errorf("under a mark that nobody can read an agent with a presence is named %+v", got.Holder)
		}
		r.clock.Pass(301 * time.Second)
		sleeper.nobodyKnows("the mark cannot be read", other)

		r.lose(marksStore)
		sleeper.nobodyKnows("the marks are lost", other)
		planner.losesTo("the marks are lost", other, hard)
		r.pass()
		r.clock.Pass(31 * 24 * time.Hour)
		r.pass()
		sleeper.nobodyKnows("the marks are lost for 31 days", other)

		r.marks.Complete(owner)
		sleeper.nobodyKnows("an operator says that no mark is missing", other)
		r.pass()
		r.clock.Pass(liveWindow - 20*time.Second)
		r.pass()
		sleeper.nobodyKnows("280 s later", other)
		r.clock.Pass(21 * time.Second)
		sleeper.losesTo("301 s later", other, soft)
	})
	t.Run("while the writer of the presences is away or just back", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		old, planner := r.holder("ses_a", "reviewer"), r.holder("ses_a", "planner")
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
		other.role.Name = "free"
		if got := other.claim(soft); got.Result != native.RoleClaimResultHeld {
			t.Errorf("a claim of a role that nobody holds hears %+v", got)
		}
		rolestoretest.WriterBack(t, r.admin, liveWindow+time.Second)
		old.losesTo("the writer is back for 301 s", other, soft)
		unseen.losesTo("the writer is back for 301 s", other, soft)
	})
	t.Run("while its lease is lost and the writer of the presences is away", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		sleeper, other := r.holder("ses_a", "reviewer"), r.agent("ses_other")
		other.role = sleeper.role
		r.suspends(sleeper)
		r.pass()
		r.lose("KV_" + bus.RoleLeasesBucket)
		lost := roles.Group{Side: service, LeasesLostAt: r.clock.Now().UTC().Truncate(time.Millisecond)}
		r.serve(lost, lost)
		r.awaitWholePass()
		r.clock.Pass(2 * time.Hour)
		rolestoretest.WriterBack(t, r.admin, 10*time.Second)
		r.send(other.by, sleeper.role, "waits", "waits")
		quiet := func(when string) {
			t.Helper()
			if got := other.triesToAsk(); got.Result != native.LeaseResultUnavailable {
				t.Errorf("%s: the question who holds the role hears %+v with %+v", when, got, got.Holder)
			}
			r.pass()
			if n := r.wakes(sleeper.role); n != 0 {
				t.Errorf("%s: an agent of which nobody knows whether it runs has %d wakes", when, n)
			}
		}
		quiet("its mark stands")
		r.resumes(sleeper)
		quiet("its mark has ended")
		r.lose(marksStore)
		quiet("the marks are lost")
		rolestoretest.WriterBack(t, r.admin, liveWindow+time.Second)
		r.pass()
		if n := r.wakes(sleeper.role); n != 1 {
			t.Errorf("once its absence is known the agent has %d wakes, want 1", n)
		}
	})
	t.Run("before its first heartbeat after the claim", func(t *testing.T) {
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
	})
}

func (r *rig) under(ownerName, session, role string) *agent {
	r.t.Helper()
	a := r.agent(session)
	scope := a.by.scope
	scope.Owner = ownerName
	a.by = r.caller(native.RoleCallerSession, session, scope)
	a.role.Name = role
	return a.holds()
}

type holdsBack struct {
	rolemailbox.Store
	reached chan<- struct{}
	release <-chan struct{}
}

func (h holdsBack) Put(ctx context.Context, subject string, meta map[string]string, body []byte) error {
	select {
	case h.reached <- struct{}{}:
	default:
	}
	select {
	case <-h.release:
	case <-ctx.Done():
	}
	return h.Store.Put(ctx, subject, meta, body)
}

func (r *rig) throughAListener(ask *native.RoleSendRequest) {
	scope := r.daemon.scope
	ask.Authority = native.RoleRequestAuthority{
		Ceiling:   &r.listener.scope,
		Delegated: &native.VerifiedDelegatedCaller{Kind: native.RoleCallerDaemon, Identity: r.daemon.identity, Scope: scope},
	}
}

func (r *rig) keyOf(role rolelease.Role) rolelease.SuspendedRole {
	r.t.Helper()
	stored := r.lastOn(linksStore, "$KV."+bus.RoleSuccessionBucket+"."+rolelease.SuspendedKey(role))
	if stored == nil {
		r.t.Fatalf("the suspended role %s has no key", role.Name)
	}
	key, err := rolelease.DecodeSuspendedRole(role, stored.Data)
	if err != nil {
		r.t.Fatal(err)
	}
	return key
}

// isForgotten takes the agent's presence away, as the store does after an hour without a heartbeat.
func (a *agent) isForgotten() {
	a.r.t.Helper()
	key, err := native.PresenceKey(a.by.identity, a.process)
	if err != nil {
		a.r.t.Fatal(err)
	}
	rolestoretest.Drop(a.r.t, a.r.admin, native.PresenceBucket, key)
}

// next is a new process of the same session.
func (a *agent) next() *agent {
	b := *a
	b.process = "p2"
	return &b
}

func TestALateOlderEndKeepsTheWholeLiveWindow(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	other := r.agent("ses_other")
	silent, stopped, between, runs := r.holder("ses_silent", "reviewer"), r.holder("ses_stopped", "author"),
		r.holder("ses_between", "planner"), r.holder("ses_runs", "tester")
	all := []*agent{silent, stopped, between, runs}
	r.suspends(all...)
	r.pass()
	r.clock.Pass(2 * time.Minute)
	between.beat()
	r.resumes(all...)
	r.pass()
	older := r.clock.Now().Add(-time.Minute)
	for _, a := range all {
		r.endsMark(a, a.mark, older)
	}
	runs.beat()

	fresh := r.replica()
	stays := func(when string) {
		t.Helper()
		for which, p := range map[string]*replica{"a process that saw the newer end": r.replicas[0], "one that starts after the older": fresh} {
			r.onlyThrough(p, func() {
				if err := p.engine.Pass(testwait.Context(t)); err != nil {
					t.Errorf("%s, a pass of %s: %v", when, which, err)
				}
				silent.nobodyKnows(when+", through "+which, other)
				if key := r.keyOf(silent.role); key.Session != silent.by.identity {
					t.Errorf("%s, after a pass of %s the key names %q", when, which, key.Session)
				}
				if got := between.next().triesToClaim(soft); got.Result != native.RoleClaimResultUnavailable {
					t.Errorf("%s, through %s: a new process beside one seen between the two times hears %+v", when, which, got)
				}
				if got := runs.next().claim(soft); got.Reason != native.RoleClaimRefusalHeldByOther {
					t.Errorf("%s, through %s: a new process beside one that runs hears %+v", when, which, got)
				}
			})
		}
	}
	stays("at once")
	if got := stopped.next().triesToClaim(soft); got.Result != native.RoleClaimResultHeld || got.HolderEpoch <= stopped.epoch {
		t.Errorf("a new process after one seen before both times hears %+v, want the role at once", got)
	}
	r.clock.Pass(liveWindow - 30*time.Second)
	stays("30 s before the window is over")

	r.clock.Pass(time.Minute)
	r.pass()
	silent.losesTo("after the window", other, soft)
	if got := between.next().claim(soft); got.Result != native.RoleClaimResultHeld || got.HolderEpoch <= between.epoch {
		t.Errorf("after the window a new process hears %+v with %+v", got, got.Holder)
	}

	r.endsMark(runs, runs.mark, older)
	runs.nobodyKnows("after its end was written again", other)
	const text = "to one whose end was written again"
	if got := r.send(other.by, runs.role, text, text); got.Outcome != rolelease.SendStored && got.Outcome != rolelease.SendDelivered {
		t.Errorf("a send to it hears %+v", got)
	}
	if got := runs.claim(soft); got.HolderEpoch != runs.epoch {
		t.Errorf("the holder whose end was written again hears %+v, want its epoch %d", got, runs.epoch)
	}
	if got := runs.handles(); !slices.Equal(got, []string{text}) {
		t.Errorf("the holder whose end was written again reads %q", got)
	}
}

func TestASuspendedAgentComesBack(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	sender, other := r.agent("ses_sender").by, r.agent("ses_other")
	same, under, after, slept, runs, unread := r.holder("ses_same", "author"), r.holder("ses_under", "planner"),
		r.holder("ses_after", "reviewer"), r.holder("ses_slept", "scribe"), r.holder("ses_runs", "tester"), r.holder("ses_unread", "critic")
	all := []*agent{same, under, after, slept, runs, unread}
	r.clock.Pass(liveWindow + time.Second)
	for _, a := range all {
		a.beat()
	}
	r.suspends(all...)
	r.pass()
	for _, a := range all {
		if got := r.send(sender, a.role, "to "+a.role.Name, "to "+a.role.Name); got.Outcome != rolelease.SendStored {
			t.Fatalf("a send to the suspended %s hears %+v", a.role.Name, got)
		}
	}
	r.clock.Pass(time.Minute)
	handles := func(a *agent) {
		t.Helper()
		if got := a.handles(); !slices.Equal(got, []string{"to " + a.role.Name}) {
			t.Errorf("the %s that came back reads %q, want the message that waited", a.role.Name, got)
		}
	}
	comesBack := func(a *agent) *agent {
		t.Helper()
		other.role = a.role
		if got := other.triesToClaim(soft); got.Result == native.RoleClaimResultHeld {
			t.Errorf("a soft claim of another session takes the %s: %+v", a.role.Name, got)
		}
		b := a.next()
		got := b.triesToClaim(soft)
		if got.Result != native.RoleClaimResultHeld || got.HolderEpoch <= a.epoch {
			t.Fatalf("the new process of the %s hears %+v with %+v, want the role with an epoch above %d", a.role.Name, got, got.Holder, a.epoch)
		}
		b.epoch = got.HolderEpoch
		if got := a.triesToRead(0); got.Result != native.RoleCatchupResultSuperseded {
			t.Errorf("the old process of the %s reads and hears %+v", a.role.Name, got)
		}
		handles(b)
		return b
	}

	r.resumes(same)
	epoch := same.epoch
	if got := same.holds(); got.epoch != epoch {
		t.Errorf("the same process has epoch %d after the mark, want its own %d", got.epoch, epoch)
	}
	handles(same)

	woken := comesBack(under)
	if key := r.keyOf(under.role); key.Process != woken.process || key.Epoch != woken.epoch {
		t.Errorf("while the mark stands the key of the role names process %q with epoch %d, want %q with %d", key.Process, key.Epoch, woken.process, woken.epoch)
	}
	r.resumes(under)
	r.pass()
	if got := woken.triesToClaim(soft); got.HolderEpoch != woken.epoch {
		t.Errorf("after the mark the new process hears %+v, want its own epoch %d", got, woken.epoch)
	}

	slept.isForgotten()
	r.resumes(after, slept, runs)
	r.clock.Pass(5 * time.Second)
	comesBack(after)
	comesBack(slept)

	runs.beat()
	if got := runs.next().claim(soft); got.Reason != native.RoleClaimRefusalHeldByOther {
		t.Errorf("beside an old process that runs the new one hears %+v", got)
	}

	rolestoretest.Delete(t, r.admin, marksStore)
	if got := unread.next().triesToClaim(soft); got.Result != native.RoleClaimResultUnavailable {
		t.Errorf("while nobody can read the mark the new process hears %+v", got)
	}
}

func TestASuspendedHolderIsWoken(t *testing.T) {
	t.Parallel()
	t.Run("nothing waits", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.privateProjects("PRIV")
		sender := r.agent("ses_sender").by
		quiet, busy := r.holder("ses_quiet", "author"), r.holder("ses_busy", "planner")
		blind := r.holder("ses_blind", "reviewer")
		r.dispatches("secret", issueEvent(t, "PRIV", "secret"))
		if got := r.send(sender, busy.role, "one", "one"); got.Outcome != rolelease.SendDelivered {
			t.Fatalf("the send hears %+v", got)
		}
		half, ownerless := r.holder("ses_half", "tester"), r.under("", "ses_half", "critic")
		shared, foreign := r.holder("ses_shared", "writer"), r.under("owner-2", "ses_shared", "editor")
		all := []*agent{quiet, busy, blind, half, shared}
		r.suspends(all...)
		r.pass()
		quiet.ownerHears("no mail", nothingWaits)
		blind.ownerHears("mail that the session may not see", nothingWaits)
		busy.ownerHears("mail", mailWaits)
		half.ownerHears("a role that names no owner", noAnswer)
		shared.ownerHears("a role that names another owner", noAnswer)
		if answer, stored := busy.told(); answer != nil {
			if first := busy.lastMail().Time; !answer.Since.Equal(first) {
				t.Errorf("mail waits since %v, and the message was stored at %v", answer.Since, first)
			}
			for _, name := range []string{"ACME", busy.role.Name, "one"} {
				if strings.Contains(string(stored.Data), name) || strings.Contains(stored.Subject, name) {
					t.Errorf("the answer under %s names %s: %s", stored.Subject, name, stored.Data)
				}
			}
		}
		for _, a := range []*agent{ownerless, foreign} {
			if got := a.release(native.RoleReleaseModeRelease); got != native.RoleEndResultDone {
				t.Fatalf("a release hears %s", got)
			}
		}
		r.pass()
		half.ownerHears("each role names the owner", nothingWaits)
		shared.ownerHears("each role names the owner", nothingWaits)

		r.resumes(quiet, busy)
		r.pass()
		for _, a := range []*agent{quiet, busy} {
			if _, stored := a.told(); stored != nil {
				t.Errorf("the mark of %s has ended, and the answer %s is left", a.by.identity, stored.Data)
			}
		}
		lost := roles.Group{Side: service, LeasesLostAt: r.clock.Now().UTC().Truncate(time.Millisecond)}
		r.serve(groupOf(service), lost)
		r.clock.Pass(11 * time.Second)
		r.suspends(quiet)
		r.pass()
		quiet.ownerHears("the leases were lost a moment ago", noAnswer)
		r.clock.Pass(liveWindow)
		r.pass()
		quiet.ownerHears("the leases were lost one live window ago", nothingWaits)
	})
	t.Run("a message waits", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		sender, a := r.agent("ses_sender").by, r.holder("ses_a", "reviewer")
		r.clock.Pass(301 * time.Second)
		r.suspends(a)
		r.pass()
		a.ownerHears("no mail", nothingWaits)
		if got := r.send(r.listener, a.role, "one", "one", r.throughAListener); got.Outcome != rolelease.SendRefused || got.Reason != rolelease.SendHolderLapsed {
			t.Errorf("a daemon that sends through a listener hears %+v", got)
		}
		if got := r.send(sender, a.role, "now or never", "now or never", mode(rolelease.ModeConnectedOnly)); got.Reason != rolelease.SendSessionStopped {
			t.Errorf("a send that needs a running agent hears %+v", got)
		}
		if n := r.inMailbox(); n != 0 {
			t.Errorf("the refused sends leave %d copies", n)
		}
		a.ownerHears("the refused sends", nothingWaits)
		if got := r.send(r.daemon, a.role, "two", "two"); got.Outcome != rolelease.SendStored {
			t.Errorf("a daemon that sends to the service hears %+v", got)
		}
		a.ownerHears("a message", mailWaits)
		told, _ := a.told()
		if told == nil {
			t.Fatal("the owner has no answer")
		}
		if stored := r.clock.of(a.lastMail().Time); !told.Since.Equal(stored) {
			t.Errorf("mail waits since %v, and the message was stored at %v", told.Since, stored)
		}

		r.clock.Pass(time.Hour)
		r.pass()
		r.alarmShows("after an hour", 1)

		r.clock.Pass(72 * time.Hour)
		r.pass()
		if n := r.inMailbox(); n != 0 {
			t.Fatalf("after 73 hours %d copies are left", n)
		}
		readers, err := topology.OwnerReaders("any", owner)
		if err != nil {
			t.Fatal(err)
		}
		js, err := r.admin.JetStream()
		if err != nil {
			t.Fatal(err)
		}
		declared := readers[slices.IndexFunc(readers, func(o topology.OwnerReader) bool { return o.Stream == linksStore })]
		reader, err := js.AddConsumer(declared.Stream, &declared.Consumer.Config)
		if err != nil || reader.NumPending == 0 {
			t.Fatalf("the reader of an owner that starts is %+v (%v)", reader, err)
		}
		pull, err := js.PullSubscribe("", reader.Name, nats.Bind(reader.Stream, reader.Name))
		if err != nil {
			t.Fatal(err)
		}
		answers, err := pull.Fetch(int(reader.NumPending), nats.Context(testwait.Context(t)))
		if err != nil || uint64(len(answers)) != reader.NumPending {
			t.Fatalf("an owner that starts reads %d answers of %d (%v)", len(answers), reader.NumPending, err)
		}
		if got, err := native.DecodeAnswer(answers[len(answers)-1].Data); err != nil || got.ID != a.mark || got.State != mailWaits || !got.Since.Equal(told.Since) {
			t.Errorf("an owner that starts reads %+v (%v), want mail since %v", got, err, told.Since)
		}
	})
	t.Run("the alarm counts only mail that the agent may read", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.privateProjects("PRIV")
		a := r.holder("ses_a", "reviewer")
		r.suspends(a)
		r.sent(r.dispatch, "of no known project", func(ask *native.RoleSendRequest) {
			ask.Envelope = append(bytes.TrimSuffix(ask.Envelope, []byte("}")), `,"role":"ACME.reviewer","role":"PRIV.reviewer"}`...)
		})
		r.clock.Pass(time.Hour)
		r.dispatches("hidden", issueEvent(t, "PRIV", "secret"))
		r.clock.Pass(time.Hour)
		r.pass()
		if n := r.inMailbox(); n != 2 {
			t.Fatalf("the mailbox holds %d copies, want the 2 that the agent may not read", n)
		}
		r.alarmShows("mail that the agent may not read", 0)

		r.dispatches("readable", issueEvent(t, "CORE", "public"))
		r.clock.Pass(time.Hour)
		r.pass()
		r.alarmShows("a readable message behind it", 1)

		rolestoretest.Drop(t, r.admin, bus.PrivateProjectsBucket, bus.PrivateProjectsSyncedKey)
		r.forgetProjects()
		r.clock.Pass(time.Hour)
		r.pass()
		r.alarmShows("nobody can say that the hidden message is private", 3)
	})
	t.Run("nobody can read its mark", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		sender, a := r.agent("ses_sender").by, r.holder("ses_a", "reviewer")
		wakes := func(when string, want int) {
			t.Helper()
			if n := r.wakes(a.role); n != want {
				t.Errorf("%s: the role has %d stored wakes, want %d", when, n, want)
			}
		}
		r.suspends(a)
		r.clock.Pass(301 * time.Second)
		r.send(sender, a.role, "one", "one")
		r.pass()
		wakes("its mark stands", 0)
		r.spoilsMark(a)
		r.send(sender, a.role, "two", "two")
		wakes("a message comes while its mark cannot be read", 1)
		r.lose(marksStore)
		r.pass()
		wakes("the marks are lost, and a pass finds the first message", 2)
	})
	t.Run("its mark is spoiled", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		sender, a, beside := r.agent("ses_sender").by, r.holder("ses_a", "reviewer"), r.holder("ses_b", "planner")
		r.suspends(a, beside)
		r.pass()
		a.ownerHears("both marks stand", nothingWaits)
		beside.ownerHears("both marks stand", nothingWaits)
		notWhole := func(when string) {
			t.Helper()
			for _, p := range r.replicas {
				if err := p.engine.Pass(testwait.Context(t)); err == nil {
					t.Errorf("%s: a pass is whole", when)
				}
			}
		}
		r.clock.Pass(301 * time.Second)
		spoiledAt := r.clock.Now().Truncate(time.Millisecond)
		r.spoilsMark(a)
		notWhole("a mark is spoiled")
		if told, _ := a.told(); told == nil || told.State != mailWaits || told.Since.Before(spoiledAt) {
			t.Errorf("the owner of the spoiled mark hears %+v, want mail since %v or later", told, spoiledAt)
		}
		beside.ownerHears("the mark of another session is spoiled", nothingWaits)
		a.nobodyKnows("its mark is spoiled", r.agent("ses_other"))

		rolestoretest.Delete(t, r.admin, marksStore)
		notWhole("the store of marks does not answer")
		beside.ownerHears("the store of marks does not answer", nothingWaits)
		r.send(sender, beside.role, "one", "one")
		beside.ownerHears("the store of marks does not answer, and a message comes", mailWaits)
	})
	t.Run("a message is stored after the answer", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		sender, a := r.agent("ses_sender").by, r.holder("ses_a", "reviewer")
		reached, release := make(chan struct{}, 1), make(chan struct{})
		slow := r.replica(func(stores roleservice.Stores) roleservice.Stores {
			stores.Mail = holdsBack{stores.Mail, reached, release}
			return stores
		})
		r.onlyThrough(slow, func() {
			sent := make(chan native.RoleSendAnswer, 1)
			ask := r.request(sender, a.role, "one", "one")
			go func() { sent <- r.triesToSend(sender, ask) }()
			testwait.Receive(t, "the store of the message", reached)
			r.suspends(a)
			if err := r.replicas[0].engine.Pass(testwait.Context(t)); err != nil {
				t.Fatal(err)
			}
			a.ownerHears("the message is not stored yet", nothingWaits)
			close(release)
			answer := testwait.Until(t, "the owner hears of the message", func() (*nats.RawStreamMsg, bool) {
				answer, stored := a.told()
				return stored, answer != nil && answer.State == mailWaits
			})
			message := a.lastMail()
			if took := answer.Time.Sub(message.Time); took > 2*time.Second {
				t.Errorf("the owner hears of the message %v after it was stored", took)
			}
			if got := testwait.Receive(t, "the answer of the send", sent); got.Outcome != rolelease.SendStored && got.Outcome != rolelease.SendDelivered {
				t.Errorf("the send hears %+v", got)
			}
		})
	})
	t.Run("a doubt about the mail wakes each suspended agent", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		told, fresh := r.holder("ses_told", "reviewer"), r.holder("ses_fresh", "author")
		now := func() time.Time { return r.clock.Now().UTC().Truncate(time.Millisecond) }
		for _, doubt := range []struct {
			what  string
			group func() roles.Group
		}{
			{"a group leaves the service's side", func() roles.Group { return groupOf(listener) }},
			{"a way back starts", func() roles.Group { return roles.Group{Side: service, StartedAt: now()} }},
			{"the mail was restored", func() roles.Group { return roles.Group{Side: service, RestoredAt: now()} }},
			{"the leases and the links are lost together", func() roles.Group {
				r.lose("KV_" + bus.RoleLeasesBucket)
				r.lose(linksStore)
				return roles.Group{Side: service, LeasesLostAt: now(), RestoredAt: now()}
			}},
		} {
			r.suspends(told)
			r.pass()
			told.ownerHears("before "+doubt.what, nothingWaits)
			r.suspends(fresh)
			r.serve(groupOf(service), doubt.group())
			r.clock.Pass(11 * time.Second)
			r.awaitWholePass()
			told.ownerHears(doubt.what, mailWaits)
			fresh.ownerHears(doubt.what, mailWaits)
			r.serve(groupOf(service), groupOf(service))
			r.clock.Pass(11 * time.Second)
			r.resumes(told, fresh)
			r.awaitWholePass()
			r.answersAreGone("after "+doubt.what, told, fresh)
		}
	})
}

// Each of 1,000 messages meets the answer that nothing waits. The two times are those of the servers.
func TestASuspendedHolderIsWokenWithinTwoSeconds(t *testing.T) {
	t.Parallel()
	const agents, rounds = 100, 10
	r := newRig(t)
	sender := r.agent("ses_sender").by
	atOnce := func(do func(i int)) {
		var all sync.WaitGroup
		for worker := range 10 {
			all.Go(func() {
				for i := worker; i < agents; i += 10 {
					do(i)
				}
			})
		}
		all.Wait()
	}
	holders := make([]*agent, agents)
	for i := range holders {
		holders[i] = r.agent(fmt.Sprintf("ses_%d", i))
		holders[i].role.Name = fmt.Sprintf("worker-%d", i)
	}
	atOnce(func(i int) { holders[i].holds() })
	var took []time.Duration
	var mu sync.Mutex
	for round := range rounds {
		atOnce(func(i int) { r.suspends(holders[i]) })
		if err := r.replicas[round%2].engine.Pass(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
		atOnce(func(i int) {
			a := holders[i]
			a.ownerHears("before the message", nothingWaits)
			text := fmt.Sprintf("%d of %d", round, i)
			r.send(sender, a.role, text, text)
			stored := testwait.Until(t, "the owner hears of "+text, func() (*nats.RawStreamMsg, bool) {
				answer, stored := a.told()
				return stored, answer != nil && answer.State == mailWaits
			})
			message := a.lastMail()
			mu.Lock()
			took = append(took, stored.Time.Sub(message.Time))
			mu.Unlock()
			a.handles()
			r.resumes(a)
		})
		if err := r.replicas[round%2].engine.Pass(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
		if t.Failed() {
			return
		}
	}
	slices.Sort(took)
	p99 := took[len(took)*99/100-1]
	t.Logf("%d messages: the owner hears after %v in the middle, %v at p99, %v at most", len(took), took[len(took)/2], p99, took[len(took)-1])
	if len(took) != agents*rounds || p99 > 2*time.Second {
		t.Errorf("p99 of %d messages is %v", len(took), p99)
	}
}
