package envoyload

// counters_observer.go is side B's observer, counters (COUNTERS.md, "Interfaces side B adds
// through"; "The comparison record"). It starts the taps, the frame tap, the stream reader and the
// binding reads before any compared program starts; it scrapes each program once the programs run,
// as each phase starts and every 10 seconds between the programs' start and the end stop, each
// scrape after a sample of the request tap; it runs the census case, the binding freshness case or
// the probe stops a knob names at the time "Run rules of side B" gives, the stops on the run's
// probe control; it settles the run before the end stop; and its finalizers, in order, admit the
// never-relayed population (a run of the variant unrelayed_plant), compare every shutdown relay end
// (ShutdownRelayEndFinalizer) and write the comparison object, every section its run makes.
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
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/alertrules"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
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
	"no settle reads; no session driver's records; no census or binding freshness case parts; no probe control; no server logs; no " +
	"reader of the results folder; and no way to write results.json's comparison")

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
	// Probe is the run's probe control (ProbeControl, as EventContext.Probe gives it), nil where
	// the run names no probe, and the lastScrape times the evaluator's Prometheus reported for each
	// generation's target (ProbeStops.Scrapes).
	Probe() (ProbeControl, func(generation int) []time.Time)
	// ServerLogs is each NATS server's log as the collector read it, in parts (ServerLogPart),
	// read whole by the finalization: each server's last part reaches the file's end after the
	// server's process exited.
	ServerLogs(ctx context.Context) ([]ServerLogPart, error)
	// Results is a read-only reader of the run's results folder, nil where there is none.
	Results() CountersResults
	// SetComparison sets results.json's comparison object.
	SetComparison(ext ExtensionObject)
}

// CountersResults is a read-only reader of the results folder a run writes into: each run it
// holds, and a run's newest attempt as APIProofRun gives it (its end record, the results.json
// object with its generation, size and SHA-256, and a reader of the attempt's folder, whose
// artifacts it holds). The comparison writer reads the same-head h-v-api-accounting proof through
// it.
type CountersResults interface {
	Runs(ctx context.Context) ([]string, error)
	NewestAttempt(ctx context.Context, run string) (APIProofRun, error)
}

// CountersCluster is the run's cluster as the observer reads it: a connection of the observer
// user to the run's observer_server, a user of its own that side A's auth.go adds only in a run
// with an observer other than core, with an inbox prefix of its own, which may subscribe $JS.API.>,
// $JS.ACK.>, the consumer advisories, every generation's inbox prefix and every session's relay
// subject (bus.DeliverSubjectPrefix), publish the taps' markers there, and send JetStream API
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
// the baseline build of each program serves, by program; and the run's evaluator's record, nil
// where the run starts no evaluator, whose rendered rules file (RulesRendered) the finalization can
// still read. Beside them, the record of the harness's own ledgers:
//   - States: each session's state in the listener's registry over the run, as the session driver
//     knows it (registrations, silences, reaps);
//   - Owed: the messages the harness owes each session, sent or not, which the full owed-age rule
//     reads;
//   - ListenerBuild: the listener build's commit, its served-series list at that commit and what
//     its docs give of the full owed-age gauge, which only the driver's build step reads;
//   - Stored: every message the independent ordered stream consumer read, with its family;
//   - RoleSends: each role send the harness made, by path, caller class and caller;
//   - Ledger: the registration and role ledger's count of each label set of the live-session and
//     role gauges, by listener generation, as it changed;
//   - Stopping: when the driver sent each listener generation it stopped its SIGTERM;
//   - Operations: the evidence of each event that settles an API operation.
type CountersRecords struct {
	Frames            []ReceiptFrame
	Replies           []ReceiptReply
	Processes         []RelayProcess
	Events            []EventRecord
	Moves             []HarnessMove
	Expected          []ExpectedRecord
	Consumers         []BindingConsumerRead
	Phases            []CountersPhase
	ForgetCaseSession string
	BaselineServed    map[string][]string
	Evaluator         *EvaluatorRecord
	States            []OwedStateSpan
	Owed              []OwedInterval
	ListenerBuild     *OwedAgeBuild
	Stored            []StoredMessage
	RoleSends         []RoleSend
	Ledger            []CountersLedgerCount
	Stopping          map[string]time.Time
	Operations        []APIOperationEvidence
}

// CountersLedgerCount is the harness's ledger count, from At on, of one label set of
// envoy_live_sessions (its sessions registered with the listener generation, by plugin and plugin
// version) or envoy_roles_held (its roles), for one listener generation.
type CountersLedgerCount struct {
	InstanceID string
	At         time.Time
	Series     string
	Labels     map[string]string
	Count      float64
}

// CountersPhase is one phase as its script offered it: its live sessions and each value of a
// label kept whole its drivers offered.
type CountersPhase struct {
	Name         string
	LiveSessions *float64
	Offered      []CardinalityOffered
}

// CountersEvidence is what the comparison writer read of one run: the run; the settle; the
// baseline scrape, each phase's start scrape, the observer's own 10-second rounds and the settled
// cut's scrape; the served samples of that cut; the driver's records; every listener's relay log
// records; the stream readings; the binding reads; the acknowledgement tap's observation, nil
// where it is incomplete (AckErr); the census and binding freshness cases' records; and each
// listener output stream read whole, with whether every one of them read.
type CountersEvidence struct {
	Run      *EffectiveRun
	Settle   *SettleResult
	Baseline []ProgramMetrics
	Phases   []CountersPhaseScrape
	Rounds   []CountersRound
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

	outputs      []listenerOutput
	outputsWhole bool
}

// CountersPhaseScrape is the scrape the observer took as a phase started, or its error.
type CountersPhaseScrape struct {
	Phase   string
	At      time.Time
	Metrics []ProgramMetrics
	Error   string
}

// CountersRound is one of the observer's own scrape rounds: when it began, and each program's
// /metrics answer, or the error of a scrape that failed.
type CountersRound struct {
	At      time.Time
	Metrics []ProgramMetrics
	Error   string
}

// countersRoundInterval is the pace of the observer's own scrape rounds, the driver's 10-second
// scrapes of COUNTERS.md ("Exercised", "The oldest owed age").
const countersRoundInterval = 10 * time.Second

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
// and readers before the programs, the baseline scrape, the scrape rounds and the probe once they
// run, a scrape and any probe stop at each phase's start, the census or binding freshness case
// once the producers stop, and the end of the rounds and the settle before the end stop.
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
	a.store, a.harnessCommit = oc.Recorder.Store, oc.Recorder.Harness.Commit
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
	// read its record names, and the API section each cut's answer; read back, it holds the
	// probe's spooled output.
	store ObjectStore
	// harnessCommit is the run's harness commit, whose h-v-api-accounting proof the API section
	// needs.
	harnessCommit string

	censusCase, gaugeCase string
	stopsByPhase          map[string]string

	// scrapeMu orders the scrapes, so each one's request tap sample comes just before it.
	scrapeMu sync.Mutex

	mu            sync.Mutex
	lifetimes     *ProgramLifetimes
	observer      HarnessObserverIdentity
	servers       []string
	requests      *RequestTap
	subscribedAt  time.Time
	replies       *ReplyTap
	acks          *AckTap
	frames        *FrameTap
	frameHealth   []tapHealthAt
	stream        *StreamReader
	binding       *BindingReader
	stopReaders   context.CancelFunc
	readers       sync.WaitGroup
	readerErrs    []string
	baseline      []ProgramMetrics
	baselineErr   string
	phases        []CountersPhaseScrape
	rounds        []CountersRound
	apiScrapes    []APIScrape
	stopRounds    context.CancelFunc
	roundsRunning sync.WaitGroup
	census        *CensusCaseRecord
	gauge         *GaugeCaseRecord
	probe         ProbeControl
	probeStops    ProbeStops
	paced         *PacedProbe
	probeErr      string
	stops         []countersStop
	stopsRunning  sync.WaitGroup
	settle        *SettleResult
	lastScrape    []ProgramMetrics
	cut           time.Time
	neverRelayed  *NeverRelayed
}

// tapHealthAt is what a tap had lost by a moment (TapHealth), read at it.
type tapHealthAt struct {
	At     time.Time
	Health TapHealth
}

// newCountersAttempt reads the knobs of side B's run rules: census_case, gauge_case and
// probe_stops, which the run rules have already checked.
func newCountersAttempt(run *EffectiveRun, d CountersDriver, clk clock.Clock) (*countersAttempt, error) {
	a := &countersAttempt{run: run, driver: d, clock: clk, stopsByPhase: map[string]string{}}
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

// start starts the taps, the frame tap, the stream reader and the binding reads, in that order,
// each with one reading taken before it returns, so every compared program's first request,
// delivery, frame and bind fall inside them. The readers run on a lifetime of their own, past the
// work deadline, through the finalizers.
func (a *countersAttempt) start(ctx context.Context) (err error) {
	c := a.driver.Cluster()
	switch {
	case c.Conn == nil:
		return errors.New("counters: the cluster gives no connection to the observer_server")
	case c.Connz == nil || c.Varz == nil || len(c.Servers) == 0:
		return errors.New("counters: the cluster gives no server, /connz or /varz read for the binding reads")
	}
	lifetimes, err := runLifetimes(a.run, c.Observer, nil)
	if err != nil {
		return fmt.Errorf("counters: %w", err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.lifetimes, a.observer, a.servers = lifetimes, c.Observer, slices.Clone(c.Servers)
	defer func() {
		if err != nil {
			a.closeTaps()
		}
	}()
	if a.requests, err = StartRequestTap(c.Conn, lifetimes); err != nil {
		return fmt.Errorf("counters: the request tap: %w", err)
	}
	a.subscribedAt = a.clock.Now()
	if a.replies, err = StartReplyTap(c.Conn, lifetimes); err != nil {
		return fmt.Errorf("counters: the reply tap: %w", err)
	}
	if a.acks, err = StartAckTap(c.Conn); err != nil {
		return fmt.Errorf("counters: the acknowledgement tap: %w", err)
	}
	if a.frames, err = StartFrameTap(c.Conn); err != nil {
		return fmt.Errorf("counters: the frame tap: %w", err)
	}
	a.frameHealth = []tapHealthAt{{At: a.clock.Now(), Health: a.frames.Health()}}
	a.stream = NewStreamReader(StreamInfoOf(c.Conn, bus.Stream), a.clock.Now, a.clock.Sleep)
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
	if a.frames != nil {
		_ = a.frames.Close()
	}
	a.requests, a.replies, a.acks, a.frames = nil, nil, nil, nil
}

// stop ends the scrape rounds, the readers and the taps, once the comparison is written.
func (a *countersAttempt) stop() {
	a.endRounds()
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

// scrape reads every program generation's /metrics through the driver, just after the request
// tap's sample of the requests it recorded so far, and keeps both as one round of the API
// section's cuts. Scrapes run one at a time.
func (a *countersAttempt) scrape(ctx context.Context) ([]ProgramMetrics, error) {
	a.scrapeMu.Lock()
	defer a.scrapeMu.Unlock()
	before := a.requestSample(ctx)
	metrics, err := a.driver.Scrape(ctx)
	a.mu.Lock()
	a.apiScrapes = append(a.apiScrapes, APIScrape{Before: before, Metrics: metrics})
	a.mu.Unlock()
	return metrics, err
}

// requestSample is the request tap's count of the requests it recorded under each prefix once a
// flush returned, with why it may have lost requests by then; nil where the tap did not start.
func (a *countersAttempt) requestSample(ctx context.Context) *APIRecorderSample {
	a.mu.Lock()
	requests := a.requests
	a.mu.Unlock()
	if requests == nil {
		return nil
	}
	s := &APIRecorderSample{StartedAt: a.clock.Now()}
	if err := requests.Flush(ctx); err != nil {
		s.Lost = fmt.Errorf("the request tap's flush: %w", err)
	}
	s.Counts, s.EndedAt = requests.Counts(), a.clock.Now()
	if err := requests.Health().Check("request tap"); err != nil && s.Lost == nil {
		s.Lost = err
	}
	return s
}

// startRounds takes a scrape round before it returns, so the first is the programs' start's, and
// then one every countersRoundInterval, each with the frame tap's health once it ended, until
// endRounds; a scrape endRounds cut short is no round.
func (a *countersAttempt) startRounds(ctx context.Context) {
	life, cancel := context.WithCancel(context.WithoutCancel(ctx))
	a.mu.Lock()
	a.stopRounds = cancel
	a.mu.Unlock()
	at := a.clock.Now()
	a.takeRound(life, at)
	a.roundsRunning.Go(func() {
		for a.clock.Sleep(life, at.Add(countersRoundInterval).Sub(a.clock.Now())) == nil {
			at = a.clock.Now()
			a.takeRound(life, at)
		}
	})
}

// takeRound takes the scrape round that began at at, unless life ended during its scrape.
func (a *countersAttempt) takeRound(life context.Context, at time.Time) {
	metrics, err := a.scrape(life)
	if life.Err() != nil {
		return
	}
	round := CountersRound{At: at, Metrics: metrics}
	if err != nil {
		round.Error = err.Error()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.rounds = append(a.rounds, round)
	if a.frames != nil {
		a.frameHealth = append(a.frameHealth, tapHealthAt{At: a.clock.Now(), Health: a.frames.Health()})
	}
}

// endRounds ends the scrape rounds and waits for the one in flight.
func (a *countersAttempt) endRounds() {
	a.mu.Lock()
	cancel := a.stopRounds
	a.stopRounds = nil
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	a.roundsRunning.Wait()
}

// afterPrograms takes the baseline scrape, after the programs start and before any load, starts
// the scrape rounds, and starts the stops' paced probe on the run's probe control where the run
// makes the probe stops: its first process is the generation the run started (ProbeStarterOf). A
// failed scrape is kept as missing evidence; a probe that does not start fails the run, whose stops
// it was for.
func (a *countersAttempt) afterPrograms(ctx context.Context) error {
	metrics, err := a.scrape(ctx)
	a.mu.Lock()
	a.baseline = metrics
	if err != nil {
		a.baselineErr = err.Error()
	}
	a.mu.Unlock()
	a.startRounds(ctx)
	if len(a.stopsByPhase) == 0 {
		return nil
	}
	control, scrapes := a.driver.Probe()
	if control == nil || scrapes == nil {
		return errors.New("counters: the run makes probe stops, and the driver gives no probe control")
	}
	reader, ok := a.store.(ObjectReader)
	if !ok {
		return errors.New("counters: the attempt's store cannot be read back, so no probe generation's spooled output can be followed")
	}
	stops := ProbeStops{Clock: a.clock, Scrapes: scrapes}
	paced, _, err := stops.StartProbe(context.WithoutCancel(ctx), ProbeStarterOf(control, a.clock, reader))
	a.mu.Lock()
	defer a.mu.Unlock()
	a.probe, a.probeStops, a.paced = control, stops, paced
	if err != nil {
		a.probeErr = err.Error()
		return fmt.Errorf("counters: the probe: %w", err)
	}
	return nil
}

// countersStop is one probe stop's record and the phase that made it.
type countersStop struct {
	Phase  string
	Record ProbeStopRecord
}

// atPhase scrapes every program as phase starts, and starts the probe stop the phase makes, from
// the probe's line mark now; the stop runs through the phase on its own.
func (a *countersAttempt) atPhase(ctx context.Context, phase string) error {
	at := a.clock.Now()
	metrics, err := a.scrape(ctx)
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
		a.stops = append(a.stops, countersStop{Phase: phase, Record: record})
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

// beforeEndStop ends the scrape rounds, waits for the probe stops, settles the run within its
// settle bound and takes the workload cut. A settle that fails is kept with its reason: the
// comparison is then incomplete.
func (a *countersAttempt) beforeEndStop(ctx context.Context) error {
	a.endRounds()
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

// Scrape is the observer's scrape (countersAttempt.scrape), with each listener's census
// observation in a run that compares the census; the metrics of the last scrape are the settled
// cut's once the settle compares.
func (s countersSettleSource) Scrape(ctx context.Context) (SettleScrape, error) {
	a := s.a
	started := a.clock.Now()
	metrics, err := a.scrape(ctx)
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
// identities the run file gives it and, from started, the host's reading before its exec, and the
// harness's observer identity.
func runLifetimes(run *EffectiveRun, observer HarnessObserverIdentity, started map[string]time.Time) (*ProgramLifetimes, error) {
	var generations []ProgramLifetime
	for _, p := range run.Run.Programs {
		for i, g := range p.Generations {
			generations = append(generations, ProgramLifetime{
				ProgramGeneration: ProgramGeneration{Program: p.Program, Generation: i + 1},
				MachineID:         p.MachineID, InstanceID: g.InstanceID, NATSUser: g.NATSUser,
				InboxPrefixes: []string{g.InboxPrefix}, ConnectionNames: []string{programConnectionName(p, g)}, Started: started[g.InstanceID],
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
	ev := &CountersEvidence{Run: a.run, Settle: a.settle, Baseline: a.baseline, Phases: slices.Clone(a.phases), Rounds: slices.Clone(a.rounds), Census: a.census, Gauge: a.gauge}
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
		var problems []string
		ev.outputs, problems = listenerOutputs(ctx, fin)
		ev.outputsWhole = len(problems) == 0
		missing = append(missing, problems...)
		ev.Relay, problems = relayRecords(ev.outputs)
		missing = append(missing, problems...)
	}
	return ev, missing
}

// allScrapes is every scrape the observer took: the baseline, each phase's, each round's and the
// last.
func (a *countersAttempt) allScrapes() [][]ProgramMetrics {
	a.mu.Lock()
	defer a.mu.Unlock()
	all := [][]ProgramMetrics{a.baseline}
	for _, p := range a.phases {
		all = append(all, p.Metrics)
	}
	for _, r := range a.rounds {
		all = append(all, r.Metrics)
	}
	return append(all, a.lastScrape)
}

// listenerOutput is one output stream of a listener generation, read whole from its finalized
// spool.
type listenerOutput struct {
	Instance, Stream string
	Data             []byte
}

// listenerOutputs reads every stream of each listener's finalized output, naming each that does
// not read.
func listenerOutputs(ctx context.Context, fin *FinalizationInput) ([]listenerOutput, []string) {
	reader, ok := fin.Store.(ObjectReader)
	if !ok {
		return nil, []string{"the listeners' output: the attempt's store cannot be read back"}
	}
	var out []listenerOutput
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
			out = append(out, listenerOutput{Instance: o.InstanceID, Stream: s.Stream, Data: data})
		}
	}
	return out, problems
}

// relayRecords reads every relay log record of each listener output, with its line.
func relayRecords(outputs []listenerOutput) ([]LocatedRecord, []string) {
	var located []LocatedRecord
	var problems []string
	for _, o := range outputs {
		_, records, err := ReadRelayLog(o.Instance, o.Stream, o.Data)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		located = append(located, records...)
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
// restart reasons and their windows, the lifecycle makers' feeds, the oldest owed age, the probe,
// the alert rows, the per-minute readings, the role-send log, the binding gauges' harness values,
// the census, the series counts at two session cardinalities, the API section and every series of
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
	listeners := owedListeners(a.run, fin)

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

	owedIn, frames, owedMissing := a.owedAgeInput(ctx, ev, in, listeners)
	missing = append(missing, owedMissing...)
	owedAge := BuildOwedAge(owedIn)
	if rec.OwedAge, err = owedAge.Section(); err != nil {
		return FinalizerResult{}, err
	}
	harness.add("owed_age.go", owedAge.Harness...)

	if len(a.stopsByPhase) > 0 {
		var problems []string
		if rec.Probe, problems, err = a.probeRecord(ctx, ev.Records.Evaluator); err != nil {
			return FinalizerResult{}, err
		}
		missing = append(missing, problems...)
	}
	alerts, problems := a.alertRows(ev)
	rec.Alerts = nonNilSlice(alerts)
	missing = append(missing, problems...)
	if !rec.BeforeCounters && slices.Contains(run.Checks, countersValuesCheck) {
		var firsts []FirstReceipt
		if receipts.Record != nil {
			firsts = receipts.Record.Receipts
		}
		rec.Minutes = nonNilSlice(minuteReadingsOf(ev, firsts, frames, owedIn.Gaps, listeners))
	}
	if !rec.BeforeCounters && slices.Contains(run.Checks, trafficCheck) {
		rec.RoleSends, problems = roleSendLogOf(ev)
		missing = append(missing, problems...)
		values, err := RoleSendValues(ev.Records.RoleSends)
		if err != nil {
			missing = append(missing, "the role ledger's role sends: "+err.Error())
		}
		harness.add("the role ledger (role sends)", values...)
	}
	if !rec.BeforeCounters && ev.Final != nil {
		harness.add("binding_gauges.go (contributions)", bindingGaugeValues(a.run, ev, listeners)...)
	}
	values, problems := censusSection(ev, rec)
	missing = append(missing, problems...)
	harness.add("census_compare.go", values...)
	rec.Cardinality = cardinalityOf(run, ev)
	if ev.Gauge != nil {
		if err := NewBindingGaugeComparison(*ev.Gauge).Write(rec); err != nil {
			return FinalizerResult{}, err
		}
	}
	if apiSectionNeeded(checks) {
		apiIn, problems := a.apiInput(ctx, ev, fin)
		missing = append(missing, problems...)
		api, reasons := AssembleAPIEvidence(ctx, apiIn)
		if rec.API, err = json.Marshal(api); err != nil {
			return FinalizerResult{}, err
		}
		for _, r := range reasons {
			missing = append(missing, "the api section: "+r)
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
// sends, receipts and overdue counts of the lines of each generation the run's probe control
// started (AddLines), read from the generation's spooled standard output. It names each
// generation whose output does not read.
func (a *countersAttempt) probeRecord(ctx context.Context, evaluator *EvaluatorRecord) (json.RawMessage, []string, error) {
	a.mu.Lock()
	paced, control, stops := a.paced, a.probe, slices.Clone(a.stops)
	a.mu.Unlock()
	if paced == nil || control == nil {
		return jsonNull, nil, nil
	}
	slices.SortStableFunc(stops, func(x, y countersStop) int { return x.Record.PhaseStartedAt.Compare(y.Record.PhaseStartedAt) })
	section := ProbeSection{Pacer: paced.Record(), Stops: []ProbeStopRecord{}, Paths: []ProbePath{}}
	for _, s := range stops {
		section.Stops = append(section.Stops, s.Record)
	}
	if evaluator != nil {
		section.Intervals = ProbeIntervalsOf(evaluator.Intervals)
	}
	var problems []string
	reader, readable := a.store.(ObjectReader)
	for i, g := range control.Generations() {
		var data []byte
		err := errors.New("the attempt's store cannot be read back")
		switch {
		case g.Spool == nil:
			err = errors.New("the probe control gives no spool of it")
		case readable:
			data, err = g.Spool.StreamSince(ctx, reader, "stdout", 0)
		}
		if err != nil {
			problems = append(problems, fmt.Sprintf("the probe's generation %d (%s): its standard output: %v", i+1, g.InstanceID, err))
			continue
		}
		lines := NewProbeLines(a.clock)
		_, _ = lines.Write(data)
		section.AddLines(i+1, lines.All())
	}
	data, err := json.Marshal(section)
	return data, problems, err
}

// FrameTap is the harness's own subscription on every session's relay subject
// (bus.DeliverSubject): each relay frame a listener sends, with its session, reply subject, stream
// identity, stored sequence and stored time (OwedFrame), its delivery count, and when the tap took
// it on the host clock. A connection probe of a relay subject is no frame and is not kept. Start it
// before any listener starts. Flush and Close are its liveTap's.
type FrameTap struct {
	*liveTap
	frames []TappedFrame
}

// TappedFrame is one frame the frame tap took, with its Envoy-Delivered count, 1 the first.
type TappedFrame struct {
	OwedFrame
	Delivered int
}

// StartFrameTap subscribes conn, a harness connection allowed to subscribe to every relay subject
// and to publish the tap's markers there, before it returns. The caller owns conn and closes it
// after Close.
func StartFrameTap(conn *nats.Conn) (*FrameTap, error) {
	t := &FrameTap{}
	root := strings.TrimSuffix(bus.DeliverSubjectPrefix, ".")
	core, err := startLiveTap("frame tap", conn, "_FTAP", []string{root}, func(_ string, msg *nats.Msg, marker bool) {
		if marker || listenerclient.IsConnectionProbe(msg) {
			return
		}
		f := listenerclient.ReadRelayFrame(msg)
		t.frames = append(t.frames, TappedFrame{OwedFrame: OwedFrame{SessionID: strings.TrimPrefix(msg.Subject, bus.DeliverSubjectPrefix), ReplySubject: f.Reply,
			StreamID: f.StreamID, StreamSeq: f.StreamSeq, StoredAt: f.StoredAt, At: time.Now()}, Delivered: f.Delivered})
	})
	if err != nil {
		return nil, err
	}
	t.liveTap = core
	return t, nil
}

// Frames is a copy of every frame taken so far, in the order taken, whether or not the tap lost
// one: Health says what it may have lost.
func (t *FrameTap) Frames() []TappedFrame {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.frames)
}

// Health is what the tap had lost by now, or by its Close.
func (t *FrameTap) Health() TapHealth {
	t.mu.Lock()
	frozen := t.frozen
	t.mu.Unlock()
	if frozen != nil {
		return *frozen
	}
	return t.health()
}

// owedListeners is each listener generation of the finalized outputs: its instance, whether it is
// the edge listener, when the host started it, and when its process ended.
func owedListeners(run *EffectiveRun, fin *FinalizationInput) []OwedListener {
	if fin == nil {
		return nil
	}
	edge := map[string]bool{}
	for _, p := range run.Run.Programs {
		for _, g := range p.Generations {
			edge[g.InstanceID] = p.Program == programListener && p.Edge
		}
	}
	var out []OwedListener
	for _, o := range fin.Outputs {
		if o.Program != programListener {
			continue
		}
		l := OwedListener{InstanceID: o.InstanceID, Edge: edge[o.InstanceID], StartedAt: o.StartedAt}
		if o.WaitResult != nil {
			l.EndedAt = new(o.WaitResult.At)
		}
		out = append(out, l)
	}
	return out
}

// owedAgeInput is the oldest owed age's input (OwedAgeInput) and the frame tap's frames: the
// receipt comparison's input; the listener build of the driver's record, or why it has none; each
// listener generation of the finalized outputs; the observer's own rounds, each with every
// listener's answered scrape; the frame tap's frames, and as gaps its losses between two readings
// of its health, each listener connection's reconnects and the spans the stream readings cannot
// name every removal of; the stream readings' removals; and the driver's registry states and owed
// messages. It names each input that is missing.
func (a *countersAttempt) owedAgeInput(ctx context.Context, ev *CountersEvidence, in ReceiptsInput, listeners []OwedListener) (OwedAgeInput, []TappedFrame, []string) {
	owed := OwedAgeInput{Receipts: in, Listeners: listeners, States: ev.Records.States, Owed: ev.Records.Owed}
	if b := ev.Records.ListenerBuild; b != nil {
		owed.Build = *b
	} else {
		owed.Build = OwedAgeBuild{Commit: a.listenerCommit(), ServedSeriesError: "the driver's record gives no served-series list of the listener's build"}
	}
	for _, r := range ev.Rounds {
		round := OwedRound{At: r.At}
		for _, m := range r.Metrics {
			if m.Program == programListener && m.Error == "" {
				round.Scrapes = append(round.Scrapes, ListenerScrape{Instance: m.InstanceID, At: m.StartedAt, Status: http.StatusOK, Body: string(m.Body)})
			}
		}
		owed.Rounds = append(owed.Rounds, round)
	}
	removals, gaps := ev.Readings.Removals()
	owed.Removals = removals
	owed.Gaps = append(gaps, listenerReconnects(ev.Binding, listeners, generationUsers(a.run))...)
	a.mu.Lock()
	tap, health := a.frames, slices.Clone(a.frameHealth)
	a.mu.Unlock()
	if tap == nil {
		return owed, nil, []string{"the frame tap: it did not start, so the oldest owed age has no frame of any session"}
	}
	var missing []string
	if err := tap.Flush(ctx); err != nil {
		missing = append(missing, "the frame tap's last flush: "+err.Error())
		if n := len(health); n > 0 {
			owed.Gaps = append(owed.Gaps, OwedGap{From: health[n-1].At, To: a.clock.Now(), Cause: "the frame tap's last flush: " + err.Error()})
		}
	}
	frames := tap.Frames()
	for _, f := range frames {
		owed.Frames = append(owed.Frames, f.OwedFrame)
	}
	owed.Gaps = append(owed.Gaps, frameTapGaps(append(health, tapHealthAt{At: a.clock.Now(), Health: tap.Health()}))...)
	return owed, frames, missing
}

// listenerCommit is the commit the run builds its listener from, the harness commit for head.
func (a *countersAttempt) listenerCommit() string {
	for _, b := range a.run.Run.Builds {
		if b.Program == programListener {
			if b.Commit == headCommit {
				return a.harnessCommit
			}
			return b.Commit
		}
	}
	return ""
}

// frameTapGaps is a gap of the frame tap between each two readings of its health between which it
// may have lost a frame: a subscription that dropped more messages or whose count does not read, a
// reconnect of its connection, or its close.
func frameTapGaps(health []tapHealthAt) []OwedGap {
	var gaps []OwedGap
	for i := 1; i < len(health); i++ {
		before, after := health[i-1].Health, health[i].Health
		lost := after.Reconnects != before.Reconnects || after.Closed && !before.Closed
		for subject, n := range after.Dropped {
			lost = lost || n < 0 || n != before.Dropped[subject]
		}
		if !lost {
			continue
		}
		cause := "the frame tap may have lost a frame"
		if err := after.Check("frame tap"); err != nil {
			cause = err.Error()
		}
		gaps = append(gaps, OwedGap{From: health[i-1].At, To: health[i].At, Cause: cause})
	}
	return gaps
}

// generationUsers is each program generation's NATS user, by instance.
func generationUsers(run *EffectiveRun) map[string]string {
	users := map[string]string{}
	for _, p := range run.Run.Programs {
		for _, g := range p.Generations {
			users[g.InstanceID] = g.NATSUser
		}
	}
	return users
}

// listenerReconnects is a gap of a listener generation's connections for each reconnect the
// binding reads' /connz saw: a connection of the generation's NATS user that one complete read
// listed and the next did not, while the generation ran, from the read that last listed it to the
// first read that lists a connection of the generation none before listed, or to the last read.
func listenerReconnects(reads BindingReads, listeners []OwedListener, users map[string]string) []OwedGap {
	type conn struct {
		server string
		cid    uint64
	}
	var gaps []OwedGap
	for _, l := range listeners {
		user := users[l.InstanceID]
		if user == "" {
			continue
		}
		seen := map[conn]bool{}
		var prev map[conn]bool
		var prevAt time.Time
		var open *OwedGap
		for _, r := range reads {
			if !r.Complete() {
				continue
			}
			cur := map[conn]bool{}
			for _, c := range r.Connz {
				for _, page := range c.Pages {
					for _, x := range page.Connections {
						if x.AuthorizedUser == user {
							cur[conn{page.ServerID, x.CID}] = true
						}
					}
				}
			}
			if open == nil && l.runsAt(r.StartedAt) {
				for k := range prev {
					if !cur[k] {
						open = &OwedGap{Instance: l.InstanceID, From: prevAt, Cause: fmt.Sprintf("the connection cid %d of %s on server %s, listed at %s, is gone at %s",
							k.cid, l.InstanceID, k.server, prevAt.Format(time.RFC3339Nano), r.StartedAt.Format(time.RFC3339Nano))}
						break
					}
				}
			}
			if open != nil {
				for k := range cur {
					if !seen[k] {
						open.To = r.StartedAt
						gaps, open = append(gaps, *open), nil
						break
					}
				}
			}
			for k := range cur {
				seen[k] = true
			}
			prev, prevAt = cur, r.StartedAt
		}
		if open != nil {
			open.To = prevAt
			gaps = append(gaps, *open)
		}
	}
	return gaps
}

// minuteReadingsOf is comparison.minutes: the observer's own rounds in minute windows, from the
// first round to the first a minute or more after it, and on from that one; in each window each
// per-minute reading (minuteReadings), the served increase summed over the listeners against the
// harness's own count of its events in the window: the stream consumer's stored messages by family;
// the ordinary first receipts; the refusals registration_refusal made; the sessions' naks and the
// frames the frame tap took with a delivery count above 1; and the dead letters its makers stored.
// A count the evidence cannot place in the window has no value: a dead letter maker's record that
// spans the window's end, or a frame tap gap inside it.
func minuteReadingsOf(ev *CountersEvidence, firsts []FirstReceipt, frames []TappedFrame, gaps []OwedGap, listeners []OwedListener) []MinuteReading {
	rounds := slices.Clone(ev.Rounds)
	slices.SortStableFunc(rounds, func(x, y CountersRound) int { return x.At.Compare(y.At) })
	var out []MinuteReading
	for i := 0; i < len(rounds); {
		j := slices.IndexFunc(rounds[i+1:], func(r CountersRound) bool { return r.At.Sub(rounds[i].At) >= time.Minute })
		if j < 0 {
			break
		}
		j += i + 1
		out = append(out, minuteWindow(ev, rounds[i], rounds[j], firsts, frames, gaps, listeners)...)
		i = j
	}
	return out
}

// minuteWindow is each per-minute reading of the window from round from to round to.
func minuteWindow(ev *CountersEvidence, from, to CountersRound, firsts []FirstReceipt, frames []TappedFrame, gaps []OwedGap, listeners []OwedListener) []MinuteReading {
	in := func(t time.Time) bool { return !t.Before(from.At) && t.Before(to.At) }
	count := func(n int) *float64 { return new(float64(n)) }
	var out []MinuteReading

	stored := minuteIncrease(from, to, listeners, censusStoredSeries, func(l map[string]string) (string, bool) { return l["family"], true })
	counted := map[string]int{}
	for _, m := range ev.Records.Stored {
		if in(m.StoredAt) {
			counted[m.Family]++
		}
	}
	families := slices.Collect(maps.Keys(counted))
	for family := range stored {
		if family != minuteUnknown && !slices.Contains(families, family) {
			families = append(families, family)
		}
	}
	slices.Sort(families)
	for _, family := range families {
		out = append(out, NewMinuteReading("stored", from.At, to.At, map[string]string{"family": family}, stored.of(family), count(counted[family])))
	}

	outcome := func(outcomes ...string) *float64 {
		return minuteIncrease(from, to, listeners, deliveryOutcomesSeries, func(l map[string]string) (string, bool) {
			return "", slices.Contains(outcomes, l["outcome"])
		}).of("")
	}
	delivered := 0
	for _, f := range firsts {
		if f.Class == receiptOrdinary && in(f.At) {
			delivered++
		}
	}
	out = append(out, NewMinuteReading("delivered", from.At, to.At, nil, outcome(bus.RelayReplyReceived), count(delivered)))

	refused := 0
	for _, r := range ev.Records.Events {
		if r.Name != registrationRefusalEvent {
			continue
		}
		var answers []RefusalAnswer
		decodeField(r.Fields, "answers", &answers)
		for _, x := range answers {
			if in(x.At) {
				refused++
			}
		}
	}
	out = append(out, NewMinuteReading("refused", from.At, to.At, nil, outcome("refused"), count(refused)))

	var again *float64
	if !slices.ContainsFunc(gaps, func(g OwedGap) bool { return g.Instance == "" && g.From.Before(to.At) && !g.To.Before(from.At) }) {
		n := 0
		for _, r := range ev.Records.Replies {
			if r.Word == bus.RelayReplyNak && !r.Withheld && in(r.At) {
				n++
			}
		}
		for _, f := range frames {
			if f.Delivered > 1 && in(f.At) {
				n++
			}
		}
		again = count(n)
	}
	out = append(out, NewMinuteReading("again", from.At, to.At, nil, outcome("nak", "redelivered"), again))

	letters := new(0.0)
	for _, r := range ev.Records.Events {
		var feeds []LifecycleFeed
		decodeField(r.Fields, "feeds", &feeds)
		for _, f := range feeds {
			if f.Series != deliveryOutcomesSeries || f.Labels["outcome"] != "dead_letter" || f.Value == nil || *f.Value == 0 {
				continue
			}
			end := r.StartedAt
			if r.EndedAt != nil {
				end = *r.EndedAt
			}
			switch {
			case in(r.StartedAt) && in(end):
				if letters != nil {
					*letters += *f.Value
				}
			case !end.Before(from.At) && r.StartedAt.Before(to.At):
				letters = nil
			}
		}
	}
	return append(out, NewMinuteReading("deadletter", from.At, to.At, nil, outcome("dead_letter"), letters))
}

// minuteGroups is a served increase by group, nil for a group whose increase is unknown.
type minuteGroups map[string]*float64

// of is group's increase: 0 where no listener served the group at either end, nil where the
// increase is unknown.
func (g minuteGroups) of(group string) *float64 {
	if _, unknown := g[minuteUnknown]; unknown {
		return nil
	}
	if v, ok := g[group]; ok {
		return v
	}
	return new(0.0)
}

// minuteUnknown is the group under which minuteIncrease marks every increase unknown.
const minuteUnknown = "\x00unknown"

// minuteIncrease is the increase of series from round from to round to, summed over the listener
// generations, by the group keep gives each sample, which a sample it refuses adds nothing to. A
// generation absent at from that started inside the window starts at 0; any other absence, a failed
// scrape or an answer that does not read leaves every increase unknown.
func minuteIncrease(from, to CountersRound, listeners []OwedListener, series string, keep func(map[string]string) (string, bool)) minuteGroups {
	unknown := minuteGroups{minuteUnknown: nil}
	read := func(r CountersRound) (map[string]map[string]float64, bool) {
		if r.Error != "" {
			return nil, false
		}
		values := map[string]map[string]float64{}
		for _, m := range r.Metrics {
			if m.Program != programListener {
				continue
			}
			if m.Error != "" {
				return nil, false
			}
			exp, err := parseExposition(m.Body)
			if err != nil {
				return nil, false
			}
			groups := map[string]float64{}
			for _, s := range exp.samples {
				if group, ok := keep(s.labels); ok && s.name == series {
					groups[group] += s.value
				}
			}
			values[m.InstanceID] = groups
		}
		return values, true
	}
	before, ok := read(from)
	after, ok2 := read(to)
	if !ok || !ok2 {
		return unknown
	}
	out := minuteGroups{}
	for instance, groups := range after {
		start, held := before[instance]
		if !held {
			if !slices.ContainsFunc(listeners, func(l OwedListener) bool { return l.InstanceID == instance && l.StartedAt.After(from.At) }) {
				return unknown
			}
			start = map[string]float64{}
		}
		for group, v := range groups {
			if out[group] == nil {
				out[group] = new(0.0)
			}
			*out[group] += v - start[group]
		}
	}
	for instance := range before {
		if _, held := after[instance]; !held {
			return unknown
		}
	}
	return out
}

// roleSendLogOf is comparison.role_sends: each role send of the driver's role ledger matched to
// the role-send lines of every listener output (RoleSendLogRecord), the log complete where every
// listener output read whole and every role-send line of it read. A line that names no instance is
// the generation's whose output holds it. It names each output whose lines do not read.
func roleSendLogOf(ev *CountersEvidence) (*RoleSendLog, []string) {
	whole := ev.outputsWhole
	var lines []RoleSendLine
	var problems []string
	for _, o := range ev.outputs {
		read, err := ParseRoleSendLog(o.Data)
		if err != nil {
			whole = false
			problems = append(problems, fmt.Sprintf("the role-send lines of the %s of %s: %v", o.Stream, o.Instance, err))
			continue
		}
		for _, l := range read {
			l.Instance = cmp.Or(l.Instance, o.Instance)
			lines = append(lines, l)
		}
	}
	log := RoleSendLogRecord(ev.Records.RoleSends, lines, whole)
	return &log, problems
}

// bindingGaugeValues are the harness values of the live-session and role gauges at the settled
// scrape (BindingGaugeHarnessValue), one for each label set the ledger counts or a listener serves
// then. Each listener generation running at the scrape is a contributor: it owns delivery where the
// last complete binding read before the scrape saw its connection subscribe its machine's bound
// durable; it is stopping once the driver sent it SIGTERM; its evidence is fresh where a binding
// freshness case's record shows a positive read of its current binding under 90 seconds old at the
// scrape (bindingFreshAt); and it counts the ledger's sessions or roles of the label set then. The
// freshness of an owning, running generation no case recorded has no source: only the listener's
// own binding reads give it, which the observation build alone reports, so its rows have no value
// and name it.
func bindingGaugeValues(run *EffectiveRun, ev *CountersEvidence, listeners []OwedListener) []HarnessValue {
	at := ev.Settle.Cut.Scrape.StartedAt
	machines := map[string]string{}
	for _, p := range run.Run.Programs {
		for _, g := range p.Generations {
			machines[g.InstanceID] = p.MachineID
		}
	}
	var read *BindingRead
	for i := range ev.Binding {
		if r := &ev.Binding[i]; r.Complete() && !r.StartedAt.After(at) {
			read = r
		}
	}
	owns := func(instance string) bool {
		if read == nil {
			return false
		}
		return slices.ContainsFunc(read.Durables, func(d BindingDurableRead) bool {
			return d.MachineID == machines[instance] && d.Found && d.PushBound &&
				slices.ContainsFunc(read.Holders(d.DeliverSubject), func(h BindingHolder) bool { return h.Instance == instance })
		})
	}
	var processes []BindingGaugeProcess
	if ev.Gauge != nil {
		processes = ev.Gauge.Processes
	}
	labelSets := map[string][]map[string]string{rolesHeldSeries: {{}}}
	addLabels := func(series string, labels map[string]string) {
		if series == liveSessionsSeries && !slices.ContainsFunc(labelSets[series], func(l map[string]string) bool { return maps.Equal(l, labels) }) {
			labelSets[series] = append(labelSets[series], nonNilMap(maps.Clone(labels)))
		}
	}
	for _, c := range ev.Records.Ledger {
		addLabels(c.Series, c.Labels)
	}
	for _, s := range ev.Served {
		if s.Program == cmdListener {
			addLabels(s.Series, s.Labels)
		}
	}
	var out []HarnessValue
	for _, series := range []string{liveSessionsSeries, rolesHeldSeries} {
		for _, labels := range labelSets[series] {
			var contributors []BindingContributor
			var unknown []string
			for _, l := range listeners {
				if !l.runsAt(at) {
					continue
				}
				c := BindingContributor{InstanceID: l.InstanceID, Owned: owns(l.InstanceID), Count: ledgerCount(ev.Records.Ledger, l.InstanceID, series, labels, at)}
				if stopped, ok := ev.Records.Stopping[l.InstanceID]; ok && !stopped.After(at) {
					c.Stopping = true
				}
				if i := slices.IndexFunc(processes, func(p BindingGaugeProcess) bool { return p.InstanceID == l.InstanceID }); i >= 0 {
					c.Fresh = bindingFreshAt(processes[i], at).fresh
				} else if c.Owned && !c.Stopping {
					unknown = append(unknown, l.InstanceID)
				}
				contributors = append(contributors, c)
			}
			if len(unknown) > 0 {
				out = append(out, HarnessValue{Program: cmdListener, Series: series, Labels: labels,
					Reason: "no source gives the freshness of the binding evidence of " + strings.Join(unknown, ", ") + ", which owns delivery and is not stopping: " +
						"only the listener's own positive binding reads give it, which the observation build alone reports, and no binding freshness case recorded them"})
				continue
			}
			out = append(out, BindingGaugeHarnessValue(series, labels, contributors))
		}
	}
	return out
}

// ledgerCount is the ledger's latest count at or before at of series with labels for instance, 0
// where it holds none.
func ledgerCount(ledger []CountersLedgerCount, instance, series string, labels map[string]string, at time.Time) float64 {
	var latest *CountersLedgerCount
	for i, c := range ledger {
		if c.InstanceID == instance && c.Series == series && maps.Equal(nonNilMap(c.Labels), labels) && !c.At.After(at) && (latest == nil || c.At.After(latest.At)) {
			latest = &ledger[i]
		}
	}
	if latest == nil {
		return 0
	}
	return latest.Count
}

// The bounds within which an alert of the probe fires after its stop's act (Verification,
// h-v-probe; alerts/README.md): 2 minutes for a delivery stop on one path or both, 2 minutes 30
// seconds for a stop of the probe's sends, with its process running or ended.
const (
	probeOverdueAlertBound = 2 * time.Minute
	probeStoppedAlertBound = 150 * time.Second
)

// The listener's alerts h-v-counters makes fire, and that check.
const (
	alertRegistrationRefused = "envoy_registration_refused"
	alertWithoutConsumer     = "envoy_session_without_consumer"
	alertConsumerRestart     = "envoy_session_consumer_restart"
	countersValuesCheck      = "h-v-counters"
)

// probeStopAlerts is each stop's alert and the clause its row serves; P5 makes none.
var probeStopAlerts = map[string]struct{ alert, clause string }{
	stopRolePath:  {alertProbeOverdue, "probe.role-stop-alert"},
	stopBothPaths: {alertProbeOverdue, "probe.both-stop-alert"},
	stopSends:     {alertProbeStopped, "probe.send-stop-alert"},
	stopProcess:   {alertProbeStopped, "probe.process-stop-alert"},
	stopLate:      {"", "probe.late-no-alert"},
}

// alertRows is comparison.alerts: each alert the run's phases expect, against the evaluator's
// record of its rule. A run of probe stops expects each stop's alert to fire within its bound of
// the stop's act (P1 to P4), no probe alert in P5's phase, and none in a phase with no stop. A run
// of h-v-counters expects the refusal alert after the registration_refusal of the most refusals,
// the missing-consumer alert after the restart_lost that waits for it, and the restart alert after
// the restart_lost of the most restarts, each within its rule's for, one scrape of the listener and
// one evaluation of its event: of its end, or of its start for the missing consumer, which the
// event deletes at its start. It names each input a row lacks.
func (a *countersAttempt) alertRows(ev *CountersEvidence) ([]AlertRow, []string) {
	evaluator := ev.Records.Evaluator
	var rows []AlertRow
	var missing []string
	if (len(a.stopsByPhase) > 0 || slices.Contains(a.run.Run.Checks, countersValuesCheck)) && evaluator == nil {
		missing = append(missing, "the alert rows: the driver's record holds no rule evaluator's record")
	}
	window := a.phaseWindows(ev)
	if len(a.stopsByPhase) > 0 {
		a.mu.Lock()
		stops := slices.Clone(a.stops)
		a.mu.Unlock()
		for _, phase := range a.run.Run.Phases {
			from, to := window(phase.Name)
			stop, ok := a.stopsByPhase[phase.Name]
			if !ok || stop == stopLate {
				clause := "probe.normal-no-alert"
				if ok {
					clause = probeStopAlerts[stop].clause
				}
				for _, alert := range []string{alertProbeOverdue, alertProbeStopped} {
					rows = append(rows, alertRow(evaluator, alert, phase.Name, "does_not_fire", clause, from, to, time.Time{}))
				}
				continue
			}
			s := probeStopAlerts[stop]
			var actedAt time.Time
			if i := slices.IndexFunc(stops, func(x countersStop) bool { return x.Phase == phase.Name }); i >= 0 && stops[i].Record.ActionAt != nil {
				actedAt = *stops[i].Record.ActionAt
			}
			bound := probeOverdueAlertBound
			if s.alert == alertProbeStopped {
				bound = probeStoppedAlertBound
			}
			rows = append(rows, alertRow(evaluator, s.alert, phase.Name, "fires", s.clause, actedAt, time.Time{}, actedAt.Add(bound)))
		}
	}
	if !slices.Contains(a.run.Run.Checks, countersValuesCheck) {
		return rows, missing
	}
	fors, err := alertFors(evaluator)
	if err != nil {
		missing = append(missing, "the listener's alert rows: "+err.Error())
	}
	waits := func(e PhaseEvent) float64 {
		if wait, _ := e.Params["wait_for_alert"].(bool); wait {
			return 1
		}
		return 0
	}
	for _, x := range []struct {
		alert, clause, event string
		weigh                func(PhaseEvent) float64
		fromStart            bool
	}{
		{alertRegistrationRefused, "counters.alert-refusal", registrationRefusalEvent, phaseEventCount, false},
		{alertWithoutConsumer, "counters.alert-missing", restartLostEvent, waits, true},
		{alertConsumerRestart, "counters.alert-restart", restartLostEvent, phaseEventCount, false},
	} {
		phase, record, ok := expectedAlertEvent(a.run.Run.Phases, ev.Records.Events, x.event, x.weigh)
		if !ok {
			continue
		}
		var anchor time.Time
		switch {
		case record == nil:
		case x.fromStart:
			anchor = record.StartedAt
		case record.EndedAt != nil:
			anchor = *record.EndedAt
		}
		f, known := fors[x.alert]
		if !known || evaluator == nil {
			anchor = time.Time{}
		}
		var deadline time.Time
		if !anchor.IsZero() {
			deadline = anchor.Add(f + time.Duration((evaluator.Intervals.ListenerScrapeS+evaluator.Intervals.EvaluationS)*float64(time.Second)))
		}
		rows = append(rows, alertRow(evaluator, x.alert, phase, "fires", x.clause, anchor, time.Time{}, deadline))
	}
	return rows, missing
}

// phaseWindows answers each phase's window: from the scrape the observer took as it started to
// the next phase's, or to the settled cut's scrape, or the workload cut, for the last; a zero end
// where neither is known.
func (a *countersAttempt) phaseWindows(ev *CountersEvidence) func(string) (time.Time, time.Time) {
	a.mu.Lock()
	cut := a.cut
	a.mu.Unlock()
	if ev.Settle != nil && ev.Settle.Cut != nil {
		cut = ev.Settle.Cut.Scrape.StartedAt
	}
	return func(phase string) (time.Time, time.Time) {
		i := slices.IndexFunc(ev.Phases, func(p CountersPhaseScrape) bool { return p.Phase == phase })
		if i < 0 {
			return time.Time{}, time.Time{}
		}
		if i+1 < len(ev.Phases) {
			return ev.Phases[i].At, ev.Phases[i+1].At
		}
		return ev.Phases[i].At, cut
	}
}

// phaseEventCount is an event's count parameter, 1 where it names none.
func phaseEventCount(e PhaseEvent) float64 {
	n, err := eventCount(e.Params, "count", 1)
	if err != nil {
		return 0
	}
	return float64(n)
}

// expectedAlertEvent is the event named event of the run's phases that weigh weighs most, above 0,
// the first of those that tie: its phase, and its record, the record of that name in that phase at
// the same place among them, nil where the run holds none; false where no such event weighs above 0.
func expectedAlertEvent(phases []RunPhase, records []EventRecord, event string, weigh func(PhaseEvent) float64) (string, *EventRecord, bool) {
	best, phase, place := 0.0, "", 0
	for _, p := range phases {
		k := 0
		for _, e := range p.Events {
			if e.Event != event {
				continue
			}
			if w := weigh(e); w > best {
				best, phase, place = w, p.Name, k
			}
			k++
		}
	}
	if best == 0 {
		return "", nil, false
	}
	k := 0
	for i, r := range records {
		if r.Name != event || r.Phase == nil || *r.Phase != phase {
			continue
		}
		if k == place {
			return phase, &records[i], true
		}
		k++
	}
	return phase, nil, true
}

// alertRow is the row of rule in phase, expected to fire or not: each state the evaluator read the
// rule in from from to to (no end where to is zero), with the first pending and the first firing
// among them. An alert expected to fire passes where it fired by deadline, and one expected not to
// where it did not fire. The row is incomplete where the run has no evaluator's record, the record
// evaluates no rule of that name, the rule is not_run, or the row has no start; a rule whose series
// the build does not serve is not_served.
func alertRow(evaluator *EvaluatorRecord, rule, phase, expected, clause string, from, to, deadline time.Time) AlertRow {
	row := AlertRow{Rule: rule, Phase: new(phase), Expected: expected, States: []AlertState{}, Clause: clause, Verdict: RowIncomplete}
	if evaluator == nil || from.IsZero() {
		return row
	}
	i := slices.IndexFunc(evaluator.Rules, func(r EvaluatorRule) bool { return r.Alert == rule })
	switch {
	case i < 0 || evaluator.Rules[i].Status == ruleNotRun:
		return row
	case evaluator.Rules[i].Status == ruleNotServed:
		row.Verdict = RowNotServed
		return row
	}
	for _, t := range evaluator.Rules[i].Transitions {
		at := t.ReadAt
		if t.At != nil {
			at = *t.At
		}
		if t.State == ruleUnknown || at.Before(from) || !to.IsZero() && at.After(to) {
			continue
		}
		row.States = append(row.States, AlertState{State: t.State, At: at})
		switch {
		case t.State == rulePending && row.PendingAt == nil:
			row.PendingAt = new(at)
		case t.State == ruleFiring && row.FiringAt == nil:
			row.FiringAt = new(at)
		}
	}
	row.Verdict = RowFail
	if expected == "fires" && row.FiringAt != nil && !row.FiringAt.After(deadline) || expected == "does_not_fire" && row.FiringAt == nil {
		row.Verdict = RowPass
	}
	return row
}

// alertFors is each rule's for in the rules the run's evaluator rendered (its RulesRendered file),
// by alert.
func alertFors(evaluator *EvaluatorRecord) (map[string]time.Duration, error) {
	if evaluator == nil {
		return nil, errors.New("the run has no rule evaluator, so no rule's for is known")
	}
	data, err := os.ReadFile(evaluator.RulesRendered)
	if err != nil {
		return nil, fmt.Errorf("the evaluator's rendered rules: %w", err)
	}
	var rendered struct {
		Groups []alertrules.Group `yaml:"groups"`
	}
	if err := yaml.Unmarshal(data, &rendered); err != nil {
		return nil, fmt.Errorf("the evaluator's rendered rules %s: %w", evaluator.RulesRendered, err)
	}
	fors := map[string]time.Duration{}
	for _, g := range rendered.Groups {
		for _, r := range g.Rules {
			d := time.Duration(0)
			if r.For != "" {
				if d, err = time.ParseDuration(r.For); err != nil {
					return fors, fmt.Errorf("rule %s's for %q: %w", r.Alert, r.For, err)
				}
			}
			fors[r.Alert] = d
		}
	}
	return fors, nil
}

// censusSection writes comparison.census of a run of a census reader case: the comparison
// CensusComparisonOf builds from the case's record and the independent stream consumer's read of
// each stored message, with the harness values of the census rows (CensusHarnessValues). A run of
// no case writes none. It names each part the evidence cannot give, and then writes no section.
func censusSection(ev *CountersEvidence, rec *ComparisonRecord) ([]HarnessValue, []string) {
	if ev.Census == nil {
		return nil, nil
	}
	census, err := CensusComparisonOf(ev.Census, ev.Records.Stored)
	if err == nil {
		err = census.Write(rec)
	}
	if err != nil {
		return nil, []string{"the census: " + err.Error()}
	}
	values, err := CensusHarnessValues(census)
	if err != nil {
		return values, []string{"the census rows: " + err.Error()}
	}
	return values, nil
}

// apiSectionNeeded is whether a record of checks needs comparison.api: a check of them holds a
// clause of the same-head API proof.
func apiSectionNeeded(checks []string) bool {
	return slices.ContainsFunc(checks, func(check string) bool {
		clauses, _ := CountersCheckClauses(check)
		return slices.ContainsFunc(clauses, func(c string) bool { return strings.HasSuffix(c, ".api-source-proof") })
	})
}

// apiInput is comparison.api's evidence of the run (APIAssemblyInput): the harness commit; the
// run's programs; the lifetime map with each generation's host reading before its exec, its
// finalized output's start; the modes of the source inventory the run does not start; every
// scrape with the request tap's sample before it; the request tap's subscription time; the taps'
// records, read once both taps were flushed after the settle; the terminal fence: the settle's
// fence and its compared end, the read of every server's log to its end, and the taps' flush; the
// servers' log parts and the binding reads' clock margin; the driver's operation evidence; and the
// newest h-v-api-accounting run of the harness commit the results folder holds. It names each input
// that is missing.
func (a *countersAttempt) apiInput(ctx context.Context, ev *CountersEvidence, fin *FinalizationInput) (APIAssemblyInput, []string) {
	a.mu.Lock()
	in := APIAssemblyInput{HarnessCommit: a.harnessCommit, Programs: a.run.Run.Programs, ModesNotRun: apiModesNotRun(a.run), Scrapes: slices.Clone(a.apiScrapes),
		RecorderSubscribedAt: a.subscribedAt, Servers: slices.Clone(a.servers), Store: a.store}
	requests, replies, observer := a.requests, a.replies, a.observer
	a.mu.Unlock()
	var missing []string
	started := map[string]time.Time{}
	if fin != nil {
		for _, o := range fin.Outputs {
			started[o.InstanceID] = o.StartedAt
		}
	}
	lifetimes, err := runLifetimes(a.run, observer, started)
	if err != nil {
		missing = append(missing, "the api section's lifetime map: "+err.Error())
	}
	in.Lifetimes = lifetimes
	in.Connz, in.Operations = connzPages(ev.Binding), ev.Records.Operations
	in.ClockMargin = time.Duration(ev.Binding.Clock().MarginS * float64(time.Second))
	if s := ev.Settle; s != nil {
		if !s.Fence.At.IsZero() {
			in.Fence.ProducerStopAt = new(s.Fence.At)
		}
		if s.State == SettleCompared {
			in.Fence.NativeCompletionAt = new(s.EndedAt)
		}
	}
	parts, err := a.driver.ServerLogs(ctx)
	if err != nil {
		missing = append(missing, "the servers' logs: "+err.Error())
	}
	in.LogParts = parts
	if err == nil && len(in.Servers) > 0 && !slices.ContainsFunc(in.Servers, func(server string) bool {
		return !slices.ContainsFunc(parts, func(p ServerLogPart) bool { return p.Server == server && p.EOF })
	}) {
		in.Fence.LogEOFAt = new(a.clock.Now())
	}
	if requests == nil || replies == nil {
		return in, append(missing, "the api section's taps: they did not start")
	}
	if err := errors.Join(requests.Flush(ctx), replies.Flush(ctx)); err != nil {
		missing = append(missing, "the api section's taps' last flush: "+err.Error())
	} else {
		drained := a.clock.Now()
		in.Fence.TransportDrainAt, in.Fence.CallbackFenceAt = new(drained), new(drained)
	}
	in.Requests, in.RequestsLost = requests.Requests(), requests.Health().Check("request tap")
	in.Replies, in.RepliesLost = replies.Replies()
	in.RecordsReadAt = a.clock.Now()
	proof, problems := a.proofRun(ctx)
	in.Proof = proof
	return in, append(missing, problems...)
}

// apiModesNotRun are the modes of the API source inventory (COUNTERS.md, "Sources and lifetimes")
// the run starts no generation of: the listener's main and edge connections, Dispatch's server and
// redeliver-webhooks modes, and envoy-mcp and natstail, which no run file names a program of.
func apiModesNotRun(run *EffectiveRun) []APIModeNotRun {
	started := map[[2]string]bool{}
	for _, p := range run.Run.Programs {
		switch p.Program {
		case programListener:
			started[[2]string{cmdListener, map[bool]string{false: "main", true: "edge"}[p.Edge]}] = true
		case programDispatch:
			started[[2]string{cmdDispatch, cmp.Or(p.Mode, dispatchModeServer)}] = true
		}
	}
	var out []APIModeNotRun
	for _, m := range [][2]string{{cmdListener, "main"}, {cmdListener, "edge"}, {cmdDispatch, dispatchModeServer}, {cmdDispatch, "redeliver-webhooks"}} {
		if !started[m] {
			out = append(out, APIModeNotRun{Program: m[0], Mode: new(m[1]), Reason: fmt.Sprintf("the run starts no %s in the mode %s", m[0], m[1])})
		}
	}
	return append(out, APIModeNotRun{Program: cmdMCP, Reason: "a run file names no program envoy-mcp"},
		APIModeNotRun{Program: cmdNatstail, Reason: "a run file names no program natstail"})
}

// proofRun is the newest h-v-api-accounting run of the harness commit the results folder holds,
// by its attempt's start, nil where it holds none. It names the folder where it cannot be read,
// and each run whose newest attempt cannot be read, which may be that proof.
func (a *countersAttempt) proofRun(ctx context.Context) (*APIProofRun, []string) {
	results := a.driver.Results()
	if results == nil {
		return nil, []string{"the results folder: the driver gives no reader of it, so no h-v-api-accounting proof of the harness commit is read"}
	}
	runs, err := results.Runs(ctx)
	if err != nil {
		return nil, []string{"the results folder: " + err.Error()}
	}
	var best *APIProofRun
	var problems []string
	for _, id := range runs {
		r, err := results.NewestAttempt(ctx, id)
		if err != nil {
			problems = append(problems, fmt.Sprintf("the results folder's run %s: %v", id, err))
			continue
		}
		if r.End == nil || !slices.Contains(r.End.Run.Checks, apiProofCheck) || r.End.Harness.Commit != a.harnessCommit {
			continue
		}
		if best == nil || r.End.Attempt.StartedAt.After(best.End.Attempt.StartedAt) {
			best = &r
		}
	}
	return best, problems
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
