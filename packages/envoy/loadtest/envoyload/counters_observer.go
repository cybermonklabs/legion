package envoyload

// counters_observer.go is side B's observer, counters (COUNTERS.md, "Interfaces side B adds
// through"; "The comparison record"). It starts the taps, the stream reader and the binding reads
// before any compared program starts; it scrapes each program once the programs run and as each
// phase starts; it runs the census case, the binding freshness case or the probe stops a knob
// names at the time "Run rules of side B" gives; it settles the run before the end stop; and its
// finalizers, in order, admit the never-relayed population (a run of the variant unrelayed_plant),
// compare every shutdown relay end (ShutdownRelayEndFinalizer) and write the comparison object.
//
// ObserverContext gives the run, the recorder and the working directory, and nothing of the run's
// cluster, moments or records. What the observer needs of side A's driver beyond it is
// CountersDriver; the observer registered at init has none and refuses to prepare
// (ErrNoCountersDriver), naming what side A lacks, rather than run a comparison that cannot be
// made. Invalid or missing evidence is incomplete in the record, never dropped or read as zero.

import (
	"bytes"
	"cmp"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
)

// The checks that hold the reader cases: the census cases are h-v-recipients', the binding
// freshness cases and the series counts h-v-traffic's.
const (
	censusCheck  = "h-v-recipients"
	trafficCheck = "h-v-traffic"
)

// The counters observer's finalizers other than receipts.go's shutdown relay end, which runs
// between them.
const (
	neverRelayedFinalizerName = "counters.never_relayed"
	comparisonFinalizerName   = "counters.comparison"
)

// ErrNoCountersDriver is the observer's refusal to prepare where side A gives it no CountersDriver.
var ErrNoCountersDriver = errors.New("side A gives the counters observer no CountersDriver: ObserverContext holds the run, " +
	"the recorder and the working directory, and no hook before the first program starts, once the programs run, at each phase's " +
	"start, once the producers stop or before the end stop; no cluster connection or monitor reads; no scrape of a program's /metrics; " +
	"no settle reads; no session driver's records; no census or binding freshness case parts; no start of the program probe; and no " +
	"way to write results.json's comparison")

// CountersDriver is what the counters observer needs of side A's load driver that ObserverContext
// does not give at this head. Each hook registers act, which the driver calls at that moment of
// the run on a context that lives until the attempt's work deadline; an act's error fails the run
// there. The reads answer from the moment their hook names on.
type CountersDriver interface {
	// BeforePrograms registers act, called once the run's NATS servers serve and before the
	// driver starts any program generation.
	BeforePrograms(act func(context.Context) error)
	// AfterPrograms registers act, called once every program generation the run starts first
	// answers, before the first phase starts.
	AfterPrograms(act func(context.Context) error)
	// AtPhase registers act, called as the named phase starts, before its producers start.
	AtPhase(phase string, act func(context.Context) error)
	// AfterProducers registers act, called once the last phase's profile producers stop and
	// before BeforePrograms' acts' settle.
	AfterProducers(act func(context.Context) error)
	// BeforeEndStop registers act, called after the last phase with every program generation
	// still running, before the run's end stop.
	BeforeEndStop(act func(context.Context) error)

	// Cluster is the run's cluster as the taps and readers read it, from BeforePrograms on.
	Cluster() CountersCluster
	// Scrape reads the /metrics of each program generation running now.
	Scrape(ctx context.Context) ([]ProgramMetrics, error)
	// Fence waits on the settle side A runs after the last phase, which stops the workload's
	// generators, and gives the fence it recorded; the observer stops nothing itself. LiveWork and
	// ConsumerList are the settle's other reads of the workload (SettleSource).
	Fence(ctx context.Context) (SettleFence, error)
	LiveWork(ctx context.Context) (SettleWork, error)
	ConsumerList(ctx context.Context) error
	// SettleCensus is the census part of the settle, which the observer asks for in a run of
	// h-v-recipients alone.
	SettleCensus() *SettleCensus
	// Records is the session driver's and the workload's record of the run so far.
	Records() CountersRecords
	// CensusCase and GaugeCase are census_case's and gauge_case's run of the named case, with
	// every part only the driver holds; the observer sets when the producers stopped. The driver
	// gives them only in a run of the check that holds the reader cases, h-v-recipients and
	// h-v-traffic, and the observer asks for them in no other.
	CensusCase(name string) (*CensusCaseRun, error)
	GaugeCase(name string) (*GaugeCaseRun, error)
	// Probe starts each generation of the program probe, and reads the lastScrape times the
	// evaluator's Prometheus reported for each generation's target (ProbeStops.Scrapes).
	Probe() (ProbeStarter, func(generation int) []time.Time)
	// SetComparison sets results.json's comparison object.
	SetComparison(ext ExtensionObject)
}

// CountersCluster is the run's cluster as the observer reads it: a connection of the observer
// user to the run's observer_server, a user of its own that side A's auth.go adds only in a run
// with an observer other than core, with an inbox prefix of its own, which may subscribe $JS.API.>,
// $JS.ACK.>, the consumer advisories and every generation's inbox prefix, and send JetStream API
// requests; that user's identity, whose requests the lifetime map keeps apart from every measured
// program's, so none counts as load; the servers' names; and each server's
// /connz?subs=1&auth=true, every page, and /varz now. Every tap and reader connects as that user.
type CountersCluster struct {
	Conn     *nats.Conn
	Observer HarnessObserverIdentity
	Servers  []string
	Connz    func(ctx context.Context, server string) ([]ConnzRead, error)
	Varz     func(ctx context.Context, server string) (time.Time, error)
}

// ProgramMetrics is one program generation's /metrics answer: the program as the run names it,
// the generation, when the read started and ended, and the body, or the read's error with no body.
type ProgramMetrics struct {
	Program     string    `json:"program"`
	InstanceID  string    `json:"instance_id"`
	StartedAt   time.Time `json:"started_at"`
	CompletedAt time.Time `json:"completed_at"`
	Body        []byte    `json:"-"`
	Error       string    `json:"error,omitempty"`
}

// CountersRecords is the driver's record the comparison reads: the sessions' frames and replies;
// each listener process generation it started, with its process id and its kill; every event,
// fault and drive record; the moves its events made; the relay log records its events must cause;
// the servers' consumer info of each moved session's consumer; each phase's live sessions and the
// values its script offered of each label kept whole; forget_then_complete's session; the series
// the baseline build of each program serves, by program; and the run's evaluator's intervals
// (EvaluatorRecord.Intervals), nil where the run starts no evaluator.
type CountersRecords struct {
	Frames             []ReceiptFrame
	Replies            []ReceiptReply
	Processes          []RelayProcess
	Events             []EventRecord
	Moves              []HarnessMove
	Expected           []ExpectedRecord
	Consumers          []BindingConsumerRead
	Phases             []CountersPhase
	ForgetCaseSession  string
	BaselineServed     map[string][]string
	EvaluatorIntervals *EvaluatorIntervals
}

// CountersPhase is one phase as its script offered it: its live sessions and each value of a
// label kept whole its drivers offered.
type CountersPhase struct {
	Name         string
	LiveSessions *float64
	Offered      []CardinalityOffered
}

// CountersValueSource is a reader of side B the comparison writer feeds: from the run's evidence,
// the harness values it gives CompareSeries, and the section of the record it owns, which it
// fills. The census, binding freshness and owed-age readers register one each
// (RegisterCountersValueSource).
type CountersValueSource interface {
	Read(ev *CountersEvidence, rec *ComparisonRecord) ([]HarnessValue, error)
}

var countersValueSources = struct {
	sync.RWMutex
	m map[string]CountersValueSource
}{m: map[string]CountersValueSource{}}

// RegisterCountersValueSource registers a source the comparison writer reads, by name, as its
// file does at init. It panics on an empty name, a nil source or a name already taken.
func RegisterCountersValueSource(name string, s CountersValueSource) {
	if name == "" || s == nil {
		panic("envoyload: RegisterCountersValueSource needs a name and a source")
	}
	countersValueSources.Lock()
	defer countersValueSources.Unlock()
	if _, ok := countersValueSources.m[name]; ok {
		panic("envoyload: counters value source " + name + " is registered twice")
	}
	countersValueSources.m[name] = s
}

// registeredValueSources is every registered value source, by name.
func registeredValueSources() map[string]CountersValueSource {
	countersValueSources.RLock()
	defer countersValueSources.RUnlock()
	return maps.Clone(countersValueSources.m)
}

// CountersEvidence is what the comparison writer read of one run, which each registered reader
// takes: the run; the settle; the baseline scrape, each phase's start scrape and the settled cut's
// scrape; the served samples of that cut; the driver's records; every listener's relay log
// records; the stream readings; the binding reads; the acknowledgement tap's observation, nil
// where it is incomplete (AckErr); and the census and binding freshness cases' records.
type CountersEvidence struct {
	Run      *EffectiveRun
	Settle   *SettleResult
	Baseline []ProgramMetrics
	Phases   []CountersPhaseScrape
	Final    []ProgramMetrics
	Served   []ServedSample
	Records  CountersRecords
	Relay    []LocatedRecord
	Readings StreamReadings
	Binding  BindingReads
	Acks     *AckTapObservation
	AckErr   error
	Census   *CensusCaseRecord
	Gauge    *GaugeCaseRecord
}

// CountersPhaseScrape is the scrape the observer took as a phase started, or its error.
type CountersPhaseScrape struct {
	Phase   string
	At      time.Time
	Metrics []ProgramMetrics
	Error   string
}

func init() {
	RegisterObserverImpl(&countersObserver{driver: noCountersDriver, clock: clock.Real()})
}

// noCountersDriver is side A at this head: it gives no CountersDriver.
func noCountersDriver(*ObserverContext) (CountersDriver, error) { return nil, ErrNoCountersDriver }

// countersObserver is the observer counters. Each attempt it prepares keeps its own state, by run
// id and pod uid, which its finalizers find again from their input.
type countersObserver struct {
	driver func(*ObserverContext) (CountersDriver, error)
	clock  clock.Clock

	mu       sync.Mutex
	attempts map[countersKey]*countersAttempt
}

type countersKey struct{ run, pod string }

func (o *countersObserver) Name() string { return countersObserverName }

// Prepare takes the attempt's driver and registers the observer's acts at their moments: the taps
// and readers before the programs, the baseline scrape and the probe once they run, a scrape and
// any probe stop at each phase's start, the census or binding freshness case once the producers
// stop, and the settle before the end stop.
func (o *countersObserver) Prepare(_ context.Context, oc *ObserverContext) error {
	if oc == nil || oc.Run == nil || oc.Recorder == nil {
		return errors.New("counters: the observer needs the run and its recorder")
	}
	d, err := o.driver(oc)
	if err != nil {
		return err
	}
	a, err := newCountersAttempt(oc.Run, d, o.clock)
	if err != nil {
		return err
	}
	a.store = oc.Recorder.Store
	key := countersKey{oc.Recorder.RunID, oc.Recorder.PodUID}
	o.mu.Lock()
	if o.attempts == nil {
		o.attempts = map[countersKey]*countersAttempt{}
	}
	_, taken := o.attempts[key]
	if !taken {
		o.attempts[key] = a
	}
	o.mu.Unlock()
	if taken {
		return fmt.Errorf("counters: the attempt of run %s on pod %s is prepared twice", key.run, key.pod)
	}
	d.BeforePrograms(a.start)
	d.AfterPrograms(a.afterPrograms)
	for _, p := range oc.Run.Run.Phases {
		name := p.Name
		d.AtPhase(name, func(ctx context.Context) error { return a.atPhase(ctx, name) })
	}
	if a.censusCase != "" || a.gaugeCase != "" {
		d.AfterProducers(a.afterProducers)
	}
	d.BeforeEndStop(a.beforeEndStop)
	return nil
}

// Finalizers are the never-relayed admission, the shutdown relay ends and the comparison writer,
// in that order.
func (o *countersObserver) Finalizers() []Finalizer {
	return []Finalizer{
		{Name: neverRelayedFinalizerName, Observer: countersObserverName, Run: o.finalizer(func(ctx context.Context, a *countersAttempt, fin *FinalizationInput) (FinalizerResult, error) {
			return a.admitNeverRelayed(ctx, fin)
		})},
		{Name: shutdownRelayEndFinalizerName, Observer: countersObserverName, Run: o.finalizer(func(ctx context.Context, a *countersAttempt, fin *FinalizationInput) (FinalizerResult, error) {
			return ShutdownRelayEndFinalizer(a.shutdownEvidence).Run(ctx, fin)
		})},
		{Name: comparisonFinalizerName, Observer: countersObserverName, Run: o.finalizer(func(ctx context.Context, a *countersAttempt, fin *FinalizationInput) (FinalizerResult, error) {
			return a.writeComparison(ctx, fin)
		})},
	}
}

// attempt is the prepared attempt of run on pod.
func (o *countersObserver) attempt(run, pod string) (*countersAttempt, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	a, ok := o.attempts[countersKey{run, pod}]
	if !ok {
		return nil, fmt.Errorf("counters: no prepared attempt of run %s on pod %s", run, pod)
	}
	return a, nil
}

// finalizer runs fn on the attempt its input names.
func (o *countersObserver) finalizer(fn func(context.Context, *countersAttempt, *FinalizationInput) (FinalizerResult, error)) func(context.Context, *FinalizationInput) (FinalizerResult, error) {
	return func(ctx context.Context, fin *FinalizationInput) (FinalizerResult, error) {
		a, err := o.attempt(fin.RunID, fin.PodUID)
		if err != nil {
			return FinalizerResult{}, err
		}
		return fn(ctx, a, fin)
	}
}

// shutdownEvidence is the receipts evidence of ShutdownRelayEndFinalizer, as the still running
// taps and the driver's records hold it at the finalization, with the workload cut the observer
// took before the end stop. Its records are the finalizer's own reading of the outputs.
func (a *countersAttempt) shutdownEvidence(ctx context.Context) (ReceiptsInput, time.Time, error) {
	a.mu.Lock()
	cut := a.cut
	a.mu.Unlock()
	if cut.IsZero() {
		return ReceiptsInput{}, time.Time{}, errors.New("counters: the run reached no settle before its end stop, so no workload cut divides the shutdown relay ends from the others")
	}
	ev, _ := a.evidence(ctx, nil)
	in, _ := a.receiptsInput(ev)
	return in, cut, nil
}

// countersAttempt is one attempt's observer state.
type countersAttempt struct {
	run          *EffectiveRun
	driver       CountersDriver
	clock        clock.Clock
	settleCensus *SettleCensus
	// store is the attempt's object store, where a census or binding freshness case keeps each raw
	// read its record names.
	store ObjectStore

	censusCase, gaugeCase string
	stopsByPhase          map[string]string

	mu             sync.Mutex
	lifetimes      *ProgramLifetimes
	requests       *RequestTap
	replies        *ReplyTap
	acks           *AckTap
	stream         *StreamReader
	binding        *BindingReader
	stopReaders    context.CancelFunc
	readers        sync.WaitGroup
	readerErrs     []string
	baseline       []ProgramMetrics
	baselineErr    string
	phases         []CountersPhaseScrape
	census         *CensusCaseRecord
	gauge          *GaugeCaseRecord
	probeStops     ProbeStops
	paced          *PacedProbe
	probeProcesses map[int]*ProbeProcess
	probeErr       string
	stops          []ProbeStopRecord
	stopsRunning   sync.WaitGroup
	settle         *SettleResult
	lastScrape     []ProgramMetrics
	cut            time.Time
	neverRelayed   *NeverRelayed
}

// newCountersAttempt reads the knobs of side B's run rules: census_case, gauge_case and
// probe_stops, which the run rules have already checked.
func newCountersAttempt(run *EffectiveRun, d CountersDriver, clk clock.Clock) (*countersAttempt, error) {
	a := &countersAttempt{run: run, driver: d, clock: clk, stopsByPhase: map[string]string{}, probeProcesses: map[int]*ProbeProcess{}}
	rf := &run.Run
	var errs []error
	// The case actions exist only in a run of the check that holds the reader cases.
	if _, ok := rf.Knobs[censusCaseKnob]; ok && slices.Contains(rf.Checks, censusCheck) {
		v, err := knobValue(rf, censusCaseKnob, censusCases)
		a.censusCase, errs = v, append(errs, err)
	}
	if _, ok := rf.Knobs[gaugeCaseKnob]; ok && slices.Contains(rf.Checks, trafficCheck) {
		v, err := knobValue(rf, gaugeCaseKnob, gaugeCases)
		a.gaugeCase, errs = v, append(errs, err)
	}
	if value, ok := rf.Knobs[probeStopsKnob]; ok {
		stops, isMap := value.(map[string]any)
		if !isMap {
			errs = append(errs, fmt.Errorf("knobs.%s %v is not a mapping of a phase to its stop", probeStopsKnob, value))
		}
		for phase, stop := range stops {
			s, _ := stop.(string)
			if !slices.Contains(probeStops, s) {
				errs = append(errs, fmt.Errorf("knobs.%s: the phase %s's stop %v is none of %s", probeStopsKnob, phase, stop, strings.Join(probeStops, ", ")))
			}
			a.stopsByPhase[phase] = s
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, fmt.Errorf("counters: %w", err)
	}
	return a, nil
}

// start starts the taps, the stream reader and the binding reads, in that order, each with one
// reading taken before it returns, so every compared program's first request, delivery and bind
// fall inside them. The readers run on a lifetime of their own, past the work deadline, through
// the finalizers.
func (a *countersAttempt) start(ctx context.Context) (err error) {
	c := a.driver.Cluster()
	switch {
	case c.Conn == nil:
		return errors.New("counters: the cluster gives no connection to the observer_server")
	case c.Connz == nil || c.Varz == nil || len(c.Servers) == 0:
		return errors.New("counters: the cluster gives no server, /connz or /varz read for the binding reads")
	}
	lifetimes, err := runLifetimes(a.run, c.Observer)
	if err != nil {
		return fmt.Errorf("counters: %w", err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.lifetimes = lifetimes
	defer func() {
		if err != nil {
			a.closeTaps()
		}
	}()
	if a.requests, err = StartRequestTap(c.Conn, lifetimes); err != nil {
		return fmt.Errorf("counters: the request tap: %w", err)
	}
	if a.replies, err = StartReplyTap(c.Conn, lifetimes); err != nil {
		return fmt.Errorf("counters: the reply tap: %w", err)
	}
	if a.acks, err = StartAckTap(c.Conn); err != nil {
		return fmt.Errorf("counters: the acknowledgement tap: %w", err)
	}
	a.stream = NewStreamReader(StreamInfoLastSequence(c.Conn, bus.Stream), a.clock.Now, a.clock.Sleep)
	a.binding = &BindingReader{Machines: listenerMachines(a.run), Servers: slices.Clone(c.Servers), Durable: NATSBindingDurable(c.Conn),
		Connz: c.Connz, Varz: c.Varz, Now: a.clock.Now, Sleep: a.clock.Sleep}
	a.stream.readOnce(ctx, StreamReadPeriodic, "")
	a.binding.ReadOnce(ctx)
	life, cancel := context.WithCancel(context.WithoutCancel(ctx))
	a.stopReaders = cancel
	// The stream reader reads as the reader of this run (RunFor), so the event bracket hook reads
	// around each event of the run with it.
	streamReads := func(ctx context.Context) error { return a.stream.RunFor(ctx, a.run) }
	for name, run := range map[string]func(context.Context) error{"the stream reader": streamReads, "the binding reads": a.binding.Run} {
		a.readers.Go(func() {
			if err := run(life); err != nil {
				a.mu.Lock()
				a.readerErrs = append(a.readerErrs, name+": "+err.Error())
				a.mu.Unlock()
			}
		})
	}
	return nil
}

// closeTaps closes each tap started, once; a.mu is held.
func (a *countersAttempt) closeTaps() {
	if a.requests != nil {
		_ = a.requests.Close()
	}
	if a.replies != nil {
		_ = a.replies.Close()
	}
	if a.acks != nil {
		_ = a.acks.Close()
	}
	a.requests, a.replies, a.acks = nil, nil, nil
}

// stop ends the readers and the taps, once the comparison is written.
func (a *countersAttempt) stop() {
	a.mu.Lock()
	cancel := a.stopReaders
	a.stopReaders = nil
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	a.readers.Wait()
	a.mu.Lock()
	a.closeTaps()
	a.mu.Unlock()
}

// afterPrograms takes the baseline scrape, after the programs start and before any load, and
// starts the probe where the run makes the probe stops. A failed scrape is kept as missing
// evidence; a probe that does not start fails the run, whose stops it was for.
func (a *countersAttempt) afterPrograms(ctx context.Context) error {
	metrics, err := a.driver.Scrape(ctx)
	a.mu.Lock()
	a.baseline = metrics
	if err != nil {
		a.baselineErr = err.Error()
	}
	a.mu.Unlock()
	if len(a.stopsByPhase) == 0 {
		return nil
	}
	start, scrapes := a.driver.Probe()
	if start == nil || scrapes == nil {
		return errors.New("counters: the run makes probe stops, and the driver starts no probe")
	}
	// Each generation's process is kept for its lines, which the paced probe holds only while it runs.
	starter := func(ctx context.Context, generation int) (*ProbeProcess, error) {
		process, err := start(ctx, generation)
		if process != nil {
			a.mu.Lock()
			a.probeProcesses[generation] = process
			a.mu.Unlock()
		}
		return process, err
	}
	stops := ProbeStops{Clock: a.clock, Scrapes: scrapes}
	paced, _, err := stops.StartProbe(context.WithoutCancel(ctx), starter)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.probeStops, a.paced = stops, paced
	if err != nil {
		a.probeErr = err.Error()
		return fmt.Errorf("counters: the probe: %w", err)
	}
	return nil
}

// atPhase scrapes every program as phase starts, and starts the probe stop the phase makes, from
// the probe's line mark now; the stop runs through the phase on its own.
func (a *countersAttempt) atPhase(ctx context.Context, phase string) error {
	at := a.clock.Now()
	metrics, err := a.driver.Scrape(ctx)
	mark := CountersPhaseScrape{Phase: phase, At: at, Metrics: metrics}
	if err != nil {
		mark.Error = err.Error()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.phases = append(a.phases, mark)
	stop, ok := a.stopsByPhase[phase]
	if !ok {
		return nil
	}
	if a.paced == nil {
		return fmt.Errorf("counters: phase %s makes the probe stop %s, and no probe runs", phase, stop)
	}
	from := a.paced.Current().Lines.Mark()
	life := context.WithoutCancel(ctx)
	a.stopsRunning.Go(func() {
		record := a.runStop(life, stop, from)
		a.mu.Lock()
		a.stops = append(a.stops, record)
		a.mu.Unlock()
	})
	return nil
}

// runStop is one probe stop of probe_control.go.
func (a *countersAttempt) runStop(ctx context.Context, stop string, from LineMark) ProbeStopRecord {
	s, paced := a.probeStops, a.paced
	switch stop {
	case stopRolePath:
		return s.RolePath(ctx, paced.Current(), from)
	case stopBothPaths:
		return s.BothPaths(ctx, paced.Current(), from)
	case stopSends:
		return s.Sends(ctx, paced.Current(), from)
	case stopProcess:
		return s.ProcessEnd(ctx, paced, from)
	default:
		return s.LateReceipts(ctx, paced, from)
	}
}

// afterProducers runs the census case or the binding freshness case the knobs name, now that the
// profile's producers have stopped, through census_cases.go's and binding_gauge_cases.go's runs.
func (a *countersAttempt) afterProducers(ctx context.Context) error {
	stopped := a.clock.Now()
	if a.censusCase != "" {
		run, err := a.driver.CensusCase(a.censusCase)
		if err != nil {
			return fmt.Errorf("counters: census case %s: %w", a.censusCase, err)
		}
		if run.Case != a.censusCase {
			return fmt.Errorf("counters: the driver gave census case %q for the knob's %q", run.Case, a.censusCase)
		}
		run.ProducersStopped = stopped
		if run.Now == nil {
			run.Now = a.clock.Now
		}
		if run.Sleep == nil {
			run.Sleep = a.clock.Sleep
		}
		if run.StoreObject == nil {
			run.StoreObject = a.storeObject
		}
		record := run.Run(ctx)
		a.mu.Lock()
		a.census = &record
		a.mu.Unlock()
	}
	if a.gaugeCase != "" {
		run, err := a.driver.GaugeCase(a.gaugeCase)
		if err != nil {
			return fmt.Errorf("counters: binding freshness case %s: %w", a.gaugeCase, err)
		}
		if run.Case != a.gaugeCase {
			return fmt.Errorf("counters: the driver gave binding freshness case %q for the knob's %q", run.Case, a.gaugeCase)
		}
		if run.Now == nil {
			run.Now = a.clock.Now
		}
		if run.Sleep == nil {
			run.Sleep = a.clock.Sleep
		}
		if run.StoreObject == nil {
			run.StoreObject = a.storeObject
		}
		record := run.Run(ctx)
		a.mu.Lock()
		a.gauge = &record
		a.mu.Unlock()
	}
	return nil
}

// storeObject keeps one raw read of a case as a JSON object of the attempt, and answers its
// reference.
func (a *countersAttempt) storeObject(ctx context.Context, name string, data []byte) (ObjectRef, error) {
	return a.store.InsertOnce(ctx, name, "application/json", data)
}

// beforeEndStop waits for the probe stops, settles the run within its settle bound and takes the
// workload cut. A settle that fails is kept with its reason: the comparison is then incomplete.
func (a *countersAttempt) beforeEndStop(ctx context.Context) error {
	waited := make(chan struct{})
	go func() {
		a.stopsRunning.Wait()
		close(waited)
	}()
	select {
	case <-waited:
	case <-ctx.Done():
		return fmt.Errorf("counters: the probe stops had not ended by the work deadline: %w", ctx.Err())
	}
	if slices.Contains(a.run.Run.Checks, censusCheck) {
		a.mu.Lock()
		a.settleCensus = a.driver.SettleCensus()
		a.mu.Unlock()
	}
	s := Settle{Bound: a.run.Settle, Now: a.clock.Now, Sleep: a.clock.Sleep, Source: countersSettleSource{a}, Census: a.settleCensus}
	result := s.Run(ctx)
	a.mu.Lock()
	a.settle, a.cut = &result, a.clock.Now()
	a.mu.Unlock()
	return nil
}

// countersSettleSource is the settle's source: the fence side A's settle recorded, the driver's
// work and consumer-list reads, the observer's taps and the driver's scrape.
type countersSettleSource struct{ a *countersAttempt }

func (s countersSettleSource) Fence(ctx context.Context) (SettleFence, error) {
	return s.a.driver.Fence(ctx)
}

func (s countersSettleSource) LiveWork(ctx context.Context) (SettleWork, error) {
	return s.a.driver.LiveWork(ctx)
}

func (s countersSettleSource) ConsumerList(ctx context.Context) error {
	return s.a.driver.ConsumerList(ctx)
}

// TapSnapshot flushes every tap and counts the relevant events the acknowledgement tap has taken:
// each acknowledgement and consumer advisory. The API requests and replies count none, since the
// API fields wait for no background API silence ("Settle, then compare").
func (s countersSettleSource) TapSnapshot(ctx context.Context) (TapSnapshot, error) {
	a := s.a
	a.mu.Lock()
	requests, replies, acks := a.requests, a.replies, a.acks
	a.mu.Unlock()
	if requests == nil || replies == nil || acks == nil {
		return TapSnapshot{}, errors.New("the taps did not start")
	}
	snap := TapSnapshot{At: a.clock.Now(), Flushed: true}
	for _, flush := range []func(context.Context) error{requests.Flush, replies.Flush, acks.Flush} {
		if err := flush(ctx); err != nil {
			snap.Flushed = false
			return snap, err
		}
	}
	var taken int
	if err := acks.taken(func() { taken = len(acks.record) }); err != nil {
		snap.Flushed = false
		return snap, err
	}
	snap.Relevant = uint64(taken)
	return snap, nil
}

// Scrape is the driver's scrape, with each listener's census observation in a run that compares
// the census; the metrics of the last scrape are the settled cut's once the settle compares.
func (s countersSettleSource) Scrape(ctx context.Context) (SettleScrape, error) {
	a := s.a
	started := a.clock.Now()
	metrics, err := a.driver.Scrape(ctx)
	completed := a.clock.Now()
	if err != nil {
		return SettleScrape{}, err
	}
	a.mu.Lock()
	a.lastScrape = metrics
	a.mu.Unlock()
	scrape := SettleScrape{StartedAt: started, CompletedAt: completed}
	if a.settleCensus == nil {
		return scrape, nil
	}
	for _, m := range metrics {
		if m.Program != programListener {
			continue
		}
		if m.Error != "" {
			return SettleScrape{}, fmt.Errorf("%s's /metrics: %s", m.InstanceID, m.Error)
		}
		c, err := ObserveCensusScrape(m.InstanceID, m.Body, m.StartedAt, m.CompletedAt)
		if err != nil {
			return SettleScrape{}, err
		}
		scrape.Census = append(scrape.Census, c.Observation)
	}
	return scrape, nil
}

// runLifetimes is the program lifetime map of run: each generation of each program, with the
// identities the run file gives it, and the harness's observer identity.
func runLifetimes(run *EffectiveRun, observer HarnessObserverIdentity) (*ProgramLifetimes, error) {
	var generations []ProgramLifetime
	for _, p := range run.Run.Programs {
		for i, g := range p.Generations {
			generations = append(generations, ProgramLifetime{
				ProgramGeneration: ProgramGeneration{Program: p.Program, Generation: i + 1},
				MachineID:         p.MachineID, InstanceID: g.InstanceID, NATSUser: g.NATSUser,
				InboxPrefixes: []string{g.InboxPrefix}, ConnectionNames: []string{programConnectionName(p, g)},
			})
		}
	}
	return NewProgramLifetimes(generations, []HarnessObserverIdentity{observer})
}

// listenerMachines is each machine id of the run's listeners, once, in order.
func listenerMachines(run *EffectiveRun) []string {
	var machines []string
	for _, p := range run.Run.Programs {
		if p.Program == programListener && !slices.Contains(machines, p.MachineID) {
			machines = append(machines, p.MachineID)
		}
	}
	return machines
}

// beforeCounters is whether the run's listener build predates the delivery change.
func beforeCounters(run *EffectiveRun) bool {
	return slices.ContainsFunc(run.Run.Builds, func(b RunBuild) bool { return b.Program == programListener && b.BeforeCounters })
}

// admitNeverRelayed is the never-relayed admission (r7_evidence.go), from the finalized outputs,
// in a run of the variant unrelayed_plant; any other run plants no population and admits none.
func (a *countersAttempt) admitNeverRelayed(ctx context.Context, fin *FinalizationInput) (FinalizerResult, error) {
	variant := cmp.Or(a.run.Run.Variant, VariantNormal)
	if variant != VariantUnrelayedPlant {
		return FinalizerResult{Verdict: VerdictPass, Record: map[string]any{"variant": variant,
			"admission": "none: only a run of the variant " + VariantUnrelayedPlant + " plants a never-relayed population"}}, nil
	}
	reader, ok := fin.Store.(ObjectReader)
	if !ok {
		return FinalizerResult{}, errors.New("the attempt's store cannot be read back, so no listener's output can be read")
	}
	records := a.driver.Records()
	plant := slices.IndexFunc(records.Events, func(r EventRecord) bool { return r.Name == plantUnrelayedAtBindEvent })
	if plant < 0 {
		nr := NeverRelayed{PlantedIDs: []string{}, Arm: []NeverRelayedArm{}, Engaged: []NeverRelayedEngaged{}, Spool: []NeverRelayedSpool{},
			AdmissionStage: AdmissionPostDrain, EarlierRecords: []NeverRelayedRecord{}, Verdict: RowIncomplete,
			Failures: []string{"the run holds no record of " + plantUnrelayedAtBindEvent}}
		a.keepNeverRelayed(&nr)
		return FinalizerResult{Verdict: VerdictIncomplete, Record: map[string]any{"never_relayed": nr}}, nil
	}
	ev := plantEvidence(records.Events[plant])
	ev.Stage, ev.Outputs, ev.Reader = AdmissionPostDrain, fin.Outputs, reader
	ev.Listeners = listenerGenerations(a.run, fin.Outputs, records.Events[plant].StartedAt)
	nr := AdmitNeverRelayed(ctx, ev)
	a.keepNeverRelayed(&nr)
	verdict := VerdictIncomplete
	switch nr.Verdict {
	case RowPass:
		verdict = VerdictPass
	case RowFail:
		verdict = VerdictFail
	}
	return FinalizerResult{Verdict: verdict, Record: map[string]any{"never_relayed": nr}}, nil
}

func (a *countersAttempt) keepNeverRelayed(nr *NeverRelayed) {
	a.mu.Lock()
	a.neverRelayed = nr
	a.mu.Unlock()
}

// plantEvidence reads plant_unrelayed_at_bind's record: its planted ids, its old holder and
// replacement, each arm acknowledgement with the time the harness had it, the old holder's engaged
// report, and the sessions the restart moved.
func plantEvidence(r EventRecord) NeverRelayedEvidence {
	var ev NeverRelayedEvidence
	decodeField(r.Fields, "planted", &ev.Planted)
	decodeField(r.Fields, "old_instance_id", &ev.OldHolder)
	decodeField(r.Fields, "new_instance_id", &ev.Replacement)
	decodeField(r.Fields, "engaged", &ev.Engaged)
	decodeField(r.Fields, "moved_sessions", &ev.RestartMoves)
	var arms []plantArm
	decodeField(r.Fields, "arms", &arms)
	for _, arm := range arms {
		ev.Arms = append(ev.Arms, ArmAcknowledgement{Ack: arm.StartHoldAck, At: arm.AcknowledgedAt})
	}
	return ev
}

// decodeField decodes fields[name] into into through its JSON, leaving into as it is where the
// field is absent or does not decode.
func decodeField(fields map[string]any, name string, into any) {
	v, ok := fields[name]
	if !ok || v == nil {
		return
	}
	data, err := json.Marshal(v)
	if err == nil {
		_ = json.Unmarshal(data, into)
	}
}

// listenerGenerations is the run's spawn and exit inventory of listener generations: each
// generation with an output, whether its build had the relay log on at its launch (a build with
// the delivery change), and whether it ran when the plant armed at armedAt: started before it and
// not ended by then.
func listenerGenerations(run *EffectiveRun, outputs []ProcessOutput, armedAt time.Time) []ListenerGeneration {
	relayLog := !beforeCounters(run)
	var out []ListenerGeneration
	for _, o := range outputs {
		if o.Program != programListener {
			continue
		}
		live := o.StartedAt.Before(armedAt) && (o.WaitResult == nil || o.WaitResult.At.After(armedAt))
		out = append(out, ListenerGeneration{Instance: o.InstanceID, RelayLog: relayLog, LiveAtArm: live})
	}
	return out
}

// evidence is what the observer read of the run, with fin's finalized outputs where given: each
// missing or invalid input is named in the returned list.
func (a *countersAttempt) evidence(ctx context.Context, fin *FinalizationInput) (*CountersEvidence, []string) {
	a.mu.Lock()
	ev := &CountersEvidence{Run: a.run, Settle: a.settle, Baseline: a.baseline, Phases: slices.Clone(a.phases), Census: a.census, Gauge: a.gauge}
	requests, acks, stream, binding := a.requests, a.acks, a.stream, a.binding
	var missing []string
	if a.settle != nil && a.settle.State == SettleCompared {
		ev.Final = a.lastScrape
	}
	if a.baselineErr != "" {
		missing = append(missing, "the baseline scrape: "+a.baselineErr)
	}
	missing = append(missing, a.readerErrs...)
	if a.probeErr != "" {
		missing = append(missing, "the probe: "+a.probeErr)
	}
	a.mu.Unlock()
	ev.Records = a.driver.Records()
	switch {
	case ev.Settle == nil:
		missing = append(missing, "the settle: the run reached no settle before its end stop")
	case ev.Settle.State != SettleCompared:
		missing = append(missing, "the settle: "+ev.Settle.Reason)
	}
	if requests == nil || acks == nil || stream == nil || binding == nil {
		missing = append(missing, "the taps and readers: they did not start")
		return ev, missing
	}
	ev.Readings, ev.Binding = stream.Readings(), binding.Reads()
	obs, err := acks.Observe()
	if err == nil {
		err = acks.health().Check("the acknowledgement tap")
	}
	if err != nil {
		ev.AckErr = err
		missing = append(missing, "the acknowledgement tap: "+err.Error())
	} else {
		ev.Acks = &obs
	}
	if ev.Final != nil {
		served, err := servedSamples(ev.Final, ev.Baseline, a.allScrapes())
		if err != nil {
			missing = append(missing, "the settled scrape: "+err.Error())
		}
		ev.Served = served
	}
	if fin != nil {
		relay, problems := relayRecords(ctx, fin)
		ev.Relay = relay
		missing = append(missing, problems...)
	}
	return ev, missing
}

// allScrapes is every scrape the observer took: the baseline, each phase's and the last.
func (a *countersAttempt) allScrapes() [][]ProgramMetrics {
	a.mu.Lock()
	defer a.mu.Unlock()
	all := [][]ProgramMetrics{a.baseline}
	for _, p := range a.phases {
		all = append(all, p.Metrics)
	}
	return append(all, a.lastScrape)
}

// relayRecords reads every relay log record of each listener's finalized output, with its line.
func relayRecords(ctx context.Context, fin *FinalizationInput) ([]LocatedRecord, []string) {
	reader, ok := fin.Store.(ObjectReader)
	if !ok {
		return nil, []string{"the listeners' output: the attempt's store cannot be read back"}
	}
	var located []LocatedRecord
	var problems []string
	for _, o := range fin.Outputs {
		if o.Program != programListener {
			continue
		}
		for _, s := range o.Streams {
			data, err := ReconstructStream(ctx, reader, s)
			if err != nil {
				problems = append(problems, fmt.Sprintf("the %s of %s: %v", s.Stream, o.InstanceID, err))
				continue
			}
			_, records, err := ReadRelayLog(o.InstanceID, s.Stream, data)
			if err != nil {
				problems = append(problems, err.Error())
				continue
			}
			located = append(located, records...)
		}
	}
	return located, problems
}

// receiptsInput is the receipt comparison's input from ev, the taps and the driver's records, and
// each of its inputs that is missing: each session acknowledgement at the time the tap took it,
// and the open sets incomplete where one has no time, as is every comparison the brackets need
// where no side A event is read around.
func (a *countersAttempt) receiptsInput(ev *CountersEvidence) (ReceiptsInput, []string) {
	a.mu.Lock()
	lifetimes, replies := a.lifetimes, a.replies
	a.mu.Unlock()
	in := ReceiptsInput{
		Checks: slices.Clone(a.run.Run.Checks), BeforeCounters: beforeCounters(a.run), Processes: ev.Records.Processes,
		Lifetimes: lifetimes, Connz: connzPages(ev.Binding), Frames: ev.Records.Frames, Replies: ev.Records.Replies,
		Readings: ev.Readings, Expected: ev.Records.Expected, HarnessMoves: ev.Records.Moves, Controls: slices.Clone(a.run.Run.Harness.Controls),
		ForgetCaseSession: ev.Records.ForgetCaseSession,
	}
	in.Records, in.Lines = RecordLines(ev.Relay)
	in.BindingMoveRelays = BindingMoves(in.Records).TrueMoveRelays
	var missing []string
	problem := func(p string) {
		in.Taps.Problems = append(in.Taps.Problems, p)
		missing = append(missing, p)
	}
	if ev.Acks != nil {
		for _, s := range ev.Acks.SessionAcks {
			if s.Taken.IsZero() {
				problem(fmt.Sprintf("the acknowledgement on %s has no time the tap took it at", s.Subject))
				continue
			}
			in.Acks = append(in.Acks, ReceiptAck{SessionAck: s, At: s.Taken})
		}
	}
	if ev.AckErr != nil {
		problem("the acknowledgement tap: " + ev.AckErr.Error())
	}
	if replies != nil && lifetimes != nil && ev.Acks != nil {
		taken, err := replies.Replies()
		if err == nil {
			margin := time.Duration(ev.Binding.Clock().MarginS * float64(time.Second))
			in.Deliveries, err = ObservePulledDeliveries(lifetimes, taken, ev.Acks.Advisories, margin)
		}
		if err != nil {
			problem("the delivery tap: " + err.Error())
		}
	}
	if ev.Final != nil {
		in.FinalScrapeAt = ev.Settle.Cut.Scrape.CompletedAt
		in.Delivered = servedSum(ev.Served, cmdListener, receivedSeries, map[string]string{"outcome": bus.RelayReplyReceived})
	}
	return in, missing
}

// connzPages is every /connz page of the binding reads.
func connzPages(reads BindingReads) []ConnzRead {
	var out []ConnzRead
	for _, r := range reads {
		for _, c := range r.Connz {
			out = append(out, c.Pages...)
		}
	}
	return out
}

// servedSum is the sum over program's generations of series with labels at the settled scrape,
// nil where no generation served it.
func servedSum(served []ServedSample, program, series string, labels map[string]string) *float64 {
	var sum *float64
	for _, s := range served {
		if s.Program == program && s.Series == series && maps.Equal(s.Labels, labels) {
			if sum == nil {
				sum = new(0.0)
			}
			*sum += s.Value
		}
	}
	return sum
}

// comparatorPrograms are the comparator's names of the programs a run names otherwise.
var comparatorPrograms = map[string]string{programProbe: cmdProbe}

// servedSamples are the samples of final, the settled cut's scrape, each with its value at the
// baseline scrape and whether any scrape the observer took read a gauge above zero. A generation
// the baseline scrape did not read begins at zero (ServedSample.Baseline nil). A scrape that failed
// or whose body does not read is an error naming it, and gives no sample.
func servedSamples(final, baseline []ProgramMetrics, scrapes [][]ProgramMetrics) ([]ServedSample, error) {
	type key struct{ instance, series string }
	var problems []error
	read := func(m ProgramMetrics) (exposition, bool) {
		if m.Error != "" {
			problems = append(problems, fmt.Errorf("%s's /metrics: %s", m.InstanceID, m.Error))
			return exposition{}, false
		}
		exp, err := parseExposition(m.Body)
		if err != nil {
			problems = append(problems, fmt.Errorf("%s's /metrics: %w", m.InstanceID, err))
			return exposition{}, false
		}
		return exp, true
	}
	before := map[key]float64{}
	for _, m := range baseline {
		if exp, ok := read(m); ok {
			for _, s := range exp.samples {
				before[key{m.InstanceID, seriesName(s.name, s.labels)}] = s.value
			}
		}
	}
	above := map[key]bool{}
	for _, scrape := range scrapes {
		for _, m := range scrape {
			exp, err := parseExposition(m.Body)
			if m.Error != "" || err != nil {
				continue
			}
			for _, s := range exp.samples {
				if s.value > 0 {
					above[key{m.InstanceID, seriesName(s.name, s.labels)}] = true
				}
			}
		}
	}
	var out []ServedSample
	for _, m := range final {
		exp, ok := read(m)
		if !ok {
			continue
		}
		program := cmp.Or(comparatorPrograms[m.Program], m.Program)
		for _, s := range exp.samples {
			k := key{m.InstanceID, seriesName(s.name, s.labels)}
			sample := ServedSample{Program: program, InstanceID: m.InstanceID, Series: s.name, Labels: s.labels, Type: exp.typeOf(s.name), Value: s.value, AboveZero: above[k]}
			if v, ok := before[k]; ok {
				sample.Baseline = new(v)
			} else if slices.ContainsFunc(baseline, func(b ProgramMetrics) bool { return b.InstanceID == m.InstanceID && b.Error == "" }) {
				sample.Baseline = new(0.0)
			}
			out = append(out, sample)
		}
	}
	return out, errors.Join(problems...)
}

// typeOf is the type the exposition declares of sample's family: a histogram's for its _bucket,
// _count and _sum.
func (e exposition) typeOf(sample string) string {
	if t, ok := e.types[sample]; ok {
		return t
	}
	for _, part := range histogramParts {
		if family, ok := strings.CutSuffix(sample, part); ok && e.types[family] == "histogram" {
			return "histogram"
		}
	}
	return "untyped"
}

// countersHarnessValues gathers each source's harness values for CompareSeries. Where two sources
// give the value of one row, a series of a program with its labels and window (the receipts count
// every session's replies and outcomes from the transcripts, a lifecycle maker's sessions among
// them), both are compared: equal within the row's tolerance, the row compares the first and the
// record lists both sources; otherwise the row has no value and names both. None is kept silently.
type countersHarnessValues struct {
	values []HarnessValue
	index  map[string]int
	shared []countersSharedValue
}

// countersSharedValue is one row two sources or more gave the value of: each source with its
// value, and whether they agree within the row's tolerance.
type countersSharedValue struct {
	Series  string     `json:"series"`
	Window  string     `json:"window"`
	Sources []string   `json:"sources"`
	Values  []*float64 `json:"values"`
	Agree   bool       `json:"agree"`
}

func (h *countersHarnessValues) add(source string, values ...HarnessValue) {
	if h.index == nil {
		h.index = map[string]int{}
	}
	for _, v := range values {
		i, held := h.index[v.key()]
		if !held {
			h.index[v.key()] = len(h.values)
			h.values = append(h.values, v)
			h.shared = append(h.shared, countersSharedValue{Series: seriesName(v.Series, v.Labels), Window: v.Window, Sources: []string{source}, Values: []*float64{v.Value}})
			continue
		}
		s := &h.shared[i]
		s.Sources, s.Values = append(s.Sources, source), append(s.Values, v.Value)
		s.Agree = valuesAgree(h.values[i], v) && (len(s.Values) == 2 || s.Agree)
		if !s.Agree {
			first := h.values[i]
			h.values[i] = HarnessValue{Program: first.Program, InstanceID: first.InstanceID, Series: first.Series, Labels: first.Labels, Window: first.Window,
				ProgramValue: first.ProgramValue, Reason: fmt.Sprintf("the sources of this row's harness value disagree: %s", s.text())}
		}
	}
}

// sharedRows is each row two sources or more gave the value of.
func (h *countersHarnessValues) sharedRows() []countersSharedValue {
	return slices.DeleteFunc(slices.Clone(h.shared), func(s countersSharedValue) bool { return len(s.Sources) < 2 })
}

// text names each source with its value.
func (s countersSharedValue) text() string {
	parts := make([]string, len(s.Sources))
	for i, source := range s.Sources {
		value := "no value"
		if s.Values[i] != nil {
			value = fmt.Sprint(*s.Values[i])
		}
		parts[i] = source + " gives " + value
	}
	return strings.Join(parts, ", ")
}

// valuesAgree is whether a and b, two harness values of one row, are equal within the row's
// tolerance: a value class's rule holding one against the other, else equal values. A value that
// is missing, or a range, agrees with nothing.
func valuesAgree(a, b HarnessValue) bool {
	if a.Value == nil || b.Value == nil {
		return false
	}
	if row, ok := LookupComparatorRow(a.Program, a.Series, a.Labels, a.Window); ok && valueClass(row.Class) {
		return JudgeSeries(SeriesEvidence{Class: row.Class, Program: a.Value, Harness: b.Value}).Verdict == RowPass
	}
	return *a.Value == *b.Value
}

// writeComparison writes comparison: the receipts, the binding, the never-relayed population, the
// restart reasons and their windows, the lifecycle makers' feeds, the probe, each registered
// reader's values and section, the series counts at two session cardinalities and every series of
// the settled scrape. It sets results.json's comparison object once the record validates against
// comparison-v1, and stops the taps and readers. It passes where the record validates and the
// settle compared; otherwise it is incomplete with each missing input and each refusal.
func (a *countersAttempt) writeComparison(ctx context.Context, fin *FinalizationInput) (FinalizerResult, error) {
	defer a.stop()
	ev, missing := a.evidence(ctx, fin)
	run := a.run.Run
	checks := slices.DeleteFunc(slices.Clone(run.Checks), func(c string) bool { _, ok := CountersCheckClauses(c); return !ok && c != productionCheck })
	rec := NewComparisonRecord(checks, a.run.Observers, beforeCounters(a.run))
	var harness countersHarnessValues
	record := map[string]any{}

	in, receiptsMissing := a.receiptsInput(ev)
	missing = append(missing, receiptsMissing...)
	receipts := BuildReceipts(in)
	section, err := receipts.Section()
	if err != nil {
		return FinalizerResult{}, err
	}
	rec.Receipts, rec.NotAvailable = section, nonNilSlice(receipts.NotAvailable)
	harness.add("receipts.go", receipts.Harness...)

	if !rec.BeforeCounters {
		binding := CompareBinding(a.bindingEvidence(ev, in))
		if rec.Binding, err = json.Marshal(binding); err != nil {
			return FinalizerResult{}, err
		}
		harness.add("binding.go", binding.HarnessValue())
	}
	a.mu.Lock()
	neverRelayed := a.neverRelayed
	a.mu.Unlock()
	if neverRelayed != nil && !rec.BeforeCounters {
		if rec.NeverRelayed, err = json.Marshal(neverRelayed); err != nil {
			return FinalizerResult{}, err
		}
	}

	windows, windowRecords := restartWindows(run.Phases, ev)
	record["restart_windows"] = windowRecords
	restarts, err := ConsumerRestartValues(restartEvidence(ev, windows))
	if err != nil {
		missing = append(missing, "the restart reasons: "+err.Error())
	}
	harness.add("compare.go (restart reasons)", restarts...)
	harness.add("events_lifecycle.go (feeds)", lifecycleFeedValues(ev.Records.Events)...)

	if len(a.stopsByPhase) > 0 {
		if rec.Probe, err = a.probeRecord(ev.Records.EvaluatorIntervals); err != nil {
			return FinalizerResult{}, err
		}
	}
	sources := registeredValueSources()
	for _, name := range slices.Sorted(maps.Keys(sources)) {
		values, err := sources[name].Read(ev, rec)
		if err != nil {
			missing = append(missing, name+": "+err.Error())
		}
		harness.add(name, values...)
	}
	rec.Cardinality = cardinalityOf(run, ev)
	if ev.Gauge != nil {
		if err := NewBindingGaugeComparison(*ev.Gauge).Write(rec); err != nil {
			return FinalizerResult{}, err
		}
	}

	if ev.Final != nil {
		rows, err := CompareSeries(ev.Served, ev.Records.BaselineServed, harness.values)
		if err != nil {
			missing = append(missing, "the series: "+err.Error())
		}
		rec.Series = nonNilSlice(rows)
	}
	record["shared_values"] = nonNilSlice(harness.sharedRows())
	record["missing"] = nonNilSlice(missing)
	ext, err := rec.Extension()
	if err != nil {
		return FinalizerResult{}, err
	}
	if err := validateComparison(ext); err != nil {
		record["schema"] = err.Error()
		return FinalizerResult{Verdict: VerdictIncomplete, Record: record}, nil
	}
	a.driver.SetComparison(ext)
	if len(missing) > 0 {
		return FinalizerResult{Verdict: VerdictIncomplete, Record: record}, nil
	}
	return FinalizerResult{Verdict: VerdictPass, Record: record}, nil
}

// bindingEvidence is the binding comparison's input: every listener's relay log records, the
// driver's processes, the binding reads, the moved sessions' consumer reads, the advisories and
// deliveries the taps took, and the binding series the listeners served at the settled scrape.
func (a *countersAttempt) bindingEvidence(ev *CountersEvidence, in ReceiptsInput) BindingEvidence {
	b := BindingEvidence{Records: ev.Relay, Reads: ev.Binding, Consumers: ev.Records.Consumers, Deliveries: in.Deliveries, TapErr: ev.AckErr}
	if ev.Acks != nil {
		b.Advisories = ev.Acks.Advisories
	}
	for _, p := range ev.Records.Processes {
		b.Processes = append(b.Processes, BindingProcess{Instance: p.InstanceID, MachineID: p.MachineID, ProcessID: p.ProcessID, StoppedAt: p.KilledAt})
	}
	if ev.Final != nil {
		b.Series = servedSum(ev.Served, cmdListener, movesSeries, map[string]string{"kind": moveBinding})
	}
	return b
}

// probeRecord is comparison.probe (ProbeSection): the pacer's record, each stop's in the order of
// their phases, the evaluator's intervals (ProbeIntervalsOf), nil where the run has none, and the
// sends, receipts and overdue counts of each probe generation's lines (AddLines).
func (a *countersAttempt) probeRecord(intervals *EvaluatorIntervals) (json.RawMessage, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.paced == nil {
		return jsonNull, nil
	}
	stops := slices.Clone(a.stops)
	slices.SortStableFunc(stops, func(x, y ProbeStopRecord) int { return x.PhaseStartedAt.Compare(y.PhaseStartedAt) })
	section := ProbeSection{Pacer: a.paced.Record(), Stops: nonNilSlice(stops), Paths: []ProbePath{}}
	if intervals != nil {
		section.Intervals = ProbeIntervalsOf(*intervals)
	}
	for _, generation := range slices.Sorted(maps.Keys(a.probeProcesses)) {
		if lines := a.probeProcesses[generation].Lines; lines != nil {
			section.AddLines(generation, lines.All())
		}
	}
	return json.Marshal(section)
}

// restartEvidence is ConsumerRestartValues' input: the advisories the acknowledgement tap took,
// each reason's served value at the settled and the baseline scrape, and the windows.
func restartEvidence(ev *CountersEvidence, windows []RestartWindow) RestartEvidence {
	r := RestartEvidence{TapErr: ev.AckErr, Served: map[string]float64{}, Baseline: map[string]float64{}, Windows: windows}
	if ev.Acks != nil {
		r.Advisories = ev.Acks.Advisories
	} else if r.TapErr == nil {
		r.TapErr = errors.New("the acknowledgement tap gave no observation")
	}
	for _, s := range ev.Served {
		if s.Program == cmdListener && s.Series == restartSeries {
			reason := s.Labels[restartReasonLabel]
			r.Served[reason] += s.Value
			if s.Baseline != nil {
				r.Baseline[reason] += *s.Baseline
			}
		}
	}
	return r
}

// restartWindowRecord is one restart window as the comparison finalizer's record lists it: its
// reason and phase, its times, the restarts its maker made, the served values at its ends, every
// event of the window with the reasons it can make, and the contaminants among them.
type restartWindowRecord struct {
	Reason       string               `json:"reason"`
	Phase        string               `json:"phase"`
	From         time.Time            `json:"from"`
	To           *time.Time           `json:"to"`
	Made         int                  `json:"made"`
	ServedFrom   *float64             `json:"served_from"`
	ServedTo     *float64             `json:"served_to"`
	Events       []restartWindowEvent `json:"events"`
	Contaminants []string             `json:"contaminants"`
}

// restartWindowEvent is one event of a restart window and the restart reasons it can make.
type restartWindowEvent struct {
	Event     string    `json:"event"`
	StartedAt time.Time `json:"started_at"`
	Reasons   []string  `json:"reasons"`
}

// The restart reasons of envoy_session_consumer_restarts_total an event can make.
const (
	restartRedeliver = "redeliver"
	restartLost      = "lost"
	restartRepair    = "repair"
)

// restartReasonsOf is the restart reasons event can make (COUNTERS.md, "Consumer restart
// reasons"): a delete of a session's consumer by a maker, after which the session registers again,
// makes lost or repair; so does a kill, a stop or a start of a listener or a server, which moves or
// recreates consumers; a relay start that recreates a consumer with frames awaiting an
// acknowledgement makes redeliver. pause_relays makes redeliver alone. An event no catalogue names
// can make any reason, so it is never read as making none.
func restartReasonsOf(r EventRecord) []string {
	every := []string{restartLost, restartRepair, restartRedeliver}
	switch r.Name {
	case restartLostEvent, repairAtConfirmEvent, "new_delivery_epoch":
		return []string{restartLost, restartRepair}
	case pauseRelaysEvent, "reconnect_all":
		return []string{restartRedeliver}
	case "kill_delivering_replica", "rolling_restart", "kill_nats_server", "run_end_stop", plantUnrelayedAtBindEvent:
		return every
	case registrationRefusalEvent:
		var cause string
		decodeField(r.Params, "cause", &cause)
		if cause == "not_ready" {
			return every
		}
		return []string{}
	}
	if _, known := RegisteredEventMakers()[r.Name]; known || slices.Contains(sideAEventNames, r.Name) {
		return []string{}
	}
	return every
}

// restartWindows is the window of each restart reason the harness alone makes, lost and repair:
// the phase of the run that holds the reason's maker first, from its start scrape to the next
// phase's, or to the settled scrape for the last phase. Its served values are the reason's sum
// over the listeners at both ends; its restarts made are its maker's restarts whose CREATED
// advisory lies in it; its contaminants are its other events that can make its reason.
func restartWindows(phases []RunPhase, ev *CountersEvidence) ([]RestartWindow, []restartWindowRecord) {
	var windows []RestartWindow
	records := []restartWindowRecord{}
	for _, reason := range []string{restartLost, restartRepair} {
		maker := restartWindowMakers[reason]
		i := slices.IndexFunc(phases, func(p RunPhase) bool {
			return slices.ContainsFunc(p.Events, func(e PhaseEvent) bool { return e.Event == maker })
		})
		if i < 0 {
			continue
		}
		phase := phases[i].Name
		w := RestartWindow{Reason: reason, Contaminants: []string{}}
		rec := restartWindowRecord{Reason: reason, Phase: phase, Events: []restartWindowEvent{}, Contaminants: []string{}}
		start := slices.IndexFunc(ev.Phases, func(s CountersPhaseScrape) bool { return s.Phase == phase })
		var to *time.Time
		var end []ProgramMetrics
		switch {
		case i+1 < len(phases):
			if next := slices.IndexFunc(ev.Phases, func(s CountersPhaseScrape) bool { return s.Phase == phases[i+1].Name }); next >= 0 {
				to, end = new(ev.Phases[next].At), ev.Phases[next].Metrics
				if ev.Phases[next].Error != "" {
					end = nil
				}
			}
		case ev.Final != nil:
			to, end = new(ev.Settle.Cut.Scrape.StartedAt), ev.Final
		}
		if start >= 0 {
			w.From, rec.From = ev.Phases[start].At, ev.Phases[start].At
			if ev.Phases[start].Error == "" {
				w.ServedFrom = restartServed(ev.Phases[start].Metrics, reason)
			}
		}
		if to != nil {
			w.To, rec.To = *to, to
			w.ServedTo = restartServed(end, reason)
		}
		for _, r := range ev.Records.Events {
			if !inWindow(r, phase, w.From, w.To) {
				continue
			}
			reasons := restartReasonsOf(r)
			rec.Events = append(rec.Events, restartWindowEvent{Event: r.Name, StartedAt: r.StartedAt, Reasons: reasons})
			switch {
			case r.Name == maker:
				w.Made += madeRestarts(r, w.From, w.To)
			case slices.Contains(reasons, reason) && !slices.Contains(w.Contaminants, r.Name):
				w.Contaminants = append(w.Contaminants, r.Name)
			}
		}
		if start < 0 || to == nil {
			w.ServedFrom, w.ServedTo = nil, nil
		}
		rec.Made, rec.ServedFrom, rec.ServedTo, rec.Contaminants = w.Made, w.ServedFrom, w.ServedTo, w.Contaminants
		windows, records = append(windows, w), append(records, rec)
	}
	return windows, records
}

// inWindow is whether event record r belongs to the window of phase from from to to: the record
// names the phase, or, naming none, began inside the window.
func inWindow(r EventRecord, phase string, from, to time.Time) bool {
	if r.Phase != nil {
		return *r.Phase == phase
	}
	return !from.IsZero() && !r.StartedAt.Before(from) && (to.IsZero() || r.StartedAt.Before(to))
}

// madeRestarts is the restarts restart_lost's or repair_at_confirm's record r made in the window:
// each restart or repair whose consumer's CREATED advisory it recorded, timed inside the window.
func madeRestarts(r EventRecord, from, to time.Time) int {
	var restarts []struct {
		ConsumerCreated *ConsumerAdvisory `json:"consumer_created"`
	}
	decodeField(r.Fields, "restarts", &restarts)
	var repairs []struct {
		ConsumerCreated *ConsumerAdvisory `json:"consumer_created"`
	}
	decodeField(r.Fields, "repairs", &repairs)
	made := 0
	for _, c := range append(restarts, repairs...) {
		if c.ConsumerCreated == nil {
			continue
		}
		at := c.ConsumerCreated.Timestamp
		if !at.Before(from) && (to.IsZero() || !at.After(to)) {
			made++
		}
	}
	return made
}

// restartServed is reason's restarts summed over the listeners of one scrape, nil where a
// listener's scrape failed or does not read. A listener that serves no sample of the reason has
// counted none in its life: the counter's labelled series is served from its first restart.
func restartServed(scrape []ProgramMetrics, reason string) *float64 {
	if scrape == nil {
		return nil
	}
	sum := 0.0
	for _, m := range scrape {
		if m.Program != programListener {
			continue
		}
		if m.Error != "" {
			return nil
		}
		exp, err := parseExposition(m.Body)
		if err != nil {
			return nil
		}
		for _, s := range exp.samples {
			if s.name == restartSeries && s.labels[restartReasonLabel] == reason {
				sum += s.value
			}
		}
	}
	return &sum
}

// lifecycleFeedValues are the lifecycle makers' counts (events_lifecycle.go, feeds), summed by
// series and labels over every record that feeds them. A feed with no count is a series the
// comparator reads from its sessions' transcripts, which the owed-age reader gives.
func lifecycleFeedValues(events []EventRecord) []HarnessValue {
	sums := map[string]*HarnessValue{}
	var order []string
	for _, r := range events {
		var feeds []LifecycleFeed
		decodeField(r.Fields, "feeds", &feeds)
		for _, f := range feeds {
			if f.Value == nil {
				continue
			}
			v := HarnessValue{Program: cmdListener, Series: f.Series, Labels: nonNilMap(f.Labels)}
			k := v.key()
			if sums[k] == nil {
				v.Value = new(0.0)
				sums[k] = &v
				order = append(order, k)
			}
			*sums[k].Value += *f.Value
		}
	}
	out := make([]HarnessValue, 0, len(order))
	for _, k := range order {
		out = append(out, *sums[k])
	}
	return out
}

// cardinalityOf is comparison.cardinality of a run of h-v-traffic that reads the series counts at
// two session cardinalities: the phase whose live_sessions axis is above 1, and the phase before
// it. The low phase's samples are the scrape taken as the high phase started, the high phase's the
// settled scrape; each phase's live sessions and offered values are its script's, as the driver
// offered them. A run that reads no series counts has none.
func cardinalityOf(run RunFile, ev *CountersEvidence) *Cardinality {
	if !slices.Contains(run.Checks, trafficCheck) {
		return nil
	}
	high := slices.IndexFunc(run.Phases, func(p RunPhase) bool { return p.Axes["live_sessions"] > 1 })
	if high < 1 {
		return nil
	}
	phaseOf := func(name string) CardinalityRun {
		c := CardinalityRun{Phase: name, Offered: []CardinalityOffered{}}
		if i := slices.IndexFunc(ev.Records.Phases, func(p CountersPhase) bool { return p.Name == name }); i >= 0 {
			c.LiveSessions, c.Offered = ev.Records.Phases[i].LiveSessions, nonNilSlice(ev.Records.Phases[i].Offered)
		}
		return c
	}
	var lowSamples, highSamples []ServedSample
	if i := slices.IndexFunc(ev.Phases, func(s CountersPhaseScrape) bool { return s.Phase == run.Phases[high].Name }); i >= 0 && ev.Phases[i].Error == "" {
		if samples, err := servedSamples(ev.Phases[i].Metrics, nil, nil); err == nil {
			lowSamples = nonNilSlice(samples)
		}
	}
	if ev.Final != nil {
		highSamples = nonNilSlice(ev.Served)
	}
	c := CardinalityRecord(phaseOf(run.Phases[high-1].Name), lowSamples, phaseOf(run.Phases[high].Name), highSamples)
	return &c
}

// The schemas the comparison record validates against, which refer to each other by $id.
//
//go:embed testdata/comparison-v1.schema.json testdata/api-catalogue-v1.schema.json testdata/api-proof-v1.schema.json
var comparisonSchemaFiles embed.FS

var comparisonValidator = sync.OnceValues(func() (*jsonschema.Schema, error) {
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	for _, s := range []struct{ file, id string }{
		{"testdata/comparison-v1.schema.json", "urn:envoyload:comparison-v1"},
		{"testdata/api-catalogue-v1.schema.json", "urn:envoyload:api-catalogue-v1"},
		{"testdata/api-proof-v1.schema.json", "urn:envoyload:api-proof-v1"},
	} {
		data, err := comparisonSchemaFiles.ReadFile(s.file)
		if err != nil {
			return nil, err
		}
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		if err := compiler.AddResource(s.id, doc); err != nil {
			return nil, err
		}
	}
	return compiler.Compile("urn:envoyload:comparison-v1")
})

// validateComparison is comparison-v1's refusal of ext, nil where it takes it.
func validateComparison(ext ExtensionObject) error {
	schema, err := comparisonValidator()
	if err != nil {
		return fmt.Errorf("comparison-v1 does not compile: %w", err)
	}
	data, err := json.Marshal(ext)
	if err != nil {
		return err
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		return err
	}
	return schema.Validate(value)
}
