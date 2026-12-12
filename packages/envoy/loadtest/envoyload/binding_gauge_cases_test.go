package envoyload

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/listenertest"
)

// gaugeWorld is a fake of two processes of one machine, A and A2, their control, scrapes and
// ownership lines, and A's held binding replies. A process contributes its machine's live sessions
// and roles while it runs, owns delivery and holds positive binding evidence younger than 90 s on
// its own metric clock; a probe's read refreshes the evidence only when it succeeds, and A's reads
// fail once its replies are held. calls is every act on the world, in order.
type gaugeWorld struct {
	clock *eventTestClock

	mu       sync.Mutex
	calls    []string
	running  map[string]bool
	owned    map[string]bool
	metric   map[string]time.Time
	evidence map[string]time.Time
	relaying map[string][]bool
	events   map[string][]listenertest.Event
	binds    map[string]int
	seq      uint64
	held     bool
	failed   bool
	objects  map[string][]byte // each report the case stored, by its object name

	// knobs
	nilRefresh    bool // a nil probe return refreshes the evidence: the copy binding-nil-refresh
	machineOnly   bool // A2 contributes by machine id while A still owns: the copy binding-machine-only
	a2Zero        bool // A2 serves zero samples where it should serve none
	bypass        bool // A's replies pass the hold
	relayingFalse bool // the expiry ends A's relaying
	cutOutside    bool // A serves an API cut time outside its scrape
	baselineMoves bool // A's census baseline time moves with its metric clock
	noGeneration  bool // the report of a binding read names no generation
	noStore       bool // the run has no store for its reports
}

const gaugeSessionsStated, gaugeRolesStated = 3, 3

func newGaugeWorld(clock *eventTestClock) *gaugeWorld {
	start := clock.Now().Add(-time.Hour)
	return &gaugeWorld{clock: clock,
		running: map[string]bool{"a": true}, owned: map[string]bool{"a": true},
		metric: map[string]time.Time{"a": start, "a2": start}, evidence: map[string]time.Time{"a": start},
		relaying: map[string][]bool{"a": {true}}, events: map[string][]listenertest.Event{}, binds: map[string]int{"a": 1}, objects: map[string][]byte{}}
}

// StoreObject keeps data as the object name and answers its reference.
func (w *gaugeWorld) StoreObject(_ context.Context, name string, data []byte) (ObjectRef, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, taken := w.objects[name]; taken {
		return ObjectRef{}, fmt.Errorf("the object %s is written twice", name)
	}
	w.objects[name] = slices.Clone(data)
	return ObjectRef{Object: name, Bytes: uint64(len(data)), SHA256: sha256Hex(data), ObjectGeneration: "1"}, nil
}

// report is the tagged report of a read of instance's binding: the generation of its latest bind,
// none where the world's build names none.
func (w *gaugeWorld) report(instance, result, err string) *listenertest.BindingReport {
	r := &listenertest.BindingReport{Result: result, Error: err, Started: w.metric[instance], Subject: "deliver.m0." + instance}
	if !w.noGeneration {
		r.Generation = fmt.Sprintf("bind-%s-%d", instance, w.binds[instance])
	}
	return r
}

func (w *gaugeWorld) call(format string, args ...any) {
	w.calls = append(w.calls, fmt.Sprintf(format, args...))
}

func (w *gaugeWorld) emit(instance string, e listenertest.Event) {
	w.seq++
	e.Seq = w.seq
	w.events[instance] = append(w.events[instance], e)
}

func (w *gaugeWorld) contributes(instance string) bool {
	if w.machineOnly && instance == "a2" && w.running["a2"] {
		return true
	}
	return w.running[instance] && w.owned[instance] && w.metric[instance].Sub(w.evidence[instance]) < 90*time.Second
}

func (w *gaugeWorld) Seq(context.Context, string) (uint64, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.seq, nil
}

func (w *gaugeWorld) Events(_ context.Context, instance string, after uint64) ([]listenertest.Event, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []listenertest.Event
	for _, e := range w.events[instance] {
		if e.Seq > after {
			out = append(out, e)
		}
	}
	return out, nil
}

func (w *gaugeWorld) Await(ctx context.Context, instance string, after uint64, match func(listenertest.Event) bool) (listenertest.Event, error) {
	events, _ := w.Events(ctx, instance, after)
	for _, e := range events {
		if match(e) {
			return e, nil
		}
	}
	return listenertest.Event{}, errors.New("no such event")
}

func (w *gaugeWorld) MetricClock(_ context.Context, instance string) (listenertest.Clock, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return listenertest.Clock{Now: w.metric[instance]}, nil
}

func (w *gaugeWorld) AdvanceMetricClock(_ context.Context, instance string, d time.Duration) (listenertest.Clock, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.call("advance %s %s", instance, d)
	w.metric[instance] = w.metric[instance].Add(d)
	if w.relayingFalse && instance == "a" && !w.contributes("a") {
		w.relaying["a"] = append(w.relaying["a"], false)
	}
	return listenertest.Clock{Now: w.metric[instance]}, nil
}

func (w *gaugeWorld) ProbeBinding(_ context.Context, instance string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.call("probe %s", instance)
	started := w.metric[instance]
	if instance == "a" && w.held && !w.bypass {
		w.failed = true
		w.emit(instance, listenertest.Event{Kind: listenertest.EventBindingReadSettled, Binding: w.report(instance, listenertest.BindingReadFailed, "nats: timeout")})
		if w.nilRefresh {
			w.evidence[instance] = started
		}
	} else {
		w.evidence[instance] = started
		w.emit(instance, listenertest.Event{Kind: listenertest.EventBindingReadSettled, Binding: w.report(instance, listenertest.BindingReadPositive, "")})
	}
	w.emit(instance, listenertest.Event{Kind: listenertest.EventBindingProbeReturned, Binding: &listenertest.BindingReport{}})
	return nil
}

func (w *gaugeWorld) StartReplacement(_ context.Context, old ReplicaProcess, instance string) (ReplicaProcess, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.call("start %s", instance)
	w.running[instance] = true
	return ReplicaProcess{MachineID: old.MachineID, InstanceID: instance}, nil
}

func (w *gaugeWorld) WaitReady(context.Context, ReplicaProcess) error { return nil }

func (w *gaugeWorld) SIGKILL(_ context.Context, p ReplicaProcess) error {
	return fmt.Errorf("unexpected SIGKILL of %s", p.InstanceID)
}

func (w *gaugeWorld) SIGTERM(_ context.Context, p ReplicaProcess) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.call("sigterm %s", p.InstanceID)
	w.running[p.InstanceID], w.owned[p.InstanceID] = false, false
	if w.running["a2"] {
		w.owned["a2"], w.evidence["a2"] = true, w.metric["a2"]
		w.binds["a2"]++
		w.relaying["a2"] = append(w.relaying["a2"], true)
	}
	return nil
}

func (w *gaugeWorld) Wait(_ context.Context, p ReplicaProcess) (ReplicaWaitResult, error) {
	return ReplicaWaitResult{InstanceID: p.InstanceID, Signal: "SIGTERM", StdoutEOF: true, StderrEOF: true}, nil
}

func (w *gaugeWorld) AssignedSessions(context.Context, ReplicaProcess) ([]string, error) {
	return nil, nil
}

func (w *gaugeWorld) Scrape(_ context.Context, instance string) (GaugeScrape, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.clock.Now()
	s := GaugeScrape{InstanceID: instance, StartedAt: now, CompletedAt: now.Add(10 * time.Millisecond),
		APICutTimestamp: presentSample(float64(now.Add(5*time.Millisecond).UnixNano()) / 1e9), BaselineTimestamp: presentSample(1.79e9)}
	if w.cutOutside && instance == "a" {
		s.APICutTimestamp = presentSample(float64(w.metric["a"].UnixNano()) / 1e9)
	}
	if w.baselineMoves && instance == "a" {
		s.BaselineTimestamp = presentSample(float64(w.metric["a"].UnixNano()) / 1e9)
	}
	switch {
	case w.contributes(instance):
		s.LiveSessions = []GaugeSample{{Labels: map[string]string{"plugin": "@sjawhar/pi-envoy", "plugin_version": "11.0.0"}, Value: 2}, {Labels: map[string]string{"plugin": "@sjawhar/claude-envoy", "plugin_version": "2.1.0"}, Value: 1}}
		s.Roles = presentSample(gaugeRolesStated)
	case w.a2Zero && instance == "a2":
		s.LiveSessions = []GaugeSample{{Labels: map[string]string{"plugin": "@sjawhar/pi-envoy", "plugin_version": "11.0.0"}, Value: 0}}
		s.Roles = presentSample(0)
	}
	return s, nil
}

func (w *gaugeWorld) Relaying(_ context.Context, instance string) ([]bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.relaying[instance]), nil
}

func (w *gaugeWorld) Setup(_ context.Context, instance string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.call("setup %s", instance)
	return nil
}

func (w *gaugeWorld) HoldBindingReplies(context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.call("hold_binding_replies")
	w.held = true
	return nil
}

func (w *gaugeWorld) RepliesHeld() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.held && !w.bypass && w.failed
}

func (w *gaugeWorld) RecreateDurable(context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.call("recreate_durable")
	w.owned["a2"], w.evidence["a2"] = true, w.metric["a2"]
	w.binds["a2"]++
	w.relaying["a2"] = append(w.relaying["a2"], true)
	return nil
}

func (w *gaugeWorld) DeliverRole(_ context.Context, instance string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.call("deliver_role %s", instance)
	if !w.owned[instance] || !w.running[instance] {
		return fmt.Errorf("%s does not relay the role's holder", instance)
	}
	return nil
}

func gaugeCaseRun(world *gaugeWorld, name string) *GaugeCaseRun {
	r := &GaugeCaseRun{
		Case: name, A: ReplicaProcess{MachineID: "m0", InstanceID: "a"}, A2Instance: "a2",
		Control: world, Processes: world, Scrape: world.Scrape, Relaying: world.Relaying, Setup: world.Setup,
		HoldBindingReplies: world.HoldBindingReplies, RepliesHeld: world.RepliesHeld, RecreateDurable: world.RecreateDurable,
		DeliverRole: world.DeliverRole, StoreObject: world.StoreObject, Sessions: gaugeSessionsStated, Roles: gaugeRolesStated,
		Bound: 20 * time.Second, Now: world.clock.Now, Sleep: world.clock.Sleep,
	}
	if world.noStore {
		r.StoreObject = nil
	}
	return r
}

// TestGaugeCasesHoldOnlyTheirMetricClock holds the binding freshness cases' setups (H10C, G1 and
// G2) on fakes of two observation-build processes of one machine, each of whose positive binding
// evidence names its read's generation and subscription subject: G1 moves no clock and stops A,
// so A2 serves no sample while A holds fresh evidence and serves the stated counts once it relays;
// G2 establishes A's positive evidence, holds only A's binding replies, has A2 bind, and moves A's
// metric clock alone, to 45 s after A's last actual positive evidence and then to the 90-second
// boundary, where A serves no contribution though its delivery ownership is unchanged, its
// triggered probe having read a failure and returned nil; a role delivery reaches A2; A's real API
// cut times and census baseline time are bracketed independently and unchanged. Each wrong build,
// a report that names no generation among them, fails its case.
func TestGaugeCasesHoldOnlyTheirMetricClock(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 12, 4, 0, 0, 0, time.UTC)
	run := func(name string, knobs func(*gaugeWorld)) (GaugeCaseRecord, *gaugeWorld) {
		world := newGaugeWorld(&eventTestClock{at: t0})
		if knobs != nil {
			knobs(world)
		}
		return gaugeCaseRun(world, name).Run(context.Background()), world
	}
	process := func(t *testing.T, rec GaugeCaseRecord, instance string) BindingGaugeProcess {
		t.Helper()
		for _, p := range rec.Processes {
			if p.InstanceID == instance {
				return p
			}
		}
		t.Fatalf("the record holds no process %s: %+v", instance, rec.Processes)
		return BindingGaugeProcess{}
	}

	// requireEvidence requires p's positive evidence to name generation and its subscription
	// subject.
	requireEvidence := func(t *testing.T, p BindingGaugeProcess, generation string) {
		t.Helper()
		if len(p.PositiveEvidence) == 0 || p.SubscriptionSubject != "deliver.m0."+p.InstanceID {
			t.Fatalf("%s's positive evidence %+v and subscription subject %q, want a read of its own subject", p.InstanceID, p.PositiveEvidence, p.SubscriptionSubject)
		}
		for _, e := range p.PositiveEvidence {
			if e.Generation != generation || e.Subject != p.SubscriptionSubject {
				t.Fatalf("%s's positive evidence %+v, want generation %s", p.InstanceID, e, generation)
			}
		}
	}

	t.Run("G1 moves no clock: A2 serves no sample while A contributes, and the stated counts once it relays", func(t *testing.T) {
		t.Parallel()
		rec, world := run(GaugeCaseTwoProcessBinding, nil)
		if rec.Verdict != VerdictPass || len(rec.Problems) != 0 {
			t.Fatalf("verdict %s, problems %v", rec.Verdict, rec.Problems)
		}
		if want := []string{"setup a", "probe a", "start a2", "sigterm a", "probe a2"}; !slices.Equal(world.calls, want) {
			t.Fatalf("calls %v, want %v and no clock move", world.calls, want)
		}
		a, a2 := process(t, rec, "a"), process(t, rec, "a2")
		if len(a.MetricClock) != 0 || len(a2.MetricClock) != 0 {
			t.Fatalf("metric clock moves %v and %v, want none", a.MetricClock, a2.MetricClock)
		}
		requireEvidence(t, a, "bind-a-1")
		requireEvidence(t, a2, "bind-a2-1")
		if len(a2.Expected) < 2 || a2.Expected[0].Contributes || a2.Expected[0].Sessions != nil || !a2.Expected[len(a2.Expected)-1].Contributes ||
			*a2.Expected[len(a2.Expected)-1].Sessions != gaugeSessionsStated {
			t.Fatalf("A2's expected contributions %+v, want none before A's stop and the stated counts after", a2.Expected)
		}
		for _, s := range a2.Samples {
			if s.At.Before(a2.Expected[len(a2.Expected)-1].At) && s.Sample.Present {
				t.Fatalf("A2 served %+v before it relayed, want no sample", s)
			}
		}
	})

	for _, row := range []struct {
		name  string
		knobs func(*gaugeWorld)
		want  string
	}{
		{"A2 serving zero samples where it should serve none", func(w *gaugeWorld) { w.a2Zero = true }, "A2"},
		{"a count by machine id that serves A2's copy while A owns", func(w *gaugeWorld) { w.machineOnly = true }, "A2"},
		{"a binding read report that names no generation", func(w *gaugeWorld) { w.noGeneration = true }, "generation"},
		{"no store for its reports", func(w *gaugeWorld) { w.noStore = true }, "store"},
	} {
		t.Run("G1 with "+row.name+" fails", func(t *testing.T) {
			t.Parallel()
			rec, _ := run(GaugeCaseTwoProcessBinding, row.knobs)
			if rec.Verdict != VerdictFail || !slices.ContainsFunc(rec.Problems, func(p string) bool { return strings.Contains(p, row.want) }) {
				t.Fatalf("verdict %s, problems %v; want failed naming %s", rec.Verdict, rec.Problems, row.want)
			}
		})
	}

	t.Run("each process's record fits comparison-v1: its binding generation, and each report as its stored event", func(t *testing.T) {
		t.Parallel()
		for _, name := range []string{GaugeCaseTwoProcessBinding, GaugeCaseBindingEvidenceExpiry} {
			rec, world := run(name, nil)
			if rec.Verdict != VerdictPass {
				t.Fatalf("%s: verdict %s, problems %v", name, rec.Verdict, rec.Problems)
			}
			if err := comparisonSchemaError(t, "#/$defs/binding_gauges", NewBindingGaugeComparison(rec)); err != nil {
				t.Errorf("%s's comparison violates comparison-v1: %v", name, err)
			}
			stored := func(ref *ObjectRef) listenertest.Event {
				t.Helper()
				if ref == nil {
					t.Fatalf("%s: a report names no stored object", name)
				}
				data, ok := world.objects[ref.Object]
				var e listenertest.Event
				if !ok || ref.SHA256 != sha256Hex(data) || ref.Bytes != uint64(len(data)) || json.Unmarshal(data, &e) != nil {
					t.Fatalf("%s: the report %+v is not the object stored", name, ref)
				}
				return e
			}
			for _, p := range rec.Processes {
				if len(p.PositiveEvidence) == 0 {
					t.Fatalf("%s: %s holds no positive evidence", name, p.InstanceID)
				}
				if last := p.PositiveEvidence[len(p.PositiveEvidence)-1]; p.Generation != last.Generation {
					t.Errorf("%s: %s's generation is %q, want its binding generation %s", name, p.InstanceID, p.Generation, last.Generation)
				}
				for _, ev := range p.PositiveEvidence {
					if e := stored(ev.Report); e.Kind != listenertest.EventBindingReadSettled || e.Binding == nil || !e.Binding.Started.Equal(ev.ReadStartedAt) || e.Binding.Generation != ev.Generation {
						t.Errorf("%s: %s's positive read %+v is stored as %+v", name, p.InstanceID, ev, e)
					}
				}
				for _, n := range p.NoRefresh {
					want := map[string]string{"failed_read": listenertest.EventBindingReadSettled, "nil_probe": listenertest.EventBindingProbeReturned}[n.Kind]
					if e := stored(n.Report); e.Kind != want {
						t.Errorf("%s: %s's %s is stored as a %s event", name, p.InstanceID, n.Kind, e.Kind)
					}
				}
			}
		}
	})

	t.Run("G2 moves A's metric clock alone to 45 s and to 90 s after its last positive evidence", func(t *testing.T) {
		t.Parallel()
		rec, world := run(GaugeCaseBindingEvidenceExpiry, nil)
		if rec.Verdict != VerdictPass || len(rec.Problems) != 0 {
			t.Fatalf("verdict %s, problems %v", rec.Verdict, rec.Problems)
		}
		want := []string{"setup a", "start a2", "probe a", "hold_binding_replies", "recreate_durable", "probe a2", "advance a 45s", "probe a", "advance a 45s", "deliver_role a2"}
		if !slices.Equal(world.calls, want) {
			t.Fatalf("calls\n%v\nwant\n%v", world.calls, want)
		}
		a, a2 := process(t, rec, "a"), process(t, rec, "a2")
		if len(a2.MetricClock) != 0 || len(a.MetricClock) != 2 || len(a.PositiveEvidence) == 0 {
			t.Fatalf("A's moves %v and evidence %v, A2's moves %v; want two moves of A's clock alone after A's positive evidence", a.MetricClock, a.PositiveEvidence, a2.MetricClock)
		}
		requireEvidence(t, a, "bind-a-1")
		requireEvidence(t, a2, "bind-a2-1")
		last := a.PositiveEvidence[len(a.PositiveEvidence)-1].ReadStartedAt
		if !a.MetricClock[0].MetricClockAt.Equal(last.Add(45*time.Second)) || !a.MetricClock[1].MetricClockAt.Equal(last.Add(90*time.Second)) {
			t.Fatalf("A's metric clock moved to %v, want %s and %s", a.MetricClock, last.Add(45*time.Second), last.Add(90*time.Second))
		}
		kinds := map[string]int{}
		for _, n := range a.NoRefresh {
			kinds[n.Kind]++
		}
		if kinds["failed_read"] == 0 || kinds["nil_probe"] == 0 {
			t.Fatalf("A's results that refresh nothing are %v, want a failed read and a nil probe return", a.NoRefresh)
		}
		if final := a.Expected[len(a.Expected)-1]; final.Contributes || final.Sessions != nil {
			t.Fatalf("A's expected contribution at 90 s is %+v, want none", final)
		}
		if u := a.Unchanged; !u.DeliveryOwned || !u.NoRelayingFalse || !u.RealAPICutTime || !u.RealCensusBaselineTime {
			t.Fatalf("A's unchanged checks %+v, want each true", u)
		}
	})

	for _, row := range []struct {
		name  string
		knobs func(*gaugeWorld)
		want  string
	}{
		{"a nil probe return that refreshes the evidence", func(w *gaugeWorld) { w.nilRefresh = true }, "90"},
		{"a hold that lets A's binding replies through", func(w *gaugeWorld) { w.bypass = true }, "failed read"},
		{"an expiry that ends A's relaying", func(w *gaugeWorld) { w.relayingFalse = true }, "relaying"},
		{"an API cut time outside its scrape", func(w *gaugeWorld) { w.cutOutside = true }, "API cut"},
		{"a census baseline time that moves with the metric clock", func(w *gaugeWorld) { w.baselineMoves = true }, "baseline"},
		{"a binding read report that names no generation", func(w *gaugeWorld) { w.noGeneration = true }, "generation"},
	} {
		t.Run("G2 with "+row.name+" fails", func(t *testing.T) {
			t.Parallel()
			rec, world := run(GaugeCaseBindingEvidenceExpiry, row.knobs)
			if rec.Verdict != VerdictFail || !slices.ContainsFunc(rec.Problems, func(p string) bool { return strings.Contains(p, row.want) }) {
				t.Fatalf("verdict %s, problems %v; want failed naming %s", rec.Verdict, rec.Problems, row.want)
			}
			if slices.ContainsFunc(world.calls, func(c string) bool { return strings.HasPrefix(c, "advance a2") }) {
				t.Fatalf("calls %v move A2's clock", world.calls)
			}
		})
	}
}
