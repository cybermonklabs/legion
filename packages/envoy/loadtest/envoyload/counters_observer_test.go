package envoyload

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// countersTestDriver is a fake of side A's driver as the counters observer needs it
// (CountersDriver): it keeps each act the observer registers, by its moment, and the test runs
// them in the run's order; its reads answer what the test gives it.
type countersTestDriver struct {
	mu           sync.Mutex
	acts         map[string][]func(context.Context) error
	moments      []string
	clusterRead  bool
	cluster      CountersCluster
	scrape       func(context.Context) ([]ProgramMetrics, error)
	records      CountersRecords
	census       func(string) (*CensusCaseRun, error)
	gauge        func(string) (*GaugeCaseRun, error)
	settleCensus *SettleCensus
	asked        []string
	comparison   ExtensionObject
}

func (d *countersTestDriver) register(moment string, act func(context.Context) error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.acts == nil {
		d.acts = map[string][]func(context.Context) error{}
	}
	d.acts[moment] = append(d.acts[moment], act)
	d.moments = append(d.moments, moment)
}

func (d *countersTestDriver) BeforePrograms(act func(context.Context) error) {
	d.register("before", act)
}
func (d *countersTestDriver) AfterPrograms(act func(context.Context) error) { d.register("after", act) }
func (d *countersTestDriver) AtPhase(phase string, act func(context.Context) error) {
	d.register("phase "+phase, act)
}
func (d *countersTestDriver) AfterProducers(act func(context.Context) error) {
	d.register("producers", act)
}
func (d *countersTestDriver) BeforeEndStop(act func(context.Context) error) { d.register("end", act) }

func (d *countersTestDriver) Cluster() CountersCluster {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.clusterRead = true
	return d.cluster
}

func (d *countersTestDriver) Scrape(ctx context.Context) ([]ProgramMetrics, error) {
	if d.scrape == nil {
		return nil, errors.New("the test driver scrapes nothing")
	}
	return d.scrape(ctx)
}

// Fence is side A's settle's fence, which stops the generators; the observer only reads it.
func (d *countersTestDriver) Fence(context.Context) (SettleFence, error) {
	return SettleFence{At: time.Now()}, nil
}
func (d *countersTestDriver) LiveWork(context.Context) (SettleWork, error) { return SettleWork{}, nil }
func (d *countersTestDriver) ConsumerList(context.Context) error           { return nil }
func (d *countersTestDriver) SettleCensus() *SettleCensus {
	d.ask("SettleCensus")
	return d.settleCensus
}

// ask records that the observer asked for a case action.
func (d *countersTestDriver) ask(what string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.asked = append(d.asked, what)
}
func (d *countersTestDriver) Records() CountersRecords { return d.records }

func (d *countersTestDriver) CensusCase(name string) (*CensusCaseRun, error) {
	d.ask("CensusCase " + name)
	if d.census == nil {
		return nil, errors.New("the test driver runs no census case")
	}
	return d.census(name)
}

func (d *countersTestDriver) GaugeCase(name string) (*GaugeCaseRun, error) {
	d.ask("GaugeCase " + name)
	if d.gauge == nil {
		return nil, errors.New("the test driver runs no binding freshness case")
	}
	return d.gauge(name)
}

func (d *countersTestDriver) Probe() (ProbeStarter, func(int) []time.Time) { return nil, nil }

func (d *countersTestDriver) SetComparison(ext ExtensionObject) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.comparison = ext
}

// run runs every act registered at moment, in order.
func (d *countersTestDriver) run(t *testing.T, ctx context.Context, moment string) {
	t.Helper()
	d.mu.Lock()
	acts := slices.Clone(d.acts[moment])
	d.mu.Unlock()
	for _, act := range acts {
		if err := act(ctx); err != nil {
			t.Fatalf("the act at %s: %v", moment, err)
		}
	}
}

// countersTestObserver is the counters observer on driver d.
func countersTestObserver(d *countersTestDriver) *countersObserver {
	return &countersObserver{driver: func(*ObserverContext) (CountersDriver, error) { return d, nil }, clock: clock.Real()}
}

// countersTestRun is a run of checks with knobs, of the head capture's listener m0a of machine-0,
// in the phases one and two.
func countersTestRun(checks []string, knobs map[string]any) *EffectiveRun {
	return &EffectiveRun{Executor: ExecutorLoad, Observers: []string{ObserverCore, countersObserverName}, Settle: 5 * time.Second,
		Run: RunFile{Checks: checks, Knobs: knobs, Builds: []RunBuild{{Program: programListener, Commit: "head"}},
			Programs: []RunProgram{{Program: programListener, MachineID: "machine-0",
				Generations: []RunGeneration{{InstanceID: "m0a", Address: "127.0.0.1:18080", InboxPrefix: "_INBOX.m0a", NATSUser: "listener-m0a"}}}},
			Phases: []RunPhase{{Name: "one"}, {Name: "two"}}}}
}

// countersTestCluster is a NATS server of the test's own with JetStream and the notification
// stream, and the cluster the observer reads it as: a connection of the harness's observer
// identity and fakes of the servers' /connz and /varz reads.
func countersTestCluster(t *testing.T) (string, CountersCluster) {
	t.Helper()
	_, url := testnats.Start(t)
	conn, err := nats.Connect(url, nats.Name("harness observer"), nats.CustomInboxPrefix("_INBOX.harness"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}}); err != nil {
		t.Fatal(err)
	}
	return url, CountersCluster{Conn: conn, Observer: HarnessObserverIdentity{Name: "harness", NATSUser: "harness", InboxPrefixes: []string{"_INBOX.harness"}},
		Servers: []string{"nats-0"},
		Connz: func(context.Context, string) ([]ConnzRead, error) {
			return []ConnzRead{{ServerID: "nats-0", Now: time.Now()}}, nil
		},
		Varz: func(context.Context, string) (time.Time, error) { return time.Now(), nil }}
}

// capturedListenerMetrics answers every scrape with the head capture's /metrics answer of m0a at
// the capture's end.
func capturedListenerMetrics(t *testing.T) func(context.Context) ([]ProgramMetrics, error) {
	body := capturedFixture(t, headCapture+"/metrics/end/m0a.prom")
	return func(context.Context) ([]ProgramMetrics, error) {
		now := time.Now()
		return []ProgramMetrics{{Program: programListener, InstanceID: "m0a", StartedAt: now, CompletedAt: now, Body: body}}, nil
	}
}

// baselineListenerServed is the series families the baseline capture's listener serves.
func baselineListenerServed(t *testing.T) map[string][]string {
	exp, err := parseExposition(capturedFixture(t, "baseline-6cece6d2/metrics/bl0a-end.prom"))
	if err != nil {
		t.Fatal(err)
	}
	var families []string
	for _, s := range exp.samples {
		if family := histogramFamily(s.name, exp.typeOf(s.name)); !slices.Contains(families, family) {
			families = append(families, family)
		}
	}
	return map[string][]string{cmdListener: families}
}

// The observer counters is registered, so every committed run file of side B that names it
// renders but for the waits on side A it names; side A at this head gives it no driver, so it
// refuses to prepare, naming what side A lacks, rather than run a comparison it cannot make.
func TestTheCountersObserverIsRegisteredAndItsRunFilesRender(t *testing.T) {
	t.Parallel()
	o, ok := lookupObserver(countersObserverName)
	if !ok {
		t.Fatalf("observer %q is not registered", countersObserverName)
	}
	store := newMemoryStore()
	rec := startedRecorder(t, store, "counters-registered", "pod-1", time.Now().UTC(), ExecutorLoad)
	if err := o.Prepare(context.Background(), &ObserverContext{Run: countersTestRun([]string{"h-v-events"}, nil), Recorder: rec, WorkDir: t.TempDir()}); !errors.Is(err, ErrNoCountersDriver) {
		t.Errorf("the registered observer prepared with no driver: %v", err)
	}

	rendered := 0
	for _, pattern := range []string{"runs/*.yaml", "runs/controls/*.yaml"} {
		files, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			if !slices.Contains(readCommittedRun(t, file).Observers, countersObserverName) {
				continue
			}
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			staged, err := resolveBuildCommits(data, testHarnessCommit, func(string) (string, error) { return strings.Repeat("b", 40), nil })
			if err != nil {
				t.Fatal(err)
			}
			_, err = planJob(staged, testHarnessCommit, nil)
			for _, refusal := range runFileRefusals(err) {
				t.Errorf("%s is refused: %s", file, refusal)
			}
			if err == nil {
				rendered++
			}
		}
	}
	if rendered == 0 {
		t.Error("no run file of side B renders")
	}
}

// Prepare starts nothing and reads no cluster: the request, reply and acknowledgement taps, the
// stream reader and the binding reads start at the driver's moment before the programs, each
// with a reading of its own, so a program started after it has its first request in the record.
func TestCountersPrepareStartsTheTapsAndReadersBeforeAnyProgram(t *testing.T) {
	t.Parallel()
	url, cluster := countersTestCluster(t)
	d := &countersTestDriver{cluster: cluster}
	o := countersTestObserver(d)
	rec := startedRecorder(t, newMemoryStore(), "counters-start-order", "pod-1", time.Now().UTC(), ExecutorLoad)
	ctx := testwait.Context(t)
	if err := o.Prepare(ctx, &ObserverContext{Run: countersTestRun([]string{"h-v-events"}, nil), Recorder: rec, WorkDir: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	if d.clusterRead {
		t.Fatal("Prepare read the cluster, which serves nothing until the driver's moment before the programs")
	}
	if want := []string{"before", "after", "phase one", "phase two", "end"}; !slices.Equal(d.moments, want) {
		t.Fatalf("the observer registered its acts at %v, want %v", d.moments, want)
	}
	a, err := o.attempt(rec.RunID, rec.PodUID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.stop)
	d.run(t, ctx, "before")

	programStart := time.Now()
	program, err := nats.Connect(url, nats.Name("envoy-listener m0a"), nats.CustomInboxPrefix("_INBOX.m0a"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(program.Close)
	if _, err := program.Request("$JS.API.STREAM.INFO."+bus.Stream, nil, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := a.requests.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	obs, err := a.requests.Observe(nil)
	if err != nil {
		t.Fatal(err)
	}
	if q := obs.Q(); q["m0a"] != 1 || len(q) != 1 {
		t.Errorf("the request tap holds %v of the programs' requests, want the program's one request", q)
	}
	// The stream reader's and the binding reads' own requests, on the observer user's connection,
	// are the observer's alone and never a measured program's load.
	if len(obs.ObserverRequests) == 0 || len(obs.Requests) != 1 {
		t.Errorf("the observer's requests %d and the programs' %d, want the readers' requests the observer's alone", len(obs.ObserverRequests), len(obs.Requests))
	}
	for _, r := range obs.ObserverRequests {
		if r.Observer != "harness" || r.InstanceID != "" {
			t.Errorf("the observer's request %s is attributed to %q of %q", r.Subject, r.Observer, r.InstanceID)
		}
	}
	readings := a.stream.Readings()
	if len(readings) == 0 || !readings[0].StartedAt.Before(programStart) || readings[0].LastSeq == nil {
		t.Errorf("the stream reader's first reading %+v is not an answered read before the program started at %s", readings, programStart)
	}
	reads := a.binding.Reads()
	if len(reads) == 0 || !reads[0].StartedAt.Before(programStart) || len(reads[0].Durables) != 1 || reads[0].Durables[0].MachineID != "machine-0" {
		t.Errorf("the binding reads' first read %+v is not a read of machine-0's durable before the program started at %s", reads, programStart)
	} else if d := reads[0].Durables[0]; d.Error != nil || d.Found {
		t.Errorf("the first read of machine-0's durable, before any listener, is not an answer that finds none: %+v", d)
	}
}

// countersFakeRun is the counters observer through a whole fake run: the taps on a NATS server of
// the run's own, the head capture's listener m0a as one child whose output is its captured
// stderr, the head capture's /metrics answers at the baseline and the settle, and the attempt's
// finalization, which runs the observer's finalizers on the stored outputs.
func countersFakeRun(t *testing.T, run *EffectiveRun, d *countersTestDriver) (EndRecord, *countersObserver) {
	t.Helper()
	_, cluster := countersTestCluster(t)
	d.cluster = cluster
	o := countersTestObserver(d)
	store := newMemoryStore()
	rec := startedRecorder(t, store, "counters-fake-run", "pod-1", time.Now().UTC(), ExecutorLoad)
	ctx := testwait.Context(t)
	if err := o.Prepare(ctx, &ObserverContext{Run: run, Recorder: rec, WorkDir: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	for _, f := range o.Finalizers() {
		rec.Finalizers = append(rec.Finalizers, f)
	}
	d.run(t, ctx, "before")

	stderr := filepath.Join(t.TempDir(), "m0a.stderr")
	if err := os.WriteFile(stderr, capturedFixture(t, headCapture+"/processes/m0a/stderr"), 0o644); err != nil {
		t.Fatal(err)
	}
	script := `trap 'exit 0' TERM
cat "$0" >&2
printf 'ready\n'
while :; do sleep 0.05; done`
	child, err := rec.StartChild(ctx, programListener, "m0a", exec.Command("/bin/sh", "-c", script, stderr))
	if err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the listener stand-in writes ready", func() (int64, bool) {
		n := child.Output().Streams[0].Bytes
		return n, n > 0
	})
	for _, moment := range []string{"after", "phase one", "phase two", "producers", "end"} {
		d.run(t, ctx, moment)
	}
	end, _, err := rec.FinalizeAndPublish(ctx, FinalizeConfig{Bound: time.Minute, LoadOffered: true})
	if err != nil {
		t.Fatal(err)
	}
	return end, o
}

// The observer's finalizers run in their order on the finalized evidence: the never-relayed
// admission, which a normal run admits nothing in; the shutdown relay ends, of which the captured
// listener wrote none after the workload cut; and the comparison writer, which writes a record
// comparison-v1 takes, with the captured listener's relays and its served series, and lacks no
// input: the acknowledgement tap keeps the time it took each acknowledgement, and side A's event
// bracket hook reads around each event.
func TestTheCountersFinalizersRunInOrderOnAFakeRun(t *testing.T) {
	t.Parallel()
	d := &countersTestDriver{records: CountersRecords{BaselineServed: baselineListenerServed(t),
		Processes: []RelayProcess{{InstanceID: "m0a", MachineID: "machine-0", ProcessID: "25d38f012c935dbaa2bd1fa704218a4b"}}}}
	d.scrape = capturedListenerMetrics(t)
	end, _ := countersFakeRun(t, countersTestRun([]string{"h-v-events"}, nil), d)

	var names []string
	for _, f := range end.Finalizers {
		if f.Observer == countersObserverName {
			names = append(names, f.Name)
		}
	}
	if want := []string{neverRelayedFinalizerName, shutdownRelayEndFinalizerName, comparisonFinalizerName}; !slices.Equal(names, want) {
		t.Fatalf("the counters finalizers ran as %v (%+v), want %v", names, end.Finalizers, want)
	}
	byName := map[string]FinalizerResult{}
	for _, f := range end.Finalizers {
		byName[f.Name] = f
	}
	if f := byName[neverRelayedFinalizerName]; f.Verdict != VerdictPass || f.Record["variant"] != VariantNormal {
		t.Errorf("the never-relayed admission of a normal run: %s %v", f.Verdict, f.Record)
	}
	if f := byName[shutdownRelayEndFinalizerName]; f.Verdict != VerdictPass || f.Record["workload_cut_at"] == nil {
		t.Errorf("the shutdown relay ends, none after the cut: %s %v", f.Verdict, f.Record)
	}
	f := byName[comparisonFinalizerName]
	missing, _ := f.Record["missing"].([]string)
	if f.Verdict != VerdictPass || len(missing) > 0 {
		t.Fatalf("the comparison writer: %s, missing %v", f.Verdict, missing)
	}
	if err := comparisonSchemaError(t, "", d.comparison); err != nil {
		t.Fatalf("the written comparison violates comparison-v1: %v", err)
	}
	c, err := ParseComparison(d.comparison)
	if err != nil {
		t.Fatal(err)
	}
	var receipts ReceiptsRecord
	if err := json.Unmarshal(c.Receipts, &receipts); err != nil {
		t.Fatal(err)
	}
	if len(receipts.Relays) == 0 || !receipts.Tap.Complete {
		t.Errorf("the receipts hold %d relays of the captured listener and a tap complete %v; want its relays and a complete tap", len(receipts.Relays), receipts.Tap.Complete)
	}
	if !slices.ContainsFunc(c.Series, func(r SeriesRow) bool { return r.Series == receivedSeries && r.ProgramValue != nil }) {
		t.Errorf("the series hold no served row of %s from the settled scrape: %d rows", receivedSeries, len(c.Series))
	}
}

// Each input the comparison writer lacks is named and leaves its part incomplete, never zero: a
// run that reached no settle has no series and no workload cut; a baseline scrape that failed is
// named; an acknowledgement tap that is incomplete leaves the restart sum without its value; and a
// record a check needs a section of that no source gives does not validate, so no comparison is
// written.
func TestTheComparisonWriterKeepsEachMissingInputIncomplete(t *testing.T) {
	t.Parallel()
	write := func(t *testing.T, run *EffectiveRun, d *countersTestDriver, moments []string, before func(*countersAttempt)) (FinalizerResult, *countersTestDriver) {
		t.Helper()
		_, cluster := countersTestCluster(t)
		d.cluster = cluster
		o := countersTestObserver(d)
		rec := startedRecorder(t, newMemoryStore(), "counters-missing", "pod-1", time.Now().UTC(), ExecutorLoad)
		ctx := testwait.Context(t)
		if err := o.Prepare(ctx, &ObserverContext{Run: run, Recorder: rec, WorkDir: t.TempDir()}); err != nil {
			t.Fatal(err)
		}
		for _, m := range moments {
			d.run(t, ctx, m)
		}
		a, err := o.attempt(rec.RunID, rec.PodUID)
		if err != nil {
			t.Fatal(err)
		}
		if before != nil {
			before(a)
		}
		res, err := a.writeComparison(ctx, &FinalizationInput{RunID: rec.RunID, PodUID: rec.PodUID, Store: rec.Store})
		if err != nil {
			t.Fatal(err)
		}
		return res, d
	}
	named := func(res FinalizerResult, part string) bool {
		missing, _ := res.Record["missing"].([]string)
		return slices.ContainsFunc(missing, func(m string) bool { return strings.Contains(m, part) })
	}
	served := baselineListenerServed(t)

	t.Run("no settle", func(t *testing.T) {
		t.Parallel()
		res, d := write(t, countersTestRun([]string{"h-v-events"}, nil), &countersTestDriver{scrape: capturedListenerMetrics(t)}, []string{"before", "after"}, nil)
		c, err := ParseComparison(d.comparison)
		switch {
		case err != nil:
			t.Fatal(err)
		case res.Verdict != VerdictIncomplete || !named(res, "the settle"):
			t.Errorf("a run with no settle: %s %v", res.Verdict, res.Record["missing"])
		case len(c.Series) != 0:
			t.Errorf("a run with no settled scrape has %d series rows", len(c.Series))
		}
	})
	t.Run("a failed baseline scrape", func(t *testing.T) {
		t.Parallel()
		d := &countersTestDriver{records: CountersRecords{BaselineServed: served}}
		calls := 0
		end := capturedListenerMetrics(t)
		d.scrape = func(ctx context.Context) ([]ProgramMetrics, error) {
			if calls++; calls == 1 {
				return nil, errors.New("connection refused")
			}
			return end(ctx)
		}
		res, _ := write(t, countersTestRun([]string{"h-v-events"}, nil), d, []string{"before", "after", "phase one", "phase two", "end"}, nil)
		if res.Verdict != VerdictIncomplete || !named(res, "the baseline scrape: connection refused") {
			t.Errorf("a failed baseline scrape: %s %v", res.Verdict, res.Record["missing"])
		}
	})
	t.Run("an incomplete acknowledgement tap", func(t *testing.T) {
		t.Parallel()
		d := &countersTestDriver{records: CountersRecords{BaselineServed: served}, scrape: capturedListenerMetrics(t)}
		res, d := write(t, countersTestRun([]string{"h-v-events"}, nil), d, []string{"before", "after", "phase one", "phase two", "end"}, func(a *countersAttempt) {
			a.mu.Lock()
			a.acks.conn.Close()
			a.mu.Unlock()
		})
		if !named(res, "the acknowledgement tap") {
			t.Errorf("an incomplete acknowledgement tap is not named: %v", res.Record["missing"])
		}
		c, err := ParseComparison(d.comparison)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(c.Series, func(r SeriesRow) bool { return r.Series == restartSeries && len(r.Labels) == 0 })
		if i < 0 || c.Series[i].Verdict != RowIncomplete || c.Series[i].HarnessValue != nil || !strings.Contains(deref(c.Series[i].Reason), "acknowledgement tap") {
			t.Errorf("the restarts summed over every reason, with the tap incomplete: %+v", c.Series)
		}
	})
	t.Run("a section the check needs and no source gives", func(t *testing.T) {
		t.Parallel()
		d := &countersTestDriver{records: CountersRecords{BaselineServed: served}, scrape: capturedListenerMetrics(t)}
		res, d := write(t, countersTestRun([]string{"h-v-counters"}, nil), d, []string{"before", "after", "phase one", "phase two", "end"}, nil)
		if res.Verdict != VerdictIncomplete || res.Record["schema"] == nil || d.comparison != nil {
			t.Errorf("a record of h-v-counters with no API section: %s %v, written %v", res.Verdict, res.Record["schema"], d.comparison != nil)
		}
	})
}

// countersTestEvent is an event record of phase with fields.
func countersTestEvent(name, phase string, at time.Time, params, fields map[string]any) EventRecord {
	return EventRecord{Name: name, Phase: new(phase), StartedAt: at, Params: params, Fields: fields}
}

// restartScrape is a listener's /metrics answer serving count restarts of reason.
func restartScrape(reason, count string) []ProgramMetrics {
	body := "# TYPE envoy_session_consumer_restarts_total counter\nenvoy_session_consumer_restarts_total{reason=\"" + reason + "\"} " + count + "\n"
	return []ProgramMetrics{{Program: programListener, InstanceID: "m0a", Body: []byte(body)}}
}

// A restart window is the phase that holds its reason's maker, from that phase's start scrape to
// the next's. Its restarts made are its maker's with a CREATED advisory inside it; every event of
// the window is listed with the reasons it can make; and only an event that can make the window's
// reason leaves it not isolated: pause_relays makes redeliver alone, so a lost window it pauses
// relays in still compares, and redeliver-as-lost can fail it.
func TestARestartWindowCountsOnlyTheEventsThatMakeItsReason(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	next := start.Add(9 * time.Minute)
	phases := []RunPhase{
		{Name: "lost-window", Events: []PhaseEvent{{Event: restartLostEvent}, {Event: pauseRelaysEvent}}},
		{Name: "after-lost"},
	}
	created := func(at time.Time) map[string]any {
		return map[string]any{"consumer_created": map[string]any{"type": "io.nats.jetstream.advisory.v1.consumer_action", "timestamp": at}}
	}
	lost := countersTestEvent(restartLostEvent, "lost-window", start.Add(time.Minute), map[string]any{"count": 3},
		map[string]any{"restarts": []any{created(start.Add(2 * time.Minute)), created(start.Add(3 * time.Minute)), map[string]any{"consumer_created": nil}}})
	pause := countersTestEvent(pauseRelaysEvent, "lost-window", start.Add(5*time.Minute), map[string]any{"share": 0.01}, nil)
	ev := func(events ...EventRecord) *CountersEvidence {
		return &CountersEvidence{Phases: []CountersPhaseScrape{
			{Phase: "lost-window", At: start, Metrics: restartScrape("lost", "4")},
			{Phase: "after-lost", At: next, Metrics: restartScrape("lost", "6")},
		}, Records: CountersRecords{Events: events}}
	}

	windows, records := restartWindows(phases, ev(lost, pause))
	if len(windows) != 1 || len(records) != 1 {
		t.Fatalf("the windows %+v, want the lost window alone", windows)
	}
	w := windows[0]
	if w.Reason != restartLost || !w.From.Equal(start) || !w.To.Equal(next) || w.Made != 2 || len(w.Contaminants) != 0 ||
		w.ServedFrom == nil || *w.ServedFrom != 4 || w.ServedTo == nil || *w.ServedTo != 6 {
		t.Errorf("the lost window: %+v", w)
	}
	listed := map[string][]string{}
	for _, e := range records[0].Events {
		listed[e.Event] = e.Reasons
	}
	if !slices.Equal(listed[pauseRelaysEvent], []string{restartRedeliver}) || !slices.Contains(listed[restartLostEvent], restartLost) {
		t.Errorf("the window's events and their reasons: %v", listed)
	}
	values, err := ConsumerRestartValues(RestartEvidence{Windows: windows})
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(values, func(v HarnessValue) bool { return v.Window == restartLost }); i < 0 || values[i].Value == nil || *values[i].Value != 2 {
		t.Errorf("the lost window's value, with relays paused in it: %+v", values)
	}

	for _, row := range []struct {
		name         string
		event        EventRecord
		contaminates bool
	}{
		{"a kill of the delivering replica", countersTestEvent("kill_delivering_replica", "lost-window", start.Add(4*time.Minute), nil, nil), true},
		{"a kill of a server", countersTestEvent("kill_nats_server", "lost-window", start.Add(4*time.Minute), nil, nil), true},
		{"a repair's consumer delete", countersTestEvent(repairAtConfirmEvent, "lost-window", start.Add(4*time.Minute), nil, nil), true},
		{"a not_ready refusal's listener start", countersTestEvent(registrationRefusalEvent, "lost-window", start.Add(4*time.Minute), map[string]any{"cause": "not_ready"}, nil), true},
		{"an event no catalogue names", countersTestEvent("unnamed_event", "lost-window", start.Add(4*time.Minute), nil, nil), true},
		{"a refusal of the request's shape", countersTestEvent(registrationRefusalEvent, "lost-window", start.Add(4*time.Minute), map[string]any{"cause": "content_type_not_json"}, nil), false},
		{"a kill in the next phase", countersTestEvent("kill_delivering_replica", "after-lost", next.Add(time.Minute), nil, nil), false},
	} {
		windows, _ := restartWindows(phases, ev(lost, pause, row.event))
		if got := slices.Contains(windows[0].Contaminants, row.event.Name); got != row.contaminates {
			t.Errorf("%s: a contaminant %v, want %v (%v)", row.name, got, row.contaminates, windows[0].Contaminants)
		}
	}
}

// The observer runs the case census_case or gauge_case names once the producers stop, with the
// moment they stopped, and registers no act then for a run that names neither; a run of probe
// stops refuses to go on without the probe the driver starts.
func TestTheCountersObserverRunsTheCaseItsKnobNamesOnceTheProducersStop(t *testing.T) {
	t.Parallel()
	prepare := func(t *testing.T, d *countersTestDriver, knobs map[string]any) *countersAttempt {
		t.Helper()
		o := countersTestObserver(d)
		rec := startedRecorder(t, newMemoryStore(), "counters-cases", "pod-1", time.Now().UTC(), ExecutorLoad)
		check := censusCheck
		if _, gauge := knobs[gaugeCaseKnob]; gauge {
			check = trafficCheck
		}
		if err := o.Prepare(context.Background(), &ObserverContext{Run: countersTestRun([]string{check}, knobs), Recorder: rec, WorkDir: t.TempDir()}); err != nil {
			t.Fatal(err)
		}
		a, err := o.attempt(rec.RunID, rec.PodUID)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	t.Run("no knob", func(t *testing.T) {
		t.Parallel()
		d := &countersTestDriver{}
		prepare(t, d, nil)
		if slices.Contains(d.moments, "producers") {
			t.Errorf("a run with no case registered an act once the producers stop: %v", d.moments)
		}
	})
	t.Run("census_case", func(t *testing.T) {
		t.Parallel()
		var given *CensusCaseRun
		d := &countersTestDriver{census: func(name string) (*CensusCaseRun, error) {
			given = &CensusCaseRun{Case: name, Build: CensusNormal, Now: time.Now}
			return given, nil
		}}
		a := prepare(t, d, map[string]any{censusCaseKnob: CensusCaseRecordOnlyLoss})
		before := time.Now()
		d.run(t, context.Background(), "producers")
		switch {
		case a.census == nil:
			t.Fatal("the census case ran no record")
		case given.ProducersStopped.Before(before):
			t.Errorf("the case was given the producers' stop %s, before the moment they stopped", given.ProducersStopped)
		case len(a.census.Problems) != 1 || !strings.Contains(a.census.Problems[0], "envoy_observation_test"):
			t.Errorf("the record-loss case on a normal build: %v", a.census.Problems)
		}
	})
	t.Run("gauge_case", func(t *testing.T) {
		t.Parallel()
		d := &countersTestDriver{gauge: func(name string) (*GaugeCaseRun, error) {
			return &GaugeCaseRun{Case: "another_case"}, nil
		}}
		prepare(t, d, map[string]any{gaugeCaseKnob: GaugeCaseTwoProcessBinding})
		d.mu.Lock()
		acts := d.acts["producers"]
		d.mu.Unlock()
		if len(acts) != 1 {
			t.Fatalf("%d acts once the producers stop", len(acts))
		}
		if err := acts[0](context.Background()); err == nil || !strings.Contains(err.Error(), "another_case") {
			t.Errorf("a case of another name than the knob's ran: %v", err)
		}
	})
	t.Run("probe_stops", func(t *testing.T) {
		t.Parallel()
		d := &countersTestDriver{scrape: func(context.Context) ([]ProgramMetrics, error) { return nil, nil }}
		a := prepare(t, d, map[string]any{probeStopsKnob: map[string]any{"two": stopRolePath}})
		if err := a.afterPrograms(context.Background()); err == nil || !strings.Contains(err.Error(), "starts no probe") {
			t.Errorf("probe stops with no probe: %v", err)
		}
		if err := a.atPhase(context.Background(), "two"); err == nil || !strings.Contains(err.Error(), stopRolePath) {
			t.Errorf("a stop's phase with no probe: %v", err)
		}
	})
}

// comparison.probe is a ProbeSection: the pacer's record, the stops in the order of their phases,
// the evaluator's intervals (ProbeIntervalsOf) and each probe generation's sends, receipts and
// overdue counts from its lines (AddLines), which comparison-v1 takes.
func TestTheProbeSectionHoldsEachGenerationsLinesAndTheIntervals(t *testing.T) {
	t.Parallel()
	lines := NewProbeLines(clock.Real())
	if _, err := lines.Write(capturedFixture(t, "head-cc8799f4/probe-control/processes/probe-obs/stdout")); err != nil {
		t.Fatal(err)
	}
	captured := lines.All()
	if len(captured) == 0 {
		t.Fatal("the captured probe wrote no line")
	}
	at := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	a := &countersAttempt{paced: &PacedProbe{},
		probeProcesses: map[int]*ProbeProcess{1: {Lines: lines}, 2: {Lines: NewProbeLines(clock.Real())}},
		stops:          []ProbeStopRecord{newStopRecord(stopSends, alertProbeStopped, LineMark{At: at.Add(time.Hour)}), newStopRecord(stopRolePath, alertProbeOverdue, LineMark{At: at})}}
	intervals := &EvaluatorIntervals{ProbeScrapeS: 15, ListenerScrapeS: 15, EvaluationS: 15}
	raw, err := a.probeRecord(intervals)
	if err != nil {
		t.Fatal(err)
	}
	if err := comparisonSchemaError(t, "#/$defs/probe", raw); err != nil {
		t.Fatalf("the probe section violates comparison-v1: %v", err)
	}
	var got ProbeSection
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	var want ProbeSection
	want.AddLines(1, captured)
	events := func(s ProbeSection) (n int) {
		for _, p := range s.Paths {
			n += len(p.Sends) + len(p.Receipts) + len(p.Overdue)
		}
		return n
	}
	switch {
	case got.Intervals == nil || *got.Intervals.ProbeScrapeS != 15 || *got.Intervals.EvaluationS != 15:
		t.Errorf("the section's intervals: %+v", got.Intervals)
	case events(got) == 0 || events(got) != events(want):
		t.Errorf("the section's paths hold %d events of the captured generation's lines, want %d", events(got), events(want))
	case len(got.Stops) != 2 || got.Stops[0].Stop != stopRolePath || got.Stops[1].Stop != stopSends:
		t.Errorf("the stops in the order of their phases: %+v", got.Stops)
	}
	none, err := a.probeRecord(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(none, &got); err != nil || got.Intervals != nil {
		t.Errorf("a run with no evaluator's intervals: %s (%v)", none, err)
	}
}

// The observer asks for no census or gauge case action, and no census part of the settle, in a run
// of another check than the one that holds the reader cases, whatever its knobs name.
func TestTheCountersObserverAsksForNoCaseActionOutsideItsCheck(t *testing.T) {
	t.Parallel()
	refuse := func(name string) error { return errors.New("the driver gives no case action " + name + " in this run") }
	d := &countersTestDriver{scrape: func(context.Context) ([]ProgramMetrics, error) { return nil, nil },
		census: func(name string) (*CensusCaseRun, error) { return nil, refuse(name) },
		gauge:  func(name string) (*GaugeCaseRun, error) { return nil, refuse(name) }}
	o := countersTestObserver(d)
	rec := startedRecorder(t, newMemoryStore(), "counters-no-case", "pod-1", time.Now().UTC(), ExecutorLoad)
	run := countersTestRun([]string{"h-v-events"}, map[string]any{censusCaseKnob: CensusCaseStableProfile, gaugeCaseKnob: GaugeCaseTwoProcessBinding})
	if err := o.Prepare(context.Background(), &ObserverContext{Run: run, Recorder: rec, WorkDir: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	for _, moment := range []string{"producers", "end"} {
		d.run(t, context.Background(), moment)
	}
	if slices.Contains(d.moments, "producers") || len(d.asked) != 0 {
		t.Errorf("a run of h-v-events registered %v and asked for %v", d.moments, d.asked)
	}
}

// Where two sources give the harness value of one row, the row compares one value only where they
// agree within its tolerance, and the record lists both; otherwise the row has no value and names
// both, never keeping one silently.
func TestTwoSourcesOfOneRowAreComparedNotKept(t *testing.T) {
	t.Parallel()
	value := func(source string, v float64) HarnessValue {
		return HarnessValue{Program: cmdListener, Series: relayRepliesSeries, Labels: map[string]string{"word": "nak"}, Value: new(v)}
	}
	var agree countersHarnessValues
	agree.add("receipts.go", value("receipts.go", 1000))
	agree.add("events_lifecycle.go (feeds)", value("feeds", 1005))
	if len(agree.values) != 1 || agree.values[0].Value == nil || *agree.values[0].Value != 1000 {
		t.Errorf("two values within 1%%: %+v", agree.values)
	}
	if shared := agree.sharedRows(); len(shared) != 1 || len(shared[0].Sources) != 2 || !shared[0].Agree {
		t.Errorf("the record's shared rows: %+v", shared)
	}
	var differ countersHarnessValues
	differ.add("receipts.go", value("receipts.go", 1000))
	differ.add("events_lifecycle.go (feeds)", value("feeds", 5))
	v := differ.values[0]
	if v.Value != nil || !strings.Contains(v.Reason, "receipts.go gives 1000") || !strings.Contains(v.Reason, "gives 5") {
		t.Errorf("two values that disagree: %+v", v)
	}
	if shared := differ.sharedRows(); len(shared) != 1 || shared[0].Agree {
		t.Errorf("the record's shared rows: %+v", shared)
	}
}
