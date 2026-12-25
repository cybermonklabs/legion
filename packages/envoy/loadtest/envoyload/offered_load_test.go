package envoyload

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

// offeredTestJetStream is a slowed cluster's JetStream: each publish is answered its delay after
// its call, and the time of each call is kept.
type offeredTestJetStream struct {
	jetstream.JetStream
	answerAfter time.Duration
	mu          sync.Mutex
	called      []time.Time
}

func (s *offeredTestJetStream) Publish(context.Context, string, []byte, ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	s.mu.Lock()
	s.called = append(s.called, time.Now())
	seq := uint64(len(s.called))
	s.mu.Unlock()
	testwait.Pause(s.answerAfter)
	return &jetstream.PubAck{Stream: bus.Stream, Sequence: seq}, nil
}

// offeredTolerance is how late after its instant a test's open loop may issue a publish on a loaded
// node: half the slowed cluster's 300 ms answer, where a load that awaits each answer issues its
// second publish 250 ms late and each later one later still.
const offeredTolerance = 150 * time.Millisecond

// lateIssues names each of the first len(dues) calls, in time order, that came more than
// offeredTolerance after the due instant of the same rank, and each due instant with no call.
func lateIssues(called, dues []time.Time) []string {
	called = slices.SortedFunc(slices.Values(called), time.Time.Compare)
	var late []string
	for k, due := range dues {
		if k >= len(called) {
			late = append(late, fmt.Sprintf("#%d none", k))
		} else if d := called[k].Sub(due); d > offeredTolerance {
			late = append(late, fmt.Sprintf("#%d %s late", k, d.Round(time.Millisecond)))
		}
	}
	return late
}

// A native step's base load is offered open loop: on a cluster that answers each publish 300 ms
// after it, six times the 50 ms between them, the schedule issues each message within
// offeredTolerance of its instant, never waits for a slot, and records an issue delay as short, a
// bound of 100 from 20 a second and no driver-limited window, as the results schema's offered_load.
// Control: base-publish-and-wait, a schedule that waits for each PubAck before its next publish,
// fails it.
func TestASlowedClusterLeavesTheBaseLoadsOfferedRateUnchanged(t *testing.T) {
	t.Parallel()
	w, _ := timingTestWorkload(t)
	w.native = &nativeWorkload{run: &EffectiveNative{}}
	slow := &offeredTestJetStream{answerAfter: 300 * time.Millisecond}
	w.js = slow
	const each, count = 50 * time.Millisecond, 20
	sched := Schedule{Seed: 71, Duration: count*each + 100*time.Millisecond}
	ats := make([]time.Duration, count)
	for i := range count {
		ats[i] = time.Duration(i) * each
		sched.Messages = append(sched.Messages, ProfileMessage{At: ats[i], Family: "agent", Subject: "notifications.agent.load-offered"})
	}
	busiest := busiestSecond(ats)
	offered := newOfferedLoop(offeredBound(busiest))
	s := &eventTestSessions{now: time.Now, specs: map[string]SessionSpec{}}
	e := &EventContext{Sessions: s, Replicas: []ReplicaProcess{{MachineID: "m0", InstanceID: "r0"}}}
	var start time.Time
	if _, err := RunScheduleOnSessions(t.Context(), sched, s, nil, ScheduleRunOptions{Events: e,
		ScheduleStarted: func(at time.Time) { start = at },
		Message: func(ctx context.Context, m ProfileMessage) error {
			return w.offerNativeMessage(ctx, offered, start.Add(m.At), m)
		}}); err != nil {
		t.Fatal(err)
	}
	if err := offered.wait(); err != nil {
		t.Fatal(err)
	}
	slow.mu.Lock()
	called := slices.Clone(slow.called)
	slow.mu.Unlock()
	dues := make([]time.Time, count)
	for i, at := range ats {
		dues[i] = start.Add(at)
	}
	if late := lateIssues(called, dues); len(late) > 0 || len(called) != count {
		t.Errorf("the slowed cluster's base load issued %d of its %d messages, late against their instants: %v; want each within %s: a 300 ms PubAck lowered its offered rate", len(called), count, late, offeredTolerance)
	}
	load := offered.record(busiest, start, start.Add(count*each))
	if load.Bound != 100 || load.BusiestPerS != 20 || load.Issued != count || load.AtBoundS != 0 || load.DriverLimited {
		t.Errorf("the load's record is %+v, want a bound of 100 from 20 a second over a 5 s deadline, %d issued, never at the bound and not driver-limited", load, count)
	}
	if p99, most := load.IssueDelay.P99MS, load.IssueDelay.MaxMS; p99 == nil || most == nil || *most > float64(offeredTolerance/time.Millisecond) {
		t.Errorf("the load's issue delay is %+v, want its p99 and most within %s", load.IssueDelay, offeredTolerance)
	}
	schema := resultsSchema(t, "#/$defs/offered_load")
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(workloadRaw(load)))
	if err != nil {
		t.Fatal(err)
	}
	if err := schema.Validate(value); err != nil {
		t.Errorf("the load's record is no offered_load: %v\n%s", err, workloadRaw(load))
	}
}

// A ladder's added sources are offered open loop: on a cluster that answers each publish 300 ms
// after it, a publisher set to 20 copies a second issues each of its first 20 sources within
// offeredTolerance of its instant, each to a sequence the ladder keeps. Control:
// ladder-publish-and-wait, a publisher that waits for each PubAck before its next source, fails it.
func TestASlowedClusterLeavesTheLaddersOfferedRateUnchanged(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var called []time.Time
	l := newMarginLadder(marginLadderConfig{busiest: 20, sources: sourceMaker{publish: func(context.Context, string) (uint64, error) {
		mu.Lock()
		called = append(called, time.Now())
		seq := uint64(len(called))
		mu.Unlock()
		testwait.Pause(300 * time.Millisecond)
		return seq, nil
	}}})
	since := time.Now()
	l.rate, l.since = 20, since
	ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
	defer cancel()
	l.publish(ctx, []sourceRoute{{subject: "notifications.team.offered", reach: map[uint32]int{marginRaised: 1}}}, workloadSleep)
	if err := l.offered.wait(); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	dues := make([]time.Time, 20)
	for k := range dues {
		dues[k] = since.Add(time.Duration(k) * 50 * time.Millisecond)
	}
	if late := lateIssues(called, dues); len(late) > 0 {
		t.Errorf("the slowed cluster's ladder at 20 sources a second issued %d, late against their instants: %v; want each within %s: a 300 ms PubAck lowered its offered rate", len(called), late, offeredTolerance)
	}
	if len(l.added) != len(called) || l.next.AddedSources != len(called) {
		t.Errorf("the ladder keeps %d added sources and counts %d of the %d it issued, want each", len(l.added), l.next.AddedSources, len(called))
	}
}

// stallingSessions is a session driver whose registration number stall, counted from 0, takes
// stallFor to answer and whose every other registration answers at once; it keeps when each
// registration was sent.
type stallingSessions struct {
	*eventTestSessions
	stall    int
	stallFor time.Duration
	mu       sync.Mutex
	followed []time.Time
}

func (s *stallingSessions) FollowTopics(context.Context, string, []string) error {
	s.mu.Lock()
	n := len(s.followed)
	s.followed = append(s.followed, time.Now())
	s.mu.Unlock()
	if n == s.stall {
		testwait.Pause(s.stallFor)
	}
	return nil
}

// A step's scheduled registrations are offered open loop: a schedule registering its session every
// 100 ms, whose third registration's answer takes 600 ms, sends each later registration within
// offeredTolerance of its instant through a loop with the bound its busiest second sizes, which it
// never reaches. Through a loop bounded at 1, the next registration waits for the stalled one's
// slot, and the moment at the bound names the stalled registration, unanswered, as the slot's
// holder, in an offered_load of the results schema. Control: registrations-run-and-wait, a schedule
// that registers each in turn, fails both.
func TestAStalledRegistrationDelaysNoLaterOne(t *testing.T) {
	t.Parallel()
	const each, count = 100 * time.Millisecond, 10
	sched := Schedule{Seed: 71, Duration: (count + 1) * each, Sessions: []ProfileSession{{ID: 0, Topics: 1}}}
	ats := make([]time.Duration, count)
	for i := range count {
		ats[i] = time.Duration(i+1) * each
		sched.Registrations = append(sched.Registrations, ProfileRegistration{At: ats[i], Session: 0, Topics: 1})
	}
	run := func(t *testing.T, loop *offeredLoop) (*stallingSessions, time.Time) {
		t.Helper()
		s := &stallingSessions{eventTestSessions: &eventTestSessions{now: time.Now, specs: map[string]SessionSpec{}}, stall: 2, stallFor: 600 * time.Millisecond}
		e := &EventContext{Replicas: []ReplicaProcess{{MachineID: "m0", InstanceID: "r0"}}}
		var start time.Time
		if _, err := RunScheduleOnSessions(t.Context(), sched, s, nil, ScheduleRunOptions{Events: e, Registrations: loop, ScheduleStarted: func(at time.Time) { start = at }}); err != nil {
			t.Fatal(err)
		}
		if err := loop.wait(); err != nil {
			t.Fatal(err)
		}
		return s, start
	}
	t.Run("with the bound its busiest second sizes, no later registration waits", func(t *testing.T) {
		t.Parallel()
		busiest := busiestSecond(ats)
		loop := newOfferedLoop(offeredBound(busiest))
		s, start := run(t, loop)
		dues := make([]time.Time, count)
		for i, at := range ats {
			dues[i] = start.Add(at)
		}
		s.mu.Lock()
		followed := slices.Clone(s.followed)
		s.mu.Unlock()
		if late := lateIssues(followed, dues); len(late) > 0 {
			t.Errorf("the schedule sent %d registrations, late against their instants: %v; want each within %s of its instant beside the stalled third", len(followed), late, offeredTolerance)
		}
		if load := loop.record(busiest, start, start.Add(sched.Duration)); len(load.AtBound) != 0 {
			t.Errorf("the registrations reached their bound of %d: %s", load.Bound, workloadRaw(load.AtBound))
		}
	})
	t.Run("with a bound of 1, the stalled registration is named while it holds the slot", func(t *testing.T) {
		t.Parallel()
		loop := newOfferedLoop(1)
		_, start := run(t, loop)
		load := loop.record(0, start, start.Add(sched.Duration))
		want := fmt.Sprintf("registration of %s at %s", scheduleSessionID(0), ats[2])
		if len(load.AtBound) == 0 || len(load.AtBound[0].Holders) != 1 || load.AtBound[0].Holders[0].Name != want || load.AtBound[0].Holders[0].UnansweredS <= 0 || load.AtBound[0].MoreHolders != 0 {
			t.Errorf("the registrations' moments at their bound are %s, want the first to name %q, unanswered, as its one holder", workloadRaw(load.AtBound), want)
		}
		schema := resultsSchema(t, "#/$defs/offered_load")
		value, err := jsonschema.UnmarshalJSON(bytes.NewReader(workloadRaw(load)))
		if err != nil {
			t.Fatal(err)
		}
		if err := schema.Validate(value); err != nil {
			t.Errorf("the registrations' record is no offered_load: %v\n%s", err, workloadRaw(load))
		}
	})
}
