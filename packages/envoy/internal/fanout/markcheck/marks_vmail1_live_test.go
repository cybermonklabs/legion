//go:build natslive

package markcheck

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/alertrules"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// beta is the topic the session in no project follows: mail of no project, which a context of no
// project takes.
const beta = "notifications.team.beta"

// mailed is one of case (1)'s marked sessions: its two contexts, the topics they follow, how a
// sender stores the session a message, and the sources of the messages stored so far.
type mailed struct {
	sid      string
	contexts []*fanouttest.HeadContext
	topics   []string
	send     func(ctx context.Context, data []byte) (uint64, error)
	sources  []uint64
}

// mail stores the session one more message and waits until each context's mailbox holds its copy.
func (m *mailed) mail(t *testing.T, r *Rig, what string) uint64 {
	t.Helper()
	seq, err := m.send(testnats.Context(t), []byte(`{"test":"`+what+`"}`))
	if err != nil {
		t.Fatalf("store %s of %s: %v", what, m.sid, err)
	}
	m.sources = append(m.sources, seq)
	want := []string{native.MarkerRegistration}
	for _, source := range m.sources {
		want = append(want, CopyOf(source))
	}
	for _, c := range m.contexts {
		r.AwaitItems(t, what, c, want...)
	}
	return seq
}

// marks-v-mail (1): with copies waiting in both contexts, let the owner mark the session; store more
// mail and stop the owner; keep the session without presence past the longest of the presence key's
// age, the reap interval, the alert's hour and two re-wake intervals; start the owner before
// ENVOY_NOTIFICATIONS' age has passed since the first unhandled copy was stored; then let the owner
// resume the session. The same for a session in no project; and mark a session whose owner runs,
// reads every wake and never resumes its agent, and send it a message.
func TestMarksVMail1(t *testing.T) {
	t.Parallel()
	const second = "never-resumes"
	r := StartRig(t, RigOptions{Owners: []string{second}})
	var keepCopies atomic.Bool
	opts := r.FanoutOptions("fanout-a")
	opts.LagReadHooks.KeepCopies = func(uint32) bool { return keepCopies.Load() }
	f := r.StartFanout(t, 0, opts)
	r.AwaitMarksOn(t, f)
	s := r.Settings
	alert := unhandledHour(t, s)

	// The session's stand-in writes its position past its registration marker, as a library that read
	// it does, so the owner freezes the agent whatever the answer names for a context with no copy
	// below the mark.
	const never = "ses_never_resumed"
	neverCtx := r.Heads.ContextOf(never, native.NewContextAuthority(native.ProjectScopePerson, false, []string{Project}, second, 1))
	neverCtx.Register()
	r.AwaitItems(t, "the registration", neverCtx, native.MarkerRegistration)
	r.Handle(t, neverCtx, r.Mailbox(t, neverCtx)[0])
	neverOwner := fanouttest.NewOwner(t, r.Rig, 1, fanouttest.OwnerOptions{Token: second, NeverResume: true})
	if answer, err := neverOwner.Suspend(testnats.Context(t), never, 1, 1); err != nil || answer.Applied == nil {
		t.Fatalf("the never-resuming owner's mark of %s is answered %+v, %v; want applied", never, answer, err)
	}

	inProject := &mailed{sid: "ses_project", send: func(ctx context.Context, data []byte) (uint64, error) {
		return r.Senders.Daemon(ctx, "ses_project", data)
	}}
	inProject.contexts = []*fanouttest.HeadContext{r.Context(inProject.sid, 1, 1), r.Context(inProject.sid, 2, 1)}
	noProject := &mailed{sid: "ses_no_project", topics: []string{beta}, send: func(ctx context.Context, data []byte) (uint64, error) {
		return r.Senders.Topic(ctx, beta, data)
	}}
	for _, scope := range []string{native.ProjectScopePerson, native.ProjectScopeConsented} {
		noProject.contexts = append(noProject.contexts, r.Heads.ContextOf(noProject.sid, native.NewContextAuthority(scope, false, nil, nativeaccounts.RigOwner, 1)))
	}
	sessions := []*mailed{inProject, noProject}
	presentAt := time.Now()
	for _, m := range sessions {
		for _, c := range m.contexts {
			c.Register(m.topics...)
		}
		fanouttest.PutPresence(t, r.Ops, m.sid, "instance-a")
		for _, c := range m.contexts {
			r.AwaitItems(t, "the registration", c, native.MarkerRegistration)
		}
		m.mail(t, r, "waiting 1")
	}
	// A commit keeps only each context's last copy at or below its checkpoint, so partition 0 keeps
	// every copy it stored (scan.MarksHooks.KeepCopies) from a checkpoint past the first waiting
	// copies until every owner's freeze: each answer is made while both copies below P stand, and
	// must name the second.
	firsts := max(inProject.sources[0], noProject.sources[0])
	testwait.Until(t, "partition 0's checkpoint to pass the first waiting copies' sources, at "+strconv.FormatUint(firsts, 10), func() (uint64, bool) {
		at := r.Checkpoint(t, 0)
		return at, at >= firsts
	})
	keepCopies.Store(true)
	for _, m := range sessions {
		seq, err := m.send(testnats.Context(t), []byte(`{"test":"waiting 2"}`))
		if err != nil {
			t.Fatalf("store waiting 2 of %s: %v", m.sid, err)
		}
		m.sources = append(m.sources, seq)
	}

	type suspended struct {
		answer native.MarkAnswer
		err    error
	}
	done := map[string]chan suspended{}
	for _, m := range sessions {
		done[m.sid] = make(chan suspended, 1)
		go func() {
			answer, err := r.Owner.Suspend(testnats.Context(t), m.sid, 1, 1)
			done[m.sid] <- suspended{answer, err}
		}()
	}
	for _, m := range sessions {
		want := []string{native.MarkerRegistration}
		for _, source := range m.sources {
			want = append(want, CopyOf(source))
		}
		for _, c := range m.contexts {
			r.AwaitItems(t, "waiting 2", c, want...)
		}
	}
	for _, m := range sessions {
		for _, c := range m.contexts {
			waiting := r.Copies(t, c)
			if len(waiting) != len(m.sources) {
				t.Fatalf("%s's context %s holds %d copies when its session handles them, want the %d waiting: a copy aged out first", m.sid, c.Ctx, len(waiting), len(m.sources))
			}
			for _, msg := range waiting {
				if r.Owner.Agent(m.sid) == fanouttest.AgentFrozen {
					t.Fatalf("the owner froze %s's agent while the copy at %d in its context %s was unhandled", m.sid, msg.Sequence, c.Ctx)
				}
				r.Handle(t, c, msg)
				time.Sleep(250 * time.Millisecond)
			}
		}
	}
	for _, m := range sessions {
		got, ok := testwait.Within(done[m.sid], freezeWithin)
		if !ok {
			t.Fatalf("the owner's suspend of %s did not freeze its agent within %s of the last handled copy; %s", m.sid, freezeWithin, answersReport(t, r, nativeaccounts.RigOwner, m))
		}
		if got.err != nil || got.answer.Applied == nil || r.Owner.Agent(m.sid) != fanouttest.AgentFrozen {
			t.Fatalf("the owner's suspend of %s ended with %+v, %v and its agent %s; want applied and frozen", m.sid, got.answer, got.err, r.Owner.Agent(m.sid))
		}
		requireAppliedPositions(t, r, nativeaccounts.RigOwner, m)
	}
	keepCopies.Store(false)

	var firstUnhandled time.Time
	for _, m := range sessions {
		m.mail(t, r, "unhandled")
		if at := r.Copies(t, m.contexts[0])[len(m.sources)-1].Time; firstUnhandled.IsZero() || at.Before(firstUnhandled) {
			firstUnhandled = at
		}
	}
	r.Owner.Stop()
	stoppedAt := time.Now()

	longest := max(s.PresenceAge, s.HandBackReap, s.UnhandledAlert, 2*s.ReWake)
	keptUntil := presentAt.Add(s.PresenceAge + longest)
	var oldest float64
	var scraped time.Time
	testwait.Until(t, "the stopped owner's sessions to stay without presence past "+longest.String()+" after their presence lapsed", func() (string, bool) {
		if time.Since(scraped) >= time.Second {
			oldest, scraped = max(oldest, f.Scrape(t)[service.CopyUnhandledAgeSeries]), time.Now()
		}
		left := time.Until(keptUntil)
		return "the oldest unhandled copy's age reached " + strconv.FormatFloat(oldest, 'f', 1, 64) + " s with " + left.String() + " left", left <= 0
	})
	if oldest <= alert {
		t.Errorf("while the owner was stopped, %s reached %.1f s, want above the alert's %.0f s, where envoy_marks_copy_unhandled_hour fires", service.CopyUnhandledAgeSeries, oldest, alert)
	}
	for _, m := range sessions {
		for _, c := range m.contexts {
			if value, kept := r.Kept(t, c); !kept {
				t.Errorf("%s's context %s, without presence past fan-out's absence bound while marked, has the value %+v; want it kept registered", m.sid, c.Ctx, value)
			}
		}
		if requests := r.RetirementRequests(t, m.sid); len(requests) > 0 {
			t.Errorf("fan-out requested the retirement of %s's contexts %+v while its mark stood, without presence past the absence bound; want them kept", m.sid, requests)
		}
		requireRewakes(t, r.WakesOf(t, nativeaccounts.RigOwner, m.sid), stoppedAt, time.Now(), s.ReWake, m.sid)
	}

	neverMail, err := r.Senders.Daemon(testnats.Context(t), never, []byte(`{"test":"never resumed"}`))
	if err != nil {
		t.Fatalf("store the never-resumed session's message: %v", err)
	}
	r.AwaitItems(t, "the never-resumed session's message", neverCtx, native.MarkerRegistration, CopyOf(neverMail))

	if since := time.Since(firstUnhandled); since >= s.NotificationsAge {
		t.Fatalf("the owner starts %s after the first unhandled copy was stored, not within ENVOY_NOTIFICATIONS' age %s", since, s.NotificationsAge)
	}
	owner := fanouttest.NewOwner(t, r.Rig, 1, fanouttest.OwnerOptions{})
	for _, m := range sessions {
		testwait.Until(t, "the started owner to find a stored wake of "+m.sid, func() (int, bool) {
			n := owner.Wakes(m.sid)
			return n, n > 0
		})
		if _, err := owner.End(testnats.Context(t), m.sid, native.MarkEndCaseA, 1, 1); err != nil {
			t.Fatalf("the started owner's end of %s's mark: %v", m.sid, err)
		}
		testwait.Until(t, "the owner's end of "+m.sid+"'s mark to take effect", func() (native.MarkRecord, bool) {
			rec, ok := r.Record(t, m.sid)
			return rec, ok && rec.Ended != nil
		})
		for _, c := range m.contexts {
			copies := r.Copies(t, c)
			var sources []uint64
			for _, msg := range copies {
				source, _ := strconv.ParseUint(natsgo.Header(msg.Header).Get(native.HeaderSourceSeq), 10, 64)
				sources = append(sources, source)
			}
			if !slices.Equal(sources, m.sources) {
				t.Fatalf("the resumed %s's context %s holds the copies of %v, want each source's copy once, in order: %v", m.sid, c.Ctx, sources, m.sources)
			}
			for _, msg := range copies {
				if msg.Sequence > r.HandledBy(c, time.Now()) {
					r.Handle(t, c, msg)
				}
			}
		}
	}

	neverStored := r.Copies(t, neverCtx)[0].Time
	testwait.Until(t, "the never-resumed session's owner to read a wake of it", func() (int, bool) {
		n := neverOwner.Wakes(never)
		return n, n > 0
	})
	lane := r.Lane(t, second)
	neverOwner.AwaitRead(t, lane[len(lane)-1].Seq)
	if got := neverOwner.Agent(never); got != fanouttest.AgentFrozen {
		t.Fatalf("the owner that never resumes holds %s's agent %s, want frozen", never, got)
	}
	testwait.Until(t, "the alert to fire for the owner that reads every wake and never resumes", func() (float64, bool) {
		waited := time.Since(neverStored).Seconds()
		if waited <= alert {
			return 0, false
		}
		age := f.Scrape(t)[service.CopyUnhandledAgeSeries]
		return age, age > alert && age <= waited+1
	})
}

// unhandledHour is the threshold of envoy_marks_copy_unhandled_hour in seconds, read from the alert
// rules file through alertrules, as the deployment's alert policies read it, and shortened as the
// checks shorten the alert's hour: its production value times UnhandledAlert over an hour.
func unhandledHour(t *testing.T, s fanouttest.MarkSettings) float64 {
	t.Helper()
	const name = "envoy_marks_copy_unhandled_hour"
	file, err := alertrules.Load(filepath.Join("..", "..", "..", "alerts", "delivery.rules.yaml"))
	if err != nil {
		t.Fatalf("load the alert rules: %v", err)
	}
	for _, rule := range file.Rules {
		if rule.Name != name {
			continue
		}
		seconds, ok := rule.Params["seconds"]
		if !ok || !strings.HasPrefix(rule.Expr, "max("+service.CopyUnhandledAgeSeries) || !strings.Contains(rule.Expr, ") > ${seconds}") {
			t.Fatalf("the rule %s is %q with the parameters %+v, want it to fire where max(%s) passes its seconds", name, rule.Expr, rule.Params, service.CopyUnhandledAgeSeries)
		}
		return seconds.Value * s.UnhandledAlert.Seconds() / time.Hour.Seconds()
	}
	t.Fatalf("the alert rules hold no rule %s", name)
	return 0
}

// freezeWithin bounds the owner's freeze once its session handled every copy: the owner asks again
// at once after each applied answer with a copy unhandled, so the answer to its next mark shows
// every copy handled, and each answer takes fan-out a decision and its reads.
const freezeWithin = 2 * time.Minute

// answersReport tells each answer on owner's lane to m's marks, with the mark's P and each context's
// last copy below P and handled position, beside what m's session wrote of each context's position
// and the copies its mailbox holds.
func answersReport(t *testing.T, r *Rig, owner string, m *mailed) string {
	t.Helper()
	sources := r.MarkSources(t, owner, m.sid)
	var b strings.Builder
	b.WriteString("the answers on " + owner + "'s lane:")
	for _, a := range r.AnswersOf(t, owner, m.sid) {
		fmt.Fprintf(&b, "\n  at %d (%s), to the mark at %d under %s:", a.Seq, a.Time.Format(time.RFC3339Nano), sources[a.Echo.PublicationID], a.Echo.PublicationID)
		if a.Applied == nil {
			fmt.Fprintf(&b, " %+v", a.MarkAnswer)
			continue
		}
		for _, c := range a.Applied.Contexts {
			fmt.Fprintf(&b, " %s last_below_p %d handled %d;", c.Context, c.LastBelowP, c.Handled)
		}
	}
	fmt.Fprintf(&b, "\nthe marks of %s by publication id: %v", m.sid, sources)
	for _, c := range m.contexts {
		var seqs []uint64
		for _, msg := range r.Copies(t, c) {
			seqs = append(seqs, msg.Sequence)
		}
		fmt.Fprintf(&b, "\n%s: copies at %v, its session wrote handled through %d", c.Ctx, seqs, r.HandledBy(c, time.Now()))
	}
	return b.String()
}

// requireAppliedPositions checks each applied answer on owner's lane to m's marks: for each of m's
// contexts, the last copy below the mark's P that its mailbox holds, and a handled position no
// higher than the one the session had begun writing when the answer was stored.
func requireAppliedPositions(t *testing.T, r *Rig, owner string, m *mailed) {
	t.Helper()
	sources := r.MarkSources(t, owner, m.sid)
	answers := r.AnswersOf(t, owner, m.sid)
	if len(answers) == 0 {
		t.Fatalf("the owner's lane holds no answer to a mark of %s", m.sid)
	}
	for _, a := range answers {
		if a.Applied == nil {
			t.Fatalf("the mark of %s under %s is answered %+v, want applied", m.sid, a.Echo.PublicationID, a.MarkAnswer)
		}
		p, ok := sources[a.Echo.PublicationID]
		if !ok {
			t.Fatalf("the answer at %d names the publication id %s, which no mark of %s holds", a.Seq, a.Echo.PublicationID, m.sid)
		}
		got := map[string]native.MarkAppliedContext{}
		for _, c := range a.Applied.Contexts {
			got[c.Context] = c
		}
		if len(got) != len(m.contexts) {
			t.Fatalf("the applied answer at %d to %s's mark at %d names the contexts %+v, want %d", a.Seq, m.sid, p, a.Applied.Contexts, len(m.contexts))
		}
		for _, c := range m.contexts {
			var below uint64
			for _, msg := range r.Copies(t, c) {
				if source, _ := strconv.ParseUint(natsgo.Header(msg.Header).Get(native.HeaderSourceSeq), 10, 64); source < p {
					below = msg.Sequence
				}
			}
			named := got[c.Ctx]
			if named.LastBelowP != below {
				t.Errorf("the applied answer at %d to %s's mark at %d names %d as %s's last copy below the mark, want %d", a.Seq, m.sid, p, named.LastBelowP, c.Ctx, below)
			}
			if wrote := r.HandledBy(c, a.Time); named.Handled > wrote {
				t.Errorf("the applied answer at %d to %s's mark at %d names %s handled through %d, ahead of the %d its session had written", a.Seq, m.sid, p, c.Ctx, named.Handled, wrote)
			}
		}
	}
}

// requireRewakes checks that a wake of sid was stored in each whole re-wake interval between from
// and to: fan-out stores the wake again within each.
func requireRewakes(t *testing.T, wakes []time.Time, from, to time.Time, every time.Duration, sid string) {
	t.Helper()
	interval := func(at time.Time) int64 { return at.UnixNano() / int64(every) }
	for k := interval(from) + 1; k < interval(to); k++ {
		if !slices.ContainsFunc(wakes, func(at time.Time) bool { return interval(at) == k }) {
			t.Errorf("the owner's lane holds the wakes %v of %s, none in the re-wake interval from %s", wakes, sid, time.Unix(0, k*int64(every)).UTC().Format(time.RFC3339))
		}
	}
}
