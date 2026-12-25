//go:build natslive

package markcheck

import (
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// guardProbe is the start guard's probe, fan-out's leader STREAM.INFO of KV_envoy_session_marks,
// which only the mark rows import.
const guardProbe = "$JS.API.STREAM.INFO.KV_" + native.MarksBucket

// answerBound bounds the wait for a mark's answer that comes at once: refused: off is answered
// ahead of every hold.
const answerBound = time.Minute

func requireNoOffGuardProbe(t *testing.T) {
	t.Helper()
	stacks := make([]byte, 1<<20)
	for until := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		n := runtime.Stack(stacks, true)
		if n == len(stacks) {
			t.Fatal("the off-phase guard observation filled its stack buffer; no complete observation")
		}
		for _, stack := range strings.Split(string(stacks[:n]), "\n\n") {
			if strings.Contains(stack, "github.com/sjawhar/envoy/internal/fanout/store.(*StartGuard).Run(") &&
				strings.Contains(stack, "github.com/sjawhar/envoy/internal/bus.(*Client).StreamStatus(") {
				t.Errorf("with ENVOY_FANOUT_MARKS off the start guard sent its probe: its Run and StreamStatus share the blocked stack:\n%s", stack)
				return
			}
		}
		if time.Now().After(until) {
			return
		}
	}
}

// guardScraper scrapes envoy_marks_start_guard_failing from the replica it watches once a second.
type guardScraper struct {
	mu      sync.Mutex
	f       *Fanout
	samples []Sample
	stop    chan struct{}
	done    chan struct{}
}

// startGuardScraper scrapes f until the case stops it or ends.
func startGuardScraper(t *testing.T, f *Fanout) *guardScraper {
	s := &guardScraper{f: f, stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(s.done)
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			s.scrape()
			select {
			case <-s.stop:
				return
			case <-tick.C:
			}
		}
	}()
	t.Cleanup(s.halt)
	return s
}

func (s *guardScraper) scrape() {
	s.mu.Lock()
	f := s.f
	s.mu.Unlock()
	values, err := f.scrapeValues()
	if err != nil {
		return
	}
	at := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for series, v := range values {
		if series == service.StartGuardFailingSeries || strings.HasPrefix(series, service.StartGuardFailingSeries+"{") {
			s.samples = append(s.samples, Sample{Series: series, At: at, Value: v})
		}
	}
}

// watch moves the scraper to f, a replica that took the place of the one it watched.
func (s *guardScraper) watch(f *Fanout) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.f = f
}

func (s *guardScraper) halt() {
	select {
	case <-s.stop:
	default:
		close(s.stop)
	}
	<-s.done
}

// between are the samples scraped from from up to to.
func (s *guardScraper) between(from, to time.Time) []Sample {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Sample
	for _, sample := range s.samples {
		if !sample.At.Before(from) && sample.At.Before(to) {
			out = append(out, sample)
		}
	}
	return out
}

// answeredWithin waits up to answerBound for owner's answer to sid's mark under id on its lane.
func answeredWithin(t *testing.T, r *Rig, what, owner, sid, id string) LaneAnswer {
	t.Helper()
	for until := time.Now().Add(answerBound); ; time.Sleep(100 * time.Millisecond) {
		for _, a := range r.AnswersOf(t, owner, sid) {
			if a.Echo.PublicationID == id {
				return a
			}
		}
		if time.Now().After(until) {
			t.Fatalf("%s: %s's lane holds no answer to the mark %s of %s within %s", what, owner, id, sid, answerBound)
		}
	}
}

// requireRefusedOff fails the test unless a is refused: off and sid holds no record.
func requireRefusedOff(t *testing.T, r *Rig, what, sid string, a LaneAnswer) {
	t.Helper()
	if a.Refused == nil || a.Refused.Reason != native.MarkRefusalOff {
		t.Errorf("%s: the mark of %s is answered %+v, want refused: %s", what, sid, a.MarkAnswer, native.MarkRefusalOff)
	}
	if rec, ok := r.Record(t, sid); ok {
		t.Errorf("%s: %s holds the record %+v, want none: a refused mark applies nothing", what, sid, rec)
	}
}

// ownerMark publishes owner's mark of sid at n of binding from o's connection under a fresh
// publication id, and answers the id.
func ownerMark(t *testing.T, o *fanouttest.Owner, owner, sid string, binding, n uint64) string {
	t.Helper()
	id := freshID(t)
	body, err := native.EncodeMarkSource(native.MarkSource{Owner: owner, Session: sid, PublicationID: id, Actor: fanouttest.OwnerActor, N: n, BindingGeneration: binding})
	if err != nil {
		t.Fatalf("encode %s's mark of %s: %v", owner, sid, err)
	}
	subject, err := native.MarkSubject(owner, sid)
	if err != nil {
		t.Fatalf("the mark subject of %s: %v", sid, err)
	}
	js, err := jetstream.New(o.Conn())
	if err != nil {
		t.Fatalf("open %s's JetStream: %v", owner, err)
	}
	if _, err := js.PublishMsg(testnats.Context(t), &natsgo.Msg{Subject: subject, Header: natsgo.Header{jetstream.MsgIDHeader: []string{id}}, Data: body}); err != nil {
		t.Fatalf("store %s's mark of %s: %v", owner, sid, err)
	}
	return id
}

// marks-v-mail (10): with fan-out's grant lacking only its import of
// $JS.API.STREAM.INFO.KV_envoy_session_marks, while its context head read, the owner stand-in's mark
// publish and fan-out's owner-lane publish stay granted, keep ENVOY_FANOUT_MARKS off for more than
// the guard rule's for and mark a session; turn it on, so the start guard's leader STREAM.INFO of
// KV_envoy_session_marks is refused, mark again, and keep that import withheld for more than the
// rule's for; grant that import, and mark again once one minute has passed and marks-reconciled
// names the current identities; the rig's marks-on object exists throughout. Then let a second
// owner, whose token is not in ENVOY_FANOUT_OWNER_LANES, mark, through an account of its own that
// imports its mark subject, a session whose live contexts all name that second owner; then the same
// while the reconcile's gate holds after a new identity of envoy_session_marks. Pass: the first two
// marks are answered refused: off and apply nothing, while the setting is off the start guard's
// series reads 0 and its rule stays quiet, once the setting is on the series reads 1 with its last
// answer while the probe is refused and its rule fires after its for, and the third mark is
// applied, and the second owner's mark is answered refused: off and applies nothing, also while
// the gate holds.
func TestMarksVMail10(t *testing.T) {
	t.Parallel()
	const undeclared, sid, other = "undeclared", "ses_guarded", "ses_undeclared_owner"
	r := StartRig(t, RigOptions{Owners: []string{undeclared}})
	rule := vcopyRule(t, "envoy_marks_guard_failing")
	hold := r.AtScale(t, 5*time.Minute)
	declared := func(opts service.Options) service.Options {
		opts.Settings.OwnerLanes = slices.DeleteFunc(slices.Clone(opts.Settings.OwnerLanes), func(o string) bool { return o == undeclared })
		return opts
	}
	var withheld *testnats.ReplacedAnswers
	withhold := func(p *testnats.Proxy) { withheld = p.RefuseRequests(guardProbe, "") }

	offOpts := declared(r.FanoutOptions("fanout-off"))
	offOpts.Settings.Marks = false
	var offProbe *testnats.Withheld
	off := r.StartFanout(t, 0, offOpts, func(p *testnats.Proxy) { offProbe = p.Withhold(guardProbe, "") })
	defer offProbe.Release()
	awaitOwns(t, r, off)
	requireNoOffGuardProbe(t)
	withheld = off.Proxy.RefuseRequests(guardProbe, "")
	offProbe.Release()
	scraper := startGuardScraper(t, off)
	c := r.Context(sid, 1, 1)
	c.Register()
	r.AwaitItems(t, "the registration", c, native.MarkerRegistration)

	offAt := time.Now()
	id, _ := r.Mark(t, sid, 1, 1)
	requireRefusedOff(t, r, "with ENVOY_FANOUT_MARKS off", sid, answeredWithin(t, r, "with ENVOY_FANOUT_MARKS off", nativeaccounts.RigOwner, sid, id))
	testwait.Span(t, time.Until(offAt.Add(hold+guardSlack)), "the setting stays off past the guard rule's for")
	offSamples := scraper.between(offAt, time.Now())
	for _, s := range offSamples {
		if s.Value != 0 {
			t.Errorf("with ENVOY_FANOUT_MARKS off, %s read %v at %s, want 0", s.Series, s.Value, s.At.Format(time.RFC3339))
			break
		}
	}
	if len(offSamples) == 0 {
		t.Fatalf("no sample of %s was scraped while the setting was off", service.StartGuardFailingSeries)
	}
	if fired := vcopyJudge(t, rule, hold, offSamples); fired {
		t.Errorf("with ENVOY_FANOUT_MARKS off for %s, %s fires, want it quiet", time.Since(offAt), rule.Name)
	}

	off.Stop(t)
	on := r.StartFanout(t, 0, declared(r.FanoutOptions("fanout-on")), withhold)
	scraper.watch(on)
	onAt := time.Now()
	testwait.Until(t, "the start guard's probe, refused", func() (int, bool) {
		n := withheld.Requests()
		return n, n >= 1
	})
	id, _ = r.Mark(t, sid, 1, 2)
	requireRefusedOff(t, r, "while the start guard's probe is refused", sid, answeredWithin(t, r, "while the start guard's probe is refused", nativeaccounts.RigOwner, sid, id))
	refusing := fmt.Sprintf("%s{last_answer=%q}", service.StartGuardFailingSeries, scan.GuardRefused)
	testwait.Until(t, refusing+" to read 1", func() (map[string]float64, bool) {
		values := on.Scrape(t)
		return values, values[refusing] == 1
	})
	testwait.Span(t, time.Until(onAt.Add(hold-guardSlack)), "the probe stays refused short of the guard rule's for")
	if fired := vcopyJudge(t, rule, hold, scraper.between(offAt, time.Now())); fired {
		t.Errorf("%s fires %s after the setting went on, before its for %s", rule.Name, time.Since(onAt), hold)
	}
	testwait.Span(t, time.Until(onAt.Add(hold+guardSlack)), "the probe stays refused past the guard rule's for")
	if fired := vcopyJudge(t, rule, hold, scraper.between(offAt, time.Now())); !fired {
		t.Errorf("%s is quiet %s after the setting went on with the probe refused throughout, want it firing past its for %s", rule.Name, time.Since(onAt), hold)
	}
	if rec, ok := r.Record(t, sid); ok {
		t.Errorf("while the probe was refused %s came to hold the record %+v, want none", sid, rec)
	}

	withheld.Release()
	granted := time.Now()
	r.AwaitMarksOn(t, on)
	testwait.Span(t, time.Until(granted.Add(time.Minute)), "the third mark comes once one minute has passed since the grant")
	if values := on.Scrape(t); values[refusing] != 0 {
		t.Errorf("once the import is granted %s reads %v, want 0", refusing, values[refusing])
	}
	id, _ = r.Mark(t, sid, 1, 3)
	if answer := r.AwaitAnswer(t, sid, id); answer.Applied == nil {
		t.Fatalf("the third mark of %s is answered %+v, want applied", sid, answer.MarkAnswer)
	}

	otherCtx := r.Heads.ContextOf(other, native.NewContextAuthority(native.ProjectScopePerson, false, []string{Project}, undeclared, 1))
	otherCtx.Register()
	r.AwaitItems(t, "the registration", otherCtx, native.MarkerRegistration)
	owner := fanouttest.NewOwner(t, r.Rig, 1, fanouttest.OwnerOptions{Token: undeclared})
	id = ownerMark(t, owner, undeclared, other, 1, 1)
	requireRefusedOff(t, r, "the mark of an owner ENVOY_FANOUT_OWNER_LANES does not name", other, answeredWithin(t, r, "the undeclared owner's mark", undeclared, other, id))

	on.Stop(t)
	fanouttest.RestoreMarks(t, r.Ops, fanouttest.SnapshotBucket(t, r.Ops, native.MarksBucket), fanouttest.RestoreMarksOptions{})
	reached, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	var reachedOnce sync.Once
	held := declared(r.HookedFanoutOptions("fanout-held", CopyHooks{Marks: scan.MarksHooks{BeforeMarkcopyListing: func() {
		reachedOnce.Do(func() { close(reached) })
		<-release
	}}}))
	gated := r.StartFanout(t, 0, held)
	defer func() {
		once.Do(func() { close(release) })
		r.AwaitMarksOn(t, gated)
	}()
	testwait.Receive(t, "the reconcile after envoy_session_marks' new identity to hold its gate", reached)
	awaitOwns(t, r, gated)
	id = ownerMark(t, owner, undeclared, other, 1, 2)
	requireRefusedOff(t, r, "the undeclared owner's mark while the reconcile's gate holds", other, answeredWithin(t, r, "the undeclared owner's mark while the gate holds", undeclared, other, id))
	if p := gated.Owner(0); p != nil {
		if _, on := p.MarksGate().MarksOn(testnats.Context(t)).(scan.On); on {
			t.Errorf("the reconcile's gate answered On while its listing was held, want it holding")
		}
	}
	once.Do(func() { close(release) })
}

// guardSlack is how far around the guard rule's for the case reads its judgement: a second's step
// of the judge's input series and the scrape's own pace.
const guardSlack = 15 * time.Second
