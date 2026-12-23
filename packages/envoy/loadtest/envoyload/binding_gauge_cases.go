package envoyload

// binding_gauge_cases.go drives H10C's binding freshness cases (COUNTERS.md, "Binding freshness
// affects metrics only"; "The reader cases", G1 and G2) against two processes of one machine, A
// and A2. A process contributes its machine's live sessions and roles (envoy_live_sessions,
// envoy_roles_held) only while it owns delivery, is not stopping, and holds positive binding
// evidence younger than 90 seconds on its metric-freshness clock; a process that contributes
// nothing serves no sample of either, never a sample of 0.
//
// Both processes run the observation build: each process's positive binding evidence is a normal
// probe's positive read through its control, with the read's start, the binding generation it
// began on and the subscription subject, and a positive read that names no generation fails the
// case. G1 moves no clock: while A holds fresh evidence A serves the stated counts and A2 serves
// no sample; once A stops, A2 relays and reports its own positive evidence, and serves them. G2
// moves only A's metric clock, through the control's metric clock route, never a native deadline:
// it establishes A's positive evidence, holds only A's binding consumer-info replies, has A2 bind
// the recreated durable and report its positive evidence, moves A's metric clock to 45 s after A's
// last actual positive evidence, where a normal probe reads a failure and returns nil and A still
// contributes, and then to the 90-second boundary, where A contributes nothing while its delivery
// ownership is unchanged and A2 serves the counts; a real role delivery reaches A2. The expected
// freshness comes from the reported binding reads, never from the collector's own stamp. Each
// scrape's served API cut time must lie inside the scrape's host bracket and A's census baseline
// time must not move: the metric clock reaches neither.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/censusstate"
	"github.com/sjawhar/envoy/internal/listenertest"
)

// The binding freshness cases.
const (
	GaugeCaseTwoProcessBinding     = "two_process_binding"
	GaugeCaseBindingEvidenceExpiry = "binding_evidence_expiry"
)

const (
	// bindingEvidenceBound is how long positive binding evidence keeps a process contributing.
	bindingEvidenceBound = 90 * time.Second
	// bindingEvidenceHalfway is where G2's probe reads a failure and A still contributes.
	bindingEvidenceHalfway = 45 * time.Second
	// The series of a contributing process's live sessions and roles.
	liveSessionsSeries = "envoy_live_sessions"
	rolesHeldSeries    = "envoy_roles_held"
)

// GaugeCaseControl is the tagged observation control of A and A2, by instance id: each process's
// event stream, its metric-freshness clock and the normal durable probe. It holds no route that
// moves a native clock.
type GaugeCaseControl interface {
	Seq(ctx context.Context, instance string) (uint64, error)
	Events(ctx context.Context, instance string, after uint64) ([]listenertest.Event, error)
	Await(ctx context.Context, instance string, after uint64, match func(listenertest.Event) bool) (listenertest.Event, error)
	MetricClock(ctx context.Context, instance string) (listenertest.Clock, error)
	AdvanceMetricClock(ctx context.Context, instance string, d time.Duration) (listenertest.Clock, error)
	ProbeBinding(ctx context.Context, instance string) error
}

// GaugeSample is one sample of a labelled gauge.
type GaugeSample struct {
	Labels map[string]string `json:"labels"`
	Value  float64           `json:"value"`
}

// GaugeScrape is one process's scrape as the freshness cases read it: its live-session samples,
// its roles, its served API cut time and its census baseline time, with the scrape's host bracket.
type GaugeScrape struct {
	InstanceID        string
	StartedAt         time.Time
	CompletedAt       time.Time
	LiveSessions      []GaugeSample
	Roles             MetricSample
	APICutTimestamp   MetricSample
	BaselineTimestamp MetricSample
}

// ObserveGaugeScrape reads instance's freshness series from body, a /metrics answer scraped from
// started to completed.
func ObserveGaugeScrape(instance string, body []byte, started, completed time.Time) (GaugeScrape, error) {
	exp, err := parseExposition(body)
	if err != nil {
		return GaugeScrape{}, fmt.Errorf("%s's /metrics: %w", instance, err)
	}
	s := GaugeScrape{InstanceID: instance, StartedAt: started, CompletedAt: completed}
	single := map[string]*MetricSample{rolesHeldSeries: &s.Roles, bus.JetStreamAPICutTimestampMetric: &s.APICutTimestamp, censusstate.BaselineTimestampSeries: &s.BaselineTimestamp}
	for _, sample := range exp.samples {
		if sample.name == liveSessionsSeries {
			s.LiveSessions = append(s.LiveSessions, GaugeSample{Labels: sample.labels, Value: sample.value})
			continue
		}
		into, ok := single[sample.name]
		if !ok || len(sample.labels) != 0 {
			continue
		}
		if into.Present {
			return GaugeScrape{}, fmt.Errorf("%s's /metrics serves %s twice", instance, sample.name)
		}
		*into = presentSample(sample.value)
	}
	return s, nil
}

// servesNone is whether the scrape serves no sample of either contribution series.
func (s GaugeScrape) servesNone() bool { return len(s.LiveSessions) == 0 && !s.Roles.Present }

// contribution is the live sessions the scrape serves, summed, and its roles.
func (s GaugeScrape) contribution() (float64, MetricSample) {
	var sessions float64
	for _, l := range s.LiveSessions {
		sessions += l.Value
	}
	return sessions, s.Roles
}

// BindingGaugeEvidence is a positive binding read a process reported (comparison-v1's
// binding_gauges.processes[].positive_evidence[]): its read start on the metric clock, the binding
// generation it began on (the bind id the listener's tagged report names) and its subject. The
// report object is the raw event, which the comparison's writer stores.
type BindingGaugeEvidence struct {
	Kind          string     `json:"kind"`
	ReadStartedAt time.Time  `json:"read_started_at"`
	Generation    string     `json:"generation"`
	Subject       string     `json:"subject"`
	Report        *ObjectRef `json:"report"`
}

// BindingGaugeNoRefresh is a result that refreshes nothing: a failed read or a nil probe return.
type BindingGaugeNoRefresh struct {
	Kind   string     `json:"kind"`
	At     time.Time  `json:"at"`
	Report *ObjectRef `json:"report"`
}

// BindingGaugeClockMove is one move of a process's metric clock: the host time and where it moved.
type BindingGaugeClockMove struct {
	HostAt        time.Time `json:"host_at"`
	MetricClockAt time.Time `json:"metric_clock_at"`
}

// BindingGaugeExpected is a process's expected contribution at a moment: none, or the stated
// counts.
type BindingGaugeExpected struct {
	At          time.Time `json:"at"`
	Contributes bool      `json:"contributes"`
	Sessions    *uint64   `json:"sessions"`
	Roles       *uint64   `json:"roles"`
}

// BindingGaugeSample is one served sample of a contribution series.
type BindingGaugeSample struct {
	At     time.Time    `json:"at"`
	Series string       `json:"series"`
	Sample MetricSample `json:"sample"`
}

// BindingGaugeUnchanged is the checks that the metric clock reached nothing else: the delivery
// ownership kept, no relaying=false line, every served API cut time inside its scrape and the
// census baseline time unmoved.
type BindingGaugeUnchanged struct {
	DeliveryOwned          bool `json:"delivery_owned"`
	NoRelayingFalse        bool `json:"no_relaying_false"`
	RealAPICutTime         bool `json:"real_api_cut_time"`
	RealCensusBaselineTime bool `json:"real_census_baseline_time"`
}

// BindingGaugeProcess is one process generation's freshness evidence (comparison-v1's
// binding_gauges.processes[]).
type BindingGaugeProcess struct {
	InstanceID          string                  `json:"instance_id"`
	MachineID           string                  `json:"machine_id"`
	Generation          string                  `json:"generation"`
	SubscriptionSubject string                  `json:"subscription_subject"`
	PositiveEvidence    []BindingGaugeEvidence  `json:"positive_evidence"`
	NoRefresh           []BindingGaugeNoRefresh `json:"no_refresh"`
	MetricClock         []BindingGaugeClockMove `json:"metric_clock"`
	Expected            []BindingGaugeExpected  `json:"expected"`
	Samples             []BindingGaugeSample    `json:"samples"`
	Unchanged           BindingGaugeUnchanged   `json:"unchanged"`

	baseline *float64
	relaying []bool
}

// GaugeCaseRecord is a freshness case's record.
type GaugeCaseRecord struct {
	Case      string                `json:"case"`
	Steps     []CaseStep            `json:"steps"`
	Processes []BindingGaugeProcess `json:"processes"`
	Verdict   string                `json:"verdict"`
	Problems  []string              `json:"problems"`
}

// GaugeCaseRun is one run of a freshness case: A and the instance of A2, A's control, the
// processes, their scrapes and ownership lines, the case's setup and its fault and delivery acts,
// the stated counts, the bound of each wait and the host clock.
type GaugeCaseRun struct {
	Case       string
	A          ReplicaProcess
	A2Instance string
	Control    GaugeCaseControl
	Processes  ReplicaController
	Scrape     func(ctx context.Context, instance string) (GaugeScrape, error)
	// Relaying is the relaying value of each ownership line the process logged, in order.
	Relaying func(ctx context.Context, instance string) ([]bool, error)
	// Setup registers the case's sessions at the process and claims their roles there.
	Setup func(ctx context.Context, instance string) error
	// HoldBindingReplies starts holding A's binding consumer-info replies at the response-hold
	// core, all other traffic passing; RepliesHeld is whether one is held.
	HoldBindingReplies func(ctx context.Context) error
	RepliesHeld        func() bool
	// RecreateDurable deletes and recreates the machine's binding durable.
	RecreateDurable func(ctx context.Context) error
	// DeliverRole sends a real role message and confirms its holder got it through instance.
	DeliverRole func(ctx context.Context, instance string) error
	// StoreObject stores one raw report of the case, a control event, as an object of the attempt
	// and answers its object reference, which the record names.
	StoreObject func(ctx context.Context, name string, data []byte) (ObjectRef, error)
	Sessions    int
	Roles       int
	Bound       time.Duration
	Now         func() time.Time
	Sleep       func(context.Context, time.Duration) error
}

type gaugeCase struct {
	*GaugeCaseRun
	rec   GaugeCaseRecord
	procs map[string]*BindingGaugeProcess
	a2    ReplicaProcess
}

// Run runs the case and answers its record: pass, or fail with its problems.
func (r *GaugeCaseRun) Run(ctx context.Context) GaugeCaseRecord {
	g := &gaugeCase{GaugeCaseRun: r, rec: GaugeCaseRecord{Case: r.Case, Steps: []CaseStep{}, Problems: []string{}}, procs: map[string]*BindingGaugeProcess{}}
	g.process(r.A.InstanceID, r.A.MachineID)
	g.process(r.A2Instance, r.A.MachineID)
	var err error
	switch {
	case r.StoreObject == nil:
		err = errors.New("the case has no store for its reports, so its record could name no report object")
	case r.Case == GaugeCaseTwoProcessBinding:
		err = g.twoProcessBinding(ctx)
	case r.Case == GaugeCaseBindingEvidenceExpiry:
		err = g.bindingEvidenceExpiry(ctx)
	default:
		err = fmt.Errorf("no binding freshness case %q", r.Case)
	}
	if err != nil {
		g.problem("%v", err)
	}
	for _, instance := range []string{r.A.InstanceID, r.A2Instance} {
		p := g.procs[instance]
		p.Unchanged.NoRelayingFalse = !slices.Contains(p.relaying, false)
		g.rec.Processes = append(g.rec.Processes, *p)
	}
	g.rec.Verdict = VerdictPass
	if len(g.rec.Problems) > 0 {
		g.rec.Verdict = VerdictFail
	}
	return g.rec
}

func (g *gaugeCase) problem(format string, args ...any) {
	g.rec.Problems = append(g.rec.Problems, fmt.Sprintf(format, args...))
}

// process starts instance's record; its generation is its latest positive read's binding
// generation, none before its first.
func (g *gaugeCase) process(instance, machine string) *BindingGaugeProcess {
	p := &BindingGaugeProcess{InstanceID: instance, MachineID: machine,
		PositiveEvidence: []BindingGaugeEvidence{}, NoRefresh: []BindingGaugeNoRefresh{}, MetricClock: []BindingGaugeClockMove{},
		Expected: []BindingGaugeExpected{}, Samples: []BindingGaugeSample{},
		Unchanged: BindingGaugeUnchanged{DeliveryOwned: true, RealAPICutTime: true, RealCensusBaselineTime: true}}
	g.procs[instance] = p
	return p
}

// storeReport stores instance's raw control event e as an object of the attempt and answers its
// reference, which the record names.
func (g *gaugeCase) storeReport(ctx context.Context, instance string, e listenertest.Event) (*ObjectRef, error) {
	data, err := json.Marshal(e)
	if err != nil {
		return nil, err
	}
	ref, err := g.StoreObject(ctx, fmt.Sprintf("binding-gauges/%s/%s/%d-%s.json", g.Case, instance, e.Seq, e.Kind), data)
	if err != nil {
		return nil, fmt.Errorf("store %s's %s report %d: %w", g.who(instance), e.Kind, e.Seq, err)
	}
	return &ref, nil
}

func (g *gaugeCase) step(op, instance, detail string, do func() error) error {
	return runCaseStep(g.Now, &g.rec.Steps, op, instance, detail, true, do)
}

// scrape scrapes instance and keeps its samples, its API cut time against the scrape's bracket and
// its census baseline time against its first.
func (g *gaugeCase) scrape(ctx context.Context, instance string) (GaugeScrape, error) {
	s, err := g.Scrape(ctx, instance)
	if err != nil {
		return GaugeScrape{}, fmt.Errorf("%s's scrape: %w", instance, err)
	}
	p := g.procs[instance]
	for _, l := range s.LiveSessions {
		p.Samples = append(p.Samples, BindingGaugeSample{At: s.StartedAt, Series: seriesName(liveSessionsSeries, l.Labels), Sample: presentSample(l.Value)})
	}
	if len(s.LiveSessions) == 0 {
		p.Samples = append(p.Samples, BindingGaugeSample{At: s.StartedAt, Series: liveSessionsSeries, Sample: absentSample()})
	}
	p.Samples = append(p.Samples, BindingGaugeSample{At: s.StartedAt, Series: rolesHeldSeries, Sample: s.Roles})
	if cut := s.APICutTimestamp; !cut.Present || *cut.Value < float64(s.StartedAt.UnixNano())/1e9 || *cut.Value > float64(s.CompletedAt.UnixNano())/1e9 {
		if p.Unchanged.RealAPICutTime {
			g.problem("%s's API cut time %s lies outside its scrape [%s, %s] on the host clock", instance, cut, s.StartedAt.Format(time.RFC3339Nano), s.CompletedAt.Format(time.RFC3339Nano))
		}
		p.Unchanged.RealAPICutTime = false
	}
	if b := s.BaselineTimestamp; b.Present {
		if p.baseline == nil {
			p.baseline = new(*b.Value)
		} else if *p.baseline != *b.Value && p.Unchanged.RealCensusBaselineTime {
			p.Unchanged.RealCensusBaselineTime = false
			g.problem("%s's census baseline time moved from %v to %v", instance, *p.baseline, *b.Value)
		}
	}
	return s, nil
}

// expect records instance's expected contribution now: the stated counts, or none.
func (g *gaugeCase) expect(instance string, contributes bool) {
	e := BindingGaugeExpected{At: g.Now(), Contributes: contributes}
	if contributes {
		e.Sessions, e.Roles = new(uint64(g.Sessions)), new(uint64(g.Roles))
	}
	g.procs[instance].Expected = append(g.procs[instance].Expected, e)
}

// servesStated is why s does not serve the stated counts, "" when it does.
func (g *gaugeCase) servesStated(s GaugeScrape) string {
	sessions, roles := s.contribution()
	if sessions != float64(g.Sessions) || !roles.equals(float64(g.Roles)) {
		return fmt.Sprintf("%s serves %v live sessions and %s roles, want %d and %d", s.InstanceID, sessions, roles, g.Sessions, g.Roles)
	}
	return ""
}

// until checks each second until check holds or the bound passes.
func (g *gaugeCase) until(ctx context.Context, what string, check func() (string, error)) error {
	deadline := g.Now().Add(g.Bound)
	for {
		why, err := check()
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		if why == "" {
			return nil
		}
		if !g.Now().Before(deadline) {
			return fmt.Errorf("%s did not hold within %s: %s", what, g.Bound, why)
		}
		if err := g.Sleep(ctx, min(time.Second, deadline.Sub(g.Now()))); err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
	}
}

// contributes waits until instance serves the stated counts and records that it contributes.
func (g *gaugeCase) contributes(ctx context.Context, instance string) error {
	if err := g.until(ctx, instance+" serving the stated counts", func() (string, error) {
		s, err := g.scrape(ctx, instance)
		if err != nil {
			return "", err
		}
		return g.servesStated(s), nil
	}); err != nil {
		return err
	}
	g.expect(instance, true)
	return nil
}

// noContribution scrapes instance once and requires it to serve no sample of either series.
func (g *gaugeCase) noContribution(ctx context.Context, instance, while string) error {
	g.expect(instance, false)
	s, err := g.scrape(ctx, instance)
	if err != nil {
		return err
	}
	if !s.servesNone() {
		sessions, roles := s.contribution()
		g.problem("%s serves samples %v (live sessions %v, roles %s) %s, want no sample", g.who(instance), s.LiveSessions, sessions, roles, while)
	}
	return nil
}

// who names instance by its part in the case, A or A2, and its instance id.
func (g *gaugeCase) who(instance string) string {
	if instance == g.A.InstanceID {
		return "A (" + instance + ")"
	}
	return "A2 (" + instance + ")"
}

// relays waits until instance has logged relaying=true.
func (g *gaugeCase) relays(ctx context.Context, instance string) error {
	return g.until(ctx, instance+" relaying", func() (string, error) {
		lines, err := g.Relaying(ctx, instance)
		if err != nil {
			return "", err
		}
		g.procs[instance].relaying = lines
		if !slices.Contains(lines, true) {
			return fmt.Sprintf("its ownership lines are %v", lines), nil
		}
		return "", nil
	})
}

// startA2 starts A2 beside A, with A's machine id and its own instance and prefix.
func (g *gaugeCase) startA2(ctx context.Context) error {
	return g.step(MutationStart, g.A2Instance, "", func() error {
		started, err := g.Processes.StartReplacement(ctx, g.A, g.A2Instance)
		if err != nil {
			return err
		}
		g.a2 = started
		return g.Processes.WaitReady(ctx, started)
	})
}

// twoProcessBinding is G1. Both processes run the observation build, so each reports its
// positive binding evidence, its generation and its subscription subject.
func (g *gaugeCase) twoProcessBinding(ctx context.Context) error {
	a := g.A.InstanceID
	if err := g.step("setup", a, "", func() error { return g.Setup(ctx, a) }); err != nil {
		return err
	}
	if err := g.contributes(ctx, a); err != nil {
		return err
	}
	if _, err := g.positiveEvidence(ctx, a); err != nil {
		return err
	}
	if err := g.startA2(ctx); err != nil {
		return err
	}
	if err := g.noContribution(ctx, g.A2Instance, "while A holds fresh evidence"); err != nil {
		return err
	}
	s, err := g.scrape(ctx, a)
	if err != nil {
		return err
	}
	if why := g.servesStated(s); why != "" {
		g.problem("while A2 runs beside it: %s", why)
	}
	if lines, err := g.Relaying(ctx, a); err != nil {
		return err
	} else {
		g.procs[a].relaying = lines
	}
	if err := g.step(MutationStop, a, "", func() error {
		if err := g.Processes.SIGTERM(ctx, g.A); err != nil {
			return err
		}
		_, err := g.Processes.Wait(ctx, g.A)
		return err
	}); err != nil {
		return err
	}
	g.expect(a, false)
	if err := g.relays(ctx, g.A2Instance); err != nil {
		return err
	}
	if _, err := g.positiveEvidence(ctx, g.A2Instance); err != nil {
		return err
	}
	return g.contributes(ctx, g.A2Instance)
}

// probe runs instance's normal durable probe and answers its return and the binding reads it
// settled.
func (g *gaugeCase) probe(ctx context.Context, instance string) (listenertest.Event, []listenertest.Event, error) {
	seq, err := g.Control.Seq(ctx, instance)
	if err != nil {
		return listenertest.Event{}, nil, err
	}
	if err := runCaseStep(g.Now, &g.rec.Steps, "probe_binding", instance, "", false, func() error { return g.Control.ProbeBinding(ctx, instance) }); err != nil {
		return listenertest.Event{}, nil, err
	}
	var returned listenertest.Event
	if err := g.until(ctx, g.who(instance)+"'s probe to return", func() (string, error) {
		e, err := g.Control.Await(ctx, instance, seq, func(e listenertest.Event) bool { return e.Kind == listenertest.EventBindingProbeReturned })
		if err != nil {
			return err.Error(), nil
		}
		returned = e
		return "", nil
	}); err != nil {
		return listenertest.Event{}, nil, err
	}
	events, err := g.Control.Events(ctx, instance, seq)
	if err != nil {
		return listenertest.Event{}, nil, err
	}
	var reads []listenertest.Event
	for _, e := range events {
		if e.Seq < returned.Seq && e.Kind == listenertest.EventBindingReadSettled && e.Binding != nil {
			reads = append(reads, e)
		}
	}
	return returned, reads, nil
}

// positiveEvidence probes instance and keeps each positive binding read it settled, with its read
// start, generation and subject, as the process's positive evidence and its subscription
// subject; it answers the last read start. A probe that settles no positive read, or a positive
// read that names no generation, fails the case: an old generation's read is no evidence, and a
// read that names none cannot be told from one.
func (g *gaugeCase) positiveEvidence(ctx context.Context, instance string) (time.Time, error) {
	_, reads, err := g.probe(ctx, instance)
	if err != nil {
		return time.Time{}, err
	}
	p := g.procs[instance]
	var last time.Time
	for _, e := range reads {
		if e.Binding.Result != listenertest.BindingReadPositive {
			continue
		}
		if e.Binding.Generation == "" {
			return time.Time{}, fmt.Errorf("%s's positive binding read %+v names no generation", g.who(instance), *e.Binding)
		}
		report, err := g.storeReport(ctx, instance, e)
		if err != nil {
			return time.Time{}, err
		}
		p.PositiveEvidence = append(p.PositiveEvidence, BindingGaugeEvidence{Kind: "consumer_info_read", ReadStartedAt: e.Binding.Started, Generation: e.Binding.Generation, Subject: e.Binding.Subject, Report: report})
		p.Generation, p.SubscriptionSubject = e.Binding.Generation, e.Binding.Subject
		if e.Binding.Started.After(last) {
			last = e.Binding.Started
		}
	}
	if last.IsZero() {
		return time.Time{}, fmt.Errorf("%s's probe settled no positive binding read: %v", g.who(instance), reads)
	}
	return last, nil
}

// moveMetricClock moves A's metric clock to at, never back.
func (g *gaugeCase) moveMetricClock(ctx context.Context, at time.Time) error {
	a := g.A.InstanceID
	now, err := g.Control.MetricClock(ctx, a)
	if err != nil {
		return err
	}
	if now.Now.After(at) {
		return fmt.Errorf("A's metric clock reads %s, past %s", now.Now.Format(time.RFC3339Nano), at.Format(time.RFC3339Nano))
	}
	return g.step("advance_metric_clock", a, at.Sub(now.Now).String(), func() error {
		moved, err := g.Control.AdvanceMetricClock(ctx, a, at.Sub(now.Now))
		if err != nil {
			return err
		}
		g.procs[a].MetricClock = append(g.procs[a].MetricClock, BindingGaugeClockMove{HostAt: g.Now(), MetricClockAt: moved.Now})
		if !moved.Now.Equal(at) {
			return fmt.Errorf("A's metric clock reads %s, want %s", moved.Now.Format(time.RFC3339Nano), at.Format(time.RFC3339Nano))
		}
		return nil
	})
}

// bindingEvidenceExpiry is G2.
func (g *gaugeCase) bindingEvidenceExpiry(ctx context.Context) error {
	a, pa := g.A.InstanceID, g.procs[g.A.InstanceID]
	if err := g.step("setup", a, "", func() error { return g.Setup(ctx, a) }); err != nil {
		return err
	}
	if err := g.contributes(ctx, a); err != nil {
		return err
	}
	if err := g.startA2(ctx); err != nil {
		return err
	}
	last, err := g.positiveEvidence(ctx, a)
	if err != nil {
		return err
	}
	if pa.relaying, err = g.Relaying(ctx, a); err != nil {
		return err
	}
	owned := slices.Clone(pa.relaying)
	if err := g.step("hold_binding_replies", a, "", func() error { return g.HoldBindingReplies(ctx) }); err != nil {
		return err
	}
	if err := g.step("recreate_durable", "", bus.ListenerDurable(g.A.MachineID), func() error { return g.RecreateDurable(ctx) }); err != nil {
		return err
	}
	if err := g.relays(ctx, g.A2Instance); err != nil {
		return err
	}
	if _, err := g.positiveEvidence(ctx, g.A2Instance); err != nil {
		return err
	}
	if err := g.moveMetricClock(ctx, last.Add(bindingEvidenceHalfway)); err != nil {
		return err
	}
	returned, reads, err := g.probe(ctx, a)
	if err != nil {
		return err
	}
	if returned.Binding == nil || returned.Binding.Error != "" {
		return fmt.Errorf("A's probe returned %+v, want nil", returned.Binding)
	}
	report, err := g.storeReport(ctx, a, returned)
	if err != nil {
		return err
	}
	pa.NoRefresh = append(pa.NoRefresh, BindingGaugeNoRefresh{Kind: "nil_probe", At: g.Now(), Report: report})
	var failed, positive int
	for _, e := range reads {
		switch e.Binding.Result {
		case listenertest.BindingReadFailed:
			failed++
			report, err := g.storeReport(ctx, a, e)
			if err != nil {
				return err
			}
			pa.NoRefresh = append(pa.NoRefresh, BindingGaugeNoRefresh{Kind: "failed_read", At: g.Now(), Report: report})
		case listenertest.BindingReadPositive:
			positive++
		}
	}
	if failed == 0 || positive != 0 || !g.RepliesHeld() {
		return fmt.Errorf("the case's setup failed: A's probe at 45 s settled %d failed read and %d positive with a reply held %t; a hold bypass or a missing failed read report is no expiry", failed, positive, g.RepliesHeld())
	}
	s, err := g.scrape(ctx, a)
	if err != nil {
		return err
	}
	if why := g.servesStated(s); why != "" {
		g.problem("45 s after its last positive evidence: %s", why)
	}
	g.expect(a, true)
	if err := g.moveMetricClock(ctx, last.Add(bindingEvidenceBound)); err != nil {
		return err
	}
	if err := g.noContribution(ctx, a, "at the 90-second boundary of its last positive evidence"); err != nil {
		return err
	}
	if err := g.contributes(ctx, g.A2Instance); err != nil {
		return err
	}
	if pa.relaying, err = g.Relaying(ctx, a); err != nil {
		return err
	}
	if !slices.Equal(pa.relaying, owned) {
		pa.Unchanged.DeliveryOwned = false
		g.problem("A's relaying lines moved from %v to %v: the metric clock changed its delivery ownership", owned, pa.relaying)
	}
	if err := g.step("deliver_role", g.A2Instance, "", func() error { return g.DeliverRole(ctx, g.A2Instance) }); err != nil {
		return err
	}
	return nil
}
