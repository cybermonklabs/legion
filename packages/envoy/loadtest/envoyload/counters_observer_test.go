package envoyload

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

// countersTestView is a double of side A's driver view as the counters observer reads it
// (driverReads): each read answers what the test gives it, a running generation's /metrics through
// metrics, the run's settle settle, and the record so far record; it counts the reader-case parts
// the observer asked for.
type countersTestView struct {
	mu          sync.Mutex
	conn        *nats.Conn
	operations  map[string]OperationIdentity
	identities  []ObserverIdentity
	servers     []string
	generations []DriverGeneration
	metrics     func(ctx context.Context, instance string) ([]byte, error)
	settle      DriverSettle
	stored      func(context.Context, uint64) ([]StoredMessage, error)
	record      DriverRecord
	readerCases *ReaderCaseDriver
	asked       int
	probe       ProbeControl
	lastScrapes []GenerationScrape
	folder      *ResultsFolder
	folderErr   error
	logs        []ServerLog
}

func (v *countersTestView) HarnessIdentities() []ObserverIdentity {
	if v.identities != nil {
		return slices.Clone(v.identities)
	}
	return []ObserverIdentity{{User: "harness", Account: AccountENVOY, InboxPrefix: "_INBOX.harness", ConnectionName: "harness"}}
}

func (v *countersTestView) OperationIdentities() map[string]OperationIdentity {
	return maps.Clone(v.operations)
}

func (v *countersTestView) ObserverConn(context.Context) (*nats.Conn, error) {
	if v.conn == nil {
		return nil, errors.New("the test view has no observer connection")
	}
	return v.conn, nil
}

func (v *countersTestView) Servers() []string { return v.servers }

func (v *countersTestView) Connz(_ context.Context, server string) ([]json.RawMessage, error) {
	page, err := json.Marshal(ConnzRead{ServerID: server, Now: time.Now()})
	return []json.RawMessage{page}, err
}

func (v *countersTestView) Varz(context.Context, string) (json.RawMessage, error) {
	return json.Marshal(map[string]any{"now": time.Now()})
}

func (v *countersTestView) Generations() []DriverGeneration { return slices.Clone(v.generations) }

func (v *countersTestView) Metrics(ctx context.Context, instance string) ([]byte, error) {
	if v.metrics == nil {
		return nil, errors.New("the test view reads no /metrics")
	}
	return v.metrics(ctx, instance)
}

func (v *countersTestView) Settle(context.Context) (DriverSettle, error) { return v.settle, nil }

func (v *countersTestView) PauseRegistrations() (func(), error) { return func() {}, nil }

func (v *countersTestView) StoredThrough(ctx context.Context, seq uint64) ([]StoredMessage, error) {
	if v.stored != nil {
		return v.stored(ctx, seq)
	}
	return []StoredMessage{}, nil
}

func (v *countersTestView) Record() DriverRecord { return v.record }

func (v *countersTestView) ReaderCases() *ReaderCaseDriver {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.asked++
	return v.readerCases
}

func (v *countersTestView) Probe() ProbeControl { return v.probe }

func (v *countersTestView) LastScrapes(context.Context) ([]GenerationScrape, error) {
	return slices.Clone(v.lastScrapes), nil
}

func (v *countersTestView) ResultsFolder() (*ResultsFolder, error) {
	if v.folder == nil {
		return nil, cmp.Or(v.folderErr, errors.New("the test view has no results folder"))
	}
	return v.folder, nil
}

func (v *countersTestView) ServerLogs(context.Context) ([]ServerLog, error) {
	if v.logs == nil {
		return nil, errors.New("the test view reads no server's log")
	}
	return v.logs, nil
}

// run runs the attempt's act at each of moments, in order, on v: before (the servers serve),
// after (the first generations are ready), phase <name>, producers and end (before the end stop).
func (v *countersTestView) run(t *testing.T, ctx context.Context, a *countersAttempt, moments ...string) {
	t.Helper()
	for _, moment := range moments {
		m, phase := map[string]DriverMoment{"before": MomentServersServe, "after": MomentFirstGenerationsReady, "producers": MomentProducersStopped,
			"end": MomentBeforeEndStop, "stopped": MomentProgramsStopped}[moment], ""
		if name, ok := strings.CutPrefix(moment, "phase "); ok {
			m, phase = MomentPhaseStart, name
		}
		if err := a.act(ctx, m, phase, v); err != nil {
			t.Fatalf("the act at %s: %v", moment, err)
		}
	}
}

// countersPrepare prepares o for run on rec as a run of executor load prepares it: on the run's
// own driver, which takes the observer's hooks while its Prepare runs (attachObservers). It
// answers the attempt and the driver.
func countersPrepare(t *testing.T, o *countersObserver, run *EffectiveRun, rec *AttemptRecorder) (*countersAttempt, *LoadDriver) {
	t.Helper()
	d := newLoadDriver(run)
	d.prepare(countersObserverName)
	if err := errors.Join(o.Prepare(context.Background(), &ObserverContext{Run: run, Recorder: rec, WorkDir: t.TempDir(), Driver: d}), d.prepared()); err != nil {
		t.Fatal(err)
	}
	a, err := o.attempt(rec.RunID, rec.PodUID)
	if err != nil {
		t.Fatal(err)
	}
	return a, d
}

// hookedMoments is each moment d holds a hook of the observer counters at, in the run's order.
func hookedMoments(t *testing.T, d *LoadDriver) []DriverMoment {
	t.Helper()
	var out []DriverMoment
	for _, m := range driverMoments {
		hooks, err := d.due(m)
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(hooks, func(h driverHook) bool { return h.observer == countersObserverName }) {
			out = append(out, m)
		}
	}
	return out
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

// countersTestSettle is the run's own settle of a run that drained its live work and read its
// consumers.
func countersTestSettle() DriverSettle {
	return DriverSettle{Phase: "two", ProducersStoppedAt: time.Now(), SettledAt: time.Now(), Consumers: json.RawMessage(`{"values":[]}`)}
}

// countersTestCluster is a NATS server of the test's own with JetStream and the notification
// stream, which carries the subjects the stream carries and so no relay subject, and the driver
// view the observer reads it through: a connection of the harness's observer identity, the server
// nats-0, the listener m0a running, and a settle that drained its live work.
func countersTestCluster(t *testing.T) (string, *countersTestView) {
	t.Helper()
	_, url := testnats.Start(t)
	conn, err := nats.Connect(url, nats.Name("harness"), nats.CustomInboxPrefix("_INBOX.harness"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: bus.StreamCarriedSubjects()}); err != nil {
		t.Fatal(err)
	}
	return url, &countersTestView{conn: conn, servers: []string{"nats-0"}, settle: countersTestSettle(),
		generations: []DriverGeneration{{Program: programListener, InstanceID: "m0a", MachineID: "machine-0", Address: "127.0.0.1:18080", InboxPrefix: "_INBOX.m0a", NATSUser: "listener-m0a"}}}
}

// capturedListenerMetrics answers every read of m0a's /metrics with the head capture's answer at
// the capture's end.
func capturedListenerMetrics(t *testing.T) func(context.Context, string) ([]byte, error) {
	body := capturedFixture(t, headCapture+"/metrics/end/m0a.prom")
	return func(context.Context, string) ([]byte, error) { return body, nil }
}

// baselineListenerServed is the series families the baseline capture's listener serves.
func baselineListenerServed(t *testing.T) []string {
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
	return families
}

// comparisonOf is the comparison object a finalizer's result returns.
func comparisonOf(t *testing.T, res FinalizerResult) ExtensionObject {
	t.Helper()
	if res.Comparison == nil {
		return nil
	}
	var ext ExtensionObject
	if err := json.Unmarshal(res.Comparison, &ext); err != nil {
		t.Fatal(err)
	}
	return ext
}

// The observer counters is registered, so every committed run file of side B that names it
// renders but for the waits on side A it names; it acts at side A's driver's moments, so a run with
// no driver, of an executor other than load, is refused, naming the driver.
func TestTheCountersObserverIsRegisteredAndItsRunFilesRender(t *testing.T) {
	t.Parallel()
	o, ok := lookupObserver(countersObserverName)
	if !ok {
		t.Fatalf("observer %q is not registered", countersObserverName)
	}
	store := newMemoryStore()
	rec := startedRecorder(t, store, "counters-registered", "pod-1", time.Now().UTC(), ExecutorLoad)
	if err := o.Prepare(context.Background(), &ObserverContext{Run: countersTestRun([]string{"h-v-events"}, nil), Recorder: rec, WorkDir: t.TempDir()}); err == nil ||
		!strings.Contains(err.Error(), "ObserverContext.Driver") {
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

// Prepare registers the observer's acts on the run's own driver (LoadDriver.On), and reads nothing
// of the run: once the servers serve, before any program, the request, reply and acknowledgement
// taps, the stream reader and the binding reads start on the run's observer connection, each with
// a reading of its own, so a program started after it has its first request in the record. A run
// of a reader case acts once the producers stop too. The observer subscribes no session's relay
// subject: the send route's probe reads a relay subject no subscription holds as a stopped session
// (cmd/listener/connection_probe.go), so a request there still gets no responders.
func TestCountersPrepareStartsTheTapsAndReadersBeforeAnyProgram(t *testing.T) {
	t.Parallel()
	url, v := countersTestCluster(t)
	v.identities = []ObserverIdentity{
		{User: "harness", Account: AccountENVOY, InboxPrefix: "_INBOX.harness", ConnectionName: "harness"},
		{User: "harness-admin", Account: AccountENVOY, InboxPrefix: "_HARNESS.admin", ConnectionName: "harness-admin"},
	}
	v.operations = map[string]OperationIdentity{"m0a": {NATSUser: "listener-m0a-operation", InboxPrefix: "_OPERATION.m0a"}}
	o := &countersObserver{clock: clock.Real()}
	rec := startedRecorder(t, newMemoryStore(), "counters-start-order", "pod-1", time.Now().UTC(), ExecutorLoad)
	ctx := testwait.Context(t)
	a, d := countersPrepare(t, o, countersTestRun([]string{"h-v-events"}, nil), rec)
	if got, want := hookedMoments(t, d), []DriverMoment{MomentServersServe, MomentFirstGenerationsReady, MomentPhaseStart, MomentBeforeEndStop, MomentProgramsStopped}; !slices.Equal(got, want) {
		t.Fatalf("the observer registered its acts at %v, want %v", got, want)
	}
	if a.view != nil || a.requests != nil {
		t.Fatal("Prepare read the run, which serves nothing until the driver's moment before the programs")
	}
	census := startedRecorder(t, newMemoryStore(), "counters-start-census", "pod-1", time.Now().UTC(), ExecutorLoad)
	if _, d := countersPrepare(t, o, countersTestRun([]string{censusCheck}, map[string]any{censusCaseKnob: CensusCaseStableProfile}), census); !slices.Contains(hookedMoments(t, d), MomentProducersStopped) {
		t.Errorf("a run of a census case registered its acts at %v, with none once the producers stop", hookedMoments(t, d))
	}
	t.Cleanup(a.stop)
	v.run(t, ctx, a, "before")

	programStart := time.Now()
	program, err := nats.Connect(url, nats.Name("envoy-listener m0a"), nats.CustomInboxPrefix("_INBOX.m0a"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(program.Close)
	if _, err := program.Request("$JS.API.STREAM.INFO."+bus.Stream, nil, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	for _, prefix := range []string{"_HARNESS.admin", "_OPERATION.m0a"} {
		conn, err := nats.Connect(url, nats.CustomInboxPrefix(prefix))
		if err != nil {
			t.Fatal(err)
		}
		_, requestErr := conn.Request("$JS.API.STREAM.INFO."+bus.Stream, nil, 10*time.Second)
		conn.Close()
		if requestErr != nil {
			t.Fatal(requestErr)
		}
	}
	if err := a.requests.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	obs, err := a.requests.Observe(nil)
	if err != nil {
		t.Fatal(err)
	}
	if q := obs.Q(); q["m0a"] != 2 || len(q) != 1 {
		t.Errorf("the request tap holds %v of the programs' requests, want the listener's main and operation requests", q)
	}
	if len(obs.ObserverRequests) == 0 || len(obs.Requests) != 2 {
		t.Errorf("the observer's requests %d and the programs' %d, want the readers' requests the observer's alone", len(obs.ObserverRequests), len(obs.Requests))
	}
	admin := 0
	for _, r := range obs.ObserverRequests {
		if r.Observer != "harness" && r.Observer != "harness-admin" || r.InstanceID != "" || r.Subscriber != nil {
			t.Errorf("the observer's request %s is attributed to %q of %q through %+v", r.Subject, r.Observer, r.InstanceID, r.Subscriber)
		}
		if r.Observer == "harness-admin" {
			admin++
		}
	}
	if admin != 1 {
		t.Errorf("the admin made %d recorded requests, want 1 even after its connection closed and without a connz read", admin)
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
	if _, err := program.Request(bus.DeliverSubject("ses_closed"), nil, 2*time.Second); !errors.Is(err, nats.ErrNoResponders) {
		t.Errorf("a request on the relay subject of a session with no subscription answered %v, want no responders: the observer subscribes it", err)
	}
}

// countersFakeRun is the counters observer through a whole fake run: the taps on a NATS server of
// the run's own, the head capture's listener m0a as one child whose output is its captured
// stderr, the head capture's /metrics answers at the baseline and the settle, and the attempt's
// finalization, which runs the observer's finalizers on the stored outputs with the load sections
// load.
func countersFakeRun(t *testing.T, run *EffectiveRun, v *countersTestView, load *LoadSections) (EndRecord, *countersObserver) {
	t.Helper()
	_, cluster := countersTestCluster(t)
	v.conn, v.servers, v.generations, v.settle = cluster.conn, cluster.servers, cluster.generations, cluster.settle
	o := &countersObserver{clock: clock.Real()}
	store := newMemoryStore()
	rec := startedRecorder(t, store, "counters-fake-run", "pod-1", time.Now().UTC(), ExecutorLoad)
	ctx := testwait.Context(t)
	a, _ := countersPrepare(t, o, run, rec)
	rec.Finalizers = append(rec.Finalizers, o.Finalizers()...)
	v.run(t, ctx, a, "before")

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
	v.run(t, ctx, a, "after", "phase one", "phase two", "end")
	end, _, err := rec.FinalizeAndPublish(ctx, FinalizeConfig{Bound: time.Minute, LoadOffered: true, WorkloadCutAt: time.Now(), Load: load,
		ShutdownEvidence: func(ctx context.Context, _ []ProcessOutput, _ *ExecutionRecord, _ *LoadSections) []FailureRecord {
			v.run(t, ctx, a, "stopped")
			v.conn.Close()
			return nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	return end, o
}

func TestTheCountersTapCutKeepsShutdownMessagesAndRejectsEarlierLoss(t *testing.T) {
	t.Parallel()
	for _, loss := range []string{"none", "connection_closed", "flush_canceled"} {
		t.Run(loss, func(t *testing.T) {
			url, v := countersTestCluster(t)
			v.metrics = capturedListenerMetrics(t)
			store := newMemoryStore()
			rec := startedRecorder(t, store, "counters-tap-cut", "pod-1", time.Now().UTC(), ExecutorLoad)
			a, _ := countersPrepare(t, &countersObserver{clock: clock.Real()}, countersTestRun([]string{"h-v-events"}, nil), rec)
			t.Cleanup(a.stop)
			ctx := testwait.Context(t)
			v.run(t, ctx, a, "before", "after", "end")
			cut := time.Now()
			program, err := nats.Connect(url, nats.CustomInboxPrefix("_INBOX.m0a"))
			if err != nil {
				t.Fatal(err)
			}
			defer program.Close()
			subject := ackSubjectPrefix + bus.Stream + ".s-shutdown.1.1.1.1.0"
			if err := program.Publish(subject, []byte("+ACK")); err != nil {
				t.Fatal(err)
			}
			if err := program.Publish("_INBOX.m0a.shutdown", []byte(`{"type":"shutdown"}`)); err != nil {
				t.Fatal(err)
			}
			if err := program.Flush(); err != nil {
				t.Fatal(err)
			}
			if loss == "connection_closed" {
				v.conn.Close()
			}
			cutContext := ctx
			if loss == "flush_canceled" {
				var cancel context.CancelFunc
				cutContext, cancel = context.WithCancel(ctx)
				cancel()
			}
			stopErr := a.act(cutContext, MomentProgramsStopped, "", v)
			v.conn.Close()
			fin := &FinalizationInput{RunID: rec.RunID, PodUID: rec.PodUID, Store: store, WorkloadCutAt: cut}
			ev, _ := a.evidence(ctx, fin)
			in, missing := a.apiInput(ctx, ev, fin)
			if loss != "none" {
				if stopErr != nil || !errors.Is(ev.AckErr, ErrTapIncomplete) ||
					in.Fence.TransportDrainAt != nil || in.Fence.CallbackFenceAt != nil ||
					!slices.ContainsFunc(missing, func(m string) bool { return strings.Contains(m, "last flush") }) {
					t.Fatalf("loss before the cut: stop %v, ack %v, fence %+v, missing %v", stopErr, ev.AckErr, in.Fence, missing)
				}
				if loss == "connection_closed" && (!errors.Is(in.RequestsLost, ErrTapIncomplete) || !errors.Is(in.RepliesLost, ErrTapIncomplete)) {
					t.Errorf("early connection loss disappeared from the frozen records: requests %v, replies %v", in.RequestsLost, in.RepliesLost)
				}
				return
			}
			if stopErr != nil || ev.AckErr != nil || ev.Acks == nil || len(ev.Acks.SessionAcks) != 1 || ev.Acks.SessionAcks[0].Subject != subject {
				t.Fatalf("shutdown acknowledgement after the workload cut: stop %v, observation %+v, error %v", stopErr, ev.Acks, ev.AckErr)
			}
			if in.RequestsLost != nil || in.RepliesLost != nil || len(in.Replies) != 1 || in.Replies[0].Subject != "_INBOX.m0a.shutdown" {
				t.Errorf("frozen API records after observer shutdown: requests %v, replies %+v, error %v", in.RequestsLost, in.Replies, in.RepliesLost)
			}
			for _, at := range []*time.Time{in.Fence.TransportDrainAt, in.Fence.CallbackFenceAt} {
				if at == nil || at.Before(cut) {
					t.Errorf("tap fence %+v does not follow workload cut %s", in.Fence, cut)
				}
			}
			if err := a.act(ctx, MomentProgramsStopped, "", v); err != nil {
				t.Errorf("repeated tap cut after the connection closed: %v", err)
			}
		})
	}
}

// The observer's finalizers run in their order on the finalized evidence: the never-relayed
// admission, which a normal run admits nothing in; the shutdown relay ends, of which the captured
// listener wrote none after the workload cut the record holds; and the comparison writer, which
// returns a record comparison-v1 takes as the end record's comparison, with the captured listener's
// relays, its process from the record's program map and its own relay records, and its served
// series, the baseline build's from side A's record. It lacks no input h-v-events reads: the run
// made no event, so no record each caused event must cause is missing; and with no served-series
// list of the listener's build, its oldest owed age compares no sample of any round. Its own
// record accounts for session connection losses and lists no registration hold or registry read.
func TestTheCountersFinalizersRunInOrderOnAFakeRun(t *testing.T) {
	t.Parallel()
	v := &countersTestView{metrics: capturedListenerMetrics(t), record: DriverRecord{BaselineSeries: map[string][]string{"m0a": baselineListenerServed(t)}}}
	programs, err := json.Marshal([]map[string]any{{"program": programListener, "instance_id": "m0a", "connection_names": []string{"envoy-listener m0a"}, "started_at": time.Now()}})
	if err != nil {
		t.Fatal(err)
	}
	end, o := countersFakeRun(t, countersTestRun([]string{"h-v-events"}, nil), v, &LoadSections{Programs: programs})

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
	if f.Verdict != VerdictPass || len(missing) != 0 {
		t.Fatalf("the comparison writer: %s, missing %v, want a pass with no input missing", f.Verdict, missing)
	}
	notExercised, _ := f.Record["relay_refusals_not_exercised"].([]relayRefusalNotExercised)
	if len(notExercised) == 0 || len(notExercised) != len(RelayRefusalsNotExercised()) || notExercised[0].Cause == "" {
		t.Errorf("the comparison writer lists the relay refusal reasons no harness input causes as %+v, want each of %v", notExercised, RelayRefusalsNotExercised())
	}
	if gaps, ok := f.Record["subscription_gaps"].([]subscriptionGapRecord); !ok || len(gaps) != 0 {
		t.Errorf("the comparison writer's record lists the gaps of the sessions' subscriptions as %#v, want none in a run that closed no session's connection", f.Record["subscription_gaps"])
	}
	if observed, ok := f.Record["connection_losses_observed"].(bool); !ok || !observed {
		t.Errorf("the comparison writer did not account for the driver's connection losses: %v", f.Record["connection_losses_observed"])
	}
	holds, _ := f.Record["registration_holds"].([]RegistrationHold)
	reads, _ := f.Record["registry_reads"].([]RegistryRead)
	if holds == nil || reads == nil || len(holds) != 0 || len(reads) != 0 {
		t.Errorf("the comparison writer's record lists the holds %#v and the registry reads %#v, want none of each in a run that held no session",
			f.Record["registration_holds"], f.Record["registry_reads"])
	}
	if err := comparisonSchemaError(t, "", end.Comparison); err != nil {
		t.Fatalf("the end record's comparison violates comparison-v1: %v", err)
	}
	c, err := ParseComparison(end.Comparison)
	if err != nil {
		t.Fatal(err)
	}
	var receipts ReceiptsRecord
	if err := json.Unmarshal(c.Receipts, &receipts); err != nil {
		t.Fatal(err)
	}
	if len(receipts.Relays) == 0 || !receipts.Tap.Complete || len(receipts.RelayProblems) != 0 {
		t.Errorf("the receipts hold %d relays of the captured listener, a tap complete %v and the problems %v; want its relays, a complete tap and none",
			len(receipts.Relays), receipts.Tap.Complete, receipts.RelayProblems)
	}
	if !slices.ContainsFunc(c.Series, func(r SeriesRow) bool { return r.Series == receivedSeries && r.ProgramValue != nil }) {
		t.Errorf("the series hold no served row of %s from the settled scrape: %d rows", receivedSeries, len(c.Series))
	}
	owed, why := owedAgeOf(c)
	if owed == nil {
		t.Fatalf("the record holds no oldest owed age: %s", why)
	}
	a, err := o.attempt(end.RunID, end.Attempt.PodUID)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.rounds) == 0 {
		t.Fatal("the observer took no scrape round of its own")
	}
	if owed.Build.Rule != OwedRuleNotCompared || owed.Build.Commit != testHarnessCommit || len(owed.Samples) != 2*len(a.rounds) ||
		slices.ContainsFunc(owed.Samples, func(s OwedAgeSample) bool { return s.Compared }) {
		t.Errorf("the oldest owed age: rule %s of %s with %d samples, want no rule of %s and two samples not compared at each of the %d rounds",
			owed.Build.Rule, owed.Build.Commit, len(owed.Samples), testHarnessCommit, len(a.rounds))
	}
}

// Each input the comparison writer lacks is named and leaves its part incomplete, never zero: a
// run that reached no settle has no series and no workload cut; a baseline scrape that failed is
// named; an acknowledgement tap that is incomplete leaves the restart sum without its value; and a
// record a check needs a section of that no source gives does not validate, so no comparison is
// written.
func TestTheComparisonWriterKeepsEachMissingInputIncomplete(t *testing.T) {
	t.Parallel()
	write := func(t *testing.T, run *EffectiveRun, v *countersTestView, moments []string, before func(*countersAttempt)) FinalizerResult {
		t.Helper()
		_, cluster := countersTestCluster(t)
		v.conn, v.servers, v.generations, v.settle = cluster.conn, cluster.servers, cluster.generations, cluster.settle
		rec := startedRecorder(t, newMemoryStore(), "counters-missing", "pod-1", time.Now().UTC(), ExecutorLoad)
		ctx := testwait.Context(t)
		a, _ := countersPrepare(t, &countersObserver{clock: clock.Real()}, run, rec)
		v.run(t, ctx, a, moments...)
		if before != nil {
			before(a)
		}
		res, err := a.writeComparison(ctx, &FinalizationInput{RunID: rec.RunID, PodUID: rec.PodUID, Store: rec.Store, WorkloadCutAt: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	named := func(res FinalizerResult, part string) bool {
		missing, _ := res.Record["missing"].([]string)
		return slices.ContainsFunc(missing, func(m string) bool { return strings.Contains(m, part) })
	}
	baseline := DriverRecord{BaselineSeries: map[string][]string{"m0a": baselineListenerServed(t)}}

	t.Run("no settle", func(t *testing.T) {
		t.Parallel()
		res := write(t, countersTestRun([]string{"h-v-events"}, nil), &countersTestView{metrics: capturedListenerMetrics(t)}, []string{"before", "after"}, nil)
		c, err := ParseComparison(comparisonOf(t, res))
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
		calls := 0
		end := capturedListenerMetrics(t)
		v := &countersTestView{record: baseline, metrics: func(ctx context.Context, instance string) ([]byte, error) {
			if calls++; calls == 1 {
				return nil, errors.New("connection refused")
			}
			return end(ctx, instance)
		}}
		res := write(t, countersTestRun([]string{"h-v-events"}, nil), v, []string{"before", "after", "phase one", "phase two", "end"}, nil)
		if res.Verdict != VerdictIncomplete || !named(res, "m0a's /metrics: connection refused") {
			t.Errorf("a failed baseline scrape: %s %v", res.Verdict, res.Record["missing"])
		}
	})
	t.Run("an incomplete acknowledgement tap", func(t *testing.T) {
		t.Parallel()
		v := &countersTestView{record: baseline, metrics: capturedListenerMetrics(t)}
		res := write(t, countersTestRun([]string{"h-v-events"}, nil), v, []string{"before", "after", "phase one", "phase two", "end"}, func(a *countersAttempt) {
			a.mu.Lock()
			a.acks.conn.Close()
			a.mu.Unlock()
		})
		if !named(res, "the acknowledgement tap") {
			t.Errorf("an incomplete acknowledgement tap is not named: %v", res.Record["missing"])
		}
		c, err := ParseComparison(comparisonOf(t, res))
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
		v := &countersTestView{record: baseline, metrics: capturedListenerMetrics(t), stored: func(context.Context, uint64) ([]StoredMessage, error) {
			return nil, errors.New("the ordered consumer failed")
		}}
		res := write(t, countersTestRun([]string{"h-v-counters"}, nil), v, []string{"before", "after", "phase one", "phase two", "end"}, nil)
		if res.Verdict != VerdictIncomplete || res.Record["schema"] == nil || res.Comparison != nil {
			t.Errorf("a record of h-v-counters with no API section: %s %v, written %v", res.Verdict, res.Record["schema"], res.Comparison != nil)
		}
		for _, input := range []string{inputServed, inputStored} {
			if !named(res, input) {
				t.Errorf("a record of h-v-counters does not name %s, which side A's record gives none of: %v", input, res.Record["missing"])
			}
		}
		if named(res, "registry state") {
			t.Errorf("a record of h-v-counters names the sessions' registry states missing, which side B builds itself: %v", res.Record["missing"])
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
		}, Records: runRecord{Events: events}}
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

// The observer runs the case census_case or gauge_case names once the producers stop, built from
// the reader-case parts side A's driver gives, and registers no act then for a run that names
// neither. A case whose run lacks a part no source gives does not run: its record is incomplete and
// names each part. A run with no reader-case parts fails there; a run of probe stops refuses to go
// on without the probe the driver starts.
func TestTheCountersObserverRunsTheCaseItsKnobNamesOnceTheProducersStop(t *testing.T) {
	t.Parallel()
	prepare := func(t *testing.T, knobs map[string]any) (*countersAttempt, *LoadDriver) {
		t.Helper()
		rec := startedRecorder(t, newMemoryStore(), "counters-cases", "pod-1", time.Now().UTC(), ExecutorLoad)
		check := censusCheck
		if _, gauge := knobs[gaugeCaseKnob]; gauge {
			check = trafficCheck
		}
		return countersPrepare(t, &countersObserver{clock: clock.Real()}, countersTestRun([]string{check}, knobs), rec)
	}
	parts := &ReaderCaseDriver{NextInstance: func(r ReplicaProcess) string { return r.InstanceID + "-next" }}
	view := func() *countersTestView {
		return &countersTestView{readerCases: parts, generations: []DriverGeneration{{Program: programListener, InstanceID: "m0a", MachineID: "machine-0"}}}
	}
	named := func(problems []string, parts ...string) bool {
		return !slices.ContainsFunc(parts, func(p string) bool {
			return !slices.ContainsFunc(problems, func(problem string) bool { return strings.Contains(problem, p) })
		})
	}
	t.Run("no knob", func(t *testing.T) {
		t.Parallel()
		if _, d := prepare(t, nil); slices.Contains(hookedMoments(t, d), MomentProducersStopped) {
			t.Errorf("a run with no case registered an act once the producers stop: %v", hookedMoments(t, d))
		}
	})
	t.Run("census_case", func(t *testing.T) {
		t.Parallel()
		a, _ := prepare(t, map[string]any{censusCaseKnob: CensusCaseRecordOnlyLoss})
		view().run(t, context.Background(), a, "producers")
		switch {
		case a.census == nil:
			t.Fatal("the census case ran no record")
		case a.census.Case != CensusCaseRecordOnlyLoss || a.census.Verdict != VerdictIncomplete || len(a.census.Steps) != 0:
			t.Errorf("the census case of a run whose parts lack its stream and control: %s %s with %d steps", a.census.Case, a.census.Verdict, len(a.census.Steps))
		case !named(a.census.Problems, "CensusCaseRun.Stream", "CensusCaseRun.Control", "pin TTL"):
			t.Errorf("the census case's problems %v, want its stream, its control and its pin TTL named", a.census.Problems)
		}
	})
	t.Run("gauge_case", func(t *testing.T) {
		t.Parallel()
		a, _ := prepare(t, map[string]any{gaugeCaseKnob: GaugeCaseTwoProcessBinding})
		view().run(t, context.Background(), a, "producers")
		switch {
		case a.gauge == nil:
			t.Fatal("the binding freshness case ran no record")
		case a.gauge.Case != GaugeCaseTwoProcessBinding || a.gauge.Verdict != VerdictIncomplete || len(a.gauge.Steps) != 0:
			t.Errorf("the binding freshness case of a run whose parts lack its control: %s %s with %d steps", a.gauge.Case, a.gauge.Verdict, len(a.gauge.Steps))
		case !named(a.gauge.Problems, "GaugeCaseRun.Control", "GaugeCaseRun.Relaying", "DriverRecord.Ledger") || named(a.gauge.Problems, "replaces A"):
			t.Errorf("the binding freshness case's problems %v, want its missing spool and ledger named, and A2, m0a-next, not", a.gauge.Problems)
		}
	})
	t.Run("no reader-case parts", func(t *testing.T) {
		t.Parallel()
		a, _ := prepare(t, map[string]any{gaugeCaseKnob: GaugeCaseTwoProcessBinding})
		if err := a.act(context.Background(), MomentProducersStopped, "", &countersTestView{}); err == nil || !strings.Contains(err.Error(), "no reader-case parts") {
			t.Errorf("a case with no reader-case parts: %v", err)
		}
	})
	t.Run("probe_stops", func(t *testing.T) {
		t.Parallel()
		a, _ := prepare(t, map[string]any{probeStopsKnob: map[string]any{"two": stopRolePath}})
		t.Cleanup(a.stop)
		if err := a.afterPrograms(context.Background(), &countersTestView{}); err == nil || !strings.Contains(err.Error(), "gives no probe control") {
			t.Errorf("probe stops with no probe: %v", err)
		}
		if err := a.atPhase(context.Background(), "two"); err == nil || !strings.Contains(err.Error(), stopRolePath) {
			t.Errorf("a stop's phase with no probe: %v", err)
		}
	})
}

// A census case takes its own subject, the C1 controller lane and the census durable's pin TTL
// from side B and the cluster: the subject and the lane from side B's own design, the pin from the
// census durable's info read on the observer connection. A view with no harness connection or
// listener spool names those inputs missing; a failed pin read keeps its concrete error.
func TestTheCensusCaseTakesItsSubjectLaneAndPinFromSideBAndTheCluster(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T, durable bool) []string {
		t.Helper()
		_, v := countersTestCluster(t)
		if durable {
			js, err := jetstream.New(v.conn)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := js.CreateConsumer(testwait.Context(t), bus.Stream, jetstream.ConsumerConfig{Durable: bus.CensusDurable, AckPolicy: jetstream.AckExplicitPolicy,
				PriorityPolicy: jetstream.PriorityPolicyPinned, PinnedTTL: 7 * time.Second, PriorityGroups: []string{bus.CensusPriorityGroup}}); err != nil {
				t.Fatal(err)
			}
		}
		v.readerCases = &ReaderCaseDriver{NextInstance: func(r ReplicaProcess) string { return r.InstanceID + "-next" }}
		rec := startedRecorder(t, newMemoryStore(), "counters-census-inputs", "pod-1", time.Now().UTC(), ExecutorLoad)
		a, _ := countersPrepare(t, &countersObserver{clock: clock.Real()}, countersTestRun([]string{censusCheck}, map[string]any{censusCaseKnob: CensusCaseRecordOnlyLoss}), rec)
		v.run(t, testwait.Context(t), a, "producers")
		if a.census == nil || a.census.Verdict != VerdictIncomplete || len(a.census.Steps) != 0 {
			t.Fatalf("the census case ran %+v, want an incomplete record of no step", a.census)
		}
		return a.census.Problems
	}
	has := func(problems []string, part string) bool {
		return slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, part) })
	}
	t.Run("a census durable with a pin", func(t *testing.T) {
		t.Parallel()
		problems := run(t, true)
		if !has(problems, "CensusCaseRun.Stream") || !has(problems, "CensusCaseRun.Control") || has(problems, "pin TTL") ||
			!has(problems, "ReaderCaseDriver.HarnessConn") || !has(problems, "DriverGeneration.Spool") {
			t.Errorf("the census case's problems %q, want the missing harness connection and control spool, not the readable pin", problems)
		}
	})
	t.Run("no census durable", func(t *testing.T) {
		t.Parallel()
		problems := run(t, false)
		if !has(problems, "CensusCaseRun.Stream") || !has(problems, "CensusCaseRun.Control") || !has(problems, "pin TTL") || !has(problems, bus.CensusDurable) {
			t.Errorf("the census case's problems %q, want its stream, control and failed pin read", problems)
		}
	})
}

// C0, the stable profile, starts once the first generations answer: its reads of the committed
// record, the census durable and each listener come before it waits for the profile
// (ReaderCaseDriver.Profile), and that wait begins before the profile's first phase. It reads on
// the observer connection, since it changes nothing, and the act once the producers stop waits for
// it and keeps its record.
func TestTheStableProfileReadsBeforeTheProfileStarts(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	_, v := countersTestCluster(t)
	js, err := v.conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.UpdateStream(&nats.StreamConfig{Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), Metadata: map[string]string{bus.StreamIDMetadataKey: "stream-a"}}); err != nil {
		t.Fatal(err)
	}
	kv, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bus.CensusBucket})
	if err != nil {
		t.Fatal(err)
	}
	frontier := fmt.Appendf(nil, `{"version":1,"key":"census/frontier","stream":"stream-a","nonce":"ABCDEFGHIJKLMNOPQRSTUVWXYZ","baseline_sequence":1,"baseline_written_at":%q,"frontier":0,"awaited":[],"uncounted":0}`,
		time.Now().UTC().Format(time.RFC3339Nano))
	if _, err := kv.Put("census/frontier", frontier); err != nil {
		t.Fatal(err)
	}
	rec := startedRecorder(t, newMemoryStore(), "counters-stable-profile", "pod-1", time.Now().UTC(), ExecutorLoad)
	var mu sync.Mutex
	phaseStarted, waited := false, make(chan string, 1)
	release := make(chan struct{})
	v.metrics = capturedListenerMetrics(t)
	v.readerCases = &ReaderCaseDriver{NextInstance: func(r ReplicaProcess) string { return r.InstanceID + "-next" }, Profile: func(ctx context.Context) error {
		mu.Lock()
		started := phaseStarted
		mu.Unlock()
		_, err := rec.Store.(ObjectReader).ReadObject(ctx, "census-cases/"+CensusCaseStableProfile+"/committed-0.json", "")
		waited <- fmt.Sprintf("a phase started %t, the committed record read before it: %v", started, err)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	run := countersTestRun([]string{censusCheck}, map[string]any{censusCaseKnob: CensusCaseStableProfile})
	run.Settle = time.Second
	a, _ := countersPrepare(t, &countersObserver{clock: clock.Real()}, run, rec)
	t.Cleanup(a.stop)
	v.run(t, ctx, a, "before", "after")
	select {
	case got := <-waited:
		if want := "a phase started false, the committed record read before it: <nil>"; got != want {
			t.Errorf("C0's wait for the profile: %s; want %s", got, want)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("C0 did not wait for the profile once the first generations answered")
	}
	mu.Lock()
	phaseStarted = true
	mu.Unlock()
	v.run(t, ctx, a, "phase one", "phase two")
	close(release)
	v.run(t, ctx, a, "producers")
	switch {
	case a.census == nil:
		t.Fatal("the act once the producers stop kept no record of C0")
	case a.census.Case != CensusCaseStableProfile || len(a.census.Committed) == 0 || !slices.ContainsFunc(a.census.Steps, func(s CaseStep) bool { return s.Op == "profile" }):
		t.Errorf("C0's record %+v, want its committed reads and its profile step", a.census)
	}
}

// countersTestProbeControl is the run's probe control (ProbeControl) over generations the test
// gives, which it neither kills nor starts; it counts the reads of the current generation.
type countersTestProbeControl struct {
	mu       sync.Mutex
	gens     []ProbeGeneration
	currents int
}

func (c *countersTestProbeControl) Current() (ProbeGeneration, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.currents++
	if n := len(c.gens); n > 0 && c.gens[n-1].EndedAt == nil {
		return c.gens[n-1], true
	}
	return ProbeGeneration{}, false
}

func (c *countersTestProbeControl) Generations() []ProbeGeneration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.gens)
}

func (c *countersTestProbeControl) Kill(context.Context) (ProbeGeneration, error) {
	return ProbeGeneration{}, errors.New("the test's probe control kills no generation")
}

func (c *countersTestProbeControl) StartNext(context.Context) (ProbeGeneration, error) {
	return ProbeGeneration{}, errors.New("the test's probe control starts no generation")
}

// spooledProbeGeneration is a probe generation whose spooled standard output, kept in store, is
// stdout: the output of a process of its own, cat, which has ended.
func spooledProbeGeneration(t *testing.T, store ObjectStore, instance string, stdout []byte) ProbeGeneration {
	t.Helper()
	file := filepath.Join(t.TempDir(), "stdout")
	if err := os.WriteFile(file, stdout, 0o644); err != nil {
		t.Fatal(err)
	}
	spool := &ProcessSpool{Store: store, Program: programProbe, InstanceID: instance, PartSize: spoolPartSize}
	if err := spool.Start(testwait.Context(t), exec.Command("cat", file)); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the end of "+instance+"'s spool", func() (bool, bool) {
		select {
		case <-spool.Done():
			return true, true
		default:
			return false, false
		}
	})
	return ProbeGeneration{InstanceID: instance, Spool: spool, StartedAt: time.Now(), EndedAt: new(time.Now())}
}

// comparison.probe is a ProbeSection: the pacer's record, the stops in the order of their phases,
// the evaluator's intervals (ProbeIntervalsOf), and the sends, receipts and overdue counts of each
// generation the run's probe control started (AddLines), read from its spooled standard output,
// which comparison-v1 takes; a generation with no output to read is named.
func TestTheProbeSectionHoldsEachGenerationsLinesAndTheIntervals(t *testing.T) {
	t.Parallel()
	stdout := capturedFixture(t, "head-cc8799f4/probe-control/processes/probe-obs/stdout")
	lines := NewProbeLines(clock.Real())
	if _, err := lines.Write(stdout); err != nil {
		t.Fatal(err)
	}
	captured := lines.All()
	if len(captured) == 0 {
		t.Fatal("the captured probe wrote no line")
	}
	at := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	store := newMemoryStore()
	control := &countersTestProbeControl{gens: []ProbeGeneration{spooledProbeGeneration(t, store, "probe-a", stdout), spooledProbeGeneration(t, store, "probe-b", nil),
		{InstanceID: "probe-c", StartedAt: at}}}
	a := &countersAttempt{clock: clock.Real(), store: store, paced: &PacedProbe{}, probe: control,
		stops: []countersStop{{Phase: "late", Record: newStopRecord(stopSends, alertProbeStopped, LineMark{At: at.Add(time.Hour)})},
			{Phase: "early", Record: newStopRecord(stopRolePath, alertProbeOverdue, LineMark{At: at})}}}
	raw, problems, err := a.probeRecord(testwait.Context(t), &EvaluatorRecord{Intervals: EvaluatorIntervals{ProbeScrapeS: 15, ListenerScrapeS: 15, EvaluationS: 15}})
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
	events := func(s ProbeSection, generation int) (n int) {
		for _, p := range s.Paths {
			for _, e := range slices.Concat(p.Sends, p.Receipts, p.Overdue) {
				if e.Generation == generation {
					n++
				}
			}
		}
		return n
	}
	switch {
	case got.Intervals == nil || *got.Intervals.ProbeScrapeS != 15 || *got.Intervals.EvaluationS != 15:
		t.Errorf("the section's intervals: %+v", got.Intervals)
	case events(got, 1) == 0 || events(got, 1) != events(want, 1) || events(got, 2) != 0:
		t.Errorf("the section's paths hold %d events of the first generation's lines and %d of the second's, want %d and none", events(got, 1), events(got, 2), events(want, 1))
	case len(got.Stops) != 2 || got.Stops[0].Stop != stopRolePath || got.Stops[1].Stop != stopSends:
		t.Errorf("the stops in the order of their phases: %+v", got.Stops)
	case len(problems) != 1 || !strings.Contains(problems[0], "generation 3 (probe-c)"):
		t.Errorf("the generations whose output does not read: %v", problems)
	}
	none, _, err := a.probeRecord(testwait.Context(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(none, &got); err != nil || got.Intervals != nil {
		t.Errorf("a run with no evaluator's intervals: %s (%v)", none, err)
	}
}

// The stops' probe is the run's own: the observer starts no probe, and the paced probe's first
// process is the generation the run's probe control runs (ProbeStarterOf), whose control address
// the stops drive, so a generation of a build that serves no control is refused, by its name. P5's
// timed restarts read each generation's lastScrape from the rule evaluator's targets.
func TestTheCountersObserverStartsTheStopsOnTheRunsProbeControl(t *testing.T) {
	t.Parallel()
	now := time.Now()
	control := &countersTestProbeControl{gens: []ProbeGeneration{{InstanceID: "probe-a", StartedAt: now}}}
	v := &countersTestView{probe: control, lastScrapes: []GenerationScrape{{Program: programListener, InstanceID: "m0a", LastScrape: now.Add(-time.Second)},
		{Program: programProbe, InstanceID: "probe-a", LastScrape: now.Add(-2 * time.Second)}}}
	rec := startedRecorder(t, newMemoryStore(), "counters-probe-control", "pod-1", time.Now().UTC(), ExecutorLoad)
	a, _ := countersPrepare(t, &countersObserver{clock: clock.Real()}, countersTestRun([]string{"h-v-probe"}, map[string]any{probeStopsKnob: map[string]any{"two": stopRolePath}}), rec)
	t.Cleanup(a.stop)
	if err := a.afterPrograms(testwait.Context(t), v); err == nil || !strings.Contains(err.Error(), "probe generation probe-a serves no control") {
		t.Errorf("the stops started on a generation with no control address: %v", err)
	}
	if got := a.probeStops.Scrapes(1); len(got) != 1 || !got[0].Equal(now.Add(-2*time.Second)) {
		t.Errorf("the lastScrape of the probe's first generation reads %v, want its target's", got)
	}
	if got := a.probeStops.Scrapes(2); got != nil {
		t.Errorf("the lastScrape of a generation the control never started reads %v, want none", got)
	}
	control.mu.Lock()
	defer control.mu.Unlock()
	if control.currents != 1 {
		t.Errorf("the stops read the run's current probe generation %d times, want once", control.currents)
	}
}

// The observer asks for no reader-case part, and makes no census part of the settle, in a run of
// another check than the one that holds the reader cases, whatever its knobs name.
func TestTheCountersObserverAsksForNoCaseActionOutsideItsCheck(t *testing.T) {
	t.Parallel()
	v := &countersTestView{settle: countersTestSettle()}
	rec := startedRecorder(t, newMemoryStore(), "counters-no-case", "pod-1", time.Now().UTC(), ExecutorLoad)
	run := countersTestRun([]string{"h-v-events"}, map[string]any{censusCaseKnob: CensusCaseStableProfile, gaugeCaseKnob: GaugeCaseTwoProcessBinding})
	a, d := countersPrepare(t, &countersObserver{clock: clock.Real()}, run, rec)
	v.run(t, context.Background(), a, "end")
	if slices.Contains(hookedMoments(t, d), MomentProducersStopped) || v.asked != 0 || a.settle == nil || strings.Contains(a.settle.Reason, "census") {
		t.Errorf("a run of h-v-events registered %v, asked for the reader-case parts %d times and settled %+v", hookedMoments(t, d), v.asked, a.settle)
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

// The oldest owed age's frames are side A's record of each relay frame each session's own
// subscription received (DriverRecord.Arrivals), in the order they arrived: each with its session,
// stream identity, stored sequence, stored time, delivery count and arrival, and the reply subject
// of the session's transcript of that frame, each step's transcripts and the current step's read
// once. A frame no transcript holds, an absent session's, or one the admission filter rejected
// before its delivery again, keeps none.
func TestTheOwedFramesAreEachSessionsOwnArrivals(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	arrival := func(session string, s int, seq uint64, delivered int) RelayFrameArrival {
		return RelayFrameArrival{SessionID: session, ArrivedAt: at(s), Subject: "notifications.agent." + session, StreamID: "stream-1", StreamSeq: seq, Delivered: delivered, StoredAt: at(0)}
	}
	transcript := func(s int, seq uint64, delivered int, reply string) FrameTranscript {
		return FrameTranscript{SessionID: "ses_a", ReplySubject: reply, StreamID: "stream-1", StreamSeq: seq, Delivered: delivered, StoredAt: at(0), ReceivedAt: at(s),
			AnswerWord: "done", AnsweredAt: at(s)}
	}
	read, again := transcript(2, 7, 1, "_INBOX.m0a.1"), transcript(6, 8, 2, "_INBOX.m0a.3")
	phases, err := json.Marshal([]map[string]any{{"name": "one", "recipient_transcripts": []FrameTranscript{read, again}}})
	if err != nil {
		t.Fatal(err)
	}
	rec := DriverRecord{At: at(60), Frames: []FrameTranscript{again},
		Arrivals: []RelayFrameArrival{arrival("ses_a", 1, 7, 1), arrival("ses_absent", 2, 9, 1), arrival("ses_a", 4, 8, 1), arrival("ses_a", 5, 8, 2)}}
	got, problems := countersRecordOf(countersTestRun([]string{"h-v-counters"}, nil), rec, &LoadSections{Phases: phases}, nil, heldRegistries{})
	if len(problems) != 0 {
		t.Fatalf("problems %v", problems)
	}
	frame := func(session, reply string, s int, seq uint64, delivered int) OwedFrame {
		return OwedFrame{SessionID: session, ReplySubject: reply, StreamID: "stream-1", StreamSeq: seq, StoredAt: at(0), Delivered: delivered, At: at(s)}
	}
	want := []OwedFrame{frame("ses_a", "_INBOX.m0a.1", 1, 7, 1), frame("ses_absent", "", 2, 9, 1), frame("ses_a", "", 4, 8, 1), frame("ses_a", "_INBOX.m0a.3", 5, 8, 2)}
	if !reflect.DeepEqual(got.Arrivals, want) {
		t.Errorf("the frames\n%+v\nwant\n%+v", got.Arrivals, want)
	}
}

// Each gap of a session's own subscription on its deliver subject is read from side A's record,
// each from a moment its connection was still open or already closed to one its next connection
// had subscribed by, or to the record's time: a stop (a phase's session_stops) from its delete's
// answer, or its start where the record holds no answer time, to the session's next registration,
// a start's; two registrations of a session in a row at two listener generations, a move, from the
// first to the second; each session reconnect and resume_session acted on, from the event's start
// to its end; a stored fault's target, from its act to its reconnect; and kill_nats_server, which
// names no session, a gap of every session's subscription from its start.
func TestTheSessionGapsAreReadFromSideAsRecord(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	raw := func(v any) json.RawMessage {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	registration := func(session, instance string, s int) RegistrationTranscript {
		return RegistrationTranscript{SessionID: session, ListenerInstance: instance, At: at(s), Status: 200}
	}
	act := StoreFaultAct{ActedAt: at(42), Target: "ses_p", DisconnectedAt: new(at(43)), ReconnectedAt: new(at(45))}
	load := &LoadSections{
		Phases: raw([]map[string]any{{"name": "one",
			"registration_transcripts": []RegistrationTranscript{registration("ses_churn", "m0a", 5), registration("ses_moved", "m0a", 3), registration("ses_moved", "m0a", 13),
				registration("ses_churn", "m0a", 12)},
			"session_stops": []StopTranscript{
				{SessionID: "ses_churn", ListenerInstance: "m0a", StartedAt: at(10), Delete: StopAnswer{Status: 200, AnsweredAt: at(11)}},
				{SessionID: "ses_gone", ListenerInstance: "m0a", StartedAt: at(20), Delete: StopAnswer{Err: "the call got no answer"}},
			}}}),
		Events: raw(map[string][]EventRecord{
			"reconnect": {{StartedAt: at(40), EndedAt: new(at(41)), Evidence: []EventEvidence{{Kind: "registration_transcripts",
				Detail: string(raw([]RegistrationTranscript{registration("ses_r", "m0a", 40)}))}}}},
			"kill_nats_server": {{StartedAt: at(50), EndedAt: new(at(55)), Fields: map[string]any{"server": "nats-2"}}},
		}),
		Faults: raw(map[string][]EventRecord{"paused_former_holder": {{StartedAt: at(30), EndedAt: new(at(58)),
			Evidence: []EventEvidence{{Kind: "fault_act", Detail: string(raw(act))}}}}}),
	}
	rec := DriverRecord{At: at(60), Registrations: []RegistrationTranscript{registration("ses_moved", "m1a", 30), registration("ses_r", "m0a", 40)}}
	got, problems := countersRecordOf(countersTestRun([]string{"h-v-counters"}, nil), rec, load, nil, heldRegistries{})
	if len(problems) != 0 {
		t.Fatalf("problems %v", problems)
	}
	type gap struct {
		session  string
		from, to int
		cause    string
	}
	want := []gap{{"ses_churn", 11, 12, "stop"}, {"ses_moved", 13, 30, "m1a"}, {"ses_gone", 20, 60, "stop"}, {"ses_r", 40, 41, "reconnect"},
		{"ses_p", 42, 45, "paused_former_holder"}, {"", 50, 60, "kill_nats_server"}}
	if len(got.SessionGaps) != len(want) {
		t.Fatalf("the session gaps %+v, want %+v", got.SessionGaps, want)
	}
	for i, w := range want {
		g := got.SessionGaps[i]
		if g.Session != w.session || g.Instance != "" || !g.From.Equal(at(w.from)) || !g.To.Equal(at(w.to)) || !strings.Contains(g.Cause, w.cause) {
			t.Errorf("gap %d is %+v, want %s's from %ds to %ds naming %q", i, g, w.session, w.from, w.to, w.cause)
		}
	}
}

// Each session's registry state is built from the run's record and side B's own holds and reads
// (sessionStatesOf): live from each registration its listener accepted, a refused one changing
// nothing; unknown from the start of a hold until a read names a state, which then holds until the
// next read; unknown again from a read that got no answer, and a read whose answer names no state
// changing that nothing; a hold's release changing nothing until the next accepted registration,
// live again; a stop ending the registrations at its start, the session gone from a delete its
// listener answered deleted:true, and unknown where the delete kept the registration or got no
// answer; a held session a read finds gone, gone. A session no maker held is live from its first
// accepted registration on.
func TestTheRegistryStatesAreBuiltFromTheRunsRegistrationsHoldsReadsAndStops(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	raw := func(v any) json.RawMessage {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	registration := func(session string, s, status int) RegistrationTranscript {
		return RegistrationTranscript{SessionID: session, ListenerInstance: "m0a", At: at(s), Status: status}
	}
	read := func(session string, s, status int, state, failed string) RegistryRead {
		return RegistryRead{SessionID: session, Listener: "m0a", StartedAt: at(s).Add(-100 * time.Millisecond), EndedAt: at(s), State: state,
			Answer: RefusalAnswer{SessionID: session, Status: status, Body: fmt.Sprintf(`{"state":%q}`, state)}, Error: failed}
	}
	load := &LoadSections{Phases: raw([]map[string]any{{"name": "one",
		"registration_transcripts": []RegistrationTranscript{registration("ses_held", 0, 200), registration("ses_held", 3, 429),
			registration("ses_stop_unanswered", 1, 200), registration("ses_reaped", 0, 200), registration("ses_kept", 4, 200)},
		"session_stops": []StopTranscript{{SessionID: "ses_stop_unanswered", ListenerInstance: "m0a", StartedAt: at(30), Delete: StopAnswer{Err: "the call got no answer"}},
			{SessionID: "ses_kept", ListenerInstance: "m0a", StartedAt: at(35), Deleted: new(false), Delete: StopAnswer{Status: 200, AnsweredAt: at(36)}}},
	}, {"name": "two",
		"registration_transcripts": []RegistrationTranscript{registration("ses_held", 70, 200)},
		"session_stops":            []StopTranscript{{SessionID: "ses_held", ListenerInstance: "m0a", StartedAt: at(80), Deleted: new(true), Delete: StopAnswer{Status: 200, AnsweredAt: at(81)}}},
	}})}
	rec := DriverRecord{At: at(90), Registrations: []RegistrationTranscript{registration("ses_free", 2, 200)}}
	held := heldRegistries{
		holds: []RegistrationHold{{SessionID: "ses_held", Listener: "m0a", HeldAt: at(10), ReleasedAt: new(at(65))}, {SessionID: "ses_reaped", Listener: "m0a", HeldAt: at(10)}},
		reads: []RegistryRead{read("ses_held", 20, 200, registryLive, ""), read("ses_held", 30, 200, registryLive, ""),
			read("ses_held", 40, 200, registryUnresponsive, ""), read("ses_held", 50, 0, "", "read ses_held from the registry of m0a: connection refused"),
			read("ses_held", 55, 503, "", ""), read("ses_held", 60, 200, registryUnresponsive, ""), read("ses_reaped", 20, 404, registryGone, "")},
	}
	got, problems := countersRecordOf(countersTestRun([]string{"h-v-counters"}, nil), rec, load, nil, held)
	if len(problems) != 0 {
		t.Fatalf("problems %v", problems)
	}
	type span struct {
		session, state string
		from, to       int
	}
	const open = -1
	want := []span{{"ses_free", registryLive, 2, open}, {"ses_held", registryLive, 0, 10}, {"ses_held", registryLive, 20, 40},
		{"ses_held", registryUnresponsive, 40, 50}, {"ses_held", registryUnresponsive, 60, 70}, {"ses_held", registryLive, 70, 80},
		{"ses_held", registryGone, 81, open}, {"ses_kept", registryLive, 4, 35}, {"ses_reaped", registryLive, 0, 10}, {"ses_reaped", registryGone, 20, open},
		{"ses_stop_unanswered", registryLive, 1, 30}}
	if len(got.States) != len(want) {
		t.Fatalf("the registry states %+v, want %+v", got.States, want)
	}
	for i, w := range want {
		s := got.States[i]
		if s.SessionID != w.session || s.State != w.state || !s.From.Equal(at(w.from)) || (w.to == open) != (s.To == nil) || s.To != nil && !s.To.Equal(at(w.to)) {
			t.Errorf("span %d is %+v, want %s %s from %ds to %ds", i, s, w.session, w.state, w.from, w.to)
		}
	}
	if missing := got.missingFor([]string{"h-v-counters"}, VariantNormal); slices.ContainsFunc(missing, func(m string) bool { return strings.Contains(m, "registry state") }) {
		t.Errorf("the record names the registry states missing: %v", missing)
	}
}

// The observer takes its own scrape round as the programs start and every 10 seconds on its clock
// until the act before the end stop, and none after it: each round, as each other scrape, reads
// every program after the request tap's sample of the requests it recorded under each prefix.
func TestTheCountersObserverScrapesInRoundsUntilTheEndStop(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	clk := clocktest.New(t0)
	_, v := countersTestCluster(t)
	v.metrics = func(context.Context, string) ([]byte, error) {
		return []byte("# TYPE envoy_roles_held gauge\nenvoy_roles_held 1\n"), nil
	}
	o := &countersObserver{clock: clk}
	rec := startedRecorder(t, newMemoryStore(), "counters-rounds", "pod-1", time.Now().UTC(), ExecutorLoad)
	ctx := testwait.Context(t)
	a, _ := countersPrepare(t, o, countersTestRun([]string{"h-v-events"}, nil), rec)
	t.Cleanup(a.stop)
	v.run(t, ctx, a, "before", "after")
	clk.AwaitArmedAt(t, "the wait for the second round", t0.Add(countersRoundInterval))
	clk.Advance(countersRoundInterval)
	clk.AwaitArmedAt(t, "the wait for the third round", t0.Add(2*countersRoundInterval))
	v.run(t, ctx, a, "end")
	clk.Advance(countersRoundInterval)

	a.mu.Lock()
	rounds, scrapes := slices.Clone(a.rounds), slices.Clone(a.apiScrapes)
	a.mu.Unlock()
	if len(rounds) != 2 || !rounds[0].At.Equal(t0) || !rounds[1].At.Equal(t0.Add(countersRoundInterval)) || len(rounds[1].Metrics) != 1 || rounds[1].Error != "" {
		t.Fatalf("the rounds %+v, want one as the programs started and one 10 seconds later, and none after the end stop's act", rounds)
	}
	// The baseline, the two rounds and the settle's scrape.
	if len(scrapes) != 4 {
		t.Fatalf("%d scrapes with their samples, want 4", len(scrapes))
	}
	for i, s := range scrapes {
		if s.Before == nil || s.Before.Lost != nil || s.Before.EndedAt.Before(s.Before.StartedAt) || len(s.Metrics) != 1 {
			t.Fatalf("scrape %d has the sample %+v before it, want the request tap's", i, s.Before)
		}
		if n, ok := s.Before.Counts["_INBOX.m0a"]; !ok || n != 0 {
			t.Errorf("scrape %d's sample counts %v, want m0a's prefix with no request", i, s.Before.Counts)
		}
	}
}

// At each of its scrape rounds the observer first reads the registry of each session a hold of
// the run's book holds then, at the listener that session registers with, and keeps each read
// with the host's readings around it and its answer; a session whose hold was released, or that no
// longer runs, is not read. The book is the run's from the observer's start to its stop.
func TestEachRoundFirstReadsTheRegistryOfEachHeldSession(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	clk := clocktest.New(t0)
	var mu sync.Mutex
	var seen []string
	note := func(what string) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, what)
	}
	states := []string{registryLive, registryUnresponsive}
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		session, found := strings.CutPrefix(r.URL.Path, registryRoute)
		if r.Method != http.MethodGet || !found || r.URL.Query().Get("include") != "unresponsive" || r.Header.Get("Authorization") != "Bearer run-bearer" {
			note("unexpected " + r.Method + " " + r.URL.String())
			http.NotFound(w, r)
			return
		}
		note("read " + session)
		mu.Lock()
		state := "more reads than the test answers"
		if len(states) > 0 {
			state, states = states[0], states[1:]
		}
		mu.Unlock()
		_, _ = fmt.Fprintf(w, `{"session_id":%q,"state":%q}`, session, state)
	}))
	t.Cleanup(registry.Close)
	_, v := countersTestCluster(t)
	v.metrics = func(context.Context, string) ([]byte, error) {
		note("scrape")
		return []byte("# TYPE envoy_roles_held gauge\nenvoy_roles_held 1\n"), nil
	}
	run := countersTestRun([]string{"h-v-counters"}, nil)
	rec := startedRecorder(t, newMemoryStore(), "counters-registry-reads", "pod-1", time.Now().UTC(), ExecutorLoad)
	ctx := testwait.Context(t)
	a, _ := countersPrepare(t, &countersObserver{clock: clk}, run, rec)
	t.Cleanup(a.stop)
	if registrationHoldsOf(run) != nil {
		t.Fatal("the run has a book of holds before the observer starts")
	}
	v.run(t, ctx, a, "before")
	book := registrationHoldsOf(run)
	if book == nil {
		t.Fatal("the observer keeps no book of the run's holds once it starts")
	}
	client := sessionClient{&listenerclient.Client{URL: registry.URL, Token: "run-bearer", HTTP: registry.Client()}}
	running := func() (string, listenerRequests, bool) { return "m0a", client, true }
	release := book.begin("ses_held", "m0a", t0, running)
	book.begin("ses_stopped", "m0a", t0, func() (string, listenerRequests, bool) { return "", nil, false })
	book.begin("ses_released", "m0a", t0, running)(t0)
	v.run(t, ctx, a, "after")
	clk.AwaitArmedAt(t, "the wait for the second round", t0.Add(countersRoundInterval))
	clk.Advance(countersRoundInterval)
	clk.AwaitArmedAt(t, "the wait for the third round", t0.Add(2*countersRoundInterval))
	release(t0.Add(15 * time.Second))
	clk.Advance(countersRoundInterval)
	clk.AwaitArmedAt(t, "the wait for the fourth round", t0.Add(3*countersRoundInterval))
	v.run(t, ctx, a, "end")

	a.mu.Lock()
	reads := slices.Clone(a.registryReads)
	a.mu.Unlock()
	mu.Lock()
	order := slices.Clone(seen)
	mu.Unlock()
	// The baseline scrape, two rounds that read ses_held first, a round after its release, and the
	// settle's scrape.
	if want := []string{"scrape", "read ses_held", "scrape", "read ses_held", "scrape", "scrape", "scrape"}; !slices.Equal(order, want) {
		t.Errorf("the observer's reads and scrapes ran as %q, want %q", order, want)
	}
	if len(reads) != 2 {
		t.Fatalf("the registry reads %+v, want ses_held's at the first two rounds", reads)
	}
	for i, want := range []struct {
		at    time.Time
		state string
	}{{t0, registryLive}, {t0.Add(countersRoundInterval), registryUnresponsive}} {
		r := reads[i]
		state, named := r.names()
		if r.SessionID != "ses_held" || r.Listener != "m0a" || !r.StartedAt.Equal(want.at) || !r.EndedAt.Equal(want.at) || r.State != want.state ||
			r.Answer.Status != http.StatusOK || r.Error != "" || !named || state != want.state {
			t.Errorf("read %d is %+v, want ses_held's at m0a at %s naming %s", i, r, want.at, want.state)
		}
	}
	a.stop()
	if registrationHoldsOf(run) != nil {
		t.Error("the run's book of holds outlives the observer's stop")
	}
}

// The observer's reads of the held sessions' registries are the harness's own requests: the series
// counts take the registry route as a path of envoy_listener_requests_total the harness offered in
// each phase the observer read a registry in, beside the values its drivers offered, so the series
// of that path the reads add passes where they read in both phases, and fails, naming the path,
// where they read in one. The record's own offered values are left as they are.
func TestTheSeriesCountsTakeTheRegistryReadsAsTheHarnesssOwnRequests(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	run := RunFile{Checks: []string{trafficCheck}, Phases: []RunPhase{{Name: "one", Axes: map[string]float64{"live_sessions": 1}},
		{Name: "two", Axes: map[string]float64{"live_sessions": 10}}}}
	subscribe := "POST /v1/interests/subscribe"
	plugin := CardinalityOffered{Metric: "envoy_registrations_total", Label: "plugin", Values: []string{"pi-envoy"}}
	low := fmt.Sprintf("# TYPE %[1]s counter\n%[1]s{credential=\"shared_token\",path=%[2]q} 1\n", listenerRequestsSeries, subscribe)
	requests := func(path string, n float64) ServedSample {
		return ServedSample{Program: cmdListener, InstanceID: "m0a", Series: listenerRequestsSeries, Type: "counter",
			Labels: map[string]string{"credential": "shared_token", "path": path}, Value: n}
	}
	evidence := func(reads ...time.Duration) *CountersEvidence {
		ev := &CountersEvidence{
			Phases: []CountersPhaseScrape{{Phase: "one", At: t0},
				{Phase: "two", At: t0.Add(time.Minute), Metrics: []ProgramMetrics{{Program: programListener, InstanceID: "m0a", Body: []byte(low)}}}},
			Final:  []ProgramMetrics{},
			Served: []ServedSample{requests(subscribe, 3), requests(registryRoute, 2)},
			Records: runRecord{absent: map[string]string{}, Phases: []countersPhase{{Name: "one", LiveSessions: new(1.0), Offered: []CardinalityOffered{plugin}},
				{Name: "two", LiveSessions: new(10.0), Offered: []CardinalityOffered{plugin, {Metric: listenerRequestsSeries, Label: "path", Values: []string{subscribe}}}}}},
		}
		for _, at := range reads {
			ev.RegistryReads = append(ev.RegistryReads, RegistryRead{SessionID: "ses_held", Listener: "m0a", StartedAt: t0.Add(at), EndedAt: t0.Add(at + time.Millisecond)})
		}
		return ev
	}
	added := func(t *testing.T, c *Cardinality) CardinalityAdded {
		t.Helper()
		if c == nil {
			t.Fatal("no series counts")
		}
		for _, m := range c.Metrics {
			for _, a := range m.Added {
				if m.Metric == listenerRequestsSeries && a.Labels["path"] == registryRoute {
					return a
				}
			}
		}
		t.Fatalf("the series counts %+v add no series of the registry route", c.Metrics)
		return CardinalityAdded{}
	}

	both := evidence(5*time.Second, 70*time.Second)
	c := cardinalityOf(run, both)
	if a := added(t, c); a.Verdict != RowPass || a.Rules["path"] != RuleOffered {
		t.Errorf("reads in both phases: the registry route's series %+v, want it passed as offered", a)
	}
	if !c.Low.offers(listenerRequestsSeries, "path", registryRoute) || !c.High.offers(listenerRequestsSeries, "path", registryRoute) ||
		!c.High.offers(listenerRequestsSeries, "path", subscribe) || !c.Low.offers("envoy_registrations_total", "plugin", "pi-envoy") {
		t.Errorf("the offered values %+v and %+v, want the drivers' with the registry route in each phase", c.Low.Offered, c.High.Offered)
	}
	if got := both.Records.Phases[1].Offered[1].Values; !slices.Equal(got, []string{subscribe}) {
		t.Errorf("the record's own offered paths of phase two became %v", got)
	}
	c = cardinalityOf(run, evidence(70*time.Second))
	if a := added(t, c); a.Verdict != RowFail || !strings.Contains(deref(a.Reason), `"`+registryRoute+`"`) ||
		c.Low.offers(listenerRequestsSeries, "path", registryRoute) || !c.High.offers(listenerRequestsSeries, "path", registryRoute) {
		t.Errorf("reads in phase two alone: the registry route's series %+v, offered %+v and %+v; want it failed, offered in phase two alone", a, c.Low.Offered, c.High.Offered)
	}
	if c = cardinalityOf(run, evidence()); c.Low.offers(listenerRequestsSeries, "path", registryRoute) || c.High.offers(listenerRequestsSeries, "path", registryRoute) {
		t.Errorf("no read: the offered values %+v and %+v hold the registry route", c.Low.Offered, c.High.Offered)
	}
}

// connzReadOf is a complete binding read at at whose /connz lists one connection of user, cid.
func connzReadOf(at time.Time, user string, cid uint64) BindingRead {
	return BindingRead{StartedAt: at, Connz: []BindingConnzRead{{Server: "nats-0", Pages: []ConnzRead{{ServerID: "NSERVER0", Now: at,
		Connections: []ConnzConnection{{CID: cid, Name: "envoy-listener m0a", AuthorizedUser: user}}}}}}}
}

// The oldest owed age's input is the run's own: each round's answered listener scrapes; the frames
// of side A's record of the sessions' own subscriptions; as gaps, a reconnect of a listener's
// connection that the binding reads' /connz saw, the spans the stream readings cannot name each
// removal of, and each gap of a session's subscription the record shows; the stream readings'
// removals; the record's registry states; and, with no served-series list in the driver's record,
// the listener build's commit and why it has none.
func TestTheOwedAgeInputIsTheRunsOwnRoundsFramesGapsAndRemovals(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	a := &countersAttempt{run: countersTestRun([]string{"h-v-events"}, nil), clock: clock.Real(), harnessCommit: testHarnessCommit}
	reading := func(at time.Duration, id string, first, last uint64) StreamReading {
		return StreamReading{StartedAt: t0.Add(at), CompletedAt: new(t0.Add(at + 100*time.Millisecond)), Purpose: StreamReadPeriodic,
			StreamID: new(id), FirstSeq: new(first), LastSeq: new(last), NumDeleted: new(uint64(0))}
	}
	states := []OwedStateSpan{{SessionID: "ses_owed", State: registryLive, From: t0}}
	frames := []OwedFrame{{SessionID: "ses_owed", StreamID: "s-1", StreamSeq: 4, Delivered: 1, At: t0}}
	stopped := OwedGap{Session: "ses_stopped", From: t0, To: t0.Add(10 * time.Second), Cause: "the stop of ses_stopped"}
	ev := &CountersEvidence{
		Rounds: []CountersRound{{At: t0, Metrics: []ProgramMetrics{
			{Program: programListener, InstanceID: "m0a", StartedAt: t0.Add(time.Millisecond), Body: []byte("envoy_x 1\n")},
			{Program: programDispatch, InstanceID: "dispatch-a", StartedAt: t0, Body: []byte("envoy_x 1\n")},
			{Program: programListener, InstanceID: "m1a", StartedAt: t0, Error: "connection refused"},
		}}},
		Readings: StreamReadings{reading(0, "s-1", 3, 5), reading(time.Second, "s-2", 1, 1)},
		Binding:  BindingReads{connzReadOf(t0, "listener-m0a", 1), connzReadOf(t0.Add(time.Second), "listener-m0a", 2)},
		Records:  runRecord{States: states, Arrivals: frames, SessionGaps: []OwedGap{stopped}},
	}
	listeners := []OwedListener{{InstanceID: "m0a", StartedAt: t0.Add(-time.Hour)}}
	in := a.owedAgeInput(ev, ReceiptsInput{Checks: []string{"h-v-events"}}, listeners)
	if len(in.Rounds) != 1 || !in.Rounds[0].At.Equal(t0) || len(in.Rounds[0].Scrapes) != 1 || in.Rounds[0].Scrapes[0].Instance != "m0a" ||
		in.Rounds[0].Scrapes[0].Status != 200 || !in.Rounds[0].Scrapes[0].At.Equal(t0.Add(time.Millisecond)) {
		t.Errorf("the rounds %+v, want the one round with m0a's answered scrape alone", in.Rounds)
	}
	if !slices.Equal(in.Frames, frames) {
		t.Errorf("the frames %+v, want the record's", in.Frames)
	}
	if len(in.Removals) != 3 || in.Removals[0] != (OwedRemoval{StreamID: "s-1", StreamSeq: 3, At: t0}) {
		t.Errorf("the removals %+v, want s-1's 3 to 5 once the stream's identity changed", in.Removals)
	}
	gap := func(instance string, from, to time.Time, cause string) bool {
		return slices.ContainsFunc(in.Gaps, func(g OwedGap) bool {
			return g.Instance == instance && g.From.Equal(from) && g.To.Equal(to) && strings.Contains(g.Cause, cause)
		})
	}
	if len(in.Gaps) != 3 || !gap("", t0, t0.Add(1100*time.Millisecond), "identity changed") || !gap("m0a", t0, t0.Add(time.Second), "cid 1 of m0a") ||
		!slices.Contains(in.Gaps, stopped) {
		t.Errorf("the gaps %+v, want the stream's new identity, m0a's reconnect and the stop of ses_stopped", in.Gaps)
	}
	if !slices.Equal(in.States, states) || in.Listeners[0].InstanceID != "m0a" {
		t.Errorf("the states %+v and listeners %+v, want the record's and the run's", in.States, in.Listeners)
	}
	if in.Build.Commit != testHarnessCommit || in.Build.ServedSeries != nil || !strings.Contains(in.Build.ServedSeriesError, "no served-series list") {
		t.Errorf("the build %+v, want the listener's commit and why it has no served-series list", in.Build)
	}
}

// minuteTestBody is a listener's /metrics answer serving stored by family and the delivery
// outcomes received, refused, nak, redelivered and dead_letter.
func minuteTestBody(stored map[string]float64, received, refused, nak, redelivered, letters float64) []byte {
	var b strings.Builder
	b.WriteString("# TYPE envoy_stream_messages_stored_total counter\n")
	for _, family := range slices.Sorted(maps.Keys(stored)) {
		fmt.Fprintf(&b, "envoy_stream_messages_stored_total{family=%q} %v\n", family, stored[family])
	}
	b.WriteString("# TYPE envoy_session_delivery_outcomes_total counter\n")
	for _, o := range []struct {
		outcome string
		v       float64
	}{{"received", received}, {"refused", refused}, {"nak", nak}, {"redelivered", redelivered}, {"dead_letter", letters}} {
		fmt.Fprintf(&b, "envoy_session_delivery_outcomes_total{outcome=%q} %v\n", o.outcome, o.v)
	}
	return []byte(b.String())
}

// The per-minute readings are the observer's rounds in minute windows, each reading's served
// increase summed over the listeners, a generation that started inside the window from 0, against
// the harness's own count of its events in the window: the stream consumer's stored messages by
// family, the ordinary first receipts, the messages relay_refusal stored that a relay refused, the
// sessions' naks and the frames their own subscriptions received delivered again, and the dead
// letters a maker stored. A dead letter maker's record across the window's end, or a gap of a
// session's subscription inside it that may have missed a frame, leaves that reading with no
// harness value, the again count's reason naming the gap.
func TestTheMinuteReadingsCompareEachMinuteOfTheRounds(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	m0a := func(s int, stored map[string]float64, received, refused, nak, redelivered, letters float64) ProgramMetrics {
		return ProgramMetrics{Program: programListener, InstanceID: "m0a", StartedAt: at(s), Body: minuteTestBody(stored, received, refused, nak, redelivered, letters)}
	}
	first := m0a(0, map[string]float64{"agent": 0}, 10, 0, 1, 0, 0)
	minute := m0a(60, map[string]float64{"agent": 5}, 40, 2, 3, 1, 1)
	m1a := ProgramMetrics{Program: programListener, InstanceID: "m1a", StartedAt: at(120), Body: minuteTestBody(map[string]float64{"agent": 4}, 0, 0, 0, 0, 0)}
	rounds := []CountersRound{
		{At: at(0), Metrics: []ProgramMetrics{first}}, {At: at(30), Metrics: []ProgramMetrics{first}}, {At: at(60), Metrics: []ProgramMetrics{minute}},
		{At: at(90), Metrics: []ProgramMetrics{minute}},
		{At: at(120), Metrics: []ProgramMetrics{m0a(120, map[string]float64{"agent": 6}, 40, 2, 3, 1, 1), m1a}},
	}
	ev := &CountersEvidence{Rounds: rounds, Records: runRecord{
		Replies: []ReceiptReply{{Word: "nak", At: at(10)}, {Word: "nak", At: at(20)}, {Word: "nak", At: at(30), Withheld: true}},
		Events: []EventRecord{
			relayRefusalTestRecord("too_large", at(5), relayRefusalTestEntry(1, at(6), false), relayRefusalTestEntry(2, at(7), false)),
			{Name: "dead_letters", StartedAt: at(40), EndedAt: new(at(45)), Fields: map[string]any{"feeds": []LifecycleFeed{countFeed(deliveryOutcomesSeries, 1, "outcome", "dead_letter")}}},
			{Name: "dead_letters", StartedAt: at(110), EndedAt: new(at(130)), Fields: map[string]any{"feeds": []LifecycleFeed{countFeed(deliveryOutcomesSeries, 1, "outcome", "dead_letter")}}},
		}}}
	for s := range 5 {
		ev.Records.Stored = append(ev.Records.Stored, StoredMessage{StreamSeq: uint64(s + 1), Family: "agent", StoredAt: at(10 + s)})
	}
	for s := range 5 {
		ev.Records.Stored = append(ev.Records.Stored, StoredMessage{StreamSeq: uint64(s + 6), Family: "agent", StoredAt: at(70 + s)})
	}
	var firsts []FirstReceipt
	for s := range 30 {
		firsts = append(firsts, FirstReceipt{Class: receiptOrdinary, At: at(1 + s)})
	}
	firsts = append(firsts, FirstReceipt{Class: receiptHandover, At: at(31)}, FirstReceipt{Class: receiptOrdinary, At: at(61)})
	frames := []OwedFrame{{At: at(15), Delivered: 2}, {At: at(16), Delivered: 1}}
	gaps := []subscriptionGapRecord{{SessionID: "ses_gap", From: at(100), To: at(101), Cause: "the stop of ses_gap", Relays: []string{"r1"}, Branch: gapPulled,
		Evidence: "the delivery tap saw a delivery pulled", MissedFrom: new(at(100)), MissedTo: new(at(101))}}
	listeners := []OwedListener{{InstanceID: "m0a", StartedAt: at(-60)}, {InstanceID: "m1a", StartedAt: at(70)}}

	readings := minuteReadingsOf(ev, firsts, frames, gaps, listeners)
	if err := comparisonSchemaError(t, "#/$defs/minute_reading", readings[0]); err != nil {
		t.Fatalf("a minute window violates comparison-v1: %v", err)
	}
	type window struct {
		reading string
		from    int
	}
	byWindow := map[window]MinuteReading{}
	for _, r := range readings {
		byWindow[window{r.Reading, int(r.From.Sub(t0) / time.Second)}] = r
	}
	if len(readings) != 10 || len(byWindow) != 10 {
		t.Fatalf("%d readings in %d windows, want the five readings in each of two minutes: %+v", len(readings), len(byWindow), readings)
	}
	for _, row := range []struct {
		reading          string
		from             int
		program, harness *float64
		verdict          RowVerdict
	}{
		{"stored", 0, new(5.0), new(5.0), RowPass},
		{"delivered", 0, new(30.0), new(30.0), RowPass},
		{"refused", 0, new(2.0), new(2.0), RowPass},
		{"again", 0, new(3.0), new(3.0), RowPass},
		{"deadletter", 0, new(1.0), new(1.0), RowPass},
		// m1a started inside the second minute, and counts from 0.
		{"stored", 60, new(5.0), new(5.0), RowPass},
		{"delivered", 60, new(0.0), new(1.0), RowFail},
		{"again", 60, new(0.0), nil, RowIncomplete},
		{"deadletter", 60, new(0.0), nil, RowIncomplete},
	} {
		got := byWindow[window{row.reading, row.from}]
		if !got.To.Equal(at(row.from+60)) || deref64(got.ProgramValue) != deref64(row.program) || deref64(got.HarnessValue) != deref64(row.harness) || got.Verdict != row.verdict {
			t.Errorf("%s from %ds: %v against %v, %s to %s, want %v against %v, %s", row.reading, row.from, deref64(got.ProgramValue), deref64(got.HarnessValue),
				got.Verdict, got.To, deref64(row.program), deref64(row.harness), row.verdict)
		}
	}
	if got := byWindow[window{"stored", 0}]; got.Labels["family"] != "agent" {
		t.Errorf("the stored reading's labels %v, want its family", got.Labels)
	}
	if got := byWindow[window{"again", 60}]; !strings.Contains(deref(got.Reason), "ses_gap") || !strings.Contains(deref(got.Reason), "the delivery tap saw a delivery pulled") {
		t.Errorf("the again count of the gap's window: reason %q, want the gap's session and evidence named", deref(got.Reason))
	}

	// A listener the window's end does not read leaves its increase unknown.
	ended := slices.Clone(rounds)
	ended[2] = CountersRound{At: at(60)}
	for _, r := range minuteReadingsOf(&CountersEvidence{Rounds: ended[:3]}, nil, nil, nil, listeners) {
		if r.ProgramValue != nil {
			t.Errorf("%s with m0a unread at the window's end serves %v, want no value", r.Reading, *r.ProgramValue)
		}
	}
}

// A gap of a session's own subscription misses a frame only where a relay of that session that ran
// during it could have sent one: a relay sends a frame only of a delivery it pulled from the
// session's consumer, so where every delivery the delivery tap saw pulled from that consumer, by a
// relay that ran during the gap until it ended or the gap ended first, had its frame arrive before
// the gap, the gap missed no frame and the minute again count of its window stands. A delivery
// pulled in the gap, or just before it whose frame never arrived, a tap that gives no record of the
// deliveries, or a gap that names no session leave that count with no value, its reason naming
// the gap and the evidence. A relay that ended before the gap, and the relay the session's next
// registration started from the gap's start on, ran during none of it.
func TestTheAgainCountKeepsAGapOnlyWhereNoDeliveryWasPulledInIt(t *testing.T) {
	t.Parallel()
	w := newRCWorld(t, "h-v-counters")
	w.start(1, "m0a", "s1", "r1", 0, "none")
	w.end(100.5, "m0a", "s1", "r1", 0)
	w.start(100.8, "m0a", "s1", "r1n", 0, "none")
	w.start(1, "m1a", "s2", "r2", 0, "none")
	w.end(99, "m1a", "s2", "r2", 0)
	relays := buildRelays(w.in.Records, w.in.Processes)
	stop := OwedGap{Session: "s1", From: rcAt(100), To: rcAt(101), Cause: "the stop of s1"}
	loss := stop
	loss.ConnectionLoss, loss.Cause = true, "the subscription dropped frames"
	ended := OwedGap{Session: "s2", From: rcAt(100), To: rcAt(101), Cause: "the stop of s2"}
	every := OwedGap{From: rcAt(100), To: rcAt(101), Cause: "kill_nats_server's kill of nats-2"}
	// pull is the delivery of the message at seq that instance pulled for session at at, its first,
	// stored at rcT0.
	pull := func(at float64, instance, session string, seq uint64) PulledDelivery {
		w.ack(at, at+0.05, instance, session, seq, AckPositive)
		return w.in.Deliveries[len(w.in.Deliveries)-1]
	}
	// r1n's pull, after r1 ended, and a pull from another session's consumer in the gap.
	quiet := []PulledDelivery{pull(100.9, "m0a", "s1", 6), pull(100.2, "m1a", "s3", 5)}
	pulled := append(slices.Clone(quiet), pull(100.2, "m0a", "s1", 5))
	// A pull 5 ms before the gap whose frame never arrived, and one before it whose frame did.
	unseen := append(slices.Clone(quiet), pull(99.995, "m0a", "s1", 7))
	seen := append(slices.Clone(quiet), pull(99.5, "m0a", "s1", 8))
	arrivals := []OwedFrame{{SessionID: "s1", StreamID: owStream, StreamSeq: 8, StoredAt: rcT0, Delivered: 1, At: rcAt(99.6)}}
	for _, row := range []struct {
		name       string
		gap        OwedGap
		deliveries []PulledDelivery
		err        error
		branch     string
		relays     []string
		missed     bool
		evidence   string
	}{
		{"a relay that ran during the gap and pulled nothing in it", stop, quiet, nil, gapNoPull, []string{"r1"}, false, "no delivery pulled from s-s1"},
		{"a relay that pulled a delivery in the gap", stop, pulled, nil, gapPulled, []string{"r1"}, true, "stream sequence 5 pulled from s-s1 by m0a"},
		{"a pull 5 ms before the gap whose frame never arrived", stop, unseen, nil, gapPulled, []string{"r1"}, true, "stream sequence 7 pulled from s-s1 by m0a"},
		{"a pull before the gap whose frame arrived before it", stop, seen, nil, gapNoPull, []string{"r1"}, false, "no delivery pulled from s-s1"},
		{"a loss while a new registration relay runs", loss, quiet, nil, gapPulled, []string{"r1", "r1n"}, true, "stream sequence 6 pulled from s-s1 by m0a"},
		{"no record of the deliveries", stop, nil, errors.New("a consumer-sequence hole"), gapNoDeliveries, []string{"r1"}, true, "a consumer-sequence hole"},
		{"a relay that ended before the gap", ended, pulled, nil, gapNoRelay, nil, false, "no relay of s2"},
		{"a gap of every session", every, quiet, nil, gapEverySession, nil, true, "names no session"},
	} {
		judged := judgeSubscriptionGaps([]OwedGap{row.gap}, relays, arrivals, row.deliveries, row.err)
		if len(judged) != 1 {
			t.Fatalf("%s: %d gaps judged, want 1", row.name, len(judged))
		}
		g := judged[0]
		if g.Branch != row.branch || !slices.Equal(g.Relays, row.relays) || (g.MissedFrom != nil) != row.missed || !strings.Contains(g.Evidence, row.evidence) {
			t.Errorf("%s: %+v, want the branch %s, the relays %v, missed %v, the evidence naming %q", row.name, g, row.branch, row.relays, row.missed, row.evidence)
			continue
		}
		until := rcAt(100.5)
		if row.gap.ConnectionLoss {
			until = rcAt(101)
		}
		if row.branch == gapPulled && (!g.MissedFrom.Equal(rcAt(100)) || !g.MissedTo.Equal(until)) {
			t.Errorf("%s: missed from %s to %s, want from the gap's start to %s", row.name, g.MissedFrom, g.MissedTo, until)
		}
		round := func(s int, again float64) CountersRound {
			return CountersRound{At: rcAt(float64(s)), Metrics: []ProgramMetrics{{Program: programListener, InstanceID: "m0a", StartedAt: rcAt(float64(s)),
				Body: minuteTestBody(nil, 0, 0, again, 0, 0)}}}
		}
		ev := &CountersEvidence{Rounds: []CountersRound{round(60, 0), round(120, 0)}}
		for _, r := range minuteReadingsOf(ev, nil, nil, judged, []OwedListener{{InstanceID: "m0a", StartedAt: rcAt(0)}}) {
			if r.Reading != "again" {
				continue
			}
			switch {
			case !row.missed && (r.HarnessValue == nil || *r.HarnessValue != 0 || r.Verdict != RowPass):
				t.Errorf("%s: the again count %v (%s, %s), want the window's count, 0", row.name, deref64(r.HarnessValue), r.Verdict, deref(r.Reason))
			case row.missed && (r.HarnessValue != nil || r.Verdict != RowIncomplete || !strings.Contains(deref(r.Reason), row.evidence)):
				t.Errorf("%s: the again count %v (%s, %s), want no value, naming %q", row.name, deref64(r.HarnessValue), r.Verdict, deref(r.Reason), row.evidence)
			}
		}
	}
}

// relayRefusalTestRecord is a relay_refusal record of reason, each entry of refused one stored
// message: its stream sequence, its stored time and whether a frame of it reached its session.
func relayRefusalTestRecord(reason string, at time.Time, refused ...map[string]any) EventRecord {
	return EventRecord{Name: "relay_refusal", Phase: new("one"), StartedAt: at, EndedAt: new(at.Add(time.Second)),
		Fields: map[string]any{"reason": reason, "refused": refused}}
}

// relayRefusalTestEntry is one entry of a relay_refusal record's refused list.
func relayRefusalTestEntry(seq uint64, storedAt time.Time, frameSeen bool) map[string]any {
	return map[string]any{"session": "ses_refused", "event_id": fmt.Sprintf("evt-%d", seq), "stream_seq": seq,
		"stored_at": storedAt.Format(time.RFC3339Nano), "frame_seen": frameSeen}
}

// The listener counts the refused outcome only for a relay's first refusal of a message, so the
// harness's count of a minute's refused reading is its own relay refusals of the minute, from the
// run's relay_refusal records: each refused message stored in the window whose frame reached no
// session. A registration refusal starts no relay and counts none.
func TestTheMinuteRefusedReadingCountsTheRunsRelayRefusals(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	m0a := func(s int, refused float64) ProgramMetrics {
		return ProgramMetrics{Program: programListener, InstanceID: "m0a", StartedAt: at(s), Body: minuteTestBody(nil, 0, refused, 0, 0, 0)}
	}
	rounds := []CountersRound{{At: at(0), Metrics: []ProgramMetrics{m0a(0, 0)}}, {At: at(60), Metrics: []ProgramMetrics{m0a(60, 3)}}}
	listeners := []OwedListener{{InstanceID: "m0a", StartedAt: at(-60)}}
	registrations := EventRecord{Name: registrationRefusalEvent, StartedAt: at(5), Fields: map[string]any{"answers": []RefusalAnswer{{At: at(6), Status: 400}, {At: at(7), Status: 400}}}}
	refused := func(events ...EventRecord) *float64 {
		t.Helper()
		ev := &CountersEvidence{Rounds: rounds}
		ev.Records.Events = events
		for _, r := range minuteReadingsOf(ev, nil, nil, nil, listeners) {
			if r.Reading == "refused" {
				return r.HarnessValue
			}
		}
		t.Fatal("no refused reading")
		return nil
	}
	if got := refused(registrations); got == nil || *got != 0 {
		t.Errorf("a minute with only registration refusals counts %v relay refusals, want 0", deref64(got))
	}
	relay := relayRefusalTestRecord("too_large", at(10), relayRefusalTestEntry(1, at(11), false), relayRefusalTestEntry(2, at(12), false),
		relayRefusalTestEntry(3, at(13), false), relayRefusalTestEntry(4, at(14), true), relayRefusalTestEntry(5, at(70), false))
	if got := refused(registrations, relay); got == nil || *got != 3 {
		t.Errorf("a minute with three refused messages stored in it, one whose frame a session read and one stored after it, counts %v, want 3", deref64(got))
	}
}

// The harness's values of the refused outcome and of the refusals by reason are the run's relay
// refusals: each message a relay_refusal record stored whose frame reached no session, by its
// record's reason, 0 for each other reason of the label and for a run with none; a registration
// refusal counts none.
func TestTheRefusedSeriesCountTheRunsRelayRefusalsByReason(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	registrations := EventRecord{Name: registrationRefusalEvent, StartedAt: at(5), Fields: map[string]any{"answers": []RefusalAnswer{{At: at(6), Status: 400}}}}
	relay := relayRefusalTestRecord("too_large", at(10), relayRefusalTestEntry(1, at(11), false), relayRefusalTestEntry(2, at(12), true), relayRefusalTestEntry(3, at(70), false))
	values := func(events ...EventRecord) map[string]float64 {
		out := map[string]float64{}
		for _, v := range relayRefusalsOf(events).values() {
			if v.Value == nil {
				t.Fatalf("%s%v has no value", v.Series, v.Labels)
			}
			out[seriesName(v.Series, v.Labels)] = *v.Value
		}
		return out
	}
	refusedOutcome := seriesName(deliveryOutcomesSeries, map[string]string{"outcome": "refused"})
	for name, v := range values(registrations) {
		if v != 0 {
			t.Errorf("a run of registration refusals alone: %s is %v, want 0", name, v)
		}
	}
	got := values(registrations, relay)
	if len(got) != len(relayRefusalReasons)+2 || got[refusedOutcome] != 2 || got[seriesName(deliveryRefusalsSeries, map[string]string{"reason": "too_large"})] != 2 ||
		got[seriesName(deliveryRefusalsSeries, map[string]string{"reason": "not_in_project"})] != 0 || got[seriesName(deliveryRefusalsSeries, map[string]string{"reason": "other"})] != 0 {
		t.Errorf("the values of a run of two too_large refusals and one message a session read: %v", got)
	}
}

// side A's record is read as the comparison reads it: every event, fault and drive record, with
// its name and its maker's fields, the finalization's load sections standing for the record's
// own; each step's frames and the current step's, once each, with their answers; each listener
// generation of the program map with its machine, its process id from its relay records and its
// kill; the sessions a move event moved; when the run stopped each listener; forget_then_complete's
// session; the last consumer read's consumers; each phase's live sessions; the evaluator; the
// baseline build's series by program; and each input it gives no source of, named.
func TestSideAsRecordIsReadAsTheComparisonReadsIt(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	run := countersTestRun([]string{"h-v-events"}, nil)
	run.Run.Programs[0].Generations = append(run.Run.Programs[0].Generations, RunGeneration{InstanceID: "m0b"})
	moved, err := json.Marshal([]RegistrationTranscript{{SessionID: "ses_a", ListenerInstance: "m0b", At: at(15), Status: 200},
		{SessionID: "ses_b", ListenerInstance: "m0b", At: at(5), Status: 200}, {SessionID: "ses_a", ListenerInstance: "m0a", At: at(16), Status: 200}})
	if err != nil {
		t.Fatal(err)
	}
	raw := func(v any) json.RawMessage {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	frame := FrameTranscript{SessionID: "ses_a", ReplySubject: "_INBOX.m0a.1", StreamSeq: 7, ReceivedAt: at(20), AnswerWord: "done", AnsweredAt: at(21)}
	load := &LoadSections{
		Events: raw(map[string][]EventRecord{
			"kill_delivering_replica": {{Phase: new("one"), StartedAt: at(10), Evidence: []EventEvidence{{Kind: "moved_registration_transcripts", Detail: string(moved)}},
				Fields: map[string]any{"instance_id": "m0a", "killed_at": at(11)}}},
			"rolling_restart":       {{StartedAt: at(30), Fields: map[string]any{"old_instance_id": "m0b", "sigterm_at": at(31)}}},
			forgetThenCompleteEvent: {{StartedAt: at(40), Fields: map[string]any{"session_id": "ses_forget"}}},
		}),
		Drives:    raw(map[string][]EventRecord{"webhook_replay": {{StartedAt: at(1)}}}),
		Phases:    raw([]map[string]any{{"name": "one", "profile": map[string]any{"axes": map[string]float64{"live_sessions": 3}}, "recipient_transcripts": []FrameTranscript{frame}}}),
		Programs:  raw([]map[string]any{{"program": programListener, "instance_id": "m0a"}, {"program": programListener, "instance_id": "m0b"}, {"program": programDispatch, "instance_id": "d0"}}),
		Evaluator: raw(EvaluatorRecord{RulesRendered: "rules.yaml"}),
	}
	rec := DriverRecord{Frames: []FrameTranscript{frame}, Events: raw(map[string][]EventRecord{"stale": {{StartedAt: at(1)}}}),
		LastConsumerRead: raw(ConsumerReadRecord{At: at(50), Values: []any{map[string]any{"name": "session-ses_a", "created": at(12)}}}),
		BaselineSeries:   map[string][]string{"m0a": {"envoy_a"}, "m0b": {"envoy_a", "envoy_b"}}}
	relay := []LocatedRecord{{RelayRecord: RelayRecord{Instance: "m0a", ProcessID: "p-m0a"}}}
	got, problems := countersRecordOf(run, rec, load, relay, heldRegistries{})
	if len(problems) != 0 {
		t.Fatalf("problems %v", problems)
	}
	names := []string{}
	for _, r := range got.Events {
		names = append(names, r.Name)
	}
	switch {
	case !slices.Equal(names, []string{"webhook_replay", "kill_delivering_replica", "rolling_restart", forgetThenCompleteEvent}):
		t.Errorf("the events %v, want the load sections' events and drives in time order", names)
	case got.Events[1].Fields["instance_id"] != "m0a" || got.Events[1].Phase == nil || got.Events[1].Fields["phase"] != nil:
		t.Errorf("the kill's record %+v, want its maker's fields apart from the common ones", got.Events[1])
	case len(got.Frames) != 1 || got.Frames[0] != (ReceiptFrame{SessionID: "ses_a", ReplySubject: "_INBOX.m0a.1", StreamSeq: 7, At: at(20)}) ||
		len(got.Replies) != 1 || got.Replies[0].Word != "done" || !got.Replies[0].At.Equal(at(21)):
		t.Errorf("the frames %+v and replies %+v, want the one frame, once, with its answer", got.Frames, got.Replies)
	case len(got.Processes) != 2 || got.Processes[0].ProcessID != "p-m0a" || got.Processes[0].MachineID != "machine-0" || got.Processes[0].KilledAt == nil ||
		!got.Processes[0].KilledAt.Equal(at(11)) || got.Processes[1].KilledAt != nil:
		t.Errorf("the processes %+v, want m0a with its process id and kill, and m0b", got.Processes)
	case len(got.Moves) != 1 || got.Moves[0] != (HarnessMove{Event: "kill_delivering_replica", SessionID: "ses_a", To: "m0b", At: at(10)}):
		t.Errorf("the moves %+v, want ses_a to m0b, from the kill's start", got.Moves)
	case len(got.Stopping) != 1 || !got.Stopping["m0b"].Equal(at(31)):
		t.Errorf("the stops %v, want m0b's SIGTERM", got.Stopping)
	case got.ForgetCaseSession != "ses_forget":
		t.Errorf("forget_then_complete's session %q", got.ForgetCaseSession)
	case len(got.Consumers) != 1 || got.Consumers[0] != (BindingConsumerRead{Consumer: "session-ses_a", AnsweredAt: at(50), Created: at(12)}):
		t.Errorf("the consumers %+v", got.Consumers)
	case len(got.Phases) != 1 || got.Phases[0].LiveSessions == nil || *got.Phases[0].LiveSessions != 3:
		t.Errorf("the phases %+v, want one's three live sessions", got.Phases)
	case got.Evaluator == nil || got.Evaluator.RulesRendered != "rules.yaml":
		t.Errorf("the evaluator %+v", got.Evaluator)
	case !slices.Equal(got.BaselineServed[cmdListener], []string{"envoy_a", "envoy_b"}):
		t.Errorf("the baseline series %v, want the listener's, once each", got.BaselineServed)
	case got.gap(inputStored) == "" || !strings.Contains(got.gap(inputStored), "StoredThrough"):
		t.Errorf("the record without a stored-stream read did not name its source: %v", got.absent)
	}
}

// The records each caused event must cause are read from the run (COUNTERS.md, "The records each
// caused event must cause"): from the event's own record, the run's registrations and its relay
// log records. A kill makes a relay start of cause registration at the listener that accepted each
// session it moved, from the kill's start to the run's end; the end stop ends each relay still
// running at a listener's SIGTERM there, of cause listener_stopping or binding_lost, by the end
// stop's end; an event whose row asks for none makes none. An event no row reads, and a kill whose
// record names fewer sessions than it moved, leave the input missing, each named.
func TestTheRecordsEachCausedEventMustCauseAreReadFromTheRun(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	raw := func(v any) json.RawMessage {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	run := countersTestRun([]string{"h-v-events"}, nil)
	moved := raw([]RegistrationTranscript{{SessionID: "ses_a", ListenerInstance: "m0b", At: at(9), Status: 503},
		{SessionID: "ses_a", ListenerInstance: "m0b", At: at(15), Status: 200}, {SessionID: "ses_b", ListenerInstance: "m0b", At: at(12), Status: 200}})
	events := func(movedSessions int, extra map[string][]EventRecord) *LoadSections {
		all := map[string][]EventRecord{
			"kill_delivering_replica": {{StartedAt: at(10), EndedAt: new(at(20)), Evidence: []EventEvidence{{Kind: "moved_registration_transcripts", Detail: string(moved)}},
				Fields: map[string]any{"instance_id": "m0a", "moved_sessions": movedSessions}}},
			"kill_nats_server": {{StartedAt: at(30), EndedAt: new(at(35)), Fields: map[string]any{"server": "nats-2"}}},
			"run_end_stop":     {{StartedAt: at(60), EndedAt: new(at(62)), Fields: map[string]any{"listeners": []map[string]any{{"instance_id": "m0b", "sigterm_at": at(60)}}}}},
		}
		maps.Copy(all, extra)
		return &LoadSections{Events: raw(all)}
	}
	relay := []LocatedRecord{
		{RelayRecord: RelayRecord{At: at(13), Event: relayEventStart, Instance: "m0b", SessionID: "ses_b", RelayID: "r2", Cause: "registration"}},
		{RelayRecord: RelayRecord{At: at(16), Event: relayEventStart, Instance: "m0b", SessionID: "ses_a", RelayID: "r1", Cause: "registration"}},
		{RelayRecord: RelayRecord{At: at(40), Event: relayEventEnd, Instance: "m0b", SessionID: "ses_b", RelayID: "r2", Cause: "session_gone"}},
	}
	t.Run("each row's records", func(t *testing.T) {
		t.Parallel()
		got, problems := countersRecordOf(run, DriverRecord{}, events(2, nil), relay, heldRegistries{})
		if len(problems) != 0 {
			t.Fatalf("problems %v", problems)
		}
		want := []ExpectedRecord{
			{Event: "kill_delivering_replica#1", Instance: "m0b", SessionID: "ses_a", Kind: relayEventStart, Causes: []string{"registration"}, From: at(10), To: at(62)},
			{Event: "kill_delivering_replica#1", Instance: "m0b", SessionID: "ses_b", Kind: relayEventStart, Causes: []string{"registration"}, From: at(10), To: at(62)},
			{Event: "run_end_stop#1", Instance: "m0b", SessionID: "ses_a", Kind: relayEventEnd, Causes: []string{"listener_stopping", "binding_lost"}, From: at(60), To: at(62)},
		}
		stripped := make([]ExpectedRecord, 0, len(got.Expected))
		for _, e := range got.Expected {
			if len(e.Evidence) == 0 {
				t.Errorf("the expected %s of %s names no evidence outside the records", e.Kind, e.Event)
			}
			e.Evidence = nil
			stripped = append(stripped, e)
		}
		if !reflect.DeepEqual(stripped, want) {
			t.Errorf("the expected records\n%+v\nwant\n%+v", stripped, want)
		}
		if why := got.gap(inputExpected); why != "" {
			t.Errorf("the records each caused event must cause are named missing: %s", why)
		}
	})
	t.Run("an event no row reads", func(t *testing.T) {
		t.Parallel()
		got, _ := countersRecordOf(run, DriverRecord{}, events(2, map[string][]EventRecord{"role_holder_kill": {{StartedAt: at(50)}}}), relay, heldRegistries{})
		if why := got.gap(inputExpected); !strings.Contains(why, "role_holder_kill") {
			t.Errorf("an event of no row: the input's gap %q, want role_holder_kill named", why)
		}
	})
	t.Run("a kill that names fewer sessions than it moved", func(t *testing.T) {
		t.Parallel()
		got, _ := countersRecordOf(run, DriverRecord{}, events(3, nil), relay, heldRegistries{})
		if why := got.gap(inputExpected); !strings.Contains(why, "kill_delivering_replica#1") {
			t.Errorf("a kill of 3 sessions whose record names 2: the input's gap %q, want the kill named", why)
		}
	})
}

// A program the run file lists once for each machine, as a listener on two machines, numbers its
// generations across those entries in the file's order: the lifetime map holds each one once. A
// listener generation's operation client is that generation's, by its user and prefix, and each
// harness identity the driver registers keeps its own prefix, so none of their requests needs a
// subscriber lookup.
func TestTheRunsLifetimeMapNumbersAProgramsGenerationsAcrossItsMachines(t *testing.T) {
	t.Parallel()
	run := &EffectiveRun{Run: RunFile{Programs: []RunProgram{
		{Program: programListener, MachineID: "machine-0", Generations: []RunGeneration{
			{InstanceID: "machine-0-a", InboxPrefix: "_INBOX.machine-0-a", NATSUser: "listener-machine-0-a"},
			{InstanceID: "machine-0-b", InboxPrefix: "_INBOX.machine-0-b", NATSUser: "listener-machine-0-b"},
		}},
		{Program: programListener, MachineID: "machine-1", Generations: []RunGeneration{
			{InstanceID: "machine-1-a", InboxPrefix: "_INBOX.machine-1-a", NATSUser: "listener-machine-1-a"},
		}},
		{Program: programDispatch, Generations: []RunGeneration{
			{InstanceID: "dispatch-a", InboxPrefix: "_INBOX.dispatch-a", NATSUser: "dispatch-a"},
		}},
	}}}
	harness := []HarnessObserverIdentity{
		{Name: "harness-observer", NATSUser: "harness-observer", InboxPrefixes: []string{"_OBSERVER"}},
		{Name: "harness-admin", NATSUser: "harness-admin", InboxPrefixes: []string{"_HARNESS.admin"}},
	}
	operations := map[string]OperationIdentity{"machine-1-a": {NATSUser: "listener-machine-1-a-operation", InboxPrefix: "_OPERATION.machine-1-a"}}
	lifetimes, err := runLifetimes(run, harness, operations, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]ProgramGeneration{}
	for _, g := range lifetimes.Generations() {
		got[g.InstanceID] = g.ProgramGeneration
	}
	want := map[string]ProgramGeneration{
		"machine-0-a": {Program: programListener, Generation: 1},
		"machine-0-b": {Program: programListener, Generation: 2},
		"machine-1-a": {Program: programListener, Generation: 3},
		"dispatch-a":  {Program: programDispatch, Generation: 1},
	}
	if !maps.Equal(got, want) {
		t.Errorf("the lifetime map numbers %v, want %v", got, want)
	}
	for _, g := range lifetimes.Generations() {
		wantPrefixes, wantUsers := []string{"_INBOX." + g.InstanceID}, []string(nil)
		if g.InstanceID == "machine-1-a" {
			wantPrefixes, wantUsers = append(wantPrefixes, "_OPERATION.machine-1-a"), []string{"listener-machine-1-a-operation"}
		}
		if !slices.Equal(g.InboxPrefixes, wantPrefixes) || !slices.Equal(g.AdditionalNATSUsers, wantUsers) {
			t.Errorf("%s holds prefixes %v and other users %v, want %v and %v", g.InstanceID, g.InboxPrefixes, g.AdditionalNATSUsers, wantPrefixes, wantUsers)
		}
	}
	if got := lifetimes.Observers(); len(got) != 2 || got[1].Name != "harness-admin" || !slices.Equal(got[1].InboxPrefixes, []string{"_HARNESS.admin"}) {
		t.Errorf("the harness identities are %+v, want the observer and the admin with their own prefixes", got)
	}
	if _, err := runLifetimes(run, append(harness, harness[0]), nil, nil); err == nil {
		t.Error("a harness identity registered twice made a lifetime map")
	}
}

// A listener generation's process id is the process id of its relay log records, and where it
// wrote none, the lifetime id its /metrics serves (envoy_jetstream_api_lifetime_id, the relay
// log's process_id): its four parts, each eight hexadecimal digits, in order. A generation whose
// served lifetime is not its relay records' process id is named.
func TestEachListenerGenerationsProcessIDComesFromItsRecordsOrItsLifetime(t *testing.T) {
	t.Parallel()
	run := countersTestRun([]string{"h-v-events"}, nil)
	run.Run.Programs[0].Generations = append(run.Run.Programs[0].Generations, RunGeneration{InstanceID: "m0b"})
	lifetime := func(parts ...uint32) []byte {
		body := "# TYPE envoy_jetstream_api_lifetime_id gauge\n"
		for i, p := range parts {
			body += fmt.Sprintf("envoy_jetstream_api_lifetime_id{part=\"%d\"} %d\n", i, p)
		}
		return []byte(body)
	}
	programs, err := json.Marshal([]map[string]any{{"program": programListener, "instance_id": "m0a"}, {"program": programListener, "instance_id": "m0b"}})
	if err != nil {
		t.Fatal(err)
	}
	a, err := newCountersAttempt(run, clock.Real())
	if err != nil {
		t.Fatal(err)
	}
	a.baseline = []ProgramMetrics{
		{Program: programListener, InstanceID: "m0a", Body: lifetime(1, 2, 3, 4)},
		{Program: programListener, InstanceID: "m0b", Body: lifetime(0x12345678, 0x9abcdef0, 0x0fedcba9, 0x87654321)},
	}
	relay := []LocatedRecord{{RelayRecord: RelayRecord{Instance: "m0a", ProcessID: "0000000a0000000b0000000c0000000d"}}}
	got, problems := a.recordOf(&countersTestView{record: DriverRecord{Programs: programs}}, nil, relay)
	byInstance := map[string]string{}
	for _, p := range got.Processes {
		byInstance[p.InstanceID] = p.ProcessID
	}
	switch {
	case byInstance["m0a"] != "0000000a0000000b0000000c0000000d" || byInstance["m0b"] != "123456789abcdef00fedcba987654321":
		t.Errorf("the process ids %v, want m0a's from its relay records and m0b's from its served lifetime", byInstance)
	case !slices.ContainsFunc(problems, func(p string) bool {
		return strings.Contains(p, "m0a") && strings.Contains(p, "00000001000000020000000300000004")
	}):
		t.Errorf("the problems %v, want m0a's served lifetime against its relay records named", problems)
	}
}

// The finalizers read side A's record as the run left it at its end stop: the observer keeps the
// record it read just before the end stop, since the run abandons its sessions at the workload cut
// and a read after the cut answers no frame. A finalization of an attempt that reached no end stop
// names that record missing.
func TestTheFinalizersReadSideAsRecordAsTheEndStopLeftIt(t *testing.T) {
	t.Parallel()
	frame := FrameTranscript{SessionID: "ses_a", ReplySubject: "_INBOX.m0a.1", StreamSeq: 7, ReceivedAt: time.Now(), AnswerWord: "done", AnsweredAt: time.Now()}
	attempt := func(t *testing.T, moments ...string) (*countersAttempt, *countersTestView, *FinalizationInput) {
		t.Helper()
		_, v := countersTestCluster(t)
		v.metrics, v.record = capturedListenerMetrics(t), DriverRecord{Frames: []FrameTranscript{frame}}
		rec := startedRecorder(t, newMemoryStore(), "counters-end-record", "pod-1", time.Now().UTC(), ExecutorLoad)
		a, _ := countersPrepare(t, &countersObserver{clock: clock.Real()}, countersTestRun([]string{"h-v-events"}, nil), rec)
		t.Cleanup(a.stop)
		v.run(t, testwait.Context(t), a, moments...)
		v.record = DriverRecord{Frames: []FrameTranscript{}}
		return a, v, &FinalizationInput{RunID: rec.RunID, PodUID: rec.PodUID, Store: rec.Store, WorkloadCutAt: time.Now()}
	}
	t.Run("an attempt that reached its end stop", func(t *testing.T) {
		t.Parallel()
		a, v, fin := attempt(t, "before", "after", "end")
		got, problems := a.recordOf(v, fin, nil)
		if len(problems) != 0 || len(got.Frames) != 1 || got.Frames[0].StreamSeq != 7 {
			t.Errorf("the finalization's record: frames %+v, problems %v, want the frame the record held before the end stop", got.Frames, problems)
		}
	})
	t.Run("an attempt that reached no end stop", func(t *testing.T) {
		t.Parallel()
		a, v, fin := attempt(t, "before", "after")
		if _, problems := a.recordOf(v, fin, nil); !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, "end stop") }) {
			t.Errorf("the finalization of an attempt cut short: problems %v, want the record at the end stop named", problems)
		}
	})
}

// The role-send log holds each role send of the driver's ledger to the role-send lines of every
// listener output: a send matched to its line passes, a send with no line and a line with no send
// fail, a line that names no instance is its output's generation's, and an output that did not
// read whole leaves the log incomplete.
func TestTheRoleSendLogMatchesEachSendOfTheLedgerToItsLine(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	line := func(path, class, caller string) string {
		return fmt.Sprintf(`{"time":%q,"level":"INFO","msg":"listener role send caller","machine_id":"machine-0","path":%q,"caller_class":%q,"caller":%q}`,
			t0.Format(time.RFC3339Nano), path, class, caller)
	}
	output := strings.Join([]string{`{"time":"2026-12-12T10:00:00Z","level":"INFO","msg":"listener ready"}`, line("publish", "session", "ses_a"),
		line("send_mark", "shared_token", "other")}, "\n") + "\n"
	sends := []RoleSend{{At: t0, Instance: "m0a", Path: "publish", CallerClass: "session", Caller: "ses_a"},
		{At: t0, Instance: "m0a", Path: "core_lane", CallerClass: "session", Caller: "ses_b"}}
	ev := &CountersEvidence{Records: runRecord{RoleSends: sends}, outputs: []listenerOutput{{Instance: "m0a", Stream: "stderr", Data: []byte(output)}}, outputsWhole: true}
	log, problems := roleSendLogOf(ev)
	if len(problems) != 0 {
		t.Fatalf("problems %v", problems)
	}
	if err := comparisonSchemaError(t, "#/$defs/role_sends", log); err != nil {
		t.Fatalf("the role-send log violates comparison-v1: %v", err)
	}
	switch {
	case !log.LogComplete || log.Verdict != RowFail:
		t.Errorf("the log is complete %v with the verdict %s, want complete and failed", log.LogComplete, log.Verdict)
	case len(log.Sends) != 2 || log.Sends[0].Line == nil || log.Sends[0].Line.Instance != "m0a" || log.Sends[0].Verdict != RowPass:
		t.Errorf("the first send %+v, want it matched to m0a's line", log.Sends)
	case log.Sends[1].Line != nil || log.Sends[1].Verdict != RowFail:
		t.Errorf("the send with no line %+v, want it failed", log.Sends[1])
	case len(log.UnmatchedLines) != 1 || log.UnmatchedLines[0].Path != "send_mark":
		t.Errorf("the lines no send is matched to %+v, want the send_mark line", log.UnmatchedLines)
	}
	ev.outputsWhole = false
	if log, _ := roleSendLogOf(ev); log.LogComplete || log.Verdict != RowIncomplete {
		t.Errorf("with an output that did not read whole the log is complete %v and %s, want incomplete", log.LogComplete, log.Verdict)
	}
}

// alertTestRule is a served rule of alert, read in each state at each of the moments.
func alertTestRule(alert string, states ...any) EvaluatorRule {
	r := EvaluatorRule{Alert: alert, Status: ruleServed}
	for i := 0; i+1 < len(states); i += 2 {
		r.Transitions = append(r.Transitions, RuleTransition{State: states[i].(string), At: new(states[i+1].(time.Time)), ReadAt: states[i+1].(time.Time)})
	}
	return r
}

// The alert rows hold each rule to what its phase expects. In a run of probe stops, each stop's
// alert fires within its bound of the stop's act, P5's phase and each phase with no stop fire no
// probe alert. In h-v-counters the refusal alert fires after the registration_refusal of the most
// refusals, the missing-consumer alert after the restart_lost that waits for it, and the restart
// alert after the restart_lost of the most restarts, each within its rule's for, one listener
// scrape and one evaluation; a rule the evaluator evaluates late fails, and a run with no
// evaluator's record leaves each row incomplete.
func TestTheAlertRowsHoldEachRuleToWhatItsPhaseExpects(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	phases := []CountersPhaseScrape{{Phase: "normal", At: at(0)}, {Phase: "role", At: at(60)}, {Phase: "late", At: at(300)}}
	key := func(r AlertRow) string { return deref(r.Phase) + " " + r.Rule + " " + r.Clause }
	rows := func(a *countersAttempt, ev *CountersEvidence) map[string]AlertRow {
		t.Helper()
		got, missing := a.alertRows(ev)
		if len(missing) != 0 && ev.Records.Evaluator != nil {
			t.Errorf("missing %v", missing)
		}
		out := map[string]AlertRow{}
		for _, r := range got {
			if err := comparisonSchemaError(t, "#/$defs/alert_row", r); err != nil {
				t.Errorf("%s violates comparison-v1: %v", key(r), err)
			}
			out[key(r)] = r
		}
		return out
	}

	t.Run("probe stops", func(t *testing.T) {
		t.Parallel()
		run := countersTestRun([]string{"h-v-probe"}, nil)
		run.Run.Phases = []RunPhase{{Name: "normal"}, {Name: "role"}, {Name: "late"}}
		a := &countersAttempt{run: run, stopsByPhase: map[string]string{"role": stopRolePath, "late": stopLate},
			stops: []countersStop{{Phase: "role", Record: ProbeStopRecord{Stop: stopRolePath, ActionAt: new(at(70))}}}}
		evaluator := &EvaluatorRecord{Rules: []EvaluatorRule{
			alertTestRule(alertProbeOverdue, ruleInactive, at(1), rulePending, at(150), ruleFiring, at(180), ruleInactive, at(290)),
			alertTestRule(alertProbeStopped, ruleInactive, at(1), ruleFiring, at(30), ruleInactive, at(50)),
		}}
		got := rows(a, &CountersEvidence{Phases: phases, Cut: at(600), Records: runRecord{Evaluator: evaluator}})
		for k, want := range map[string]RowVerdict{
			"normal " + alertProbeOverdue + " probe.normal-no-alert": RowPass,
			"normal " + alertProbeStopped + " probe.normal-no-alert": RowFail,
			"role " + alertProbeOverdue + " probe.role-stop-alert":   RowPass,
			"late " + alertProbeOverdue + " probe.late-no-alert":     RowPass,
			"late " + alertProbeStopped + " probe.late-no-alert":     RowPass,
		} {
			if r, ok := got[k]; !ok || r.Verdict != want {
				t.Errorf("%s: %+v, want %s", k, r, want)
			}
		}
		if r := got["role "+alertProbeOverdue+" probe.role-stop-alert"]; len(got) != 5 || r.FiringAt == nil || !r.FiringAt.Equal(at(180)) || r.PendingAt == nil || len(r.States) != 3 {
			t.Errorf("%d rows; the role stop's row %+v, want pending at 150 s and firing at 180 s", len(got), r)
		}
		noEvaluator, _ := a.alertRows(&CountersEvidence{Phases: phases, Cut: at(600)})
		for _, r := range noEvaluator {
			if r.Verdict != RowIncomplete {
				t.Errorf("with no evaluator's record %s reads %s, want incomplete", key(r), r.Verdict)
			}
		}
	})

	t.Run("h-v-counters", func(t *testing.T) {
		t.Parallel()
		rendered := filepath.Join(t.TempDir(), "rules.yaml")
		if err := os.WriteFile(rendered, []byte("groups:\n  - name: envoy_delivery\n    rules:\n"+
			"      - alert: envoy_registration_refused\n        expr: a > 100\n        for: 0s\n"+
			"      - alert: envoy_session_without_consumer\n        expr: b > 0\n        for: 10m\n"+
			"      - alert: envoy_session_consumer_restart\n        expr: c > 5\n        for: 0s\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		run := countersTestRun([]string{countersValuesCheck}, nil)
		run.Run.Phases = []RunPhase{
			{Name: "lost", Events: []PhaseEvent{{Event: restartLostEvent, Params: map[string]any{"count": 1, "wait_for_alert": true}}, {Event: restartLostEvent, Params: map[string]any{"count": 8}},
				{Event: registrationRefusalEvent, Params: map[string]any{"count": 101}}}},
			{Name: "after", Events: []PhaseEvent{{Event: registrationRefusalEvent, Params: map[string]any{"count": 1}}}},
		}
		records := []EventRecord{
			{Name: restartLostEvent, Phase: new("lost"), StartedAt: at(20), EndedAt: new(at(700))},
			{Name: restartLostEvent, Phase: new("lost"), StartedAt: at(60), EndedAt: new(at(100))},
			{Name: registrationRefusalEvent, Phase: new("lost"), StartedAt: at(120), EndedAt: new(at(130))},
			{Name: registrationRefusalEvent, Phase: new("after"), StartedAt: at(400), EndedAt: new(at(401))},
		}
		evaluator := &EvaluatorRecord{RulesRendered: rendered, Intervals: EvaluatorIntervals{ListenerScrapeS: 60, EvaluationS: 30}, Rules: []EvaluatorRule{
			alertTestRule(alertRegistrationRefused, ruleInactive, at(1), ruleFiring, at(210)),
			alertTestRule(alertWithoutConsumer, ruleInactive, at(1), rulePending, at(100), ruleFiring, at(680)),
			alertTestRule(alertConsumerRestart, ruleInactive, at(1), ruleFiring, at(200)),
		}}
		a := &countersAttempt{run: run, stopsByPhase: map[string]string{}}
		got := rows(a, &CountersEvidence{Records: runRecord{Events: records, Evaluator: evaluator}})
		for k, want := range map[string]RowVerdict{
			// 80 s after the refusals' end, within one scrape and one evaluation.
			"lost " + alertRegistrationRefused + " counters.alert-refusal": RowPass,
			// 11 minutes after the delete, within the rule's 10 minutes, a scrape and an evaluation.
			"lost " + alertWithoutConsumer + " counters.alert-missing": RowPass,
			// 100 s after the restarts, beyond one scrape and one evaluation.
			"lost " + alertConsumerRestart + " counters.alert-restart": RowFail,
		} {
			if r, ok := got[k]; !ok || r.Verdict != want || r.FiringAt == nil {
				t.Errorf("%s: %+v, want %s", k, r, want)
			}
		}
		if len(got) != 3 {
			t.Errorf("%d rows, want the three listener alerts: %v", len(got), slices.Collect(maps.Keys(got)))
		}
	})
}

// The live-session and role gauges' harness values count only the fresh contributing processes
// at the settled scrape: a generation that owns its machine's bound durable, is not stopping and
// whose binding freshness case recorded a positive read under 90 seconds old, by the ledger's
// latest count of the label set then; another process of the machine, a stopping one, and a
// generation of a machine no binding read saw bound contribute nothing. Where no case recorded
// the owning generation's evidence, no source gives its freshness, and the row has no value.
func TestTheGaugeHarnessValuesCountOnlyFreshContributingProcesses(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 12, 10, 10, 0, 0, time.UTC)
	run := countersTestRun([]string{trafficCheck}, nil)
	run.Run.Programs = []RunProgram{
		{Program: programListener, MachineID: "machine-0", Generations: []RunGeneration{{InstanceID: "m0a", NATSUser: "listener-m0a"}, {InstanceID: "m0b", NATSUser: "listener-m0b"}}},
		{Program: programListener, MachineID: "machine-1", Generations: []RunGeneration{{InstanceID: "m1a", NATSUser: "listener-m1a"}}},
	}
	read := BindingRead{StartedAt: at.Add(-time.Second),
		Durables: []BindingDurableRead{{MachineID: "machine-0", Found: true, PushBound: true, DeliverSubject: "_INBOX.m0a.deliver"}},
		Connz: []BindingConnzRead{{Server: "nats-0", Pages: []ConnzRead{{ServerID: "NSERVER0", Connections: []ConnzConnection{
			{CID: 1, Name: "envoy-listener m0a", AuthorizedUser: "listener-m0a", Subscriptions: []string{"_INBOX.m0a.deliver"}},
			{CID: 2, Name: "envoy-listener m0b", AuthorizedUser: "listener-m0b"},
		}}}}}}
	labels := map[string]string{"plugin": "pi", "plugin_version": "1"}
	ev := &CountersEvidence{
		Settle:  &SettleResult{State: SettleCompared, Cut: &SettleCut{Scrape: SettleScrape{StartedAt: at}}},
		Binding: BindingReads{read},
		Served:  []ServedSample{{Program: cmdListener, InstanceID: "m1a", Series: liveSessionsSeries, Labels: map[string]string{"plugin": "other", "plugin_version": "2"}}},
		Records: runRecord{Stopping: map[string]time.Time{"m0b": at.Add(-time.Second)}, Ledger: []countersLedgerCount{
			{InstanceID: "m0a", At: at.Add(-time.Hour), Series: liveSessionsSeries, Labels: labels, Count: 3},
			{InstanceID: "m0a", At: at.Add(-time.Minute), Series: liveSessionsSeries, Labels: labels, Count: 4},
			{InstanceID: "m0a", At: at.Add(time.Minute), Series: liveSessionsSeries, Labels: labels, Count: 9},
			{InstanceID: "m0b", At: at.Add(-time.Hour), Series: liveSessionsSeries, Labels: labels, Count: 2},
			{InstanceID: "m1a", At: at.Add(-time.Hour), Series: liveSessionsSeries, Labels: labels, Count: 5},
			{InstanceID: "m0a", At: at.Add(-time.Hour), Series: rolesHeldSeries, Count: 1},
		}},
		Gauge: &GaugeCaseRecord{Processes: []BindingGaugeProcess{{InstanceID: "m0a", MachineID: "machine-0", SubscriptionSubject: "_INBOX.m0a.deliver",
			PositiveEvidence: []BindingGaugeEvidence{{Kind: "bind", ReadStartedAt: at.Add(-10 * time.Second), Generation: "g1", Subject: "_INBOX.m0a.deliver"}},
			MetricClock:      []BindingGaugeClockMove{{HostAt: at.Add(-time.Second), MetricClockAt: at.Add(-time.Second)}}}}},
	}
	listeners := []OwedListener{{InstanceID: "m0a", StartedAt: at.Add(-time.Hour)}, {InstanceID: "m0b", StartedAt: at.Add(-time.Hour)}, {InstanceID: "m1a", StartedAt: at.Add(-time.Hour)}}
	value := func(values []HarnessValue, series string, labels map[string]string) HarnessValue {
		i := slices.IndexFunc(values, func(v HarnessValue) bool { return v.Series == series && maps.Equal(v.Labels, labels) })
		if i < 0 {
			t.Fatalf("no harness value of %s%v among %+v", series, labels, values)
		}
		return values[i]
	}
	values := bindingGaugeValues(run, ev, listeners)
	if len(values) != 3 {
		t.Errorf("%d values, want the two live-session label sets and the roles", len(values))
	}
	live := value(values, liveSessionsSeries, labels)
	if row, ok := live.Extension.(BindingGaugeRowEvidence); live.Value == nil || *live.Value != 4 || !ok || !slices.Equal(row.Contributors, []string{"m0a"}) {
		t.Errorf("the live sessions of %v: %+v, want m0a's 4 alone", labels, live)
	}
	if roles := value(values, rolesHeldSeries, map[string]string{}); roles.Value == nil || *roles.Value != 1 {
		t.Errorf("the roles: %+v, want m0a's 1", roles)
	}
	if other := value(values, liveSessionsSeries, map[string]string{"plugin": "other", "plugin_version": "2"}); other.Value == nil || *other.Value != 0 {
		t.Errorf("a label set only a non-contributor serves: %+v, want 0", other)
	}
	ev.Gauge = nil
	for _, v := range bindingGaugeValues(run, ev, listeners) {
		if v.Value != nil || !strings.Contains(v.Reason, "binding contribution is incomplete for m0a") || !strings.Contains(v.Reason, "positive binding-read") {
			t.Errorf("with no case's evidence %s%v: %+v, want no value and the missing freshness named", v.Series, v.Labels, v)
		}
	}
	ev.Binding = nil
	for _, v := range bindingGaugeValues(run, ev, listeners) {
		if v.Value != nil || !strings.Contains(v.Reason, "no complete binding read") {
			t.Errorf("an absent binding read became a zero contribution: %+v", v)
		}
	}
}

// comparison.census of a reader case's run is CensusComparisonOf of the case's record and the
// stream consumer's read, with the census rows' harness values; evidence it cannot divide is
// named, and then the record holds no census section.
func TestTheCensusSectionIsBuiltFromTheCaseRecord(t *testing.T) {
	t.Parallel()
	rec, stored := caseRecordOf(t, CensusCaseStableProfile, nil)
	cr := NewComparisonRecord([]string{censusCheck}, []string{ObserverCore, countersObserverName}, false)
	values, problems := censusSection(&CountersEvidence{Census: rec, Records: runRecord{Stored: stored}}, cr)
	if len(problems) != 0 {
		t.Fatalf("problems %v", problems)
	}
	c, err := ParseCensusComparison(cr.Census)
	if err != nil || c == nil || len(c.Segments) != 1 {
		t.Fatalf("the census section %s (%v), want the case's one segment", cr.Census, err)
	}
	if len(values) == 0 || !slices.ContainsFunc(values, func(v HarnessValue) bool { return v.Value != nil && v.Extension != nil }) {
		t.Errorf("the census rows' harness values %+v", values)
	}

	lost, stored := caseRecordOf(t, CensusCaseRecordOnlyLoss, nil)
	stored = slices.DeleteFunc(stored, func(m StoredMessage) bool { return m.StreamSeq == lost.Identities["second_batch"][0] })
	cr = NewComparisonRecord([]string{censusCheck}, []string{ObserverCore, countersObserverName}, false)
	if values, problems := censusSection(&CountersEvidence{Census: lost, Records: runRecord{Stored: stored}}, cr); len(values) != 0 || len(problems) != 1 ||
		!strings.Contains(problems[0], "read no message") || presentJSON(cr.Census) {
		t.Errorf("a scripted identity the consumer did not read: %v, section %s", problems, cr.Census)
	}
}

// comparison.api is assembled from the run: the harness commit; each generation's lifetime from
// its finalized output's start; every scrape with the request tap's sample before it; the taps'
// records read after the terminal fence, whose every step is known; each server's log as the
// driver read it; and the newest h-v-api-accounting run of the harness commit in the run's results
// folder, never another head's or an older one, read with its archive at the generations the folder
// lists. With no results folder the section has no proof and is incomplete.
func TestTheAPISectionIsAssembledFromTheRunAndItsSameHeadProof(t *testing.T) {
	t.Parallel()
	_, v := countersTestCluster(t)
	v.metrics = capturedListenerMetrics(t)
	log := capturedBytes(t, apiContract+"/servers/nats-0.log")
	v.logs = []ServerLog{{Server: "nats-0", File: "servers/nats-0.log", ReadAt: time.Now(), Lines: log[:bytes.LastIndexByte(log, '\n')+1]}}
	lines := apiProofLines(t)
	native := apiProofRun(t, lines, apiProofOutput(t, nil), 0)
	archive, err := apiProofArchiveOf(apiProofExport(t, lines))
	if err != nil {
		t.Fatal(err)
	}
	const folder = "counters-api"
	bucket := newMemoryStore()
	ctx := testwait.Context(t)
	now := time.Now()
	writeEnd := func(attempt memoryStore, end *EndRecord) {
		data, err := json.Marshal(end)
		if err != nil {
			t.Fatal(err)
		}
		object := resultsObject
		if end.Status == StatusFailed {
			object = failedObject
		}
		if _, err := attempt.InsertOnce(ctx, object, "application/json", data); err != nil {
			t.Fatal(err)
		}
	}
	proof := func(run string, started time.Time, commit, mode string) {
		attempt := bucket.at(AttemptPrefix(folder, run, "pod-1"))
		ref, err := attempt.InsertOnce(ctx, apiProofObject, octetStream, archive)
		if err != nil {
			t.Fatal(err)
		}
		rec := apiProofRecordOfRun(native, commit)
		rec.Archive, rec.Mode = &ref, mode
		end, _ := apiProofEnd(t, rec, commit, lines, nil)
		end.Execution.ExternalTest.Mode = mode
		end.RunID, end.Attempt.StartedAt, end.Attempt.PodUID, end.Harness.Commit = run, started, "pod-1", commit
		writeEnd(attempt, end)
	}
	proof("api-old", now.Add(-2*time.Hour), testHarnessCommit, apiProofModeNormal)
	proof("api-new", now.Add(-time.Hour), testHarnessCommit, apiProofModeNormal)
	proof("api-other", now, strings.Repeat("c", 40), apiProofModeNormal)
	proof("api-control", now.Add(time.Hour), testHarnessCommit, apiProofModeSource)
	proof("api-copy", now.Add(2*time.Hour), testHarnessCommit, apiProofModeInput)
	writeEnd(bucket.at(AttemptPrefix(folder, "load", "pod-1")), &EndRecord{Schema: ResultsSchema, RunID: "load", Status: StatusComplete, Attempt: AttemptRecord{PodUID: "pod-1"},
		Run: RunMeta{Checks: []string{trafficCheck}}, Harness: HarnessMeta{Commit: testHarnessCommit}})
	startedRecorder(t, bucket.at(AttemptPrefix(folder, "running", "pod-1")), "running", "pod-1", now, ExecutorLoad)
	if v.folder, err = NewResultsFolder(bucket, folder); err != nil {
		t.Fatal(err)
	}
	store := newMemoryStore()
	rec := startedRecorder(t, store, "counters-api", "pod-1", time.Now().UTC(), ExecutorLoad)
	a, _ := countersPrepare(t, &countersObserver{clock: clock.Real()}, countersTestRun([]string{countersValuesCheck}, nil), rec)
	t.Cleanup(a.stop)
	v.run(t, ctx, a, "before", "after", "phase one", "phase two", "end", "stopped")
	started := time.Now().Add(-time.Minute)
	fin := &FinalizationInput{RunID: rec.RunID, PodUID: rec.PodUID, Store: store, Outputs: []ProcessOutput{{Program: programListener, InstanceID: "m0a", StartedAt: started}}}
	ev, _ := a.evidence(ctx, fin)
	in, missing := a.apiInput(ctx, ev, fin)
	if len(missing) != 0 {
		t.Errorf("missing %v", missing)
	}
	switch {
	case in.HarnessCommit != testHarnessCommit || in.Proof == nil || in.Proof.End.RunID != "api-new":
		t.Errorf("the proof of %s is %+v, want the newest run of the harness commit, api-new", in.HarnessCommit, in.Proof)
	case in.Lifetimes == nil || len(in.Lifetimes.Generations()) != 1 || !in.Lifetimes.Generations()[0].Started.Equal(started):
		t.Errorf("the lifetimes %+v, want m0a's from its output's start", in.Lifetimes)
	case len(in.Scrapes) < 4 || slices.ContainsFunc(in.Scrapes, func(s APIScrape) bool { return s.Before == nil }):
		t.Errorf("the scrapes %+v, want the baseline's, the phases', the round's and the settle's, each after a sample", in.Scrapes)
	case !slices.Equal(in.Servers, []string{"nats-0"}) || len(in.LogParts) != 1 || !in.LogParts[0].EOF || in.RecorderSubscribedAt.IsZero():
		t.Errorf("the servers %v, log parts %d and subscription time %s", in.Servers, len(in.LogParts), in.RecorderSubscribedAt)
	case !slices.ContainsFunc(in.ModesNotRun, func(m APIModeNotRun) bool { return m.Program == cmdNatstail }) ||
		!slices.ContainsFunc(in.ModesNotRun, func(m APIModeNotRun) bool { return m.Program == cmdListener && deref(m.Mode) == "edge" }):
		t.Errorf("the modes not run %+v, want natstail and the edge listener among them", in.ModesNotRun)
	}
	for _, step := range in.Fence.times() {
		if step == nil || in.RecordsReadAt.Before(*step) {
			t.Errorf("the fence %+v, records read at %s: want every step, each before the read", in.Fence, in.RecordsReadAt)
			break
		}
	}
	section, reasons := AssembleAPIEvidence(ctx, in)
	if section.Proof.SourceCommit != testHarnessCommit || section.Proof.RunID != "api-new" ||
		slices.ContainsFunc(reasons, func(r string) bool { return strings.Contains(r, "h-v-api-accounting") }) {
		t.Errorf("the section's proof is of %s, run %s, with %v", section.Proof.SourceCommit, section.Proof.RunID, reasons)
	}

	for i, status := range []string{StatusFailed, StatusIncomplete} {
		id := "api-normal-" + status
		writeEnd(bucket.at(AttemptPrefix(folder, id, "pod-1")), &EndRecord{
			Schema: ResultsSchema, RunID: id, Status: status, Attempt: AttemptRecord{StartedAt: now.Add(time.Duration(i+3) * time.Hour), PodUID: "pod-1"},
			Run: RunMeta{Checks: []string{apiProofCheck}}, Harness: HarnessMeta{Commit: testHarnessCommit},
			Execution: ExecutionRecord{Executor: ExecutorAPIAccounting, ExternalTest: &ExternalTestSpec{Mode: apiProofModeNormal}},
		})
		selected, problems := a.proofRun(ctx)
		if len(problems) != 0 || selected == nil || selected.End.RunID != id || selected.End.Status != status {
			t.Errorf("a newer %s normal proof selected %+v with problems %v, want %s rather than the older pass", status, selected, problems, id)
		}
	}
	originalLogs := v.logs
	v.logs = slices.Clone(v.logs)
	v.logs[0].Lines = append(bytes.Clone(v.logs[0].Lines), '\n')
	store.failInsert(fmt.Sprintf("api-server-logs/nats-0-%s.log", sha256Hex(v.logs[0].Lines)), errors.New("snapshot store refused"))
	failedInput, failedMissing := a.apiInput(ctx, ev, fin)
	if failedInput.Fence.LogEOFAt != nil || len(failedInput.LogParts) != 0 ||
		!slices.ContainsFunc(failedMissing, func(m string) bool { return strings.Contains(m, "snapshot store refused") }) {
		t.Errorf("a refused server-log snapshot has fence %+v, parts %+v and missing %v", failedInput.Fence, failedInput.LogParts, failedMissing)
	}
	v.logs = originalLogs

	v.folder, v.folderErr = nil, errors.New("driver view: the attempt's store reads no bucket")
	in, missing = a.apiInput(ctx, ev, fin)
	if _, reasons := AssembleAPIEvidence(ctx, in); in.Proof != nil || !slices.ContainsFunc(missing, func(m string) bool { return strings.Contains(m, "the results folder") }) ||
		!slices.ContainsFunc(reasons, func(r string) bool { return strings.Contains(r, "no h-v-api-accounting end record") }) {
		t.Errorf("with no results folder: missing %v and reasons %v, want the proof named missing", missing, reasons)
	}
}

func TestTheAPIServerLogSnapshotsKeepTheirStoredGenerations(t *testing.T) {
	t.Parallel()
	in, store := apiAssemblyInput(t)
	a := &countersAttempt{store: store}
	ctx := testwait.Context(t)
	var logs []ServerLog
	for _, server := range apiAssemblyServers {
		logs = append(logs, ServerLog{Server: server, File: "servers/" + server + ".log", ReadAt: *in.Fence.LogEOFAt,
			Lines: capturedBytes(t, apiContract+"/servers/"+server+".log")})
	}
	parts, at, missing := a.serverLogParts(ctx, logs)
	if len(missing) != 0 || len(parts) != 3 || !at.Equal(*in.Fence.LogEOFAt) {
		t.Fatalf("stored log snapshots: parts %d, at %s, missing %v", len(parts), at, missing)
	}
	for i, p := range parts {
		if p.ObjectGeneration == "" || p.Object == logs[i].File {
			t.Fatalf("%s snapshot has no durable reference: %+v", p.Server, p.OutputPart)
		}
		body, err := store.ReadObject(ctx, p.Object, p.ObjectGeneration)
		if err != nil || !bytes.Equal(body, logs[i].Lines) || p.SHA256 != sha256Hex(body) {
			t.Errorf("%s's stored snapshot differs: %v", p.Server, err)
		}
	}
	again, _, missing := a.serverLogParts(ctx, logs)
	if len(missing) != 0 || len(again) != 3 || again[0].OutputPart != parts[0].OutputPart {
		t.Errorf("the same immutable snapshots were stored twice: %+v, missing %v", again, missing)
	}
	in.LogParts = parts
	ev, _ := AssembleAPIEvidence(ctx, in)
	if err := comparisonSchemaError(t, "#/$defs/api", ev); err != nil {
		t.Fatalf("comparison-v1 refuses stored server-log references: %v", err)
	}
	changed := logs[0]
	changed.Lines = append(bytes.Clone(changed.Lines), '\n')
	updated, _, missing := a.serverLogParts(ctx, []ServerLog{changed})
	if len(missing) != 0 || len(updated) != 1 || updated[0].Object == parts[0].Object {
		t.Errorf("a changed snapshot reused the earlier bytes: %+v, missing %v", updated, missing)
	}

	t.Run("a refused store is incomplete", func(t *testing.T) {
		refused := newMemoryStore()
		refused.failInsert(parts[0].Object, errors.New("snapshot store refused"))
		failed := &countersAttempt{store: refused}
		got, _, missing := failed.serverLogParts(ctx, logs[:1])
		if len(got) != 0 || len(missing) != 1 || !strings.Contains(missing[0], "snapshot store refused") {
			t.Errorf("a refused log snapshot gave parts %+v and missing %v", got, missing)
		}
	})
}
